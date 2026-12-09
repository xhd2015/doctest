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

// importRef is one import path used by a Setup body, with the alias its source
// gave it.
type importRef struct {
	Path  string
	Alias string
}

// selector is one `pkg.Symbol` reference found in the Setup bodies.
type selector struct {
	Pkg    string // local identifier as written, e.g. "adapter"
	Symbol string // e.g. "PreorderExtInfo"
}

// stubPackage is a generated replacement for one import path.
type stubPackage struct {
	ImportPath string
	Dir        string
	// Symbols are the declarations copied into the stub. Empty for a blank
	// third-party stub.
	Symbols []string
	// Blank marks a package replaced wholesale by an empty declaration set.
	Blank bool
}

// stubPlan is what the generator decided for one preview.
type stubPlan struct {
	Stubs map[string]*stubPackage
	Kept  []string
}

// buildStubPlan decides, for each import used by the Setup bodies, what to link.
//
// The rule, in order:
//
//  1. standard library            → link
//  2. always-kept (doctest/session) → link
//  3. whitelisted                → link, including datamock and protobuf
//  4. inside the project module  → symbol extraction: copy the declarations the
//     Setup actually references, with their real bodies
//  5. anything else (third party) → a blank package
//
// Third-party defaulting to blank is the point: those trees are what make a full
// build expensive, and a Setup that needs one says so by naming it in the
// whitelist. Copying their internals would be both slow and easy to get wrong.
func buildStubPlan(modPath, modRoot string, imports []importRef, used []selector, whitelist []string, outRoot string) (*stubPlan, error) {
	plan := &stubPlan{Stubs: map[string]*stubPackage{}}

	byAlias := map[string][]string{}
	for _, u := range used {
		byAlias[u.Pkg] = append(byAlias[u.Pkg], u.Symbol)
	}
	for alias := range byAlias {
		sort.Strings(byAlias[alias])
		byAlias[alias] = dedupeStrings(byAlias[alias])
	}

	// Phase 1: classify, and extract the in-module packages to a fixed point.
	// A copied declaration can reference another project package, and that one
	// has to be extracted too — otherwise the stub links the real package it was
	// meant to avoid.
	type work struct {
		importPath string
		symbols    []string
	}
	queue := make([]work, 0, len(imports))
	blank := map[string]bool{}
	for _, ref := range imports {
		if isStdlib(ref.Path) || isAlwaysKept(ref.Path) || MatchAnyImportPattern(whitelist, ref.Path) {
			plan.Kept = append(plan.Kept, ref.Path)
			continue
		}
		if !isProjectImport(modPath, ref.Path) {
			blank[ref.Path] = true
			continue
		}
		alias := ref.Alias
		if alias == "" {
			alias = guessAlias(ref.Path)
		}
		syms := byAlias[alias]
		if len(syms) == 0 {
			// The Setup never takes a symbol from it, so the preview does not
			// need it at all.
			continue
		}
		queue = append(queue, work{importPath: ref.Path, symbols: syms})
	}

	// Two packages can ask for different symbols of the same third package, and
	// the second request must still be honoured: keeping only the first set left
	// a constant undefined. requested accumulates per package before extraction.
	requested := map[string][]string{}
	extracted := map[string]*extractedPackage{}
	for len(queue) > 0 {
		w := queue[0]
		queue = queue[1:]
		if ex, ok := extracted[w.importPath]; ok {
			// Already built; fold the new symbols in only if they add something.
			if everyIn(w.symbols, ex.symbols) {
				continue
			}
			requested[w.importPath] = append(requested[w.importPath], w.symbols...)
			w.symbols = dedupeStrings(requested[w.importPath])
			delete(extracted, w.importPath)
		} else {
			requested[w.importPath] = append(requested[w.importPath], w.symbols...)
			w.symbols = dedupeStrings(requested[w.importPath])
		}
		srcDir, err := resolvePackageDir(modRoot, w.importPath)
		if err != nil {
			return nil, err
		}
		ex, err := extractDecls(srcDir, w.symbols)
		if err != nil {
			return nil, fmt.Errorf("stub %s: %w", w.importPath, err)
		}
		extracted[w.importPath] = ex

		// Follow the imports the copied text references, in-module only. A
		// third-party import stays linked: the whitelist decides those, and
		// recursing into a library stubs its internals.
		for _, imp := range ex.imports {
			if isStdlib(imp.Path) || isAlwaysKept(imp.Path) || MatchAnyImportPattern(whitelist, imp.Path) {
				continue
			}
			if !isProjectImport(modPath, imp.Path) {
				continue
			}
			syms := selectorsForAlias(ex.decls, imp.Alias, imp.Path)
			if len(syms) == 0 {
				continue
			}
			// Do not skip an already-extracted package: this reference may need a
			// declaration the first extraction never saw.
			if prev, ok := extracted[imp.Path]; ok && everyIn(syms, prev.symbols) {
				continue
			}
			queue = append(queue, work{importPath: imp.Path, symbols: syms})
		}
	}

	// Phase 2: write the in-module stubs, rewriting their imports to point at the
	// stubs rather than the packages those stand in for.
	paths := make([]string, 0, len(extracted))
	for p := range extracted {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, path := range paths {
		ex := extracted[path]
		dir := filepath.Join(outRoot, "stubs", sanitizeImportPath(path))
		if err := writeStubSource(dir, ex, func(imp string) string {
			if _, ok := extracted[imp]; ok {
				return stubImportPathFor(outRoot, imp)
			}
			return imp
		}); err != nil {
			return nil, err
		}
		plan.Stubs[path] = &stubPackage{ImportPath: path, Dir: dir, Symbols: ex.symbols}
	}

	// Phase 3: blank stubs for third-party packages.
	blanks := make([]string, 0, len(blank))
	for p := range blank {
		blanks = append(blanks, p)
	}
	sort.Strings(blanks)
	for _, path := range blanks {
		dir := filepath.Join(outRoot, "stubs", sanitizeImportPath(path))
		if err := writeBlankStub(dir, modRoot, path); err != nil {
			return nil, err
		}
		plan.Stubs[path] = &stubPackage{ImportPath: path, Dir: dir, Blank: true}
	}
	sort.Strings(plan.Kept)
	return plan, nil
}

// writeBlankStub writes a package with no declarations.
func writeBlankStub(dir, modRoot, importPath string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := "stub"
	if d, err := resolvePackageDir(modRoot, importPath); err == nil {
		name = packageName(d)
	} else {
		name = guessAlias(importPath)
	}
	var b strings.Builder
	b.WriteString("// Code generated by doctest preview. DO NOT EDIT.\n")
	b.WriteString("//\n")
	b.WriteString("// A blank stand-in for " + importPath + ".\n")
	b.WriteString("//\n")
	b.WriteString("// Third-party packages are stubbed by default: their trees are what make a\n")
	b.WriteString("// full build expensive. A Setup that needs one names it in\n")
	b.WriteString("// test.config.json preview.whitelist.\n")
	b.WriteString("package " + name + "\n")
	return os.WriteFile(filepath.Join(dir, "stub.go"), []byte(b.String()), 0o644)
}

// stubImportPathFor is the module-local path of a stub package.
func stubImportPathFor(outRoot, importPath string) string {
	return "doctest-preview/" + filepath.ToSlash(filepath.Join(
		filepath.Base(outRoot), "stubs", sanitizeImportPath(importPath)))
}

// extractedPackage is one in-module package's copied declarations and imports.
type extractedPackage struct {
	symbols []string
	decls   []string
	imports []importRef
	pkgName string
}

// declEntry is one copyable declaration.
type declEntry struct {
	text   string
	kind   string // "const", "var", "type", "func", or "" for a method
	isType bool
	imports map[string]string // local name -> path
}

// extractDecls copies the named declarations, and only what they need, out of a
// package.
//
// Indexing is per spec, not per declaration block: a grouped `const (...)` with
// thirty names contributes exactly the one name that was asked for. Copying the
// block whole is what made a single constant drag in an entire package.
func extractDecls(srcDir string, wanted []string) (*extractedPackage, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, srcDir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return nil, err
	}

	index := map[string]*declEntry{}
	methods := map[string][]*declEntry{}

	for fileName, file := range filesOf(pkgs) {
		src, err := os.ReadFile(fileName)
		if err != nil {
			return nil, err
		}
		imps := map[string]string{}
		for _, spec := range file.Imports {
			path := strings.Trim(spec.Path.Value, `"`)
			name := ""
			if spec.Name != nil {
				name = spec.Name.Name
			}
			if name == "" {
				name = guessAlias(path)
			}
			imps[name] = path
		}
		slice := func(n ast.Node) string {
			start := fset.Position(n.Pos()).Offset
			end := fset.Position(n.End()).Offset
			if start < 0 || end > len(src) || start >= end {
				return ""
			}
			return string(src[start:end])
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				text := slice(d)
				if text == "" {
					continue
				}
				if d.Recv != nil {
					if recv := receiverTypeName(d); recv != "" {
						methods[recv] = append(methods[recv], &declEntry{text: text, imports: imps})
					}
					continue
				}
				index[d.Name.Name] = &declEntry{text: text, kind: "func", imports: imps}
			case *ast.GenDecl:
				// A type or a plain declaration copies whole; a const/var block is
				// split so one name costs one line.
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						text := slice(d)
						if text == "" {
							continue
						}
						index[s.Name.Name] = &declEntry{text: text, kind: "type", isType: true, imports: imps}
					case *ast.ValueSpec:
						kind := "var"
						if d.Tok == token.CONST {
							kind = "const"
						}
						text := slice(s)
						if text == "" {
							continue
						}
						for _, nm := range s.Names {
							index[nm.Name] = &declEntry{text: kind + " " + text, kind: kind, imports: imps}
						}
					case *ast.ImportSpec:
						// handled above
					}
				}
			}
		}
	}

	// Close over the package-level names the copied text references.
	need := map[string]bool{}
	queue := append([]string(nil), wanted...)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if need[name] {
			continue
		}
		entry, ok := index[name]
		if !ok {
			// Not declared here (a method, or a re-export). Nothing to copy.
			continue
		}
		need[name] = true
		for _, ref := range referencedIdents(entry.text) {
			if _, ok := index[ref]; ok && !need[ref] {
				queue = append(queue, ref)
			}
		}
		// A type needs its methods to satisfy the interfaces it is used as.
		if entry.isType {
			for _, m := range methods[name] {
				for _, ref := range referencedIdents(m.text) {
					if _, ok := index[ref]; ok && !need[ref] {
						queue = append(queue, ref)
					}
				}
			}
		}
	}

	names := make([]string, 0, len(need))
	for n := range need {
		names = append(names, n)
	}
	sort.Strings(names)

	seenText := map[string]bool{}
	var decls []string
	used := map[string]string{}
	fold := func(text string, imps map[string]string) {
		for _, ref := range referencedIdents(text) {
			if path, ok := imps[ref]; ok {
				used[ref] = path
			}
		}
	}
	for _, n := range names {
		entry := index[n]
		if !seenText[entry.text] {
			seenText[entry.text] = true
			decls = append(decls, entry.text)
			fold(entry.text, entry.imports)
		}
		if !entry.isType {
			continue
		}
		for _, m := range methods[n] {
			if seenText[m.text] {
				continue
			}
			seenText[m.text] = true
			decls = append(decls, m.text)
			fold(m.text, m.imports)
		}
	}

	out := &extractedPackage{symbols: wanted, decls: decls, pkgName: packageName(srcDir)}
	// Only imports the copied text mentions: an unused import does not compile,
	// and an unrelated one pulls in the package it names.
	referenced := map[string]bool{}
	for _, text := range decls {
		for _, id := range referencedIdents(text) {
			referenced[id] = true
		}
	}
	aliases := make([]string, 0, len(used))
	for alias := range used {
		if referenced[alias] {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		out.imports = append(out.imports, importRef{Path: used[alias], Alias: alias})
	}
	return out, nil
}

