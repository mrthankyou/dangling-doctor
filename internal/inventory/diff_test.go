package inventory_test

import (
	"math/rand"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/selector"
	"github.com/mrthankyou/kubectl-dangling/internal/selector/calico"
)

// The index's pre-filtered Match must agree with checking every target.
func TestDifferentialIndexMatch(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	keys, vals := []string{"app", "tier", "zone"}, []string{"a", "b", "c"}
	nss := []string{"x", "y", "z"}
	for round := 0; round < 300; round++ {
		var ts []*inventory.Target
		for i := 0; i < 60; i++ {
			l := map[string]string{}
			for _, k := range keys {
				if r.Intn(2) == 0 {
					l[k] = vals[r.Intn(len(vals))]
				}
			}
			ts = append(ts, &inventory.Target{Namespace: nss[r.Intn(3)], Name: string(rune('a' + i)), Labels: l, Group: string(rune('A' + r.Intn(40)))})
		}
		ix := inventory.NewIndex(ts)
		sels := []string{"app == 'a'", "app == 'a' || tier == 'b'", "!(zone == 'c') && app == 'b'", "has(tier) && tier in {'a','c'}", "all()", "app != 'a'"}
		for _, src := range sels {
			cm, err := calico.Parse(src)
			if err != nil {
				t.Fatal(err)
			}
			km := selector.FromMap(map[string]string{keys[r.Intn(3)]: vals[r.Intn(3)]})
			for _, m := range []model.Matcher{cm, km, selector.And(cm, km), selector.Or(cm, km)} {
				for _, nsf := range []map[string]bool{nil, {"x": true}, {"x": true, "z": true}} {
					want := map[string]bool{}
					for _, tg := range ts {
						if (nsf == nil || nsf[tg.Namespace]) && m.Matches(tg.Labels) {
							want[tg.Group] = true
						}
					}
					got := ix.Match(m, nsf)
					if len(got) != len(want) {
						t.Fatalf("%s in %v: index found %d groups, brute force %d", m, nsf, len(got), len(want))
					}
					for _, tg := range got {
						if !want[tg.Group] {
							t.Fatalf("%s: index returned non-matching group %s", m, tg.Group)
						}
					}
				}
			}
		}
	}
}
