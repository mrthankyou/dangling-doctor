package resolve_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/extract"
	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// run extracts and resolves, returning "SEVERITY check Owner fieldPath".
func run(t *testing.T, inv *inventory.Inventory, opts resolve.Options) []string {
	t.Helper()
	fs := resolve.Resolve(inv, extract.Builtin(inv), opts)
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s %s %s %s", f.Severity, f.Check, f.Ref.Owner.ID(), f.Ref.FieldPath))
	}
	sort.Strings(out)
	return out
}

func findings(t *testing.T, inv *inventory.Inventory, opts resolve.Options) []model.Finding {
	t.Helper()
	return resolve.Resolve(inv, extract.Builtin(inv), opts)
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const nodes = `
apiVersion: v1
kind: Node
metadata: {name: cp, labels: {node-role.kubernetes.io/control-plane: "", kubernetes.io/os: linux, zone: a}}
---
apiVersion: v1
kind: Node
metadata: {name: w1, labels: {kubernetes.io/os: linux, zone: b, pool: gpu}}
---
apiVersion: v1
kind: Namespace
metadata: {name: default}
---
apiVersion: v1
kind: Namespace
metadata: {name: shop, labels: {team: shop}}
---
`

func deploy(name, ns, labels, extraSpec string) string {
	return fmt.Sprintf(`
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: %s, namespace: %s}
spec:
  selector: {matchLabels: %s}
  template:
    metadata: {labels: %s}
    spec:
      containers: [{name: c, image: nginx}]
%s`, name, ns, labels, labels, indent(extraSpec, "      "))
}

func indent(s, pre string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i := range lines {
		lines[i] = pre + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestSelectorChecks(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{"service selector matches", deploy("web", "shop", "{app: web}", "") + `
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}, ports: [{port: 80}]}`, nil},
		{"service selector typo", deploy("web", "shop", "{app: web}", "") + `
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: wbe}, ports: [{port: 80}]}`,
			[]string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"service selector in wrong namespace", deploy("web", "default", "{app: web}", "") + `
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}`,
			[]string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"service without selector is skipped", `
apiVersion: v1
kind: Service
metadata: {name: manual, namespace: shop}
spec: {ports: [{port: 80}]}`, nil},
		{"ExternalName service is skipped", `
apiVersion: v1
kind: Service
metadata: {name: ext, namespace: shop}
spec: {type: ExternalName, externalName: example.com, selector: {app: nothing}}`, nil},
		{"workload selector does not match its template", `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: webb}}
    spec: {containers: [{name: c, image: nginx}]}`,
			[]string{"BROKEN workload-selector Deployment/shop/web spec.selector"}},
		{"workload selector with expressions matches", `
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: shop}
spec:
  selector: {matchExpressions: [{key: app, operator: In, values: [db, cache]}]}
  template:
    metadata: {labels: {app: db}}
    spec: {containers: [{name: c, image: pg}]}`, nil},
		{"job without selector is fine", `
apiVersion: batch/v1
kind: Job
metadata: {name: once, namespace: shop}
spec:
  template:
    metadata: {labels: {app: once}}
    spec: {restartPolicy: Never, containers: [{name: c, image: busybox}]}`, nil},
		{"invalid selector operator", `
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: agent, namespace: shop}
spec:
  selector: {matchExpressions: [{key: app, operator: Equals, values: [agent]}]}
  template:
    metadata: {labels: {app: agent}}
    spec: {containers: [{name: c, image: agent}]}`,
			[]string{"BROKEN selector-parse-error DaemonSet/shop/agent spec.selector"}},
		{"pdb selector", deploy("web", "shop", "{app: web}", "") + `
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: good, namespace: shop}
spec: {minAvailable: 1, selector: {matchLabels: {app: web}}}
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: bad, namespace: shop}
spec: {minAvailable: 1, selector: {matchLabels: {app: api}}}`,
			[]string{"BROKEN pdb-selector PodDisruptionBudget/shop/bad spec.selector"}},
		{"topology spread", deploy("web", "shop", "{app: web}", `
topologySpreadConstraints:
- {maxSkew: 1, topologyKey: zone, whenUnsatisfiable: DoNotSchedule, labelSelector: {matchLabels: {app: web}}}
- {maxSkew: 1, topologyKey: zone, whenUnsatisfiable: DoNotSchedule, labelSelector: {matchLabels: {app: wbe}}}`),
			[]string{"BROKEN topology-spread Deployment/shop/web spec.template.spec.topologySpreadConstraints[1].labelSelector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, nodes+"\n---\n"+tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

func TestNetworkPolicy(t *testing.T) {
	base := nodes + deploy("web", "shop", "{app: web}", "") + "\n---\n" + deploy("db", "default", "{app: db}", "")
	tests := []struct {
		name, spec string
		want       []string
	}{
		{"pod selector matches", `podSelector: {matchLabels: {app: web}}`, nil},
		{"empty pod selector selects all", `podSelector: {}`, nil},
		{"pod selector matches nothing", `podSelector: {matchLabels: {app: api}}`,
			[]string{"BROKEN netpol-pod-selector NetworkPolicy/shop/np spec.podSelector"}},
		{"ingress peer pod selector, same namespace", `
podSelector: {}
ingress: [{from: [{podSelector: {matchLabels: {app: db}}}]}]`,
			[]string{"BROKEN netpol-pod-selector NetworkPolicy/shop/np spec.ingress[0].from[0].podSelector"}},
		{"namespace selector matches nothing", `
podSelector: {}
ingress: [{from: [{namespaceSelector: {matchLabels: {team: nobody}}}]}]`,
			[]string{"BROKEN netpol-namespace-selector NetworkPolicy/shop/np spec.ingress[0].from[0].namespaceSelector"}},
		{"namespace selector by metadata.name", `
podSelector: {}
egress: [{to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}}]}]`, nil},
		{"combined peer: pods exist only in another namespace", `
podSelector: {}
ingress: [{from: [{namespaceSelector: {matchLabels: {team: shop}}, podSelector: {matchLabels: {app: db}}}]}]`,
			[]string{"BROKEN netpol-pod-selector NetworkPolicy/shop/np spec.ingress[0].from[0]"}},
		{"combined peer matches", `
podSelector: {}
ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: default}}, podSelector: {matchLabels: {app: db}}}]}]`, nil},
		{"combined peer: namespace selector matches nothing", `
podSelector: {}
ingress: [{from: [{namespaceSelector: {matchLabels: {team: nobody}}, podSelector: {matchLabels: {app: db}}}]}]`,
			[]string{"BROKEN netpol-namespace-selector NetworkPolicy/shop/np spec.ingress[0].from[0]"}},
		{"empty namespace selector means every namespace", `
podSelector: {}
ingress: [{from: [{namespaceSelector: {}, podSelector: {matchLabels: {app: db}}}]}]`, nil},
		{"ipBlock is skipped", `
podSelector: {}
egress: [{to: [{ipBlock: {cidr: 10.0.0.0/8}}]}]`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			y := base + "\n---\napiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: np, namespace: shop}\nspec:\n" + indent(tt.spec, "  ")
			expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}), tt.want...)
		})
	}
}

func TestNodeScheduling(t *testing.T) {
	const p = "spec.template.spec."
	tests := []struct {
		name, spec string
		want       []string
	}{
		{"nodeSelector matches", `nodeSelector: {pool: gpu}`, nil},
		{"nodeSelector matches nothing", `nodeSelector: {pool: tpu}`,
			[]string{"BROKEN node-selector Deployment/shop/web " + p + "nodeSelector"}},
		{"nodeSelector parts each match, but no node has both", `nodeSelector: {pool: gpu, zone: a}`,
			[]string{"BROKEN node-selector Deployment/shop/web " + p + "nodeSelector"}},
		{"required affinity matches", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: zone, operator: In, values: [a, b]}]}]`, nil},
		{"required affinity matches nothing", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: zone, operator: In, values: [c]}]}]`,
			[]string{"BROKEN node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"}},
		{"nodeSelector and affinity each match, together nothing", `
nodeSelector: {pool: gpu}
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: zone, operator: In, values: [a]}]}]`,
			[]string{"BROKEN node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"}},
		{"one dead OR'd term is risky", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
      - {matchExpressions: [{key: zone, operator: In, values: [a]}]}
      - {matchExpressions: [{key: zone, operator: In, values: [z]}]}`,
			[]string{"RISKY node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[1]"}},
		{"all terms dead: one finding, not one per term", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
      - {matchExpressions: [{key: zone, operator: In, values: [nowhere]}]}
      - {matchExpressions: [{key: zone, operator: In, values: [z]}]}`,
			[]string{"BROKEN node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"}},
		{"matchFields by node name", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchFields: [{key: metadata.name, operator: In, values: [w9]}]}]`,
			[]string{"BROKEN node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"}},
		{"preferred term matching nothing is risky", `
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: pool, operator: In, values: [tpu]}]}}`,
			[]string{"RISKY node-affinity Deployment/shop/web " + p + "affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].preference"}},
		{"preferred term not repeated when the nodeSelector is already broken", `
