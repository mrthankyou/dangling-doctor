# CRD rules

Custom resources often reference other objects by label selector or by name, and nothing checks that those references resolve. A rule file tells dangling-doctor where a custom resource keeps a reference, so it is checked like the built-in ones. No recompiling is needed.

The files in this directory are built into the binary:

| File | Rules |
|---|---|
| [calico.yaml](calico.yaml) | BGPPeer `nodeSelector`, `peerSelector`, `localWorkloadSelector`, `node`, `filters`; IPPool `nodeSelector`, `namespaceSelector`; per-node BGPConfiguration names |
| [cilium.yaml](cilium.yaml) | CiliumNetworkPolicy and CiliumClusterwideNetworkPolicy `endpointSelector` (also inside `specs[]`), CiliumClusterwideNetworkPolicy `nodeSelector`, CiliumNodeConfig `nodeSelector` |

Load your own with `--rules <file-or-directory>` (repeatable). Turn the built-in ones off with `--no-builtin-rules`. Validate files with `kubectl dangling-doctor rules lint <file-or-directory>`.

## Format

```yaml
apiVersion: dangling.io/v1alpha1
kind: RuleSet
metadata:
  name: my-rules
rules:
  - id: widget-pod-selector          # lower-case, digits, dashes; unique across all loaded rules
    description: Widget podSelector selects no pod
    type: selector                    # selector (default) | name
    resource:                         # the custom resource that holds the reference
      group: example.com              # or groups: [a.example.com, b.example.com]
      kind: Widget
      scope: Namespaced               # Namespaced | Cluster — tells offline mode where objects live
    path: "{.spec.podSelector}"       # Kubernetes JSONPath; may match several values
    syntax: k8s-labelselector         # selector rules only, see below
    target:
      kind: Pod                       # what the reference must resolve to
      group: ""                       # or groups: [...]; empty for core kinds
      scope: same                     # same | all | cluster (see below)
    emptyMeans: all                   # all (default): an empty selector is fine | none: it is BROKEN
    severity: broken                  # broken (default) | risky
```

### `type: selector`

`syntax` says how to read the value at `path`:

| Syntax | Value | Example |
|---|---|---|
| `k8s-labelselector` | `matchLabels` / `matchExpressions` object | `{matchLabels: {app: web}}` |
| `k8s-matchlabels` | a plain label map | `{app: web}` |
| `calico` | a Calico selector string | `has(route-reflector) && zone == 'a'` |
| `cilium` | a label selector whose keys may have a `k8s:` / `any:` prefix | `{matchLabels: {"k8s:app": web}}` |

Calico selectors support `all()`, `global()`, `has(k)`, `k == 'v'`, `k != 'v'`, `k in {'a','b'}`, `k not in {...}`, `k contains 'x'`, `k starts with 'x'`, `k ends with 'x'`, `!`, `&&`, `||` and parentheses (`!` binds tighter than `&&`, which binds tighter than `||`). Single and double quotes both work. An empty string or `all()` matches everything.

A value that does not parse becomes a `selector-parse-error` finding (BROKEN). Suppressions written for the rule id still apply to it.

### `type: name`

The value at `path` is the name of the target object. `nameRegex` takes the name out of a larger string; capture group 1 is the name, and values that don't match the regex are skipped. The Calico rule for per-node BGPConfiguration uses it:

```yaml
  - id: calico-bgpconfiguration-node
    type: name
    resource: { groups: [crd.projectcalico.org, projectcalico.org], kind: BGPConfiguration, scope: Cluster }
    path: "{.metadata.name}"
    nameRegex: '^node\.(.+)$'        # "node.worker-3" must have a Node "worker-3"; "default" is skipped
    target: { kind: Node }
```

### `target.scope`

Where to look for the target:

- `same` – the namespace of the object that holds the reference
- `all` – every namespace
- `cluster` – the target is cluster-scoped

If you leave it out: cluster-scoped built-in kinds (Node, Namespace, ...) use `cluster`; otherwise a namespaced resource uses `same` and a cluster-scoped one uses `all`.

### Several API groups

Calico's objects are served as `crd.projectcalico.org/v1`, or as `projectcalico.org/v3` when the Calico API server is installed. With `groups: [...]` the rule reads both. In live mode the first group the cluster serves is listed, so an object is never reported twice.

## Writing a rule, step by step

1. Find the field. `kubectl explain widget.spec --recursive` or the CRD's OpenAPI schema shows where the selector or name lives.
2. Write the JSONPath. `kubectl get widget x -o jsonpath='{.spec.podSelector}'` should print the value. For lists use `[*]`, e.g. `{.spec.rules[*].selector}`.
3. Pick the syntax that matches the value's shape (table above).
4. Lint it: `kubectl dangling-doctor rules lint my-rules.yaml`.
5. Try it offline on a sample: `kubectl dangling-doctor -f sample.yaml --rules my-rules.yaml`.
6. Add the resource to the ClusterRole you run with (`get`, `list`).

Findings from your rule use the rule `id` as the check id, so they can be suppressed like any other (`dangling.io/ignore: "widget-pod-selector"`).
