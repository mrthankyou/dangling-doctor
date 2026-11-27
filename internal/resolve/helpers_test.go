package resolve

import (
	"sort"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/selector"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

func TestPlural(t *testing.T) {
	for kind, want := range map[string]string{"Gateway": "gateways", "NetworkPolicy": "networkpolicies", "Node": "nodes", "Ingress": "ingresses"} {
		if got := plural(schema.GroupKind{Kind: kind}); got != want {
			t.Errorf("plural(%s) = %s, want %s", kind, got, want)
		}
	}
}

func TestNaturalLess(t *testing.T) {
	got := []string{"c[10].x", "c[2].x", "c[1]", "b", "c[02].y"}
	sort.Slice(got, func(i, j int) bool { return naturalLess(got[i], got[j]) })
	want := []string{"b", "c[1]", "c[2].x", "c[02].y", "c[10].x"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
}

func TestMentionedNamesOnlyUsedLabels(t *testing.T) {
	m := selector.Or(selector.FromMap(map[string]string{"node-role.kubernetes.io/master": ""}), selector.FromMap(map[string]string{"zone": "a"}))
	changes := map[string]upgrade.Change{"node-role.kubernetes.io/master": {}, "other/label": {}}
	if got := mentioned(m, nil, changes); len(got) != 1 || got[0] != "node-role.kubernetes.io/master" {
		t.Errorf("mentioned = %v", got)
	}
}
