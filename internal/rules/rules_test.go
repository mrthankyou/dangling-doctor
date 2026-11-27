package rules_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/rules"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
	bundled "github.com/mrthankyou/kubectl-dangling/rules"
)

func builtin(t *testing.T) []*rules.Rule {
	t.Helper()
	rs, err := rules.LoadFS(bundled.FS)
	if err != nil {
		t.Fatal(err)
	}
	if err := rules.CheckUnique(rs); err != nil {
		t.Fatal(err)
	}
	return rs
}

func run(t *testing.T, rs []*rules.Rule, inv *inventory.Inventory, opts resolve.Options) []string {
	t.Helper()
	var refs []model.Reference
	rules.Prepare(inv, rs)
	for _, r := range rs {
		refs = append(refs, r.Extract(inv)...)
	}
	var out []string
	for _, f := range resolve.Resolve(inv, refs, opts) {
		out = append(out, fmt.Sprintf("%s %s %s %s", f.Severity, f.Check, f.Ref.Owner.ID(), f.Ref.FieldPath))
	}
	sort.Strings(out)
	return out
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const cluster = `
apiVersion: v1
kind: Node
metadata: {name: cp, labels: {node-role.kubernetes.io/control-plane: "", route-reflector: "true"}}
---
apiVersion: v1
kind: Node
metadata: {name: w1, labels: {pool: general}}
---
apiVersion: v1
kind: Namespace
metadata: {name: default, labels: {env: prod}}
---
apiVersion: v1
kind: Namespace
metadata: {name: kube-system}
---
apiVersion: v1
kind: Pod
metadata: {name: web, namespace: default, labels: {app: web}}
---
apiVersion: v1
kind: Pod
metadata: {name: bgp-speaker, namespace: kube-system, labels: {app: speaker}}
---
`

func TestCalicoRules(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"BGPPeer nodeSelector matches", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: rr}
spec: {nodeSelector: "has(route-reflector)", peerSelector: "route-reflector == 'true'"}`, nil},
		{"BGPPeer nodeSelector on the old master label", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: rr}
spec: {nodeSelector: "has(node-role.kubernetes.io/master)", peerIP: 10.0.0.1, asNumber: 64512}`,
			[]string{"BROKEN calico-bgppeer-node-selector BGPPeer/rr spec.nodeSelector"}},
		{"projectcalico.org/v3 group is read too", `
apiVersion: projectcalico.org/v3
kind: BGPPeer
metadata: {name: rr}
spec: {peerSelector: "route-reflector == 'yes'"}`,
			[]string{"BROKEN calico-bgppeer-peer-selector BGPPeer/rr spec.peerSelector"}},
		{"BGPPeer all() is not dangling", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: mesh}
spec: {nodeSelector: "all()", peerSelector: "all()"}`, nil},
		{"BGPPeer localWorkloadSelector looks in every namespace", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: local}
spec: {localWorkloadSelector: "app == 'speaker'"}`, nil},
		{"BGPPeer localWorkloadSelector matches no pod", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: local}
spec: {localWorkloadSelector: "app == 'bird'"}`,
			[]string{"BROKEN calico-bgppeer-local-workload-selector BGPPeer/local spec.localWorkloadSelector"}},
		{"BGPPeer node by name", `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: p}
spec: {node: cp, peerIP: 10.0.0.1}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: q}
spec: {node: gone, peerIP: 10.0.0.1}`,
			[]string{"BROKEN calico-bgppeer-node BGPPeer/q spec.node"}},
		{"BGPPeer filters", `
apiVersion: crd.projectcalico.org/v1
kind: BGPFilter
metadata: {name: only-pods}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: p}
spec: {peerIP: 10.0.0.1, filters: [only-pods, typo-filter]}`,
			[]string{"BROKEN calico-bgppeer-filter BGPPeer/p spec.filters[*]#2"}},
		{"BGPConfiguration per node", `
