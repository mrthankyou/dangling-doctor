package resolve_test

import (
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// Regression tests for the sixth review pass.

const prefAff = "spec.template.spec.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution"

// Manifests: an unchecked (INFO) nodeSelector parent hid the preferred
// term's static upgrade finding.
func TestRegressionInfoParentKeepsStaticUpgradeChild(t *testing.T) {
	y := deploy("rr", "kube-system", "{app: rr}", `
nodeSelector: {kubernetes.io/os: linux}
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]}}`)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()}),
		"INFO node-selector Deployment/kube-system/rr spec.template.spec.nodeSelector",
		"RISKY upgrade-label-removed Deployment/kube-system/rr "+prefAff+"[0].preference")
}

// --risky made the parent RISKY ("matches only one node") and that hid a
// dead term under the same check id.
func TestRegressionRiskyParentKeepsDeadTerm(t *testing.T) {
	y := "apiVersion: v1\nkind: Node\nmetadata: {name: n1, labels: {zone: a}}\n" + deploy("web", "shop", "{app: web}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
      - matchExpressions: [{key: zone, operator: In, values: [a]}]
      - matchExpressions: [{key: zone, operator: In, values: [typo]}]`)
	inv := testutil.Cluster(t, y)
	expect(t, run(t, inv, resolve.Options{}), "RISKY node-affinity Deployment/shop/web "+reqAff+".nodeSelectorTerms[1]")
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{Risky: true}),
		"RISKY node-affinity Deployment/shop/web "+reqAff,
		"RISKY node-affinity Deployment/shop/web "+reqAff+".nodeSelectorTerms[1]")
}

// PVs that could not be read cannot vouch for a class either way.
func TestRegressionUnlistedPVsAreNotChecked(t *testing.T) {
	inv := testutil.Cluster(t, `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: manual}`)
	inv.Unlisted[model.PVGK] = "forbidden"
	expect(t, run(t, inv, resolve.Options{}), "INFO storageclass-ref PersistentVolumeClaim/shop/data spec.storageClassName")
}

// An int label value in a template dropped all of its labels.
func TestRegressionNonStringTemplateLabel(t *testing.T) {
	y := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web, version: 2}}
    spec: {containers: [{name: c, image: x}]}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}))
}

// A controller that is not a workload (an operator's custom resource) does
// not stand in for its Deployment's template.
func TestRegressionNonWorkloadOwnerKeepsTemplate(t *testing.T) {
	y := `
apiVersion: monitoring.coreos.com/v1
kind: Prometheus
metadata: {name: main, namespace: shop}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
  ownerReferences: [{apiVersion: monitoring.coreos.com/v1, kind: Prometheus, name: main, controller: true, uid: u}]
spec:
  replicas: 0
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: x}]}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}))
}

// ReplicationController templates are pods too.
func TestRegressionReplicationControllerTemplate(t *testing.T) {
	y := `
apiVersion: v1
kind: ReplicationController
metadata: {name: web, namespace: shop}
spec:
  selector: {app: web}
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: x}]}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
`
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{}))
}

// Old ownerReferences say extensions/v1beta1 for a Deployment now served
// under apps: the old ReplicaSet still belongs to it.
func TestRegressionLegacyOwnerGroup(t *testing.T) {
	y := deploy("web", "shop", "{app: web, track: stable}", "") + `
---
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: web-old
  namespace: shop
  ownerReferences: [{apiVersion: extensions/v1beta1, kind: Deployment, name: web, controller: true, uid: u}]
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

// networking.k8s.io/v1beta1 Ingresses use serviceName/servicePort.
func TestRegressionV1beta1Ingress(t *testing.T) {
	y := `
apiVersion: networking.k8s.io/v1beta1
kind: Ingress
metadata: {name: old, namespace: shop}
spec:
  backend: {serviceName: gone, servicePort: 80}
  rules: [{http: {paths: [{path: /, backend: {serviceName: gone2, servicePort: web}}]}}]
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN ingress-backend Ingress/shop/old spec.backend",
		"BROKEN ingress-backend Ingress/shop/old spec.rules[0].http.paths[0].backend")
}
