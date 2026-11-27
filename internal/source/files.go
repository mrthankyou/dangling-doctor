// Package source loads objects into an inventory from manifests, a
// snapshot or a live cluster.
package source

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/yaml"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// FileOptions controls manifest loading.
type FileOptions struct {
	// DefaultNamespace is given to namespaced objects that have none
	// (usual in `helm template` output). Empty means "default".
	DefaultNamespace string
	// Stdin is read for the path "-".
	Stdin io.Reader
	// Scopes says whether extra (CRD) kinds are namespaced, from rule files.
	Scopes map[schema.GroupKind]bool
}

type doc struct {
	raw map[string]interface{}
	src *model.SourcePos
}

// LoadFiles reads manifests from files, directories (recursively) and "-"
// for stdin, and adds the objects to inv.
func LoadFiles(inv *inventory.Inventory, paths []string, opts FileOptions) error {
	var docs []doc
	for _, p := range paths {
		if p == "-" {
			if opts.Stdin == nil {
				return fmt.Errorf("stdin is not available")
			}
			data, err := io.ReadAll(opts.Stdin)
			if err != nil {
				return fmt.Errorf("reading stdin: %w", err)
			}
			ds, err := parseDocs(data, "<stdin>", false)
			if err != nil {
				return err
			}
			docs = append(docs, ds...)
			continue
		}
		st, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			ds, err := parseFile(p)
			if err != nil {
				return err
			}
			docs = append(docs, ds...)
			continue
		}
		var files []string
		err = filepath.WalkDir(p, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != p && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".yaml", ".yml", ".json":
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return err
		}
		sort.Strings(files)
		for _, f := range files {
			ds, err := parseFile(f)
			if err != nil {
				// Directories often hold non-manifest YAML (chart templates,
				// values files). Skip what does not parse, but say so.
				inv.Warnings = append(inv.Warnings, fmt.Sprintf("skipped %s: %v", f, err))
				continue
			}
			docs = append(docs, ds...)
		}
	}

	// CRDs in the input tell us the scope of their kinds.
	scopes := map[schema.GroupKind]bool{}
	for k, v := range opts.Scopes {
		scopes[k] = v
	}
	for _, d := range docs {
		if kind, _ := d.raw["kind"].(string); kind != "CustomResourceDefinition" {
			continue
		}
		group, _, _ := unstructured.NestedString(d.raw, "spec", "group")
		kind, _, _ := unstructured.NestedString(d.raw, "spec", "names", "kind")
		scope, _, _ := unstructured.NestedString(d.raw, "spec", "scope")
		if kind != "" {
			scopes[schema.GroupKind{Group: group, Kind: kind}] = scope != "Cluster"
		}
	}

	defNS := opts.DefaultNamespace
	if defNS == "" {
		defNS = "default"
	}
	generated := map[string]int{}
	for _, d := range docs {
		// Manifests for Jobs and Pods often set only generateName. Check them
		// under "<generateName>*"; the server would pick the suffix. Several
		// with the same generateName get "*2", "*3", ... so none is lost.
		if meta, ok := d.raw["metadata"].(map[string]interface{}); ok {
			if _, has := meta["name"]; !has {
				if gn, ok := meta["generateName"].(string); ok && gn != "" {
					kind, _ := d.raw["kind"].(string)
					ns, _ := meta["namespace"].(string)
					if ns == "" {
						ns = defNS // as the object will get below (harmless for cluster-scoped kinds)
					}
					id := kind + "/" + ns + "/" + gn
					generated[id]++
					meta["name"] = gn + "*"
					if n := generated[id]; n > 1 {
						meta["name"] = fmt.Sprintf("%s*%d", gn, n)
					}
				}
			}
		}
		o := model.NewObject(d.raw, d.src)
		if o == nil {
			// A kind but no usable name: usually an unquoted YAML 1.1
			// boolean (name: no) or a template that did not render.
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("skipped %s:%d: %v has no metadata.name string",
				d.src.File, d.src.Line, d.raw["kind"]))
			continue
		}
		namespaced, known := model.Namespaced(o.GK())
		if !known {
			namespaced, known = scopes[o.GK()]
		}
		if !known {
			namespaced, known = clusterScope(inv, o.GK())
		}
		switch {
		case known && namespaced && o.Namespace == "":
			setNamespace(o, defNS)
		case known && !namespaced && o.Namespace != "":
			setNamespace(o, "")
		}
		inv.Add(o)
	}
	return nil
}

