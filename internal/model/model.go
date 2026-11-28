// Package model holds the types shared by every stage of the pipeline:
// objects, matchers, references and findings.
package model

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Severity of a finding.
type Severity string

const (
	Broken Severity = "BROKEN"
	Risky  Severity = "RISKY"
	Info   Severity = "INFO"
)

// Rank orders severities, most severe first.
func (s Severity) Rank() int {
	switch s {
	case Broken:
		return 0
	case Risky:
		return 1
	default:
		return 2
	}
}

// NodeNameKey is a pseudo label under which a Node's name is exposed to
// matchers, so that nodeAffinity matchFields can be evaluated like labels.
// It can never collide with a real label key.
const NodeNameKey = "\x00metadata.name"

// NamespaceNameLabel is set by the API server on every Namespace. It is
// synthesised for namespaces loaded from manifests.
const NamespaceNameLabel = "kubernetes.io/metadata.name"

// Matcher is a label selector in any syntax (Kubernetes or Calico).
type Matcher interface {
	Matches(labels map[string]string) bool
	String() string
	// RequiredKeys lists the label keys that must be present for any match.
	RequiredKeys() []string
	// RequiredPairs lists key/value pairs that must all be present for any
	// match. It is an index hint and may be incomplete.
	RequiredPairs() [][2]string
	// Empty reports whether the matcher matches everything.
	Empty() bool
}

// SourcePos says where an object came from in offline mode.
type SourcePos struct {
	File string
	Line int
}

// Object is one Kubernetes object. Raw may hold metadata only (Secrets and
// ConfigMaps are never loaded with their data).
type Object struct {
	APIVersion  string
	Kind        string
	Namespace   string
	Name        string
	Labels      map[string]string
	Annotations map[string]string
	Raw         map[string]interface{}
	Source      *SourcePos
	// GuessedNamespace is set when a manifest had no namespace and the
	// kind's scope was unknown (no CRD in the input), so the default
	// namespace was assumed.
	GuessedNamespace bool
}

// GK returns the object's group and kind.
func (o *Object) GK() schema.GroupKind {
	gv, _ := schema.ParseGroupVersion(o.APIVersion)
	return schema.GroupKind{Group: gv.Group, Kind: o.Kind}
}

// ID renders KIND/NAMESPACE/NAME (or KIND/NAME for cluster-scoped objects).
func (o *Object) ID() string {
	if o.Namespace == "" {
		return o.Kind + "/" + o.Name
	}
	return o.Kind + "/" + o.Namespace + "/" + o.Name
}

// Reference is one selector or name reference found in an object.
// Exactly one of Selector and Name is set, unless FixedReason is set.
type Reference struct {
	Check     string // check id
	Owner     *Object
	FieldPath string
	Target    schema.GroupKind

	// Selector references.
	Selector          Matcher
	Namespaces        []string // namespaces to search; empty means the owner's namespace
	AllNamespaces     bool
	NamespaceSelector Matcher // search namespaces whose labels match (in addition to Namespaces)

	// Name references.
	Name      string
	Namespace string              // namespace of the target ("" for cluster-scoped targets)
	Port      *intstr.IntOrString // Ingress backend port to verify on the target Service

	// Soft marks references whose failure blocks nothing (preferred affinity
	// terms, one of several OR'd terms). A miss is RISKY instead of BROKEN.
	Soft bool
	// ParentPath names the field path of a reference on the same owner. If
	// that reference is broken, this one is not reported separately.
	ParentPath string
	// MissSeverity overrides the severity of a miss (rule files).
	MissSeverity Severity
	// FixedSeverity and FixedReason carry a verdict reached while extracting
	// (for example a selector that failed to parse). No lookup is done.
	FixedSeverity Severity
	FixedReason   string
	// FixedCheck, when set, is the check id reported for a fixed verdict.
	// Check keeps the id of the check that found the reference, so
	// suppressions written for it still apply.
	FixedCheck string
}

// Display renders the REFERENCE column.
func (r *Reference) Display() string {
	switch {
	case r.Selector != nil:
		return r.Target.Kind + ": " + r.Selector.String()
	case r.Name != "":
		s := r.Target.Kind + "/" + r.Name
		if r.Port != nil {
			s += ":" + r.Port.String()
		}
		return s
	default:
		return r.Target.Kind
	}
}

// Finding is a reference that deserves a report line.
type Finding struct {
	Ref        Reference
	Check      string // may differ from Ref.Check (upgrade findings)
	Severity   Severity
	Matches    int
	Reason     string
	Suppressed bool
	// InSource is true when the suppression is the object's own
	// dangling.io/ignore annotation (not the ignore file).
	InSource bool
}

// SplitList splits a comma-separated flag or annotation value.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// NewObject wraps unstructured content. It returns nil if the content has
// no kind or name.
func NewObject(raw map[string]interface{}, src *SourcePos) *Object {
	o := &Object{Raw: raw, Source: src}
	o.APIVersion, _ = raw["apiVersion"].(string)
	o.Kind, _ = raw["kind"].(string)
	meta, _ := raw["metadata"].(map[string]interface{})
	o.Name, _ = meta["name"].(string)
	o.Namespace, _ = meta["namespace"].(string)
	o.Labels = StringMap(meta["labels"])
	o.Annotations = StringMap(meta["annotations"])
	if o.Kind == "" || o.Name == "" {
		return nil
	}
	return o
}

// StringMap reads a label or annotation map, skipping values that are not
// strings.
func StringMap(v interface{}) map[string]string {
	m, ok := v.(map[string]interface{})
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, val := range m {
		if s, ok := val.(string); ok {
			out[k] = s
		}
	}
	return out
}
