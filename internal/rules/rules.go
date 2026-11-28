// Package rules implements the CRD rule engine: YAML rule files that say
// where a custom resource keeps a selector or a name reference.
package rules

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/jsonpath"
	"sigs.k8s.io/yaml"

	"github.com/mrthankyou/kubectl-dangling/internal/extract"
	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/selector"
	"github.com/mrthankyou/kubectl-dangling/internal/selector/calico"
)

const (
	apiVersion = "dangling.io/v1alpha1"
	kind       = "RuleSet"

	TypeSelector = "selector"
	TypeName     = "name"

	SyntaxCalico        = "calico"
	SyntaxLabelSelector = "k8s-labelselector"
	SyntaxMatchLabels   = "k8s-matchlabels"
	SyntaxCilium        = "cilium"
)

// RuleSet is one rule file.
type RuleSet struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Rules []Rule `json:"rules"`
}

// Resource selects the custom resources a rule reads.
type Resource struct {
	Group  string   `json:"group,omitempty"`
	Groups []string `json:"groups,omitempty"`
	Kind   string   `json:"kind"`
	Scope  string   `json:"scope,omitempty"` // Cluster | Namespaced
}

// Target says what the reference must resolve to.
type Target struct {
	Group  string   `json:"group,omitempty"`
	Groups []string `json:"groups,omitempty"`
	Kind   string   `json:"kind"`
	Scope  string   `json:"scope,omitempty"` // same | all | cluster
}

// Rule describes one reference inside a custom resource.
type Rule struct {
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"` // selector (default) | name
	Resource    Resource `json:"resource"`
	Path        string   `json:"path"`
	Syntax      string   `json:"syntax,omitempty"`
	NameRegex   string   `json:"nameRegex,omitempty"`
	Target      Target   `json:"target"`
	EmptyMeans  string   `json:"emptyMeans,omitempty"` // all (default) | none
	Severity    string   `json:"severity,omitempty"`   // broken (default) | risky

	jp     *jsonpath.JSONPath
	nameRe *regexp.Regexp
	file   string
	// Set by Prepare: the group objects of a kind named under several
	// groups are stored under.
	resourceHome, targetHome schema.GroupKind
}

// AllGroups returns the API groups the rule's resource may be served under.
func (r *Rule) AllGroups() []string {
	if len(r.Resource.Groups) > 0 {
		return r.Resource.Groups
	}
	return []string{r.Resource.Group}
}

// TargetGroups returns the API groups the target kind may be served under.
func (r *Rule) TargetGroups() []string {
	if len(r.Target.Groups) > 0 {
		return r.Target.Groups
	}
	return []string{r.Target.Group}
}

