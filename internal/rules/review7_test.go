package rules_test

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

func TestRegressionReview7Validation(t *testing.T) {
	_, err := parse(t, `- {id: a, type: name, resource: {group: example.com, kind: X, scope: Namespaced}, path: .spec.n, target: {kind: Node, scope: same}}`)
	if err == nil || !strings.Contains(err.Error(), "cluster-scoped") {
		t.Errorf("scope same on a Node target: err %v", err)
	}
}

func TestRegressionReview7Rules(t *testing.T) {
	tests := []struct {
		name, rule, yaml string
		want             []string
	}{
		{"explicit all() is not empty",
			`- {id: w, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.sel}", syntax: calico, emptyMeans: none, target: {kind: Pod}}`,
			"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: e, namespace: default}\nspec: {sel: \"all()\"}\n---\napiVersion: v1\nkind: Pod\nmetadata: {name: p, namespace: default}\nspec: {containers: [{name: c, image: x}]}\n",
			nil},
		{"blank Calico selector is still empty",
			`- {id: w, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.sel}", syntax: calico, emptyMeans: none, target: {kind: Pod}}`,
			"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: e, namespace: default}\nspec: {sel: \" \"}\n",
			[]string{"BROKEN w Widget/default/e spec.sel"}},
		{"projectcalico.org/ inside a value is checked",
			`- {id: w, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.sel}", syntax: calico, target: {kind: Pod}}`,
			"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: e, namespace: default}\nspec: {sel: \"team == 'projectcalico.org/net'\"}\n",
			[]string{"BROKEN w Widget/default/e spec.sel"}},
		{"name rule path yielding a list",
			`- {id: w, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.filters}", target: {kind: ConfigMap}}`,
			"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: e, namespace: default}\nspec: {filters: [a, b]}\n",
			[]string{"INFO w Widget/default/e spec.filters"}},
		{"scope same on a cluster-scoped owner searches everywhere",
			`- {id: w, type: name, resource: {group: example.com, kind: Gadget, scope: Cluster}, path: "{.spec.cm}", target: {kind: ConfigMap, scope: all}}
- {id: v, type: name, resource: {group: example.com, kind: Gizmo}, path: "{.spec.cm}", target: {kind: ConfigMap, scope: same}}`,
			"apiVersion: example.com/v1\nkind: CustomResourceDefinition\n---\napiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: gizmos.example.com}\nspec: {group: example.com, scope: Cluster, names: {kind: Gizmo}}\n---\napiVersion: example.com/v1\nkind: Gizmo\nmetadata: {name: g}\nspec: {cm: c}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: c, namespace: apps}\n",
			nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rs, err := parse(t, tt.rule)
			if err != nil {
				t.Fatal(err)
			}
			expect(t, run(t, rs, testutil.Cluster(t, tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}

// A rule on an unknown kind whose namespace the loader assumed searches
// every namespace, as it does when the object comes from a cluster.
func TestRegressionGuessedNamespaceSearchesAll(t *testing.T) {
	rs, err := parse(t, `- {id: w, type: name, resource: {group: x.io, kind: ClusterThing}, path: "{.spec.secret}", target: {kind: Secret}}`)
	if err != nil {
		t.Fatal(err)
	}
	y := "apiVersion: x.io/v1\nkind: ClusterThing\nmetadata: {name: c}\nspec: {secret: s}\n---\napiVersion: v1\nkind: Secret\nmetadata: {name: s, namespace: vault}\n"
	expect(t, run(t, rs, testutil.Cluster(t, y), resolve.Options{}))
}
