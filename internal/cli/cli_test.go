package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/source"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

type result struct {
	stdout, stderr string
	code           int
}

func cli(t *testing.T, stdin string, connect func(source.ConnectOptions) (*source.Clients, error), args ...string) result {
	t.Helper()
	if connect == nil {
		connect = noCluster(t)
	}
	var out, errb bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &errb, connect)
	return result{out.String(), errb.String(), code}
}

const brokenService = `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: wbe}}
`

const onePodService = `
apiVersion: v1
kind: Pod
metadata: {name: only, namespace: shop, labels: {app: only}}
---
apiVersion: v1
kind: Service
metadata: {name: only, namespace: shop}
spec: {selector: {app: only}}
`

func TestExitCodes(t *testing.T) {
	tests := []struct {
		name  string
		stdin string
		args  []string
		code  int
		in    string // substring of stdout+stderr
	}{
		{"clean", onePodService, []string{"-f", "-"}, ExitClean, "No dangling references found."},
		{"broken", brokenService, []string{"-f", "-"}, ExitFindings, "service-selector"},
		{"risky hidden by default", onePodService, []string{"-f", "-", "--risky"}, ExitClean, "RISKY"},
		{"fail on risky", onePodService, []string{"-f", "-", "--fail-on", "risky"}, ExitFindings, "selector matches only one pod"},
		{"bad output format", brokenService, []string{"-f", "-", "-o", "yaml"}, ExitError, `unknown output format "yaml"`},
		{"bad fail-on", brokenService, []string{"-f", "-", "--fail-on", "info"}, ExitError, "unknown --fail-on"},
		{"bad target version", brokenService, []string{"-f", "-", "--target-version", "latest"}, ExitError, "--target-version"},
		{"current without target", brokenService, []string{"-f", "-", "--current-version", "1.23"}, ExitError, "only makes sense together"},
		{"missing file", "", []string{"-f", "does-not-exist.yaml"}, ExitError, "does-not-exist.yaml"},
		{"missing snapshot", "", []string{"--snapshot", "nope.json"}, ExitError, "nope.json"},
		{"bad yaml", "kind: [", []string{"-f", "-"}, ExitError, "<stdin>"},
		{"unknown flag", "", []string{"--frobnicate"}, ExitError, "unknown flag"},
		{"positional args rejected", "", []string{"pods"}, ExitError, "unknown command"},
		{"missing rule file", "", []string{"-f", "-", "--rules", "nope.yaml"}, ExitError, "nope.yaml"},
		{"bad label-change file", "", []string{"-f", "-", "--label-changes", "nope.yaml"}, ExitError, "nope.yaml"},
		{"check subcommand", brokenService, []string{"check", "-f", "-"}, ExitFindings, "service-selector"},
		{"assume-external is case-insensitive", `
apiVersion: v1
kind: Pod
metadata: {name: p, namespace: a}
spec: {containers: [{name: c, image: x, envFrom: [{secretRef: {name: s}}]}]}`, []string{"-f", "-", "--assume-external", "secret"}, ExitClean, "No dangling"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := cli(t, tt.stdin, nil, tt.args...)
			if r.code != tt.code {
				t.Errorf("exit code %d, want %d\nstdout: %s\nstderr: %s", r.code, tt.code, r.stdout, r.stderr)
			}
			if tt.name == "risky hidden by default" {
				// --risky shows RISKY findings but they do not fail the run.
				if !strings.Contains(r.stdout, "RISKY") {
					t.Errorf("--risky should show the finding:\n%s", r.stdout)
				}
				return
			}
			if !strings.Contains(r.stdout+r.stderr, tt.in) {
				t.Errorf("output does not contain %q\nstdout: %s\nstderr: %s", tt.in, r.stdout, r.stderr)
			}
		})
	}
	if r := cli(t, onePodService, nil, "-f", "-"); strings.Contains(r.stdout, "RISKY") {
		t.Error("single-match findings must be off without --risky")
	}
}

