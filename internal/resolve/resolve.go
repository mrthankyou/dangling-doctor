// Package resolve checks references against the inventory and turns the
// ones that point to nothing into findings.
package resolve

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/extract"
	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
)

// Options tunes resolution.
type Options struct {
	// Risky turns on the single-match check.
	Risky bool
	// AssumeExternal lists kinds (lower case) whose missing objects are not
	// reported, because they are created outside the checked manifests.
	AssumeExternal map[string]bool
	// Plan is the upgrade to simulate; nil for none.
	Plan *upgrade.Plan
	// Changes is the label-change data, used for hints even without a plan.
	Changes []upgrade.Change
}

type resolver struct {
	inv  *inventory.Inventory
	opts Options
	sim  map[schema.GroupKind]*inventory.Index
	done map[string]*model.Finding // by owner + field path: the finding a reference produced

	creators map[schema.GroupKind]map[string]string // see creator
}

// Resolve returns the findings for refs, sorted.
func Resolve(inv *inventory.Inventory, refs []model.Reference, opts Options) []model.Finding {
	r := &resolver{inv: inv, opts: opts, sim: map[schema.GroupKind]*inventory.Index{}, done: map[string]*model.Finding{}}
	var out []model.Finding
	for i := range refs {
		ref := refs[i]
		var parent *model.Finding
		if ref.ParentPath != "" {
			parent = r.done[refKey(ref.Owner, ref.ParentPath)]
		}
		if parent != nil && parent.Severity == model.Broken {
			continue // hidden whatever it says (see hides); skip the lookup
		}
		f := r.one(ref)
		if f == nil || (parent != nil && hides(parent, f)) {
			continue
		}
		r.done[refKey(ref.Owner, ref.FieldPath)] = f
		out = append(out, *f)
	}
	Sort(out)
	return out
}

// hides reports whether a parent finding already says what a child
// finding would. Children are the parts of a parent reference (one
// nodeSelectorTerm of the required node affinity, a preferred term under
// the nodeSelector or required affinity); they are reported only when they
// add something:
//
//	parent                    | child hidden
//	--------------------------+-------------------------------------------
//	BROKEN (any check)        | always: fix the parent first
//	INFO (not checked)        | INFO children; verdicts reached without a
//	                          | lookup (empty term, removed label) stay
//	RISKY upgrade-label-*     | children with the same check and reason
//	                          | (a deprecated nodeSelector label repeats in
//	                          | every required term); a child naming other
//	                          | labels stays
//	RISKY other (one match)   | never: a dead term is news
//	no finding                | never
func hides(parent, child *model.Finding) bool {
	switch parent.Severity {
	case model.Broken:
		return true
	case model.Info:
		return child.Severity == model.Info
	case model.Risky:
		return isUpgradeCheck(parent.Check) && child.Check == parent.Check && child.Reason == parent.Reason
	}
	return false
}

func isUpgradeCheck(c string) bool {
	return c == extract.CheckUpgradeLabelRemoved || c == extract.CheckUpgradeLabelDeprec
}

func refKey(o *model.Object, path string) string {
	return o.APIVersion + "\x00" + o.ID() + "\x00" + path
}

// Sort orders findings by severity, then owner, then field path.
func Sort(fs []model.Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.Severity.Rank() != b.Severity.Rank() {
			return a.Severity.Rank() < b.Severity.Rank()
		}
		if x, y := a.Ref.Owner.ID(), b.Ref.Owner.ID(); x != y {
			return x < y
		}
		if a.Ref.FieldPath != b.Ref.FieldPath {
			return naturalLess(a.Ref.FieldPath, b.Ref.FieldPath)
		}
		return a.Check < b.Check
	})
}

func (r *resolver) one(ref model.Reference) *model.Finding {
	if ref.FixedReason != "" {
		check := ref.Check
		if ref.FixedCheck != "" {
			check = ref.FixedCheck
		}
		return &model.Finding{Ref: ref, Check: check, Severity: ref.FixedSeverity, Reason: ref.FixedReason}
	}
	if reason, bad := r.inv.Unlisted[ref.Target]; bad {
		return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
			Reason: fmt.Sprintf("not checked: %s objects could not be read (%s)", ref.Target.Kind, reason)}
	}
	if ref.Selector != nil {
		return r.selector(ref)
	}
	return r.name(ref)
}

