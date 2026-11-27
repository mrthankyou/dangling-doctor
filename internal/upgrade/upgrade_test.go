package upgrade

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	good := map[string]Version{
		"1.24": {1, 24}, "v1.24": {1, 24}, "1.24.3": {1, 24}, "v1.24.3+k3s1": {1, 24},
		"1.9": {1, 9}, "1.31+": {1, 31}, "1.27-gke.100": {1, 27}, "2.0": {2, 0},
	}
	good["\t1.9 \n"] = Version{1, 9} // surrounding whitespace is ignored
	for in, want := range good {
		got, err := ParseVersion(in)
		if err != nil || got != want {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1", "v1", "one.two", "1.x", "latest", "1.", ".24"} {
		if v, err := ParseVersion(in); err == nil {
			t.Errorf("ParseVersion(%q) = %v, want an error", in, v)
		}
	}
}

func TestVersionLessIsNumeric(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"1.9", "1.24", true}, // a string comparison would get this wrong
		{"1.24", "1.9", false},
		{"1.23", "1.24", true},
		{"1.24", "1.24", false},
		{"1.99", "2.0", true},
		{"2.0", "1.99", false},
	}
	for _, tt := range tests {
		a, _ := ParseVersion(tt.a)
		b, _ := ParseVersion(tt.b)
		if got := a.Less(b); got != tt.want {
			t.Errorf("%s < %s = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
	if (Version{1, 24}).String() != "1.24" {
		t.Error("String()")
	}
}

func keys(m map[string]Change) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestPlanRemoved(t *testing.T) {
	changes := []Change{
		{Key: "old-a", Kind: "Node", Action: "removed", RemovedIn: "1.20"},
		{Key: "old-b", Kind: "Node", Action: "removed", RemovedIn: "1.24"},
		{Key: "old-c", Kind: "Node", Action: "removed", RemovedIn: "1.30"},
		{Key: "old-ns", Kind: "Namespace", Action: "removed", RemovedIn: "1.24"},
		{Key: "dep", Kind: "Node", Action: "deprecated", DeprecatedIn: "1.14"},
	}
	v := func(s string) *Version { x, _ := ParseVersion(s); return &x }
	tests := []struct {
		name            string
		current, target string
		want            []string
	}{
		{"unknown current: everything up to target", "", "1.24", []string{"old-a", "old-b"}},
		{"range is (current, target]", "1.23", "1.24", []string{"old-b"}},
		{"target bound is inclusive", "1.20", "1.24", []string{"old-b"}},
		{"current bound is exclusive", "1.24", "1.30", []string{"old-c"}},
		{"several minors at once", "1.19", "1.30", []string{"old-a", "old-b", "old-c"}},
		{"nothing in range", "1.25", "1.29", nil},
		{"downgrade", "1.30", "1.24", nil},
		{"same version", "1.24", "1.24", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Plan{Target: *v(tt.target), Changes: changes}
			if tt.current != "" {
				p.Current = v(tt.current)
			}
			if got := keys(p.Removed("Node")); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Removed = %v, want %v", got, tt.want)
			}
		})
	}
	p := &Plan{Target: *v("1.24"), Changes: changes}
	if got := keys(p.Removed("Namespace")); !reflect.DeepEqual(got, []string{"old-ns"}) {
		t.Errorf("Removed is per kind, got %v", got)
	}
	if got := keys(RemovedEver(changes, "Node")); !reflect.DeepEqual(got, []string{"old-a", "old-b", "old-c"}) {
		t.Errorf("RemovedEver = %v", got)
	}
}

func TestPlanDeprecatedAndNoOp(t *testing.T) {
	changes := []Change{
		{Key: "dep-early", Kind: "Node", Action: "deprecated", DeprecatedIn: "1.14"},
		{Key: "dep-late", Kind: "Node", Action: "deprecated", DeprecatedIn: "1.40"},
		{Key: "gone", Kind: "Node", Action: "removed", RemovedIn: "1.10"},
	}
	cur := Version{1, 30}
	p := &Plan{Target: Version{1, 31}, Current: &cur, Changes: changes}
	// Deprecation has no lower bound: a label deprecated long ago is still deprecated.
	if got := keys(p.Deprecated("Node")); !reflect.DeepEqual(got, []string{"dep-early"}) {
		t.Errorf("Deprecated = %v", got)
	}
	if p.NoOp() {
		t.Error("1.30 → 1.31 is a real upgrade")
	}
	for _, target := range []Version{{1, 30}, {1, 24}} {
		if !(&Plan{Target: target, Current: &cur}).NoOp() {
			t.Errorf("1.30 → %s must be a no-op", target)
		}
	}
	if (&Plan{Target: Version{1, 24}}).NoOp() {
		t.Error("an unknown current version is never a no-op")
	}
}

