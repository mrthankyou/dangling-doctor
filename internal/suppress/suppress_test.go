package suppress

import (
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

func TestGlob(t *testing.T) {
	tests := []struct {
		pattern, s string
		want       bool
	}{
		{"*", "", true},
		{"*", "anything", true},
		{"web", "web", true},
		{"web", "web2", false},
		{"web-*", "web-1", true},
		{"web-*", "api-1", false},
		{"*-canary", "web-canary", true},
		{"w?b", "web", true},
		{"w?b", "wb", false},
		{"spec.volumes[2].secret.secretName", "spec.volumes[2].secret.secretName", true},
		{"spec.volumes[2]*", "spec.volumes[3].secret", false},
		{"spec.*.nodeSelector", "spec.template.spec.nodeSelector", true},
		{"", "", true},
		{"", "x", false},
		{"a*b*c", "aXXbYYc", true},
		{"a*b*c", "aXXbYY", false},
	}
	for _, tt := range tests {
		if got := Glob(tt.pattern, tt.s); got != tt.want {
			t.Errorf("Glob(%q, %q) = %v, want %v", tt.pattern, tt.s, got, tt.want)
		}
	}
}

func finding(kind, ns, name, check, field string, ann map[string]string) model.Finding {
	o := &model.Object{Kind: kind, Namespace: ns, Name: name, Annotations: ann}
	return model.Finding{Ref: model.Reference{Check: check, Owner: o, FieldPath: field}, Check: check, Severity: model.Broken}
}

func TestParse(t *testing.T) {
	in := `
# known issues
secret-ref Deployment/shop/web            # inline comment
* Service/*/legacy-*
node-selector DaemonSet/kube-system/agent spec.template.spec.nodeSelector
calico-bgppeer-node-selector BGPPeer/rr
`
	s, err := Parse(strings.NewReader(in), ".dangling-ignore")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rules) != 4 {
		t.Fatalf("rules = %d, want 4", len(s.Rules))
	}
	r := s.Rules[3]
	if r.Kind != "BGPPeer" || r.Namespace != "" || r.Name != "rr" || r.Field != "*" || r.Line != 6 {
		t.Errorf("cluster-scoped form parsed as %+v", r)
	}
	for _, bad := range []string{"secret-ref", "a b c d", "secret-ref Deployment", "secret-ref a/b/c/d"} {
		if _, err := Parse(strings.NewReader(bad), "f"); err == nil || !strings.Contains(err.Error(), "f:1") {
			t.Errorf("Parse(%q): want an error naming f:1, got %v", bad, err)
		}
	}
}

