package cli

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/source"
)

var update = flag.Bool("update", false, "rewrite the golden files in test/golden")

const goldenRoot = "../../test/golden"

// TestGolden runs the CLI in offline mode on every directory under
// test/golden and compares the table, JSON and SARIF output.
//
// Each case directory holds:
//
//	args          command-line arguments (paths are relative to the case directory)
//	input/        manifests (optional)
//	stdin.yaml    piped to the CLI (optional)
//	expected.*    expected output, rewritten with: go test ./internal/cli -update
func TestGolden(t *testing.T) {
	cases, err := os.ReadDir(goldenRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if !c.IsDir() {
			continue
		}
		dir := filepath.Join(goldenRoot, c.Name())
		t.Run(c.Name(), func(t *testing.T) {
			argsRaw, err := os.ReadFile(filepath.Join(dir, "args"))
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Fields(string(argsRaw))
			for _, format := range []string{"table", "json", "sarif"} {
				out, code := runIn(t, dir, append(append([]string{}, args...), "-o", format))
				ext := map[string]string{"table": "txt", "json": "json", "sarif": "sarif"}[format]
				got := out + "exit code: " + strconv.Itoa(code) + "\n"
				if format != "table" {
					got = out
				}
				compare(t, filepath.Join(dir, "expected."+ext), got)
				if format == "table" {
					compareExit(t, dir, code)
				}
			}
		})
	}
}

func compareExit(t *testing.T, dir string, code int) {
	t.Helper()
	compare(t, filepath.Join(dir, "expected.exit"), strconv.Itoa(code)+"\n")
}

func compare(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run: go test ./internal/cli -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs.\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

// runIn runs the CLI from dir, with stdin.yaml piped in if present.
func runIn(t *testing.T, dir string, args []string) (string, int) {
	t.Helper()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()
	var stdin bytes.Buffer
	if b, err := os.ReadFile("stdin.yaml"); err == nil {
		stdin.Write(b)
	}
	var stdout, stderr bytes.Buffer
	code := run(args, &stdin, &stdout, &stderr, noCluster(t))
	if stderr.Len() > 0 {
		stdout.WriteString("--- stderr\n" + stderr.String())
	}
	return stdout.String(), code
}

// noCluster fails the test if offline mode tries to reach a cluster.
func noCluster(t *testing.T) func(source.ConnectOptions) (*source.Clients, error) {
	return func(source.ConnectOptions) (*source.Clients, error) {
		t.Fatal("offline mode must not connect to a cluster")
		return nil, nil
	}
}
