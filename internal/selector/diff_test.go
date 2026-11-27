package selector

import (
	"math/rand"
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Differential tests: our matchers against apimachinery's own label
// selector implementation, on random selectors and label sets.

var (
	dKeys   = []string{"app", "tier", "example.com/role", "zone"}
	dValues = []string{"a", "b", "c", "1", "5", "10"}
)

func randLabels(r *rand.Rand) map[string]string {
	l := map[string]string{}
	for _, k := range dKeys {
		if r.Intn(2) == 0 {
			l[k] = dValues[r.Intn(len(dValues))]
		}
	}
	return l
}

func randValues(r *rand.Rand) []string {
	n := 1 + r.Intn(3)
	seen := map[string]bool{}
	var out []string
	for len(out) < n {
		v := dValues[r.Intn(len(dValues))]
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func randLabelSelector(r *rand.Rand) *metav1.LabelSelector {
	ls := &metav1.LabelSelector{}
	if r.Intn(2) == 0 {
		ls.MatchLabels = map[string]string{}
		for i := r.Intn(3); i > 0; i-- {
			ls.MatchLabels[dKeys[r.Intn(len(dKeys))]] = dValues[r.Intn(len(dValues))]
		}
	}
	ops := []metav1.LabelSelectorOperator{metav1.LabelSelectorOpIn, metav1.LabelSelectorOpNotIn, metav1.LabelSelectorOpExists, metav1.LabelSelectorOpDoesNotExist}
	for i := r.Intn(4); i > 0; i-- {
		e := metav1.LabelSelectorRequirement{Key: dKeys[r.Intn(len(dKeys))], Operator: ops[r.Intn(len(ops))]}
		if e.Operator == metav1.LabelSelectorOpIn || e.Operator == metav1.LabelSelectorOpNotIn {
			e.Values = randValues(r)
		}
		ls.MatchExpressions = append(ls.MatchExpressions, e)
	}
	return ls
}

// checkPrefilter asserts that RequiredKeys and RequiredPairs are necessary
// conditions: the label index relies on them to skip targets.
func checkPrefilter(t *testing.T, m model.Matcher, l map[string]string, desc string) {
	t.Helper()
	if !m.Matches(l) {
		return
	}
	for _, k := range m.RequiredKeys() {
		if _, ok := l[k]; !ok {
			t.Fatalf("%s matches %v but RequiredKeys has %q", desc, l, k)
		}
	}
	for _, p := range m.RequiredPairs() {
		if l[p[0]] != p[1] {
			t.Fatalf("%s matches %v but RequiredPairs has %v", desc, l, p)
		}
	}
}

func TestDifferentialLabelSelector(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		ls := randLabelSelector(r)
		want, err := metav1.LabelSelectorAsSelector(ls)
		if err != nil {
			t.Fatalf("apimachinery rejected %v: %v", ls, err)
		}
		got, err := FromLabelSelector(ls)
		if err != nil {
			t.Fatalf("we rejected %v: %v", ls, err)
		}
		for j := 0; j < 10; j++ {
			l := randLabels(r)
			if got.Matches(l) != want.Matches(labels.Set(l)) {
				t.Fatalf("selector %v on %v: ours %v, apimachinery %v", ls, l, got.Matches(l), want.Matches(labels.Set(l)))
			}
			checkPrefilter(t, got, l, ls.String())
		}
	}
}

func TestDifferentialNodeSelectorTerm(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	ops := map[corev1.NodeSelectorOperator]selection.Operator{
		corev1.NodeSelectorOpIn: selection.In, corev1.NodeSelectorOpNotIn: selection.NotIn,
		corev1.NodeSelectorOpExists: selection.Exists, corev1.NodeSelectorOpDoesNotExist: selection.DoesNotExist,
		corev1.NodeSelectorOpGt: selection.GreaterThan, corev1.NodeSelectorOpLt: selection.LessThan,
	}
	opList := []corev1.NodeSelectorOperator{corev1.NodeSelectorOpIn, corev1.NodeSelectorOpNotIn, corev1.NodeSelectorOpExists, corev1.NodeSelectorOpDoesNotExist, corev1.NodeSelectorOpGt, corev1.NodeSelectorOpLt}
	for i := 0; i < 20000; i++ {
		var term corev1.NodeSelectorTerm
		want := labels.NewSelector()
		for n := 1 + r.Intn(3); n > 0; n-- {
			e := corev1.NodeSelectorRequirement{Key: dKeys[r.Intn(len(dKeys))], Operator: opList[r.Intn(len(opList))]}
			switch e.Operator {
			case corev1.NodeSelectorOpIn, corev1.NodeSelectorOpNotIn:
				e.Values = randValues(r)
			case corev1.NodeSelectorOpGt, corev1.NodeSelectorOpLt:
				e.Values = []string{strconv.Itoa(r.Intn(12))}
			}
			req, err := labels.NewRequirement(e.Key, ops[e.Operator], e.Values)
			if err != nil {
				t.Fatal(err)
			}
			want = want.Add(*req)
			term.MatchExpressions = append(term.MatchExpressions, e)
		}
		got, err := FromNodeSelectorTerm(term)
		if err != nil {
			t.Fatalf("we rejected %v: %v", term, err)
		}
		for j := 0; j < 10; j++ {
			l := randLabels(r)
			if got.Matches(l) != want.Matches(labels.Set(l)) {
				t.Fatalf("term %v on %v: ours %v, apimachinery %v", term, l, got.Matches(l), want.Matches(labels.Set(l)))
			}
			checkPrefilter(t, got, l, want.String())
		}
	}
}

// And/Or compositions keep RequiredKeys/RequiredPairs necessary.
func TestPrefilterOfCompositions(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 20000; i++ {
		a, _ := FromLabelSelector(randLabelSelector(r))
		b, _ := FromLabelSelector(randLabelSelector(r))
		c, _ := FromLabelSelector(randLabelSelector(r))
		for _, m := range []model.Matcher{And(a, b), Or(a, b), And(Or(a, b), c), Or(And(a, b), c), Or(a), None()} {
			for j := 0; j < 5; j++ {
				l := randLabels(r)
				checkPrefilter(t, m, l, m.String())
				if m.Empty() && !m.Matches(l) {
					t.Fatalf("%s reports Empty but does not match %v", m, l)
				}
			}
		}
	}
}
