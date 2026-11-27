package report

import "testing"

func TestRegressionWindowsFileURI(t *testing.T) {
	for in, want := range map[string]string{
		"C:/repo/a b.yaml": "file:///C:/repo/a%20b.yaml",
		"/repo/a.yaml":     "file:///repo/a.yaml",
	} {
		if got := absFileURI(in); got != want {
			t.Errorf("absFileURI(%q) = %q, want %q", in, got, want)
		}
	}
}
