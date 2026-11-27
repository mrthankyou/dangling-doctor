package calico

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// Random expression trees are rendered to Calico syntax, parsed, and the
// parsed selector is compared with evaluating the tree directly. This
// catches precedence, quoting and operator bugs in the parser.

var (
	cKeys   = []string{"app", "tier", "example.com/role", "a.b-c_d"}
	cValues = []string{"web", "db", "", "it's", `say "hi"`, "wé"}
)

type tree interface {
	render() string
	eval(map[string]string) bool
}

type dAll struct{}

func (dAll) render() string              { return "all()" }
func (dAll) eval(map[string]string) bool { return true }

type dHas struct{ k string }

func (t dHas) render() string { return "has(" + t.k + ")" }
func (t dHas) eval(l map[string]string) bool {
	_, ok := l[t.k]
	return ok
}

type dCmp struct{ k, op, v string }

func dquote(v string) string {
	if !strings.Contains(v, "'") {
		return "'" + v + "'"
	}
	return `"` + v + `"`
}

func (t dCmp) render() string { return t.k + " " + t.op + " " + dquote(t.v) }
func (t dCmp) eval(l map[string]string) bool {
	v, ok := l[t.k]
	switch t.op {
	case "==":
		return ok && v == t.v
	case "!=":
		return !ok || v != t.v
	case "contains":
		return ok && strings.Contains(v, t.v)
	case "starts with":
		return ok && strings.HasPrefix(v, t.v)
	case "ends with":
		return ok && strings.HasSuffix(v, t.v)
	}
	panic(t.op)
}

type dIn struct {
	k   string
	not bool
	vs  []string
}

func (t dIn) render() string {
	q := make([]string, len(t.vs))
	for i, v := range t.vs {
		q[i] = dquote(v)
	}
	op := " in "
	if t.not {
		op = " not in "
	}
	return t.k + op + "{" + strings.Join(q, ", ") + "}"
}
func (t dIn) eval(l map[string]string) bool {
	v, ok := l[t.k]
	in := false
	for _, x := range t.vs {
		in = in || (ok && x == v)
	}
	if t.not {
		return !in
	}
	return in
}

type dNot struct{ x tree }

func (t dNot) render() string                { return "!(" + t.x.render() + ")" }
func (t dNot) eval(l map[string]string) bool { return !t.x.eval(l) }

// dBin renders without parentheses when the child binds tighter, so the
// parser's precedence is exercised.
type dBin struct {
	and  bool
	l, r tree
}

func (t dBin) render() string {
	op := " || "
	if t.and {
		op = " && "
	}
	wrap := func(x tree) string {
		if b, ok := x.(dBin); ok && (!b.and && t.and) {
			return "(" + x.render() + ")" // an || inside an && needs parentheses
		}
		return x.render()
	}
	return wrap(t.l) + op + wrap(t.r)
}
func (t dBin) eval(l map[string]string) bool {
	if t.and {
		return t.l.eval(l) && t.r.eval(l)
	}
	return t.l.eval(l) || t.r.eval(l)
}

func randTree(r *rand.Rand, depth int) tree {
	k := cKeys[r.Intn(len(cKeys))]
	v := cValues[r.Intn(len(cValues))]
	if depth <= 0 || r.Intn(3) == 0 {
		switch r.Intn(9) {
		case 0:
			return dAll{}
		case 1:
			return dHas{k}
		case 2:
			return dIn{k, r.Intn(2) == 0, []string{v, cValues[r.Intn(len(cValues))]}}
		default:
			ops := []string{"==", "!=", "contains", "starts with", "ends with"}
			return dCmp{k, ops[r.Intn(len(ops))], v}
		}
	}
	switch r.Intn(3) {
	case 0:
		return dNot{randTree(r, depth-1)}
	default:
		return dBin{r.Intn(2) == 0, randTree(r, depth-1), randTree(r, depth-1)}
	}
}

func randLabels(r *rand.Rand) map[string]string {
	l := map[string]string{}
	for _, k := range cKeys {
		if r.Intn(2) == 0 {
			l[k] = cValues[r.Intn(len(cValues))]
		}
	}
	return l
}

func TestDifferentialCalico(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for i := 0; i < 30000; i++ {
		tr := randTree(r, 4)
		src := tr.render()
		m, err := Parse(src)
		if err != nil {
			t.Fatalf("parse %q: %v", src, err)
		}
		for j := 0; j < 10; j++ {
			l := randLabels(r)
			if got, want := m.Matches(l), tr.eval(l); got != want {
				t.Fatalf("%q on %v: parsed %v, tree %v", src, l, got, want)
			}
			if m.Matches(l) {
				for _, k := range m.RequiredKeys() {
					if _, ok := l[k]; !ok {
						t.Fatalf("%q matches %v but RequiredKeys has %q", src, l, k)
					}
				}
				for _, p := range m.RequiredPairs() {
					if l[p[0]] != p[1] {
						t.Fatalf("%q matches %v but RequiredPairs has %v", src, l, p)
					}
				}
			}
			if m.Empty() && !m.Matches(l) {
				t.Fatalf("%q reports Empty but does not match %v", src, l)
			}
		}
	}
	_ = fmt.Sprint
}
