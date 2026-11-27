// Package upgrade knows which labels Kubernetes removes or deprecates in
// which version, and decides which of them apply to an upgrade.
package upgrade

import (
	"fmt"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/mrthankyou/kubectl-dangling/data"
)

// Change is one entry of the label-change data file.
type Change struct {
	Key          string `json:"key"`
	Kind         string `json:"kind"`
	Action       string `json:"action"` // removed | deprecated
	RemovedIn    string `json:"removedIn,omitempty"`
	DeprecatedIn string `json:"deprecatedIn,omitempty"`
	Replacement  string `json:"replacement,omitempty"`
	Note         string `json:"note,omitempty"`
	// ExceptDistributions lists distributions that keep applying the label
	// (for example k3s), detected from the server version's build suffix.
	ExceptDistributions []string `json:"exceptDistributions,omitempty"`
}

// Distribution guesses the Kubernetes distribution from a server version
// such as "1.30.4+k3s1" or "v1.29.3+rke2r1". It returns "" when unknown.
func Distribution(serverVersion string) string {
	i := strings.Index(serverVersion, "+")
	if i < 0 {
		return ""
	}
	build := strings.ToLower(serverVersion[i+1:])
	for _, d := range []string{"rke2", "k3s"} {
		if strings.HasPrefix(build, d) {
			return d
		}
	}
	return ""
}

// ForDistribution drops the changes that do not apply to a distribution.
func ForDistribution(changes []Change, dist string) []Change {
	if dist == "" {
		return changes
	}
	var out []Change
	for _, c := range changes {
		skip := false
		for _, d := range c.ExceptDistributions {
			skip = skip || strings.EqualFold(d, dist)
		}
		if !skip {
			out = append(out, c)
		}
	}
	return out
}

type file struct {
	Changes []Change `json:"changes"`
}

// Parse reads and validates a label-change file.
func Parse(b []byte) ([]Change, error) {
	var f file
	if err := yaml.UnmarshalStrict(b, &f); err != nil {
		return nil, fmt.Errorf("label-change data: %w", err)
	}
	for i, c := range f.Changes {
		where := fmt.Sprintf("label-change data: entry %d (%s)", i+1, c.Key)
		if c.Key == "" {
			return nil, fmt.Errorf("label-change data: entry %d has no key", i+1)
		}
		if c.Kind == "" {
			f.Changes[i].Kind = "Node"
		}
		switch c.Action {
		case "removed":
			if _, err := ParseVersion(c.RemovedIn); err != nil {
				return nil, fmt.Errorf("%s: removedIn: %w", where, err)
			}
		case "deprecated":
			if _, err := ParseVersion(c.DeprecatedIn); err != nil {
				return nil, fmt.Errorf("%s: deprecatedIn: %w", where, err)
			}
		default:
			return nil, fmt.Errorf("%s: action must be \"removed\" or \"deprecated\", got %q", where, c.Action)
		}
	}
	return f.Changes, nil
}

// Default returns the embedded data.
func Default() []Change {
	c, err := Parse(data.LabelChanges)
	if err != nil {
		panic(err) // the embedded file is covered by tests
	}
	return c
}

// Version is a Kubernetes major.minor version.
type Version struct{ Major, Minor int }

// ParseVersion accepts "1.24", "v1.24", "1.24.3" and "v1.24.3+k3s1".
func ParseVersion(s string) (Version, error) {
	orig := s
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.SplitN(s, ".", 3)
	if len(parts) < 2 {
		return Version{}, fmt.Errorf("invalid Kubernetes version %q (want MAJOR.MINOR, for example 1.24)", orig)
	}
	major, err1 := strconv.Atoi(parts[0])
	minorDigits := parts[1]
	for i, c := range minorDigits {
		if c < '0' || c > '9' {
			minorDigits = minorDigits[:i]
			break
		}
	}
	minor, err2 := strconv.Atoi(minorDigits)
	if err1 != nil || err2 != nil || major < 0 {
		return Version{}, fmt.Errorf("invalid Kubernetes version %q (want MAJOR.MINOR, for example 1.24)", orig)
	}
	return Version{major, minor}, nil
}

// Less reports v < o, comparing numerically (1.9 < 1.24).
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	return v.Minor < o.Minor
}

func (v Version) String() string { return fmt.Sprintf("%d.%d", v.Major, v.Minor) }

// Plan is an upgrade to check: from Current (if known) to Target.
type Plan struct {
	Target  Version
	Current *Version
	Changes []Change
}

// Removed returns the labels of a kind that the upgrade takes away: those
// with Current < removedIn <= Target. When Current is unknown, everything
// removed up to Target counts.
func (p *Plan) Removed(kind string) map[string]Change {
	out := map[string]Change{}
	for _, c := range p.Changes {
		if c.Action != "removed" || c.Kind != kind {
			continue
		}
		v, _ := ParseVersion(c.RemovedIn)
		if p.Target.Less(v) {
			continue
		}
		if p.Current != nil && !p.Current.Less(v) {
			continue
		}
		out[c.Key] = c
	}
	return out
}

// Deprecated returns the labels of a kind that are deprecated at Target.
func (p *Plan) Deprecated(kind string) map[string]Change {
	out := map[string]Change{}
	for _, c := range p.Changes {
		if c.Action != "deprecated" || c.Kind != kind {
			continue
		}
		if v, _ := ParseVersion(c.DeprecatedIn); !p.Target.Less(v) {
			out[c.Key] = c
		}
	}
	return out
}

// NoOp reports whether the target is not newer than the current version.
func (p *Plan) NoOp() bool {
	return p.Current != nil && !p.Current.Less(p.Target)
}

// RemovedEver indexes every "removed" entry of a kind, for hints.
func RemovedEver(changes []Change, kind string) map[string]Change {
	out := map[string]Change{}
	for _, c := range changes {
		if c.Action == "removed" && c.Kind == kind {
			out[c.Key] = c
		}
	}
	return out
}
