// Package capture turns a doctest tree into per-level data snapshots.
//
// A doctest tree already says what each level declares (its SETUP.md chain);
// capture makes that visible. For every directory that carries a SETUP.md it
// builds a throwaway copy of the tree whose leaf is that directory, runs it
// through the ordinary doctest runner with capture switched on (the generated
// test stops after the setup chain), and reads the JSON back.
//
// Running through the ordinary runner is deliberate: the tree's module,
// test.config.json (pre_test, mock_rules, xgo instrumentation) and build cache
// are exactly what make a setup chain executable. A private go test invocation
// would drift from `doctest test` and quietly capture a different world.
package capture

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/xhd2015/doctest/libdoc/core"
	"github.com/xhd2015/doctest/libdoc/nodedata"
	"github.com/xhd2015/doctest/libdoc/build"
)

// Node is one directory of the tree that declares data.
type Node struct {
	// Path is the tree-relative directory, "" for the root.
	Path string

	// Setup is the SETUP.md chain that applies to this node, root first, as
	// tree-relative paths.
	Setup []string
}

// Result is one captured level, already compared with its parent.
type Result struct {
	Snapshot *nodedata.Snapshot `json:"snapshot"`
	Diff     *nodedata.Diff     `json:"diff,omitempty"`
	// Specs are the spec documents this level claims to verify, from the
	// ASSERT.md frontmatter (datamock's verifies: convention).
	Specs []SpecRef `json:"specs,omitempty"`
}

// DiscoverNodes lists levels carrying SETUP.md and all ASSERT.md leaves, root first.
//
// A directory may be both a leaf and the parent of deeper levels (doctest
// allows a parent leaf), so the walk keeps descending. Fixture directories are
// skipped by name (testdata, vendor, dot directories).
func DiscoverNodes(root string) ([]Node, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(root, "DOCTEST.md")); err != nil {
		return nil, fmt.Errorf("%s is not a doctest tree (no DOCTEST.md)", root)
	}

	var nodes []Node
	var walk func(dir, rel string, chain []string) error
	walk = func(dir, rel string, chain []string) error {
		if rel != "" {
			if _, err := os.Stat(filepath.Join(dir, "DOCTEST.md")); err == nil {
				return nil // a nested root is an independent tree
			}
		}
		next := chain
		hasSetup := false
		if _, err := os.Stat(filepath.Join(dir, "SETUP.md")); err == nil {
			hasSetup = true
			next = append(append([]string(nil), chain...), joinRel(rel, "SETUP.md"))
		}
		_, assertErr := os.Stat(filepath.Join(dir, "ASSERT.md"))
		if hasSetup || assertErr == nil {
			nodes = append(nodes, Node{Path: rel, Setup: next})
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || skipDir(name) {
				continue
			}
			if err := walk(filepath.Join(dir, name), joinRel(rel, name), next); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root, "", nil); err != nil {
		return nil, err
	}
	// The root is always a level, even without a SETUP.md: it anchors the tree
	// and makes "this level declares nothing" visible instead of absent.
	if len(nodes) == 0 || nodes[0].Path != "" {
		nodes = append([]Node{{Path: ""}}, nodes...)
	}
	sort.SliceStable(nodes, func(i, j int) bool { return nodes[i].Path < nodes[j].Path })
	return nodes, nil
}

