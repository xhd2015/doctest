package preview

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// setupSource is one parsed SETUP.md Go block.
type setupSource struct {
	// Path is the tree-relative SETUP.md path, for diagnostics.
	Path string
	// Body is every top-level declaration the block defines, source verbatim.
	Body string
	// Imports are the block's imports with the alias the author wrote.
	Imports []importRef
	// Symbols are the `pkg.Symbol` references the block makes.
	Symbols []selector
}

// parseSetupBlocks extracts the Go declarations and imports from a SETUP.md
// chain, in order.
//
// Declaration text is kept verbatim rather than re-printed from the AST: Go
// comments and struct tags carry meaning here (json tags decide the Request
// JSON), and a printer round-trip risks changing them.
func parseSetupBlocks(contents []struct{ Path, Text string }) ([]setupSource, error) {
	out := make([]setupSource, 0, len(contents))
	for _, c := range contents {
		block, err := goBlock(c.Text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.Path, err)
		}
		if strings.TrimSpace(block) == "" {
			continue
		}
		src, err := parseOneSetup(c.Path, block)
		if err != nil {
			return nil, err
		}
		out = append(out, *src)
	}
	return out, nil
}

// goBlock returns the first ```go fenced block of a markdown file.
func goBlock(md string) (string, error) {
	lines := strings.Split(md, "\n")
	var b strings.Builder
	in := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !in {
			if trimmed == "```go" {
				in = true
			}
			continue
		}
		if trimmed == "```" {
			return b.String(), nil
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	if in {
		return "", fmt.Errorf("unterminated ```go block")
	}
	return "", nil
}

func parseOneSetup(path, block string) (*setupSource, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, "package setup\n"+block, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	src := &setupSource{Path: path}

	// DOCTEST.md is where the tree declares Request and Response. Only Request
	// belongs in a preview: Response names types that exist for Assert alone, and
	// copying it would make the preview depend on packages it never runs.
	fromDoctestMD := strings.HasSuffix(path, "DOCTEST.md")

	for _, spec := range file.Imports {
		p := strings.Trim(spec.Path.Value, `"`)
		alias := ""
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		src.Imports = append(src.Imports, importRef{Path: p, Alias: alias})
	}

	// From DOCTEST.md the imports belong to both Request and Response. Response
	// is dropped later, and an import nothing references is dropped with it by
	// the merged import list, which keeps only the aliases the kept source uses.

	raw, err := os.ReadFile(path)
	if err != nil {
		// path may be a tree-relative label, not a real file
		raw = nil
	}
	_ = raw

	// Re-slice the block by offset so declarations keep their original text.
	var keptDecls []ast.Decl
	for _, decl := range file.Decls {
		// Imports are collected separately and re-emitted in one block for the
		// merged module; keeping them here would declare them twice.
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		if fromDoctestMD && !declaresName(decl, "Request") {
			continue
		}
		start := fset.Position(decl.Pos()).Offset
		end := fset.Position(decl.End()).Offset
		// Offsets are relative to the synthetic "package setup\n" prefix.
		const prefixLen = len("package setup\n")
		start -= prefixLen
		end -= prefixLen
		if start < 0 || end > len(block) || start >= end {
			continue
		}
		src.Body += block[start:end] + "\n\n"
		keptDecls = append(keptDecls, decl)
	}

	// Collect `pkg.Symbol` selectors from the declarations that were kept, not
	// from the whole block. DOCTEST.md's Run function calls setup.All and
	// setup.Handoff, and inspecting the file would ask the stubs for them even
	// though a preview only ever runs Setup.
	for _, decl := range keptDecls {
		ast.Inspect(decl, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			src.Symbols = append(src.Symbols, selector{Pkg: id.Name, Symbol: sel.Sel.Name})
			return true
		})
	}
	return src, nil
}

// moduleWriteOptions describes one preview module to materialise.
type ModuleOptions struct {
	// Dir is the module root to create.
	Dir string
	// ModulePath is the module path to declare.
	ModulePath string
	// Requires are module requirements copied from the project's go.mod so a
	// preview resolves the same versions the project would.
	Requires []string
	// Replaces are replace directives from the project's go.mod.
	Replaces []string
	// GoVersion is the project's go directive.
	GoVersion string
	// Sources are the setup blocks to inline.
	Sources []setupSource
	// Plan says which imports become stubs.
	Plan *stubPlan
	// StubRoot is where stub package directories were written.
	StubRoot string
	// GoSum is the project's go.sum, copied so requirements verify offline.
	GoSum string
	// ModuleRoot is the shared module directory; stub import paths are relative
	// to it, not to the item package.
	ModuleRoot string
}

// writePackage materialises one item's package inside the shared preview module.
func writePackage(opts ModuleOptions) error {
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(opts.Dir, "preview_test.go"), []byte(previewSource(opts)), 0o644)
}

