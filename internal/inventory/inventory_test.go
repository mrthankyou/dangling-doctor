package inventory_test

import (
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/selector"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

const ownerChain = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: nginx}]}
---
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: web-abc
  namespace: shop
  ownerReferences: [{apiVersion: apps/v1, kind: Deployment, name: web, controller: true}]
spec:
  selector: {matchLabels: {app: web, pod-template-hash: abc}}
  template:
    metadata: {labels: {app: web, pod-template-hash: abc}}
    spec: {containers: [{name: c, image: nginx}]}
---
apiVersion: v1
kind: Pod
metadata:
  name: web-abc-1
  namespace: shop
  labels: {app: web, pod-template-hash: abc}
  ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: web-abc, controller: true}]
status: {phase: Running}
---
apiVersion: v1
kind: Pod
metadata:
  name: web-abc-2
  namespace: shop
  labels: {app: web, pod-template-hash: abc}
  ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: web-abc, controller: true}]
status: {phase: Running}
---
apiVersion: v1
kind: Pod
metadata: {name: lonely, namespace: shop, labels: {app: web}}
status: {phase: Running}
---
apiVersion: v1
kind: Pod
metadata: {name: done, namespace: shop, labels: {app: batch}}
status: {phase: Succeeded}
---
apiVersion: v1
kind: Pod
metadata: {name: crashed, namespace: shop, labels: {app: batch}}
status: {phase: Failed}
---
apiVersion: v1
kind: Pod
metadata:
  name: orphan
  namespace: shop
  labels: {app: orphan}
  ownerReferences: [{apiVersion: argoproj.io/v1alpha1, kind: Rollout, name: not-loaded, controller: true}]
---
apiVersion: v1
kind: Pod
metadata:
  name: not-controlled
  namespace: shop
  ownerReferences: [{apiVersion: apps/v1, kind: Deployment, name: web}]
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: nightly, namespace: shop}
spec:
  schedule: "0 0 * * *"
  jobTemplate:
    spec:
      template:
        metadata: {labels: {app: nightly}}
        spec: {containers: [{name: c, image: busybox}]}
---
apiVersion: v1
kind: Pod
metadata: {name: web-other-ns, namespace: other, labels: {app: web}}
`

func TestGetListAndIdentity(t *testing.T) {
	inv := testutil.Manifests(t, ownerChain)
	if o := inv.Get(model.DeploymentGK, "shop", "web"); o == nil || o.ID() != "Deployment/shop/web" {
		t.Fatalf("Get(Deployment shop/web) = %v", o)
	}
	if inv.Get(model.DeploymentGK, "other", "web") != nil || inv.Get(model.DeploymentGK, "shop", "nope") != nil {
		t.Error("Get must respect namespace and name")
	}
	pods := inv.List(model.PodGK)
	var names []string
	for _, p := range pods {
		names = append(names, p.Namespace+"/"+p.Name)
	}
	want := "[other/web-other-ns shop/crashed shop/done shop/lonely shop/not-controlled shop/orphan shop/web-abc-1 shop/web-abc-2]"
	if fmt.Sprint(names) != want {
		t.Errorf("List order = %v\nwant        %s", names, want)
	}
	if inv.Len() != 11 {
		t.Errorf("Len = %d, want 11", inv.Len())
	}
	if len(inv.All()) != inv.Len() {
		t.Error("All must return every object")
	}
}

func TestAddReplacesAndIgnoresVersion(t *testing.T) {
	inv := inventory.New()
	old := model.NewObject(map[string]interface{}{"apiVersion": "apps/v1beta1", "kind": "Deployment",
		"metadata": map[string]interface{}{"name": "web", "namespace": "a", "labels": map[string]interface{}{"gen": "old"}}}, nil)
	cur := model.NewObject(map[string]interface{}{"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]interface{}{"name": "web", "namespace": "a", "labels": map[string]interface{}{"gen": "new"}}}, nil)
	inv.Add(old)
	inv.Add(cur)
	if inv.Len() != 1 {
		t.Fatalf("the same object under two API versions must be stored once, got %d", inv.Len())
	}
	if got := inv.Get(model.DeploymentGK, "a", "web").Labels["gen"]; got != "new" {
		t.Errorf("a later Add must replace the earlier object, got gen=%s", got)
	}
}

func TestControllerAndTop(t *testing.T) {
	inv := testutil.Manifests(t, ownerChain)
	pod := inv.Get(model.PodGK, "shop", "web-abc-1")
	if c := inv.Controller(pod); c == nil || c.ID() != "ReplicaSet/shop/web-abc" {
		t.Errorf("Controller(pod) = %v", c)
	}
	if top := inv.Top(pod); top.ID() != "Deployment/shop/web" {
		t.Errorf("Top(pod) = %s, want the Deployment", top.ID())
	}
	for _, name := range []string{"lonely", "orphan", "not-controlled"} {
		p := inv.Get(model.PodGK, "shop", name)
		if inv.Controller(p) != nil {
			t.Errorf("%s: no controller in the inventory, so Controller must be nil", name)
		}
		if inv.Top(p) != p {
			t.Errorf("%s: Top must be the pod itself", name)
		}
	}
}

func count(ix *inventory.Index, labels map[string]string, ns ...string) int {
	var filter map[string]bool
	if len(ns) > 0 {
		filter = map[string]bool{}
		for _, n := range ns {
			filter[n] = true
		}
	}
	return ix.Count(selector.FromMap(labels), filter)
}

func TestPodsIndex(t *testing.T) {
	inv := testutil.Manifests(t, ownerChain)
	pods := inv.Pods()

	// Deployment template + ReplicaSet template + 2 pods are one distinct
	// match; the unowned "lonely" pod is a second.
	if got := count(pods, map[string]string{"app": "web"}, "shop"); got != 2 {
		t.Errorf("app=web in shop: %d distinct matches, want 2 (the Deployment and the lonely pod)", got)
	}
	if got := count(pods, map[string]string{"app": "web"}); got != 3 {
		t.Errorf("app=web everywhere: %d, want 3", got)
	}
	if got := count(pods, map[string]string{"app": "web"}, "other"); got != 1 {
		t.Errorf("app=web in other: %d, want 1", got)
	}
	if got := count(pods, map[string]string{"app": "web"}, "empty-ns"); got != 0 {
		t.Errorf("app=web in a namespace without pods: %d, want 0", got)
	}
	if got := count(pods, map[string]string{"pod-template-hash": "abc"}, "shop"); got != 1 {
		t.Errorf("label only present on ReplicaSet and pods: %d, want 1", got)
	}
	// Finished pods are not targets.
	if got := count(pods, map[string]string{"app": "batch"}); got != 0 {
		t.Errorf("finished pods must not be matched, got %d", got)
	}
	// A CronJob's nested template is a virtual pod.
	if got := count(pods, map[string]string{"app": "nightly"}, "shop"); got != 1 {
		t.Errorf("CronJob template should be a virtual pod, got %d", got)
	}
	if got := count(pods, map[string]string{"app": "orphan"}, "shop"); got != 1 {
		t.Errorf("pod with an unknown controller is still a target, got %d", got)
	}
}

func TestVirtualPodsMakeScaledToZeroWorkloadsMatch(t *testing.T) {
	inv := testutil.Manifests(t, `
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: data}
spec:
  replicas: 0
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec: {containers: [{name: c, image: postgres}]}
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: agent, namespace: data}
spec:
  selector: {matchLabels: {app: agent}}
  template:
    metadata: {labels: {app: agent}}
    spec: {containers: [{name: c, image: agent}]}