func TestUpgradeFlags(t *testing.T) {
	master := `
apiVersion: v1
kind: Node
metadata: {name: cp, labels: {node-role.kubernetes.io/master: ""}}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: rr}
spec: {peerSelector: "has(node-role.kubernetes.io/master)"}
`
	dir := t.TempDir()
	snap := filepath.Join(dir, "snap.json")
	fc := testutil.NewFakeCluster(t, "v1.23.17", master)
	r := cli(t, "", fc.Connect(), "snapshot")
	if r.code != 0 {
		t.Fatalf("snapshot: %+v", r)
	}
	if err := os.WriteFile(snap, []byte(r.stdout), 0o600); err != nil {
		t.Fatal(err)
	}

	// The snapshot records 1.23, so --target-version 1.24 simulates the Reddit upgrade.
	r = cli(t, "", nil, "--snapshot", snap, "--target-version", "1.24")
	if r.code != ExitFindings || !strings.Contains(r.stdout, "matches 1 node today but none after upgrading to 1.24") {
		t.Errorf("snapshot upgrade check: %+v", r)
	}
	// --current-version overrides the snapshot.
	r = cli(t, "", nil, "--snapshot", snap, "--target-version", "1.24", "--current-version", "1.25")
	if r.code != ExitClean || !strings.Contains(r.stderr, "not newer than the current version 1.25") {
		t.Errorf("current-version override: %+v", r)
	}
	// A custom label-change file replaces the built-in data.
	custom := filepath.Join(dir, "changes.yaml")
	_ = os.WriteFile(custom, []byte("changes:\n- {key: node-role.kubernetes.io/master, action: removed, removedIn: '1.30'}\n"), 0o600)
	r = cli(t, "", nil, "--snapshot", snap, "--target-version", "1.24", "--label-changes", custom)
	if r.code != ExitClean {
		t.Errorf("with the label removed only in 1.30, a 1.24 target is fine: %+v", r)
	}
	r = cli(t, "", nil, "--snapshot", snap, "--target-version", "1.30", "--label-changes", custom)
	if r.code != ExitFindings {
		t.Errorf("custom data, 1.30 target: %+v", r)
	}
}

