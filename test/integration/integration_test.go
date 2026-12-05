//go:build integration

// Package integration runs the real dangling-doctor binary against a real
// cluster.
//
//	DANGLING_CLUSTER=kind      create a throwaway kind cluster (needs kind and Docker)
//	DANGLING_CLUSTER=minikube  use the "minikube" kubeconfig context
//	DANGLING_CLUSTER=current   use the current kubeconfig context, or in-cluster config
//
// The test creates a namespace pair, a Calico-like BGPPeer CRD (only if the
// cluster has none), a few objects, an RBAC binding, and temporarily labels
// one node. Everything is removed at the end. Run with:
//
//	DANGLING_CLUSTER=minikube go test -tags integration -v ./test/integration
package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

const masterLabel = "node-role.kubernetes.io/master"

var (
	binary     string
	kubeconfig string // empty: default loading rules (or in-cluster)
	kubeCtx    string
)

func TestMain(m *testing.M) {
	mode := os.Getenv("DANGLING_CLUSTER")
	if mode == "" {
		fmt.Println("skipping integration tests: set DANGLING_CLUSTER=kind|minikube|current")
		os.Exit(0)
	}
	tmp, err := os.MkdirTemp("", "dangling-it-")
	if err != nil {
		fatal(err)
	}
	binary = filepath.Join(tmp, "kubectl-dangling_doctor")
	build := exec.Command("go", "build", "-o", binary, "../../cmd/kubectl-dangling_doctor")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fatal(fmt.Errorf("building the binary: %w", err))
	}

	cleanup := func() {}
	switch mode {
	case "kind":
		name := "dangling-it"
		kubeconfig = filepath.Join(tmp, "kubeconfig")
		create := exec.Command("kind", "create", "cluster", "--name", name, "--kubeconfig", kubeconfig, "--wait", "120s")
		create.Stdout, create.Stderr = os.Stdout, os.Stderr
		if err := create.Run(); err != nil {
			_ = exec.Command("kind", "delete", "cluster", "--name", name).Run() // a half-created cluster
			fatal(fmt.Errorf("kind create cluster: %w", err))
		}
		cleanup = func() {
			if os.Getenv("DANGLING_KEEP_CLUSTER") == "" {
				_ = exec.Command("kind", "delete", "cluster", "--name", name).Run()
			}
		}
	case "minikube":
		kubeCtx = "minikube"
	case "current":
	default:
		fatal(fmt.Errorf("unknown DANGLING_CLUSTER %q", mode))
	}
	code := m.Run()
	cleanup()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "integration setup:", err)
	os.Exit(2)
}

func restConfig(t *testing.T) *rest.Config {
	t.Helper()
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubeCtx}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// cluster wraps a dynamic client with create/delete helpers that register cleanups.
type cluster struct {
	t   *testing.T
	dyn dynamic.Interface
	dc  discovery.DiscoveryInterface
}

