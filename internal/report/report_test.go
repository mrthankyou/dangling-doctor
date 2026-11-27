package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/selector"
)

func sample() []model.Finding {
	svc := &model.Object{APIVersion: "v1", Kind: "Service", Namespace: "shop", Name: "web",
		Source: &model.SourcePos{File: "deploy/app.yaml", Line: 12}}
	peer := &model.Object{APIVersion: "crd.projectcalico.org/v1", Kind: "BGPPeer", Name: "rr", Source: &model.SourcePos{File: "<stdin>", Line: 3}}
	pod := &model.Object{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "p"}
	return []model.Finding{
		{Ref: model.Reference{Check: "service-selector", Owner: svc, FieldPath: "spec.selector", Target: model.PodGK,
			Selector: selector.FromMap(map[string]string{"app": "wbe"})},
			Check: "service-selector", Severity: model.Broken, Reason: "selector matches no pods in namespace shop"},
		{Ref: model.Reference{Check: "calico-bgppeer-node-selector", Owner: peer, FieldPath: "spec.nodeSelector", Target: model.NodeGK,
			Selector: selector.FromMap(map[string]string{"a": "<b>"})},
			Check: "upgrade-label-removed", Severity: model.Risky, Matches: 3, Reason: "deprecated & <odd>"},
		{Ref: model.Reference{Check: "secret-ref", Owner: pod, FieldPath: "spec.volumes[0].secret.secretName", Target: model.SecretGK, Name: "creds"},
			Check: "secret-ref", Severity: model.Info, Reason: "not checked"},
		{Ref: model.Reference{Check: "pvc-ref", Owner: pod, FieldPath: "spec.volumes[1]", Target: model.PVCGK, Name: "data"},
			Check: "pvc-ref", Severity: model.Broken, Reason: "missing", Suppressed: true},
	}
}

func TestSummarise(t *testing.T) {
	if got := Summarise(sample()); got != (Summary{Broken: 1, Risky: 1, Info: 1, Suppressed: 1}) {
		t.Errorf("Summarise = %+v", got)
	}
}

func TestTable(t *testing.T) {
	var b bytes.Buffer
	if err := Table(&b, sample(), Options{}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"SEVERITY", "KIND/NAMESPACE/NAME", "FIELD PATH", "REFERENCE", "REASON",
		"Service/shop/web", "Pod: app=wbe", "[service-selector]", "BGPPeer/rr", "Secret/creds",
		"1 broken, 1 risky, 1 info. 1 suppressed.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "PersistentVolumeClaim/data") {
		t.Error("suppressed findings must be hidden by default")
	}
	b.Reset()
	_ = Table(&b, sample(), Options{ShowSuppressed: true})
	if !strings.Contains(b.String(), "BROKEN (suppressed)") {
		t.Errorf("--show-suppressed should mark the finding:\n%s", b.String())
	}
	b.Reset()
	_ = Table(&b, nil, Options{})
	if b.String() != "No dangling references found.\n" {
		t.Errorf("clean output = %q", b.String())
	}
}

func TestJSON(t *testing.T) {
	var b bytes.Buffer
	if err := JSON(&b, sample(), Options{}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Summary  Summary
		Findings []map[string]interface{}
	}
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, b.String())
	}
	if got.Summary.Broken != 1 || len(got.Findings) != 3 {
		t.Fatalf("summary %+v, %d findings", got.Summary, len(got.Findings))
	}
	f := got.Findings[0]
	want := map[string]interface{}{"severity": "BROKEN", "check": "service-selector", "kind": "Service", "namespace": "shop",
		"name": "web", "fieldPath": "spec.selector", "reference": "Pod: app=wbe", "file": "deploy/app.yaml", "line": 12.0}
	for k, v := range want {
		if f[k] != v {
			t.Errorf("finding[%q] = %v, want %v", k, f[k], v)
		}
	}
	if _, has := got.Findings[1]["namespace"]; has {
		t.Error("cluster-scoped objects should have no namespace field")
	}
	if !strings.Contains(b.String(), "deprecated & <odd>") {
		t.Error("JSON should not HTML-escape text")
	}
	b.Reset()
	_ = JSON(&b, nil, Options{})
	if !strings.Contains(b.String(), `"findings": []`) {
		t.Errorf("an empty report must have an empty list, not null: %s", b.String())
	}
}