nodeSelector: {pool: tpu}
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: pool, operator: In, values: [tpu]}]}}`,
			[]string{"BROKEN node-selector Deployment/shop/web " + p + "nodeSelector"}},
		{"bad operator in a term", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: cpus, operator: Gt, values: [lots]}]}]`,
			[]string{"BROKEN selector-parse-error Deployment/shop/web " + p + "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, nodes+deploy("web", "shop", "{app: web}", tt.spec)), resolve.Options{}), tt.want...)
		})
	}
}

func TestPodAffinity(t *testing.T) {
	const p = "spec.template.spec.affinity."
	base := nodes + deploy("db", "default", "{app: db}", "")
	tests := []struct {
		name, spec string
		want       []string
	}{
		{"self anti-affinity matches its own template", `
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone, labelSelector: {matchLabels: {app: web}}}]`, nil},
		{"affinity to pods only in another namespace", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone, labelSelector: {matchLabels: {app: db}}}]`,
			[]string{"BROKEN pod-affinity Deployment/shop/web " + p + "podAffinity.requiredDuringSchedulingIgnoredDuringExecution[0].labelSelector"}},
		{"namespaces list finds them", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone, namespaces: [default], labelSelector: {matchLabels: {app: db}}}]`, nil},
		{"empty namespaceSelector means every namespace", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone, namespaceSelector: {}, labelSelector: {matchLabels: {app: db}}}]`, nil},
		{"namespaceSelector matches nothing", `