apiVersion: crd.projectcalico.org/v1
kind: BGPConfiguration
metadata: {name: default}
spec: {asNumber: 64512}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPConfiguration
metadata: {name: node.cp}
spec: {listenPort: 179}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPConfiguration
metadata: {name: node.old-master-1}
spec: {listenPort: 179}`,
			[]string{"BROKEN calico-bgpconfiguration-node BGPConfiguration/node.old-master-1 metadata.name"}},
		{"IPPool selectors", `
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: default}
spec: {cidr: 10.0.0.0/16, nodeSelector: all()}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: gpu}
spec: {cidr: 10.1.0.0/16, nodeSelector: "pool == 'gpu'"}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: prod}
spec: {cidr: 10.2.0.0/16, namespaceSelector: "env == 'prod'"}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: staging}
spec: {cidr: 10.3.0.0/16, namespaceSelector: "env == 'staging'"}`,
			[]string{
				"BROKEN calico-ippool-node-selector IPPool/gpu spec.nodeSelector",
				"BROKEN calico-ippool-namespace-selector IPPool/staging spec.namespaceSelector",
			}},
		{"invalid Calico selector", `
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: bad}
spec: {cidr: 10.0.0.0/16, nodeSelector: "pool = 'gpu'"}`,
			[]string{"BROKEN selector-parse-error IPPool/bad spec.nodeSelector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, builtin(t), testutil.Cluster(t, cluster+tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

func TestCalicoRedditScenario(t *testing.T) {
	// The Pi Day setup: route reflectors chosen by the master label on a
	// 1.23 cluster. Fine today, BROKEN for 1.24.
	y := `
apiVersion: v1
kind: Node
metadata: {name: cp, labels: {node-role.kubernetes.io/master: "", node-role.kubernetes.io/control-plane: ""}}
---
apiVersion: v1
kind: Node
metadata: {name: w1}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: peer-with-route-reflectors}
spec:
  nodeSelector: "!has(node-role.kubernetes.io/master)"
  peerSelector: "has(node-role.kubernetes.io/master)"
`
	inv := testutil.Cluster(t, y)
	expect(t, run(t, builtin(t), inv, resolve.Options{Changes: upgrade.Default()}))

	cur, target := upgrade.Version{Major: 1, Minor: 23}, upgrade.Version{Major: 1, Minor: 24}
	p := &upgrade.Plan{Current: &cur, Target: target, Changes: upgrade.Default()}
	expect(t, run(t, builtin(t), testutil.Cluster(t, y), resolve.Options{Plan: p, Changes: upgrade.Default()}),
		"BROKEN upgrade-label-removed BGPPeer/peer-with-route-reflectors spec.peerSelector")
}

func TestCiliumRules(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"endpointSelector matches", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {matchLabels: {app: web}}}`, nil},
		{"k8s: and any: prefixes are stripped", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {matchLabels: {"k8s:app": web}, matchExpressions: [{key: "any:app", operator: Exists}]}}`, nil},
		{"endpointSelector typo", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {matchLabels: {app: wbe}}}`,
			[]string{"BROKEN cilium-cnp-endpoint-selector CiliumNetworkPolicy/default/p spec.endpointSelector"}},
		{"namespaced policy only sees its own namespace", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {matchLabels: {app: speaker}}}`,
			[]string{"BROKEN cilium-cnp-endpoint-selector CiliumNetworkPolicy/default/p spec.endpointSelector"}},
		{"specs list", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
specs:
- {endpointSelector: {matchLabels: {app: web}}}
- {endpointSelector: {matchLabels: {app: api}}}`,
			[]string{"BROKEN cilium-cnp-specs-endpoint-selector CiliumNetworkPolicy/default/p specs[*].endpointSelector#2"}},
		{"clusterwide policy sees every namespace", `
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata: {name: c}
spec: {endpointSelector: {matchLabels: {app: speaker}}}
---
apiVersion: cilium.io/v2
kind: CiliumClusterwideNetworkPolicy
metadata: {name: d}
spec: {endpointSelector: {matchLabels: {app: nothing}}}`,
			[]string{"BROKEN cilium-ccnp-endpoint-selector CiliumClusterwideNetworkPolicy/d spec.endpointSelector"}},
		{"Cilium-only labels are INFO", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {matchLabels: {"reserved:host": ""}}}
---
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: q, namespace: default}
spec: {endpointSelector: {matchLabels: {"k8s:io.kubernetes.pod.namespace": kube-system}}}`,
			[]string{
				"INFO cilium-cnp-endpoint-selector CiliumNetworkPolicy/default/p spec.endpointSelector",
				"INFO cilium-cnp-endpoint-selector CiliumNetworkPolicy/default/q spec.endpointSelector",
			}},
		{"empty endpointSelector selects everything", `
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: p, namespace: default}
spec: {endpointSelector: {}}`, nil},
		{"CiliumNodeConfig nodeSelector", `
