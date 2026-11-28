package resolve_test

import (
	"fmt"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// Manifests-mode heuristics must not hide mistakes the manifests prove.
func TestRegressionElsewhereKeepsProvenMistakes(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"Service in the wrong namespace", `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
` + deploy("web", "default", "{app: web}", ""), []string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"a custom resource that shares a name is not an operator", `
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: web, namespace: shop}
spec: {secretName: web-tls}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web, tier: fronted}}
` + deploy("web", "shop", "{app: web, tier: frontend}", ""), []string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"strimzi cluster label still names its operator", `
apiVersion: kafka.strimzi.io/v1beta2
kind: Kafka
metadata: {name: events, namespace: kafka}
---
apiVersion: v1
kind: Service
metadata: {name: bootstrap, namespace: kafka}
spec: {selector: {strimzi.io/cluster: events, strimzi.io/kind: Kafka}}
` + deploy("web", "kafka", "{app: web}", ""), []string{"INFO service-selector Service/kafka/bootstrap spec.selector"}},
		{"alertmanager label still names its operator", `
apiVersion: monitoring.coreos.com/v1
kind: Alertmanager
metadata: {name: main, namespace: monitoring}
---
apiVersion: v1
kind: Service
metadata: {name: am, namespace: monitoring}
spec: {selector: {app.kubernetes.io/name: alertmanager, alertmanager: main}}
` + deploy("web", "monitoring", "{app: web}", ""), []string{"INFO service-selector Service/monitoring/am spec.selector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Manifests(t, tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

func svc(name, ns, sel string) string {
	return "apiVersion: v1\nkind: Service\nmetadata: {name: " + name + ", namespace: " + ns + "}\nspec: {selector: " + sel + "}\n---\n"
}

func TestRegressionReview7(t *testing.T) {
	const crAdmin = `
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: gitops}
rules: [{apiGroups: ["*"], resources: ["*"], verbs: ["*"]}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: gitops}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: gitops}
subjects: [{kind: ServiceAccount, name: ctrl, namespace: gitops}]
---
`
	const namedOnly = `
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: one, namespace: shop}
rules: [{apiGroups: [""], resources: [secrets], resourceNames: [x], verbs: [create, get]}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: one, namespace: shop}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: one}
subjects: [{kind: ServiceAccount, name: s}]
---
`
	secretUser := deploy("web", "shop", "{app: web}", "volumes: [{name: s, secret: {secretName: db-pasword}}]")
	vol := "spec.template.spec.volumes[0].secret.secretName"
	pdb := func(apiVersion, spec string) string {
		return "apiVersion: " + apiVersion + "\nkind: PodDisruptionBudget\nmetadata: {name: p, namespace: shop}\nspec: " + spec + "\n---\n"
	}
	tests := []struct {
		name    string
		cluster bool
		yaml    string
		want    []string
	}{
		{"PDB without a selector protects nothing", false, pdb("policy/v1", "{minAvailable: 1}") + deploy("web", "shop", "{app: web}", ""),
			[]string{"BROKEN pdb-selector PodDisruptionBudget/shop/p spec.selector"}},
		{"policy/v1beta1 empty selector matches no pods", false, pdb("policy/v1beta1", "{minAvailable: 1, selector: {}}") + deploy("web", "shop", "{app: web}", ""),
			[]string{"BROKEN pdb-selector PodDisruptionBudget/shop/p spec.selector"}},
		{"policy/v1 empty selector matches every pod", false, pdb("policy/v1", "{minAvailable: 1, selector: {}}") + deploy("web", "shop", "{app: web}", ""), nil},
		{"extensions/v1beta1 Deployment is a workload", false, svc("web", "shop", "{app: web}") + `
apiVersion: extensions/v1beta1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: x, envFrom: [{configMapRef: {name: nope}}]}]}
`, []string{"BROKEN configmap-ref Deployment/shop/web spec.template.spec.containers[0].envFrom[0].configMapRef.name"}},
		{"finished Job is not checked", true, `
apiVersion: batch/v1
kind: Job
metadata: {name: migrate, namespace: shop}
spec:
  template:
    spec: {restartPolicy: Never, containers: [{name: c, image: x, envFrom: [{secretRef: {name: gone}}]}]}
status: {conditions: [{type: Complete, status: "True"}]}
`, nil},
		{"old ReplicaSet of an unlisted Rollout runs nothing", true, svc("old", "shop", "{rev: old}") + rolloutRS("web-1", "1", 0, "old", "web-config-old") + "---\n" + rolloutRS("web-2", "2", 1, "new", ""),
			[]string{"BROKEN service-selector Service/shop/old spec.selector"}},
		{"a Rollout scaled to zero keeps its newest template", true, svc("web", "shop", "{rev: new}") + rolloutRS("web-1", "1", 0, "old", "web-config-old") + "---\n" + rolloutRS("web-2", "2", 0, "new", ""), nil},
		{"wildcard admin role does not hide typos", false, crAdmin + secretUser, []string{"BROKEN secret-ref Deployment/shop/web " + vol}},
		{"resourceNames cannot create", false, namedOnly + secretUser, []string{"BROKEN secret-ref Deployment/shop/web " + vol}},
		{"custom resource without a CRD gets the default namespace", false, svc("web", "default", "{app: web}") + `
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata: {name: web}
spec:
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: x}]}
`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := testutil.Manifests(t, tt.yaml)
			if tt.cluster {
				inv = testutil.Cluster(t, tt.yaml)
			}
			expect(t, run(t, inv, resolve.Options{}), tt.want...)
		})
	}
}

// Mirror pods name their Node as controller; they are separate pods.
func TestRegressionMirrorPodsAreNotOneGroup(t *testing.T) {
	pod := func(name string) string {
		return "apiVersion: v1\nkind: Pod\nmetadata: {name: " + name + ", namespace: kube-system, labels: {tier: control-plane}, ownerReferences: [{apiVersion: v1, kind: Node, name: cp, uid: u, controller: true}]}\nspec: {containers: [{name: c, image: x}]}\n---\n"
	}
	y := "apiVersion: v1\nkind: Node\nmetadata: {name: cp}\n---\n" + pod("etcd-cp") + pod("kube-apiserver-cp") + svc("cp", "kube-system", "{tier: control-plane}")
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{Risky: true}))
}