affinity:
  podAffinity:
    requiredDuringSchedulingIgnoredDuringExecution: [{topologyKey: zone, namespaceSelector: {matchLabels: {team: none}}, labelSelector: {matchLabels: {app: db}}}]`,
			[]string{"BROKEN pod-affinity Deployment/shop/web " + p + "podAffinity.requiredDuringSchedulingIgnoredDuringExecution[0].labelSelector"}},
		{"preferred anti-affinity matching nothing is risky", `
affinity:
  podAntiAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 10, podAffinityTerm: {topologyKey: zone, labelSelector: {matchLabels: {app: ghost}}}}`,
			[]string{"RISKY pod-anti-affinity Deployment/shop/web " + p + "podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].podAffinityTerm.labelSelector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, base+"\n---\n"+deploy("web", "shop", "{app: web}", tt.spec)), resolve.Options{}), tt.want...)
		})
	}
}

func TestNameReferences(t *testing.T) {
	const p = "spec.template.spec."
	have := `
apiVersion: v1
kind: Secret
metadata: {name: creds, namespace: shop}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: settings, namespace: shop}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: web, namespace: shop}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}
---
apiVersion: scheduling.k8s.io/v1
kind: PriorityClass
metadata: {name: high}
value: 1000
---
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: gvisor}
handler: runsc
---
apiVersion: v1
kind: Secret
metadata: {name: creds, namespace: default}
`
	tests := []struct {
		name, spec string
		want       []string
	}{
		{"everything exists", `