// filesOf flattens the parsed packages into their files.
func filesOf(pkgs map[string]*ast.Package) map[string]*ast.File {
	out := map[string]*ast.File{}
	for _, pkg := range pkgs {
		for name, file := range pkg.Files {
			out[name] = file
		}
	}
	return out
}

// writeStubSource writes one in-module stub, mapping each import through rewrite.
func writeStubSource(dir string, ex *extractedPackage, rewrite func(string) string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("// Code generated by doctest preview. DO NOT EDIT.\n")
	b.WriteString("//\n")
	b.WriteString("// A stand-in for a package of this module, carrying only the declarations\n")
	b.WriteString("// a Setup references. Bodies are copied verbatim so the Request a preview\n")
	b.WriteString("// builds matches a real run.\n")
	b.WriteString("package " + ex.pkgName + "\n\n")
	var imps []string
	for _, imp := range ex.imports {
		path := rewrite(imp.Path)
		if imp.Alias != "" && imp.Alias != guessAlias(path) {
			imps = append(imps, imp.Alias+" "+fmt.Sprintf("%q", path))
			continue
		}
		imps = append(imps, fmt.Sprintf("%q", path))
	}
	if len(imps) > 0 {
		b.WriteString("import (\n")
		for _, imp := range imps {
			b.WriteString("\t" + imp + "\n")
		}
		b.WriteString(")\n\n")
	}
	for i, d := range ex.decls {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(d)
		b.WriteString("\n")
	}
	return os.WriteFile(filepath.Join(dir, "stub.go"), []byte(b.String()), 0o644)
}

