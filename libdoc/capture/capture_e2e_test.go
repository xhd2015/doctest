package capture

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestCaptureShowsRealCompileDiagnostic(t *testing.T) {
	root := t.TempDir()
	dep, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":     fmt.Sprintf("module example.com/capturefail\n\ngo 1.25.0\n\nrequire github.com/xhd2015/doctest v0.0.0\nreplace github.com/xhd2015/doctest => %s\n", dep),
		"DOCTEST.md": "# Doctest\n\n```go\ntype Request struct{}\ntype Response struct{}\nfunc Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { return nil, nil }\n```\n",
		"SETUP.md":   "# Setup\n\n```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error { nonexistentCaptureSymbol(); return nil }\n```\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	results, err := Capture(root, Options{})
	if err != nil || len(results) == 0 {
		t.Fatalf("capture = %+v, %v", results, err)
	}
	if !strings.Contains(results[0].Snapshot.Error, "nonexistentCaptureSymbol") {
		t.Fatalf("diagnostic missing: %s", results[0].Snapshot.Error)
	}
}

// TestCaptureLevels runs the real pipeline: it builds a throwaway tree per
// level, runs the setup chain through the ordinary runner, and reads the
// snapshots back. This is the only test that proves Setup sees the same
// environment `doctest test` would give it.
func TestCaptureLevels(t *testing.T) {
	results, err := Capture("../../tests/leveldata", Options{})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("got %d levels, want 3", len(results))
	}
	byNode := map[string]Result{}
	for _, r := range results {
		byNode[r.Snapshot.Node] = r
	}

	root, ok := byNode[""]
	if !ok {
		t.Fatal("missing root level")
	}
	if root.Diff != nil && !root.Diff.Empty() {
		t.Fatalf("root diff should be empty, got %+v", root.Diff)
	}
	if want := 1; countUsers(t, root.Snapshot.Data) != want {
		t.Fatalf("root users = %d, want %d", countUsers(t, root.Snapshot.Data), want)
	}

	leaf, ok := byNode["1.a"]
	if !ok {
		t.Fatal("missing level 1.a")
	}
	if got := countUsers(t, leaf.Snapshot.Data); got != 2 {
		t.Fatalf("1.a users = %d, want 2", got)
	}
	if leaf.Diff == nil || leaf.Diff.Added != 1 || leaf.Diff.Changed != 0 || leaf.Diff.Removed != 0 {
		t.Fatalf("1.a diff = %+v, want +1", leaf.Diff)
	}
	if len(leaf.Specs) != 1 || leaf.Specs[0].Path != ".specs/demo/1.a" || leaf.Specs[0].Error != "" {
		t.Fatalf("specs = %+v, want the demo spec bound to 1.a", leaf.Specs)
	}
	if got := leaf.Diff.Changes[0].Path; got != "Users[1]" {
		t.Fatalf("diff path = %q, want Users[1]", got)
	}

	deep, ok := byNode["1.a/1.b"]
	if !ok {
		t.Fatal("missing level 1.a/1.b")
	}
	if got := countUsers(t, deep.Snapshot.Data); got != 3 {
		t.Fatalf("1.a/1.b users = %d, want 3", got)
	}
	if deep.Diff == nil || deep.Diff.Added != 1 {
		t.Fatalf("1.a/1.b diff = %+v, want +1", deep.Diff)
	}
}

func countUsers(t *testing.T, raw []byte) int {
	t.Helper()
	var doc struct {
		Users []map[string]any `json:"Users"`
	}
	if err := jsonUnmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	return len(doc.Users)
}