// clusterScope tells a kind's scope from cluster objects (a snapshot)
// already in the inventory.
func clusterScope(inv *inventory.Inventory, k schema.GroupKind) (namespaced, known bool) {
	for _, o := range inv.List(k) {
		if o.Source == nil {
			return o.Namespace != "", true
		}
	}
	return false, false
}

func setNamespace(o *model.Object, ns string) {
	o.Namespace = ns
	meta, _ := o.Raw["metadata"].(map[string]interface{})
	if meta == nil {
		return
	}
	if ns == "" {
		delete(meta, "namespace")
	} else {
		meta["namespace"] = ns
	}
}

func parseFile(path string) ([]doc, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseDocs(data, path, strings.EqualFold(filepath.Ext(path), ".json"))
}

// parseDocs splits a multi-document stream and decodes every document that
// looks like a Kubernetes object. List kinds are expanded.
func parseDocs(data []byte, file string, isJSON bool) ([]doc, error) {
	type chunk struct {
		text []byte
		line int
	}
	var chunks []chunk
	if isJSON {
		chunks = []chunk{{data, 1}}
	} else {
		var cur bytes.Buffer
		start, lineNo := 0, 0
		flush := func() {
			if start > 0 {
				chunks = append(chunks, chunk{append([]byte(nil), cur.Bytes()...), start})
			}
			cur.Reset()
			start = 0
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
		for sc.Scan() {
			lineNo++
			line := sc.Text()
			// "..." ends a document; the next one may follow without "---".
			if line == "..." || strings.HasPrefix(line, "... ") || strings.HasPrefix(line, "...\t") {
				flush()
				continue
			}
			if line == "---" || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "---\t") {
				flush()
				// "--- {apiVersion: v1, ...}": the document starts on the
				// separator line itself.
				line = strings.TrimSpace(line[3:])
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
			}
			trimmed := strings.TrimSpace(line)
			if start == 0 && strings.HasPrefix(line, "%") {
				continue // a directive (%YAML 1.2) before "---"; not content
			}
			if start == 0 && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
				start = lineNo
			}
			cur.WriteString(line)
			cur.WriteByte('\n')
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		flush()
	}

	var docs []doc
	for _, c := range chunks {
		js, err := yaml.YAMLToJSONStrict(c.text) // duplicate keys are rejected, as kubectl does
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", file, c.line, err)
		}
		var v interface{}
		if err := utiljson.Unmarshal(js, &v); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", file, c.line, err)
		}
		src := &model.SourcePos{File: file, Line: c.line}
		if arr, ok := v.([]interface{}); ok {
			// A top-level array of objects (kubectl ... -o json | jq '.items').
			for _, it := range arr {
				if m, ok := it.(map[string]interface{}); ok {
					if k, _ := m["kind"].(string); k != "" {
						docs = append(docs, doc{m, src})
					}
				}
			}
			continue
		}
		raw, ok := v.(map[string]interface{})
		if !ok {
			continue
		}
		kind, _ := raw["kind"].(string)
		if items, isList := raw["items"].([]interface{}); isList && strings.HasSuffix(kind, "List") {
			for _, it := range items {
				if m, ok := it.(map[string]interface{}); ok {
					docs = append(docs, doc{m, src})
				}
			}
			continue
		}
		if kind == "" {
			continue
		}
		docs = append(docs, doc{raw, src})
	}
	return docs, nil
}
