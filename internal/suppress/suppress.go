// Package suppress implements the two ways to silence a finding: the
// dangling.io/ignore annotation and the .dangling-ignore file.
package suppress

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Annotation is set on the object that holds the reference. Its value is a
// comma-separated list of check ids, or "*".
const Annotation = "dangling.io/ignore"

// DefaultFile is looked up in the working directory.
const DefaultFile = ".dangling-ignore"

// Rule is one line of an ignore file.
type Rule struct {
	Check, Kind, Namespace, Name, Field string
	Line                                int
}

// Set is a parsed ignore file.
type Set struct {
	Rules []Rule
	// Warnings about entries that parse but probably do not mean what
	// their author intended.
	Warnings []string
}

// Parse reads an ignore file:
//
//	<check-id|*> <Kind>/<namespace|*>/<name-glob> [field-path-glob]
//
// Cluster-scoped objects are written <Kind>/<name-glob>; that form never
// matches a namespaced object. "#" at the start of a line or after
// whitespace starts a comment; elsewhere it is literal, so field paths such
// as "spec.filters[*]#2" can be written.
func Parse(r io.Reader, file string) (*Set, error) {
	s := &Set{}
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		line = stripComment(line)
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) < 2 || len(f) > 3 {
			return nil, fmt.Errorf("%s:%d: expected \"<check-id> <Kind>/<namespace>/<name> [field-path]\"", file, n)
		}
		rule := Rule{Check: f[0], Field: "*", Line: n}
		parts := strings.Split(f[1], "/")
		switch len(parts) {
		case 2:
			rule.Kind, rule.Namespace, rule.Name = parts[0], "", parts[1]
			if namespacedBuiltin(parts[0]) {
				s.Warnings = append(s.Warnings, fmt.Sprintf("%s:%d: %s is namespaced, so %q matches nothing; write %s/*/%s for every namespace", file, n, parts[0], f[1], parts[0], parts[1]))
			}
		case 3:
			rule.Kind, rule.Namespace, rule.Name = parts[0], parts[1], parts[2]
		default:
			return nil, fmt.Errorf("%s:%d: object must be <Kind>/<namespace>/<name> or <Kind>/<name>, got %q", file, n, f[1])
		}
		if len(f) == 3 {
			rule.Field = f[2]
		}
		s.Rules = append(s.Rules, rule)
	}
	return s, sc.Err()
}

func stripComment(line string) string {
	for i, c := range line {
		if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}

func namespacedBuiltin(kind string) bool {
	for _, k := range model.BuiltinKinds {
		if strings.EqualFold(k.GK.Kind, kind) {
			return k.Namespaced
		}
	}
	return false
}

// Glob matches s against a pattern where "*" is any run of characters and
// "?" is any single character. Nothing else is special, so field paths
// such as "spec.volumes[2]" can be written literally.
func Glob(pattern, s string) bool {
	if pattern == "" {
		return s == ""
	}
	switch pattern[0] {
	case '*':
		for i := 0; i <= len(s); i++ {
			if Glob(pattern[1:], s[i:]) {
				return true
			}
		}
		return false
	case '?':
		return s != "" && Glob(pattern[1:], s[1:])
	default:
		return s != "" && s[0] == pattern[0] && Glob(pattern[1:], s[1:])
	}
}

func (r Rule) matches(f *model.Finding) bool {
	o := f.Ref.Owner
	if r.Check != "*" && r.Check != f.Check && r.Check != f.Ref.Check {
		return false
	}
	if r.Kind != "*" && !strings.EqualFold(r.Kind, o.Kind) {
		return false
	}
	return Glob(r.Namespace, o.Namespace) && Glob(r.Name, o.Name) && fieldMatches(r.Field, f.Ref.FieldPath)
}

// fieldMatches also tries the path without a "#N" suffix, which rule
// findings get when their JSONPath matches several values. An entry written
// while there was one match keeps working when a second appears.
func fieldMatches(pattern, path string) bool {
	if Glob(pattern, path) {
		return true
	}
	i := strings.LastIndex(path, "#")
	if i < 0 || i == len(path)-1 {
		return false
	}
	for _, c := range path[i+1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return Glob(pattern, path[:i])
}

// byAnnotation reports whether the owner's annotation covers the finding.
func byAnnotation(f *model.Finding) bool {
	v, ok := f.Ref.Owner.Annotations[Annotation]
	if !ok {
		return false
	}
	for _, id := range model.SplitList(v) {
		if id == "*" || id == f.Check || id == f.Ref.Check {
			return true
		}
	}
	return false
}

// Apply marks suppressed findings and returns how many there are.
func Apply(fs []model.Finding, set *Set) int {
	n := 0
	for i := range fs {
		f := &fs[i]
		if byAnnotation(f) {
			f.Suppressed, f.InSource = true, true
		} else if set != nil {
			for _, r := range set.Rules {
				if r.matches(f) {
					f.Suppressed = true
					break
				}
			}
		}
		if f.Suppressed {
			n++
		}
	}
	return n
}
