package preview

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/xhd2015/doctest/libdoc/core"
)

// Options configures one preview.
type Options struct {
	// TreeRoot is the doctest tree directory (the one holding DOCTEST.md).
	TreeRoot string
	// Node is the tree-relative item to preview; "" is the tree's own root.
	Node string
	// Whitelist are import patterns to link for real. When empty, the project's
	// test.config.json preview.whitelist is used.
	Whitelist []string
	// Keep leaves the generated module on disk for inspection.
	Keep bool
	// Verbose streams the go command output.
	Verbose bool
	// W receives verbose output when set.
	W interface{ Write([]byte) (int, error) }
}

// Result is what a preview produced.
type Result struct {
	// Request is the marshalled Request JSON.
	Request json.RawMessage
	// SetupChain lists the SETUP.md files that were applied, root first.
	SetupChain []string
	// Stubs lists import paths that were replaced.
	Stubs []string
	// ModuleDir is where the preview module lives in the cache.
	ModuleDir string
	// Cached reports whether the run reused an already-built binary.
	Cached bool
}

// TreeOptions configures one tree's batch preview: every item, one build.
type TreeOptions struct {
	// TreeRoot is the doctest tree directory (the one holding DOCTEST.md).
	TreeRoot string
	// Nodes are the tree-relative items to preview; "" is the tree's own root.
	// Duplicates are dropped, and an empty list means the tree's root alone.
	Nodes []string
	// Whitelist are import patterns to link for real. When empty, the project's
	// test.config.json preview.whitelist is used.
	Whitelist []string
	// Keep leaves the generated module on disk for inspection.
	Keep bool
	// Verbose streams the go command output.
	Verbose bool
	// W receives verbose output when set.
	W interface{ Write([]byte) (int, error) }
}

// NodeResult is one item's outcome inside a tree preview.
type NodeResult struct {
	Node       string
	Request    json.RawMessage
	SetupChain []string
	// Error is this item's own failure: a broken SETUP.md in its chain, a Setup
	// that returned an error, or a link that never built. A sibling's success
	// and this item's failure coexist.
	Error string
}

// TreeResult is one tree's preview: every item's Request from a single build and
// a single run.
type TreeResult struct {
	// Nodes keeps the caller's order, so a caller can zip its item list against
	// the results without matching names.
	Nodes     []NodeResult
	Stubs     []string
	ModuleDir string
	Cached    bool
}

// Run previews one item.
//
// It is the one-item form of RunTrees, so a single-item capture and a whole-tree
// batch cannot disagree about what a Setup chain means.
func Run(opts Options) (*Result, error) {
	tr, err := RunTrees(TreeOptions{
		TreeRoot:  opts.TreeRoot,
		Nodes:     []string{opts.Node},
		Whitelist: opts.Whitelist,
		Keep:      opts.Keep,
		Verbose:   opts.Verbose,
		W:         opts.W,
	})
	if err != nil {
		return nil, err
	}
	one := tr.Nodes[0]
	if one.Error != "" {
		return nil, errors.New(one.Error)
	}
	return &Result{Request: one.Request, SetupChain: one.SetupChain, Stubs: tr.Stubs, ModuleDir: tr.ModuleDir, Cached: tr.Cached}, nil
}

