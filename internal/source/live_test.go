package source

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	fakemetadata "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

func obj(apiVersion, kind, ns, name string, extra map[string]interface{}) *unstructured.Unstructured {
	meta := map[string]interface{}{"name": name}
	if ns != "" {
		meta["namespace"] = ns
	}
	u := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
	for k, v := range extra {
		u.Object[k] = v
	}
	return u
}

type recorder struct {
	mu      sync.Mutex
	actions []string
}

func (r *recorder) record(a k8stesting.Action) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions = append(r.actions, a.GetVerb()+" "+a.GetResource().Resource)
}

func fakeClients(t *testing.T, forbidden map[string]bool) (*Clients, *recorder) {
	t.Helper()
	scheme := runtime.NewScheme()
	gvrToList := map[schema.GroupVersionResource]string{}
	for _, k := range model.BuiltinKinds {
		gv := schema.GroupVersion{Group: k.GK.Group, Version: k.Version}
		gvrToList[gv.WithResource(k.Resource)] = k.GK.Kind + "List"
	}
	gvrToList[schema.GroupVersionResource{Group: "crd.projectcalico.org", Version: "v1", Resource: "bgppeers"}] = "BGPPeerList"

	pod := obj("v1", "Pod", "shop", "web", map[string]interface{}{"spec": map[string]interface{}{"containers": []interface{}{}}})
	unstructured.SetNestedStringMap(pod.Object, map[string]string{"app": "web"}, "metadata", "labels")
	unstructured.SetNestedField(pod.Object, []interface{}{map[string]interface{}{"manager": "kubectl"}}, "metadata", "managedFields")
	unstructured.SetNestedStringMap(pod.Object, map[string]string{lastApplied: "{}", "keep": "me"}, "metadata", "annotations")
	node := obj("v1", "Node", "", "n1", nil)
	peer := obj("crd.projectcalico.org/v1", "BGPPeer", "", "rr", map[string]interface{}{"spec": map[string]interface{}{"nodeSelector": "all()"}})
	dyn := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrToList, pod, node, peer)

	rec := &recorder{}
	dyn.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		rec.record(a)
		if forbidden[a.GetResource().Resource] {
			if a.GetNamespace() == "" {
				return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", fmt.Errorf("no"))
			}
		}
		return false, nil, nil
	})

	mscheme := fakemetadata.NewTestScheme()
	if err := metav1.AddMetaToScheme(mscheme); err != nil {
		t.Fatal(err)
	}
	secret := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "shop", Labels: map[string]string{"a": "b"}, Annotations: map[string]string{lastApplied: "{\"data\":{\"password\":\"hunter2\"}}"}},
	}
	md := fakemetadata.NewSimpleMetadataClient(mscheme, secret)
	md.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		rec.record(a)
		if forbidden[a.GetResource().Resource] && a.GetNamespace() == "" {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", fmt.Errorf("no"))
		}
		return false, nil, nil
	})

	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}, FakedServerVersion: &version.Info{GitVersion: "v1.30.4"}}
	byGV := map[string][]metav1.APIResource{}
	for _, k := range model.BuiltinKinds {
		if k.GK == model.RuntimeClassGK {
			continue // pretend this cluster does not serve it
		}
		gv := schema.GroupVersion{Group: k.GK.Group, Version: k.Version}.String()
		byGV[gv] = append(byGV[gv], metav1.APIResource{Name: k.Resource, Kind: k.GK.Kind, Namespaced: k.Namespaced, Verbs: []string{"get", "list", "watch"}})
		if k.GK == model.PodGK {
			byGV[gv] = append(byGV[gv], metav1.APIResource{Name: "pods/log", Kind: "Pod", Namespaced: true, Verbs: []string{"get"}})
		}
	}
	byGV["crd.projectcalico.org/v1"] = []metav1.APIResource{
		{Name: "bgppeers", Kind: "BGPPeer", Verbs: []string{"list"}},
		{Name: "felixconfigurations", Kind: "FelixConfiguration", Verbs: []string{"list"}},
	}
	for gv, rs := range byGV {
		disc.Resources = append(disc.Resources, &metav1.APIResourceList{GroupVersion: gv, APIResources: rs})
	}
	return &Clients{Discovery: disc, Dynamic: dyn, Metadata: md}, rec
}