apiVersion: cilium.io/v2
kind: CiliumNodeConfig
metadata: {name: a, namespace: kube-system}
spec: {nodeSelector: {matchLabels: {pool: general}}, defaults: {}}
---
apiVersion: cilium.io/v2
kind: CiliumNodeConfig
metadata: {name: b, namespace: kube-system}
spec: {nodeSelector: {matchLabels: {pool: gpu}}, defaults: {}}`,
			[]string{"BROKEN cilium-nodeconfig-node-selector CiliumNodeConfig/kube-system/b spec.nodeSelector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, builtin(t), testutil.Cluster(t, cluster+tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

func parse(t *testing.T, rulesYAML string) ([]*rules.Rule, error) {
	t.Helper()
	return rules.Parse([]byte("apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nmetadata: {name: t}\nrules:\n"+rulesYAML), "test.yaml")
}

func TestRuleValidation(t *testing.T) {
	tests := []struct {
		name, rule, want string
	}{
		{"bad id", `- {id: Bad_ID, resource: {kind: X}, path: .spec.s, syntax: calico, target: {kind: Node}}`, "id must be"},
		{"no kind", `- {id: a, resource: {group: g}, path: .spec.s, syntax: calico, target: {kind: Node}}`, "resource.kind is required"},
		{"group and groups", `- {id: a, resource: {group: g, groups: [h], kind: X}, path: .spec.s, syntax: calico, target: {kind: Node}}`, "not both"},
		{"bad scope", `- {id: a, resource: {kind: X, scope: Global}, path: .spec.s, syntax: calico, target: {kind: Node}}`, "resource.scope"},
		{"no target", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, target: {}}`, "target.kind is required"},
		{"bad target scope", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, target: {kind: Pod, scope: here}}`, "target.scope"},
		{"no syntax", `- {id: a, resource: {kind: X}, path: .spec.s, target: {kind: Node}}`, "syntax is required"},
		{"unknown syntax", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: regex, target: {kind: Node}}`, "unknown syntax"},
		{"syntax on name rule", `- {id: a, type: name, resource: {kind: X}, path: .spec.s, syntax: calico, target: {kind: Node}}`, "only valid for type: selector"},
		{"nameRegex on selector rule", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, nameRegex: "(x)", target: {kind: Node}}`, "only valid for type: name"},
		{"nameRegex without group", `- {id: a, type: name, resource: {kind: X}, path: .spec.s, nameRegex: "^node", target: {kind: Node}}`, "capture group"},
		{"bad nameRegex", `- {id: a, type: name, resource: {kind: X}, path: .spec.s, nameRegex: "(", target: {kind: Node}}`, "nameRegex"},
		{"bad type", `- {id: a, type: label, resource: {kind: X}, path: .spec.s, target: {kind: Node}}`, "type must be"},
		{"no path", `- {id: a, resource: {kind: X}, syntax: calico, target: {kind: Node}}`, "path is required"},
		{"bad path", `- {id: a, resource: {kind: X}, path: "{.spec[", syntax: calico, target: {kind: Node}}`, "path"},
		{"bad emptyMeans", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, emptyMeans: some, target: {kind: Node}}`, "emptyMeans"},
		{"bad severity", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, severity: fatal, target: {kind: Node}}`, "severity"},
		{"unknown field", `- {id: a, resource: {kind: X}, path: .spec.s, syntax: calico, target: {kind: Node}, selector: x}`, "unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse(t, tt.rule)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
			if err != nil && !strings.Contains(err.Error(), "test.yaml") {
				t.Errorf("error should name the file: %v", err)
			}
		})
	}
	if _, err := rules.Parse([]byte("apiVersion: v1\nkind: ConfigMap\n"), "x.yaml"); err == nil || !strings.Contains(err.Error(), "RuleSet") {
		t.Errorf("a non-RuleSet document must be rejected: %v", err)
	}
	rs, err := parse(t, `- {id: ok, resource: {kind: X}, path: "spec.s", syntax: calico, target: {kind: Node}}`)
	if err != nil || len(rs) != 1 {
		t.Fatalf("a path without braces should be accepted: %v", err)
	}
	if rs[0].Type != "selector" || rs[0].EmptyMeans != "all" || rs[0].Severity != "broken" {
		t.Errorf("defaults not applied: %+v", rs[0])
	}
}

func TestRuleOptions(t *testing.T) {
	rs, err := parse(t, `