func TestApply(t *testing.T) {
	set, err := Parse(strings.NewReader(`
secret-ref Deployment/shop/web
* Service/*/legacy-*
node-selector DaemonSet/kube-system/agent spec.template.spec.nodeSelector
calico-bgppeer-node-selector BGPPeer/rr
`), "f")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		f    model.Finding
		want bool
	}{
		{"exact match", finding("Deployment", "shop", "web", "secret-ref", "x", nil), true},
		{"kind is case-insensitive", finding("deployment", "shop", "web", "secret-ref", "x", nil), true},
		{"other check", finding("Deployment", "shop", "web", "configmap-ref", "x", nil), false},
		{"other namespace", finding("Deployment", "prod", "web", "secret-ref", "x", nil), false},
		{"wildcard check and namespace, glob name", finding("Service", "any", "legacy-api", "service-selector", "spec.selector", nil), true},
		{"glob miss", finding("Service", "any", "api", "service-selector", "spec.selector", nil), false},
		{"field path matches", finding("DaemonSet", "kube-system", "agent", "node-selector", "spec.template.spec.nodeSelector", nil), true},
		{"field path differs", finding("DaemonSet", "kube-system", "agent", "node-selector", "spec.template.spec.affinity", nil), false},
		{"cluster-scoped", finding("BGPPeer", "", "rr", "calico-bgppeer-node-selector", "spec.nodeSelector", nil), true},
		{"annotation with one id", finding("Pod", "a", "p", "secret-ref", "x", map[string]string{Annotation: "secret-ref"}), true},
		{"annotation with a list", finding("Pod", "a", "p", "pvc-ref", "x", map[string]string{Annotation: "secret-ref, pvc-ref"}), true},
		{"annotation star", finding("Pod", "a", "p", "pvc-ref", "x", map[string]string{Annotation: "*"}), true},
		{"annotation for another check", finding("Pod", "a", "p", "pvc-ref", "x", map[string]string{Annotation: "secret-ref"}), false},
		{"empty annotation", finding("Pod", "a", "p", "pvc-ref", "x", map[string]string{Annotation: ""}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := []model.Finding{tt.f}
			n := Apply(fs, set)
			if fs[0].Suppressed != tt.want || (n == 1) != tt.want {
				t.Errorf("suppressed = %v (count %d), want %v", fs[0].Suppressed, n, tt.want)
			}
		})
	}

	// Upgrade findings can be silenced by the id of the underlying check too.
	f := finding("Deployment", "kube-system", "rr", "node-selector", "x", map[string]string{Annotation: "node-selector"})
	f.Check = "upgrade-label-removed"
	fs := []model.Finding{f}
	if Apply(fs, nil) != 1 {
		t.Error("annotation naming the underlying check should suppress an upgrade finding")
	}
	if fs := []model.Finding{finding("Pod", "a", "p", "pvc-ref", "x", nil)}; Apply(fs, nil) != 0 {
		t.Error("nil set suppresses nothing")
	}
}

func TestRegressionSuppressionEdgeCases(t *testing.T) {
	set, err := Parse(strings.NewReader("secret-ref Deployment/shop\ncalico-bgppeer-filter BGPPeer/rr spec.filters[*]\n"), "f")
	if err != nil {
		t.Fatal(err)
	}
	dep := &model.Object{Kind: "Deployment", Namespace: "prod", Name: "shop"}
	peer := &model.Object{Kind: "BGPPeer", Name: "rr"}
	fs := []model.Finding{
		{Check: "secret-ref", Ref: model.Reference{Check: "secret-ref", Owner: dep, FieldPath: "spec"}},
		{Check: "calico-bgppeer-filter", Ref: model.Reference{Check: "calico-bgppeer-filter", Owner: peer, FieldPath: "spec.filters[*]#2"}},
	}
	Apply(fs, set)
	if fs[0].Suppressed {
		t.Error("<Kind>/<name> is for cluster-scoped objects; it must not match a namespaced Deployment")
	}
	if !fs[1].Suppressed {
		t.Error("a field glob must still match once a #N suffix appears")
	}
}

func TestRegressionHashInFieldPath(t *testing.T) {
	set, err := Parse(strings.NewReader("# header\nx BGPPeer/rr spec.filters[*]#2   # only the second\nsecret-ref Deployment/shop\n"), "f")
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Rules) != 2 || set.Rules[0].Field != "spec.filters[*]#2" {
		t.Fatalf("rules %+v", set.Rules)
	}
	if len(set.Warnings) != 1 || !strings.Contains(set.Warnings[0], "Deployment/*/shop") {
		t.Errorf("want a warning for a namespaced kind in the two-part form, got %v", set.Warnings)
	}
	peer := &model.Object{Kind: "BGPPeer", Name: "rr"}
	fs := []model.Finding{
		{Check: "x", Ref: model.Reference{Owner: peer, FieldPath: "spec.filters[*]#1"}},
		{Check: "x", Ref: model.Reference{Owner: peer, FieldPath: "spec.filters[*]#2"}},
	}
	Apply(fs, set)
	if fs[0].Suppressed || !fs[1].Suppressed {
		t.Errorf("only #2 must be suppressed: %v %v", fs[0].Suppressed, fs[1].Suppressed)
	}
	if fieldMatches("spec.x", `spec.x#abc`) {
		t.Error("a # not followed by a number is not a match suffix")
	}
}