// A CronJob's pods are known only from its template; if CronJobs could
// not be listed, a selector for them is not checked.
func TestRegressionUnlistedWorkloadKind(t *testing.T) {
	inv := testutil.Cluster(t, svc("nightly", "shop", "{job: nightly}")+deploy("web", "shop", "{app: web}", ""))
	inv.Unlisted[model.CronJobGK] = "list is forbidden"
	expect(t, run(t, inv, resolve.Options{}), "INFO service-selector Service/shop/nightly spec.selector")
}

// A deprecated preferred term is reported even under a deprecated nodeSelector.
func TestRegressionDeprecatedChildNamingOtherLabel(t *testing.T) {
	const node = "apiVersion: v1\nkind: Node\nmetadata: {name: n1, labels: {beta.kubernetes.io/os: linux, failure-domain.beta.kubernetes.io/zone: a}}\n---\n"
	y := node + deploy("w", "shop", "{app: w}", "nodeSelector: {beta.kubernetes.io/os: linux}\naffinity:\n  nodeAffinity:\n    preferredDuringSchedulingIgnoredDuringExecution:\n    - {weight: 1, preference: {matchExpressions: [{key: failure-domain.beta.kubernetes.io/zone, operator: In, values: [a]}]}}\n")
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{Plan: plan(t, "1.29", "1.30"), Changes: upgrade.Default()}),
		"RISKY upgrade-label-deprecated Deployment/shop/w spec.template.spec.nodeSelector",
		"RISKY upgrade-label-deprecated Deployment/shop/w "+prefAff+"[0].preference")
}

// An older ClusterRole without replicationcontrollers must not make every
// pod-selector miss INFO: the pods of running workloads are listed.
func TestRegressionUnlistedRCKeepsBroken(t *testing.T) {
	inv := testutil.Cluster(t, svc("web", "shop", "{app: wbe}")+deploy("web", "shop", "{app: web}", ""))
	inv.Unlisted[model.RCGK] = "list is forbidden"
	expect(t, run(t, inv, resolve.Options{}), "BROKEN service-selector Service/shop/web spec.selector")
}

func rolloutRS(name, rev string, replicas int, label, cm string) string {
	env := ""
	if cm != "" {
		env = ", envFrom: [{configMapRef: {name: " + cm + "}}]"
	}
	return fmt.Sprintf(`apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: %s
  namespace: shop
  annotations: {rollout.argoproj.io/revision: "%s"}
  ownerReferences: [{apiVersion: argoproj.io/v1alpha1, kind: Rollout, name: web, uid: u, controller: true}]
spec:
  replicas: %d
  selector: {matchLabels: {rev: %s}}
  template:
    metadata: {labels: {rev: %s}}
    spec: {containers: [{name: c, image: x%s}]}
`, name, rev, replicas, label, label, env)
}

func TestRegressionReview8(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"RabbitmqCluster named by app.kubernetes.io/name", `
apiVersion: rabbitmq.com/v1beta1
kind: RabbitmqCluster
metadata: {name: mq, namespace: shop}
---
` + svc("mq", "shop", "{app.kubernetes.io/name: mq}") + deploy("web", "shop", "{app: web}", ""),
			[]string{"INFO service-selector Service/shop/mq spec.selector"}},
		{"a ServiceMonitor named after the app is not an operator", `
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: web, namespace: shop}
---
` + svc("web", "shop", "{app.kubernetes.io/name: web, tier: fronted}") + deploy("web", "shop", "{app.kubernetes.io/name: web, tier: frontend}", ""),
			[]string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"empty resourceNames means every name", `
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: gen, namespace: shop}
rules: [{apiGroups: [""], resources: [secrets], resourceNames: [], verbs: [create]}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: gen, namespace: shop}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: gen}
subjects: [{kind: ServiceAccount, name: gen}]
---
` + deploy("web", "shop", "{app: web}", "volumes: [{name: s, secret: {secretName: tls}}]"),
			[]string{"INFO secret-ref Deployment/shop/web spec.template.spec.volumes[0].secret.secretName"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Manifests(t, tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}
