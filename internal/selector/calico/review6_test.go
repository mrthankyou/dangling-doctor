package calico

import "testing"

// Calico's tokenizer also accepts the operators written as one word.
func TestRegressionOneWordOperators(t *testing.T) {
	l := map[string]string{"host": "node-1", "zone": "b"}
	for expr, want := range map[string]bool{
		"host startswith 'node-'": true,
		"host endswith '-1'":      true,
		"zone notin {'a'}":        true,
		"zone notin {'b'}":        false,
	} {
		m, err := Parse(expr)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
			continue
		}
		if got := m.Matches(l); got != want {
			t.Errorf("%s = %v, want %v", expr, got, want)
		}
	}
}
