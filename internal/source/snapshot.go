package source

import (
	"encoding/json"
	"fmt"
	"io"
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
	APIVersion    string                   `json:"apiVersion"`
	Kind          string                   `json:"kind"`
	ServerVersion string                   `json:"serverVersion,omitempty"`
	CreatedAt     string                   `json:"createdAt,omitempty"`
	Unlisted      []snapshotUnlisted       `json:"unlisted,omitempty"`
	Objects       []map[string]interface{} `json:"objects"`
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
	for _, k := range sortedUnlisted(inv) {
		s.Unlisted = append(s.Unlisted, snapshotUnlisted{k.Group, k.Kind, inv.Unlisted[k]})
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
		inv.Unlisted[schema.GroupKind{Group: u.Group, Kind: u.Kind}] = u.Reason
	}
	inv.ServerVersion = s.ServerVersion
	inv.Authoritative = true
	return nil
}

func sortedUnlisted(inv *inventory.Inventory) []schema.GroupKind {
	var ks []schema.GroupKind
	for k := range inv.Unlisted {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for j := i; j > 0 && ks[j].String() < ks[j-1].String(); j-- {
			ks[j], ks[j-1] = ks[j-1], ks[j]
		}
	}
	return ks
}
