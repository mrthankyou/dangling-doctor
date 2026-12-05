# dangling-doctor — Design (v1, draft for approval)

Status: **Implemented (v1).** Approved 2026-11-24. Section 13 lists where the implementation differs from the draft.

## 1. What it does

Finds every *reference* in a cluster or set of manifests (label selectors and name references) and reports those that resolve to nothing today, or will resolve to nothing after a Kubernetes upgrade (`--target-version`).

```
Source(s) ──► Inventory ──► Extractors ──► []Reference ──► Resolver ──► []Finding ──► Suppress ──► Reporter
 live/files/   indexed        built-in +      (owner, path,    (+ upgrade      severity,     annotation   table/json/
 snapshot      objects        CRD rules        selector/name)   simulation)     reason        + file       sarif, exit code
```

## 2. Packages

```
cmd/kubectl-dangling_doctor/         main.go – cobra root: `kubectl-dangling_doctor [check]`, `snapshot`, `rules lint`, `version`
internal/source/              Load objects into an Inventory
  live.go                     discovery + dynamic/metadata clients, paginated LIST once per kind
  files.go                    files, dirs (recursive *.yaml|*.yml|*.json), stdin ("-"), multi-doc, List kinds
  snapshot.go                 read/write snapshot JSON
internal/inventory/           In-memory store: by GVK → ns → name; label index (key → value → objects) for
                              Pods, Nodes, Namespaces + "virtual pods" from workload templates (see §5)
internal/selector/
  k8s.go                      matchLabels / matchExpressions / map selectors / node selector terms → Matcher
  calico/                     lexer + recursive-descent parser for Calico selector syntax → Matcher
internal/refs/                Reference model + built-in extractors (PodSpec walker, Service, NetPol, PDB, …)
internal/rules/               CRD rule engine: load YAML rule files, JSONPath extraction, build References
internal/upgrade/             embedded label-change data (go:embed) + inventory simulation
internal/resolve/             Reference + Inventory → Finding (counts matches, applies severity)
internal/suppress/            `dangling.io/ignore` annotation + `.dangling-ignore` file
internal/report/              table (text/tabwriter), json, sarif (hand-written structs, SARIF 2.1.0)
rules/                        calico.yaml, cilium.yaml, README.md (how to write rules)
data/k8s-label-changes.yaml   rename/removal data per version (embedded, overridable with --label-changes)
deploy/clusterrole.yaml       minimal read-only RBAC
plugins/krew/dangling-doctor.yaml    Krew manifest
test/golden/                  offline-mode inputs + expected outputs
test/integration/             build tag `integration`; drives kind OR minikube (see §10)
```

## 3. Core model

```go
type Reference struct {
    Check      string          // check id, e.g. "service-selector", "secret-ref", "calico-bgppeer-node-selector"
    Owner      ObjRef          // GVK + ns + name of the object holding the reference
    FieldPath  string          // e.g. spec.template.spec.volumes[2].secret.secretName
    Target     TargetSpec      // GroupKind, namespace scope (same ns / all / listed / namespaceSelector)
    Selector   Matcher         // set for selector refs (k8s or calico)  — exactly one of Selector/Name
    Name       string          // set for name refs
    Port       *intstr         // Ingress backend port
    Soft       bool            // "preferred" terms: a miss does not block anything (see §4 severity)
    Source     *SourcePos      // file + line (offline mode) for SARIF
}
type Finding struct { Reference; Severity (BROKEN|RISKY|INFO); Matches int; Reason string }
```

`Matcher` is an interface (`Matches(labels map[string]string) bool`, `String()`, `RequiredKeys() []string`) so k8s and Calico selectors share the resolver and the upgrade simulator. `RequiredKeys()` returns the label keys that **must be present** for any match: keys under `!has()`, `DoesNotExist` or `notin` are not included, and under `||` a key counts only if every branch requires it.

## 4. Checks (v1)