// selectorsForAlias lists the `alias.Symbol` references a set of declaration
// texts makes, which is what a nested stub has to declare.
func selectorsForAlias(decls []string, alias, importPath string) []string {
	if alias == "" {
		alias = guessAlias(importPath)
	}
	var out []string
	for _, text := range decls {
		for _, ref := range selectorsIn(text, alias) {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return dedupeStrings(out)
}

func selectorsIn(text, alias string) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", "package p\n"+text, 0)
	if err != nil {
		return nil
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
			out = append(out, sel.Sel.Name)
		}
		return true
	})
	return out
}

// referencedIdents lists the identifiers a declaration mentions that could name
// something at package level.
//
// Names the declaration introduces itself (parameters, results, receivers,
// locals, loop variables, composite-literal keys) are excluded: they shadow
// package-level declarations, and following them pulled unrelated helpers into a
// stub just because a local and a function shared a name.
func referencedIdents(src string) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", "package p\n"+src, 0)
	if err != nil {
		return nil
	}
	local := map[string]bool{}
	markFieldList := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, f := range fields.List {
			for _, nm := range f.Names {
				if nm != nil {
					local[nm.Name] = true
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncDecl:
			markFieldList(v.Recv)
			if v.Type != nil {
				markFieldList(v.Type.Params)
				markFieldList(v.Type.Results)
			}
		case *ast.AssignStmt:
			for _, lhs := range v.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					local[id.Name] = true
				}
			}
		case *ast.RangeStmt:
			if id, ok := v.Key.(*ast.Ident); ok {
				local[id.Name] = true
			}
			if id, ok := v.Value.(*ast.Ident); ok {
				local[id.Name] = true
			}
		case *ast.ValueSpec:
			for _, nm := range v.Names {
				local[nm.Name] = true
			}
		case *ast.KeyValueExpr:
			// A struct-literal field key names a field, not a package symbol.
			if id, ok := v.Key.(*ast.Ident); ok {
				local[id.Name] = true
			}
		}
		return true
	})
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && !local[id.Name] {
			out = append(out, id.Name)
		}
		return true
	})
	return dedupeStrings(out)
}

