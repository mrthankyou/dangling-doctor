package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	fakemetadata "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

// Regression tests for the second review pass.

const filterCluster = `
apiVersion: v1
kind: Node
metadata: {name: n1}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPFilter
metadata: {name: f1}
`

const peerUsingF1 = `
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: p}
spec: {filters: [f1]}
`

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A snapshot taken without a rule has no data for the kinds that rule
// needs. References to them were BROKEN; they must be INFO with a warning.
func TestRegressionSnapshotWithoutRuleKinds(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", filterCluster)
	r := cli(t, "", fc.Connect(), "snapshot", "--no-builtin-rules")
	if r.code != 0 {
		t.Fatal(r)
	}
	snap := writeFile(t, "snap.json", r.stdout)
	r = cli(t, peerUsingF1, nil, "-f", "-", "--snapshot", snap, "-o", "json")
	if r.code != ExitClean || !strings.Contains(r.stdout, `"INFO"`) || !strings.Contains(r.stderr, "taken without the rules") {
		t.Errorf("want INFO and a warning, got %+v", r)
	}

	// The same snapshot taken with the rules resolves the reference.
	r = cli(t, "", fc.Connect(), "snapshot")
	snap = writeFile(t, "snap.json", r.stdout)
	if r := cli(t, peerUsingF1, nil, "-f", "-", "--snapshot", snap); r.code != ExitClean || !strings.Contains(r.stdout, "No dangling") {
		t.Errorf("with the rules in the snapshot: %+v", r)
	}
	if r := cli(t, strings.Replace(peerUsingF1, "[f1]", "[nope]", 1), nil, "-f", "-", "--snapshot", snap); r.code != ExitFindings {
		t.Errorf("a missing filter must still be BROKEN: %+v", r)
	}
}

// Calico objects may come from a snapshot under one group and from a PR's
// manifests under the other. A reference must find targets in either.
func TestRegressionTargetsAcrossGroups(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", filterCluster)
	snap := writeFile(t, "snap.json", cli(t, "", fc.Connect(), "snapshot").stdout)
	pr := `
apiVersion: projectcalico.org/v3
kind: BGPFilter
metadata: {name: f-new}
---
apiVersion: projectcalico.org/v3
kind: BGPPeer
metadata: {name: p}
spec: {filters: [f-new, f1]}
`
	if r := cli(t, pr, nil, "-f", "-", "--snapshot", snap); r.code != ExitClean {
		t.Errorf("filters from both groups must resolve: %+v", r)
	}
}

// snapshot must accept -n for the forbidden-list fallback.
func TestRegressionSnapshotNamespaceFlag(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", filterCluster)
	if r := cli(t, "", fc.Connect(), "snapshot", "-n", "shop"); r.code != 0 {
		t.Errorf("snapshot -n: %+v", r)
	}
}

// failingDiscovery makes discovery of one group fail, like a broken
// aggregated API server.
type failingDiscovery struct {
	discovery.DiscoveryInterface
	group string
}

func (f failingDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	if strings.HasPrefix(gv, f.group+"/") {
		return nil, errors.New("the server is currently unable to handle the request")
	}
	return f.DiscoveryInterface.ServerResourcesForGroupVersion(gv)
}

func TestRegressionDiscoveryFailureIsInfo(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", `
apiVersion: example.com/v1
kind: Widget
metadata: {name: w, namespace: shop}
spec: {gadget: g1}
---
apiVersion: broken.example.com/v1
kind: Gadget
metadata: {name: g1}
`)
	fc.Clients.Discovery = failingDiscovery{fc.Clients.Discovery, "broken.example.com"}
	rulesFile := writeFile(t, "r.yaml", `
apiVersion: dangling.io/v1alpha1
kind: RuleSet
metadata: {name: t}
rules:
  - {id: widget-gadget, type: name, resource: {group: example.com, kind: Widget, scope: Namespaced}, path: "{.spec.gadget}", target: {group: broken.example.com, kind: Gadget, scope: cluster}}
`)
	r := cli(t, "", fc.Connect(), "--rules", rulesFile, "--no-builtin-rules", "-o", "json")
	if r.code != ExitClean || !strings.Contains(r.stderr, "cannot discover API group broken.example.com") {
		t.Fatalf("want exit 0 and a discovery warning, got %+v", r)
	}
	var out struct {
		Findings []struct{ Severity, Check string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Findings) != 1 || out.Findings[0].Severity != "INFO" {
		t.Errorf("want one INFO finding, got %+v", out.Findings)
	}
}

// A parse error in a rule's selector keeps the rule id for suppressions.
func TestRegressionParseErrorSuppressedByRuleID(t *testing.T) {
	m := `
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: bad, annotations: {dangling.io/ignore: calico-ippool-node-selector}}
spec: {cidr: 10.0.0.0/16, nodeSelector: "has("}
`
	r := cli(t, m, nil, "-f", "-")
	if r.code != ExitClean || !strings.Contains(r.stdout, "1 suppressed") {
		t.Errorf("%+v", r)
	}
	r = cli(t, m, nil, "-f", "-", "-o", "sarif")
	if !strings.Contains(r.stdout, `"selector-parse-error"`) || !strings.Contains(r.stdout, `"inSource"`) {
		t.Errorf("SARIF must contain the suppressed parse error with an inSource suppression:\n%s", r.stdout)
	}
}

// With every LIST forbidden the tool reported a clean cluster and exit 0.
func TestRegressionNothingListableIsAnError(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", brokenService)
	deny := func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: a.GetResource().Resource}, "", errors.New("denied"))
	}
	fc.Clients.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "*", deny)
	fc.Clients.Metadata.(*fakemetadata.FakeMetadataClient).PrependReactor("list", "*", deny)
	r := cli(t, "", fc.Connect())
	if r.code != ExitError || !strings.Contains(r.stderr, "could not list any of") {
		t.Errorf("%+v", r)
	}
}

// k3s keeps labelling servers node-role.kubernetes.io/master, so its
// removal in 1.24 (a kubeadm change) must not be simulated there.
func TestRegressionK3sKeepsMasterLabel(t *testing.T) {
	y := `
apiVersion: v1
kind: Node
metadata: {name: s1, labels: {node-role.kubernetes.io/master: "true"}}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: rr}
spec: {peerSelector: has(node-role.kubernetes.io/master)}
`
	args := []string{"--current-version", "1.23", "--target-version", "1.24"}
	if r := cli(t, "", testutil.NewFakeCluster(t, "v1.23.17+k3s1", y).Connect(), args...); r.code != ExitClean {
		t.Errorf("k3s: %+v", r)
	}
	if r := cli(t, "", testutil.NewFakeCluster(t, "v1.23.17", y).Connect(), args...); r.code != ExitFindings || !strings.Contains(r.stdout, "upgrade-label-removed") {
		t.Errorf("kubeadm-style cluster: %+v", r)
	}
}