---
apiVersion: batch/v1
kind: Job
metadata: {name: migrate, namespace: data}
spec:
  template:
    metadata: {labels: {app: migrate}}
    spec: {containers: [{name: c, image: migrate}]}
`)
	for _, app := range []string{"db", "agent", "migrate"} {
		if got := count(inv.Pods(), map[string]string{"app": app}, "data"); got != 1 {
			t.Errorf("app=%s: %d matches, want 1 virtual pod", app, got)
		}
	}
}

func TestNodeAndNamespaceIndexes(t *testing.T) {
	inv := testutil.Manifests(t, `
apiVersion: v1
kind: Node
metadata: {name: node-a, labels: {zone: a}}
---
apiVersion: v1
kind: Node
metadata: {name: node-b, labels: {zone: b}}
---
apiVersion: v1
kind: Namespace
metadata: {name: team-a, labels: {team: a}}
---
apiVersion: v1
kind: Namespace
metadata: {name: live, labels: {kubernetes.io/metadata.name: live}}
`)
	nodes := inv.Nodes()
	if nodes.Len() != 2 {
		t.Fatalf("nodes = %d", nodes.Len())
	}
	if got := count(nodes, map[string]string{model.NodeNameKey: "node-b"}); got != 1 {
		t.Errorf("node name pseudo-label: %d matches, want 1", got)
	}
	if _, leaked := inv.Get(model.NodeGK, "", "node-a").Labels[model.NodeNameKey]; leaked {
		t.Error("the pseudo-label must not be written into the stored object")
	}
	// kubernetes.io/metadata.name is synthesised for namespaces from manifests.
	if got := count(inv.Namespaces(), map[string]string{model.NamespaceNameLabel: "team-a"}); got != 1 {
		t.Errorf("synthesised namespace name label: %d matches, want 1", got)
	}
	if got := count(inv.Namespaces(), map[string]string{model.NamespaceNameLabel: "live"}); got != 1 {
		t.Errorf("existing namespace name label: %d matches, want 1", got)
	}
	if inv.IndexFor(model.NodeGK) != nodes || inv.IndexFor(model.PodGK) != inv.Pods() {
		t.Error("IndexFor must return the specialised indexes")
	}
	if got := inv.IndexFor(model.ServiceGK).Len(); got != 0 {
		t.Errorf("index of an absent kind has %d entries", got)
	}
}

func TestIndexRebuildsAfterAdd(t *testing.T) {
	inv := testutil.Manifests(t, "apiVersion: v1\nkind: Node\nmetadata: {name: a}\n")
	if inv.Nodes().Len() != 1 {
		t.Fatal("setup")
	}
	inv.Add(model.NewObject(map[string]interface{}{"apiVersion": "v1", "kind": "Node", "metadata": map[string]interface{}{"name": "b"}}, nil))
	if inv.Nodes().Len() != 2 {
		t.Error("an index built before Add must not go stale")
	}
}

func TestTransformDoesNotMutate(t *testing.T) {
	inv := testutil.Manifests(t, "apiVersion: v1\nkind: Node\nmetadata: {name: a, labels: {old: x, keep: v}}\n")
	before := inv.Nodes()
	after := before.Transform(func(in map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range in {
			if k != "old" {
				out[k] = v
			}
		}
		return out
	})
	if count(after, map[string]string{"old": "x"}) != 0 || count(after, map[string]string{"keep": "v"}) != 1 {
		t.Error("the transformed index must reflect the rewritten labels")
	}
	if count(before, map[string]string{"old": "x"}) != 1 {
		t.Error("the original index must be untouched")
	}
}

// The index must agree with a brute-force scan, whatever shortcut it takes.
func TestIndexAgreesWithFullScan(t *testing.T) {
	inv := bigInventory(2000, 50)
	pods := inv.Pods()
	selectors := []map[string]string{
		{"app": "app-7"}, {"app": "app-7", "tier": "t1"}, {"tier": "t0"}, {"app": "nope"}, {"app": "app-7", "tier": "none"}, {},
	}
	for _, labels := range selectors {
		m := selector.FromMap(labels)
		for _, filter := range []map[string]bool{nil, {"ns-3": true}, {"ns-3": true, "ns-4": true}, {"ghost": true}} {
			want := map[string]bool{}
			for _, tg := range pods.Targets() {
				if (filter == nil || filter[tg.Namespace]) && m.Matches(tg.Labels) {
					want[tg.Group] = true
				}
			}
			if got := pods.Count(m, filter); got != len(want) {
				t.Errorf("selector %v filter %v: index says %d, full scan says %d", labels, filter, got, len(want))
			}
		}
	}
}

// bigInventory builds pods spread over namespaces, each with app/tier labels.
func bigInventory(pods, namespaces int) *inventory.Inventory {
	inv := inventory.New()
	for i := 0; i < pods; i++ {
		inv.Add(model.NewObject(map[string]interface{}{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]interface{}{
				"name": fmt.Sprintf("pod-%d", i), "namespace": fmt.Sprintf("ns-%d", i%namespaces),
				"labels": map[string]interface{}{
					"app": fmt.Sprintf("app-%d", i%500), "tier": fmt.Sprintf("t%d", i%3), "pod-template-hash": fmt.Sprintf("h%d", i),
				},
			},
		}, nil))
	}
	return inv
}

func TestTenThousandPods(t *testing.T) {
	inv := bigInventory(10000, 100)
	pods := inv.Pods()
	if pods.Len() != 10000 {
		t.Fatalf("pods = %d", pods.Len())
	}
	// 10000 pods / 500 apps = 20 pods per app.
	if got := pods.Count(selector.FromMap(map[string]string{"app": "app-42"}), nil); got != 20 {
		t.Errorf("app-42 matches %d pods, want 20", got)
	}
	total := 0
	for s := 0; s < 2000; s++ {
		total += pods.Count(selector.FromMap(map[string]string{"app": fmt.Sprintf("app-%d", s%600)}), nil)
	}
	// Selectors 0..499 match 20 pods each, 500..599 match none; 2000 selectors cycle through 600.
	if want := (2000 - 300) * 20; total != want {
		t.Errorf("2000 selectors matched %d pods in total, want %d", total, want)
	}
}

// BenchmarkMatch10kPods measures 2000 selector lookups against 10000 pods.
func BenchmarkMatch10kPods(b *testing.B) {
	inv := bigInventory(10000, 100)
	pods := inv.Pods()
	sels := make([]model.Matcher, 2000)
	for i := range sels {
		sels[i] = selector.FromMap(map[string]string{"app": fmt.Sprintf("app-%d", i%600)})
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		for _, s := range sels {
			pods.Count(s, nil)
		}
	}
}

// BenchmarkBuildIndex10kPods measures building the pod index.
func BenchmarkBuildIndex10kPods(b *testing.B) {
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		inv := bigInventory(10000, 100)
		b.StartTimer()
		inv.Pods()
	}
}

// Snapshots written before Listed existed only have Partial entries.
func TestRegressionUnifyKeepsPartialFromOldSnapshots(t *testing.T) {
	inv := inventory.New()
	k := schema.GroupKind{Group: "b.io", Kind: "K"}
	inv.Partial[k] = "ns"
	inv.Unify("K", []string{"a.io", "b.io"})
	if inv.Partial[schema.GroupKind{Group: "a.io", Kind: "K"}] != "ns" {
		t.Errorf("partial %v", inv.Partial)
	}
}
