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

// Regression tests for the sixth review pass.

const ruleHead = "apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nrules:\n"

// lint must reject what check rejects.
func TestRegressionLintSeesBuiltinRuleIDs(t *testing.T) {
	f := writeFile(t, "r.yaml", ruleHead+"- {id: calico-bgppeer-node-selector, resource: {kind: X}, path: .s, syntax: calico, target: {kind: Node}}\n")
	if r := cli(t, "", nil, "rules", "lint", f); r.code != ExitError {
		t.Errorf("lint accepted a built-in rule id: %+v", r)
	}
	if r := cli(t, "", nil, "rules", "lint", "--no-builtin-rules", f); r.code != 0 {
		t.Errorf("lint --no-builtin-rules: %+v", r)
	}
}

// A rule may not reuse a built-in check id.
func TestRegressionRuleIDClashesWithBuiltinCheck(t *testing.T) {
	f := writeFile(t, "r.yaml", ruleHead+"- {id: service-selector, resource: {kind: X}, path: .s, syntax: calico, target: {kind: Node}}\n")
	if r := cli(t, "", nil, "rules", "lint", f); r.code != ExitError || !strings.Contains(r.stderr, "built-in checks") {
		t.Errorf("%+v", r)
	}
}

// target.scope same on a cluster-scoped resource can never match.
func TestRegressionSameScopeOnClusterResource(t *testing.T) {
	f := writeFile(t, "r.yaml", ruleHead+"- {id: x-pods, resource: {kind: X, scope: Cluster}, path: .s, syntax: calico, target: {kind: Pod, scope: same}}\n")
	if r := cli(t, "", nil, "rules", "lint", f); r.code != ExitError {
		t.Errorf("%+v", r)
	}
}

// The reasons kinds could not be read survive in a snapshot.
func TestRegressionSnapshotKeepsUnlistedReasons(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", brokenService)
	fc.Clients.Dynamic.(*fakedynamic.FakeDynamicClient).PrependReactor("list", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "", errors.New("denied"))
	})
	r := cli(t, "", fc.Connect(), "snapshot")
	if r.code != 0 {
		t.Fatal(r)
	}
	snap := writeFile(t, "snap.json", r.stdout)
	r = cli(t, "", nil, "--snapshot", snap)
	if !strings.Contains(r.stderr, "Service") || !strings.Contains(r.stderr, "forbidden") {
		t.Errorf("no warning names the unread kind: %q", r.stderr)
	}
}
