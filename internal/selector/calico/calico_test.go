package calico

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseAndMatch(t *testing.T) {
	master := map[string]string{"node-role.kubernetes.io/master": "", "kubernetes.io/os": "linux", "zone": "eu-west-1a"}
	worker := map[string]string{"role": "worker", "kubernetes.io/os": "linux", "zone": "us-east-1b", "env": "prod"}
	empty := map[string]string{}

	tests := []struct {
		name   string
		expr   string
		labels map[string]string
		want   bool
	}{
		{"all", "all()", empty, true},
		{"global", "global()", worker, true},
		{"empty expression matches everything", "", worker, true},
		{"whitespace only", "   ", empty, true},

		{"has present", "has(node-role.kubernetes.io/master)", master, true},
		{"has absent", "has(node-role.kubernetes.io/master)", worker, false},
		{"not has", "!has(node-role.kubernetes.io/master)", worker, true},
		{"not has, present", "!has(node-role.kubernetes.io/master)", master, false},
		{"has with spaces", "has( role )", worker, true},

		{"eq single quotes", "role == 'worker'", worker, true},
		{"eq double quotes", `role == "worker"`, worker, true},
		{"eq no spaces", "role=='worker'", worker, true},
		{"eq wrong value", "role == 'master'", worker, false},
		{"eq absent label", "role == 'worker'", master, false},
		{"eq empty string value", "node-role.kubernetes.io/master == ''", master, true},

		{"ne different value", "role != 'master'", worker, true},
		{"ne same value", "role != 'worker'", worker, false},
		{"ne absent label matches", "role != 'worker'", master, true},

		{"in", "env in {'prod', 'staging'}", worker, true},
		{"in miss", "env in {'dev'}", worker, false},
		{"in absent", "env in {'prod'}", master, false},
		{"in mixed quotes", `env in {"prod", 'dev'}`, worker, true},
		{"in empty set", "env in {}", worker, false},
		{"not in", "env not in {'dev'}", worker, true},
		{"not in hit", "env not in {'prod'}", worker, false},
		{"not in absent matches", "env not in {'prod'}", master, true},

		{"contains", "zone contains 'west'", master, true},
		{"contains miss", "zone contains 'west'", worker, false},
		{"contains absent", "zone contains 'west'", empty, false},
		{"starts with", "zone starts with 'eu-'", master, true},
		{"starts with miss", "zone starts with 'eu-'", worker, false},
		{"ends with", "zone ends with '1b'", worker, true},
		{"ends with miss", "zone ends with '1b'", master, false},

		{"and", "role == 'worker' && env == 'prod'", worker, true},
		{"and one false", "role == 'worker' && env == 'dev'", worker, false},
		{"or", "role == 'master' || env == 'prod'", worker, true},
		{"or both false", "role == 'master' || env == 'dev'", worker, false},

		// && binds tighter than ||: a || (b && c)
		{"precedence and over or (true)", "role == 'worker' || role == 'x' && env == 'y'", worker, true},
		// (a || b) && c would be true here; a || (b && c) is false.
		{"precedence and over or (false)", "env == 'dev' || role == 'worker' && zone == 'nowhere'", worker, false},
		{"parens override", "(env == 'dev' || role == 'worker') && zone == 'us-east-1b'", worker, true},
		// ! binds tighter than &&: (!a) && b
		{"not binds tighter than and", "!has(missing) && role == 'worker'", worker, true},
		{"not over group", "!(role == 'worker' && env == 'prod')", worker, false},
		{"double not", "!!has(role)", worker, true},
		{"nested parens", "((has(role)))", worker, true},
		{"not on comparison", "!role == 'worker'", worker, false},

		{"label with dots slashes dashes underscores", "a.b/c-d_e == 'v'", map[string]string{"a.b/c-d_e": "v"}, true},
		{"value with spaces and symbols", "k == 'a b && c'", map[string]string{"k": "a b && c"}, true},
		{"newlines and tabs", "has(role)\n\t&& has(env)", worker, true},
		{"label named like keyword", "in == 'x'", map[string]string{"in": "x"}, true},
		{"real world route reflector", "has(node-role.kubernetes.io/master) || route-reflector == 'true'", master, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := Parse(tt.expr)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tt.expr, err)
			}
			if got := m.Matches(tt.labels); got != tt.want {
				t.Errorf("Parse(%q).Matches(%v) = %v, want %v", tt.expr, tt.labels, got, tt.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		expr    string
		wantErr string
	}{
		{"role = 'worker'", `expected "=="`},
		{"role == worker", "expected a quoted string"},
		{"role == 'worker", "unterminated string"},
		{"has(role", `expected ")"`},
		{"has()", "expected a label name"},
		{"has('role')", "expected a label name"},
		{"(role == 'a'", `expected ")"`},
		{"role == 'a')", "unexpected"},
		{"role == 'a' &&", "unexpected end of selector"},
		{"role == 'a' & env == 'b'", `expected "&&"`},
		{"role == 'a' | env == 'b'", `expected "||"`},
		{"|| role == 'a'", "unexpected"},
		{"role", "expected an operator"},
		{"role in 'a'", `expected "{"`},
		{"role in {'a' 'b'}", `expected "," or "}"`},
		{"role in {'a',}", "expected a quoted string"},
		{"role not 'a'", `expected "in"`},
		{"role starts 'a'", `expected "with"`},
		{"role ends with", "expected a quoted string"},
		{"unknown(role)", "unknown function"},
		{"role == 'a' env == 'b'", "unexpected"},
		{"role @ 'a'", "unexpected character"},
		{"'a' == role", "unexpected string"},
		{"!", "unexpected end of selector"},
		{"all(", `expected ")"`},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			m, err := Parse(tt.expr)
			if err == nil {
				t.Fatalf("Parse(%q) = %v, want an error containing %q", tt.expr, m, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Parse(%q) error = %q, want it to contain %q", tt.expr, err, tt.wantErr)
			}
		})
	}
}

