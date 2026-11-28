// Package inventory is the in-memory store of objects that references are
// resolved against.
package inventory

import (
	"fmt"
	"sort"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Inventory holds every loaded object, keyed by group/kind (versions are
// ignored: apps/v1 and apps/v1beta1 Deployments are the same objects).
type Inventory struct {
	objs map[schema.GroupKind]map[string]*model.Object

	// Authoritative is true when the inventory describes a whole cluster
	// (live or snapshot). Manifests alone are not authoritative.
	Authoritative bool
	// ServerVersion is the cluster version, when known.
	ServerVersion string
	// Unlisted records kinds that could not be read (for example forbidden).
	Unlisted map[schema.GroupKind]string
	// Partial records kinds that could only be listed in one namespace
	// (cluster-wide LIST forbidden); the value is that namespace.
	Partial map[schema.GroupKind]string
	// Listed records kinds that were read successfully (live or snapshot).
	Listed map[schema.GroupKind]bool
	// Checked records every kind the loader looked for, including kinds the
	// cluster does not serve. It is nil when unknown (manifests, or a
	// snapshot written before it was recorded).
	Checked map[schema.GroupKind]bool
	// Warnings collected while loading.
	Warnings []string

	pods, nodes, namespaces *Index
	generic                 map[schema.GroupKind]*Index
}

// New returns an empty inventory.
func New() *Inventory {
	return &Inventory{
		objs:     map[schema.GroupKind]map[string]*model.Object{},
		Unlisted: map[schema.GroupKind]string{},
		Partial:  map[schema.GroupKind]string{},
		Listed:   map[schema.GroupKind]bool{},
		generic:  map[schema.GroupKind]*Index{},
	}
}

func key(ns, name string) string { return ns + "/" + name }

// Add stores an object, replacing any earlier one with the same identity.
// Kinds of retired groups (extensions/v1beta1) are stored under their
// current group, so a manifest replaces the cluster's copy of the object.
func (inv *Inventory) Add(o *model.Object) { inv.addAs(model.Canonical(o.GK()), o) }

// Unify treats one kind served under several API groups (Calico's
// crd.projectcalico.org and projectcalico.org) as one: objects of every group
// are stored under the first group, and the first group counts as listed
// when any of them was. When two groups hold an object with the same name,
// the one from a manifest wins.
func (inv *Inventory) Unify(kind string, groups []string) {
	if len(groups) < 2 {
		return
	}
	canon := schema.GroupKind{Group: groups[0], Kind: kind}
	listed, unlisted, partial := false, "", ""
	for _, g := range groups {
		k := schema.GroupKind{Group: g, Kind: kind}
		// Snapshots written before Listed existed: a partial entry, or
		// cluster objects without an unlisted entry, also mean it was read.
		_, isPartial := inv.Partial[k]
		_, isUnlisted := inv.Unlisted[k]
		fromCluster := false
		for _, o := range inv.objs[k] {
			if o.Source == nil {
				fromCluster = true
				break
			}
		}
		if inv.Listed[k] || isPartial || (fromCluster && !isUnlisted) {
			if !isUnlisted && (!listed || partial != "") {
				listed, partial = true, inv.Partial[k]
			}
		} else if r, bad := inv.Unlisted[k]; bad && unlisted == "" {
			unlisted = r
		}
		if g == groups[0] {
			continue
		}
		for _, o := range inv.objs[k] {
			if prev := inv.Get(canon, o.Namespace, o.Name); prev != nil && prev.Source != nil && o.Source == nil {
				continue
			}
			inv.addAs(canon, o)
		}
		delete(inv.objs, k)
		delete(inv.generic, k)
		delete(inv.Unlisted, k)
		delete(inv.Partial, k)
		delete(inv.Listed, k)
	}
	switch {
	case listed:
		inv.Listed[canon] = true
		delete(inv.Unlisted, canon)
		if partial != "" {
			inv.Partial[canon] = partial
		} else {
			delete(inv.Partial, canon)
		}
	case unlisted != "":
		inv.Unlisted[canon] = unlisted
	}
}

func (inv *Inventory) addAs(k schema.GroupKind, o *model.Object) {
	m := inv.objs[k]
	if m == nil {
		m = map[string]*model.Object{}
		inv.objs[k] = m
	}
	m[key(o.Namespace, o.Name)] = o
	inv.pods, inv.nodes, inv.namespaces = nil, nil, nil
	delete(inv.generic, k)
}

// Get looks an object up by kind, namespace and name.
func (inv *Inventory) Get(k schema.GroupKind, ns, name string) *model.Object {
	return inv.objs[model.Canonical(k)][key(ns, name)]
}

// List returns all objects of a kind in a stable order.
func (inv *Inventory) List(k schema.GroupKind) []*model.Object {
	m := inv.objs[model.Canonical(k)]
	out := make([]*model.Object, 0, len(m))
	for _, o := range m {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Kinds returns every group/kind present, sorted.
func (inv *Inventory) Kinds() []schema.GroupKind {
	out := make([]schema.GroupKind, 0, len(inv.objs))
	for k := range inv.objs {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// All returns every object, ordered by kind, namespace and name.
func (inv *Inventory) All() []*model.Object {
	var out []*model.Object
	for _, k := range inv.Kinds() {
		out = append(out, inv.List(k)...)
	}
	return out
}

// Len returns the number of objects.
func (inv *Inventory) Len() int {
	n := 0
	for _, m := range inv.objs {
		n += len(m)
	}
	return n
}

// Controller returns the object that controls o (its ownerReference with
// controller: true), if that object is in the inventory.
func (inv *Inventory) Controller(o *model.Object) *model.Object {
	refs, _, _ := unstructured.NestedSlice(o.Raw, "metadata", "ownerReferences")
	for _, r := range refs {
		ref, ok := r.(map[string]interface{})
		if !ok {
			continue
		}
		if c, _ := ref["controller"].(bool); !c {
			continue
		}
		apiVersion, _ := ref["apiVersion"].(string)
		kind, _ := ref["kind"].(string)
		name, _ := ref["name"].(string)
		gv, _ := schema.ParseGroupVersion(apiVersion)
		gk := schema.GroupKind{Group: gv.Group, Kind: kind}
		if gk == model.NodeGK {
			continue // mirror (static) pods: the node runs them, it does not group them
		}
		// A namespaced object's owner is in its namespace or cluster-scoped.
		// Get maps a retired group (extensions) to the current one.
		if owner := inv.Get(gk, o.Namespace, name); owner != nil {
			return owner
		}
		if o.Namespace != "" {
			if owner := inv.Get(gk, "", name); owner != nil {
				return owner
			}
		}
	}
	return nil
}

// WorkloadController returns o's controller if that controller has a pod
// template of its own (a Deployment for its ReplicaSets), so o's template
// is covered by it. An operator's custom resource is not such a controller.
func (inv *Inventory) WorkloadController(o *model.Object) *model.Object {
	if c := inv.Controller(o); c != nil && TemplatePath(c) != nil {
		return c
	}
	return nil
}

// TemplatePath returns where an object keeps its pod template, or nil. For
// built-in kinds it is model.PodTemplatePath. A custom resource counts when
// it has the usual workload shape, spec.template.spec.containers (Argo
// Rollouts, OpenKruise CloneSets, ...).
func TemplatePath(o *model.Object) []string {
	k := o.GK()
	if p := model.PodTemplatePath(k); p != nil {
		return p
	}
	if _, builtin := model.Namespaced(k); builtin {
		return nil
	}
	if c, found, _ := unstructured.NestedSlice(o.Raw, "spec", "template", "spec", "containers"); found && len(c) > 0 {
		return []string{"spec", "template"}
	}
	return nil
}

// Top follows controller references to the top-level owner in the inventory.
func (inv *Inventory) Top(o *model.Object) *model.Object {
	for i := 0; i < 8; i++ {
		c := inv.Controller(o)
		if c == nil {
			break
		}
		o = c
	}
	return o
}

// Finished reports whether a Pod has run to completion.
func Finished(o *model.Object) bool {
	phase, _, _ := unstructured.NestedString(o.Raw, "status", "phase")
	return phase == "Succeeded" || phase == "Failed"
}

// Idle reports whether a workload runs no pods and never will on its own:
// a finished Job, or an old revision of a controller: a ReplicaSet scaled
// to zero while a sibling (same controller) runs or is newer. This holds
// even when the controller (an Argo Rollout, say) was not listed. The
// newest ReplicaSet of a controller scaled to zero is kept: its template
// is what will run again.
func (inv *Inventory) Idle(o *model.Object) bool {
	if JobFinished(o) {
		return true
	}
	if model.Canonical(o.GK()) != model.ReplicaSetGK || !zeroReplicas(o) {
		return false
	}
	owner := controllerRef(o)
	if owner == "" {
		return false
	}
	for _, s := range inv.List(model.ReplicaSetGK) {
		if s == o || s.Namespace != o.Namespace || controllerRef(s) != owner {
			continue
		}
		if !zeroReplicas(s) || newer(s, o) {
			return true
		}
	}
	return false
}

func zeroReplicas(o *model.Object) bool {
	v, found, _ := unstructured.NestedFieldNoCopy(o.Raw, "spec", "replicas")
	if !found {
		return false // defaults to 1
	}
	switch n := v.(type) {
	case int64:
		return n == 0
	case float64:
		return n == 0
	case int:
		return n == 0
	}
	return false
}

// controllerRef identifies o's controller ownerReference, or "".
func controllerRef(o *model.Object) string {
	refs, _, _ := unstructured.NestedSlice(o.Raw, "metadata", "ownerReferences")
	for _, r := range refs {
		if ref, ok := r.(map[string]interface{}); ok {
			if c, _ := ref["controller"].(bool); c {
				return fmt.Sprintf("%v/%v/%v", ref["kind"], ref["name"], ref["uid"])
			}
		}
	}
	return ""
}

// newer reports whether ReplicaSet a is a later revision than b: by the
// revision annotation Deployments and Argo Rollouts set, else by creation
// time (RFC 3339 strings sort in time order).
func newer(a, b *model.Object) bool {
	ra, rb := revision(a), revision(b)
	if ra != rb {
		return ra > rb
	}
	ta, _, _ := unstructured.NestedString(a.Raw, "metadata", "creationTimestamp")
	tb, _, _ := unstructured.NestedString(b.Raw, "metadata", "creationTimestamp")
	return ta > tb
}

func revision(o *model.Object) int {
	for _, k := range []string{"deployment.kubernetes.io/revision", "rollout.argoproj.io/revision"} {
		if n, err := strconv.Atoi(o.Annotations[k]); err == nil {
			return n
		}
	}
	return 0
}

// JobFinished reports whether o is a Job that has completed or failed.
func JobFinished(o *model.Object) bool {
	if o.GK() != (schema.GroupKind{Group: "batch", Kind: "Job"}) {
		return false
	}
	conds, _, _ := unstructured.NestedSlice(o.Raw, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]interface{})
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); (t == "Complete" || t == "Failed") && m["status"] == "True" {
			return true
		}
	}
	return false
}

// Pods indexes pod-like targets: running Pods plus one "virtual pod" per
// workload pod template. Targets sharing a top-level owner count once.
func (inv *Inventory) Pods() *Index {
	if inv.pods != nil {
		return inv.pods
	}
	var ts []*Target
	for _, o := range inv.List(model.PodGK) {
		if Finished(o) {
			continue
		}
		ts = append(ts, &Target{Namespace: o.Namespace, Name: o.Name, Labels: o.Labels, Group: inv.Top(o).ID(), Obj: o})
	}
	for _, k := range inv.Kinds() {
		if _, builtin := model.Namespaced(k); k == model.PodGK || (builtin && model.PodTemplatePath(k) == nil) {
			continue // Pods are above; other built-in kinds have no template
		}
		for _, o := range inv.List(k) {
			path := TemplatePath(o)
			if len(path) == 0 { // not a workload
				continue
			}
			// A template of an object a controller owns (an old ReplicaSet
			// of a Deployment, a CronJob's Job) is covered by the
			// controller's own template; old revisions run no pods. A
			// finished Job's template runs no pods either.
			if inv.WorkloadController(o) != nil || inv.Idle(o) {
				continue
			}
			tmpl, found, _ := unstructured.NestedMap(o.Raw, path...)
			if !found {
				continue
			}
			meta, _ := tmpl["metadata"].(map[string]interface{})
			labels := model.StringMap(meta["labels"])
			ts = append(ts, &Target{Namespace: o.Namespace, Name: o.Name, Labels: labels, Group: inv.Top(o).ID(), Obj: o})
		}
	}
	inv.pods = NewIndex(ts)
	return inv.pods
}

// Nodes indexes Nodes. The node name is exposed under model.NodeNameKey.
func (inv *Inventory) Nodes() *Index {
	if inv.nodes == nil {
		inv.nodes = inv.plainIndex(model.NodeGK, model.NodeNameKey)
	}
	return inv.nodes
}

// Namespaces indexes Namespaces, with kubernetes.io/metadata.name present.
func (inv *Inventory) Namespaces() *Index {
	if inv.namespaces == nil {
		inv.namespaces = inv.plainIndex(model.NamespaceGK, model.NamespaceNameLabel)
	}
	return inv.namespaces
}

// IndexFor returns the label index for any kind.
func (inv *Inventory) IndexFor(k schema.GroupKind) *Index {
	switch k {
	case model.PodGK:
		return inv.Pods()
	case model.NodeGK:
		return inv.Nodes()
	case model.NamespaceGK:
		return inv.Namespaces()
	}
	if ix := inv.generic[k]; ix != nil {
		return ix
	}
	ix := inv.plainIndex(k, "")
	inv.generic[k] = ix
	return ix
}

func (inv *Inventory) plainIndex(k schema.GroupKind, nameKey string) *Index {
	var ts []*Target
	for _, o := range inv.List(k) {
		labels := o.Labels
		if nameKey != "" {
			labels = make(map[string]string, len(o.Labels)+1)
			for lk, lv := range o.Labels {
				labels[lk] = lv
			}
			if _, ok := labels[nameKey]; !ok {
				labels[nameKey] = o.Name
			}
		}
		ts = append(ts, &Target{Namespace: o.Namespace, Name: o.Name, Labels: labels, Group: o.ID(), Obj: o})
	}
	return NewIndex(ts)
}

// Target is one thing a selector can match.
type Target struct {
	Namespace string
	Name      string
	Labels    map[string]string
	Group     string // targets with the same group count as one match
	Obj       *model.Object
}

// Index answers "how many distinct targets match this selector" quickly.
type Index struct {
	all  []*Target
	byNS map[string][]*Target
	byKV map[string][]*Target
}

// NewIndex builds an index over targets.
func NewIndex(ts []*Target) *Index {
	ix := &Index{all: ts, byNS: map[string][]*Target{}, byKV: map[string][]*Target{}}
	for _, t := range ts {
		ix.byNS[t.Namespace] = append(ix.byNS[t.Namespace], t)
		for k, v := range t.Labels {
			kv := k + "\x00" + v
			ix.byKV[kv] = append(ix.byKV[kv], t)
		}
	}
	return ix
}

// Len returns the number of targets.
func (ix *Index) Len() int { return len(ix.all) }

// Targets returns every target.
func (ix *Index) Targets() []*Target { return ix.all }

// Count returns how many distinct groups match m. namespaces limits the
// search; nil means everywhere.
func (ix *Index) Count(m model.Matcher, namespaces map[string]bool) int {
	return len(ix.Match(m, namespaces))
}

// Match returns one representative target per matching group.
func (ix *Index) Match(m model.Matcher, namespaces map[string]bool) []*Target {
	cands := ix.candidates(m, namespaces)
	seen := map[string]bool{}
	var out []*Target
	for _, t := range cands {
		if namespaces != nil && !namespaces[t.Namespace] {
			continue
		}
		if seen[t.Group] || !m.Matches(t.Labels) {
			continue
		}
		seen[t.Group] = true
		out = append(out, t)
	}
	return out
}

// candidates picks the smallest pre-filtered list that must contain every match.
func (ix *Index) candidates(m model.Matcher, namespaces map[string]bool) []*Target {
	best := ix.all
	if len(namespaces) == 1 {
		for ns := range namespaces {
			best = ix.byNS[ns]
		}
	}
	for _, p := range m.RequiredPairs() {
		if l := ix.byKV[p[0]+"\x00"+p[1]]; len(l) < len(best) {
			best = l
		}
	}
	return best
}

// Transform returns a new index whose labels are rewritten by f. It is used
// to simulate label changes; f must not modify its argument.
func (ix *Index) Transform(f func(map[string]string) map[string]string) *Index {
	ts := make([]*Target, len(ix.all))
	for i, t := range ix.all {
		c := *t
		c.Labels = f(t.Labels)
		ts[i] = &c
	}
	return NewIndex(ts)
}