func skipDir(name string) bool {
	switch name {
	case "testdata", "vendor", "node_modules", ".git", ".doctest-capture":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func joinRel(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// Options tunes a capture run.
type Options struct {
	// Keep leaves the temporary tree on disk for debugging.
	Keep bool

	// Verbose streams the runner output of every node to W as it is produced.
	Verbose bool

	// W is the progress writer; nil discards progress.
	W io.Writer

	// ExtraEnv are KEY=value overrides for the child go test of every capture
	// (for example GOTOOLCHAIN chosen from the project's go constraints). They
	// reach the child through core.Options.CaptureEnv, never os.Setenv.
	ExtraEnv []string
}

// RootResult is one tree's capture outcome.
//
// A tree that cannot be captured at all (not a module, no DOCTEST.md, a broken
// root document) is reported with Error instead of aborting the batch: with
// `doctest data ./...`, one bad tree must not hide the other nine.
type RootResult struct {
	// Root is the absolute tree root.
	Root string `json:"root"`

	// Error is set when this tree produced no nodes at all.
	Error string `json:"error,omitempty"`

	// Nodes are the captured levels, root level first.
	Nodes []Result `json:"nodes"`
}

// Capture runs every node of one tree and returns one result per level,
// parent-linked.
func Capture(root string, opts Options) ([]Result, error) {
	roots, err := CaptureRoots([]string{root}, opts)
	if err != nil {
		return nil, err
	}
	return roots[0].Nodes, nil
}

// CaptureRoots captures several trees, sharing one throwaway work directory per
// module root.
//
// Sharing matters: the work directory is created and removed per call, so N
// sequential Capture calls would keep deleting each other's tree.
func CaptureRoots(roots []string, opts Options) ([]RootResult, error) {
	workDirs := make(map[string]string) // module root → work dir
	cleanups := make(map[string]bool)

	results := make([]RootResult, 0, len(roots))
	for i, root := range roots {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			results = append(results, RootResult{Root: root, Error: err.Error()})
			continue
		}
		modRoot, _, ok := core.FindModuleRoot(absRoot)
		if !ok {
			results = append(results, RootResult{Root: absRoot, Error: "not inside a Go module"})
			continue
		}
		work, ok := workDirs[modRoot]
		if !ok {
			// A unique directory per call: an in-process caller may capture
			// several trees at once, and a PID-derived name would let them
			// delete each other's files.
			// Scratch lives in doctest's own cache, never in the project tree: a
			// synthetic tree carries a DOCTEST.md, so a work dir under the module
			// would show up in git status and confuse tree discovery.
			scratch, mkErr := captureScratchDir(modRoot)
			if mkErr != nil {
				return nil, mkErr
			}
			work, err = os.MkdirTemp(scratch, "run-")
			if err != nil {
				return nil, err
			}
			workDirs[modRoot] = work
			if !opts.Keep && !cleanups[modRoot] {
				cleanups[modRoot] = true
				// Another capture may be using a different run directory under
				// the same module. Remove only this call's own files.
				ownWork := work
				defer func() {
					_ = os.RemoveAll(ownWork)
					_ = os.Remove(filepath.Dir(ownWork)) // only succeeds when empty
				}()
			}
		}
		nodes, err := captureOne(absRoot, filepath.Join(work, fmt.Sprintf("%02d-%s", i, slug(baseName(absRoot)))), opts)
		if err != nil {
			results = append(results, RootResult{Root: absRoot, Error: err.Error()})
			continue
		}
		results = append(results, RootResult{Root: absRoot, Nodes: nodes})
	}
	return results, nil
}

func baseName(p string) string { return filepath.Base(p) }

// captureOne captures every level of one tree into work.
func captureOne(root, work string, opts Options) ([]Result, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	nodes, err := DiscoverNodes(root)
	if err != nil {
		return nil, err
	}
	modRoot, _, _ := core.FindModuleRoot(root)

	doctestMD, err := os.ReadFile(filepath.Join(root, "DOCTEST.md"))
	if err != nil {
		return nil, err
	}

	var results []Result
	for i, n := range nodes {
		dir := filepath.Join(work, fmt.Sprintf("level-%02d-%s", i, slug(n.Path)))
		if err := writeTree(dir, root, n, doctestMD); err != nil {
			return nil, err
		}
		// One output directory per level: the generated test writes exactly one
		// snapshot.json, so the driver never has to guess a file name.
		outDir := filepath.Join(dir, ".capture-out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, err
		}
		var stdout, stderr bytes.Buffer
		var out, errOut io.Writer = &stdout, &stderr
		if opts.Verbose {
			if opts.W != nil {
				fmt.Fprintf(opts.W, "capture %s\n", displayPath(n.Path))
				stream := &synchronizedWriter{writer: opts.W}
				out, errOut = io.MultiWriter(&stdout, stream), io.MultiWriter(&stderr, stream)
			}
		}
		// Same build pipeline `doctest test` uses (project test.config.json,
		// pre_test hooks, xgo instrumentation), reached in-process so a host
		// server does not inherit a CLI session's SIGINT handler. The snapshot
		// directory travels on Options, never the process environment.
		_, runErr := build.TestWithStats(dir, core.Options{
			Capture:               true,
			CaptureOut:            outDir,
			CaptureEnv:            opts.ExtraEnv,
			Count:                 1,
			Verbose:               opts.Verbose,
			Stdout:                out,
			Stderr:                errOut,
			SuppressResultSummary: true,
		})
		output := stderr.String() + "\n" + stdout.String()
		snap, readErr := nodedata.ReadFile(filepath.Join(outDir, "snapshot.json"))
		if readErr == nil && runErr != nil {
			snap.Error = captureFailure(output, runErr)
		}
		if readErr != nil {
			snap = &nodedata.Snapshot{Node: n.Path, Setup: n.Setup}
			snap.Error = captureFailure(output, runErr)
		}
		// Synthetic capture paths may include directories without SETUP.md;
		// publish the actual discovered chain, not guessed filenames.
		snap.Setup = append([]string(nil), n.Setup...)
		if opts.W != nil {
			fmt.Fprintf(opts.W, "  %s\n", displayPath(n.Path))
		}
		levelDir := root
		if n.Path != "" {
			levelDir = filepath.Join(root, filepath.FromSlash(n.Path))
		}
		results = append(results, Result{Snapshot: snap, Specs: loadSpecs(modRoot, root, levelDir)})
	}

	linkParents(results)
	return results, nil
}

// The runner may write stdout and stderr from different goroutines.
type synchronizedWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

func (w *synchronizedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

// The runner's first line is only its doctest banner, not the failure. Preserve
// the tail where compiler diagnostics and test failures appear, with a bound.
func captureFailure(output string, runErr error) string {
	const limit = 64 << 10
	output = strings.TrimSpace(output)
	if len(output) > limit {
		output = "[earlier output truncated]\n" + output[len(output)-limit:]
	}
	if output == "" && runErr != nil {
		return runErr.Error()
	}
	if output == "" {
		return "capture did not produce a snapshot"
	}
	return output
}

// linkParents fills Diff on every result by comparing it with the nearest
// ancestor that was captured before it.
func linkParents(results []Result) {
	byPath := make(map[string]*Result, len(results))
	for i := range results {
		byPath[results[i].Snapshot.Node] = &results[i]
	}
	for i := range results {
		r := &results[i]
		if r.Snapshot.Node == "" {
			continue
		}
		path := parentOf(r.Snapshot.Node)
		parent, ok := byPath[path]
		for !ok && path != "" {
			path = parentOf(path)
			parent, ok = byPath[path]
		}
		if !ok {
			continue
		}
		d, err := nodedata.CompareSnapshots(parent.Snapshot, r.Snapshot)
		if err != nil {
			continue
		}
		r.Diff = d
	}
}

func parentOf(node string) string {
	if node == "" {
		return ""
	}
	i := strings.LastIndex(node, "/")
	if i < 0 {
		return ""
	}
	return node[:i]
}

// writeTree materialises one capture tree: the root DOCTEST.md, the node's
// SETUP.md chain, and a synthetic ASSERT.md so the runner sees an ordinary
// leaf. The assert never runs (capture stops before Run/Assert).
func writeTree(dir, root string, n Node, doctestMD []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "DOCTEST.md"), doctestMD, 0o644); err != nil {
		return err
	}
	for _, rel := range n.Setup {
		src := filepath.Join(root, filepath.FromSlash(rel))
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
	}
	leafDir := dir
	if n.Path != "" {
		leafDir = filepath.Join(dir, filepath.FromSlash(n.Path))
	}
	if err := os.MkdirAll(leafDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(leafDir, "ASSERT.md"), []byte(syntheticAssert), 0o644)
}

const syntheticAssert = "# Capture\n\n```go\n" +
	"import (\n\t\"testing\"\n\n\t\"github.com/xhd2015/doctest/session\"\n)\n\n" +
	"func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {}\n```\n"

// captureScratchDir is the per-module scratch area for a capture run, under
// doctest's cache directory.
func captureScratchDir(modRoot string) (string, error) {
	cache, err := core.CacheHome()
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(modRoot)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "doctest", "capture-scratch", filepath.ToSlash(abs))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func slug(p string) string {
	if p == "" {
		return "root"
	}
	s := strings.ReplaceAll(p, "/", "-")
	return strings.ReplaceAll(s, "@", "-")
}

func displayPath(p string) string {
	if p == "" {
		return ". (root)"
	}
	return p
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