// miss builds the finding for a reference that resolves to nothing.
// elsewhere, if set, says why the target is probably created outside the
// manifests; the miss is then INFO.
func (r *resolver) miss(ref model.Reference, target schema.GroupKind, check, reason, elsewhere string) *model.Finding {
	if r.opts.AssumeExternal[strings.ToLower(target.Kind)] {
		return nil
	}
	f := &model.Finding{Ref: ref, Check: check, Severity: model.Broken, Reason: reason}
	switch {
	case !r.inv.Authoritative && model.InfraKinds[target]:
		f.Severity = model.Info
		f.Reason = fmt.Sprintf("not checked: %s objects come from the cluster; pass --snapshot or run against a cluster (%s)",
			target.Kind, reason)
	case elsewhere != "":
		f.Severity = model.Info
		f.Reason = fmt.Sprintf("not checked: %s (%s)", elsewhere, reason)
	case ref.Soft:
		f.Severity = model.Risky
		f.Reason += " (this term is optional, so nothing is blocked)"
	case ref.MissSeverity != "":
		f.Severity = ref.MissSeverity
	}
	return f
}

func plural(k schema.GroupKind) string {
	kind := strings.ToLower(k.Kind)
	if strings.HasSuffix(kind, "s") {
		return kind + "es"
	}
	if strings.HasSuffix(kind, "y") && len(kind) > 1 && !strings.ContainsRune("aeiou", rune(kind[len(kind)-2])) {
		return kind[:len(kind)-1] + "ies" // policy → policies, but gateway → gateways
	}
	return kind + "s"
}

func (r *resolver) selector(ref model.Reference) *model.Finding {
	target := ref.Target
	ix := r.inv.IndexFor(target)

	// Where to look.
	var filter map[string]bool
	where := ""
	namespaced, known := model.Namespaced(target)
	if !known {
		namespaced = !ref.AllNamespaces
	}
	if namespaced && !ref.AllNamespaces {
		filter = map[string]bool{}
		for _, ns := range ref.Namespaces {
			filter[ns] = true
		}
		if ref.NamespaceSelector != nil {
			if reason, bad := r.inv.Unlisted[model.NamespaceGK]; bad {
				return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
					Reason: fmt.Sprintf("not checked: the namespace selector needs Namespace objects, which could not be read (%s)", reason)}
			}
			matched := r.inv.Namespaces().Match(ref.NamespaceSelector, nil)
			if len(matched) == 0 && len(ref.Namespaces) == 0 {
				check := ref.Check
				if check == extract.CheckNetpolPodSelector {
					check = extract.CheckNetpolNSSelector
				}
				nsRef := ref
				nsRef.Target, nsRef.Selector = model.NamespaceGK, ref.NamespaceSelector
				nsRef.NamespaceSelector = nil
				return r.miss(nsRef, model.NamespaceGK, check, "namespace selector matches no namespaces", "")
			}
			for _, t := range matched {
				filter[t.Name] = true
			}
			where = " in the selected namespaces"
		} else if len(ref.Namespaces) > 0 {
			where = " in namespaces " + strings.Join(ref.Namespaces, ", ")
		} else {
			ns := ref.Owner.Namespace
			if ref.Namespace != "" {
				ns = ref.Namespace
			}
			filter[ns] = true
			where = " in namespace " + ns
		}
	} else if namespaced {
		where = " in any namespace"
	}

	matches := ix.Match(ref.Selector, filter)
	count := len(matches)
	required := ref.Selector.RequiredKeys()
	// Targets are known when the inventory is a whole cluster (or the
	// manifests brought some), and the search stays inside what was listed.
	// Manifests that include a few cluster-provided objects (a Node) do not
	// describe all of them.
	targetsKnown := (r.inv.Authoritative || (ix.Len() > 0 && !model.InfraKinds[target])) && r.covered(target, filter)

	// Upgrade check.
	if p := r.opts.Plan; p != nil && !p.NoOp() {
		removed := p.Removed(target.Kind)
		if len(removed) > 0 && targetsKnown && count > 0 {
			if after := r.simulated(target, ix, removed).Count(ref.Selector, filter); after == 0 {
				return r.upgradeFinding(ref, count, fmt.Sprintf("matches %d %s today but none after upgrading to %s: %s",
					count, pluralN(target, count), p.Target, describeChanges(mentioned(ref.Selector, required, removed), removed, "is removed in")))
			}
		}
		if len(removed) > 0 && !targetsKnown {
			if hit := intersect(required, removed); len(hit) > 0 {
				return r.upgradeFinding(ref, 0, "will match nothing after upgrading to "+p.Target.String()+": "+describeChanges(hit, removed, "is removed in"))
			}
		}
	}
	// Deprecated labels are worth reporting whether or not the targets are known.
	if p := r.opts.Plan; p != nil && (count > 0 || !targetsKnown) {
		dep := p.Deprecated(target.Kind)
		if hit := intersect(required, dep); len(hit) > 0 {
			return &model.Finding{Ref: ref, Check: extract.CheckUpgradeLabelDeprec, Severity: model.Risky, Matches: count,
				Reason: describeChanges(hit, dep, "is deprecated since")}
		}
	}

	if count == 0 {
		reason := fmt.Sprintf("selector matches no %s%s", plural(target), where)
		if hit := intersect(required, upgrade.RemovedEver(r.opts.Changes, target.Kind)); len(hit) > 0 {
			reason += "; " + describeChanges(hit, upgrade.RemovedEver(r.opts.Changes, target.Kind), "was removed in")
		}
		if ref.NamespaceSelector != nil && !r.inv.Authoritative {
			// Manifests: namespaces without a Namespace object have unknown
			// labels, so the selector may well pick them.
			unknown := map[string]bool{}
			for _, t := range ix.Targets() {
				if r.inv.Get(model.NamespaceGK, "", t.Namespace) == nil {
					unknown[t.Namespace] = true
				}
			}
			if len(unknown) > 0 && ix.Count(ref.Selector, unknown) > 0 {
				return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
					Reason: "not checked: matching pods exist in namespaces whose labels are unknown (no Namespace manifest); pass --snapshot or run against a cluster (" + reason + ")"}
			}
		}
		if target == model.PodGK {
			// Pods that are not running now (a CronJob's) are only known
			// from their Job or CronJob template. Other workloads' pods
			// run, so the Pod list has them: an unreadable kind there (an
			// older ClusterRole without replicationcontrollers) must not
			// turn every pod-selector miss into INFO.
			for _, k := range []schema.GroupKind{model.JobGK, model.CronJobGK} {
				if why, bad := r.inv.Unlisted[k]; bad {
					return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
						Reason: fmt.Sprintf("not checked: %s objects, whose pod templates may match, could not be read (%s; %s)", k.Kind, why, reason)}
				}
			}
		}
		if ns, partial := r.inv.Partial[target]; partial && !r.covered(target, filter) {
			return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
				Reason: fmt.Sprintf("not checked: %s objects could only be listed in namespace %s (%s)", target.Kind, ns, reason)}
		}
		elsewhere := ""
		if other := elsewhereMatches(ix.Match(ref.Selector, nil), filter); other != "" {
			// The selector does match, in the wrong namespace: a mistake
			// the manifests prove, whatever else may create targets.
			reason += "; it matches " + plural(target) + " in namespace " + other
		} else {
			elsewhere = r.elsewhere(ref, target, filter)
		}
		return r.miss(ref, target, ref.Check, reason, elsewhere)
	}

	if count == 1 && r.opts.Risky && !ref.Soft {
		if (ref.Check == extract.CheckPodAntiAffinity || ref.Check == extract.CheckTopologySpread) &&
			matches[0].Group == r.inv.Top(ref.Owner).ID() {
			return nil // matching only its own pods is what these selectors are for
		}
		return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Risky, Matches: 1,
			Reason: fmt.Sprintf("selector matches only one %s (%s)", strings.ToLower(target.Kind), matches[0].Group)}
	}
	return nil
}

