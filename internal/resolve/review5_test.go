package resolve_test

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// Regression tests for the fifth review pass.

const (
	reqAff  = "spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"
	cp123   = "apiVersion: v1\nkind: Node\nmetadata: {name: cp, labels: {node-role.kubernetes.io/master: \"\", node-role.kubernetes.io/control-plane: \"\", beta.kubernetes.io/os: linux}}\n"
	twoTerm = `
nodeSelector: {beta.kubernetes.io/os: linux}
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
      - matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]
      - matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: Exists}]`
)

// A RISKY (deprecated) parent hid the child's upgrade-label-removed.
func TestRegressionOnlyBrokenParentsHideChildren(t *testing.T) {
	inv := testutil.Cluster(t, cp123+deploy("web", "shop", "{app: web}", twoTerm))
	expect(t, run(t, inv, resolve.Options{Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()}),
		"RISKY upgrade-label-deprecated Deployment/shop/web "+reqAff,
		"RISKY upgrade-label-removed Deployment/shop/web "+reqAff+".nodeSelectorTerms[0]")
}

// The template of an old ReplicaSet (scaled to 0) is not a live pod.
func TestRegressionOldReplicaSetTemplateIsNotATarget(t *testing.T) {
	y := deploy("web", "shop", "{app: web, track: stable}", "") + `
---
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: web-old
  namespace: shop
  ownerReferences: [{apiVersion: apps/v1, kind: Deployment, name: web, controller: true, uid: u}]
spec:
  replicas: 0
  selector: {matchLabels: {app: web, track: canary}}
  template:
    metadata: {labels: {app: web, track: canary}}
    spec: {containers: [{name: c, image: x}]}
---
apiVersion: v1
kind: Service
metadata: {name: canary, namespace: shop}
spec: {selector: {app: web, track: canary}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}), "BROKEN service-selector Service/shop/canary spec.selector")
}

// One Node manifest turned the static upgrade BROKEN into INFO.
func TestRegressionNodeManifestKeepsStaticUpgradeRule(t *testing.T) {
	y := "apiVersion: v1\nkind: Node\nmetadata: {name: n1}\n" +
		deploy("rr", "kube-system", "{app: rr}", "nodeSelector: {node-role.kubernetes.io/master: \"\"}")
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()}),
		"BROKEN upgrade-label-removed Deployment/kube-system/rr spec.template.spec.nodeSelector")
}

// Manifests: a namespace without a Namespace manifest may carry the label.
func TestRegressionUnknownNamespacesInManifests(t *testing.T) {
	y := "apiVersion: v1\nkind: Namespace\nmetadata: {name: frontend, labels: {tier: web}}\n" +
		deploy("proxy", "edge", "{app: proxy}", "") + `
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: np, namespace: frontend}
spec:
  podSelector: {}
  ingress:
  - from: [{namespaceSelector: {matchLabels: {tier: web}}, podSelector: {matchLabels: {app: proxy}}}]
`
	got := run(t, testutil.Manifests(t, y), resolve.Options{})
	if len(got) != 1 || !strings.HasPrefix(got[0], "INFO ") {
		t.Errorf("want one INFO, got %v", got)
	}
}

// An empty term must not hide the other terms' required keys.
func TestRegressionEmptyTermKeepsRequiredKeys(t *testing.T) {
	y := deploy("rr", "kube-system", "{app: rr}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{}, {matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]}]`)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()}),
		"BROKEN upgrade-label-removed Deployment/kube-system/rr "+reqAff)
}

// --risky: anti-affinity and spread selectors are meant to match only the
// workload itself.
func TestRegressionRiskyIgnoresSelfMatchingSpread(t *testing.T) {
	y := nodes + deploy("web", "shop", "{app: web}", `
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
    - {labelSelector: {matchLabels: {app: web}}, topologyKey: kubernetes.io/hostname}
topologySpreadConstraints:
- {maxSkew: 1, topologyKey: zone, whenUnsatisfiable: DoNotSchedule, labelSelector: {matchLabels: {app: web}}}`) + `
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{Risky: true}),
		"RISKY service-selector Service/shop/web spec.selector")
}

// A parse error in one required term left nodeSelector and preferred terms unchecked.
func TestRegressionParseErrorDoesNotStopNodeChecks(t *testing.T) {
	y := nodes + deploy("web", "shop", "{app: web}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: zone, operator: Bogus}]}]
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: pool, operator: In, values: [tpu]}]}}`)
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN selector-parse-error Deployment/shop/web "+reqAff+".nodeSelectorTerms[0]",
		"RISKY node-affinity Deployment/shop/web spec.template.spec.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].preference")
}