| Check id | Reference | Target |
|---|---|---|
| `service-selector` | Service.spec.selector (skipped if empty → manual Endpoints, and for ExternalName) | Pods, same ns |
| `workload-selector` | Deploy/STS/DS/RS/Job spec.selector (skipped when absent, e.g. Jobs in manifests) | **own** pod template labels (in-object) |
| `netpol-pod-selector`, `netpol-namespace-selector` | policy podSelector; ingress/egress peers. A peer with both selectors is evaluated as one combined match (pods matching X inside namespaces matching Y). `ipBlock` is skipped | Pods / Namespaces |
| `pdb-selector` | PDB.spec.selector | Pods, same ns |
| `node-selector`, `node-affinity` | nodeSelector and nodeAffinity, evaluated together (see below) | Nodes |
| `pod-affinity`, `pod-anti-affinity` | labelSelector (+ namespaces / namespaceSelector) | Pods |
| `topology-spread` | topologySpreadConstraints.labelSelector | Pods, same ns |
| `serviceaccount-ref`, `secret-ref`, `configmap-ref` | volumes, projected volumes, env/envFrom, imagePullSecrets (pods and ServiceAccounts), serviceAccountName | same ns |
| `pvc-ref`, `storageclass-ref`, `priorityclass-ref`, `runtimeclass-ref`, `ingressclass-ref` | pod volumes, PVC storageClassName, pod spec fields, ingressClassName | |
| `ingress-backend` | rules[].http.paths[].backend + defaultBackend: Service exists **and** port (number or name) exists on it. `resource` backends are skipped | Services |
| `rolebinding-roleref` | RoleBinding/ClusterRoleBinding roleRef | Role (same ns) / ClusterRole |
| `upgrade-label-removed`, `upgrade-label-deprecated` | selectors affected by the target version | (see §7) |
| `<rule id>` | CRD rules from rule files | per rule |

**Severity**

