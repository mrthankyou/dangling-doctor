// Package testutil builds inventories from YAML for tests.
package testutil

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/rules"
	"github.com/mrthankyou/kubectl-dangling/internal/source"
	bundled "github.com/mrthankyou/kubectl-dangling/rules"
)

// Manifests loads YAML the way offline mode does: the result is not
// authoritative (it describes only part of a cluster). Kind scopes come
// from the built-in rules, as in the CLI.
func Manifests(t testing.TB, yaml string) *inventory.Inventory {
	t.Helper()
	rs, err := rules.LoadFS(bundled.FS)
	if err != nil {
		t.Fatalf("loading built-in rules: %v", err)
	}
	inv := inventory.New()
	if err := source.LoadFiles(inv, []string{"-"}, source.FileOptions{Stdin: strings.NewReader(yaml), Scopes: rules.Scopes(rs)}); err != nil {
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
