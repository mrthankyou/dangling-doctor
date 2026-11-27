package source

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

const (
	snapshotAPIVersion = "dangling.io/v1alpha1"
	snapshotKind       = "Snapshot"
)

type snapshotFile struct {
	APIVersion    string             `json:"apiVersion"`
	Kind          string             `json:"kind"`
	ServerVersion string             `json:"serverVersion,omitempty"`
	CreatedAt     string             `json:"createdAt,omitempty"`
	Unlisted      []snapshotUnlisted `json:"unlisted,omitempty"`
	Partial       []snapshotPartial  `json:"partial,omitempty"`
	// Listed are the kinds read successfully; Checked are every kind looked
	// for, including kinds the cluster does not serve. A kind missing from
	// Checked was never looked for (the snapshot was taken without the rule
	// that needs it), so references to it cannot be checked.
	Listed  []kindRef                `json:"listed,omitempty"`
	Checked []kindRef                `json:"checked,omitempty"`
	Objects []map[string]interface{} `json:"objects"`
}

type kindRef struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

func kindList(m map[schema.GroupKind]bool) []kindRef {
	out := []kindRef{}
	for k, ok := range m {
		if ok {
			out = append(out, kindRef{k.Group, k.Kind})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Group+"/"+out[i].Kind < out[j].Group+"/"+out[j].Kind
	})
	return out
}

type snapshotPartial struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
}

type snapshotUnlisted struct {
	Group  string `json:"group"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// WriteSnapshot serialises the inventory. Secrets and ConfigMaps were
// loaded as metadata only, so their data cannot end up here.
func WriteSnapshot(inv *inventory.Inventory, w io.Writer, now time.Time) error {
	s := snapshotFile{
		APIVersion:    snapshotAPIVersion,
		Kind:          snapshotKind,
		ServerVersion: inv.ServerVersion,
		CreatedAt:     now.UTC().Format(time.RFC3339),
		Objects:       []map[string]interface{}{},
	}
	for _, o := range inv.All() {
		s.Objects = append(s.Objects, o.Raw)
	}
	for _, k := range sortedKeys(inv.Unlisted) {
		s.Unlisted = append(s.Unlisted, snapshotUnlisted{k.Group, k.Kind, inv.Unlisted[k]})
	}
	for _, k := range sortedKeys(inv.Partial) {
		s.Partial = append(s.Partial, snapshotPartial{k.Group, k.Kind, inv.Partial[k]})
	}
	s.Listed = kindList(inv.Listed)
	if inv.Checked != nil {
		s.Checked = kindList(inv.Checked)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	return enc.Encode(s)
}

// LoadSnapshot reads a snapshot into inv and marks it authoritative.
func LoadSnapshot(inv *inventory.Inventory, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var s snapshotFile
	if err := utiljson.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("snapshot is not valid JSON: %w", err)
	}
	if s.Kind != snapshotKind || s.APIVersion != snapshotAPIVersion {
		return fmt.Errorf("not a kubectl-dangling snapshot (apiVersion %q, kind %q)", s.APIVersion, s.Kind)
	}
	for _, raw := range s.Objects {
		if o := model.NewObject(raw, nil); o != nil {
			inv.Add(o)
		}
	}
	for _, u := range s.Unlisted {
		k := schema.GroupKind{Group: u.Group, Kind: u.Kind}
		inv.Unlisted[k] = u.Reason
		inv.Warnings = append(inv.Warnings, fmt.Sprintf("snapshot: %s could not be read when the snapshot was taken: %s", groupKindName(k), u.Reason))
	}
	for _, pk := range s.Partial {
		inv.Partial[schema.GroupKind{Group: pk.Group, Kind: pk.Kind}] = pk.Namespace
	}
	for _, k := range s.Listed {
		inv.Listed[schema.GroupKind{Group: k.Group, Kind: k.Kind}] = true
	}
	if s.Checked != nil {
		inv.Checked = map[schema.GroupKind]bool{}
		for _, k := range s.Checked {
			inv.Checked[schema.GroupKind{Group: k.Group, Kind: k.Kind}] = true
		}
	}
	inv.ServerVersion = s.ServerVersion
	inv.Authoritative = true
	return nil
}

func sortedKeys(m map[schema.GroupKind]string) []schema.GroupKind {
	ks := make([]schema.GroupKind, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].String() < ks[j].String() })
	return ks
}

func groupKindName(k schema.GroupKind) string {
	if k.Group == "" {
		return k.Kind
	}
	return k.Kind + "." + k.Group
}
