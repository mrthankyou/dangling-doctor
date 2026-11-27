// Package report renders findings as a table, JSON or SARIF.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Options controls rendering.
type Options struct {
	ShowSuppressed bool
	ToolVersion    string
	// Descriptions maps check ids to a one-line description (SARIF rules).
	Descriptions map[string]string
}

// Summary counts findings that are not suppressed, plus the suppressed ones.
type Summary struct {
	Broken     int `json:"broken"`
	Risky      int `json:"risky"`
	Info       int `json:"info"`
	Suppressed int `json:"suppressed"`
}

// Summarise counts findings.
func Summarise(fs []model.Finding) Summary {
	var s Summary
	for _, f := range fs {
		switch {
		case f.Suppressed:
			s.Suppressed++
		case f.Severity == model.Broken:
			s.Broken++
		case f.Severity == model.Risky:
			s.Risky++
		default:
			s.Info++
		}
	}
	return s
}

func visible(fs []model.Finding, o Options) []model.Finding {
	var out []model.Finding
	for _, f := range fs {
		if !f.Suppressed || o.ShowSuppressed {
			out = append(out, f)
		}
	}
	return out
}

// cell collapses whitespace runs (a multi-line Calico selector, a tab in a
// value) to one space, so every finding stays on one table row.
func cell(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Table writes the human-readable report.
func Table(w io.Writer, fs []model.Finding, o Options) error {
	vis := visible(fs, o)
	s := Summarise(fs)
	if len(vis) > 0 {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "SEVERITY\tKIND/NAMESPACE/NAME\tFIELD PATH\tREFERENCE\tREASON")
		for _, f := range vis {
			sev := string(f.Severity)
			if f.Suppressed {
				sev += " (suppressed)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s [%s]\n", sev, cell(f.Ref.Owner.ID()), cell(f.Ref.FieldPath), cell(f.Ref.Display()), cell(f.Reason), f.Check)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		fmt.Fprintln(w)
	}
	if s.Broken+s.Risky+s.Info == 0 {
		fmt.Fprint(w, "No dangling references found.")
	} else {
		fmt.Fprintf(w, "%d broken, %d risky, %d info.", s.Broken, s.Risky, s.Info)
	}
	if s.Suppressed > 0 {
		fmt.Fprintf(w, " %d suppressed.", s.Suppressed)
	}
	_, err := fmt.Fprintln(w)
	return err
}

type jsonFinding struct {
	Severity   string `json:"severity"`
	Check      string `json:"check"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	FieldPath  string `json:"fieldPath"`
	Reference  string `json:"reference"`
	Reason     string `json:"reason"`
	Matches    int    `json:"matches"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Suppressed bool   `json:"suppressed,omitempty"`
}

// JSON writes the machine-readable report.
func JSON(w io.Writer, fs []model.Finding, o Options) error {
	out := struct {
		Summary  Summary       `json:"summary"`
		Findings []jsonFinding `json:"findings"`
	}{Summary: Summarise(fs), Findings: []jsonFinding{}}
	for _, f := range visible(fs, o) {
		jf := jsonFinding{
			Severity: string(f.Severity), Check: f.Check,
			APIVersion: f.Ref.Owner.APIVersion, Kind: f.Ref.Owner.Kind, Namespace: f.Ref.Owner.Namespace, Name: f.Ref.Owner.Name,
			FieldPath: f.Ref.FieldPath, Reference: f.Ref.Display(), Reason: f.Reason, Matches: f.Matches, Suppressed: f.Suppressed,
		}
		if s := f.Ref.Owner.Source; s != nil {
			jf.File, jf.Line = s.File, s.Line
		}
		out.Findings = append(out.Findings, jf)
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// ---- SARIF 2.1.0 ----

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}
type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}
type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}
type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Version        string      `json:"version,omitempty"`
	Rules          []sarifRule `json:"rules"`
}
type sarifRule struct {
	ID               string    `json:"id"`
	ShortDescription sarifText `json:"shortDescription"`
}
type sarifText struct {
	Text string `json:"text"`
}
type sarifResult struct {
	RuleID       string             `json:"ruleId"`
	Level        string             `json:"level"`
	Message      sarifText          `json:"message"`
	Locations    []sarifLocation    `json:"locations"`
	Suppressions []sarifSuppression `json:"suppressions,omitempty"`
}
type sarifLocation struct {
	PhysicalLocation *sarifPhysical `json:"physicalLocation,omitempty"`
	LogicalLocations []sarifLogical `json:"logicalLocations"`
}
type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           *sarifRegion  `json:"region,omitempty"`
}
type sarifArtifact struct {
	URI string `json:"uri"`
}
type sarifRegion struct {
	StartLine int `json:"startLine"`
}
type sarifLogical struct {
	FullyQualifiedName string `json:"fullyQualifiedName"`
	Kind               string `json:"kind"`
}
type sarifSuppression struct {
	Kind string `json:"kind"`
}

