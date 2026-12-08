package path_resolve

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFindDotDotDotDirsSkipsCaptureScratch locks the reason a raw capture left
// a phantom tree behind: capture's synthetic tree carries a DOCTEST.md, so a
// leftover scratch directory is indistinguishable from a real tree by content.
//
// The consumer repo hit this as a fake API whose name was a run directory, so
// discovery must skip the directory by name, not rely on cleanup succeeding.
func TestFindDotDotDotDirsSkipsCaptureScratch(t *testing.T) {
	root := t.TempDir()
	writeTree := func(rel string) {
		dir := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "DOCTEST.md"), []byte("# t\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeTree("test/doctests/Real")
	// A leftover from a capture that wrote its scratch tree inside the tree it
	// was capturing, exactly like the residue found in the consumer repo.
	writeTree("test/doctests/Real/.doctest-capture/run-15514/tree")
	// A fresh capture's scratch tree, now under the module root.
	writeTree(".doctest-capture/run-777/tree")

	dirs, err := FindDotDotDotDirs(root)
	if err != nil {
		t.Fatalf("FindDotDotDotDirs: %v", err)
	}
	var found []string
	for _, dir := range dirs {
		rel, relErr := filepath.Rel(root, dir)
		if relErr != nil {
			t.Fatal(relErr)
		}
		found = append(found, filepath.ToSlash(rel))
	}
	if len(found) != 1 || found[0] != "test/doctests/Real" {
		t.Fatalf("trees = %v, want only the real tree; capture scratch must never be discovered", found)
	}
}

// TestSkipDiscoveryDir names the dirs excluded from every discovery walk.
func TestSkipDiscoveryDir(t *testing.T) {
	for _, name := range []string{"testdata", ".doctest-capture"} {
		if !skipDiscoveryDir(name) {
			t.Errorf("%q must be skipped", name)
		}
	}
	for _, name := range []string{"tests", "doctests", "test", "capture"} {
		if skipDiscoveryDir(name) {
			t.Errorf("%q must not be skipped", name)
		}
	}
}