var gvrs = map[string]schema.GroupVersionResource{
	"Namespace":                {Version: "v1", Resource: "namespaces"},
	"Node":                     {Version: "v1", Resource: "nodes"},
	"Pod":                      {Version: "v1", Resource: "pods"},
	"Service":                  {Version: "v1", Resource: "services"},
	"Secret":                   {Version: "v1", Resource: "secrets"},
	"ServiceAccount":           {Version: "v1", Resource: "serviceaccounts"},
	"Deployment":               {Group: "apps", Version: "v1", Resource: "deployments"},
	"CustomResourceDefinition": {Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"},
	"BGPPeer":                  {Group: "crd.projectcalico.org", Version: "v1", Resource: "bgppeers"},
	"ClusterRole":              {Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
	"ClusterRoleBinding":       {Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"},
}

func (c *cluster) apply(manifest string) {
	c.t.Helper()
	for _, doc := range strings.Split(manifest, "\n---\n") {
		if strings.TrimSpace(doc) == "" {
			continue
		}
		var obj map[string]interface{}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			c.t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: obj}
		gvr, ok := gvrs[u.GetKind()]
		if !ok {
			c.t.Fatalf("no GVR for %s", u.GetKind())
		}
		ri := c.dyn.Resource(gvr).Namespace(u.GetNamespace())
		if _, err := ri.Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			c.t.Fatalf("create %s %s: %v", u.GetKind(), u.GetName(), err)
		}
		c.t.Cleanup(func() {
			bg := metav1.DeletePropagationBackground
			_ = ri.Delete(context.Background(), u.GetName(), metav1.DeleteOptions{PropagationPolicy: &bg})
		})
	}
}

// sweep deletes objects left behind by an earlier run that was killed before
// its cleanups ran. Only names starting with "dangling-it-" that are older
// than an hour are touched, so a run in progress elsewhere is left alone.
func (c *cluster) sweep() {
	for _, kind := range []string{"Namespace", "BGPPeer", "ClusterRole", "ClusterRoleBinding"} {
		ri := c.dyn.Resource(gvrs[kind])
		list, err := ri.List(context.Background(), metav1.ListOptions{})
		if err != nil {
			continue // e.g. the BGPPeer CRD is not installed
		}
		for _, o := range list.Items {
			if !strings.HasPrefix(o.GetName(), "dangling-it-") || time.Since(o.GetCreationTimestamp().Time) < time.Hour {
				continue
			}
			c.t.Logf("removing %s %s left by an earlier run", kind, o.GetName())
			_ = ri.Delete(context.Background(), o.GetName(), metav1.DeleteOptions{})
		}
	}
}

func randSuffix() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// run executes the binary and returns stdout, stderr and the exit code.
func run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	full := append([]string{}, args...)
	if kubeconfig != "" {
		full = append(full, "--kubeconfig", kubeconfig)
	}
	if kubeCtx != "" && !contains(args, "--snapshot") && !contains(args, "-f") {
		full = append(full, "--context", kubeCtx)
	}
	cmd := exec.Command(binary, full...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type finding struct {
	Severity, Check, Kind, Namespace, Name, FieldPath, Reason string
}

func parse(t *testing.T, out string) []finding {
	t.Helper()
	var r struct{ Findings []finding }
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("bad JSON output: %v\n%s", err, out)
	}
	return r.Findings
}

// ours keeps the findings on objects this test created.
func ours(fs []finding, suffix string) []string {
	var out []string
	for _, f := range fs {
		if strings.Contains(f.Namespace, suffix) || strings.Contains(f.Name, suffix) {
			out = append(out, f.Severity+" "+f.Check+" "+f.Kind+"/"+f.Name+" "+f.FieldPath)
		}
	}
	sort.Strings(out)
	return out
}

func TestAgainstCluster(t *testing.T) {
	cfg := restConfig(t)
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{t: t, dyn: dyn, dc: dc}
	c.sweep()
	ctx := context.Background()
	sfx := randSuffix()
	apps, clean := "dangling-it-apps-"+sfx, "dangling-it-clean-"+sfx
	peer := "dangling-it-rr-" + sfx

	// A Calico-like BGPPeer CRD, unless the cluster already has the real one.
	crdGVR := gvrs["CustomResourceDefinition"]
	if _, err := dyn.Resource(crdGVR).Get(ctx, "bgppeers.crd.projectcalico.org", metav1.GetOptions{}); apierrors.IsNotFound(err) {
		c.apply(`
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: bgppeers.crd.projectcalico.org}
spec:
  group: crd.projectcalico.org
  scope: Cluster
  names: {kind: BGPPeer, plural: bgppeers, singular: bgppeer, listKind: BGPPeerList}
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
        x-kubernetes-preserve-unknown-fields: true
`)
		waitFor(t, 60*time.Second, func() bool {
			_, err := dyn.Resource(gvrs["BGPPeer"]).List(ctx, metav1.ListOptions{Limit: 1})
			return err == nil
		})
	} else if err != nil {
		t.Fatal(err)
	}

	c.apply(fmt.Sprintf(`
apiVersion: v1
kind: Namespace
metadata: {name: %[1]s}
---
apiVersion: v1
kind: Namespace
metadata: {name: %[2]s}
---
apiVersion: crd.projectcalico.org/v1
kind: BGPPeer
metadata: {name: %[3]s}
spec:
  peerSelector: "has(node-role.kubernetes.io/master)"
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: %[1]s}
spec:
  replicas: 0
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: c, image: registry.k8s.io/pause:3.10}]}
---
apiVersion: v1
kind: Service
metadata: {name: web-typo, namespace: %[1]s}
spec:
  selector: {app: wbe}
  ports: [{port: 80}]
---
apiVersion: v1
kind: Pod
metadata: {name: needs-secret, namespace: %[1]s}
spec:
  containers:
  - name: c
    image: registry.k8s.io/pause:3.10
    envFrom: [{secretRef: {name: does-not-exist}}]
---
apiVersion: v1
kind: Secret
metadata: {name: present, namespace: %[2]s}
stringData: {token: integration-test-secret-value}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: ok, namespace: %[2]s}
spec:
  replicas: 0
  selector: {matchLabels: {app: ok}}
  template:
    metadata: {labels: {app: ok}}
    spec: {containers: [{name: c, image: registry.k8s.io/pause:3.10, envFrom: [{secretRef: {name: present}}]}]}
---
apiVersion: v1
kind: Service
metadata: {name: ok, namespace: %[2]s}
spec:
  selector: {app: ok}
  ports: [{port: 80}]
`, apps, clean, peer))

	// The namespaces' default ServiceAccounts appear asynchronously.
	time.Sleep(2 * time.Second)

	t.Run("target 1.24 reports the BGPPeer, Service typo and missing Secret", func(t *testing.T) {
		out, stderr, code := run(t, "--target-version", "1.24", "-o", "json")
		if code != 1 {
			t.Fatalf("exit code %d, want 1\nstderr: %s", code, stderr)
		}
		got := ours(parse(t, out), sfx)
		want := []string{
			"BROKEN calico-bgppeer-peer-selector BGPPeer/" + peer + " spec.peerSelector",
			"BROKEN secret-ref Pod/needs-secret spec.containers[0].envFrom[0].secretRef.name",
			"BROKEN service-selector Service/web-typo spec.selector",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("findings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
		for _, f := range parse(t, out) {
			if f.Name == peer && !strings.Contains(f.Reason, "use node-role.kubernetes.io/control-plane") {
				t.Errorf("the BGPPeer finding should carry the rename hint: %q", f.Reason)
			}
		}
	})

	t.Run("Reddit sequence: master label present, upgrade 1.23 to 1.24", func(t *testing.T) {
		nodes, err := dyn.Resource(gvrs["Node"]).List(ctx, metav1.ListOptions{})
		if err != nil || len(nodes.Items) == 0 {
			t.Fatalf("listing nodes: %v", err)
		}
		node := nodes.Items[0].GetName()
		if _, had := nodes.Items[0].GetLabels()[masterLabel]; had {
			t.Skipf("node %s already carries %s; not touching it", node, masterLabel)
		}
		patch := func(v interface{}) {
			b, _ := json.Marshal(map[string]interface{}{"metadata": map[string]interface{}{"labels": map[string]interface{}{masterLabel: v}}})
			if _, err := dyn.Resource(gvrs["Node"]).Patch(ctx, node, types.MergePatchType, b, metav1.PatchOptions{}); err != nil {
				t.Fatalf("labelling node %s: %v", node, err)
			}
		}
		patch("")
		t.Cleanup(func() { patch(nil) })

		// Today the selector matches the node: no finding.
		out, _, _ := run(t, "-o", "json")
		if got := ours(parse(t, out), peer); len(got) != 0 {
			t.Errorf("with the label present the BGPPeer is fine today, got %v", got)
		}
		// After the upgrade it will not.
		out, stderr, code := run(t, "--current-version", "1.23", "--target-version", "1.24", "-o", "json")
		if code != 1 {
			t.Fatalf("exit code %d\nstderr: %s", code, stderr)
		}
		var hit *finding
		for _, f := range parse(t, out) {
			if f.Name == peer {
				f := f
				hit = &f
			}
		}
		if hit == nil || hit.Severity != "BROKEN" || hit.Check != "upgrade-label-removed" ||
			!strings.Contains(hit.Reason, "matches 1 node today but none after upgrading to 1.24") {
			t.Errorf("want BROKEN upgrade-label-removed with the simulation reason, got %+v", hit)
		}
	})

	t.Run("clean namespace exits 0", func(t *testing.T) {
		out, stderr, code := run(t, "-n", clean)
		if code != 0 {
			t.Errorf("exit code %d, want 0\n%s\n%s", code, out, stderr)
		}
		if !strings.Contains(out, "No dangling references found.") {
			t.Errorf("output:\n%s", out)
		}
	})

	t.Run("snapshot round trip gives the same findings offline", func(t *testing.T) {
		snap, stderr, code := run(t, "snapshot")
		if code != 0 {
			t.Fatalf("snapshot failed: %s", stderr)
		}
		if strings.Contains(snap, "integration-test-secret-value") || strings.Contains(snap, "aW50ZWdyYXRpb24tdGVzdC1zZWNyZXQtdmFsdWU") {
			t.Fatal("secret data leaked into the snapshot")
		}
		path := filepath.Join(t.TempDir(), "snap.json")
		if err := os.WriteFile(path, []byte(snap), 0o600); err != nil {
			t.Fatal(err)
		}
		live, _, _ := run(t, "-o", "json")
		offline, stderr, _ := run(t, "--snapshot", path, "-o", "json")
		a, b := ours(parse(t, live), sfx), ours(parse(t, offline), sfx)
		if strings.Join(a, "\n") != strings.Join(b, "\n") || len(a) == 0 {
			t.Errorf("live and snapshot findings differ:\nlive:\n  %s\nsnapshot:\n  %s\nstderr: %s",
				strings.Join(a, "\n  "), strings.Join(b, "\n  "), stderr)
		}
	})

	t.Run("the minimal ClusterRole is enough", func(t *testing.T) {
		role, err := os.ReadFile("../../deploy/clusterrole.yaml")
		if err != nil {
			t.Fatal(err)
		}
		sa := "dangling-reader"
		docs := strings.Split(string(role), "\n---\n")
		roleDoc := strings.Replace(docs[0], "name: dangling-doctor-reader", "name: dangling-it-reader-"+sfx, 1)
		c.apply(fmt.Sprintf(`
apiVersion: v1
kind: ServiceAccount
metadata: {name: %[1]s, namespace: %[2]s}
---
%[3]s
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: dangling-it-reader-%[4]s}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: dangling-it-reader-%[4]s}
subjects: [{kind: ServiceAccount, name: %[1]s, namespace: %[2]s}]
`, sa, clean, roleDoc, sfx))
		time.Sleep(2 * time.Second) // RBAC propagation

		user := fmt.Sprintf("system:serviceaccount:%s:%s", clean, sa)
		asSA, stderr, code := run(t, "--as", user, "-o", "json")
		if strings.Contains(stderr, "cannot list") {
			t.Errorf("the ClusterRole is missing permissions:\n%s", stderr)
		}
		admin, _, _ := run(t, "-o", "json")
		a, b := ours(parse(t, admin), sfx), ours(parse(t, asSA), sfx)
		if strings.Join(a, "\n") != strings.Join(b, "\n") {
			t.Errorf("findings differ with the minimal role (exit %d):\nadmin:\n  %s\nreader:\n  %s",
				code, strings.Join(a, "\n  "), strings.Join(b, "\n  "))
		}
	})
}

func waitFor(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatal("timed out waiting")
}
