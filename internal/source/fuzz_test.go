package source

import "testing"

// FuzzParseDocs checks that arbitrary input never panics the manifest reader.
func FuzzParseDocs(f *testing.F) {
	for _, s := range []string{
		"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n",
		"---\n---\nkind: List\nitems: [1, {kind: X}]\n",
		"a: [\n", "kind: X\nkind: Y\n", "--- \n# c\n---\t\n", "\xff\xfe", "items: {}\nkind: FooList\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		_, _ = parseDocs([]byte(in), "fuzz.yaml", false)
		_, _ = parseDocs([]byte(in), "fuzz.json", true)
	})
}