// SARIF writes a SARIF 2.1.0 log, the format GitHub code scanning reads.
//
// Suppressed findings are always included, with a suppressions entry, so
// code scanning shows them as dismissed instead of fixed.
func SARIF(w io.Writer, fs []model.Finding, o Options) error {
	o.ShowSuppressed = true
	vis := visible(fs, o)
	ids := map[string]bool{}
	for _, f := range vis {
		ids[f.Check] = true
	}
	var sorted []string
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	rules := []sarifRule{}
	for _, id := range sorted {
		d := o.Descriptions[id]
		if d == "" {
			d = id
		}
		rules = append(rules, sarifRule{ID: id, ShortDescription: sarifText{d}})
	}

	results := []sarifResult{}
	for _, f := range vis {
		level := "note"
		switch f.Severity {
		case model.Broken:
			level = "error"
		case model.Risky:
			level = "warning"
		}
		loc := sarifLocation{LogicalLocations: []sarifLogical{{FullyQualifiedName: f.Ref.Owner.ID(), Kind: "resource"}}}
		if s := f.Ref.Owner.Source; s != nil && s.File != "" && !strings.HasPrefix(s.File, "<") {
			loc.PhysicalLocation = &sarifPhysical{ArtifactLocation: sarifArtifact{URI: fileURI(s.File)}}
			if s.Line > 0 {
				loc.PhysicalLocation.Region = &sarifRegion{StartLine: s.Line}
			}
		}
		res := sarifResult{
			RuleID: f.Check, Level: level,
			Message:   sarifText{fmt.Sprintf("%s %s: %s → %s", f.Ref.Owner.ID(), f.Ref.FieldPath, f.Ref.Display(), f.Reason)},
			Locations: []sarifLocation{loc},
		}
		if f.Suppressed {
			kind := "external" // the ignore file
			if f.InSource {
				kind = "inSource" // the object's own annotation
			}
			res.Suppressions = []sarifSuppression{{Kind: kind}}
		}
		results = append(results, res)
	}
	log := sarifLog{
		Schema:  "https://json.schemastore.org/sarif-2.1.0.json",
		Version: "2.1.0",
		Runs: []sarifRun{{
			Tool: sarifTool{Driver: sarifDriver{
				Name: "kubectl-dangling", InformationURI: "https://github.com/mrthankyou/kubectl-dangling",
				Version: o.ToolVersion, Rules: rules,
			}},
			Results: results,
		}},
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(log)
}

// fileURI turns a path into a SARIF artifact URI: relative paths stay
// relative (GitHub resolves them against the repository root), absolute
// paths become file:// URIs.
func fileURI(path string) string {
	if !filepath.IsAbs(path) {
		return (&url.URL{Path: filepath.ToSlash(path)}).String()
	}
	return absFileURI(filepath.ToSlash(path))
}

// absFileURI builds a file URI from an absolute slash path. A Windows path
// (C:/x) needs a leading slash, or the drive would read as the host.
func absFileURI(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
