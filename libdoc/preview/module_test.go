package preview

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// parseChain parses SETUP.md texts the way Run does: first ```go block of each,
// root first.
func parseChain(t *testing.T, texts ...string) []setupSource {
	t.Helper()
	contents := make([]struct{ Path, Text string }, 0, len(texts))
	for i, text := range texts {
		contents = append(contents, struct{ Path, Text string }{
			Path: "test/doctests/pay/" + string(rune('a'+i)) + "/SETUP.md",
			Text: text,
		})
	}
	sources, err := parseSetupBlocks(contents)
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

// emptyPlan links nothing: these tests only look at the generated text.
func emptyPlan() *stubPlan {
	return &stubPlan{Stubs: map[string]*stubPackage{}}
}

// TestPreviewSourceDeclaresSetupOncePerLayer is the regression for a two-layer
// chain failing to compile with "Setup redeclared in this block".
//
// A SETUP.md chain is cumulative and every layer may declare its own Setup, so
// flattening them into one package emits the same function name twice. The
// generated suite solves this with closures (core.writeSetupCalls); a preview
// that copies each block verbatim did not.
func TestPreviewSourceDeclaresSetupOncePerLayer(t *testing.T) {
	sources := parseChain(t,
		"```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treq.ID = \"root\"\n\treturn nil\n}\n```\n",
		"```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treq.ID = \"leaf\"\n\treturn nil\n}\n```\n",
	)
	src := previewSource(ModuleOptions{Dir: "/tmp/x", ModulePath: "doctest-preview", Sources: sources, Plan: emptyPlan(), ModuleRoot: "/tmp/x"})

	if strings.Contains(src, "func Setup(") {
		t.Fatalf("a package-level Setup survives, so a second layer redeclares it:\n%s", src)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "preview_test.go", src, 0); err != nil {
		t.Fatalf("generated source does not parse back: %v\n%s", err, src)
	}
	assertOrdered(t, src, "setup0 := func", "setup1 := func")
	assertOrdered(t, src, "setup0(t, nil, &req)", "setup1(t, nil, &req)")
	if strings.Count(src, "req.ID = \"root\"") != 1 || strings.Count(src, "req.ID = \"leaf\"") != 1 {
		t.Fatalf("a layer body was dropped or duplicated:\n%s", src)
	}
}

// TestPreviewSourceKeepsOneLayerOneCall pins the shape every cached single-layer
// preview already had: one closure, one call.
func TestPreviewSourceKeepsOneLayerOneCall(t *testing.T) {
	sources := parseChain(t,
		"# Scenario\n\nno Go here\n",
		"```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treturn nil\n}\n```\n",
	)
	src := previewSource(ModuleOptions{Dir: "/tmp/x", ModulePath: "doctest-preview", Sources: sources, Plan: emptyPlan(), ModuleRoot: "/tmp/x"})
	if got := strings.Count(src, "(t, nil, &req)"); got != 1 {
		t.Fatalf("Setup ran %d times, want 1:\n%s", got, src)
	}
	if strings.Contains(src, "func Setup(") {
		t.Fatalf("the only layer still declares a package-level Setup:\n%s", src)
	}
}

// TestPreviewSourceSetupSeesParentDeclarations guards the reason the non-Setup
// declarations stay at package level: a leaf's Setup reads the root's constants.
func TestPreviewSourceSetupSeesParentDeclarations(t *testing.T) {
	sources := parseChain(t,
		"```go\nconst checkoutID = \"c-1\"\n\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treq.ID = checkoutID\n\treturn nil\n}\n```\n",
		"```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treq.ID = checkoutID + \"-leaf\"\n\treturn nil\n}\n```\n",
	)
	src := previewSource(ModuleOptions{Dir: "/tmp/x", ModulePath: "doctest-preview", Sources: sources, Plan: emptyPlan(), ModuleRoot: "/tmp/x"})
	if !strings.Contains(src, "const checkoutID = \"c-1\"") {
		t.Fatalf("the root constant left package level, so the leaf cannot read it:\n%s", src)
	}
	if strings.Count(src, "checkoutID") != 3 {
		t.Fatalf("a Setup body no longer references checkoutID:\n%s", src)
	}
}

// TestPreviewSourceKeepsImportsUsedOnlyBySetup covers the same move from the
// import side: dropping Setup out of Body must not drop what only Setup used.
func TestPreviewSourceKeepsImportsUsedOnlyBySetup(t *testing.T) {
	sources := parseChain(t,
		"```go\nimport (\n\t\"testing\"\n\n\t\"github.com/xhd2015/doctest/session\"\n\texample \"example.com/proj/pkg\"\n)\n\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\t_ = example.Thing\n\treturn nil\n}\n```\n",
	)
	src := previewSource(ModuleOptions{Dir: "/tmp/x", ModulePath: "doctest-preview", Sources: sources, Plan: emptyPlan(), ModuleRoot: "/tmp/x"})
	if !strings.Contains(src, `example "example.com/proj/pkg"`) {
		t.Fatalf("the import only Setup used was dropped:\n%s", src)
	}
}

// assertOrdered fails unless each needle appears after the one before it.
func assertOrdered(t *testing.T, src string, needles ...string) {
	t.Helper()
	at := 0
	for _, needle := range needles {
		i := strings.Index(src[at:], needle)
		if i < 0 {
			t.Fatalf("%q missing after offset %d:\n%s", needle, at, src)
		}
		at += i + len(needle)
	}
}