// Parse reads one rule file.
func Parse(b []byte, file string) ([]*Rule, error) {
	var out []*Rule
	// A file may hold several RuleSets separated by "---".
	for _, docBytes := range bytes.Split(b, []byte("\n---")) {
		if len(bytes.TrimSpace(docBytes)) == 0 {
			continue
		}
		var rs RuleSet
		if err := yaml.UnmarshalStrict(docBytes, &rs); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if rs.Kind != kind || rs.APIVersion != apiVersion {
			return nil, fmt.Errorf("%s: expected apiVersion %s, kind %s (got %q, %q)", file, apiVersion, kind, rs.APIVersion, rs.Kind)
		}
		for i := range rs.Rules {
			r := &rs.Rules[i]
			r.file = file
			if err := r.compile(); err != nil {
				id := r.ID
				if id == "" {
					id = fmt.Sprintf("#%d", i+1)
				}
				return nil, fmt.Errorf("%s: rule %s: %w", file, id, err)
			}
			out = append(out, r)
		}
	}
	return out, nil
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func (r *Rule) compile() error {
	if !idRe.MatchString(r.ID) {
		return fmt.Errorf("id must be lower-case letters, digits and dashes")
	}
	if r.Type == "" {
		r.Type = TypeSelector
	}
	if r.Resource.Kind == "" {
		return fmt.Errorf("resource.kind is required")
	}
	if r.Resource.Group != "" && len(r.Resource.Groups) > 0 {
		return fmt.Errorf("set resource.group or resource.groups, not both")
	}
	switch r.Resource.Scope {
	case "", "Cluster", "Namespaced":
	default:
		return fmt.Errorf("resource.scope must be Cluster or Namespaced")
	}
	if r.Target.Kind == "" {
		return fmt.Errorf("target.kind is required")
	}
	if r.Target.Group != "" && len(r.Target.Groups) > 0 {
		return fmt.Errorf("set target.group or target.groups, not both")
	}
	switch r.Target.Scope {
	case "", "same", "all", "cluster":
	default:
		return fmt.Errorf("target.scope must be same, all or cluster")
	}
	if r.Target.Scope == "same" && r.Resource.Scope == "Cluster" {
		return fmt.Errorf("target.scope same needs a namespaced resource; resource.scope is Cluster (use all or cluster)")
	}
	if r.Target.Scope == "same" {
		for _, g := range r.TargetGroups() {
			if namespaced, known := model.Namespaced(schema.GroupKind{Group: g, Kind: r.Target.Kind}); known && !namespaced {
				return fmt.Errorf("target.scope same needs a namespaced target; %s is cluster-scoped (use cluster)", r.Target.Kind)
			}
		}
	}
	switch r.EmptyMeans {
	case "":
		r.EmptyMeans = "all"
	case "all", "none":
	default:
		return fmt.Errorf("emptyMeans must be all or none")
	}
	switch r.Severity {
	case "":
		r.Severity = "broken"
	case "broken", "risky":
	default:
		return fmt.Errorf("severity must be broken or risky")
	}
	switch r.Type {
	case TypeSelector:
		switch r.Syntax {
		case SyntaxCalico, SyntaxLabelSelector, SyntaxMatchLabels, SyntaxCilium:
		case "":
			return fmt.Errorf("syntax is required for selector rules (calico, k8s-labelselector, k8s-matchlabels or cilium)")
		default:
			return fmt.Errorf("unknown syntax %q", r.Syntax)
		}
		if r.NameRegex != "" {
			return fmt.Errorf("nameRegex is only valid for type: name")
		}
	case TypeName:
		if r.Syntax != "" {
			return fmt.Errorf("syntax is only valid for type: selector")
		}
		if r.NameRegex != "" {
			re, err := regexp.Compile(r.NameRegex)
			if err != nil {
				return fmt.Errorf("nameRegex: %w", err)
			}
			if re.NumSubexp() < 1 {
				return fmt.Errorf("nameRegex needs a capture group for the target name")
			}
			r.nameRe = re
		}
	default:
		return fmt.Errorf("type must be selector or name")
	}
	if r.Path == "" {
		return fmt.Errorf("path is required")
	}
	p := r.Path
	if !strings.HasPrefix(p, "{") {
		p = "{" + p + "}"
	}
	r.jp = jsonpath.New(r.ID).AllowMissingKeys(true)
	if err := r.jp.Parse(p); err != nil {
		return fmt.Errorf("path: %w", err)
	}
	return nil
}

// LoadFS reads every *.yaml rule file in an fs (the embedded built-in rules).
func LoadFS(fsys fs.FS) ([]*Rule, error) {
	names, err := fs.Glob(fsys, "*.yaml")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []*Rule
	for _, n := range names {
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		rs, err := Parse(b, n)
		if err != nil {
			return nil, err
		}
		out = append(out, rs...)
	}
	return out, nil
}

// LoadPaths reads rule files and directories of rule files.
func LoadPaths(paths []string) ([]*Rule, error) {
	var out []*Rule
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		files := []string{p}
		if st.IsDir() {
			a, _ := filepath.Glob(filepath.Join(p, "*.yaml"))
			b, _ := filepath.Glob(filepath.Join(p, "*.yml"))
			files = append(a, b...) //nolint:gocritic // a is a fresh slice from Glob
			sort.Strings(files)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			rs, err := Parse(b, f)
			if err != nil {
				return nil, err
			}
			out = append(out, rs...)
		}
	}
	return out, nil
}