- id: must-select
  resource: {group: example.com, kind: Widget, scope: Namespaced}
  path: "{.spec.podSelector}"
  syntax: k8s-matchlabels
  emptyMeans: none
  severity: risky
  target: {kind: Pod}
- id: owner-ref
  type: name
  resource: {group: example.com, kind: Widget, scope: Namespaced}
  path: "{.spec.configName}"
  target: {kind: ConfigMap}
`)
	if err != nil {
		t.Fatal(err)
	}
	y := cluster + `
apiVersion: v1
kind: ConfigMap
metadata: {name: present, namespace: default}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: empty, namespace: default}
spec: {podSelector: {}, configName: present}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: miss, namespace: default}
spec: {podSelector: {app: nope}, configName: absent}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: hit, namespace: default}
spec: {podSelector: {app: web}}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: badtype, namespace: default}
spec: {podSelector: "app=web"}
`
	expect(t, run(t, rs, testutil.Cluster(t, y), resolve.Options{}),
		"RISKY must-select Widget/default/empty spec.podSelector",
		"BROKEN owner-ref Widget/default/miss spec.configName",
		"BROKEN selector-parse-error Widget/default/badtype spec.podSelector",
		"RISKY must-select Widget/default/miss spec.podSelector",
	)
}

func TestRuleFilesOnDisk(t *testing.T) {
	dir := t.TempDir()
	one := "apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nmetadata: {name: a}\nrules:\n- {id: dup, resource: {kind: X}, path: .s, syntax: calico, target: {kind: Node}}\n"
	two := "apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nmetadata: {name: b}\nrules:\n- {id: dup, resource: {kind: Y}, path: .s, syntax: calico, target: {kind: Node}}\n" +
		"---\napiVersion: dangling.io/v1alpha1\nkind: RuleSet\nmetadata: {name: c}\nrules:\n- {id: other, resource: {kind: Z}, path: .s, syntax: calico, target: {kind: Node}}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(one), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.yml"), []byte(two), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("not a rule"), 0o600); err != nil {
		t.Fatal(err)
	}
	rs, err := rules.LoadPaths([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 3 {
		t.Fatalf("loaded %d rules from a directory with two files (one holding two RuleSets), want 3", len(rs))
	}
	err = rules.CheckUnique(rs)
	if err == nil || !strings.Contains(err.Error(), `"dup"`) || !strings.Contains(err.Error(), "a.yaml") || !strings.Contains(err.Error(), "b.yml") {
		t.Errorf("duplicate ids must be reported with both files: %v", err)
	}
	if _, err := rules.LoadPaths([]string{filepath.Join(dir, "missing.yaml")}); err == nil {
		t.Error("a missing rule file must be an error")
	}
}

func TestShippedRulesAreValid(t *testing.T) {
	rs := builtin(t)
	ids := map[string]bool{}
	for _, r := range rs {
		ids[r.ID] = true
		if r.Description == "" {
			t.Errorf("rule %s has no description", r.ID)
		}
		if r.Resource.Scope == "" {
			t.Errorf("rule %s should set resource.scope so offline mode knows where its objects live", r.ID)
		}
	}
	for _, id := range []string{
		"calico-bgppeer-node-selector", "calico-bgppeer-peer-selector", "calico-ippool-node-selector",
		"calico-bgpconfiguration-node", "cilium-cnp-endpoint-selector", "cilium-nodeconfig-node-selector",
	} {
		if !ids[id] {
			t.Errorf("shipped rules are missing %s", id)
		}
	}
}

func TestRegressionNullSelectorValuesAreUnset(t *testing.T) {
	y := cluster + `
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: p}
spec: {cidr: 10.0.0.0/16, nodeSelector: null}
---
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: c, namespace: default}
spec: {endpointSelector: null}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: b}
spec: {node: null, filters: [null]}
`
	expect(t, run(t, builtin(t), testutil.Cluster(t, y), resolve.Options{}))
}

func TestRegressionEmptyMeansNoneHonoursSeverity(t *testing.T) {
	rs, err := parse(t, `
