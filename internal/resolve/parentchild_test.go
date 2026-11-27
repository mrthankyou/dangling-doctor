package resolve_test

import (
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// TestParentChildMatrix pins the table in resolve.hides with real
// manifests: each parent outcome (BROKEN, INFO, RISKY upgrade, RISKY single
// match, none) against the child outcomes that can occur under it.
func TestParentChildMatrix(t *testing.T) {
	const node = "apiVersion: v1\nkind: Node\nmetadata: {name: n1, labels: {zone: a, beta.kubernetes.io/os: linux, node-role.kubernetes.io/master: \"\"}}\n"
	const ns = "spec.template.spec.nodeSelector"
	term := func(i string) string { return reqAff + ".nodeSelectorTerms[" + i + "]" }
	const (
		zoneA    = "- matchExpressions: [{key: zone, operator: In, values: [a]}]\n"
		zoneTypo = "- matchExpressions: [{key: zone, operator: In, values: [typo]}]\n"
		master   = "- matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]\n"
		empty    = "- {}\n"
	)
	required := func(nodeSelector string, terms ...string) string {
		s := ""
		if nodeSelector != "" {
			s = "nodeSelector: " + nodeSelector + "\n"
		}
		s += "affinity:\n  nodeAffinity:\n    requiredDuringSchedulingIgnoredDuringExecution:\n      nodeSelectorTerms:\n"
		for _, t := range terms {
			s += "      " + t
		}
		return s
	}
	preferred := func(nodeSelector string, terms ...string) string {
		s := "nodeSelector: " + nodeSelector + "\naffinity:\n  nodeAffinity:\n    preferredDuringSchedulingIgnoredDuringExecution:\n"
		for _, t := range terms {
			s += "    - {weight: 1, preference: {" + t[2:len(t)-1] + "}}\n"
		}
		return s
	}

	tests := []struct {
		name    string
		cluster bool // false: manifests without Nodes
		spec    string
		risky   bool
		want    []string
	}{
		{"BROKEN parent hides every child", true, required("{zone: typo}", zoneA, master, empty), false,
			[]string{"BROKEN node-affinity Deployment/shop/w " + reqAff}},
		{"INFO parent hides INFO children, keeps static verdicts", false, required("", zoneA, master, empty), false,
			[]string{
				"INFO node-affinity Deployment/shop/w " + reqAff,
				"RISKY upgrade-label-removed Deployment/shop/w " + term("1"),
				"RISKY node-affinity Deployment/shop/w " + term("2"),
			}},
		{"RISKY upgrade parent hides the same upgrade check, keeps a dead term", true, required("{beta.kubernetes.io/os: linux}", zoneA, zoneTypo), false,
			[]string{
				"RISKY upgrade-label-deprecated Deployment/shop/w " + reqAff,
				"RISKY node-affinity Deployment/shop/w " + term("1"),
			}},
		{"RISKY single-match parent hides nothing", true, required("", zoneA, zoneTypo, master), true,
			[]string{
				"RISKY node-affinity Deployment/shop/w " + reqAff,
				"RISKY node-affinity Deployment/shop/w " + term("1"),
				"RISKY upgrade-label-removed Deployment/shop/w " + term("2"),
			}},
		{"no parent finding hides nothing", true, required("", zoneA, zoneTypo, master), false,
			[]string{
				"RISKY node-affinity Deployment/shop/w " + term("1"),
				"RISKY upgrade-label-removed Deployment/shop/w " + term("2"),
			}},
		{"BROKEN nodeSelector hides preferred terms", true, preferred("{zone: typo}", zoneTypo, master), false,
			[]string{"BROKEN node-selector Deployment/shop/w " + ns}},
		{"INFO nodeSelector keeps a preferred removed label", false, preferred("{zone: a}", zoneA, master), false,
			[]string{
				"INFO node-selector Deployment/shop/w " + ns,
				"RISKY upgrade-label-removed Deployment/shop/w " + prefAff + "[1].preference",
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			y := deploy("w", "shop", "{app: w}", tt.spec)
			var inv *inventory.Inventory
			if tt.cluster {
				inv = testutil.Cluster(t, node+y)
			} else {
				inv = testutil.Manifests(t, y)
			}
			expect(t, run(t, inv, resolve.Options{Risky: tt.risky, Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()}), tt.want...)
		})
	}
}
