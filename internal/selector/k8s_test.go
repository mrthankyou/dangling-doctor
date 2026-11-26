package selector

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

func expr(key string, op metav1.LabelSelectorOperator, vals ...string) metav1.LabelSelectorRequirement {
	return metav1.LabelSelectorRequirement{Key: key, Operator: op, Values: vals}
}

func TestFromLabelSelector(t *testing.T) {
	web := map[string]string{"app": "web", "tier": "frontend", "version": "3"}
	tests := []struct {
		name   string
		sel    *metav1.LabelSelector
		labels map[string]string
		want   bool
		str    string
	}{
		{"nil selector is empty", nil, web, true, "<everything>"},
		{"empty selector matches everything", &metav1.LabelSelector{}, web, true, "<everything>"},
		{"matchLabels hit", &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, web, true, "app=web"},
		{"matchLabels typo", &metav1.LabelSelector{MatchLabels: map[string]string{"app": "wbe"}}, web, false, "app=wbe"},
		{"matchLabels all must match", &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web", "tier": "backend"}}, web, false, "app=web,tier=backend"},
		{"matchLabels missing key", &metav1.LabelSelector{MatchLabels: map[string]string{"nope": "x"}}, web, false, "nope=x"},
		{"In", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("tier", "In", "frontend", "backend")}}, web, true, "tier in (backend,frontend)"},
		{"In miss", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("tier", "In", "db")}}, web, false, "tier=db"},
		{"NotIn", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("tier", "NotIn", "db")}}, web, true, "tier!=db"},
		{"NotIn hit", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("tier", "NotIn", "frontend", "x")}}, web, false, "tier notin (frontend,x)"},
		{"NotIn on absent key matches", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("absent", "NotIn", "x")}}, web, true, "absent!=x"},
		{"Exists", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("app", "Exists")}}, web, true, "app"},
		{"Exists miss", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("absent", "Exists")}}, web, false, "absent"},
		{"DoesNotExist", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("absent", "DoesNotExist")}}, web, true, "!absent"},
		{"DoesNotExist miss", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{expr("app", "DoesNotExist")}}, web, false, "!app"},
		{"labels and expressions combine", &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"},
			MatchExpressions: []metav1.LabelSelectorRequirement{expr("tier", "In", "backend")}}, web, false, "app=web,tier=backend"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := FromLabelSelector(tt.sel)
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Matches(tt.labels); got != tt.want {
				t.Errorf("Matches = %v, want %v", got, tt.want)
			}
			if m.String() != tt.str {
				t.Errorf("String() = %q, want %q", m.String(), tt.str)
			}
		})
	}
}

func TestFromLabelSelectorErrors(t *testing.T) {
	tests := []struct {
		name string
		req  metav1.LabelSelectorRequirement
		want string
	}{
		{"In without values", expr("a", "In"), "needs at least one value"},
		{"NotIn without values", expr("a", "NotIn"), "needs at least one value"},
		{"Exists with values", expr("a", "Exists", "x"), "takes no values"},
		{"DoesNotExist with values", expr("a", "DoesNotExist", "x"), "takes no values"},
		{"unknown operator", expr("a", "Equals", "x"), "unknown selector operator"},
		{"empty key", expr("", "Exists"), "empty key"},
		{"Gt is only for node affinity", expr("a", "Gt", "1"), "not allowed here"},
		{"Lt is only for node affinity", expr("a", "Lt", "1"), "not allowed here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := FromLabelSelector(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{tt.req}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func nodeReq(key string, op corev1.NodeSelectorOperator, vals ...string) corev1.NodeSelectorRequirement {
	return corev1.NodeSelectorRequirement{Key: key, Operator: op, Values: vals}
}

func TestFromNodeSelectorTerm(t *testing.T) {
	node := map[string]string{"kubernetes.io/os": "linux", "cpus": "16", model.NodeNameKey: "node-a"}
	tests := []struct {
		name string
		term corev1.NodeSelectorTerm
		want bool
	}{
		{"In", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("kubernetes.io/os", "In", "linux")}}, true},
		{"Gt true", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Gt", "8")}}, true},
		{"Gt false", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Gt", "16")}}, false},
		{"Lt true", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Lt", "32")}}, true},
		{"Lt false", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Lt", "4")}}, false},
		{"Gt on absent label", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("gpus", "Gt", "0")}}, false},
		{"Gt on non-numeric label", corev1.NodeSelectorTerm{MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("kubernetes.io/os", "Gt", "0")}}, false},
		{"matchFields name hit", corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "In", "node-a")}}, true},
		{"matchFields name miss", corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "In", "node-b")}}, false},
		{"matchFields NotIn", corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "NotIn", "node-b")}}, true},
		{"expressions AND fields", corev1.NodeSelectorTerm{
			MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("kubernetes.io/os", "In", "linux")},
			MatchFields:      []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "In", "node-b")}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := FromNodeSelectorTerm(tt.term)
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Matches(node); got != tt.want {
				t.Errorf("Matches = %v, want %v (%s)", got, tt.want, m)
			}
		})
	}

	for name, term := range map[string]corev1.NodeSelectorTerm{
		"unsupported field":                    {MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.uid", "In", "x")}},
		"Gt needs an integer":                  {MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Gt", "many")}},
		"Gt needs one value":                   {MatchExpressions: []corev1.NodeSelectorRequirement{nodeReq("cpus", "Gt", "1", "2")}},
		"matchFields allows only In and NotIn": {MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "Exists")}},
	} {
		if _, err := FromNodeSelectorTerm(term); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	m, _ := FromNodeSelectorTerm(corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{nodeReq("metadata.name", "In", "node-a")}})
	if s := m.String(); s != "metadata.name=node-a" {
		t.Errorf("field requirement prints as %q", s)
	}
	if keys := m.RequiredKeys(); len(keys) != 0 {
		t.Errorf("the node-name pseudo label must not be reported as a required label key: %v", keys)
	}
}