func TestLoadLive(t *testing.T) {
	c, rec := fakeClients(t, nil)
	inv := inventory.New()
	err := LoadLive(context.Background(), c, inv, LiveOptions{Extra: []ExtraKind{
		{Groups: []string{"projectcalico.org", "crd.projectcalico.org"}, Kind: "BGPPeer"},
		{Groups: []string{"cilium.io"}, Kind: "CiliumNetworkPolicy"}, // not served: ignored
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Authoritative || inv.ServerVersion != "1.30.4" {
		t.Errorf("authoritative=%v version=%q", inv.Authoritative, inv.ServerVersion)
	}
	pod := inv.Get(model.PodGK, "shop", "web")
	if pod == nil || pod.Labels["app"] != "web" {
		t.Fatalf("pod not loaded: %+v", pod)
	}
	if _, has, _ := unstructured.NestedFieldNoCopy(pod.Raw, "metadata", "managedFields"); has {
		t.Error("managedFields must be dropped")
	}
	if _, has := pod.Annotations[lastApplied]; has {
		t.Error("last-applied-configuration must be dropped")
	}
	if inv.Get(model.NodeGK, "", "n1") == nil {
		t.Error("node not loaded")
	}
	if inv.Get(schema.GroupKind{Group: "crd.projectcalico.org", Kind: "BGPPeer"}, "", "rr") == nil {
		t.Error("CRD kind from a rule not loaded")
	}

	secret := inv.Get(model.SecretGK, "shop", "creds")
	if secret == nil {
		t.Fatal("secret not loaded")
	}
	if secret.Labels["a"] != "b" {
		t.Error("secret labels lost")
	}
	if _, has := secret.Raw["data"]; has {
		t.Error("secret data must never be present")
	}
	if strings.Contains(fmt.Sprint(secret.Raw), "hunter2") {
		t.Error("secret content leaked through annotations")
	}

	listed := map[string]int{}
	for _, a := range rec.actions {
		if a == "" {
			continue
		}
		parts := strings.SplitN(a, " ", 2)
		if parts[0] != "list" {
			t.Errorf("only list calls are allowed, saw %q", a)
		}
		listed[parts[1]]++
	}
	for res, n := range listed {
		if n != 1 {
			t.Errorf("%s listed %d times, want once", res, n)
		}
	}
	if listed["felixconfigurations"] != 0 {
		t.Error("CRD kinds no rule needs must not be listed")
	}
	if listed["runtimeclasses"] != 0 {
		t.Error("kinds the server does not serve must not be listed")
	}
	if listed["secrets"] != 1 || listed["configmaps"] != 1 {
		t.Errorf("secrets and configmaps should be listed once through the metadata client: %v", listed)
	}
}

func TestLoadLiveForbidden(t *testing.T) {
	c, _ := fakeClients(t, map[string]bool{"secrets": true, "nodes": true})
	inv := inventory.New()
	if err := LoadLive(context.Background(), c, inv, LiveOptions{Namespace: "shop"}); err != nil {
		t.Fatal(err)
	}
	// Secrets: cluster-wide list forbidden, retried in the namespace.
	if inv.Get(model.SecretGK, "shop", "creds") == nil {
		t.Error("secrets should be listed in -n namespace when a cluster-wide list is forbidden")
	}
	if _, bad := inv.Unlisted[model.SecretGK]; bad {
		t.Error("secrets were listed after the retry")
	}
	// Nodes are cluster-scoped: no retry possible.
	if reason := inv.Unlisted[model.NodeGK]; reason != "list is forbidden" {
		t.Errorf("unlisted nodes: %q", reason)
	}
	if len(inv.Warnings) == 0 {
		t.Error("a forbidden list should produce a warning")
	}
}

func TestRegressionForbiddenFallbackIsMarkedPartial(t *testing.T) {
	c, _ := fakeClients(t, map[string]bool{"secrets": true})
	inv := inventory.New()
	if err := LoadLive(context.Background(), c, inv, LiveOptions{Namespace: "shop"}); err != nil {
		t.Fatal(err)
	}
	if inv.Partial[model.SecretGK] != "shop" {
		t.Errorf("a namespace-only fallback must be recorded as partial: %v", inv.Partial)
	}
	var buf bytes.Buffer
	if err := WriteSnapshot(inv, &buf, time.Now()); err != nil {
		t.Fatal(err)
	}
	back := inventory.New()
	if err := LoadSnapshot(back, &buf); err != nil {
		t.Fatal(err)
	}
	if back.Partial[model.SecretGK] != "shop" {
		t.Error("partial kinds must survive a snapshot round trip")
	}
}
