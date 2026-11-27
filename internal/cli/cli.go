// Package cli is the command-line front end. main only calls Run.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/extract"
	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/report"
	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/rules"
	"github.com/mrthankyou/kubectl-dangling/internal/source"
	"github.com/mrthankyou/kubectl-dangling/internal/suppress"
	"github.com/mrthankyou/kubectl-dangling/internal/upgrade"
	bundled "github.com/mrthankyou/kubectl-dangling/rules"
)

// Version is set at build time with -ldflags "-X ...cli.Version=...".
var Version = "dev"

// Exit codes.
const (
	ExitClean    = 0
	ExitFindings = 1
	ExitError    = 2
)

// errFindings signals "the check ran and found problems".
var errFindings = errors.New("dangling references found")

type options struct {
	// cluster
	kubeconfig, context, namespace, as string
	// offline
	files    []string
	snapshot string
	// rules and data
	ruleFiles      []string
	noBuiltinRules bool
	labelChanges   string
	// upgrade
	targetVersion, currentVersion string
	// behaviour
	risky          bool
	failOn         string
	assumeExternal []string
	ignoreFile     string
	showSuppressed bool
	output         string

	stdin          io.Reader
	stdout, stderr io.Writer
	// connect is replaceable in tests.
	connect func(source.ConnectOptions) (*source.Clients, error)
}

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(args, stdin, stdout, stderr, source.Connect)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, connect func(source.ConnectOptions) (*source.Clients, error)) int {
	o := &options{stdin: stdin, stdout: stdout, stderr: stderr, connect: connect}
	root := newRoot(o)
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	err := root.Execute()
	switch {
	case err == nil:
		return ExitClean
	case errors.Is(err, errFindings):
		return ExitFindings
	default:
		fmt.Fprintln(stderr, "error:", err)
		return ExitError
	}
}

