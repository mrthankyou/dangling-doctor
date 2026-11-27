package source

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseDocsLinesAndSeparators(t *testing.T) {
	in := `# leading comment
---
apiVersion: v1
kind: ConfigMap
metadata: {name: a}
--- # trailing comment on separator
# comment before the doc

apiVersion: v1
kind: ConfigMap
metadata: {name: b}
---
---
just: a map without kind
---
- a list
---
apiVersion: v1
kind: List
items:
- {apiVersion: v1, kind: ConfigMap, metadata: {name: c}}
- {apiVersion: v1, kind: ConfigMap, metadata: {name: d}}
`
	docs, err := parseDocs([]byte(in), "f.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range docs {
		meta := d.raw["metadata"].(map[string]interface{})
		got = append(got, meta["name"].(string)+"@"+itoa(d.src.Line))
	}
	if strings.Join(got, " ") != "a@3 b@9 c@18 d@18" {
		t.Errorf("docs = %v", got)
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestParseDocsErrors(t *testing.T) {
	if _, err := parseDocs([]byte("a: b\n---\nkind: [unclosed\n"), "bad.yaml", false); err == nil || !strings.Contains(err.Error(), "bad.yaml:3") {
		t.Errorf("error should give file and line: %v", err)
	}
	if _, err := parseDocs([]byte("kind: ConfigMap\nkind: Secret\n"), "dup.yaml", false); err == nil {
		t.Error("duplicate keys must be rejected")
	}
	docs, err := parseDocs([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"j"}}`), "x.json", true)
	if err != nil || len(docs) != 1 {
		t.Errorf("JSON input: %v, %d docs", err, len(docs))
	}
}

func TestLoadFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "app/deploy.yaml", `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec: {}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: explicit}
`)
	write(t, dir, "app/cluster.yml", `
apiVersion: v1
kind: Namespace
metadata: {name: shop, namespace: wrong}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.com}
spec:
  group: example.com
  scope: Namespaced
  names: {kind: Widget}
---
apiVersion: example.com/v1
kind: Widget
metadata: {name: w}
---
apiVersion: other.io/v1
kind: Thing
metadata: {name: t}
`)
	write(t, dir, "app/values.yaml", "replicas: [unclosed\n")
	write(t, dir, "app/notes.txt", "kind: Secret")
	write(t, dir, ".git/config.yaml", "apiVersion: v1\nkind: Secret\nmetadata: {name: hidden}\n")
	single := write(t, t.TempDir(), "one.json", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cm"}}`)

	inv := inventory.New()
	err := LoadFiles(inv, []string{dir, single, "-"}, FileOptions{
		DefaultNamespace: "shop",
		Stdin:            strings.NewReader("apiVersion: v1\nkind: Secret\nmetadata: {name: from-stdin}\n"),
		Scopes:           map[schema.GroupKind]bool{{Group: "other.io", Kind: "Thing"}: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		gk       schema.GroupKind
		ns, name string
	}{
		{model.DeploymentGK, "shop", "web"},                                   // default namespace applied
		{model.ServiceGK, "explicit", "web"},                                  // explicit namespace kept
		{model.NamespaceGK, "", "shop"},                                       // cluster-scoped: namespace dropped
		{schema.GroupKind{Group: "example.com", Kind: "Widget"}, "shop", "w"}, // scope from the CRD in the input
		{schema.GroupKind{Group: "other.io", Kind: "Thing"}, "", "t"},         // scope from rules
		{model.ConfigMapGK, "shop", "cm"},
		{model.SecretGK, "shop", "from-stdin"},
	}
	for _, c := range checks {
		if inv.Get(c.gk, c.ns, c.name) == nil {
			t.Errorf("missing %s %s/%s", c.gk.Kind, c.ns, c.name)
		}
	}
	if inv.Get(model.SecretGK, "shop", "hidden") != nil {
		t.Error("hidden directories must be skipped")
	}
	if len(inv.Warnings) != 1 || !strings.Contains(inv.Warnings[0], "values.yaml") {
		t.Errorf("an unparsable file in a directory should be a warning: %v", inv.Warnings)
	}
	if inv.Authoritative {
		t.Error("manifests are never authoritative")
	}
	if o := inv.Get(model.DeploymentGK, "shop", "web"); o.Source == nil || !strings.HasSuffix(o.Source.File, "deploy.yaml") || o.Source.Line != 2 {
		t.Errorf("source position = %+v", o.Source)
	}
	if ns, _ := inv.Get(model.DeploymentGK, "shop", "web").Raw["metadata"].(map[string]interface{})["namespace"].(string); ns != "shop" {
		t.Error("the default namespace must be written into the raw object too")
	}

	// Explicitly named bad files are errors, not warnings.
	if err := LoadFiles(inventory.New(), []string{filepath.Join(dir, "app/values.yaml")}, FileOptions{}); err == nil {
		t.Error("a named unparsable file must be an error")
	}
	if err := LoadFiles(inventory.New(), []string{filepath.Join(dir, "nope.yaml")}, FileOptions{}); err == nil {
		t.Error("a missing file must be an error")
	}
	inv3 := inventory.New()
	if err := LoadFiles(inv3, []string{"-"}, FileOptions{Stdin: strings.NewReader("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: no}\n")}); err != nil {
		t.Fatal(err)
	}
	if inv3.Len() != 0 || len(inv3.Warnings) != 1 || !strings.Contains(inv3.Warnings[0], "<stdin>:1: ConfigMap has no metadata.name") {
		t.Errorf("an object without a string name must be skipped with a warning: %v", inv3.Warnings)
	}
	if err := LoadFiles(inventory.New(), []string{"-"}, FileOptions{}); err == nil {
		t.Error("- without stdin must be an error")
	}
	inv2 := inventory.New()
	_ = LoadFiles(inv2, []string{"-"}, FileOptions{Stdin: strings.NewReader("apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: d}\n")})
	if inv2.Get(model.DeploymentGK, "default", "d") == nil {
		t.Error("namespace should default to \"default\"")
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	inv := inventory.New()
	inv.ServerVersion = "1.30.2"
	inv.Unlisted[model.SecretGK] = "list is forbidden"
	_ = LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(`
apiVersion: v1
kind: Node
metadata: {name: node-1, labels: {zone: a}}
---
apiVersion: v1
kind: Pod
metadata: {name: p, namespace: x, labels: {app: web}}
`)})
	var buf bytes.Buffer
	if err := WriteSnapshot(inv, &buf, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"createdAt": "2026-01-02T03:04:05Z"`) {
		t.Errorf("snapshot header:\n%s", buf.String())
	}
	back := inventory.New()
	if err := LoadSnapshot(back, &buf); err != nil {
		t.Fatal(err)
	}
	if !back.Authoritative || back.ServerVersion != "1.30.2" || back.Len() != 2 {
		t.Errorf("round trip: authoritative=%v version=%q objects=%d", back.Authoritative, back.ServerVersion, back.Len())
	}
	if back.Get(model.NodeGK, "", "node-1").Labels["zone"] != "a" || back.Get(model.PodGK, "x", "p") == nil {
		t.Error("objects lost in the round trip")
	}
	if back.Unlisted[model.SecretGK] != "list is forbidden" {
		t.Errorf("unlisted kinds lost: %v", back.Unlisted)
	}
	if back.Get(model.PodGK, "x", "p").Source != nil {
		t.Error("snapshot objects have no source file, so they are not reported on in -f mode")
	}

	for name, in := range map[string]string{
		"not json":   "nope",
		"wrong kind": `{"apiVersion":"v1","kind":"List","objects":[]}`,
	} {
		if err := LoadSnapshot(inventory.New(), strings.NewReader(in)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// Objects with only generateName were skipped, so their references were
// never checked.
func TestRegressionGenerateNameIsLoaded(t *testing.T) {
	inv := inventory.New()
	y := "apiVersion: batch/v1\nkind: Job\nmetadata: {generateName: migrate-, namespace: a}\nspec: {}\n"
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(y)}); err != nil {
		t.Fatal(err)
	}
	if inv.Get(schema.GroupKind{Group: "batch", Kind: "Job"}, "a", "migrate-*") == nil || len(inv.Warnings) != 0 {
		t.Errorf("objects %v, warnings %v", inv.All(), inv.Warnings)
	}
}

func TestRegressionGenerateNameDefaultNamespace(t *testing.T) {
	inv := inventory.New()
	y := "apiVersion: v1\nkind: Pod\nmetadata: {generateName: t-, namespace: default}\nspec: {}\n---\napiVersion: v1\nkind: Pod\nmetadata: {generateName: t-}\nspec: {}\n"
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(y)}); err != nil {
		t.Fatal(err)
	}
	if n := len(inv.List(model.PodGK)); n != 2 {
		t.Errorf("want 2 pods, got %d", n)
	}
}

func TestRegressionContentOnSeparatorLine(t *testing.T) {
	inv := inventory.New()
	y := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, namespace: x}\n--- {apiVersion: v1, kind: ConfigMap, metadata: {name: b, namespace: x}}\n"
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(y)}); err != nil {
		t.Fatal(err)
	}
	if n := len(inv.List(model.ConfigMapGK)); n != 2 {
		t.Errorf("want 2 configmaps, got %d", n)
	}
}
