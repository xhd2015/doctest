package capture

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFrontmatterListBlock(t *testing.T) {
	doc := "---\nverifies:\n  - .specs/a\n  - .specs/b\nobserves: [X]\n---\n\n# Leaf\n"
	if got, want := frontmatterList(doc, "verifies"), []string{".specs/a", ".specs/b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFrontmatterListInline(t *testing.T) {
	doc := "---\nverifies: [.specs/a, \".specs/b\"]\n---\n"
	if got, want := frontmatterList(doc, "verifies"), []string{".specs/a", ".specs/b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFrontmatterListMissing(t *testing.T) {
	if got := frontmatterList("---\nlabel: x\n---\n", "verifies"); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	if got := frontmatterList("# no frontmatter\n", "verifies"); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	if got := frontmatterList("---\nverifies:\n  - a\n", "verifies"); got != nil {
		t.Fatalf("unterminated frontmatter: got %v, want nil", got)
	}
}

func TestLoadSpecsFromTreeRoot(t *testing.T) {
	// The fixture keeps .specs inside the tree, so resolution must fall back
	// from the module root to the tree root.
	specs := loadSpecs("../../", "../../tests/leveldata", "../../tests/leveldata/1.a")
	if len(specs) != 1 {
		t.Fatalf("got %d specs, want 1", len(specs))
	}
	if specs[0].Path != ".specs/demo/1.a" || specs[0].Error != "" {
		t.Fatalf("spec = %+v", specs[0])
	}
	if len(specs[0].Doc) == 0 {
		t.Fatal("spec doc is empty")
	}
}

func TestLoadSpecsMissingFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/ASSERT.md", "---\nverifies:\n  - .specs/nope\n---\n")
	specs := loadSpecs(dir, dir, dir)
	if len(specs) != 1 {
		t.Fatalf("got %d specs, want 1", len(specs))
	}
	if specs[0].Error == "" {
		t.Fatal("expected an error for a missing spec.json")
	}
}

func TestLoadSpecsNoAssert(t *testing.T) {
	if specs := loadSpecs(t.TempDir(), t.TempDir(), t.TempDir()); specs != nil {
		t.Fatalf("got %v, want nil", specs)
	}
}