// writeModule materialises a preview module and its single test package.
func writeModule(opts ModuleOptions) error {
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(opts.Dir, "go.mod"), []byte(goModText(opts)), 0o644); err != nil {
		return err
	}
	pkgDir := filepath.Join(opts.Dir, "preview")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(pkgDir, "preview_test.go"), []byte(previewSource(opts)), 0o644)
}

func goModText(opts ModuleOptions) string {
	var b strings.Builder
	b.WriteString("module " + opts.ModulePath + "\n\n")
	goVersion := opts.GoVersion
	if goVersion == "" {
		goVersion = "1.21"
	}
	b.WriteString("go " + goVersion + "\n\n")
	if len(opts.Requires) > 0 {
		b.WriteString("require (\n")
		for _, r := range opts.Requires {
			b.WriteString("\t" + r + "\n")
		}
		b.WriteString(")\n\n")
	}
	for _, r := range opts.Replaces {
		b.WriteString("replace " + r + "\n")
	}
	return b.String()
}

// previewSource builds the single test file that runs every Setup in order and
// prints the Request the last one left behind.
//
// The Setups run in one function on purpose: a SETUP.md chain is cumulative, and
// running only the leaf's block would miss the world its parents declare.
func previewSource(opts ModuleOptions) string {
	var b strings.Builder
	b.WriteString("package preview\n\n")

	// Merge imports, rewriting stubbed paths to their generated stubs.
	type importOut struct{ alias, path string }
	std := []importOut{
		// Needed by the generated harness below, whatever the Setups import.
		{"", "encoding/json"},
		{"", "os"},
		{"", "testing"},
	}
	var stubbed []importOut
	var kept []importOut
	seen := map[string]bool{"encoding/json": true, "os": true, "testing": true}
	// Only aliases the kept declarations mention survive: DOCTEST.md also imports
	// types for Response, which is not part of a preview.
	usedAlias := map[string]bool{}
	for _, src := range opts.Sources {
		for _, id := range referencedIdents(src.Body) {
			usedAlias[id] = true
		}
	}
	for _, src := range opts.Sources {
		for _, ref := range src.Imports {
			key := ref.Path
			if seen[key] {
				continue
			}
			alias := ref.Alias
			if alias == "" {
				alias = guessAlias(ref.Path)
			}
			if ref.Alias != "_" && !usedAlias[alias] {
				continue
			}
			seen[key] = true
			if ref.Path == "testing" || isStdlib(ref.Path) {
				std = append(std, importOut{ref.Alias, ref.Path})
				continue
			}
			if pkg, ok := opts.Plan.Stubs[ref.Path]; ok {
				stubbed = append(stubbed, importOut{ref.Alias, stubImportPath(opts, pkg)})
				continue
			}
			kept = append(kept, importOut{ref.Alias, ref.Path})
		}
	}

	b.WriteString("import (\n")
	writeImports := func(list []importOut) {
		sort.Slice(list, func(i, j int) bool { return list[i].path < list[j].path })
		for _, im := range list {
			if im.alias != "" && im.alias != guessAlias(im.path) {
				b.WriteString("\t" + im.alias + " " + fmt.Sprintf("%q", im.path) + "\n")
				continue
			}
			b.WriteString("\t" + fmt.Sprintf("%q", im.path) + "\n")
		}
	}
	writeImports(std)
	if len(stubbed) > 0 {
		b.WriteString("\n")
		writeImports(stubbed)
	}
	if len(kept) > 0 {
		b.WriteString("\n")
		writeImports(kept)
	}
	b.WriteString(")\n\n")

	// The blocks' declarations.
	for _, src := range opts.Sources {
		b.WriteString(src.Body)
	}

	b.WriteString(`
// TestPreview runs the Setup chain and reports the Request it built.
func TestPreview(t *testing.T) {
	var req Request
`)
	for _, src := range opts.Sources {
		if !strings.Contains(src.Body, "func Setup(") {
			continue
		}
		b.WriteString("\tif err := Setup(t, nil, &req); err != nil {\n")
		b.WriteString("\t\tt.Fatalf(\"setup: %v\", err)\n")
		b.WriteString("\t}\n")
	}
	b.WriteString(`
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	out := os.Getenv("DOCTEST_PREVIEW_OUT")
	if out == "" {
		t.Fatalf("DOCTEST_PREVIEW_OUT is not set")
	}
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatalf("write request: %v", err)
	}
}
`)
	return b.String()
}

// stubImportPath is the module-local import path of a generated stub.
func stubImportPath(opts ModuleOptions, pkg *stubPackage) string {
	root := opts.ModuleRoot
	if root == "" {
		root = opts.Dir
	}
	rel, err := filepath.Rel(root, pkg.Dir)
	if err != nil {
		return pkg.ImportPath
	}
	return opts.ModulePath + "/" + filepath.ToSlash(rel)
}
