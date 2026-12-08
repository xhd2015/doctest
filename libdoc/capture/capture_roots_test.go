package capture

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureFailurePreservesDiagnostic(t *testing.T) {
	got := captureFailure("doctest: tree (1 tests)\ncompile error: unknown symbol\n", errors.New("exit 1"))
	if !strings.Contains(got, "compile error: unknown symbol") {
		t.Fatalf("lost diagnostic: %q", got)
	}
	got = captureFailure(strings.Repeat("x", 100000)+"\nactual failure", errors.New("exit 1"))
	if len(got) > 66000 || !strings.Contains(got, "actual failure") {
		t.Fatalf("unbounded or missing tail: length=%d", len(got))
	}
}

// TestCaptureRootsBatches proves several trees share one capture work area and
// all of them come back: before batching, each Capture call removed the whole
// .doctest-capture directory, so a second tree could lose the first one's work.
func TestCaptureRootsBatches(t *testing.T) {
	roots := []string{"../../tests/leveldata", "../../tests/leveldata-b"}
	results, err := CaptureRoots(roots, Options{})
	if err != nil {
		t.Fatalf("CaptureRoots: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d roots, want 2", len(results))
	}
	for _, r := range results {
		if r.Error != "" {
			t.Fatalf("root %s failed: %s", r.Root, r.Error)
		}
		if len(r.Nodes) == 0 {
			t.Fatalf("root %s has no levels", r.Root)
		}
	}
	if got := len(results[0].Nodes); got != 3 {
		t.Fatalf("first root levels = %d, want 3", got)
	}
	if got := len(results[1].Nodes); got != 2 {
		t.Fatalf("second root levels = %d, want 2", got)
	}

	// The throwaway trees are removed again.
	modRoot, _ := filepath.Abs(filepath.Join("..", ".."))
	if _, statErr := os.Stat(filepath.Join(modRoot, ".doctest-capture")); !os.IsNotExist(statErr) {
		t.Fatalf(".doctest-capture should be removed, stat err = %v", statErr)
	}
}

func TestCaptureRootsReportsBadRoot(t *testing.T) {
	dir := t.TempDir() // no DOCTEST.md
	results, err := CaptureRoots([]string{dir}, Options{})
	if err != nil {
		t.Fatalf("CaptureRoots: %v", err)
	}
	if len(results) != 1 || results[0].Error == "" {
		t.Fatalf("results = %+v, want one error entry", results)
	}
}