func TestRequiredKeys(t *testing.T) {
	tests := []struct {
		expr string
		want []string
	}{
		{"all()", nil},
		{"has(a)", []string{"a"}},
		{"!has(a)", nil},
		{"a == 'x'", []string{"a"}},
		{"a != 'x'", nil},
		{"a in {'x'}", []string{"a"}},
		{"a not in {'x'}", nil},
		{"a contains 'x'", []string{"a"}},
		{"has(a) && has(b)", []string{"a", "b"}},
		{"has(b) && has(a) && has(a)", []string{"a", "b"}},
		{"has(a) || has(b)", nil},
		{"has(a) || a == 'x'", []string{"a"}},
		{"has(a) && (has(b) || has(c))", []string{"a"}},
		{"(has(a) && has(b)) || (has(a) && has(c))", []string{"a"}},
		{"!(has(a) && has(b))", nil},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			m, err := Parse(tt.expr)
			if err != nil {
				t.Fatal(err)
			}
			if got := m.RequiredKeys(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("RequiredKeys(%q) = %v, want %v", tt.expr, got, tt.want)
			}
		})
	}
}

func TestRequiredPairsEmptyAndString(t *testing.T) {
	m, _ := Parse("a == 'x' && b in {'y'} && has(c)")
	pairs := m.RequiredPairs()
	if len(pairs) != 2 || pairs[0] != [2]string{"a", "x"} || pairs[1] != [2]string{"b", "y"} {
		t.Errorf("RequiredPairs = %v", pairs)
	}
	if m, _ := Parse("a == 'x' || b == 'y'"); len(m.RequiredPairs()) != 0 {
		t.Errorf("an OR must not yield required pairs, got %v", m.RequiredPairs())
	}
	for expr, wantEmpty := range map[string]bool{"all()": true, "": true, "global()": true, "has(a)": false, "!all()": false} {
		m, err := Parse(expr)
		if err != nil {
			t.Fatal(err)
		}
		if m.Empty() != wantEmpty {
			t.Errorf("Parse(%q).Empty() = %v, want %v", expr, m.Empty(), wantEmpty)
		}
	}
	if m, _ := Parse("  has(a)  "); m.String() != "has(a)" {
		t.Errorf("String() = %q", m.String())
	}
	if m, _ := Parse(""); m.String() != "all()" {
		t.Errorf("String() of empty selector = %q", m.String())
	}
	if m, _ := Parse("!all()"); m.Matches(map[string]string{"a": "b"}) {
		t.Error("!all() must match nothing")
	}
}
