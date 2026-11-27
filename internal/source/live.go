package source

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Clients are the read-only API clients the live loader uses. Only LIST
// (and discovery GETs) are ever issued.
type Clients struct {
	Discovery discovery.DiscoveryInterface
	Dynamic   dynamic.Interface
	Metadata  metadata.Interface
}

// ConnectOptions selects the cluster and identity.
type ConnectOptions struct {
	Kubeconfig string
	Context    string
	As         string // impersonate this user (kubectl --as)
}

// Connect builds clients from kubeconfig, falling back to in-cluster config.
func Connect(o ConnectOptions) (*Clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if o.Kubeconfig != "" {
		rules.ExplicitPath = o.Kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: o.Context}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	cfg.UserAgent = "kubectl-dangling"
	if o.As != "" {
		cfg.Impersonate = rest.ImpersonationConfig{UserName: o.As}
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	md, err := metadata.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Clients{Discovery: dc, Dynamic: dyn, Metadata: md}, nil
}

// ExtraKind is a CRD kind a rule file needs. The same objects may be served
// under several groups; the first group the cluster serves is listed.
type ExtraKind struct {
	Groups []string
	Kind   string
}

// LiveOptions controls live loading.
type LiveOptions struct {
	Extra []ExtraKind
	// Namespace is used only as a fallback: when a cluster-wide LIST of a
	// namespaced kind is forbidden, the kind is listed in this namespace.
	Namespace string
	// PageSize for LIST calls; 0 means 500.
	PageSize int64
}

type listJob struct {
	gk           schema.GroupKind
	gvr          schema.GroupVersionResource
	namespaced   bool
	metadataOnly bool
}

// LoadLive lists every needed kind once and fills inv.
func LoadLive(ctx context.Context, c *Clients, inv *inventory.Inventory, opts LiveOptions) error {
	if v, err := c.Discovery.ServerVersion(); err == nil {
		inv.ServerVersion = strings.TrimPrefix(v.GitVersion, "v")
	}
	// Partial discovery failures (a broken aggregated API) must not stop us.
	lists, err := discovery.ServerPreferredResources(c.Discovery)
	if err != nil && len(lists) == 0 {
		return fmt.Errorf("API discovery failed: %w", err)
	}
	// Kinds in groups whose discovery failed are unknown, not absent.
	failed := map[string]string{}
	if err != nil {
		var gerr *discovery.ErrGroupDiscoveryFailed
		if errors.As(err, &gerr) {
			for gv, e := range gerr.Groups {
				failed[gv.Group] = "API discovery failed: " + e.Error()
			}
		} else {
			inv.Warnings = append(inv.Warnings, "API discovery was incomplete: "+err.Error())
		}
		for _, g := range sortedStrings(failed) {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("cannot discover API group %s: %s", groupName(g), failed[g]))
		}
	}
	inv.Checked = map[schema.GroupKind]bool{}
	// look records the outcome for a kind that has no list job.
	look := func(k schema.GroupKind) {
		if reason, bad := failed[k.Group]; bad {
			inv.Unlisted[k] = reason
			return
		}
		inv.Checked[k] = true // not served by this cluster
	}
	served := map[schema.GroupKind]listJob{}
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !hasVerb(r.Verbs, "list") {
				continue
			}
			k := schema.GroupKind{Group: gv.Group, Kind: r.Kind}
			if _, dup := served[k]; dup {
				continue
			}
			served[k] = listJob{gk: k, gvr: gv.WithResource(r.Name), namespaced: r.Namespaced}
		}
	}

	var jobs []listJob
	for _, ki := range model.BuiltinKinds {
		j, ok := served[ki.GK]
		if !ok {
			look(ki.GK) // for example no RuntimeClass API
			continue
		}
		j.metadataOnly = ki.MetadataOnly
		jobs = append(jobs, j)
	}
	seen := map[schema.GroupKind]bool{}
	for _, e := range opts.Extra {
		found := false
		for _, g := range e.Groups {
			k := schema.GroupKind{Group: g, Kind: e.Kind}
			if _, builtin := model.Namespaced(k); builtin {
				found = true
				break
			}
			if j, ok := served[k]; ok {
				if !seen[k] {
					seen[k] = true
					jobs = append(jobs, j)
				}
				found = true
				break
			}
		}
		if !found {
			for _, g := range e.Groups {
				look(schema.GroupKind{Group: g, Kind: e.Kind})
			}
		}
	}

	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = 500
	}
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 8)
	)
	for _, j := range jobs {
		wg.Add(1)
		go func(j listJob) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			objs, err := listAll(ctx, c, j, "", pageSize)
			partial := false
			if err != nil && apierrors.IsForbidden(err) && j.namespaced && opts.Namespace != "" {
				objs, err = listAll(ctx, c, j, opts.Namespace, pageSize)
				partial = err == nil
			}
			mu.Lock()
			defer mu.Unlock()
			inv.Checked[j.gk] = true
			if err == nil {
				inv.Listed[j.gk] = true
			}
			if partial {
				inv.Partial[j.gk] = opts.Namespace
				inv.Warnings = append(inv.Warnings, fmt.Sprintf("cannot list %s in all namespaces; listed namespace %s only", j.gvr.Resource, opts.Namespace))
			}
			if err != nil {
				reason := "list failed: " + err.Error()
				if apierrors.IsForbidden(err) {
					reason = "list is forbidden"
				}
				inv.Unlisted[j.gk] = reason
				inv.Warnings = append(inv.Warnings, fmt.Sprintf("cannot list %s: %v", j.gvr.Resource, err))
				return
			}
			for _, o := range objs {
				inv.Add(o)
			}
		}(j)
	}
	wg.Wait()
	sort.Strings(inv.Warnings)
	inv.Authoritative = true
	return ctx.Err()
}

