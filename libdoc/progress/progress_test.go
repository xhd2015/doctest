package progress

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("line is not JSON: %q: %v", line, err)
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out
}

// One call writes exactly one line, in the order the run produced it: a reader
// tailing the file must see a complete event per line and nothing else.
func TestWritesOneLinePerEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.RunStart("/tree", 2); err != nil {
		t.Fatalf("RunStart: %v", err)
	}
	if err := w.LeafStart("a/one"); err != nil {
		t.Fatalf("LeafStart: %v", err)
	}
	if err := w.LeafEnd("a/one", "pass", 12e6, false, ""); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.LeafEnd("a/two", "fail", 3e6, false, "boom"); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.RunEnd("/tree", 1, 1, 0, 2, false, 20e6); err != nil {
		t.Fatalf("RunEnd: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := readLines(t, path)
	want := []string{TypeRunStart, TypeLeafStart, TypeLeafEnd, TypeLeafEnd, TypeRunEnd}
	if len(got) != len(want) {
		t.Fatalf("lines = %d, want %d: %v", len(got), len(want), got)
	}
	for i, typ := range want {
		if got[i]["type"] != typ {
			t.Errorf("line %d type = %v, want %s", i, got[i]["type"], typ)
		}
		if got[i]["schema_version"] != float64(SchemaVersion) {
			t.Errorf("line %d schema_version = %v, want %d", i, got[i]["schema_version"], SchemaVersion)
		}
	}

	// The leaf path is what a reader joins against the tree's node ids, so it has
	// to survive verbatim, slashes and all.
	if got[2]["path"] != "a/one" || got[2]["result"] != "pass" || got[2]["elapsed_ns"] != float64(12e6) {
		t.Errorf("leaf_end = %v", got[2])
	}
	if got[3]["path"] != "a/two" || got[3]["output"] != "boom" {
		t.Errorf("failed leaf_end = %v", got[3])
	}
	// A pass carries no output: there is nothing to explain.
	if _, ok := got[2]["output"]; ok {
		t.Errorf("passing leaf_end should carry no output: %v", got[2])
	}
	if got[4]["total"] != float64(2) || got[4]["exit_ok"] != false {
		t.Errorf("run_end = %v", got[4])
	}
}

// Opening a path that a previous run left behind must start a fresh log: an old
// verdict read as this run's verdict is worse than no log at all.
func TestOpenTruncatesAPreviousRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"leaf_end","path":"stale"}`+"\n"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := w.LeafStart("fresh"); err != nil {
		t.Fatalf("LeafStart: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := readLines(t, path)
	if len(got) != 1 || got[0]["path"] != "fresh" {
		t.Fatalf("stale lines survived: %v", got)
	}
}

// A panicking leaf can print megabytes; the line has to stay a line.
func TestLeafEndKeepsOnlyTheTailOfTheOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("noise line that should be dropped\n")
	}
	b.WriteString("--- FAIL: keep me\n")
	if err := w.LeafEnd("x", "fail", 1, false, b.String()); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := readLines(t, path)
	out, _ := got[0]["output"].(string)
	if len(out) > MaxOutputBytes {
		t.Fatalf("output = %d bytes, want <= %d", len(out), MaxOutputBytes)
	}
	if !strings.HasSuffix(out, "--- FAIL: keep me") {
		t.Fatalf("tail lost the last line: %q", out)
	}
}

func TestOpenOnAMissingDirectoryFails(t *testing.T) {
	_, err := Open(filepath.Join(t.TempDir(), "missing", "progress.jsonl"))
	if err == nil {
		t.Fatal("expected an error for a missing directory")
	}
	if !strings.Contains(err.Error(), "--progress-events") {
		t.Fatalf("error should name the flag: %v", err)
	}
}

// A nil writer is the flag-off path: every method must be safe to call.
func TestNilWriterIsSilent(t *testing.T) {
	var w *Writer
	if err := w.RunStart("t", 0); err != nil {
		t.Fatalf("RunStart on nil: %v", err)
	}
	if err := w.LeafStart("x"); err != nil {
		t.Fatalf("LeafStart on nil: %v", err)
	}
	if err := w.LeafEnd("x", "pass", 0, false, ""); err != nil {
		t.Fatalf("LeafEnd on nil: %v", err)
	}
	if err := w.RunEnd("t", 0, 0, 0, 0, true, 0); err != nil {
		t.Fatalf("RunEnd on nil: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close on nil: %v", err)
	}
}
