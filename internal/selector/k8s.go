// Package selector turns Kubernetes selector shapes into model.Matcher.
package selector

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

type op string

const (
	opIn           op = "In"
	opNotIn        op = "NotIn"
	opExists       op = "Exists"
	opDoesNotExist op = "DoesNotExist"
	opGt           op = "Gt"
	opLt           op = "Lt"
)

type requirement struct {
	key     string // label key, or model.NodeNameKey for matchFields
	display string // how the key is printed
	op      op
	values  []string
}

func (r requirement) matches(labels map[string]string) bool {
	v, ok := labels[r.key]
	switch r.op {
	case opIn:
		return ok && contains(r.values, v)
	case opNotIn:
		return !ok || !contains(r.values, v)
	case opExists:
		return ok
	case opDoesNotExist:
		return !ok
	case opGt, opLt:
		if !ok || len(r.values) != 1 {
			return false
		}
		have, err1 := strconv.ParseInt(v, 10, 64)
		want, err2 := strconv.ParseInt(r.values[0], 10, 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if r.op == opGt {
			return have > want
		}
		return have < want
	}
	return false
}

func (r requirement) String() string {
	switch r.op {
	case opIn:
		if len(r.values) == 1 {
			return r.display + "=" + r.values[0]
		}
		return r.display + " in (" + strings.Join(r.values, ",") + ")"
	case opNotIn:
		if len(r.values) == 1 {
			return r.display + "!=" + r.values[0]
		}
		return r.display + " notin (" + strings.Join(r.values, ",") + ")"
	case opExists:
		return r.display
	case opDoesNotExist:
		return "!" + r.display
	case opGt:
		return r.display + ">" + strings.Join(r.values, "")
	default:
		return r.display + "<" + strings.Join(r.values, "")
	}
}

// positive reports whether the requirement needs the key to be present.
func (r requirement) positive() bool {
	return r.op == opIn || r.op == opExists || r.op == opGt || r.op == opLt
}

// Requirements is an AND of label requirements.
type Requirements struct{ reqs []requirement }

func (m *Requirements) Matches(labels map[string]string) bool {
	for _, r := range m.reqs {
		if !r.matches(labels) {
			return false
		}
	}
	return true
}

func (m *Requirements) String() string {
	if len(m.reqs) == 0 {
		return "<everything>"
	}
	parts := make([]string, len(m.reqs))
	for i, r := range m.reqs {
		parts[i] = r.String()
	}
	return strings.Join(parts, ",")
}

func (m *Requirements) RequiredKeys() []string {
	var keys []string
	for _, r := range m.reqs {
		if r.positive() && r.key != model.NodeNameKey {
			keys = append(keys, r.key)
		}
	}
	return uniq(keys)
}

func (m *Requirements) RequiredPairs() [][2]string {
	var out [][2]string
	for _, r := range m.reqs {
		if r.op == opIn && len(r.values) == 1 {
			out = append(out, [2]string{r.key, r.values[0]})
		}
	}
	return out
}

func (m *Requirements) Empty() bool { return len(m.reqs) == 0 }

// FromMap builds a matcher from a matchLabels-style map.
func FromMap(labels map[string]string) *Requirements {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	m := &Requirements{}
	for _, k := range keys {
		m.reqs = append(m.reqs, requirement{key: k, display: k, op: opIn, values: []string{labels[k]}})
	}
	return m
}

// FromLabelSelector builds a matcher from a metav1.LabelSelector. A nil
// selector is the caller's business (it usually means "not set").
func FromLabelSelector(ls *metav1.LabelSelector) (*Requirements, error) {
	if ls == nil {
		return &Requirements{}, nil
	}
	m := FromMap(ls.MatchLabels)
	for _, e := range ls.MatchExpressions {
		r, err := newRequirement(e.Key, e.Key, string(e.Operator), e.Values, labelOps)
		if err != nil {
			return nil, err
		}
		m.reqs = append(m.reqs, r)
	}
	return m, nil
}

// FromNodeSelectorTerm builds a matcher from one nodeAffinity term
// (matchExpressions AND matchFields).
func FromNodeSelectorTerm(t corev1.NodeSelectorTerm) (*Requirements, error) {
	m := &Requirements{}
	for _, e := range t.MatchExpressions {
		r, err := newRequirement(e.Key, e.Key, string(e.Operator), e.Values, nodeOps)
		if err != nil {
			return nil, err
		}
		m.reqs = append(m.reqs, r)
	}
	for _, e := range t.MatchFields {
		if e.Key != "metadata.name" {
			return nil, fmt.Errorf("unsupported matchFields key %q", e.Key)
		}
		r, err := newRequirement(model.NodeNameKey, "metadata.name", string(e.Operator), e.Values, fieldOps)
		if err != nil {
			return nil, err
		}
		m.reqs = append(m.reqs, r)
	}
	return m, nil
}

// Operators the API server accepts in each kind of selector.
var (
	labelOps = map[op]bool{opIn: true, opNotIn: true, opExists: true, opDoesNotExist: true}
	nodeOps  = map[op]bool{opIn: true, opNotIn: true, opExists: true, opDoesNotExist: true, opGt: true, opLt: true}
	fieldOps = map[op]bool{opIn: true, opNotIn: true}
)

func newRequirement(key, display, operator string, values []string, allowed map[op]bool) (requirement, error) {
	if key == "" {
		return requirement{}, fmt.Errorf("selector requirement has an empty key")
	}
	r := requirement{key: key, display: display, op: op(operator), values: append([]string(nil), values...)}
	if _, known := nodeOps[r.op]; known && !allowed[r.op] {
		return r, fmt.Errorf("operator %s is not allowed here (on %q)", operator, display)
	}
	sort.Strings(r.values)
	switch r.op {
	case opIn, opNotIn:
		if len(values) == 0 {
			return r, fmt.Errorf("operator %s on %q needs at least one value", operator, display)
		}
	case opExists, opDoesNotExist:
		if len(values) != 0 {
			return r, fmt.Errorf("operator %s on %q takes no values", operator, display)
		}
	case opGt, opLt:
		if len(values) != 1 {
			return r, fmt.Errorf("operator %s on %q needs exactly one value", operator, display)
		}
		if _, err := strconv.ParseInt(values[0], 10, 64); err != nil {
			return r, fmt.Errorf("operator %s on %q needs an integer value", operator, display)
		}
	default:
		return r, fmt.Errorf("unknown selector operator %q on %q", operator, display)
	}
	return r, nil
}

// And matches when every part matches.
func And(parts ...model.Matcher) model.Matcher {
	var ms []model.Matcher
	for _, p := range parts {
		if p != nil && !p.Empty() {
			ms = append(ms, p)
		}
	}
	switch len(ms) {
	case 0:
		return &Requirements{}
	case 1:
		return ms[0]
	}
	return andMatcher(ms)
}

// None matches nothing. Kubernetes gives empty node selector terms this meaning.
func None() model.Matcher { return orMatcher(nil) }

// Or matches when any part matches. Or() of nothing matches nothing.
func Or(parts ...model.Matcher) model.Matcher {
	if len(parts) == 1 {
		return parts[0]
	}
	return orMatcher(parts)
}

type andMatcher []model.Matcher

func (a andMatcher) Matches(l map[string]string) bool {
	for _, m := range a {
		if !m.Matches(l) {
			return false
		}
	}
	return true
}
func (a andMatcher) String() string { return joinMatchers(a, " AND ") }
func (a andMatcher) RequiredKeys() []string {
	var keys []string
	for _, m := range a {
		keys = append(keys, m.RequiredKeys()...)
	}
	return uniq(keys)
}
func (a andMatcher) RequiredPairs() [][2]string {
	var out [][2]string
	for _, m := range a {
		out = append(out, m.RequiredPairs()...)
	}
	return out
}
func (a andMatcher) Empty() bool { return false }

type orMatcher []model.Matcher

func (o orMatcher) Matches(l map[string]string) bool {
	for _, m := range o {
		if m.Matches(l) {
			return true
		}
	}
	return false
}
func (o orMatcher) String() string {
	if len(o) == 0 {
		return "<nothing>"
	}
	return joinMatchers(o, " OR ")
}

// RequiredKeys of an OR are the keys every branch requires. Branches that
// match nothing (None) are left out: they can never be the matching branch.
func (o orMatcher) RequiredKeys() []string {
	count := map[string]int{}
	live := 0
	for _, m := range o {
		if n, ok := m.(orMatcher); ok && len(n) == 0 {
			continue
		}
		live++
		for _, k := range m.RequiredKeys() {
			count[k]++
		}
	}
	if live == 0 {
		return nil
	}
	var keys []string
	for k, n := range count {
		if n == live {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}
func (o orMatcher) RequiredPairs() [][2]string { return nil }
func (o orMatcher) Empty() bool {
	for _, m := range o {
		if m.Empty() {
			return true
		}
	}
	return false
}

func joinMatchers(ms []model.Matcher, sep string) string {
	parts := make([]string, len(ms))
	for i, m := range ms {
		parts[i] = "(" + m.String() + ")"
	}
	return strings.Join(parts, sep)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func uniq(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	out := keys[:1]
	for _, k := range keys[1:] {
		if k != out[len(out)-1] {
			out = append(out, k)
		}
	}
	return out
}