func sortedStrings(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func groupName(g string) string {
	if g == "" {
		return "core"
	}
	return g
}

func hasVerb(verbs []string, v string) bool {
	for _, x := range verbs {
		if x == v {
			return true
		}
	}
	return false
}

// listAll pages through one kind.
func listAll(ctx context.Context, c *Clients, j listJob, ns string, pageSize int64) ([]*model.Object, error) {
	apiVersion := j.gvr.GroupVersion().String()
	var out []*model.Object
	cont := ""
	for {
		lo := metav1.ListOptions{Limit: pageSize, Continue: cont}
		if j.metadataOnly {
			l, err := c.Metadata.Resource(j.gvr).Namespace(ns).List(ctx, lo)
			if err != nil {
				return nil, err
			}
			for i := range l.Items {
				it := &l.Items[i]
				meta := map[string]interface{}{"name": it.Name}
				if it.Namespace != "" {
					meta["namespace"] = it.Namespace
				}
				if len(it.Labels) > 0 {
					meta["labels"] = toAnyMap(it.Labels)
				}
				if ann := cleanAnnotations(it.Annotations); len(ann) > 0 {
					meta["annotations"] = toAnyMap(ann)
				}
				raw := map[string]interface{}{"apiVersion": apiVersion, "kind": j.gk.Kind, "metadata": meta}
				if o := model.NewObject(raw, nil); o != nil {
					out = append(out, o)
				}
			}
			cont = l.Continue
		} else {
			l, err := c.Dynamic.Resource(j.gvr).Namespace(ns).List(ctx, lo)
			if err != nil {
				return nil, err
			}
			for i := range l.Items {
				raw := l.Items[i].Object
				raw["apiVersion"], raw["kind"] = apiVersion, j.gk.Kind
				unstructured.RemoveNestedField(raw, "metadata", "managedFields")
				unstructured.RemoveNestedField(raw, "metadata", "annotations", lastApplied)
				if o := model.NewObject(raw, nil); o != nil {
					out = append(out, o)
				}
			}
			cont = l.GetContinue()
		}
		if cont == "" {
			return out, nil
		}
	}
}

const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

func cleanAnnotations(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if k != lastApplied {
			out[k] = v
		}
	}
	return out
}

func toAnyMap(in map[string]string) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