// CheckUnique rejects duplicate rule ids and ids of built-in checks.
// Later rules do not silently win.
func CheckUnique(rs []*Rule) error {
	seen := map[string]string{}
	for _, c := range extract.BuiltinChecks {
		seen[c[0]] = "the built-in checks"
	}
	for _, r := range rs {
		if prev, dup := seen[r.ID]; dup {
			return fmt.Errorf("rule id %q is defined in both %s and %s", r.ID, prev, r.file)
		}
		seen[r.ID] = r.file
	}
	return nil
}

func (r *Rule) fieldPath(i, n int) string {
	p := strings.TrimSuffix(strings.TrimPrefix(r.Path, "{"), "}")
	p = strings.TrimPrefix(p, ".")
	if n > 1 {
		p = fmt.Sprintf("%s#%d", p, i+1)
	}
	return p
}

// Scopes says, for the kinds the rules name, whether they are namespaced:
// a resource's declared scope, else what the target scope implies (same:
// namespaced; cluster: cluster-scoped; all says nothing). Manifests loading
// uses it for kinds whose CRD is not in the input.
func Scopes(rs []*Rule) map[schema.GroupKind]bool {
	out := map[schema.GroupKind]bool{}
	for _, r := range rs {
		if r.Target.Scope == "same" || r.Target.Scope == "cluster" {
			for _, g := range r.TargetGroups() {
				out[schema.GroupKind{Group: g, Kind: r.Target.Kind}] = r.Target.Scope == "same"
			}
		}
	}
	for _, r := range rs {
		if r.Resource.Scope != "" {
			for _, g := range r.AllGroups() {
				out[schema.GroupKind{Group: g, Kind: r.Resource.Kind}] = r.Resource.Scope == "Namespaced"
			}
		}
	}
	return out
}

