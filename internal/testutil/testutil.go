// Package testutil builds inventories from YAML for tests.
package testutil

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/source"
)

// Manifests loads YAML the way offline mode does: the result is not
// authoritative (it describes only part of a cluster).
func Manifests(t testing.TB, yaml string) *inventory.Inventory {
	t.Helper()
	inv := inventory.New()
	if err := source.LoadFiles(inv, []string{"-"}, source.FileOptions{Stdin: strings.NewReader(yaml)}); err != nil {
		t.Fatalf("loading test manifests: %v", err)
	}
	return inv
}

// Cluster loads YAML as if it were a whole cluster (live or snapshot).
func Cluster(t testing.TB, yaml string) *inventory.Inventory {
	t.Helper()
	inv := Manifests(t, yaml)
	inv.Authoritative = true
	return inv
}
