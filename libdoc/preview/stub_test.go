package preview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePkg lays out a package source file under root.
func writePkg(t *testing.T, root, rel, src string) {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestExtractDeclsKeepsOneConstantFromABlock is the regression for a single
// constant dragging in its whole package.
//
// `test/mock/setup` declares `const ( Combined = "combined"; ItemOrder = ...)`
// in a file whose neighbours import src/model and xgo. Copying the block, or
// following the file's imports, cost a full instrumented build; copying the one
// spec costs one line.
func TestExtractDeclsKeepsOneConstantFromABlock(t *testing.T) {
	root := t.TempDir()
	writePkg(t, root, "setup", `package setup

import "example.com/proj/heavy"

const (
	Combined  = "combined"
	ItemOrder = "item_order"
)

func All(h *heavy.Thing) string { return "not wanted" }
`)
	writePkg(t, root, "heavy", "package heavy\n\ntype Thing struct{}\n")

	ex, err := extractDecls(filepath.Join(root, "setup"), []string{"Combined"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ex.decls, "\n")
	if !strings.Contains(joined, `Combined`) {
		t.Fatalf("Combined missing from:\n%s", joined)
	}
	if strings.Contains(joined, "All(") {
		t.Errorf("All was copied, but nothing references it:\n%s", joined)
	}
	if strings.Contains(joined, "heavy") {
		t.Errorf("the heavy import came along:\n%s", joined)
	}
	// The block itself must not come whole: ItemOrder is not referenced.
	if strings.Contains(joined, "ItemOrder") {
		t.Errorf("the whole const block was copied:\n%s", joined)
	}
}

// TestExtractDeclsClosesOverHelpers checks that a copied function brings the
// same-package helpers it calls, or the stub would not compile.
func TestExtractDeclsClosesOverHelpers(t *testing.T) {
	root := t.TempDir()
	writePkg(t, root, "p", `package p

const key = "k"

func helper(s string) string { return key + s }

func Wanted(s string) string { return helper(s) }

func Unrelated() string { return "no" }
`)
	ex, err := extractDecls(filepath.Join(root, "p"), []string{"Wanted"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ex.decls, "\n")
	for _, want := range []string{"Wanted", "helper", `key = "k"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("%q missing from stub:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Unrelated") {
		t.Errorf("unreferenced function copied:\n%s", joined)
	}
}

// TestReferencedIdentsIgnoresLocals stops a local variable from pulling in a
// same-named package function.
func TestReferencedIdentsIgnoresLocals(t *testing.T) {
	src := `func Wanted(t *testing.T, d *session.Doctest, req *Request) error {
	x := helper()
	_ = x
	return nil
}`
	refs := referencedIdents(src)
	set := map[string]bool{}
	for _, r := range refs {
		set[r] = true
	}
	for _, local := range []string{"t", "d", "req", "x"} {
		if set[local] {
			t.Errorf("%q is bound by the declaration and must not be followed", local)
		}
	}
	for _, pkg := range []string{"session", "helper"} {
		if !set[pkg] {
			t.Errorf("%q is a package-level reference and must be followed", pkg)
		}
	}
}

// TestBuildStubPlanRule pins the classification order: whitelist links, module
// packages are extracted, and everything else is blank.
func TestBuildStubPlanRule(t *testing.T) {
	root := t.TempDir()
	const modPath = "example.com/proj"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+modPath+"\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writePkg(t, root, "src/constant", "package constant\n\nconst Answer = 42\n")
	writePkg(t, root, "thirdpartyish", "package thirdpartyish\n\nconst X = 1\n")

	out := t.TempDir()
	plan, err := buildStubPlan(modPath, root,
		[]importRef{
			{Path: modPath + "/src/constant", Alias: "constant"},
			{Path: "github.com/vendor/heavy", Alias: "heavy"},
			{Path: "github.com/keep/me", Alias: "me"},
			{Path: "encoding/json"},
		},
		[]selector{{Pkg: "constant", Symbol: "Answer"}},
		[]string{"github.com/keep/me"},
		out,
	)
	if err != nil {
		t.Fatal(err)
	}

	if p, ok := plan.Stubs[modPath+"/src/constant"]; !ok || p.Blank {
		t.Errorf("a module package must be extracted, not blank")
	}
	if p, ok := plan.Stubs["github.com/vendor/heavy"]; !ok || !p.Blank {
		t.Errorf("a third-party package must be blank, not extracted")
	}
	for _, kept := range []string{"github.com/keep/me", "encoding/json"} {
		var found bool
		for _, k := range plan.Kept {
			if k == kept {
				found = true
			}
		}
		if !found {
			t.Errorf("%q must be linked, not stubbed (kept=%v)", kept, plan.Kept)
		}
	}
}