serviceAccountName: web
priorityClassName: high
runtimeClassName: gvisor
imagePullSecrets: [{name: creds}]
volumes:
- {name: a, secret: {secretName: creds}}
- {name: b, configMap: {name: settings}}
- {name: c, persistentVolumeClaim: {claimName: data}}
- name: d
  projected: {sources: [{secret: {name: creds}}, {configMap: {name: settings}}, {serviceAccountToken: {path: t}}]}`, nil},
		{"missing secret volume", `volumes: [{name: a, secret: {secretName: nope}}]`,
			[]string{"BROKEN secret-ref Deployment/shop/web " + p + "volumes[0].secret.secretName"}},
		{"optional secret volume is skipped", `volumes: [{name: a, secret: {secretName: nope, optional: true}}]`, nil},
		{"optional false is still checked", `volumes: [{name: a, secret: {secretName: nope, optional: false}}]`,
			[]string{"BROKEN secret-ref Deployment/shop/web " + p + "volumes[0].secret.secretName"}},
		{"missing configmap volume", `volumes: [{name: a, configMap: {name: nope}}]`,
			[]string{"BROKEN configmap-ref Deployment/shop/web " + p + "volumes[0].configMap.name"}},
		{"missing pvc", `volumes: [{name: a, persistentVolumeClaim: {claimName: nope}}]`,
			[]string{"BROKEN pvc-ref Deployment/shop/web " + p + "volumes[0].persistentVolumeClaim.claimName"}},
		{"projected sources", `
volumes:
- name: a
  projected: {sources: [{secret: {name: nope}}, {configMap: {name: nope, optional: true}}, {configMap: {name: nope2}}]}`,
			[]string{
				"BROKEN secret-ref Deployment/shop/web " + p + "volumes[0].projected.sources[0].secret.name",
				"BROKEN configmap-ref Deployment/shop/web " + p + "volumes[0].projected.sources[2].configMap.name",
			}},
		{"env valueFrom and envFrom", `
containers:
- name: c
  image: x
  env:
  - {name: A, valueFrom: {secretKeyRef: {name: nope, key: k}}}
  - {name: B, valueFrom: {configMapKeyRef: {name: nope, key: k, optional: true}}}
  - {name: C, valueFrom: {configMapKeyRef: {name: settings, key: k}}}
  - {name: D, valueFrom: {fieldRef: {fieldPath: metadata.name}}}
  envFrom: [{secretRef: {name: creds}}, {configMapRef: {name: nope}}]
initContainers:
- name: i
  image: x
  envFrom: [{secretRef: {name: init-secret}}]`,
			[]string{
				"BROKEN secret-ref Deployment/shop/web " + p + "containers[0].env[0].valueFrom.secretKeyRef.name",
				"BROKEN configmap-ref Deployment/shop/web " + p + "containers[0].envFrom[1].configMapRef.name",
				"BROKEN secret-ref Deployment/shop/web " + p + "initContainers[0].envFrom[0].secretRef.name",
			}},
		{"secret in another namespace does not count", `imagePullSecrets: [{name: creds}]`, nil},
		{"missing image pull secret", `imagePullSecrets: [{name: regcred}]`,
			[]string{"RISKY secret-ref Deployment/shop/web " + p + "imagePullSecrets[0].name"}},
		{"volume plugin secrets", `
volumes:
- {name: a, csi: {driver: d, nodePublishSecretRef: {name: csi-creds}}}
- {name: b, cephfs: {monitors: [m], secretRef: {name: ceph-creds}}}
- {name: c, azureFile: {secretName: azure-creds, shareName: s}}
- {name: d, ephemeral: {volumeClaimTemplate: {spec: {storageClassName: fast, accessModes: [ReadWriteOnce], resources: {requests: {storage: 1Gi}}}}}}`,
			[]string{
				"BROKEN secret-ref Deployment/shop/web " + p + "volumes[0].csi.nodePublishSecretRef.name",
				"BROKEN secret-ref Deployment/shop/web " + p + "volumes[1].cephfs.secretRef.name",
				"BROKEN secret-ref Deployment/shop/web " + p + "volumes[2].azureFile.secretName",
				"BROKEN storageclass-ref Deployment/shop/web " + p + "volumes[3].ephemeral.volumeClaimTemplate.spec.storageClassName",
			}},
		{"missing service account", `serviceAccountName: robot`,
			[]string{"BROKEN serviceaccount-ref Deployment/shop/web " + p + "serviceAccountName"}},
		{"deprecated serviceAccount field", `serviceAccount: robot`,
			[]string{"BROKEN serviceaccount-ref Deployment/shop/web " + p + "serviceAccount"}},
		{"implicit objects", `