// Prepare readies an inventory for rule extraction. Kinds a rule names under
// several groups are unified (see Inventory.Unify), and kinds a snapshot
// never looked for are marked unlisted, so references to them are INFO
// instead of BROKEN.
func Prepare(inv *inventory.Inventory, rs []*Rule) {
	// Groups that any rule names together for a kind form one set, with the
	// first group seen as its home. Two rules naming [a, b] and [b] share a
	// set; an unrelated CRD with the same kind name in group x does not.
	type set struct {
		kind   string
		groups []string
	}
	var sets []*set
	find := func(kind, g string) *set {
		for _, st := range sets {
			if st.kind == kind && contains(st.groups, g) {
				return st
			}
		}
		return nil
	}
	join := func(kind string, groups []string) {
		var st *set
		for _, g := range groups {
			if other := find(kind, g); other != nil && other != st {
				if st == nil {
					st = other
					continue
				}
				for _, og := range other.groups { // merge other into st
					if !contains(st.groups, og) {
						st.groups = append(st.groups, og)
					}
				}
				other.groups = nil
			}
		}
		if st == nil {
			st = &set{kind: kind}
			sets = append(sets, st)
		}
		for _, g := range groups {
			if !contains(st.groups, g) {
				st.groups = append(st.groups, g)
			}
		}
	}
	for _, r := range rs {
		join(r.Resource.Kind, r.AllGroups())
		join(r.Target.Kind, r.TargetGroups())
	}

	var missing []string
	for _, st := range sets {
		if len(st.groups) == 0 {
			continue
		}
		builtin := false
		for _, g := range st.groups {
			if _, known := model.Namespaced(schema.GroupKind{Group: g, Kind: st.kind}); known {
				builtin = true // never move built-in objects; the built-in checks look them up
			}
		}
		if builtin {
			continue
		}
		home := schema.GroupKind{Group: st.groups[0], Kind: st.kind}
		if inv.Checked != nil {
			looked, unlisted := false, false
			for _, g := range st.groups {
				k := schema.GroupKind{Group: g, Kind: st.kind}
				looked = looked || inv.Checked[k]
				_, bad := inv.Unlisted[k]
				unlisted = unlisted || bad
			}
			if !looked && !unlisted {
				inv.Unlisted[home] = "not in the snapshot"
				missing = append(missing, st.kind)
			}
		}
		inv.Unify(st.kind, st.groups)
		for _, r := range rs {
			if r.Resource.Kind == st.kind && contains(st.groups, r.AllGroups()[0]) {
				r.resourceHome = home
			}
			if r.Target.Kind == st.kind && contains(st.groups, r.TargetGroups()[0]) {
				r.targetHome = home
			}
		}
	}
	if len(missing) > 0 {
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("the snapshot has no data for %s: it was taken without the rules that need them; take a new snapshot with the same --rules", strings.Join(missing, ", ")))
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Extract returns the references this rule finds in the inventory.
func (r *Rule) Extract(inv *inventory.Inventory) []model.Reference {
	var refs []model.Reference
	// Prepare stores a kind named under several groups under one home group.
	target := schema.GroupKind{Group: r.TargetGroups()[0], Kind: r.Target.Kind}
	if r.targetHome.Kind != "" {
		target = r.targetHome
	}
	groups := r.AllGroups()
	if r.resourceHome.Kind != "" {
		groups = []string{r.resourceHome.Group}
	}
	for _, g := range groups {
		for _, o := range inv.List(schema.GroupKind{Group: g, Kind: r.Resource.Kind}) {
			results, err := r.jp.FindResults(o.Raw)
			if err != nil {
				continue
			}
			var values []interface{}
			for _, set := range results {
				for _, v := range set {
					// null means "not set", the same as an absent field.
					if v.IsValid() && v.CanInterface() && v.Interface() != nil {
						values = append(values, v.Interface())
					}
				}
			}
			for i, v := range values {
				ref := model.Reference{Check: r.ID, Owner: o, FieldPath: r.fieldPath(i, len(values)), Target: target}
				if r.Severity == "risky" {
					ref.MissSeverity = model.Risky
				}
				r.scope(&ref, o, target)
				if r.Type == TypeName {
					if r.name(&ref, v) {
						refs = append(refs, ref)
					}
					continue
				}
				if r.selector(&ref, v) {
					refs = append(refs, ref)
				}
			}
		}
	}
	return refs
}

// scope decides where targets are searched.
func (r *Rule) scope(ref *model.Reference, o *model.Object, target schema.GroupKind) {
	scope := r.Target.Scope
	namespaced, known := model.Namespaced(target)
	switch {
	case known && !namespaced:
		scope = "cluster" // cluster-scoped targets live in namespace ""
	case scope == "same" && o.Namespace == "":
		scope = "all" // a cluster-scoped owner has no namespace to share
	case scope == "":
		// A namespace the loader assumed (no CRD in the input) is no
		// reason to search only there.
		if o.Namespace != "" && !o.GuessedNamespace {
			scope = "same"
		} else {
			scope = "all"
		}
	}
	switch scope {
	case "same":
		ref.Namespace = o.Namespace
	case "all":
		ref.AllNamespaces = true
	default:
		ref.AllNamespaces = true // cluster-scoped targets live in namespace ""
	}
}

func (r *Rule) name(ref *model.Reference, v interface{}) bool {
	s, ok := v.(string)
	if !ok {
		// A path that yields a list or map is a rule mistake (a missing
		// [*]); say so instead of checking nothing.
		ref.FixedSeverity = model.Info
		ref.FixedReason = fmt.Sprintf("not checked: rule %s expects a name at this path but found a %T; fix the rule's path", r.ID, v)
		return true
	}
	if s == "" {
		return false
	}
	if r.nameRe != nil {
		m := r.nameRe.FindStringSubmatch(s)
		if m == nil || m[1] == "" {
			return false
		}
		s = m[1]
	}
	ref.Name = s
	return true
}

func (r *Rule) fail(ref *model.Reference, err error) bool {
	ref.FixedCheck = "selector-parse-error"
	ref.FixedSeverity = model.Broken
	ref.FixedReason = fmt.Sprintf("invalid selector (rule %s): %v", r.ID, err)
	return true
}

func (r *Rule) selector(ref *model.Reference, v interface{}) bool {
	var m model.Matcher
	switch r.Syntax {
	case SyntaxCalico:
		s, ok := v.(string)
		if !ok {
			return r.fail(ref, fmt.Errorf("expected a string, found %T", v))
		}
		parsed, err := calico.Parse(s)
		if err != nil {
			return r.fail(ref, err)
		}
		if calico.MatchesNothingOnPurpose(s) {
			return false // "!all()" is how Calico docs disable an IPPool or peering
		}
		if calico.UsesKeyPrefix(parsed, "projectcalico.org/") {
			// Calico adds labels such as projectcalico.org/namespace,
			// /orchestrator and /serviceaccount to workload endpoints, and
			// projectcalico.org/name to namespace profiles. They are not
			// Kubernetes labels, so the selector cannot be checked here.
			ref.FixedSeverity = model.Info
			ref.FixedReason = "selector uses a Calico-generated projectcalico.org/ label, which cannot be checked against Kubernetes labels"
			return true
		}
		m = parsed
	case SyntaxMatchLabels:
		raw, ok := v.(map[string]interface{})
		if !ok {
			return r.fail(ref, fmt.Errorf("expected a map of labels, found %T", v))
		}
		labels := map[string]string{}
		for k, val := range raw {
			s, ok := val.(string)
			if !ok {
				return r.fail(ref, fmt.Errorf("label %q is not a string", k))
			}
			labels[k] = s
		}
		m = selector.FromMap(labels)
	case SyntaxLabelSelector, SyntaxCilium:
		raw, ok := v.(map[string]interface{})
		if !ok {
			return r.fail(ref, fmt.Errorf("expected a label selector object, found %T", v))
		}
		var ls metav1.LabelSelector
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &ls); err != nil {
			return r.fail(ref, err)
		}
		if r.Syntax == SyntaxCilium {
			if special := normaliseCilium(&ls); special != "" {
				ref.FixedSeverity = model.Info
				ref.FixedReason = fmt.Sprintf("selector uses the Cilium-specific label %q, which cannot be checked against pod labels", special)
				return true
			}
		}
		parsed, err := selector.FromLabelSelector(&ls)
		if err != nil {
			return r.fail(ref, err)
		}
		m = parsed
	}
	// all() and global() select everything on purpose; only a blank
	// Calico selector is "empty".
	explicitAll := r.Syntax == SyntaxCalico && strings.TrimSpace(fmt.Sprint(v)) != ""
	if m.Empty() {
		if r.EmptyMeans == "none" && !explicitAll {
			ref.FixedSeverity = model.Broken
			if r.Severity == "risky" {
				ref.FixedSeverity = model.Risky
			}
			ref.FixedReason = "selector is empty, which selects nothing for this resource"
			return true
		}
		return false
	}
	ref.Selector = m
	return true
}

