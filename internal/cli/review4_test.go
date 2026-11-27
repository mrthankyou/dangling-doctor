package cli

import (
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

// Regression tests for the fourth review pass.

// Calico's docs disable an IPPool with nodeSelector "!all()".
func TestRegressionCalicoNotAllIsIntentional(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", `
apiVersion: v1
kind: Node
metadata: {name: n1}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: old}
spec: {cidr: 10.0.0.0/16, nodeSelector: "!all()"}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: also-old}
spec: {cidr: 10.1.0.0/16, nodeSelector: " ! ( all ( ) ) "}
`)
	if r := cli(t, "", fc.Connect()); r.code != ExitClean {
		t.Errorf("%+v", r)
	}
}

// projectcalico.org/ labels are added by Calico, not set on pods.
func TestRegressionCalicoGeneratedLabelsAreInfo(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", `
apiVersion: v1
kind: Pod
metadata: {name: speaker, namespace: bgp, labels: {app: speaker}}
spec: {containers: [{name: c, image: x}]}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: lw}
spec: {localWorkloadSelector: "projectcalico.org/namespace == 'bgp'", asNumber: 64512}
`)
	r := cli(t, "", fc.Connect())
	if r.code != ExitClean || !strings.Contains(r.stdout, "INFO") || !strings.Contains(r.stdout, "Calico-generated") {
		t.Errorf("%+v", r)
	}
}

// Two manifests with the same generateName collapsed into one object.
func TestRegressionGenerateNameCollisions(t *testing.T) {
	m := `
apiVersion: v1
kind: Pod
metadata: {generateName: test-, namespace: ns}
spec: {containers: [{name: c, image: x, envFrom: [{secretRef: {name: missing}}]}]}
---
apiVersion: v1
kind: Pod
metadata: {generateName: test-, namespace: ns}
spec: {containers: [{name: c, image: x, envFrom: [{secretRef: {name: also-missing}}]}]}
`
	r := cli(t, m, nil, "-f", "-")
	if r.code != ExitFindings || !strings.Contains(r.stdout, "Pod/ns/test-* ") || !strings.Contains(r.stdout, "Pod/ns/test-*2") {
		t.Errorf("both pods must be checked: %+v", r)
	}
}

// A multi-line selector split a table row.
func TestRegressionMultiLineSelectorStaysOnOneRow(t *testing.T) {
	m := "apiVersion: crd.projectcalico.org/v1\nkind: BGPPeer\nmetadata: {name: multi}\nspec:\n  peerSelector: |\n    has(a)\n    && b == 'x'\n"
	r := cli(t, m, nil, "-f", "-")
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 4 || !strings.Contains(lines[1], "has(a) && b == 'x'") || !strings.Contains(lines[1], "[calico-bgppeer-peer-selector]") {
		t.Errorf("want header, one row, blank line, summary; got:\n%s", r.stdout)
	}
}

// --current-version v1.23.5+k3s1 identifies k3s for manifest-only runs.
func TestRegressionK3sFromCurrentVersionFlag(t *testing.T) {
	m := "apiVersion: crd.projectcalico.org/v1\nkind: BGPPeer\nmetadata: {name: rr}\nspec: {peerSelector: has(node-role.kubernetes.io/master)}\n"
	if r := cli(t, m, nil, "-f", "-", "--current-version", "1.23.5+k3s1", "--target-version", "1.30"); strings.Contains(r.stdout, "upgrade-label-removed") {
		t.Errorf("k3s keeps the master label: %+v", r)
	}
	if r := cli(t, m, nil, "-f", "-", "--current-version", "1.23.5", "--target-version", "1.30"); !strings.Contains(r.stdout, "upgrade-label-removed") {
		t.Errorf("without k3s the removal is simulated: %+v", r)
	}
}

// When some kinds cannot be read the run says its results are incomplete.
func TestRegressionIncompleteResultsAreAnnounced(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", brokenService)
	fc.Clients.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "", errors.New("denied"))
	})
	r := cli(t, "", fc.Connect())
	if r.code != ExitClean || !strings.Contains(r.stderr, "results are incomplete: 1 resource kinds") {
		t.Errorf("%+v", r)
	}
}
