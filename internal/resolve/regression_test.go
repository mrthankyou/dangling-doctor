package resolve_test

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// Regression tests for bugs found in review. Each names the bug it covers.

func TestRegressionPreferredTermUnderStaticUpgradeRuleIsRisky(t *testing.T) {
	y := deploy("rr", "kube-system", "{app: rr}", `
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]}}`)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "", "1.24"), Changes: upgrade.Default()}),
		"RISKY upgrade-label-removed Deployment/kube-system/rr spec.template.spec.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].preference")
}

func TestRegressionDeprecatedLabelsOffline(t *testing.T) {
	y := deploy("web", "shop", "{app: web}", `nodeSelector: {beta.kubernetes.io/os: linux}`)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "", "1.30"), Changes: upgrade.Default()}),
		"RISKY upgrade-label-deprecated Deployment/shop/web spec.template.spec.nodeSelector")
}

func TestRegressionEmptyNodeSelectorTerms(t *testing.T) {
	const req = "Deployment/shop/web spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"
	tests := []struct {
		name, spec string
		want       []string
		offline    []string // extra findings with manifests only (no Nodes to resolve the rest)
	}{
		{"only an empty term", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{}]`, []string{"BROKEN node-affinity " + req}, nil},
		{"empty matchExpressions list", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: []}]`, []string{"BROKEN node-affinity " + req}, nil},
		{"one empty term among good ones", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{}, {matchExpressions: [{key: zone, operator: In, values: [a]}]}]`,
			[]string{"RISKY node-affinity " + req + ".nodeSelectorTerms[0]"},
			[]string{"INFO node-affinity " + req}},
		{"empty preferred term is a no-op", `
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution: [{weight: 1, preference: {}}]`, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Even offline, without Nodes, an empty term is certainly broken.
			for _, inv := range []string{"cluster", "manifests"} {
				y := deploy("web", "shop", "{app: web}", tt.spec)
				if inv == "cluster" {
					expect(t, run(t, testutil.Cluster(t, nodes+y), resolve.Options{}), tt.want...)
				} else {
					expect(t, run(t, testutil.Manifests(t, y), resolve.Options{}), append(append([]string{}, tt.want...), tt.offline...)...)
				}
			}
		})
	}
}

func TestRegressionNullPodAffinitySelector(t *testing.T) {
	const p = "Deployment/shop/web spec.template.spec.affinity."
	y := nodes + deploy("web", "shop", "{app: web}", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone}]
    preferredDuringSchedulingIgnoredDuringExecution: [{weight: 1, podAffinityTerm: {topologyKey: zone}}]
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone}]`)
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN pod-affinity "+p+"podAffinity.requiredDuringSchedulingIgnoredDuringExecution[0].labelSelector")
}

func TestRegressionGtLtOnlyInNodeAffinity(t *testing.T) {
	y := nodes + `
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: pdb, namespace: shop}
spec: {selector: {matchExpressions: [{key: replicas, operator: Gt, values: ["1"]}]}}
` + deploy("web", "shop", "{app: web}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchFields: [{key: metadata.name, operator: Exists}]}]`)
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN selector-parse-error Deployment/shop/web spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0]",
		"BROKEN selector-parse-error PodDisruptionBudget/shop/pdb spec.selector")
}

func TestRegressionIngressToExternalNameService(t *testing.T) {
	y := nodes + `
apiVersion: v1
kind: Service
metadata: {name: ext, namespace: shop}
spec: {type: ExternalName, externalName: api.example.com}
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: ing, namespace: shop}
spec:
  defaultBackend: {service: {name: ext, port: {number: 443}}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}))
}

func TestRegressionUnlistedNamespacesWithNamespaceSelector(t *testing.T) {
	y := deploy("web", "shop", "{app: web}", "") + `
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: np, namespace: shop}
spec:
  podSelector: {}
  ingress: [{from: [{namespaceSelector: {matchLabels: {team: a}}, podSelector: {matchLabels: {app: x}}}]}]
`
	inv := testutil.Cluster(t, y)
	inv.Unlisted[model.NamespaceGK] = "list is forbidden"
	fs := findings(t, inv, resolve.Options{})
	if len(fs) != 1 || fs[0].Severity != model.Info || !strings.Contains(fs[0].Reason, "Namespace objects, which could not be read") {
		t.Errorf("want one INFO finding, got %+v", fs)
	}
}

func TestRegressionPartiallyListedKinds(t *testing.T) {
	// Pods could only be listed in "shop" (cluster-wide LIST forbidden).
	y := nodes + `
apiVersion: v1
kind: Pod
metadata: {name: web, namespace: shop, labels: {app: web}}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
---
apiVersion: v1
kind: Service
metadata: {name: typo, namespace: shop}
spec: {selector: {app: wbe}}
` + deploy("api", "shop", "{app: api}", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
    - {topologyKey: zone, namespaces: [other], labelSelector: {matchLabels: {app: db}}}
volumes: [{name: s, secret: {secretName: in-shop}}]`)
	inv := testutil.Cluster(t, y)
	inv.Partial[model.PodGK] = "shop"
	inv.Partial[model.SecretGK] = "shop"
	got := run(t, inv, resolve.Options{})
	expect(t, got,
		// Inside the listed namespace a miss is still a real miss...
		"BROKEN secret-ref Deployment/shop/api spec.template.spec.volumes[0].secret.secretName",
		"BROKEN service-selector Service/shop/typo spec.selector",
		// ...outside it, it cannot be judged.
		"INFO pod-affinity Deployment/shop/api spec.template.spec.affinity.podAffinity.requiredDuringSchedulingIgnoredDuringExecution[0].labelSelector",
	)
}