serviceAccountName: default
priorityClassName: system-node-critical
volumes: [{name: a, configMap: {name: kube-root-ca.crt}}]`, nil},
		{"missing priority and runtime class", `
priorityClassName: urgent
runtimeClassName: kata`,
			[]string{
				"BROKEN priorityclass-ref Deployment/shop/web " + p + "priorityClassName",
				"BROKEN runtimeclass-ref Deployment/shop/web " + p + "runtimeClassName",
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := tt.spec
			if !strings.Contains(spec, "containers:") {
				spec += "\ncontainers: [{name: c, image: nginx}]"
			}
			y := nodes + have + `
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
` + indent(spec, "      ")
			expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}), tt.want...)
		})
	}
}

func TestStorageClass(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"class exists", `
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: fast}
provisioner: x
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: fast}`, nil},
		{"class missing", `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: fast}`,
			[]string{"BROKEN storageclass-ref PersistentVolumeClaim/shop/data spec.storageClassName"}},
		{"empty class means no class", `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: ""}`, nil},
		{"no class field uses the default", `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {}`, nil},
		{"static provisioning: a PV carries the class", `
apiVersion: v1
kind: PersistentVolume
metadata: {name: pv1}
spec: {storageClassName: manual, capacity: {storage: 1Gi}}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: manual}`, nil},
		{"bound claims are skipped", `
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: data, namespace: shop}
spec: {storageClassName: deleted-class}
status: {phase: Bound}`, nil},
		{"statefulset volumeClaimTemplates", `
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: shop}
spec:
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec: {containers: [{name: c, image: pg}]}
  volumeClaimTemplates:
  - metadata: {name: data}
    spec: {storageClassName: ssd}`,
			[]string{"BROKEN storageclass-ref StatefulSet/shop/db spec.volumeClaimTemplates[0].spec.storageClassName"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, nodes+"\n---\n"+tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

func TestIngress(t *testing.T) {
	svc := `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec:
  ports: [{name: http, port: 80}, {port: 9090}]
---
apiVersion: networking.k8s.io/v1
kind: IngressClass
metadata: {name: nginx}
spec: {controller: k8s.io/ingress-nginx}
`
	ing := func(backend string, extra string) string {
		return `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: ing, namespace: shop}
spec:
` + extra + `
  rules:
  - host: example.com
    http:
      paths:
      - path: /
        pathType: Prefix
        backend: ` + backend
	}
	const path = "spec.rules[0].http.paths[0].backend.service"
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"port by number", ing("{service: {name: web, port: {number: 9090}}}", ""), nil},
		{"port by name", ing("{service: {name: web, port: {name: http}}}", ""), nil},
		{"missing service", ing("{service: {name: api, port: {number: 80}}}", ""),
			[]string{"BROKEN ingress-backend Ingress/shop/ing " + path}},
		{"wrong port number", ing("{service: {name: web, port: {number: 8080}}}", ""),
			[]string{"BROKEN ingress-backend Ingress/shop/ing " + path}},
		{"wrong port name", ing("{service: {name: web, port: {name: https}}}", ""),
			[]string{"BROKEN ingress-backend Ingress/shop/ing " + path}},
		{"resource backend is skipped", ing("{resource: {apiGroup: k8s.example.com, kind: Bucket, name: static}}", ""), nil},
		{"default backend", ing("{service: {name: web, port: {number: 80}}}", "  defaultBackend: {service: {name: gone, port: {number: 80}}}"),
			[]string{"BROKEN ingress-backend Ingress/shop/ing spec.defaultBackend.service"}},
		{"ingress class exists", ing("{service: {name: web, port: {number: 80}}}", "  ingressClassName: nginx"), nil},
		{"ingress class missing", ing("{service: {name: web, port: {number: 80}}}", "  ingressClassName: traefik"),
			[]string{"BROKEN ingressclass-ref Ingress/shop/ing spec.ingressClassName"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, nodes+svc+"\n---\n"+tt.yaml), resolve.Options{}), tt.want...)
		})
	}

	inv := testutil.Cluster(t, nodes+svc+"\n---\n"+ing("{service: {name: web, port: {number: 8080}}}", ""))
	fs := findings(t, inv, resolve.Options{})
	if len(fs) != 1 || !strings.Contains(fs[0].Reason, "80/http, 9090") {
		t.Errorf("the reason should list the ports the Service has: %+v", fs)
	}
}

func TestRoleBindings(t *testing.T) {
	y := nodes + `
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: reader, namespace: shop}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: view}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: ok-role, namespace: shop}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: reader}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: ok-clusterrole, namespace: shop}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: view}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: role-other-ns, namespace: default}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: reader}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: missing}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: edit-typo}
---
apiVersion: v1
kind: ServiceAccount
metadata: {name: bot, namespace: shop}
imagePullSecrets: [{name: regcred}]
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN rolebinding-roleref RoleBinding/default/role-other-ns roleRef",
		"BROKEN rolebinding-roleref ClusterRoleBinding/missing roleRef",
		"RISKY secret-ref ServiceAccount/shop/bot imagePullSecrets[0].name",
	)
}