func TestSARIF(t *testing.T) {
	var b bytes.Buffer
	opts := Options{ShowSuppressed: true, ToolVersion: "1.2.3", Descriptions: map[string]string{"service-selector": "Service selector matches no pod"}}
	if err := SARIF(&b, sample(), opts); err != nil {
		t.Fatal(err)
	}
	var log struct {
		Version string
		Runs    []struct {
			Tool struct {
				Driver struct {
					Name    string
					Version string
					Rules   []struct {
						ID               string
						ShortDescription struct{ Text string }
					}
				}
			}
			Results []struct {
				RuleID    string
				Level     string
				Message   struct{ Text string }
				Locations []struct {
					PhysicalLocation *struct {
						ArtifactLocation struct{ URI string }
						Region           *struct{ StartLine int }
					}
					LogicalLocations []struct{ FullyQualifiedName string }
				}
				Suppressions []struct{ Kind string }
			}
		}
	}
	if err := json.Unmarshal(b.Bytes(), &log); err != nil {
		t.Fatalf("invalid SARIF JSON: %v", err)
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 {
		t.Fatalf("version %q, %d runs", log.Version, len(log.Runs))
	}
	run := log.Runs[0]
	if run.Tool.Driver.Name != "kubectl-dangling" || run.Tool.Driver.Version != "1.2.3" {
		t.Errorf("driver = %+v", run.Tool.Driver)
	}
	var ruleIDs []string
	for _, r := range run.Tool.Driver.Rules {
		ruleIDs = append(ruleIDs, r.ID)
		if r.ID == "service-selector" && r.ShortDescription.Text != "Service selector matches no pod" {
			t.Errorf("rule description = %q", r.ShortDescription.Text)
		}
	}
	if strings.Join(ruleIDs, ",") != "pvc-ref,secret-ref,service-selector,upgrade-label-removed" {
		t.Errorf("rules = %v (want one per check id, sorted)", ruleIDs)
	}
	if len(run.Results) != 4 {
		t.Fatalf("results = %d", len(run.Results))
	}
	levels := []string{run.Results[0].Level, run.Results[1].Level, run.Results[2].Level}
	if strings.Join(levels, ",") != "error,warning,note" {
		t.Errorf("levels = %v", levels)
	}
	loc := run.Results[0].Locations[0]
	if loc.PhysicalLocation == nil || loc.PhysicalLocation.ArtifactLocation.URI != "deploy/app.yaml" || loc.PhysicalLocation.Region.StartLine != 12 {
		t.Errorf("physical location = %+v", loc.PhysicalLocation)
	}
	if loc.LogicalLocations[0].FullyQualifiedName != "Service/shop/web" {
		t.Errorf("logical location = %+v", loc.LogicalLocations)
	}
	if run.Results[1].Locations[0].PhysicalLocation != nil {
		t.Error("stdin has no file to point to")
	}
	if run.Results[2].Locations[0].PhysicalLocation != nil {
		t.Error("live objects have no file to point to")
	}
	if len(run.Results[3].Suppressions) != 1 {
		t.Error("suppressed findings must carry a SARIF suppression")
	}
	if !strings.Contains(run.Results[1].Message.Text, "<b>") {
		t.Error("SARIF should not HTML-escape text")
	}
}

func TestDisplay(t *testing.T) {
	r := model.Reference{Target: schema.GroupKind{Kind: "Service"}, Name: "web"}
	if r.Display() != "Service/web" {
		t.Errorf("Display = %q", r.Display())
	}
}

func TestRegressionSARIFAbsolutePathsAreFileURIs(t *testing.T) {
	if got := fileURI("deploy/app.yaml"); got != "deploy/app.yaml" {
		t.Errorf("relative: %q", got)
	}
	if got := fileURI("my charts/app.yaml"); got != "my%20charts/app.yaml" {
		t.Errorf("relative path with a space: %q", got)
	}
	if got := fileURI("/work/my repo/app.yaml"); got != "file:///work/my%20repo/app.yaml" {
		t.Errorf("absolute: %q", got)
	}
}
