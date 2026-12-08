package capture

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/doctest/libdoc/build"
	"github.com/xhd2015/doctest/libdoc/core"
	"github.com/xhd2015/doctest/libdoc/nodedata"
)

// CaptureNode captures exactly one level of one tree and returns that single
// level. It is the in-process entry: `doctest data` still walks a whole tree
// through CaptureRoots, but a caller that only wants one item's Request must
// not pay for — or publish — every other level.
//
// One writeTree plus one build.TestWithStats is one item. The synthetic tree
// carries the node's inherited SETUP.md chain, so a branch that declares no
// Setup of its own still captures the Request its ancestors produce: Run never
// runs, and the request slot is whatever the chain left in `req`.
//
// Node is built from the tree's own directories, never from DiscoverNodes:
// discovery reports directories that carry SETUP.md or ASSERT.md, so a pure
// grouping branch (no files of its own) would be missing from it while the
// scenario tree shows it as a selectable row.
func CaptureNode(root, node string, opts Options) (*Result, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(absRoot, "DOCTEST.md")); err != nil {
		return nil, fmt.Errorf("%s is not a doctest tree (no DOCTEST.md)", absRoot)
	}
	cleanNode := filepath.ToSlash(filepath.Clean(strings.TrimPrefix(node, "/")))
	if cleanNode == "." || cleanNode == "" {
		cleanNode = ""
	}
	if strings.HasPrefix(cleanNode, "../") {
		return nil, fmt.Errorf("node %q is outside the tree", node)
	}
	if cleanNode != "" {
		info, err := os.Stat(filepath.Join(absRoot, filepath.FromSlash(cleanNode)))
		if err != nil {
			return nil, fmt.Errorf("node %q not found: %w", cleanNode, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("node %q is not a directory", cleanNode)
		}
	}

	chain, err := nodeSetupChain(absRoot, cleanNode)
	if err != nil {
		return nil, err
	}
	doctestMD, err := os.ReadFile(filepath.Join(absRoot, "DOCTEST.md"))
	if err != nil {
		return nil, err
	}

	// Never inside the tree being captured. The synthetic tree carries its own
	// DOCTEST.md, so a work dir under absRoot makes the tree's own discovery
	// (and any concurrent reader walking it) see a phantom tree. CaptureRoots
	// has always used the module root; this matches it.
	workParent, _, ok := core.FindModuleRoot(absRoot)
	if !ok {
		workParent = absRoot
	}
	outDir, cleanup, err := newNodeWorkDir(workParent, opts.Keep)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	treeDir := filepath.Join(outDir, "tree")
	snapshotDir := filepath.Join(outDir, "snapshot")
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		return nil, err
	}
	n := Node{Path: cleanNode, Setup: chain}
	if err := writeTree(treeDir, absRoot, n, doctestMD); err != nil {
		return nil, err
	}

	var stdout, stderr bytes.Buffer
	var out io.Writer = &stdout
	var errOut io.Writer = &stderr
	if opts.W != nil {
		out = &synchronizedWriter{writer: io.MultiWriter(&stdout, opts.W)}
		errOut = &synchronizedWriter{writer: io.MultiWriter(&stderr, opts.W)}
	}
	stats, runErr := build.TestWithStats(treeDir, core.Options{
		Capture:     true,
		CaptureOut:  snapshotDir,
		CaptureEnv:  opts.ExtraEnv,
		Count:       1,
		Verbose:     opts.Verbose,
		RemoveTemp:  false,
		Stdout:      out,
		Stderr:      errOut,
		SuppressResultSummary: true,
	})

	snap, readErr := nodedata.ReadFile(filepath.Join(snapshotDir, "snapshot.json"))
	if readErr == nil && runErr != nil {
		snap.Error = captureFailureWithCause(stderr.String()+"\n"+stdout.String(), runErr)
	}
	if readErr != nil {
		snap = &nodedata.Snapshot{Node: cleanNode, Setup: append([]string(nil), chain...)}
		output := stderr.String() + "\n" + stdout.String()
		if runErr == nil {
			// The suite ran but wrote no snapshot: report the run, not a bare
			// read error, so the UI shows what actually happened.
			runErr = fmt.Errorf("capture produced no snapshot (%d cases run): %w", stats.Total, readErr)
		}
		snap.Error = captureFailureWithCause(output, runErr)
	}
	snap.Setup = append([]string(nil), chain...)
	return &Result{Snapshot: snap}, nil
}

// nodeSetupChain lists the SETUP.md files that apply to node, root first, as
// tree-relative paths. Walking the directories rather than discovering nodes
// keeps a grouping branch — which owns no SETUP.md but inherits its parents' —
// capturable.
func nodeSetupChain(absRoot, node string) ([]string, error) {
	chain := make([]string, 0, strings.Count(node, "/")+1)
	parts := []string{}
	if node != "" {
		parts = strings.Split(node, string(filepath.Separator))
		if !strings.Contains(node, string(filepath.Separator)) {
			parts = strings.Split(node, "/")
		}
	}
	current := absRoot
	rel := ""
	addSetup := func() error {
		name := filepath.Join(current, "SETUP.md")
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("not a regular doctest file: %s", name)
		}
		if rel == "" {
			chain = append(chain, "SETUP.md")
		} else {
			chain = append(chain, filepath.ToSlash(filepath.Join(rel, "SETUP.md")))
		}
		return nil
	}
	if err := addSetup(); err != nil {
		return nil, err
	}
	for _, part := range parts {
		current = filepath.Join(current, part)
		rel = filepath.ToSlash(filepath.Join(rel, part))
		if err := addSetup(); err != nil {
			return nil, err
		}
	}
	return chain, nil
}

// newNodeWorkDir makes a directory this call alone owns.
//
// A PID-derived name is not enough: an in-process caller can capture two nodes
// at the same time, and both would share the directory and delete each other's
// files. The counter plus a unique suffix makes concurrent calls independent.
func newNodeWorkDir(modRoot string, keep bool) (string, func(), error) {
	base := filepath.Join(modRoot, ".doctest-capture")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp(base, "run-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if keep {
			return
		}
		_ = os.RemoveAll(dir)
		// Only succeeds when no concurrent capture is using the parent, so a
		// parallel run never loses its own directory to this one.
		_ = os.Remove(base)
	}
	return dir, cleanup, nil
}

// captureFailureWithCause keeps the runner output and appends the exit reason.
// The tail alone can be all generation chatter, which hides the one line that
// says what actually failed.
func captureFailureWithCause(output string, runErr error) string {
	failure := captureFailure(output, runErr)
	if runErr == nil {
		return failure
	}
	cause := strings.TrimSpace(runErr.Error())
	if cause == "" || strings.Contains(failure, cause) {
		return failure
	}
	return failure + "\n---\n" + cause
}