// RunTrees builds and runs a preview for every item of one tree.
//
// The whole point is still to avoid the real pipeline: no xgo, no generated
// suite, no running the service. What a per-item preview could not do is share
// its work: one link per item meant minutes for a tree of fifty. A tree is one
// module with one Request type, and an item's chain is a path through the same
// SETUP.md files, so every item can be a subtest of one package: one link, one
// process, and each item still starts from a zero Request.
//
// A per-item failure never cancels the tree: a broken file, a Setup that returns
// an error and a sibling that succeeds are reported side by side.
func RunTrees(opts TreeOptions) (*TreeResult, error) {
	treeRoot, err := filepath.Abs(opts.TreeRoot)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(treeRoot, "DOCTEST.md")); err != nil {
		return nil, fmt.Errorf("%s is not a doctest tree (no DOCTEST.md)", treeRoot)
	}
	modRoot, modPath, ok := core.FindModuleRoot(treeRoot)
	if !ok {
		return nil, fmt.Errorf("no go.mod above %s", treeRoot)
	}
	nodes := normalizeNodes(opts.Nodes)

	// contents is the package's source list, and its indices are what the
	// generated source calls: DOCTEST.md first, then each distinct SETUP.md in
	// first-seen order. Distinct is the point — two items sharing an ancestor
	// must not declare that ancestor's constants twice.
	contents := make([]struct{ Path, Text string }, 0, len(nodes)+1)
	if b, err := os.ReadFile(filepath.Join(treeRoot, "DOCTEST.md")); err == nil {
		contents = append(contents, struct{ Path, Text string }{filepath.Join(treeRoot, "DOCTEST.md"), string(b)})
	}
	fileIndex := map[string]int{}
	chains := make([][]int, len(nodes))
	chainsNamed := make([][]string, len(nodes))
	chainErr := make([]string, len(nodes))
	for i, node := range nodes {
		chain, err := setupChain(treeRoot, node)
		if err != nil {
			chainErr[i] = err.Error()
			continue
		}
		for _, rel := range chain {
			idx, seen := fileIndex[rel]
			if !seen {
				name := filepath.Join(treeRoot, filepath.FromSlash(rel))
				b, readErr := os.ReadFile(name)
				if readErr != nil {
					chainErr[i] = readErr.Error()
					break
				}
				idx = len(contents)
				fileIndex[rel] = idx
				contents = append(contents, struct{ Path, Text string }{name, string(b)})
			}
			chains[i] = append(chains[i], idx)
			chainsNamed[i] = append(chainsNamed[i], rel)
		}
	}

	// Parse each file once. A file that does not parse sinks only the items whose
	// chain contains it: the rest of the tree still previews.
	sources := make([]setupSource, len(contents))
	fileErr := make([]string, len(contents))
	for i := range contents {
		block, blockErr := goBlock(contents[i].Text)
		if blockErr != nil {
			fileErr[i] = fmt.Sprintf("%s: %v", contents[i].Path, blockErr)
			continue
		}
		if strings.TrimSpace(block) == "" {
			continue
		}
		src, parseErr := parseOneSetup(contents[i].Path, block)
		if parseErr != nil {
			fileErr[i] = parseErr.Error()
			continue
		}
		sources[i] = *src
	}
	for i := range nodes {
		if chainErr[i] != "" {
			continue
		}
		for _, idx := range chains[i] {
			if fileErr[idx] != "" {
				chainErr[i] = fileErr[idx]
				break
			}
		}
		// A tree with no Go at all is a failure worth naming. A bare item inside a
		// tree that does declare one is not: it previews the world its chain
		// leaves behind, exactly as the single-item preview always did.
		if chainErr[i] == "" && !anySource(sources) {
			chainErr[i] = fmt.Sprintf("%s has no Setup to run", displayNode(nodes[i]))
		}
	}

	// Every import and selector across every item's chain: the stubs are a union,
	// because one package links them all.
	var imports []importRef
	var symbols []selector
	for _, s := range sources {
		imports = append(imports, s.Imports...)
		symbols = append(symbols, s.Symbols...)
	}

	// The project declares which packages a preview must link; falling back to a
	// caller list only keeps a bare invocation working.
	whitelist := opts.Whitelist
	if cfg, cfgErr := core.LoadXgoTestConfig(core.FindXgoTestConfigPath(modRoot)); cfgErr == nil && cfg != nil && cfg.Preview != nil && len(cfg.Preview.Whitelist) > 0 {
		whitelist = cfg.Preview.Whitelist
	}

	cases := make([]caseChain, len(nodes))
	for i := range nodes {
		cases[i] = caseChain{Node: nodes[i], Layers: chains[i], Index: i}
	}

	mappingRoot, _, err := core.CacheMappingGenRoot(modRoot)
	if err != nil {
		return nil, err
	}
	// A generated workspace carries the dependency graph a vendored project
	// needs. Without one (a small project, or a test fixture) the project's own
	// go.mod is the whole truth.
	baseGoModPath := filepath.Join(mappingRoot, "go.mod")
	if _, statErr := os.Stat(baseGoModPath); statErr != nil {
		baseGoModPath = filepath.Join(modRoot, "go.mod")
	}
	goMod, err := readGoMod(baseGoModPath)
	if err != nil {
		return nil, err
	}
	// The project's own requirements and replaces are the only reliable way to
	// resolve its imports offline: a vendored repo has no version tags for its
	// internal modules, and 268 replace directives hand-written here would drift
	// the moment the project adds a dependency. Copy the directives verbatim and
	// point every replace at the project directory it resolves to.
	goMod.absorbReplaces(modRoot)

	key := previewKey(modPath, contents, cases, whitelist)
	moduleDir, err := previewModuleDir(modRoot)
	if err != nil {
		return nil, err
	}
	pkgDir := previewPackageDir(moduleDir, key)
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		return nil, err
	}

	// Module files are written once per project, not once per tree: they carry the
	// whole dependency graph, and rewriting them for every tree would make the go
	// command re-resolve it.
	// Copy the generated workspace's module file wholesale rather than
	// reconstructing it. That file is 1000+ lines of interleaved require/replace
	// pairs pinning every vendored module to an absolute path; any pair left out
	// makes the go command re-resolve the missing one over the network, which
	// measured at 59-120s. Only the module path is renamed.
	goModPath := filepath.Join(moduleDir, "go.mod")
	if _, statErr := os.Stat(goModPath); os.IsNotExist(statErr) {
		baseGoMod, readErr := os.ReadFile(baseGoModPath)
		if readErr != nil {
			return nil, readErr
		}
		renamed := renameModulePath(string(baseGoMod), "doctest-preview")
		if err := os.WriteFile(goModPath, []byte(renamed), 0o644); err != nil {
			return nil, err
		}
	}
	if baseGoSum, sumErr := os.ReadFile(filepath.Join(mappingRoot, "go.sum")); sumErr == nil {
		goSumPath := filepath.Join(moduleDir, "go.sum")
		if _, statErr := os.Stat(goSumPath); os.IsNotExist(statErr) {
			if err := os.WriteFile(goSumPath, baseGoSum, 0o644); err != nil {
				return nil, err
			}
		}
	}

	// Regenerate this tree's sources, but leave its compiled binary alone: the
	// directory is keyed by the hash of those sources, so a binary that is
	// already there was built from exactly them.
	if err := os.RemoveAll(filepath.Join(pkgDir, "stubs")); err != nil {
		return nil, err
	}
	_ = os.Remove(filepath.Join(pkgDir, "preview_test.go"))
	plan, err := buildStubPlan(modPath, modRoot, imports, symbols, whitelist, pkgDir)
	if err != nil {
		return nil, err
	}
	modOpts := ModuleOptions{
		Dir:        pkgDir,
		ModulePath: "doctest-preview",
		Sources:    sources,
		Cases:      cases,
		Plan:       plan,
		StubRoot:   pkgDir,
		ModuleRoot: moduleDir,
	}
	if err := writePackage(modOpts); err != nil {
		return nil, err
	}

	binPath := filepath.Join(pkgDir, "preview.test")
	overlay := filepath.Join(mappingRoot, "__overlay", "overlay.json")
	if _, statErr := os.Stat(overlay); statErr != nil {
		overlay = ""
	}
	// The package directory is keyed by the hash of everything that shapes the
	// generated source, so an existing binary already matches this request.
	cached := false
	if _, statErr := os.Stat(binPath); statErr == nil {
		cached = true
	}
	if !cached {
		if err := buildPreview(moduleDir, binPath, overlay, opts.Verbose, opts.W); err != nil {
			return nil, err
		}
	}
	outDir := filepath.Join(pkgDir, "out")
	if err := os.RemoveAll(outDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	// A failing item is answered by its own file, so a non-zero exit is not this
	// call's error: only a run that produced nothing at all is.
	runErr := runPreview(binPath, outDir, opts.Verbose, opts.W)

	stubs := make([]string, 0, len(plan.Stubs))
	for p := range plan.Stubs {
		stubs = append(stubs, p)
	}
	out := &TreeResult{Nodes: make([]NodeResult, len(nodes)), Stubs: stubs, ModuleDir: pkgDir, Cached: cached}
	for i, node := range nodes {
		res := NodeResult{Node: node, SetupChain: chainsNamed[i]}
		switch {
		case chainErr[i] != "":
			res.Error = chainErr[i]
		default:
			requestPath := filepath.Join(outDir, fmt.Sprintf("%d.json", i))
			errPath := filepath.Join(outDir, fmt.Sprintf("%d.err", i))
			if b, readErr := os.ReadFile(requestPath); readErr == nil {
				res.Request = b
			} else if b, readErr := os.ReadFile(errPath); readErr == nil {
				res.Error = strings.TrimSpace(string(b))
			} else if runErr != nil {
				res.Error = runErr.Error()
			} else {
				res.Error = "preview produced no Request"
			}
		}
		out.Nodes[i] = res
	}
	return out, nil
}