// elsewhereMatches lists the namespaces of matches outside filter, or "".
func elsewhereMatches(matches []*inventory.Target, filter map[string]bool) string {
	if filter == nil {
		return ""
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range matches {
		if !filter[t.Namespace] && !seen[t.Namespace] {
			seen[t.Namespace] = true
			out = append(out, t.Namespace)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// covered reports whether every namespace the search reaches was listed.
// A kind is only partly listed when a cluster-wide LIST was forbidden and
// the loader fell back to one namespace.
func (r *resolver) covered(target schema.GroupKind, filter map[string]bool) bool {
	ns, partial := r.inv.Partial[target]
	if !partial {
		return true
	}
	if filter == nil {
		return false
	}
	for n := range filter {
		if n != ns {
			return false
		}
	}
	return true
}

// upgradeFinding builds an upgrade-label-removed finding with the severity
// the reference allows: optional terms and risky rules are RISKY.
func (r *resolver) upgradeFinding(ref model.Reference, matches int, reason string) *model.Finding {
	f := &model.Finding{Ref: ref, Check: extract.CheckUpgradeLabelRemoved, Severity: model.Broken, Matches: matches, Reason: reason}
	switch {
	case ref.Soft:
		f.Severity = model.Risky
	case ref.MissSeverity != "":
		f.Severity = ref.MissSeverity
	}
	return f
}

func pluralN(k schema.GroupKind, n int) string {
	if n == 1 {
		return strings.ToLower(k.Kind)
	}
	return plural(k)
}

// simulated returns the index of a kind as it will look after the upgrade.
func (r *resolver) simulated(k schema.GroupKind, ix *inventory.Index, removed map[string]upgrade.Change) *inventory.Index {
	if s := r.sim[k]; s != nil {
		return s
	}
	s := ix.Transform(func(in map[string]string) map[string]string {
		out := make(map[string]string, len(in))
		for key, v := range in {
			if _, gone := removed[key]; !gone {
				out[key] = v
			}
		}
		return out
	})
	r.sim[k] = s
	return s
}

func intersect(keys []string, changes map[string]upgrade.Change) []string {
	var out []string
	for _, k := range keys {
		if _, ok := changes[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// describeChanges explains the label changes behind a finding. keys are the
// labels the selector needs; if none of them is in changes (the selector
// reaches them through an OR), every change is listed.
// mentioned adds to required the changed labels a selector names anywhere
// (an OR of terms has no required keys), so the reason names only labels
// the selector actually uses.
func mentioned(m model.Matcher, required []string, changes map[string]upgrade.Change) []string {
	out := append([]string(nil), required...)
	src := m.String()
	seen := map[string]bool{}
	for _, k := range required {
		seen[k] = true
	}
	var extra []string
	for k := range changes {
		if !seen[k] && strings.Contains(src, k) {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// naturalLess orders strings with digit runs compared as numbers, so
// "containers[2]" sorts before "containers[10]".
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

func describeChanges(keys []string, changes map[string]upgrade.Change, verb string) string {
	hit := intersect(keys, changes)
	if len(hit) == 0 {
		for k := range changes {
			hit = append(hit, k)
		}
		sort.Strings(hit)
	}
	parts := make([]string, 0, len(hit))
	for _, k := range hit {
		c := changes[k]
		v := c.RemovedIn
		if c.Action == "deprecated" {
			v = c.DeprecatedIn
		}
		s := fmt.Sprintf("label %s %s Kubernetes %s", k, verb, v)
		if c.Replacement != "" {
			s += ", use " + c.Replacement
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// implicit reports objects that exist in every cluster or namespace without
// appearing in manifests.
func implicit(target schema.GroupKind, name string) bool {
	switch target {
	case model.ServiceAccountGK:
		return name == "default"
	case model.ConfigMapGK:
		return name == "kube-root-ca.crt"
	case model.PriorityClassGK:
		return name == "system-cluster-critical" || name == "system-node-critical"
	}
	return false
}

func (r *resolver) name(ref model.Reference) *model.Finding {
	target := ref.Target
	if implicit(target, ref.Name) {
		return nil
	}
	var obj *model.Object
	if namespaced, known := model.Namespaced(target); ref.AllNamespaces && (!known || namespaced) {
		for _, o := range r.inv.List(target) {
			if o.Name == ref.Name {
				obj = o
				break
			}
		}
	} else {
		obj = r.inv.Get(target, ref.Namespace, ref.Name)
	}

	if obj == nil {
		if ns, partial := r.inv.Partial[target]; partial && ref.Namespace != ns {
			return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
				Reason: fmt.Sprintf("not checked: %s objects could only be listed in namespace %s", target.Kind, ns)}
		}
		if ref.Check == extract.CheckStorageClassRef {
			if r.pvHasClass(ref.Name) {
				return nil // static provisioning: PVs carry the class name, no StorageClass object needed
			}
			if reason, bad := r.inv.Unlisted[model.PVGK]; bad {
				return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Info,
					Reason: fmt.Sprintf("not checked: no StorageClass %q, and PersistentVolumes, which may carry the class, could not be read (%s)", ref.Name, reason)}
			}
		}
		reason := fmt.Sprintf("%s %q not found", target.Kind, ref.Name)
		if ref.Namespace != "" {
			reason += " in namespace " + ref.Namespace
		}
		return r.miss(ref, target, ref.Check, reason, r.elsewhere(ref, target, nil))
	}

	if t, _, _ := unstructured.NestedString(obj.Raw, "spec", "type"); t == "ExternalName" {
		return nil // ExternalName Services usually have no ports; the backend port is used on the external host
	}
	if ref.Port != nil && target == model.ServiceGK {
		ports, _, _ := unstructured.NestedSlice(obj.Raw, "spec", "ports")
		var have []string
		for _, p := range ports {
			m, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			num := fmt.Sprint(m["port"])
			if (ref.Port.StrVal != "" && name == ref.Port.StrVal) || (ref.Port.StrVal == "" && num == ref.Port.String()) {
				return nil
			}
			if name != "" {
				have = append(have, num+"/"+name)
			} else {
				have = append(have, num)
			}
		}
		avail := "it defines no ports"
		if len(have) > 0 {
			avail = "it has " + strings.Join(have, ", ")
		}
		return &model.Finding{Ref: ref, Check: ref.Check, Severity: model.Broken, Matches: 1,
			Reason: fmt.Sprintf("Service %q has no port %s (%s)", ref.Name, ref.Port.String(), avail)}
	}
	return nil
}

func (r *resolver) pvHasClass(class string) bool {
	for _, pv := range r.inv.List(model.PVGK) {
		if c, _, _ := unstructured.NestedString(pv.Raw, "spec", "storageClassName"); c == class {
			return true
		}
	}
	return false
}
