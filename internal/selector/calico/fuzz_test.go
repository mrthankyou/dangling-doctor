package calico

import (
	"testing"
)

// FuzzParse checks that the parser never panics and that a parsed selector
// prints back to an expression with the same meaning.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"", "all()", "global()", "has(a)", "!has(a)", "a == 'x'", `a != "y"`, "a in {'x','y'}",
		"a not in {}", "a contains 'x'", "a starts with 'x'", "a ends with 'x'",
		"(has(a) || has(b)) && !c == 'd'", "!!!has(a)", "a == 'x' && b == 'y' || c == 'z'",
		"has(node-role.kubernetes.io/master)", "'", "((", "&& ||", "a in {'x',", "\x00",
	} {
		f.Add(s)
	}
	samples := []map[string]string{
		{}, {"a": "x"}, {"b": "y"}, {"a": "x", "b": "y", "c": "z"}, {"c": "d"}, {"a": "xyz"},
	}
	f.Fuzz(func(t *testing.T, expr string) {
		m, err := Parse(expr)
		if err != nil {
			return
		}
		// String() returns the trimmed source, which must parse again to the same meaning.
		again, err := Parse(m.String())
		if err != nil {
			t.Fatalf("re-parse of %q failed: %v", m.String(), err)
		}
		for _, l := range samples {
			if m.Matches(l) != again.Matches(l) {
				t.Fatalf("%q and its re-parse disagree on %v", expr, l)
			}
		}
		// RequiredKeys must really be required: removing one must stop a match.
		for _, l := range samples {
			if !m.Matches(l) {
				continue
			}
			for _, k := range m.RequiredKeys() {
				if _, ok := l[k]; !ok {
					t.Fatalf("%q matches %v without required key %q", expr, l, k)
				}
			}
		}
	})
}