func TestLiveMode(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", `
apiVersion: v1
kind: Node
metadata: {name: n1, labels: {kubernetes.io/os: linux}}
---
apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: Namespace
metadata: {name: other}
---
apiVersion: v1
kind: Secret
metadata: {name: present, namespace: shop}
---
apiVersion: v1
kind: Pod
metadata: {name: web, namespace: shop, labels: {app: web}}
spec:
  containers: [{name: c, image: x, envFrom: [{secretRef: {name: present}}, {secretRef: {name: absent}}]}]
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
---
apiVersion: v1
kind: Service
metadata: {name: typo, namespace: other}
spec: {selector: {app: wbe}}
---
apiVersion: crd.projectcalico.org/v1
kind: IPPool
metadata: {name: gpu}
spec: {cidr: 10.0.0.0/16, nodeSelector: "pool == 'gpu'"}
`)
	r := cli(t, "", fc.Connect(), "-o", "json")
	if r.code != ExitFindings {
		t.Fatalf("live: %+v", r)
	}
	var rep struct {
		Findings []struct{ Check, Kind, Namespace, Name string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range rep.Findings {
		got = append(got, f.Check+" "+f.Kind+"/"+f.Namespace+"/"+f.Name)
	}
	want := "calico-ippool-node-selector IPPool//gpu,secret-ref Pod/shop/web,service-selector Service/other/typo"
	if strings.Join(got, ",") != want {
		t.Errorf("findings = %v\nwant %s", got, want)
	}
	for _, v := range fc.Verbs() {
		if !strings.HasPrefix(v, "list ") {
			t.Errorf("live mode made a non-list call: %s", v)
		}
	}

	// -n limits what is reported on, not what is resolved against.
	r = cli(t, "", fc.Connect(), "-n", "shop")
	if r.code != ExitFindings || strings.Contains(r.stdout, "typo") || strings.Contains(r.stdout, "IPPool") || !strings.Contains(r.stdout, "absent") {
		t.Errorf("-n shop: %+v", r)
	}
	// Built-in rules can be turned off.
	r = cli(t, "", fc.Connect(), "--no-builtin-rules")
	if strings.Contains(r.stdout, "IPPool") {
		t.Errorf("--no-builtin-rules still ran Calico rules:\n%s", r.stdout)
	}
}

func TestConnectError(t *testing.T) {
	r := cli(t, "", func(source.ConnectOptions) (*source.Clients, error) {
		return nil, errors.New("no kubeconfig")
	})
	if r.code != ExitError || !strings.Contains(r.stderr, "no kubeconfig") {
		t.Errorf("%+v", r)
	}
}

func TestSnapshotHasNoSecretData(t *testing.T) {
	fc := testutil.NewFakeCluster(t, "v1.31.0", `
apiVersion: v1
kind: Secret
metadata: {name: db, namespace: shop}
stringData: {password: hunter2}
data: {password: aHVudGVyMg==}
`)
	r := cli(t, "", fc.Connect(), "snapshot")
	if r.code != 0 {
		t.Fatal(r)
	}
	if strings.Contains(r.stdout, "hunter2") || strings.Contains(r.stdout, "aHVudGVyMg") {
		t.Error("secret data leaked into the snapshot")
	}
	if !strings.Contains(r.stdout, `"name": "db"`) || !strings.Contains(r.stdout, `"serverVersion": "1.31.0"`) {
		t.Errorf("snapshot content:\n%s", r.stdout)
	}
}

func TestIgnoreFileDiscovery(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer func() { _ = os.Chdir(wd) }()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if r := cli(t, brokenService, nil, "-f", "-"); r.code != ExitFindings {
		t.Fatalf("setup: %+v", r)
	}
	_ = os.WriteFile(".dangling-ignore", []byte("service-selector Service/shop/web\n"), 0o600)
	r := cli(t, brokenService, nil, "-f", "-")
	if r.code != ExitClean || !strings.Contains(r.stdout, "1 suppressed") {
		t.Errorf(".dangling-ignore in the working directory should be used: %+v", r)
	}
	r = cli(t, brokenService, nil, "-f", "-", "--show-suppressed")
	if !strings.Contains(r.stdout, "BROKEN (suppressed)") || r.code != ExitClean {
		t.Errorf("--show-suppressed: %+v", r)
	}
	_ = os.WriteFile(".dangling-ignore", []byte("broken line with too many fields here\n"), 0o600)
	if r := cli(t, brokenService, nil, "-f", "-"); r.code != ExitError {
		t.Errorf("a malformed ignore file must be an error: %+v", r)
	}
	if r := cli(t, brokenService, nil, "-f", "-", "--ignore-file", "missing"); r.code != ExitError {
		t.Errorf("a named ignore file that is missing must be an error: %+v", r)
	}
}

func TestRulesCommands(t *testing.T) {
	r := cli(t, "", nil, "rules", "lint", "--no-builtin-rules", "../../rules")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "ok: ") {
		t.Errorf("shipped rules must lint clean: %+v", r)
	}
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nrules:\n- {id: x, resource: {kind: X}, path: .s, target: {kind: Node}}\n"), 0o600)
	if r := cli(t, "", nil, "rules", "lint", bad); r.code != ExitError || !strings.Contains(r.stderr, "syntax is required") {
		t.Errorf("lint of a bad file: %+v", r)
	}
	// An extra rule with the id of a built-in rule is rejected.
	dup := filepath.Join(dir, "dup.yaml")
	_ = os.WriteFile(dup, []byte("apiVersion: dangling.io/v1alpha1\nkind: RuleSet\nrules:\n- {id: calico-ippool-node-selector, resource: {kind: X}, path: .s, syntax: calico, target: {kind: Node}}\n"), 0o600)
	if r := cli(t, brokenService, nil, "-f", "-", "--rules", dup); r.code != ExitError || !strings.Contains(r.stderr, "defined in both") {
		t.Errorf("duplicate rule id: %+v", r)
	}

	r = cli(t, "", nil, "rules", "list")
	for _, id := range []string{"service-selector", "secret-ref", "upgrade-label-removed", "calico-bgppeer-node-selector", "cilium-cnp-endpoint-selector"} {
		if !strings.Contains(r.stdout, id) {
			t.Errorf("rules list is missing %s", id)
		}
	}
	if r := cli(t, "", nil, "version"); !strings.Contains(r.stdout, "kubectl-dangling dev") {
		t.Errorf("version: %+v", r)
	}
	if r := cli(t, "", nil, "--help"); r.code != 0 || !strings.Contains(r.stdout, "Exit codes") {
		t.Errorf("help: %+v", r)
	}
}
