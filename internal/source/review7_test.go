package source

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

const cmA = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}}`
const cmB = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b"}}`

func TestRegressionJSONStreams(t *testing.T) {
	for name, in := range map[string]struct {
		data   string
		isJSON bool
	}{
		"NDJSON on stdin":          {cmA + "\n" + cmB + "\n", false},
		"jq output in a .json":     {cmA + "\n" + strings.ReplaceAll(cmB, ",", ",\n  ") + "\n", true},
		"YAML flow mapping":        {"{apiVersion: v1, kind: ConfigMap, metadata: {name: a}}\n---\n{apiVersion: v1, kind: ConfigMap, metadata: {name: b}}\n", false},
		"BOM before a separator":   {"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n\ufeff---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: b}\n", false},
		"typed list without kinds": {`{"apiVersion":"v1","kind":"ConfigMapList","items":[{"metadata":{"name":"a"}},{"metadata":{"name":"b"}}]}`, true},
	} {
		docs, err := parseDocs([]byte(in.data), "f", in.isJSON)
		if err != nil || names(t, docs) != "a b" {
			t.Errorf("%s: docs %q, err %v", name, names(t, docs), err)
		}
	}
	docs, _ := parseDocs([]byte(cmA+cmB), "f.json", true)
	if len(docs) == 2 && docs[1].src.Line != 1 {
		t.Errorf("line of the second value: %d", docs[1].src.Line)
	}
}

func TestRegressionUTF16(t *testing.T) {
	text := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: b}\n"
	u := utf16.Encode([]rune(text))
	data := []byte{0xFF, 0xFE}
	for _, c := range u {
		data = append(data, byte(c), byte(c>>8))
	}
	docs, err := parseDocs(data, "f.yaml", false)
	if err != nil || names(t, docs) != "a b" {
		t.Errorf("docs %q, err %v", names(t, docs), err)
	}
}

func TestRegressionEmptyInputAndDuplicates(t *testing.T) {
	if err := LoadFiles(inventory.New(), []string{"-"}, FileOptions{Stdin: strings.NewReader("")}); err == nil {
		t.Error("empty input loaded without an error")
	}
	inv := inventory.New()
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader(cmA + "\n" + cmA)}); err != nil {
		t.Fatal(err)
	}
	if len(inv.Warnings) != 1 || !strings.Contains(inv.Warnings[0], "defined twice") {
		t.Errorf("warnings %q", inv.Warnings)
	}
}

func TestRegressionReview8Loading(t *testing.T) {
	// An explicit empty List is input, not "nothing rendered".
	if err := LoadFiles(inventory.New(), []string{"-"}, FileOptions{Stdin: strings.NewReader(`{"apiVersion":"v1","kind":"List","items":[]}`)}); err != nil {
		t.Errorf("empty List: %v", err)
	}
	// The error for a directory where nothing parsed says why.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "t.yaml"), []byte("a: {{ .Values.x }}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := LoadFiles(inventory.New(), []string{dir}, FileOptions{}); err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Errorf("error %v does not name the skipped file", err)
	}
	// A legacy-group manifest replaces the cluster's copy of the object.
	inv := inventory.New()
	inv.Add(model.NewObject(map[string]interface{}{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]interface{}{"name": "web", "namespace": "default"}}, nil))
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader("apiVersion: extensions/v1beta1\nkind: Deployment\nmetadata: {name: web}\n")}); err != nil {
		t.Fatal(err)
	}
	if l := inv.List(model.DeploymentGK); len(l) != 1 || l[0].Source == nil {
		t.Errorf("deployments after loading: %v", l)
	}
	// target.scope all says nothing about scope; the snapshot's real
	// (cluster) scope wins, and an unknown kind's namespace is a guess.
	inv = inventory.New()
	inv.Add(model.NewObject(map[string]interface{}{"apiVersion": "x.io/v1", "kind": "Widget", "metadata": map[string]interface{}{"name": "w"}}, nil))
	if err := LoadFiles(inv, []string{"-"}, FileOptions{Stdin: strings.NewReader("apiVersion: x.io/v1\nkind: Widget\nmetadata: {name: w}\n---\napiVersion: x.io/v1\nkind: Gadget\nmetadata: {name: g}\n"),
		Scopes: map[schema.GroupKind]bool{{Group: "x.io", Kind: "Widget"}: true}}); err != nil {
		t.Fatal(err)
	}
	if l := inv.List(schema.GroupKind{Group: "x.io", Kind: "Widget"}); len(l) != 1 || l[0].Namespace != "" {
		t.Errorf("widgets: %v", l)
	}
	if g := inv.Get(schema.GroupKind{Group: "x.io", Kind: "Gadget"}, "default", "g"); g == nil || !g.GuessedNamespace {
		t.Errorf("gadget: %+v", g)
	}
}
