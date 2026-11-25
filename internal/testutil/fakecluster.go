package testutil

import (
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	fakemetadata "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/source"
)

// FakeCluster serves YAML objects through fake discovery, dynamic and
// metadata clients. Kinds that are not built in are served as CRDs with
// resource name lower(kind)+"s". Verbs records every API call.
type FakeCluster struct {
	Clients *source.Clients
	mu      sync.Mutex
	verbs   []string
}

// Verbs returns the API calls made so far as "verb resource".
func (f *FakeCluster) Verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.verbs...)
}

func (f *FakeCluster) record(a k8stesting.Action) (bool, runtime.Object, error) {
	f.mu.Lock()
	f.verbs = append(f.verbs, a.GetVerb()+" "+a.GetResource().Resource)
	f.mu.Unlock()
	return false, nil, nil
}

// NewFakeCluster builds a fake cluster of the given version.
func NewFakeCluster(t testing.TB, gitVersion, yaml string) *FakeCluster {
	t.Helper()
	inv := Manifests(t, yaml)
	fc := &FakeCluster{}

	type res struct {
		gvr        schema.GroupVersionResource
		kind       string
		namespaced bool
	}
	resources := map[schema.GroupKind]res{}
	for _, k := range model.BuiltinKinds {
		resources[k.GK] = res{schema.GroupVersion{Group: k.GK.Group, Version: k.Version}.WithResource(k.Resource), k.GK.Kind, k.Namespaced}
	}

	var dynObjs []runtime.Object
	var mdObjs []runtime.Object
	for _, o := range inv.All() {
		gk := o.GK()
		if _, ok := resources[gk]; !ok {
			gv, _ := schema.ParseGroupVersion(o.APIVersion)
			resources[gk] = res{gv.WithResource(strings.ToLower(o.Kind) + "s"), o.Kind, o.Namespace != ""}
		}
		r := resources[gk]
		if gk == model.SecretGK || gk == model.ConfigMapGK {
			mdObjs = append(mdObjs, &metav1.PartialObjectMetadata{
				TypeMeta:   metav1.TypeMeta{APIVersion: r.gvr.GroupVersion().String(), Kind: o.Kind},
				ObjectMeta: metav1.ObjectMeta{Name: o.Name, Namespace: o.Namespace, Labels: o.Labels, Annotations: o.Annotations},
			})
			continue
		}
		u := &unstructured.Unstructured{Object: runtime.DeepCopyJSON(o.Raw)}
		u.SetAPIVersion(r.gvr.GroupVersion().String())
		dynObjs = append(dynObjs, u)
	}

	listKinds := map[schema.GroupVersionResource]string{}
	byGV := map[string][]metav1.APIResource{}
	for _, r := range resources {
		listKinds[r.gvr] = r.kind + "List"
		gv := r.gvr.GroupVersion().String()
		byGV[gv] = append(byGV[gv], metav1.APIResource{Name: r.gvr.Resource, Kind: r.kind, Namespaced: r.namespaced, Verbs: []string{"get", "list", "watch"}})
	}

	dyn := fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, dynObjs...)
	dyn.PrependReactor("*", "*", fc.record)
	mscheme := fakemetadata.NewTestScheme()
	if err := metav1.AddMetaToScheme(mscheme); err != nil {
		t.Fatal(err)
	}
	md := fakemetadata.NewSimpleMetadataClient(mscheme, mdObjs...)
	md.PrependReactor("*", "*", fc.record)

	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}, FakedServerVersion: &version.Info{GitVersion: gitVersion}}
	for gv, rs := range byGV {
		disc.Resources = append(disc.Resources, &metav1.APIResourceList{GroupVersion: gv, APIResources: rs})
	}
	fc.Clients = &source.Clients{Discovery: disc, Dynamic: dyn, Metadata: md}
	return fc
}

// Connect returns a connect function that hands out this cluster.
func (f *FakeCluster) Connect() func(source.ConnectOptions) (*source.Clients, error) {
	return func(source.ConnectOptions) (*source.Clients, error) { return f.Clients, nil }
}