func TestControllerDeduplication(t *testing.T) {
	// A Deployment, its ReplicaSet and three pods all reference a missing
	// Secret: that is one finding, on the Deployment.
	y := nodes + deploy("web", "shop", "{app: web}", `volumes: [{name: a, secret: {secretName: nope}}]`)
	y += `
---
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: web-1
  namespace: shop
  ownerReferences: [{apiVersion: apps/v1, kind: Deployment, name: web, controller: true}]
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers: [{name: c, image: nginx}]
      volumes: [{name: a, secret: {secretName: nope}}]
`
	for i := 0; i < 3; i++ {
		y += fmt.Sprintf(`
---
apiVersion: v1
kind: Pod
metadata:
  name: web-1-%d
  namespace: shop
  labels: {app: web}
  ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: web-1, controller: true}]
spec:
  containers: [{name: c, image: nginx}]
  volumes: [{name: a, secret: {secretName: nope}}]
status: {phase: Running}
`, i)
	}
	y += `
---
apiVersion: v1
kind: Pod
metadata: {name: standalone, namespace: shop}
spec:
  containers: [{name: c, image: nginx}]
  volumes: [{name: a, secret: {secretName: nope}}]
---
apiVersion: v1
kind: Pod
metadata: {name: finished, namespace: shop}
spec:
  containers: [{name: c, image: nginx}]
  volumes: [{name: a, secret: {secretName: nope}}]
status: {phase: Succeeded}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN secret-ref Deployment/shop/web spec.template.spec.volumes[0].secret.secretName",
		"BROKEN secret-ref Pod/shop/standalone spec.volumes[0].secret.secretName",
	)
}

func TestCronJobTemplate(t *testing.T) {
	y := nodes + `
apiVersion: batch/v1
kind: CronJob
metadata: {name: nightly, namespace: shop}
spec:
  schedule: "0 0 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers: [{name: c, image: x, envFrom: [{secretRef: {name: backup-creds}}]}]
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN secret-ref CronJob/shop/nightly spec.jobTemplate.spec.template.spec.containers[0].envFrom[0].secretRef.name")
}

func TestRiskySingleMatch(t *testing.T) {
	y := nodes + deploy("web", "shop", "{app: web}", "") + `
---
apiVersion: v1
kind: Pod
metadata: {name: debug, namespace: shop, labels: {app: debug}}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
---
apiVersion: v1
kind: Service
metadata: {name: debug, namespace: shop}
spec: {selector: {app: debug}}
`
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}))
	// A Deployment with many replicas is still one distinct match.
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{Risky: true}),
		"RISKY service-selector Service/shop/debug spec.selector",
		"RISKY service-selector Service/shop/web spec.selector",
	)
}

