<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/logo-dark.svg">
    <img src="docs/logo.svg" alt="dangling-doctor logo" width="200">
  </picture>
</p>

# dangling-doctor

[![Artifact Hub](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/dangling-doctor)](https://artifacthub.io/packages/search?repo=dangling-doctor)

Find Kubernetes label selectors and name references that point to nothing, or that will point to nothing after your next upgrade.

```
$ kubectl dangling-doctor --current-version 1.23 --target-version 1.24
SEVERITY  KIND/NAMESPACE/NAME                     FIELD PATH                                                  REFERENCE                                  REASON
BROKEN    BGPPeer/dangling-demo-route-reflectors  spec.peerSelector                                           Node: has(node-role.kubernetes.io/master)  matches 1 node today but none after upgrading to 1.24: label node-role.kubernetes.io/master is removed in Kubernetes 1.24, use node-role.kubernetes.io/control-plane [upgrade-label-removed]
BROKEN    Deployment/dangling-demo/shop           spec.template.spec.containers[0].envFrom[0].secretRef.name  Secret/shop-db-credentials                 Secret "shop-db-credentials" not found in namespace dangling-demo [secret-ref]
BROKEN    Ingress/dangling-demo/shop              spec.rules[0].http.paths[0].backend.service                 Service/shop:8080                          Service "shop" has no port 8080 (it has 80/http) [ingress-backend]
BROKEN    Service/dangling-demo/shop              spec.selector                                               Pod: app=shpo                              selector matches no pods in namespace dangling-demo [service-selector]

4 broken, 0 risky, 0 info.
```

## Why: Reddit's Pi Day outage

On 14 March 2023, Reddit was down for hours after upgrading Kubernetes from 1.23 to 1.24. In 1.24 the node label `node-role.kubernetes.io/master` was replaced by `node-role.kubernetes.io/control-plane`. Reddit's Calico route-reflector configuration still selected nodes by the old label. After the upgrade that selector matched **zero** nodes, and cluster networking fell apart.

Every object involved was valid YAML with a valid schema, so linters, schema checks and admission control all passed. The problem wasn't in any one object. It was a *reference* between objects that no longer resolved.

dangling-doctor checks exactly that. It finds every selector and name reference, resolves it against the cluster (or your manifests), and reports the ones that resolve to nothing. With `--target-version` it also simulates the label changes of an upgrade.

## What it checks

| Check id | Reference | Must resolve to |
|---|---|---|
| `service-selector` | Service `spec.selector` | a Pod (or workload template) in the namespace |
| `workload-selector` | Deployment / StatefulSet / DaemonSet / ReplicaSet / Job `spec.selector` | its own pod template |
| `netpol-pod-selector`, `netpol-namespace-selector` | NetworkPolicy `podSelector`, peers | Pods / Namespaces |
| `pdb-selector` | PodDisruptionBudget `selector` | Pods |
| `node-selector`, `node-affinity` | `nodeSelector` and node affinity, evaluated together | a Node |
| `pod-affinity`, `pod-anti-affinity`, `topology-spread` | label selectors in pod specs | Pods |
| `secret-ref`, `configmap-ref`, `serviceaccount-ref`, `pvc-ref` | volumes (incl. projected, CSI, CephFS, RBD, iSCSI, FlexVolume and Azure File secrets), `env`, `envFrom`, `imagePullSecrets`, `serviceAccountName` | an object in the namespace |
| `storageclass-ref`, `priorityclass-ref`, `runtimeclass-ref`, `ingressclass-ref` | class names | a cluster object |
| `ingress-backend` | Ingress backends | a Service **and** a port on it |
| `rolebinding-roleref` | RoleBinding / ClusterRoleBinding `roleRef` | a Role / ClusterRole |
| `calico-*` | BGPPeer, IPPool, BGPConfiguration (Calico selector syntax) | Nodes, Pods, Namespaces |
| `cilium-*` | CiliumNetworkPolicy, CiliumClusterwideNetworkPolicy, CiliumNodeConfig | Pods, Nodes |
| `upgrade-label-removed`, `upgrade-label-deprecated` | any node selector, with `--target-version` | Nodes after the upgrade |

`kubectl dangling-doctor rules list` prints them all. The Calico and Cilium checks are plain YAML rule files ([rules/](rules/README.md)); add your own CRDs without recompiling.

**Severities**
- **BROKEN** – resolves to nothing. Exit code 1.
- **RISKY** – works, but only just. That means a preferred-affinity term or one of several OR'd terms that matches nothing, a missing `imagePullSecrets` entry (the kubelet pulls without it), a deprecated label, or (with `--risky`) a selector that matches exactly one thing.
- **INFO** – could not be checked with the data given, e.g. a nodeSelector when only manifests are loaded.

**What it does not flag:** empty selectors (`{}` means "everything"), references marked `optional: true`, `storageClassName: ""`, Services without a selector, objects every cluster has (`default` ServiceAccount, `kube-root-ca.crt`, `system-*-critical` PriorityClasses), and finished Pods. Pods owned by a controller are checked through the controller's template, so a missing Secret in a 500-replica Deployment is one finding, not 500.

## Install

### With krew (recommended)

[krew](https://krew.sigs.k8s.io) is the kubectl plugin manager. If you don't have it yet, follow the [krew install guide](https://krew.sigs.k8s.io/docs/user-guide/setup/install/).

```sh
kubectl krew install dangling-doctor
kubectl dangling-doctor version
```

Upgrade with `kubectl krew upgrade dangling-doctor` and remove with `kubectl krew uninstall dangling-doctor`.

> **Until the plugin is accepted into [krew-index](https://github.com/kubernetes-sigs/krew-index/pull/6802)**, install it from this repository's own index instead:
>
> ```sh
> kubectl krew index add dangling-doctor https://github.com/mrthankyou/dangling-doctor.git
> kubectl krew install dangling-doctor/dangling-doctor
> ```
>
> `kubectl krew upgrade` picks up new releases from this index too.

### From a release archive

Download the archive for your platform from [Releases](https://github.com/mrthankyou/dangling-doctor/releases), extract it, and put `kubectl-dangling_doctor` on your `PATH`. kubectl finds it as `kubectl dangling-doctor`; it also runs on its own as `kubectl-dangling_doctor`.

### With Go

```sh
go install github.com/mrthankyou/dangling-doctor/cmd/kubectl-dangling_doctor@latest
```

### Permissions

Live mode only reads. The archive includes a minimal ClusterRole, `deploy/clusterrole.yaml`, with the get/list access it needs.

## Quick start

```sh
# Check the cluster in your current kubeconfig context (read-only).
kubectl dangling-doctor

# Only report on one namespace (references are still resolved cluster-wide).
kubectl dangling-doctor -n shop

# Will anything break when we upgrade? (current version comes from the cluster)
kubectl dangling-doctor --target-version 1.24

# Rendered Helm chart, no cluster needed.
helm template ./chart -n shop | kubectl dangling-doctor -f - -n shop

# Manifests checked against a saved cluster snapshot (the CI setup).
kubectl dangling-doctor snapshot > snap.json
kubectl dangling-doctor -f deploy/ --snapshot snap.json --target-version 1.31
```

### Flags

| Flag | Meaning |
|---|---|
| `-f, --filename` | manifest file, directory (recursive) or `-` for stdin. Repeatable. Switches to offline mode |
| `--snapshot` | resolve against a snapshot from `kubectl dangling-doctor snapshot` |
| `-n, --namespace` | live: only report on this namespace. Offline: namespace for manifests that have none |
| `--target-version`, `--current-version` | simulate an upgrade; the current version defaults to the cluster's or the snapshot's |
| `--assume-external Secret,ConfigMap` | kinds created outside the checked manifests; misses are not reported |
| `--risky` / `--fail-on risky` | report single-match selectors / make RISKY fail the run |
| `-o table\|json\|sarif` | output format |
| `--rules`, `--no-builtin-rules` | extra rule files; turn off the Calico/Cilium rules |
| `--ignore-file`, `--show-suppressed` | suppression file (default `.dangling-ignore`); show suppressed findings |
| `--kubeconfig`, `--context`, `--as` | cluster connection |

Exit codes: **0** clean, **1** BROKEN found (or RISKY with `--fail-on risky`), **2** error.

## Live and offline modes

**Live** reads the cluster with LIST calls only, one per kind, paginated. It never writes. Secrets and ConfigMaps are listed through the metadata-only API, so their contents are never fetched. [`deploy/clusterrole.yaml`](deploy/clusterrole.yaml) is the minimal ClusterRole; the integration test checks that it is enough. If a kind can't be listed, references to it become INFO and a warning is printed; the run carries on.

**Offline** (`-f`) reads manifests. Manifests describe only part of a cluster, so:

| Missing target | Manifests only | With `--snapshot` or live |
|---|---|---|
| Pods, Services, Secrets, ConfigMaps, ServiceAccounts, PVCs, Roles | BROKEN (unless `--assume-external`) | BROKEN |
| Nodes, Namespaces, StorageClass, PriorityClass, RuntimeClass, IngressClass, ClusterRole | INFO | BROKEN |

Workload templates count as pods, so a Service in a chart matches its Deployment even though no Pod exists. Custom resources shaped like workloads (`spec.template.spec.containers`, e.g. Argo Rollouts) count too.

Some targets are made at runtime, and the manifests show it. A miss is then INFO, with the reason, instead of BROKEN:

- a Secret, when a Role or ClusterRole in the manifests lets a ServiceAccount create Secrets in that namespace (webhook certificate Jobs);
- pods, when one may create pods or workloads there (operators like Longhorn's manager), when the selector requires a value that is the name of a custom resource in the namespace (`operator.prometheus.io/name: <Prometheus>`), or when the manifests hold workloads, but none in that namespace (kube-prometheus-stack's Services for `kube-system` control-plane pods);
- Roles the API server creates in every cluster (`extension-apiserver-authentication-reader`).

None of this applies with `--snapshot` or live, where the cluster says what exists. With `--target-version` and no Nodes loaded, a selector that needs a removed label is still reported as BROKEN. That is how the Reddit configuration is caught in CI.

When `-f` and `--snapshot` are combined, only the manifests are reported on; the snapshot is what they are resolved against. Take the snapshot with the same `--rules` you check with: references to a CRD kind the snapshot never listed are INFO, with a warning. If your read access is limited to one namespace, `kubectl dangling-doctor snapshot -n <namespace>` lists namespaced kinds there. A snapshot stores Secret and ConfigMap *names only*, but other objects in full (pod specs can contain literal environment values), so handle it like `kubectl get -o yaml` output.

## CI usage

[`examples/dangling-pr.yaml`](examples/dangling-pr.yaml) is a complete GitHub Actions workflow. It renders a Helm chart, checks it, uploads SARIF to code scanning, and fails the PR on BROKEN findings. The core of it:

```sh
helm template my-release charts/my-app -n my-namespace > rendered.yaml
kubectl-dangling_doctor -f deploy/ -f rendered.yaml -n my-namespace --assume-external Secret \
  --target-version 1.33 -o sarif > dangling.sarif
```

## Suppressing findings

On the object that holds the reference:

```yaml
metadata:
  annotations:
    dangling.io/ignore: "service-selector,secret-ref"   # or "*"
```

Or in `.dangling-ignore`:

```
# <check-id|*> <Kind>/<namespace|*>/<name-glob> [field-path-glob]
service-selector Service/edge/canary
*                Service/*/legacy-*
node-selector    DaemonSet/kube-system/agent  spec.template.spec.nodeSelector
calico-bgppeer-node-selector BGPPeer/rr                      # cluster-scoped
```

`<Kind>/<name>` (two parts) is for cluster-scoped objects only; using it for a namespaced built-in kind prints a warning. `#` starts a comment at the start of a line or after a space. When a rule's path matches several values, field paths get a `#N` suffix (`spec.filters[*]#2`); a field glob written without it still matches.

Suppressed findings are counted in the summary and shown with `--show-suppressed`. SARIF output always includes them, with a `suppressions` entry (`inSource` for the annotation, `external` for the ignore file), so code scanning shows them as dismissed rather than fixed.

## Comparison

| | Selectors that match nothing | Missing name refs | CRD selectors (Calico, Cilium, yours) | Label removals across upgrades | Works offline in CI |
|---|---|---|---|---|---|
| **dangling-doctor** | ✅ | ✅ | ✅ YAML rule files | ✅ `--target-version` | ✅ |
| Popeye | some built-in resources | some | ❌ | ❌ | ❌ live only |
| kubent / Pluto / kubepug | ❌ | ❌ | ❌ | deprecated **APIs** only, not labels | ✅ |
| kube-linter / kubeconform | ❌ (per-object checks) | ❌ | ❌ | ❌ | ✅ |
| Kyverno / Gatekeeper | with hand-written policies | with hand-written policies | with hand-written policies | ❌ | partly |

The tools complement each other. kubent tells you which **APIs** disappear in an upgrade, and dangling-doctor tells you which **references** stop resolving.

## Limitations

- Key existence inside Secrets/ConfigMaps (`secretKeyRef.key`) is not checked, because their data is never read.
- Tolerations of removed taints (e.g. the `node-role.kubernetes.io/master` taint), RoleBinding subjects and Gateway API references are not checked yet.
- The `node-role.kubernetes.io/master` removal in 1.24 was a kubeadm change. k3s and RKE2 keep the label, so it is not simulated when the server version says `+k3s` or `+rke2`. Offline, or for other distributions that keep it, override the data with `--label-changes`.
- `topologyKey` values and StatefulSet `serviceName` are not checked.
- Calico selectors on labels Calico generates itself (`projectcalico.org/namespace`, `/orchestrator`, `/serviceaccount`, `/name`) are reported as INFO, not checked. `!all()` is taken as a deliberate "match nothing" (Calico's way to disable a pool) and is not reported.
- Node pools scaled to zero by an autoscaler make valid node selectors look BROKEN in live mode; suppress them.
- SARIF locations point to the start of the YAML document, not the exact field.

## Development

All building and testing runs in a pod inside the minikube VM, so Go modules are never downloaded to the host ([hack/dev-vm.sh](hack/dev-vm.sh)):

```sh
make vm-up          # once: create the builder pod
make test           # unit, golden and race tests
make integration    # end-to-end against the minikube cluster
make golden         # regenerate golden files after an intended output change
make charts         # render ~45 public Helm charts in the pod and check each (needs network)
make vm-down        # remove the builder pod
```

See [docs/MANUAL-TESTING.md](docs/MANUAL-TESTING.md) for a hands-on walk-through and [docs/DESIGN.md](docs/DESIGN.md) for the design.

## License

[MIT](LICENSE)
