// Package source loads objects into an inventory from manifests, a
// snapshot or a live cluster.
package source

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/yaml"

	"github.com/mrthankyou/dangling-doctor/internal/inventory"
	"github.com/mrthankyou/dangling-doctor/internal/model"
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

	if len(docs) == 0 && len(paths) > 0 {
		// Usually a render step that failed without stopping the pipe
		// (helm template ... | kubectl dangling-doctor -f -): no input is not a
		// clean result. An explicit empty List is input (an empty doc).
		msg := fmt.Sprintf("no Kubernetes objects found in %s", strings.Join(paths, ", "))
		if len(inv.Warnings) > 0 {
			msg += ":\n  " + strings.Join(inv.Warnings, "\n  ")
		}
		return fmt.Errorf("%s", msg)
	}

	// CRDs in the input tell us the scope of their kinds.
	scopes := map[schema.GroupKind]bool{}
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
		if d.raw == nil {
			continue // an empty List
		}
		o := model.NewObject(d.raw, d.src)
		if o == nil {
			// A kind but no usable name: usually an unquoted YAML 1.1
			// boolean (name: no) or a template that did not render.
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("skipped %s:%d: %v has no metadata.name string",
				d.src.File, d.src.Line, d.raw["kind"]))
			continue
		}
		// Scope, most reliable first: built-in kinds, a CRD in the input,
		// the cluster's own objects (a snapshot), the rule files.
		namespaced, known := model.Namespaced(o.GK())
		if !known {
			namespaced, known = scopes[o.GK()]
		}
		if !known {
			namespaced, known = clusterScope(inv, o.GK())
		}
		if !known {
			namespaced, known = opts.Scopes[o.GK()]
		}
		if !known {
			// A custom resource whose CRD is not in the input. Most are
			// namespaced, and leaving it in namespace "" would hide it from
			// every namespaced search (an Argo Rollout's pods, a Kafka a
			// selector names). Rules do not narrow their search to an
			// assumed namespace (GuessedNamespace).
			namespaced = true
			o.GuessedNamespace = o.Namespace == ""
		}
		switch {
		case namespaced && o.Namespace == "":
			setNamespace(o, defNS)
		case !namespaced && o.Namespace != "":
			setNamespace(o, "")
		}
		// Manifests replace snapshot objects on purpose; two manifests for
		// one object (dev and prod overlays, a patch next to its base) are
		// a mix-up worth knowing about.
		if prev := inv.Get(o.GK(), o.Namespace, o.Name); prev != nil && prev.Source != nil {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("%s is defined twice (%s:%d and %s:%d); the later one is checked",
				o.ID(), prev.Source.File, prev.Source.Line, d.src.File, d.src.Line))
		}
		inv.Add(o)
	}
	return nil
}

// toUTF8 transcodes UTF-16 input (PowerShell 5's default for "> file"),
// recognised by its byte order mark, and drops a UTF-8 BOM.
func toUTF8(data []byte) []byte {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		order = binary.BigEndian
	default:
		return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	}
	data = data[2:]
	u := make([]uint16, len(data)/2)
	for i := range u {
		u[i] = order.Uint16(data[2*i:])
	}
	return []byte(string(utf16.Decode(u)))
}

type jsonChunk struct {
	text []byte
	line int
}

// jsonStream splits JSON input into its values: one object, an array, or
// several values one after another (jq output, NDJSON). ok is false when
// the input is not JSON; it is then YAML, which may also start with "{".
// A .json file must be JSON.
func jsonStream(data []byte, isJSON bool) (out []jsonChunk, ok bool, err error) {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		if isJSON && len(trimmed) > 0 {
			return nil, false, fmt.Errorf("not a JSON object or array")
		}
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		start := dec.InputOffset()
		var v json.RawMessage
		if err := dec.Decode(&v); err == io.EOF {
			return out, true, nil
		} else if err != nil {
			if isJSON {
				return nil, false, err
			}
			return nil, false, nil // YAML flow syntax: {apiVersion: v1, ...}
		}
		// The value starts after any whitespace following start.
		skip := len(data[start:]) - len(bytes.TrimLeft(data[start:], " \t\r\n"))
		line := 1 + bytes.Count(data[:start+int64(skip)], []byte("\n"))
		out = append(out, jsonChunk{[]byte(v), line})
	}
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
	data = toUTF8(data)
	type chunk struct {
		text []byte
		line int
	}
	var chunks []chunk
	if js, ok, err := jsonStream(data, isJSON); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	} else if ok {
		for _, c := range js {
			chunks = append(chunks, chunk(c))
		}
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
			line := strings.TrimPrefix(sc.Text(), "\ufeff") // a BOM where files were concatenated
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
			// Typed lists from the API (a PodList) omit each item's kind
			// and apiVersion; they are the list's.
			itemKind := strings.TrimSuffix(kind, "List")
			if len(items) == 0 {
				docs = append(docs, doc{nil, src}) // input, though no objects
			}
			for _, it := range items {
				if m, ok := it.(map[string]interface{}); ok {
					if k, _ := m["kind"].(string); k == "" && kind != "List" {
						m["kind"] = itemKind
						if _, has := m["apiVersion"]; !has {
							m["apiVersion"] = raw["apiVersion"]
						}
					}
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