func newRoot(o *options) *cobra.Command {
	root := &cobra.Command{
		Use:   "kubectl-dangling",
		Short: "Find Kubernetes label selectors and name references that point to nothing",
		Long: `kubectl-dangling finds label selectors and name references that resolve to
nothing: a Service whose selector has a typo, a Pod that mounts a missing
Secret, a Calico BGPPeer that selects nodes by a label the next Kubernetes
version removes.

Without -f or --snapshot it reads the current cluster (get/list only).
With -f it reads manifests from files, directories or stdin ("-").

Exit codes: 0 clean, 1 BROKEN references found, 2 error.`,
		Example: `  # Check the current cluster
  kubectl dangling

  # Will anything break when the cluster moves to 1.24?
  kubectl dangling --target-version 1.24

  # CI: check rendered manifests against a saved cluster snapshot
  kubectl dangling snapshot > snap.json
  helm template ./chart > rendered.yaml
  kubectl dangling -f rendered.yaml --snapshot snap.json -o sarif > dangling.sarif`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          func(cmd *cobra.Command, _ []string) error { return o.check(cmd.Context()) },
	}
	pf := root.PersistentFlags()
	pf.StringVar(&o.kubeconfig, "kubeconfig", "", "path to the kubeconfig file")
	pf.StringVar(&o.context, "context", "", "kubeconfig context to use")
	pf.StringVar(&o.as, "as", "", "user to impersonate for the read requests")
	pf.StringArrayVar(&o.ruleFiles, "rules", nil, "extra CRD rule file or directory (repeatable)")
	pf.BoolVar(&o.noBuiltinRules, "no-builtin-rules", false, "do not load the built-in Calico and Cilium rules")

	checkFlags := func(c *cobra.Command) {
		f := c.Flags()
		f.StringVarP(&o.namespace, "namespace", "n", "", "live: only report on objects in this namespace; offline: namespace for manifests that have none")
		f.StringArrayVarP(&o.files, "filename", "f", nil, "manifest file, directory or - for stdin (repeatable); switches to offline mode")
		f.StringVar(&o.snapshot, "snapshot", "", "cluster snapshot to resolve against (see the snapshot command); switches to offline mode")
		f.StringVar(&o.targetVersion, "target-version", "", "Kubernetes version to simulate an upgrade to, for example 1.24")
		f.StringVar(&o.currentVersion, "current-version", "", "current Kubernetes version (default: the cluster or snapshot version)")
		f.StringVar(&o.labelChanges, "label-changes", "", "label-change data file to use in place of the built-in one")
		f.BoolVar(&o.risky, "risky", false, "also report selectors that match exactly one object (RISKY)")
		f.StringVar(&o.failOn, "fail-on", "broken", "lowest severity that makes the exit code 1: broken or risky")
		f.StringSliceVar(&o.assumeExternal, "assume-external", nil, "kinds whose missing objects are not reported, for example Secret,ConfigMap")
		f.StringVar(&o.ignoreFile, "ignore-file", "", "suppression file (default: .dangling-ignore in the current directory)")
		f.BoolVar(&o.showSuppressed, "show-suppressed", false, "include suppressed findings in the output")
		f.StringVarP(&o.output, "output", "o", "table", "output format: table, json or sarif")
	}
	checkFlags(root)

	check := &cobra.Command{
		Use:   "check",
		Short: "Check for dangling references (the default command)",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return o.check(cmd.Context()) },
	}
	checkFlags(check)

	snapshot := &cobra.Command{
		Use:   "snapshot",
		Short: "Write a snapshot of the current cluster to stdout, for offline checks",
		Long: `Write a snapshot of the current cluster to stdout.

Secrets and ConfigMaps are stored as names and labels only; their data is
never read. Other objects are stored in full, so treat the file like the
output of "kubectl get -o yaml".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.runSnapshot(cmd.Context()) },
	}
	snapshot.Flags().StringVarP(&o.namespace, "namespace", "n", "", "namespace to list kinds in when a cluster-wide list is forbidden")

	rulesCmd := &cobra.Command{Use: "rules", Short: "Work with CRD rule files"}
	rulesCmd.AddCommand(&cobra.Command{
		Use:   "lint FILE|DIR...",
		Short: "Validate rule files",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			rs, err := rules.LoadPaths(args)
			if err != nil {
				return err
			}
			// The same check as `check` runs: ids must not clash with the
			// built-in rules either (unless they are not loaded).
			all := rs
			if !o.noBuiltinRules {
				b, err := rules.LoadFS(bundled.FS)
				if err != nil {
					return fmt.Errorf("built-in rules: %w", err)
				}
				b = append(b, rs...)
				all = b
			}
			if err := rules.CheckUnique(all); err != nil {
				if len(all) > len(rs) {
					return fmt.Errorf("%w (pass --no-builtin-rules to lint the built-in rule files themselves)", err)
				}
				return err
			}
			fmt.Fprintf(o.stdout, "ok: %d rules\n", len(rs))
			return nil
		},
	})
	rulesCmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List every check id (built-in checks and loaded rules)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			rs, err := o.loadRules()
			if err != nil {
				return err
			}
			for _, c := range extract.BuiltinChecks {
				fmt.Fprintf(o.stdout, "%-40s %s\n", c[0], c[1])
			}
			for _, r := range rs {
				fmt.Fprintf(o.stdout, "%-40s %s\n", r.ID, r.Description)
			}
			return nil
		},
	})

	version := &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run:   func(_ *cobra.Command, _ []string) { fmt.Fprintln(o.stdout, "kubectl-dangling", Version) },
	}
	root.AddCommand(check, snapshot, rulesCmd, version)
	return root
}

func (o *options) loadRules() ([]*rules.Rule, error) {
	var rs []*rules.Rule
	if !o.noBuiltinRules {
		b, err := rules.LoadFS(bundled.FS)
		if err != nil {
			return nil, fmt.Errorf("built-in rules: %w", err)
		}
		rs = b
	}
	extra, err := rules.LoadPaths(o.ruleFiles)
	if err != nil {
		return nil, err
	}
	rs = append(rs, extra...)
	return rs, rules.CheckUnique(rs)
}

// extraKinds lists the CRD kinds the rules read or point at.
func extraKinds(rs []*rules.Rule) []source.ExtraKind {
	var out []source.ExtraKind
	for _, r := range rs {
		out = append(out, source.ExtraKind{Groups: r.AllGroups(), Kind: r.Resource.Kind})
		out = append(out, source.ExtraKind{Groups: r.TargetGroups(), Kind: r.Target.Kind})
	}
	return out
}

func (o *options) loadLive(ctx context.Context, inv *inventory.Inventory, rs []*rules.Rule) error {
	clients, err := o.connect(source.ConnectOptions{Kubeconfig: o.kubeconfig, Context: o.context, As: o.as})
	if err != nil {
		return err
	}
	if err := source.LoadLive(ctx, clients, inv, source.LiveOptions{Extra: extraKinds(rs), Namespace: o.namespace}); err != nil {
		return err
	}
	if len(inv.Listed) == 0 && len(inv.Unlisted) > 0 {
		// Reporting "no dangling references" would be a lie.
		var reason string
		for _, r := range inv.Unlisted {
			reason = r // the reasons are almost always the same ("list is forbidden")
			break
		}
		hint := "check the permissions of the user you run as (deploy/clusterrole.yaml has the ones needed)"
		if o.namespace == "" {
			hint += ", or pass -n <namespace> if you can only read one namespace"
		}
		return fmt.Errorf("could not list any of %d resource kinds (%s); %s", len(inv.Unlisted), reason, hint)
	}
	return nil
}

func (o *options) runSnapshot(ctx context.Context) error {
	rs, err := o.loadRules()
	if err != nil {
		return err
	}
	inv := inventory.New()
	if err := o.loadLive(ctx, inv, rs); err != nil {
		return err
	}
	o.printWarnings(inv)
	return source.WriteSnapshot(inv, o.stdout, time.Now())
}

func (o *options) printWarnings(inv *inventory.Inventory) {
	for _, w := range inv.Warnings {
		fmt.Fprintln(o.stderr, "warning:", w)
	}
}

func (o *options) check(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	switch o.output {
	case "table", "json", "sarif":
	default:
		return fmt.Errorf("unknown output format %q (want table, json or sarif)", o.output)
	}
	switch o.failOn {
	case "broken":
	case "risky":
		o.risky = true
	default:
		return fmt.Errorf("unknown --fail-on value %q (want broken or risky)", o.failOn)
	}

	rs, err := o.loadRules()
	if err != nil {
		return err
	}
	changes := upgrade.Default()
	if o.labelChanges != "" {
		b, err := os.ReadFile(o.labelChanges)
		if err != nil {
			return err
		}
		if changes, err = upgrade.Parse(b); err != nil {
			return err
		}
	}

	// Load.
	inv := inventory.New()
	offline := len(o.files) > 0 || o.snapshot != ""
	if offline {
		if o.snapshot != "" {
			f, err := os.Open(o.snapshot)
			if err != nil {
				return err
			}
			err = source.LoadSnapshot(inv, f)
			_ = f.Close() // read-only file
			if err != nil {
				return fmt.Errorf("%s: %w", o.snapshot, err)
			}
		}
		scopes := map[schema.GroupKind]bool{}
		for _, r := range rs {
			if r.Resource.Scope == "" {
				continue
			}
			for _, g := range r.AllGroups() {
				scopes[schema.GroupKind{Group: g, Kind: r.Resource.Kind}] = r.Resource.Scope == "Namespaced"
			}
		}
		if err := source.LoadFiles(inv, o.files, source.FileOptions{DefaultNamespace: o.namespace, Stdin: o.stdin, Scopes: scopes}); err != nil {
			return err
		}
	} else if err := o.loadLive(ctx, inv, rs); err != nil {
		return err
	}

	// Upgrade plan. Label changes that a distribution does not make (k3s
	// keeps the master label) are dropped when the distribution is known.
	dist := upgrade.Distribution(o.currentVersion) // --current-version v1.23.5+k3s1
	if dist == "" {
		dist = upgrade.Distribution(inv.ServerVersion)
	}
	changes = upgrade.ForDistribution(changes, dist)
	ropts := resolve.Options{Risky: o.risky, Changes: changes, AssumeExternal: map[string]bool{}}
	for _, k := range o.assumeExternal {
		ropts.AssumeExternal[strings.ToLower(strings.TrimSpace(k))] = true
	}
	if o.currentVersion != "" && o.targetVersion == "" {
		return fmt.Errorf("--current-version only makes sense together with --target-version")
	}
	if o.targetVersion != "" {
		target, err := upgrade.ParseVersion(o.targetVersion)
		if err != nil {
			return fmt.Errorf("--target-version: %w", err)
		}
		plan := &upgrade.Plan{Target: target, Changes: changes}
		cur := o.currentVersion
		if cur == "" {
			cur = inv.ServerVersion
		}
		if cur != "" {
			v, err := upgrade.ParseVersion(cur)
			if err != nil {
				return fmt.Errorf("current version: %w", err)
			}
			plan.Current = &v
		}
		if plan.NoOp() {
			fmt.Fprintf(o.stderr, "warning: target version %s is not newer than the current version %s; no upgrade is simulated (set --current-version to override)\n",
				plan.Target, plan.Current)
		}
		ropts.Plan = plan
	}

	// Extract.
	rules.Prepare(inv, rs)
	refs := extract.Builtin(inv)
	for _, r := range rs {
		refs = append(refs, r.Extract(inv)...)
	}
	refs = o.scope(refs)

	// Resolve, suppress, report.
	findings := resolve.Resolve(inv, refs, ropts)
	set, err := o.loadIgnoreFile()
	if err != nil {
		return err
	}
	suppress.Apply(findings, set)
	o.printWarnings(inv)

	desc := map[string]string{}
	for _, c := range extract.BuiltinChecks {
		desc[c[0]] = c[1]
	}
	for _, r := range rs {
		desc[r.ID] = r.Description
	}
	ro := report.Options{ShowSuppressed: o.showSuppressed, ToolVersion: Version, Descriptions: desc}
	switch o.output {
	case "json":
		err = report.JSON(o.stdout, findings, ro)
	case "sarif":
		err = report.SARIF(o.stdout, findings, ro)
	default:
		err = report.Table(o.stdout, findings, ro)
	}
	if err != nil {
		return err
	}
	if n := len(inv.Unlisted); n > 0 {
		fmt.Fprintf(o.stderr, "warning: results are incomplete: %d resource kinds could not be read (see the warnings above); references to them are INFO, and objects of those kinds were not checked\n", n)
	}
	s := report.Summarise(findings)
	if s.Broken > 0 || (o.failOn == "risky" && s.Risky > 0) {
		return errFindings
	}
	return nil
}

// scope limits which objects are reported on.
//
// Live (and snapshot-only) runs honour -n. When manifests are checked
// against a snapshot, only the manifests are reported on: the snapshot is
// there to resolve against, not to be audited.
func (o *options) scope(refs []model.Reference) []model.Reference {
	manifests := len(o.files) > 0
	keep := func(r model.Reference) bool {
		switch {
		case manifests && o.snapshot != "":
			return r.Owner.Source != nil
		case !manifests && o.namespace != "":
			return r.Owner.Namespace == o.namespace
		}
		return true
	}
	out := refs[:0]
	for _, r := range refs {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

func (o *options) loadIgnoreFile() (*suppress.Set, error) {
	path := o.ignoreFile
	if path == "" {
		path = suppress.DefaultFile
		if _, err := os.Stat(path); err != nil {
			return nil, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only file
	set, err := suppress.Parse(f, path)
	if set != nil {
		for _, w := range set.Warnings {
			fmt.Fprintln(o.stderr, "warning:", w)
		}
	}
	return set, err
}
