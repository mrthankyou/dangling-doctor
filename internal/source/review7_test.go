package source

import (
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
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