// normaliseCilium strips Cilium's label-source prefixes ("k8s:", "any:") so
// keys compare with pod labels. It returns the first key that refers to
// something other than a pod label: another label source ("reserved:",
// "cidr:", ...), the pod namespace or namespace labels.
func normaliseCilium(ls *metav1.LabelSelector) string {
	special := ""
	norm := func(k string) string {
		orig := k
		for _, p := range []string{"k8s:", "any:"} {
			if strings.HasPrefix(k, p) {
				k = k[len(p):]
				break
			}
		}
		// Kubernetes label keys never contain ":", so what is left is a
		// label source this tool does not know.
		if strings.Contains(k, ":") || strings.HasPrefix(k, "io.kubernetes.pod.namespace") ||
			strings.HasPrefix(k, "io.cilium.k8s.") {
			if special == "" {
				special = orig
			}
		}
		return k
	}
	keys := make([]string, 0, len(ls.MatchLabels))
	for k := range ls.MatchLabels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		out := make(map[string]string, len(keys))
		for _, k := range keys {
			out[norm(k)] = ls.MatchLabels[k]
		}
		ls.MatchLabels = out
	}
	for i := range ls.MatchExpressions {
		ls.MatchExpressions[i].Key = norm(ls.MatchExpressions[i].Key)
	}
	return special
}
