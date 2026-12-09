package progress

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// asString renders one decoded JSON value for comparison.
func asString(v any) string {
	s, _ := v.(string)
	return s
}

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
	if err := w.LeafStart("/tree", "a/one"); err != nil {
		t.Fatalf("LeafStart: %v", err)
	}
	if err := w.LeafEnd("/tree", "a/one", "pass", 12e6, false, ""); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.LeafEnd("/tree", "a/two", "fail", 3e6, false, "boom"); err != nil {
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
	if err := w.LeafStart("/tree", "fresh"); err != nil {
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
	if err := w.LeafEnd("/tree", "x", "fail", 1, false, b.String()); err != nil {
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
	if err := w.LeafStart("/tree", "x"); err != nil {
		t.Fatalf("LeafStart on nil: %v", err)
	}
	if err := w.LeafEnd("/tree", "x", "pass", 0, false, ""); err != nil {
		t.Fatalf("LeafEnd on nil: %v", err)
	}
	if err := w.RunEnd("t", 0, 0, 0, 0, true, 0); err != nil {
		t.Fatalf("RunEnd on nil: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close on nil: %v", err)
	}
}

// leaf_output is the only event that carries a leaf's own stdout, so it must show
// up as its own type with the path a reader filters on — and stay out of the event
// types a reader may already be parsing for verdicts.
func TestLeafOutputCarriesItsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.LeafOutput("/tree", "group/a", "hello from a\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.LeafOutput("/tree", "group/b", "hello from b\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	events := readLines(t, path)
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	for i, wantPath := range []string{"group/a", "group/b"} {
		if got := events[i]["type"]; got != TypeLeafOutput {
			t.Fatalf("event %d type = %v, want %s", i, got, TypeLeafOutput)
		}
		if got := events[i]["path"]; got != wantPath {
			t.Fatalf("event %d path = %v, want %s", i, got, wantPath)
		}
	}
	// A new event type is additive: readers keyed on the v1 schema still parse it.
	if got := events[0]["schema_version"]; got != float64(SchemaVersion) {
		t.Fatalf("schema_version = %v, want %d", got, SchemaVersion)
	}
}

// An empty chunk carries nothing; writing nothing beats writing an empty event a
// reader has to filter out of every case's log.
func TestLeafOutputSkipsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.LeafOutput("/tree", "group/a", ""); err != nil {
		t.Fatal(err)
	}
	if err := w.LeafOutput("/tree", "", "orphan\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if events := readLines(t, path); len(events) != 0 {
		t.Fatalf("got %d events, want none", len(events))
	}
}

// A leaf that prints more than the chunk cap is split, and the pieces must
// concatenate back to exactly what was printed — a reader rebuilds the log by
// appending chunks in arrival order.
func TestLeafOutputSplitsLongChunksLosslessly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 100) + "\n"
	original := strings.Repeat(line, (3*MaxLeafOutputChunk)/len(line))
	if err := w.LeafOutput("/tree", "group/a", original); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	events := readLines(t, path)
	if len(events) < 3 {
		t.Fatalf("got %d events, want the chunk split", len(events))
	}
	var rebuilt strings.Builder
	for i, ev := range events {
		chunk, _ := ev["chunk"].(string)
		if len(chunk) > MaxLeafOutputChunk {
			t.Fatalf("event %d chunk is %d bytes, over the %d cap", i, len(chunk), MaxLeafOutputChunk)
		}
		rebuilt.WriteString(chunk)
	}
	if rebuilt.String() != original {
		t.Fatalf("reassembled %d bytes, want %d", rebuilt.Len(), len(original))
	}
}

// TestLeafEventsCarryTheTreeRoot is the reason root exists on a leaf event: a
// workspace run interleaves trees, and two of them can hold a leaf with the same
// path. A reader that only saw the path would file both under one case.
func TestLeafEventsCarryTheTreeRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.jsonl")
	w, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Same leaf path, two trees — the situation a workspace run creates.
	if err := w.LeafStart("/w/test/doctests/A", "one"); err != nil {
		t.Fatalf("LeafStart: %v", err)
	}
	if err := w.LeafEnd("/w/test/doctests/A", "one", "pass", 1, false, ""); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.LeafStart("/w/test/doctests/B", "one"); err != nil {
		t.Fatalf("LeafStart: %v", err)
	}
	if err := w.LeafEnd("/w/test/doctests/B", "one", "fail", 1, false, "boom"); err != nil {
		t.Fatalf("LeafEnd: %v", err)
	}
	if err := w.LeafOutput("/w/test/doctests/B", "one", "some output\n"); err != nil {
		t.Fatalf("LeafOutput: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	type ev struct {
		Type string `json:"type"`
		Root string `json:"root"`
		Path string `json:"path"`
	}
	var events []ev
	for _, line := range readLines(t, path) {
		events = append(events, ev{
			Type: asString(line["type"]),
			Root: asString(line["root"]),
			Path: asString(line["path"]),
		})
	}
	// Every leaf event must name its tree; the leaf path alone is ambiguous.
	var roots []string
	for _, e := range events {
		if e.Path != "one" {
			continue
		}
		if e.Root == "" {
			t.Fatalf("%s carries no root, so the two trees collapse into one case", e.Type)
		}
		roots = append(roots, e.Root)
	}
	if len(roots) != 5 {
		t.Fatalf("leaf events = %d, want 5 (2 starts, 2 ends, 1 output): %v", len(roots), events)
	}
	if roots[0] != "/w/test/doctests/A" || roots[2] != "/w/test/doctests/B" {
		t.Fatalf("roots out of order: %v", roots)
	}
}