func TestDefaultData(t *testing.T) {
	changes := Default()
	byKey := map[string]Change{}
	for _, c := range changes {
		if _, dup := byKey[c.Key]; dup {
			t.Errorf("duplicate entry for %s", c.Key)
		}
		byKey[c.Key] = c
	}
	// The entry behind the Reddit Pi Day outage must be there and exact.
	m, ok := byKey["node-role.kubernetes.io/master"]
	if !ok {
		t.Fatal("node-role.kubernetes.io/master is missing from the embedded data")
	}
	if m.Action != "removed" || m.RemovedIn != "1.24" || m.Replacement != "node-role.kubernetes.io/control-plane" || m.Kind != "Node" {
		t.Errorf("master label entry = %+v", m)
	}
	for _, k := range []string{"beta.kubernetes.io/os", "beta.kubernetes.io/arch", "beta.kubernetes.io/instance-type",
		"failure-domain.beta.kubernetes.io/zone", "failure-domain.beta.kubernetes.io/region"} {
		c, ok := byKey[k]
		if !ok || c.Action != "deprecated" || c.Replacement == "" {
			t.Errorf("%s: want a deprecated entry with a replacement, got %+v (present=%v)", k, c, ok)
		}
	}
	// The Reddit upgrade: 1.23 → 1.24 removes the master label.
	cur := Version{1, 23}
	p := &Plan{Target: Version{1, 24}, Current: &cur, Changes: changes}
	if _, ok := p.Removed("Node")["node-role.kubernetes.io/master"]; !ok {
		t.Error("a 1.23 → 1.24 plan must remove node-role.kubernetes.io/master")
	}
}

func TestParseValidation(t *testing.T) {
	bad := map[string]string{
		"no key":             "changes:\n- {kind: Node, action: removed, removedIn: '1.24'}",
		"bad action":         "changes:\n- {key: a, action: renamed, removedIn: '1.24'}",
		"removed no version": "changes:\n- {key: a, action: removed}",
		"deprecated bad ver": "changes:\n- {key: a, action: deprecated, deprecatedIn: soon}",
		"unknown field":      "changes:\n- {key: a, action: removed, removedIn: '1.24', oops: 1}",
		"not yaml":           "changes: [",
	}
	for name, in := range bad {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: expected an error", name)
		} else if !strings.Contains(err.Error(), "label-change data") {
			t.Errorf("%s: error should name its source: %v", name, err)
		}
	}
	cs, err := Parse([]byte("changes:\n- {key: a, action: removed, removedIn: '1.24'}"))
	if err != nil || len(cs) != 1 || cs[0].Kind != "Node" {
		t.Errorf("kind should default to Node: %+v, %v", cs, err)
	}
}

func TestRegressionDistributionExceptions(t *testing.T) {
	for v, want := range map[string]string{"1.30.4+k3s1": "k3s", "v1.29.3+rke2r1": "rke2", "1.30.4": "", "1.30.4-eks-1": ""} {
		if got := Distribution(v); got != want {
			t.Errorf("Distribution(%q) = %q, want %q", v, got, want)
		}
	}
	all := Default()
	k3s := ForDistribution(all, "k3s")
	if len(k3s) != len(all)-1 {
		t.Errorf("k3s should drop exactly the master-label removal: %d of %d kept", len(k3s), len(all))
	}
	for _, c := range k3s {
		if c.Key == "node-role.kubernetes.io/master" {
			t.Error("k3s keeps the master label")
		}
	}
	if len(ForDistribution(all, "")) != len(all) {
		t.Error("unknown distribution must keep every change")
	}
}