// normalizeNodes drops duplicates and keeps the caller's order. An empty list
// means the tree's own root, which is the "" item.
func normalizeNodes(nodes []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		clean := strings.Trim(filepath.ToSlash(strings.TrimSpace(node)), "/")
		if clean == "." {
			clean = ""
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

// anySource reports whether the tree declares anything to run at all.
func anySource(sources []setupSource) bool {
	for _, src := range sources {
		if strings.TrimSpace(src.Setup) != "" || strings.TrimSpace(src.Body) != "" {
			return true
		}
	}
	return false
}

// setupChain lists the SETUP.md files that apply to node, root first.
func setupChain(treeRoot, node string) ([]string, error) {
	clean := strings.Trim(filepath.ToSlash(node), "/")
	if clean == "." {
		clean = ""
	}
	var chain []string
	add := func(rel string) error {
		name := filepath.Join(treeRoot, filepath.FromSlash(rel), "SETUP.md")
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("not a regular file: %s", name)
		}
		if rel == "" {
			chain = append(chain, "SETUP.md")
		} else {
			chain = append(chain, rel+"/SETUP.md")
		}
		return nil
	}
	if err := add(""); err != nil {
		return nil, err
	}
	if clean == "" {
		return chain, nil
	}
	parts := strings.Split(clean, "/")
	for i := range parts {
		if err := add(strings.Join(parts[:i+1], "/")); err != nil {
			return nil, err
		}
	}
	return chain, nil
}

func displayNode(node string) string {
	if node == "" {
		return ". (root)"
	}
	return node
}

// previewKey is the cache key: the tree's items plus every input that changes
// what the generated module contains.
//
// Content, not timestamps: a Setup edited and reverted must hit the same binary.
// The item list is an input too — the same file set previewing different items is
// a different package.
func previewKey(modPath string, contents []struct{ Path, Text string }, cases []caseChain, whitelist []string) string {
	h := sha256.New()
	// The generator's own shape is an input too: when it changes, every item it
	// described changes with it, and a stale binary would keep answering with the
	// old behaviour while the sources on disk looked fixed.
	fmt.Fprintf(h, "gen\x00%s\x00mod\x00%s\x00", previewSourceVersion, modPath)
	for _, c := range cases {
		fmt.Fprintf(h, "case\x00%d\x00%s\x00", c.Index, c.Node)
		for _, layer := range c.Layers {
			fmt.Fprintf(h, "\x00%d", layer)
		}
		fmt.Fprintf(h, "\x00")
	}
	for _, c := range contents {
		fmt.Fprintf(h, "file\x00%s\x00%s\x00", c.Path, c.Text)
	}
	for _, w := range whitelist {
		fmt.Fprintf(h, "wl\x00%s\x00", w)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// previewSourceVersion names the shape previewSource emits.
//
// Bump it whenever the generated file changes in a way that would compile
// differently: the package directory is the cache, and it holds the compiled
// binary as well as the source.
const previewSourceVersion = "3"

// previewModuleDir puts the module under the existing doctest cache, not in the
// project tree: a preview must never look like a doctest tree to discovery and
// must never show up in git status.
//
// It sits inside the project's mapping-gen root on purpose. That directory
// already carries the go.mod/go.sum a generated suite builds against: a vendor
// tree has no version tags, so every dependency is expressed there as an
// absolute `replace`. Reusing it means a preview resolves exactly what a doctest
// run would, instead of trying to reach the network for internal modules.
func previewModuleDir(modRoot string) (string, error) {
	mappingRoot, _, err := core.CacheMappingGenRoot(modRoot)
	if err != nil {
		return "", err
	}
	// One module for every preview of this project, with one package per item
	// key. A per-key module root would re-resolve the whole dependency graph on
	// the first preview of each item: measured at 49s for a second item, versus
	// 2.5s once the module is already known to the go command.
	return filepath.Join(mappingRoot, "preview"), nil
}

// renameModulePath replaces the module directive, leaving every requirement and
// replace untouched.
func renameModulePath(goMod, modulePath string) string {
	lines := strings.Split(goMod, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "module ") {
			lines[i] = "module " + modulePath
			break
		}
	}
	return strings.Join(lines, "\n")
}

// previewPackageDir is the per-item package inside the shared module.
func previewPackageDir(moduleDir, key string) string {
	return filepath.Join(moduleDir, key)
}

// buildPreview compiles the preview module without xgo.
//
// -mod=mod is what makes a freshly generated module usable: it has no go.sum of
// its own, and the project's checksums were copied in beside the sources.
func buildPreview(dir, binPath, overlay string, verbose bool, w interface{ Write([]byte) (int, error) }) error {
	// dir is the module root; the test package is the item directory under it.
	pkgArg := "./" + filepath.Base(filepath.Dir(binPath))
	args := []string{"test", "-mod=mod", "-c", "-o", binPath}
	// A vendor tree without per-module go.mod files needs the same overlay a
	// doctest run uses; without it module resolution fails on the first vendor
	// replace it cannot read.
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	args = append(args, pkgArg)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("preview build failed: %v\n%s", err, tail(string(out), 40))
	}
	if verbose && w != nil {
		w.Write(out)
	}
	return nil
}

// runPreview executes the compiled test binary once, for every item.
//
// The output directory is per run, not per item: the binary writes one file per
// item, which is what makes one process answer the whole tree.
func runPreview(binPath, outDir string, verbose bool, w interface{ Write([]byte) (int, error) }) error {
	cmd := exec.Command(binPath, "-test.run", "TestPreview", "-test.count=1")
	cmd.Dir = filepath.Dir(binPath)
	cmd.Env = append(os.Environ(), "DOCTEST_PREVIEW_OUT_DIR="+outDir)
	out, err := cmd.CombinedOutput()
	if verbose && w != nil {
		w.Write(out)
	}
	if err != nil {
		return fmt.Errorf("preview run failed: %v\n%s", err, tail(string(out), 40))
	}
	return nil
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func hasVendor(modRoot string) bool {
	st, err := os.Stat(filepath.Join(modRoot, "vendor"))
	return err == nil && st.IsDir()
}

// goModInfo is the subset of go.mod a preview module has to reproduce.
type goModInfo struct {
	requires  []string
	replaces  []string
	goVersion string
}

// absorbReplaces rewrites relative replace targets to absolute ones.
//
// The preview module lives in the cache, so a replace like `=> ./tools/etcd`
// would resolve against the cache directory and fail. Anything already absolute
// is left alone.
func (info *goModInfo) absorbReplaces(modRoot string) {
	out := make([]string, 0, len(info.replaces))
	for _, r := range info.replaces {
		// Format: `path [version] => target`
		arrow := strings.Index(r, "=>")
		if arrow < 0 {
			out = append(out, r)
			continue
		}
		left := strings.TrimSpace(r[:arrow])
		right := strings.TrimSpace(r[arrow+2:])
		right = absolutizeReplaceTarget(right, modRoot)
		out = append(out, left+" => "+right)
	}
	info.replaces = out
}

// absolutizeReplaceTarget resolves a relative filesystem replace target against
// the project root, leaving module@version targets untouched.
func absolutizeReplaceTarget(target, modRoot string) string {
	if target == "" {
		return target
	}
	// A versioned module target looks like `example.com/mod v1.2.3`; only a
	// path (no space) can be a filesystem location.
	if strings.Contains(target, " ") {
		return target
	}
	if filepath.IsAbs(target) {
		return target
	}
	if !strings.HasPrefix(target, "./") && !strings.HasPrefix(target, "../") {
		return target
	}
	return filepath.Join(modRoot, target)
}

// readGoMod copies requirements and replaces so the preview resolves the same
// versions the project does.
func readGoMod(path string) (*goModInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	info := &goModInfo{}
	inRequire := false
	inReplace := false
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "go "):
			info.goVersion = strings.TrimSpace(strings.TrimPrefix(t, "go "))
		case t == "require (":
			inRequire = true
		case t == "replace (":
			inReplace = true
		case t == ")":
			inRequire, inReplace = false, false
		case inRequire && t != "" && !strings.HasPrefix(t, "//"):
			info.requires = append(info.requires, t)
		case inReplace && t != "" && !strings.HasPrefix(t, "//"):
			info.replaces = append(info.replaces, t)
		case strings.HasPrefix(t, "replace "):
			info.replaces = append(info.replaces, strings.TrimSpace(strings.TrimPrefix(t, "replace ")))
		}
	}
	return info, nil
}
