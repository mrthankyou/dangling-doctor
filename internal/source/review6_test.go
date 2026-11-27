package source

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
)

func names(t *testing.T, docs []doc) string {
	t.Helper()
	var got []string
	for _, d := range docs {
		meta, _ := d.raw["metadata"].(map[string]interface{})
		n, _ := meta["name"].(string)
		got = append(got, n)
	}
	return strings.Join(got, " ")
}

// A document after "..." with no "---" was dropped.
func TestRegressionDocumentEndMarker(t *testing.T) {
	docs, err := parseDocs([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n...\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: b}\n"), "f.yaml", false)
	if err != nil || names(t, docs) != "a b" {
		t.Errorf("docs %q, err %v", names(t, docs), err)
	}
}

// A %YAML directive belongs to the document after it.
func TestRegressionYAMLDirective(t *testing.T) {
	docs, err := parseDocs([]byte("%YAML 1.2\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"), "f.yaml", false)
	if err != nil || names(t, docs) != "a" {
		t.Errorf("docs %q, err %v", names(t, docs), err)
	}
}

// JSON files are decoded as JSON (surrogate pairs, as Python writes them).
func TestRegressionJSONSurrogatePairs(t *testing.T) {
	docs, err := parseDocs([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","annotations":{"x":"😀"}}}`), "f.json", true)
	if err != nil || names(t, docs) != "a" {
		t.Errorf("docs %q, err %v", names(t, docs), err)
	}
}

// A top-level array of objects is expanded like a List.
func TestRegressionTopLevelArray(t *testing.T) {
	docs, err := parseDocs([]byte(`[{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}},{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b"}}]`), "f.json", true)
	if err != nil || names(t, docs) != "a b" {
		t.Errorf("docs %q, err %v", names(t, docs), err)
	}
}

// Kind scope known from a snapshot applies to manifests too.
func TestRegressionScopeFromSnapshot(t *testing.T) {
	inv := inventory.New()
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(
		"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: old, namespace: shop}\n")}); err != nil {
		t.Fatal(err)
	}
	for _, o := range inv.All() {
		o.Source = nil // as if from the snapshot
	}
	if err := LoadFiles(inv, []string{"-"}, FileOptions{DefaultNamespace: "shop", Stdin: strings.NewReader(
		"apiVersion: example.com/v1\nkind: Widget\nmetadata: {name: w}\n")}); err != nil {
		t.Fatal(err)
	}
	for _, o := range inv.All() {
		if o.Name == "w" && o.Namespace != "shop" {
			t.Errorf("namespace %q, want shop", o.Namespace)
		}
	}
}