func TestOfflineModeSeverity(t *testing.T) {
	// Manifests alone: app objects that are missing are BROKEN, cluster
	// infrastructure is INFO, and --assume-external silences kinds.
	y := `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      nodeSelector: {pool: gpu}
      priorityClassName: high
      containers: [{name: c, image: x, envFrom: [{secretRef: {name: creds}}, {configMapRef: {name: cfg}}]}]
`
	inv := testutil.Manifests(t, y)
	expect(t, run(t, inv, resolve.Options{}),
		"BROKEN configmap-ref Deployment/default/web spec.template.spec.containers[0].envFrom[1].configMapRef.name",
		"BROKEN secret-ref Deployment/default/web spec.template.spec.containers[0].envFrom[0].secretRef.name",
		"INFO node-selector Deployment/default/web spec.template.spec.nodeSelector",
		"INFO priorityclass-ref Deployment/default/web spec.template.spec.priorityClassName",
	)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{AssumeExternal: map[string]bool{"secret": true}}),
		"BROKEN configmap-ref Deployment/default/web spec.template.spec.containers[0].envFrom[1].configMapRef.name",
		"INFO node-selector Deployment/default/web spec.template.spec.nodeSelector",
		"INFO priorityclass-ref Deployment/default/web spec.template.spec.priorityClassName",
	)
	// The same manifests against a whole cluster: everything is BROKEN.
	expect(t, run(t, testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN configmap-ref Deployment/default/web spec.template.spec.containers[0].envFrom[1].configMapRef.name",
		"BROKEN node-selector Deployment/default/web spec.template.spec.nodeSelector",
		"BROKEN priorityclass-ref Deployment/default/web spec.template.spec.priorityClassName",
		"BROKEN secret-ref Deployment/default/web spec.template.spec.containers[0].envFrom[0].secretRef.name",
	)
}

func TestUnlistedKindsAreInfo(t *testing.T) {
	inv := testutil.Cluster(t, nodes+deploy("web", "shop", "{app: web}", `volumes: [{name: a, secret: {secretName: creds}}]`))
	inv.Unlisted[model.SecretGK] = "list is forbidden"
	fs := findings(t, inv, resolve.Options{})
	if len(fs) != 1 || fs[0].Severity != model.Info || !strings.Contains(fs[0].Reason, "forbidden") {
		t.Errorf("a kind that could not be listed must give INFO, got %+v", fs)
	}
}

func plan(t *testing.T, current, target string) *upgrade.Plan {
	t.Helper()
	tv, err := upgrade.ParseVersion(target)
	if err != nil {
		t.Fatal(err)
	}
	p := &upgrade.Plan{Target: tv, Changes: upgrade.Default()}
	if current != "" {
		cv, err := upgrade.ParseVersion(current)
		if err != nil {
			t.Fatal(err)
		}
		p.Current = &cv
	}
	return p
}