- **BROKEN** — the reference resolves to nothing: zero matches, a missing object, or a label the target version removes.
- **RISKY** — it works, but only just. There are two sources:
  - *Single match:* exactly one distinct match. This check is off by default and is turned on with `--risky`. "Distinct" means pods are grouped by their top-level controller, so a 10-replica Deployment counts as 1.
  - *Always shown:* a dead part that does not block anything (a `preferred` affinity term matching nothing, or one dead term among several OR'd required terms), and deprecated labels under `--target-version`.
- **INFO** — unresolved: the data given is not enough to decide (see §8). Never affects the exit code.

**Node scheduling.** A pod needs a node that satisfies `nodeSelector` AND at least one required `nodeSelectorTerm`. The check is therefore made on the combination: if no node satisfies the whole expression → BROKEN, even when each part matches some node on its own. One dead term among several → RISKY. `matchFields` (`metadata.name`) and the `Gt`/`Lt` operators are supported.

**Things that are skipped or handled specially**

- Empty selectors (`{}` = "match all") are not dangling. Calico `all()` likewise.
- `optional: true` refs. `storageClassName: ""` (explicitly no class).
- **Key existence is not checked.** `secretKeyRef` / `configMapKeyRef` verify that the object exists, not that the key is in it, because Secret and ConfigMap data is never fetched (§5).
- **StorageClass:** a PVC's class is satisfied by a StorageClass of that name **or** by any PersistentVolume carrying the same `storageClassName` (static provisioning uses class names with no StorageClass object). PVCs that are already Bound are skipped.
- **Finished pods** (phase Succeeded/Failed) are ignored both as owners and as targets.
- **Implicit objects** are never reported: the `default` ServiceAccount, the `kube-root-ca.crt` ConfigMap, the `system-cluster-critical` and `system-node-critical` PriorityClasses.
- **De-duplication:** pods owned by a controller are checked through the controller's template, not one by one. A missing Secret used by a 500-replica Deployment is one finding, not 500.

## 5. Inventory and performance

- **Live:** discovery → a single paginated LIST (`limit=500`) per kind. Kinds are listed in parallel (bounded to 8) and `managedFields` are dropped while loading. Secrets and ConfigMaps go through the **metadata-only client** (`PartialObjectMetadata`), so their data is never fetched, held in memory or written to a snapshot. CRD kinds come from discovery and are listed only when a loaded rule needs them.
- **Permissions:** if a LIST is forbidden, the tool prints a warning and reports the references to that kind as INFO "unresolved". It does not abort.
- **Label index:** for Pods, Nodes and Namespaces the store keeps `key → value → []obj`. Each selector is evaluated against the smallest candidate set from one of its required `key=value` pairs, falling back to a full scan when it has none. Target for 10k pods and about 2k selectors: under 1 s of matching. A benchmark is included.
- **Virtual pods:** pod templates in Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs and CronJobs are added as pod-like targets in the workload's namespace. Without this, offline mode (where there are no running Pods) would report every Service as BROKEN. Live mode also benefits: a Deployment scaled to 0 still "matches". A virtual pod and the real pods of the same controller count as one distinct match.

## 6. CRD rule format (`rules/*.yaml`, loaded with `--rules <file|dir>`, built-in set embedded)

```yaml
apiVersion: dangling.io/v1alpha1
kind: RuleSet
metadata: { name: calico }
rules:
  - id: calico-bgppeer-node-selector
    description: BGPPeer.spec.nodeSelector must select at least one Node
    resource:
      groups: [crd.projectcalico.org, projectcalico.org]   # same objects, two API groups
      kind: BGPPeer                                        # any served version
      scope: Cluster                                       # Cluster | Namespaced (needed offline)
    path: "{.spec.nodeSelector}"         # k8s JSONPath; may yield several values (e.g. list items)
    syntax: calico                       # calico | k8s-labelselector | k8s-matchlabels
    target: { kind: Node }               # {group, kind}; namespaced targets add scope: same|all
    emptyMeans: all                      # all (skip) | none (BROKEN)
    severity: broken
```

When a rule names several groups, live mode lists the first group the cluster serves, so the same object is not reported twice.

Shipped Calico rules:
- **Calico** (field names checked against the Calico 3.33 reference docs):
  - BGPPeer `nodeSelector` and `peerSelector` → Nodes; `localWorkloadSelector` → Pods.
  - IPPool `nodeSelector` → Nodes (default `all()`, skipped); `namespaceSelector` → Namespaces.
  - BGPPeer name references: `node` → Node, `filters[*]` → BGPFilter.
  - Calico matches node selectors against its own Node resources, whose labels mirror the Kubernetes node labels in the usual Kubernetes-datastore setup; the rules assume that setup.
- **Calico BGPConfiguration:** the spec asks for a `nodeSelector` rule, but the resource has no selector field in Calico 3.33. Per-node configuration is done by name: an object called `node.<nodename>` applies to that node. The shipped rule is therefore a name reference: a BGPConfiguration named `node.X` with no Node `X` → BROKEN (`default` is skipped).

To cover those name references, a rule can be `type: name` instead of the default `type: selector`:

```yaml
  - id: calico-bgpconfiguration-node
    type: name
    resource: { groups: [crd.projectcalico.org, projectcalico.org], kind: BGPConfiguration, scope: Cluster }
    path: "{.metadata.name}"
    nameRegex: '^node\.(.+)$'            # optional; capture group 1 is the target name, non-matching values are skipped
    target: { kind: Node }
```

Other shipped rules:
- **Cilium:** CiliumNetworkPolicy (same namespace) and CiliumClusterwideNetworkPolicy (all namespaces) `spec.endpointSelector` and `specs[*].endpointSelector` against Pods, with the `k8s:` / `any:` label-prefix normalisation; CiliumNodeConfig `spec.nodeSelector` against Nodes. Selectors that use Cilium's own keys (`io.kubernetes.pod.namespace`, `reserved:*`, `io.cilium.k8s.namespace.labels.*`) cannot be judged from pod labels alone and are reported as INFO "unresolved".

**Calico parser:** a hand-written lexer and recursive-descent parser for `all()`, `global()`, `has(k)`, `!has(k)`, `k == 'v'`, `k != 'v'`, `k in {'a','b'}`, `k not in {...}`, `k contains 'x'`, `k starts with 'x'`, `k ends with 'x'`, `!`, `&&`, `||` and parentheses, with Calico's precedence (`!` > `&&` > `||`). Both quote styles are accepted. Parse errors are reported as findings (`selector-parse-error`, BROKEN), not crashes.

## 7. Upgrade check (`--target-version 1.24`)

`data/k8s-label-changes.yaml` (embedded):

```yaml
- key: node-role.kubernetes.io/master
  kind: Node
  removedIn: "1.24"          # no longer applied by kubeadm
  replacement: node-role.kubernetes.io/control-plane
  action: removed            # removed → BROKEN; deprecated → RISKY
- { key: beta.kubernetes.io/os,   kind: Node, deprecatedIn: "1.14", replacement: kubernetes.io/os,   action: deprecated }
- { key: beta.kubernetes.io/arch, kind: Node, deprecatedIn: "1.14", replacement: kubernetes.io/arch, action: deprecated }
- { key: failure-domain.beta.kubernetes.io/zone,   kind: Node, deprecatedIn: "1.17", replacement: topology.kubernetes.io/zone,   action: deprecated }
- { key: failure-domain.beta.kubernetes.io/region, kind: Node, deprecatedIn: "1.17", replacement: topology.kubernetes.io/region, action: deprecated }
- { key: beta.kubernetes.io/instance-type, kind: Node, deprecatedIn: "1.17", replacement: node.kubernetes.io/instance-type, action: deprecated }
```

Versions are compared numerically (`1.9 < 1.24`). The current version is the server version in live mode, the recorded version in a snapshot, or `--current-version` (which also overrides the other two). The check has three parts, and each reference produces at most one finding:

1. **Simulation — when Nodes are known (live or snapshot).** Clone the Nodes and, for each `removed` change with `current < removedIn ≤ target`, delete the key. Then re-resolve every Node-targeted selector (built-in and CRD rules). A selector that goes from >0 to 0 matches → BROKEN `upgrade-label-removed`, with a reason such as *"matches 3 nodes today, 0 after 1.24: node-role.kubernetes.io/master is removed, use node-role.kubernetes.io/control-plane"*. The lower bound matters: if the cluster is already past `removedIn` and nodes still carry the label, someone applies it by hand and it will survive the upgrade.
2. **Static rule — when Nodes are not known (manifests only).** A selector whose `RequiredKeys()` contains a key removed at or before the target (and after `--current-version`, if given) → BROKEN `upgrade-label-removed`.
3. **Deprecated labels.** A selector requiring a key that is deprecated but still applied at the target version → RISKY `upgrade-label-deprecated`, naming the replacement.

Two details:
- If the target is not newer than the current version, the tool says so on stderr and the simulation changes nothing.
- **Hint on ordinary findings.** A node selector that already matches zero nodes is BROKEN through its normal check. If it requires a key from the data file, the reason adds the rename hint (*"node-role.kubernetes.io/master was removed in 1.24, use …/control-plane"*), with or without `--target-version`. This is what a modern cluster shows for the Reddit configuration.

## 8. Modes and what "missing" means in each

- **Live (default):** `--kubeconfig`, `--context`, `-n`. All namespaces are checked by default. `-n` limits which objects are *reported on*; targets are still loaded cluster-wide, because affinity and NetworkPolicy selectors cross namespaces. Uses get/list only. `deploy/clusterrole.yaml` gives get/list on the needed resources.
- **Offline:** `-f <file|dir|->` (repeatable, `-` = stdin, e.g. `helm template . | kubectl-dangling_doctor -f -`) plus an optional `--snapshot snap.json`.
  - Objects without `metadata.namespace` (usual in `helm template` output) get the `-n` value, or `default`.
  - Whether a kind is namespaced comes from a built-in table, CRD manifests in the input, the rule's `scope`, or the snapshot.
- **Snapshot:** `kubectl dangling-doctor snapshot > snap.json` writes the live inventory plus the server version, and records which kinds were listed, which could not be read, and which were looked for at all. A rule kind the snapshot never looked for (it was taken without that rule) is treated as unlisted, so references to it are INFO with a warning, not BROKEN. Secrets and ConfigMaps are metadata only, but other objects are stored in full (pod specs can carry literal env values), so a snapshot should be handled like `kubectl get -o yaml` output.

**Which misses are BROKEN.** Live mode and snapshots describe the whole cluster, so anything not found is BROKEN. Manifests alone describe only part of it, so:

| Target kind | Manifests only | With snapshot / live |
|---|---|---|
| Pods (incl. virtual), Services, Roles, ServiceAccounts, PVCs, ConfigMaps, Secrets | BROKEN when missing, unless the kind is in `--assume-external` | BROKEN |
| Cluster infrastructure: Nodes, Namespaces, StorageClass, PriorityClass, RuntimeClass, IngressClass, ClusterRole | INFO "unresolved" (unless the manifests contain the object) | BROKEN |

The upgrade static rule (§7) still applies to Node selectors in manifests-only mode.

## 9. Output, exit codes, suppressions

- **Output:** a table `SEVERITY | KIND/NAMESPACE/NAME | FIELD PATH | REFERENCE | REASON` by default; `-o json`; `-o sarif` (rule per check id, location = file + document line in offline mode).
- **Exit codes:** `0` clean, `1` BROKEN found (or RISKY with `--fail-on risky`, which implies `--risky`), `2` error. INFO never changes the exit code.
- **Suppressions:**
  - Annotation `dangling.io/ignore: "secret-ref,service-selector"` (or `"*"`) on the owning object.
  - `.dangling-ignore` (looked up in the current dir or set with `--ignore-file`), one rule per line: `<check-id|*> <Kind>/<namespace|*>/<name-glob> [field-path-glob]`, with `#` comments. Suppressed findings are counted in the summary and shown with `--show-suppressed`.

## 10. Testing plan

- **Unit (table-driven, stdlib `testing`):** every extractor and check, the Calico lexer/parser (valid, invalid and precedence cases), the k8s selector adapter, the rule loader, JSONPath extraction, upgrade version-range logic, suppression matching, and each reporter.
- **Golden:** `test/golden/<case>/{input/*.yaml, expected.txt, expected.json, expected.sarif}`, with `go test ./... -update` to regenerate. Cases include a clean app, a typo'd Service selector, a missing Secret or ConfigMap, `optional: true`, Ingress with a bad port, a Calico BGPPeer on the master label with `--target-version 1.24`, Cilium, suppressions, and a Helm-template stream on stdin.
- **Benchmark:** a synthetic inventory with 10k pods, 1k nodes and 2k selectors.
- **Integration (`-tags integration`):** `DANGLING_CLUSTER=kind|minikube|current`.
  - `kind`: creates and deletes its own cluster.
  - `minikube`: uses or starts the `minikube` profile. The test creates a namespace, a test CRD and one temporary node label, and removes all three at the end.
  - Steps:
    1. Install a minimal Calico-like BGPPeer CRD and apply a BGPPeer selecting `node-role.kubernetes.io/master`.
    2. Run with `--target-version 1.24` → BROKEN. On a current cluster no node has the label, so this comes from the normal check plus the rename hint.
    3. The real Reddit sequence: label the node `node-role.kubernetes.io/master`, run with `--current-version 1.23 --target-version 1.24` → BROKEN `upgrade-label-removed` ("matches 1 node today, 0 after 1.24"). Without `--target-version` the same BGPPeer is clean.
    4. Service selector typo → BROKEN.
    5. Pod with missing Secret → BROKEN.
    6. A clean namespace → exit 0.
    7. The snapshot round-trip gives the same findings offline.
  - I'll run this locally against **minikube**; kind is not installed here, but CI uses kind.
- **CI (GitHub Actions):** golangci-lint, `go test -race ./...`, the kind integration job, and goreleaser on tags. The release targets darwin/linux/windows × amd64/arm64. An example `dangling-pr.yaml` workflow runs offline mode on PRs and uploads SARIF.
- **docs/MANUAL-TESTING.md:** a step-by-step guide for testing by hand on minikube.

## 11. Dependencies (need your OK)

| Module | Why |
|---|---|
| `k8s.io/client-go`, `k8s.io/apimachinery`, `k8s.io/api` | discovery, dynamic + metadata clients, kubeconfig loading, label selectors, JSONPath, typed PodSpec decoding |
| `github.com/spf13/cobra` | CLI |
| `sigs.k8s.io/yaml` | YAML ↔ JSON for manifests and rule files (already a transitive dep of client-go) |

Everything else is stdlib (tabwriter, SARIF, the Calico parser). `k8s.io/cli-runtime` is left out: it pulls in a large tree for flags that client-go's `clientcmd` already covers. There's no testify, and no helm library: Helm output comes in through stdin.

## 12. Assumptions and open questions

1. **Offline misses** follow the table in §8. `--assume-external Secret,...` is the escape hatch for objects created outside Git (sealed secrets, External Secrets).
2. **A workload template counts as a match** for Service/PDB/NetPol selectors (virtual pods, §5).
3. **Deprecated-only beta labels** (`beta.kubernetes.io/os`, etc.) are RISKY under `--target-version`, not BROKEN, because they are still applied. The data file is easy to change.
4. **Node pools scaled to zero** (cluster autoscaler) make a valid `nodeSelector` match no node in live mode. That is reported as BROKEN; the suppressions in §9 are the answer for v1.
5. **SARIF locations** point to the line where the YAML document starts. Field-level line numbers are a v1.1 stretch goal.
6. **Out of scope for v1** (noted for later): tolerations of removed taints (e.g. the `node-role.kubernetes.io/master` taint), key existence inside Secrets/ConfigMaps, RoleBinding subjects, Calico/Cilium *policy* selectors beyond the listed ones, and Gateway API.
7. **Module path / repo:** `github.com/<owner>/dangling-doctor`. I need the owner.
8. The project dir is not a git repo yet. After approval I'll `git init` and commit in the build order from the spec.

## 13. Implementation notes (changes from the approved draft)

- **Development runs in the minikube VM.** You asked for dependencies to be handled inside a VM, so `hack/dev-vm.sh` runs a `golang` pod in minikube. All `go get`, builds, tests and lint happen there and the source is copied in with `tar`. The pod's ServiceAccount is cluster-admin on minikube so the integration test can create CRDs and label a node; `make vm-down` removes it.
- **Rule format additions:**
  - `type: name` and `nameRegex` (for BGPConfiguration `node.<name>` and BGPPeer `node` / `filters`).
  - `target.groups`, for targets served under several API groups.
  - `syntax: cilium`, for Cilium's `k8s:` / `any:` label prefixes.
  - `severity` and `emptyMeans` per rule.
- **Calico rules follow the Calico 3.33 reference.** BGPConfiguration has no selector, so it is checked by name. BGPPeer `localWorkloadSelector` and IPPool `namespaceSelector` were added.
- **Strict YAML.** Manifests with duplicate keys are rejected, as kubectl does. Objects without a string `metadata.name` (often an unquoted YAML 1.1 boolean such as `name: no`) are skipped with a warning.
- **Forbidden lists.** If a cluster-wide LIST of a namespaced kind is forbidden and `-n` is set, the tool retries in that namespace before falling back to INFO.
- **`-f` with `--snapshot`** reports only on the manifests; the snapshot is resolved against, not audited.
- **Upgrade findings on soft references.** A dead OR'd or preferred term is reported as `upgrade-label-removed` with severity RISKY.
- **Fixes from the fourth review (2026-11-26).** Calico `!all()` / `!global()` selectors are deliberate and not reported; selectors using Calico-generated `projectcalico.org/` labels are INFO. Manifests sharing a `generateName` are checked as `name*`, `name*2`, ... instead of replacing each other. Table cells collapse whitespace so multi-line selectors stay on one row. The distribution (k3s, RKE2) is also read from `--current-version`. A run where some kinds could not be read ends with a "results are incomplete" warning; the all-forbidden error suggests `-n`. Outside the code: `make lint` existed only in `.PHONY`; CI lint now covers the integration test; the example PR workflow runs the check once, uploads SARIF and fails on exit 1 only after uploading (exit 2 fails at once); a failed `kind create` deletes the half-created cluster.
- **Fixes from the fifth review (2026-11-27).** Only a BROKEN parent hides its children, and an INFO parent hides only children that need a lookup; a RISKY parent (deprecated label, single match) no longer hides a child's upgrade finding, and children repeating the parent's check are dropped. Templates of objects a controller owns (old ReplicaSets, a CronJob's Jobs) and of finished Jobs are no longer pod targets. A Node manifest no longer turns the static upgrade rule off. In manifests mode, a namespace-selector miss is INFO when matching pods exist in namespaces without a Namespace manifest. Empty required terms no longer hide the other terms' required keys. With `--risky`, anti-affinity and topology-spread selectors that match only their own workload are not reported. A parse error in one required term no longer stops the nodeSelector and preferred-term checks. Manifests: `--- {...}` documents are read, and `generateName` collisions account for the default namespace. Messages: plurals (`gateways`), natural field-path order, and upgrade reasons naming only labels the selector uses. New differential tests compare our label and node selector matching with apimachinery, the Calico parser with directly evaluated expression trees, and the label index with brute force.
- **Parent/child findings are one rule table** (`resolve.hides`, 2026-11-27), pinned by `TestParentChildMatrix` against real manifests: a BROKEN parent hides every child; an INFO parent hides INFO children; a RISKY upgrade parent hides children with the same upgrade check; other parents hide nothing.
- **Manifests mode trusts what the manifests show is made at runtime** (2026-11-27). Found by rendering ~45 public charts (`make charts`): of 34 BROKEN findings, 32 were false alarms in four patterns: Secrets created by certificate Jobs, pods created by operators, Services for `kube-system` control-plane pods, and bootstrap Roles. A miss is INFO when a bound Role/ClusterRole in the manifests lets a ServiceAccount create the target (Secrets; pods or workloads) in its namespace, when a pod selector requires a value naming a custom resource in the namespace under a key that names its kind or API group (`alertmanager: main`, `strimzi.io/cluster: events`; a Certificate `web` next to `app: web` does not count), when the manifests hold workloads but none in the searched namespace, and for the API server's bootstrap Roles. Custom resources with `spec.template.spec.containers` are pod templates. The cost: a typo in a Secret name or pod selector in such a namespace is INFO, not BROKEN, until checked with a snapshot. None of this applies when the selector matches pods in another namespace of the manifests: that is a proven wrong-namespace mistake, BROKEN, and the reason names where the pods are. The two remaining findings (PDBs in the gitea and Bitnami Kafka charts for components disabled by default) are real and listed as known in `hack/chart-corpus.sh`.
- **Seventh review** (2026-11-27). Fixed:
  - **Wrong verdicts:** PDBs with no or null selector (and `policy/v1beta1` with `{}`) protect nothing and are BROKEN. `extensions/v1beta1` Deployments, DaemonSets and ReplicaSets are workloads. Finished Jobs and old ReplicaSets scaled to 0 under any controller (even an unlisted Argo Rollout) are neither owners nor pod targets. Mirror pods are not grouped by their Node. Pod-selector misses are INFO when a workload kind could not be listed.
  - **Manifests heuristics:** wildcard-resource roles and `resourceNames` rules no longer count as creators. A deprecated-label child is hidden only when its reason equals the parent's.
  - **Rules:** `target.scope: same` is rejected for cluster-scoped targets and falls back to `all` for cluster-scoped owners. Calico `all()` is not "empty" for `emptyMeans: none`. The `projectcalico.org/` shortcut looks at label keys only. A name rule whose path yields a list is INFO, not silent. Rule target scopes feed manifest namespacing (`rules.Scopes`).
  - **Loading:** custom resources whose CRD is not in the input are namespaced (default namespace), instead of namespace "". Concatenated JSON/NDJSON, UTF-16 files and a BOM before `---` are read fully. Typed lists (`PodList`) give their items kind and apiVersion. `-f` input with no objects is an error (exit 2), not a clean result. Two manifests for one object give a warning.
  - **Not fixed:** `matchLabelKeys`/`mismatchLabelKeys` are ignored (missed findings only); rule field paths number found values (`#N`), not array indexes; Ingress TLS Secrets are not checked.
- **Eighth review** (2026-11-28), mostly of the seventh's changes:
  - **Pods of unlisted workload kinds:** only unlisted Jobs and CronJobs make pod-selector misses INFO; their pods may not be running. A forbidden ReplicationController list (a ClusterRole from before it was added) no longer turns every pod miss INFO.
  - **Old ReplicaSets:** a ReplicaSet scaled to zero is idle only when a sibling of the same controller runs or is a newer revision (revision annotation, then creation time). A Rollout scaled to zero keeps its newest template, as a Deployment does.
  - **Unknown custom resources:** when the loader assumes a namespace for one (`GuessedNamespace`), rules still search every namespace. Scope is decided by built-in kinds, then a CRD in the input, then snapshot objects, then rule files. Rule `target.scope: all` no longer implies a namespaced kind.
  - **Operator heuristic:** `app.kubernetes.io/name`, `app.kubernetes.io/instance` and `*cluster-name` also name an operator's resource (RabbitMQ, Zalando Postgres), except for kinds that sit next to an app and make no pods (ServiceMonitor, Certificate, routes, autoscalers, ...). `resourceNames: []` means every name.
  - **Legacy groups:** retired-group objects (`extensions/v1beta1`) are stored under their current group, so a manifest replaces the cluster's copy.
  - **Empty input:** the error lists why files were skipped, and an explicit empty List is valid input.
  - **Kept as is:** a selector that matches pods only in another namespace of the manifests stays BROKEN, even where an operator or creator heuristic would have said INFO. The manifests show those pods exist, just not where the selector looks.
- **Fixes from the sixth review (2026-11-27).** An INFO parent hides only children that come back INFO too, so a removed label in a preferred term is still reported in manifests mode. A RISKY parent drops a child with the same check only for upgrade checks; with `--risky`, a dead term under a parent that matches one node is still reported. A missing StorageClass is INFO when PersistentVolumes could not be read. Template labels with a non-string value no longer drop the whole label set. Only a controller with its own pod template (a Deployment, a CronJob) stands in for an owned object's template; an operator's custom resource does not. Owners are also looked up cluster-scoped, and `extensions` owner references resolve to `apps`. ReplicationControllers are workloads (the read-only role gains `replicationcontrollers`). `extensions/v1beta1` and `networking.k8s.io/v1beta1` Ingresses are read in their old shape. Calico's one-word `notin`, `startswith` and `endswith` are accepted. Manifests: `...` ends a document, `%YAML` directives are skipped, a top-level JSON or YAML array of objects is expanded, and a kind's scope can come from snapshot objects. `rules lint` checks ids against the built-in rules (pass `--no-builtin-rules` to lint the built-in files) and rejects rule ids that equal a built-in check id and `target.scope: same` on cluster-scoped resources. Loading a snapshot warns about each kind it could not read. SARIF URIs for Windows absolute paths get the `file:///C:/` form.
- **Required anti-affinity and topology-spread selectors that match nothing stay BROKEN** (owner's decision, 2026-11-26). They block no scheduling, but they are almost always typos that silently remove the intended spreading, so they should fail CI.
- **License: MIT** (chosen by the owner, 2026-11-26). `LICENSE` is included in every release archive, as krew-index requires.
- **Krew sha256 values** in `plugins/krew/dangling-doctor.yaml` are placeholders until the first release; `.krew.yaml` and krew-release-bot generate the real ones.
- **Fixes from the code review (2026-11-25).** `null` selector values in CRDs mean "not set". An empty required `nodeSelectorTerm` and a required `podAffinity` term without `labelSelector` match nothing (Kubernetes semantics) and are BROKEN. `Gt`/`Lt` are only accepted in node affinity, and `matchFields` only takes `In`/`NotIn`, as in the API server. A kind listed in one namespace only (cluster-wide LIST forbidden) is recorded as partial, and lookups outside that namespace are INFO. Unlistable Namespaces make namespace-selector lookups INFO. Deprecated labels are reported in manifests-only mode too. Ingress backends pointing at ExternalName Services skip the port check. Soft references and `severity: risky` rules stay RISKY in upgrade findings and with `emptyMeans: none`. SARIF uses `file://` URIs for absolute paths. `golang.org/x/net` was bumped to v0.60.0 for GO-2026-6603, GO-2026-6610 and three related advisories.
- **Fixes from the second review (2026-11-26).** Snapshots record listed and looked-for kinds (see §8). A kind a rule names under several groups (Calico's `crd.projectcalico.org` and `projectcalico.org`) is unified before resolving, so a manifest under one group finds targets from a snapshot under the other, and a forbidden second group makes references INFO. API groups whose discovery fails are warned about and their kinds are unlisted. `snapshot` takes `-n` for the forbidden-list fallback. A parse error keeps the original check id on the reference, so suppressions written for it still work; it is reported as `selector-parse-error`. Rule findings with several matches get a `#N` suffix (no space), and ignore-file field globs also match without it. `<Kind>/<name>` in the ignore file matches cluster-scoped objects only. SARIF always contains suppressed results, as `inSource` (annotation) or `external` (ignore file), and escapes relative paths. The help example writes Helm output to a file, since results read from stdin have no file location for code scanning.
- **Fixes from the third review (2026-11-26).** In the ignore file, `#` starts a comment only at the start of a line or after whitespace, so `#N` field paths can be written; a two-part entry for a namespaced built-in kind warns. Groups that rules name together for a kind are merged into one set with one home group, so rules listing a Calico kind under different groups or orders all see every object; rule lists that include a built-in kind's group never move objects. A kind that is already unlisted keeps its reason instead of "not in the snapshot", and snapshots written before `listed` existed keep their partial entries. Manifest objects named only by `generateName` are checked as `<generateName>*`. A live run that can list no kind at all is an error (exit 2) instead of a clean result. Missing `imagePullSecrets` are RISKY. CSI, CephFS, RBD, iSCSI, FlexVolume and Azure File volume secrets and generic ephemeral volume storage classes are checked. Label changes can name `exceptDistributions`; the master-label removal is not simulated on k3s and RKE2.