// declaresName reports whether a declaration introduces the named identifier.
func declaresName(decl ast.Decl, name string) bool {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return d.Recv == nil && d.Name.Name == name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				if s.Name.Name == name {
					return true
				}
			case *ast.ValueSpec:
				for _, nm := range s.Names {
					if nm.Name == name {
						return true
					}
				}
			}
		}
	}
	return false
}

// receiverTypeName is the bare type name of a method's receiver, unwrapping a
// pointer.
func receiverTypeName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	for {
		switch v := t.(type) {
		case *ast.StarExpr:
			t = v.X
			continue
		case *ast.IndexExpr:
			t = v.X
			continue
		case *ast.Ident:
			return v.Name
		}
		return ""
	}
}

// everyIn reports whether every name in want is already in have.
func everyIn(want, have []string) bool {
	set := make(map[string]bool, len(have))
	for _, h := range have {
		set[h] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := in[:0]
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func packageName(dir string) string {
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.PackageClauseOnly)
	if err != nil || len(pkgs) == 0 {
		return "stub"
	}
	for name := range pkgs {
		return name
	}
	return "stub"
}

func sanitizeImportPath(p string) string {
	r := strings.NewReplacer("/", "_", ".", "_", "-", "_")
	return r.Replace(p)
}

// guessAlias is the identifier Go binds an unaliased import to: the last path
// element, minus a major-version suffix such as `/v2`.
func guessAlias(path string) string {
	parts := strings.Split(path, "/")
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last) > 1 && last[0] == 'v' && isAllDigits(last[1:]) {
		last = parts[len(parts)-2]
	}
	last = strings.ReplaceAll(last, "-", "")
	last = strings.ReplaceAll(last, ".", "")
	return last
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