func TestUpgradeSimulation(t *testing.T) {
	// A 1.23 cluster: the control-plane node carries both labels.
	cluster123 := `
apiVersion: v1
kind: Node
metadata: {name: cp, labels: {node-role.kubernetes.io/master: "", node-role.kubernetes.io/control-plane: "", beta.kubernetes.io/os: linux, kubernetes.io/os: linux}}
---
apiVersion: v1
kind: Node
metadata: {name: w1, labels: {beta.kubernetes.io/os: linux, kubernetes.io/os: linux}}
`
	onMaster := deploy("rr", "kube-system", "{app: rr}", `nodeSelector: {node-role.kubernetes.io/master: ""}`)
	onCP := deploy("rr", "kube-system", "{app: rr}", `nodeSelector: {node-role.kubernetes.io/control-plane: ""}`)
	onBeta := deploy("rr", "kube-system", "{app: rr}", `nodeSelector: {beta.kubernetes.io/os: linux}`)
	eitherRole := deploy("rr", "kube-system", "{app: rr}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
      - {matchExpressions: [{key: node-role.kubernetes.io/master, operator: Exists}]}
      - {matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: Exists}]}`)
	const ns = "Deployment/kube-system/rr spec.template.spec.nodeSelector"

	tests := []struct {
		name, yaml string
		plan       *upgrade.Plan
		want       []string
	}{
		{"no upgrade check: works today", cluster123 + onMaster, nil, nil},
		{"Reddit: 1.23 → 1.24 breaks the master selector", cluster123 + onMaster, plan(t, "1.23", "1.24"),
			[]string{"BROKEN upgrade-label-removed " + ns}},
		{"unknown current version also counts", cluster123 + onMaster, plan(t, "", "1.24"),
			[]string{"BROKEN upgrade-label-removed " + ns}},
		{"upgrade that skips 1.24 entirely", cluster123 + onMaster, plan(t, "1.22", "1.28"),
			[]string{"BROKEN upgrade-label-removed " + ns}},
		{"upgrade that stays below 1.24", cluster123 + onMaster, plan(t, "1.22", "1.23"), nil},
		{"already past 1.24: the label is applied by hand and survives", cluster123 + onMaster, plan(t, "1.25", "1.26"), nil},
		{"the replacement label is fine", cluster123 + onCP, plan(t, "1.23", "1.24"), nil},
		{"selector that accepts either label survives", cluster123 + eitherRole, plan(t, "1.23", "1.24"),
			// Only the dead term is reported, as RISKY: the pod still schedules.
			[]string{"RISKY upgrade-label-removed Deployment/kube-system/rr spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0]"}},
		{"deprecated label is risky", cluster123 + onBeta, plan(t, "1.23", "1.24"),
			[]string{"RISKY upgrade-label-deprecated " + ns}},
		{"deprecated label without --target-version is fine", cluster123 + onBeta, nil, nil},
		{"modern cluster: already broken, with a hint", nodes + onMaster, nil,
			[]string{"BROKEN node-selector " + ns}},
		{"downgrade target: no simulation", cluster123 + onMaster, plan(t, "1.30", "1.24"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Cluster(t, tt.yaml), resolve.Options{Plan: tt.plan, Changes: upgrade.Default()}), tt.want...)
		})
	}

	fs := findings(t, testutil.Cluster(t, cluster123+onMaster), resolve.Options{Plan: plan(t, "1.23", "1.24"), Changes: upgrade.Default()})
	want := "matches 1 node today but none after upgrading to 1.24: label node-role.kubernetes.io/master is removed in Kubernetes 1.24, use node-role.kubernetes.io/control-plane"
	if len(fs) != 1 || fs[0].Reason != want || fs[0].Matches != 1 {
		t.Errorf("reason = %+v\nwant %q", fs, want)
	}
	fs = findings(t, testutil.Cluster(t, nodes+onMaster), resolve.Options{Changes: upgrade.Default()})
	if len(fs) != 1 || !strings.Contains(fs[0].Reason, "was removed in Kubernetes 1.24, use node-role.kubernetes.io/control-plane") {
		t.Errorf("a broken selector on a removed label should carry the rename hint: %+v", fs)
	}
}

func TestUpgradeStaticRule(t *testing.T) {
	// Manifests only, no Nodes: the static rule still catches the label.
	y := deploy("rr", "kube-system", "{app: rr}", `nodeSelector: {node-role.kubernetes.io/master: ""}`)
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Plan: plan(t, "", "1.24"), Changes: upgrade.Default()}),
		"BROKEN upgrade-label-removed Deployment/kube-system/rr spec.template.spec.nodeSelector")
	// Without a plan it is only INFO (nodes are unknown).
	expect(t, run(t, testutil.Manifests(t, y), resolve.Options{Changes: upgrade.Default()}),
		"INFO node-selector Deployment/kube-system/rr spec.template.spec.nodeSelector")
	// A selector that excludes the label is not affected.
	y2 := deploy("rr", "kube-system", "{app: rr}", `
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms: [{matchExpressions: [{key: node-role.kubernetes.io/master, operator: DoesNotExist}]}]`)
	expect(t, run(t, testutil.Manifests(t, y2), resolve.Options{Plan: plan(t, "", "1.24"), Changes: upgrade.Default()}),
		"INFO node-affinity Deployment/kube-system/rr spec.template.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution")
}

func TestSortOrder(t *testing.T) {
	y := nodes + `
apiVersion: v1
kind: Service
metadata: {name: b, namespace: shop}
spec: {selector: {app: nothing}}
---
apiVersion: v1
kind: Service
metadata: {name: a, namespace: shop}
spec: {selector: {app: nothing}}
` + deploy("web", "shop", "{app: web}", `
affinity:
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
    - {weight: 1, preference: {matchExpressions: [{key: pool, operator: In, values: [tpu]}]}}`)
	fs := findings(t, testutil.Cluster(t, y), resolve.Options{})
	var got []string
	for _, f := range fs {
		got = append(got, string(f.Severity)+" "+f.Ref.Owner.ID())
	}
	want := []string{"BROKEN Service/shop/a", "BROKEN Service/shop/b", "RISKY Deployment/shop/web"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}