func TestRequiredKeysAndPairs(t *testing.T) {
	m, err := FromLabelSelector(&metav1.LabelSelector{
		MatchLabels: map[string]string{"b": "2", "a": "1"},
		MatchExpressions: []metav1.LabelSelectorRequirement{
			expr("c", "Exists"), expr("d", "DoesNotExist"), expr("e", "NotIn", "x"), expr("f", "In", "x", "y"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := m.RequiredKeys(), []string{"a", "b", "c", "f"}; !reflect.DeepEqual(got, want) {
		t.Errorf("RequiredKeys = %v, want %v", got, want)
	}
	if got, want := m.RequiredPairs(), [][2]string{{"a", "1"}, {"b", "2"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("RequiredPairs = %v, want %v", got, want)
	}
}

func TestAndOr(t *testing.T) {
	a := FromMap(map[string]string{"a": "1"})
	b := FromMap(map[string]string{"b": "2"})
	c := FromMap(map[string]string{"a": "1", "c": "3"})
	both := map[string]string{"a": "1", "b": "2"}
	onlyA := map[string]string{"a": "1"}

	and := And(a, b)
	if !and.Matches(both) || and.Matches(onlyA) {
		t.Error("And must need every part")
	}
	if got := and.RequiredKeys(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("And.RequiredKeys = %v", got)
	}
	if len(and.RequiredPairs()) != 2 {
		t.Errorf("And.RequiredPairs = %v", and.RequiredPairs())
	}
	if and.String() != "(a=1) AND (b=2)" {
		t.Errorf("And.String = %q", and.String())
	}

	or := Or(a, b)
	if !or.Matches(onlyA) || or.Matches(map[string]string{"z": "9"}) {
		t.Error("Or must need any part")
	}
	if got := or.RequiredKeys(); len(got) != 0 {
		t.Errorf("Or of different keys requires nothing, got %v", got)
	}
	if got := Or(a, c).RequiredKeys(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("Or.RequiredKeys = %v, want the keys common to every branch", got)
	}
	if or.RequiredPairs() != nil {
		t.Error("Or must not offer index pairs")
	}

	// Degenerate shapes.
	if !And().Empty() || !And(nil, FromMap(nil)).Empty() {
		t.Error("And of nothing matches everything")
	}
	if And(nil, a) != model.Matcher(a) {
		t.Error("And with one real part is that part")
	}
	if Or().Matches(both) || Or().Empty() {
		t.Error("Or of nothing matches nothing")
	}
	if Or(a) != model.Matcher(a) {
		t.Error("Or of one part is that part")
	}
	if !Or(a, FromMap(nil)).Empty() {
		t.Error("Or with a match-all branch matches everything")
	}
	nested := And(a, Or(b, c))
	if !nested.Matches(map[string]string{"a": "1", "c": "3"}) || nested.Matches(map[string]string{"b": "2"}) {
		t.Error("nested And/Or evaluates wrongly")
	}
	if got := nested.RequiredKeys(); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("nested RequiredKeys = %v", got)
	}
}