- {id: w, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.sel}", syntax: k8s-matchlabels, emptyMeans: none, severity: risky, target: {kind: Pod}}`)
	if err != nil {
		t.Fatal(err)
	}
	y := cluster + "apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: e, namespace: default}\nspec: {sel: {}}\n"
	expect(t, run(t, rs, testutil.Cluster(t, y), resolve.Options{}), "RISKY w Widget/default/e spec.sel")
}

// A target served under several groups where only the second is served and
// its LIST is forbidden: references are INFO, not BROKEN.
func TestRegressionUnlistedSecondTargetGroup(t *testing.T) {
	rs, err := parse(t, `
- {id: w, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.g}", target: {groups: [a.example.com, b.example.com], kind: Gadget, scope: cluster}}`)
	if err != nil {
		t.Fatal(err)
	}
	inv := testutil.Cluster(t, cluster+"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w, namespace: default}\nspec: {g: g1}\n")
	inv.Listed[model.PodGK] = true
	inv.Unlisted[schema.GroupKind{Group: "b.example.com", Kind: "Gadget"}] = "list is forbidden"
	expect(t, run(t, rs, inv, resolve.Options{}), "INFO w Widget/default/w spec.g")
}

// A user rule that names a Calico kind under one group only, next to the
// built-in rules that name both, must still see every object.
func TestRegressionRulesNamingDifferentGroups(t *testing.T) {
	user, err := parse(t, `
- {id: w, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.filter}", target: {group: projectcalico.org, kind: BGPFilter, scope: cluster}}
- {id: v3peer, type: name, resource: {group: projectcalico.org, kind: BGPPeer, scope: Cluster}, path: "{.spec.filters[*]}", target: {groups: [projectcalico.org, crd.projectcalico.org], kind: BGPFilter, scope: cluster}}`)
	if err != nil {
		t.Fatal(err)
	}
	y := cluster + `apiVersion: crd.projectcalico.org/v1
kind: BGPFilter
metadata: {name: f1}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: w, namespace: default}
spec: {filter: f1}
---
apiVersion: projectcalico.org/v3
kind: BGPPeer
metadata: {name: p}
spec: {filters: [f1, nope]}
`
	expect(t, run(t, append(builtin(t), user...), testutil.Cluster(t, y), resolve.Options{}),
		"BROKEN calico-bgppeer-filter BGPPeer/p spec.filters[*]#2",
		"BROKEN v3peer BGPPeer/p spec.filters[*]#2")
}

// A rule that lists a built-in kind under another group must not move the
// built-in objects away from the built-in checks.
func TestRegressionRuleNamingBuiltinKind(t *testing.T) {
	rs, err := parse(t, `
- {id: w, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.secret}", target: {groups: [x.io, ""], kind: Secret}}`)
	if err != nil {
		t.Fatal(err)
	}
	y := cluster + `apiVersion: v1
kind: Secret
metadata: {name: s, namespace: default}
---
apiVersion: v1
kind: Pod
metadata: {name: user, namespace: default}
spec: {containers: [{name: c, image: x, envFrom: [{secretRef: {name: s}}]}]}
`
	inv := testutil.Cluster(t, y)
	expect(t, run(t, rs, inv, resolve.Options{}))
	if inv.Get(model.SecretGK, "default", "s") == nil {
		t.Error("the Secret was moved out of its built-in group")
	}
}

// A kind whose discovery failed keeps that reason; it is not blamed on the
// snapshot.
func TestRegressionPrepareKeepsUnlistedReason(t *testing.T) {
	rs, err := parse(t, `
- {id: w, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.g}", target: {group: agg.example.com, kind: Gadget, scope: cluster}}`)
	if err != nil {
		t.Fatal(err)
	}
	inv := testutil.Cluster(t, cluster+"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w, namespace: default}\nspec: {g: g1}\n")
	gk := schema.GroupKind{Group: "agg.example.com", Kind: "Gadget"}
	inv.Checked = map[schema.GroupKind]bool{{Group: "example.com", Kind: "Widget"}: true}
	inv.Unlisted[gk] = "API discovery failed: boom"
	rules.Prepare(inv, rs)
	if inv.Unlisted[gk] != "API discovery failed: boom" || len(inv.Warnings) != 0 {
		t.Errorf("reason %q, warnings %v", inv.Unlisted[gk], inv.Warnings)
	}
}
