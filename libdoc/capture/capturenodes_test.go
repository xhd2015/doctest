package capture

import (
	"github.com/xhd2015/doctest/libdoc/core"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// writeNodeTree lays down a tree that exercises the shapes CaptureNode must
// handle: a root that sets a request field, a branch with no files of its own
// (only its children), and a leaf that adds to the chain.
func writeNodeTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dep, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod":     "module example.com/capturenodes\n\ngo 1.25.0\n\nrequire github.com/xhd2015/doctest v0.0.0\nreplace github.com/xhd2015/doctest => " + dep + "\n",
		"DOCTEST.md": "# Doctest\n\n```go\ntype Request struct { From string }\ntype Response struct{}\nfunc Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { t.Fatal(\"capture must not Run\"); return nil, nil }\n```\n",
		"SETUP.md":   "# Setup\n\n```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error {\n\treq.From = \"root\"\n\treturn nil\n}\n```\n",
		// A leaf under the branch, so "group" is a pure grouping directory: it
		// owns no SETUP.md and no ASSERT.md, exactly like a tree row that only
		// groups cases in the UI.
		"group/inner/ASSERT.md": "# Assert\n\n```go\nfunc Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {}\n```\n",
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestCaptureNodeReturnsOnlyTheTargetLevel locks the shape the UI depends on:
// one item means one result, never the whole tree.
func TestCaptureNodeReturnsOnlyTheTargetLevel(t *testing.T) {
	root := writeNodeTree(t)
	// The leaf sits under "group/inner"; asking for it must not also produce
	// the root or the grouping directory.
	result, err := CaptureNode(root, "group/inner", Options{})
	if err != nil {
		t.Fatalf("CaptureNode: %v", err)
	}
	if result == nil || result.Snapshot == nil {
		t.Fatal("no snapshot returned")
	}
	if got := result.Snapshot.Node; got != "group/inner" {
		t.Fatalf("node = %q, want the requested level", got)
	}
	// The chain is what the level inherits, root first.
	wantSetup := []string{"SETUP.md"}
	if got := result.Snapshot.Setup; len(got) != len(wantSetup) || got[0] != wantSetup[0] {
		t.Fatalf("setup chain = %v, want %v", got, wantSetup)
	}
	if result.Snapshot.Error != "" {
		t.Fatalf("capture failed: %s", result.Snapshot.Error)
	}
	if !strings.Contains(string(result.Snapshot.Request), `"root"`) {
		t.Fatalf("request = %s, want the value the inherited chain set", result.Snapshot.Request)
	}
}

// TestCaptureNodeGroupingBranchWithoutOwnSetup proves a branch that declares
// nothing of its own is still capturable, and reports the inherited chain.
// DiscoverNodes would omit this directory entirely, which is why CaptureNode
// walks the path instead.
func TestCaptureNodeGroupingBranchWithoutOwnSetup(t *testing.T) {
	root := writeNodeTree(t)
	result, err := CaptureNode(root, "group", Options{})
	if err != nil {
		t.Fatalf("CaptureNode: %v", err)
	}
	if result.Snapshot.Node != "group" {
		t.Fatalf("node = %q", result.Snapshot.Node)
	}
	if len(result.Snapshot.Setup) != 1 || result.Snapshot.Setup[0] != "SETUP.md" {
		t.Fatalf("setup chain = %v, want only the inherited root SETUP.md", result.Snapshot.Setup)
	}
	if !strings.Contains(string(result.Snapshot.Request), `"root"`) {
		t.Fatalf("request = %s, want the ancestor-produced request", result.Snapshot.Request)
	}
}

// TestCaptureNodeLeavesProcessEnvAlone guards the in-process contract: the host
// process must look unchanged after a capture, so a server can never leak
// capture mode into unrelated work.
func TestCaptureNodeLeavesProcessEnvAlone(t *testing.T) {
	root := writeNodeTree(t)
	for _, key := range []string{"DOCTEST_CAPTURE", "DOCTEST_CAPTURE_OUT"} {
		t.Setenv(key, "")
	}
	before := map[string]string{}
	for _, key := range []string{"DOCTEST_CAPTURE", "DOCTEST_CAPTURE_OUT"} {
		before[key] = os.Getenv(key)
	}
	if _, err := CaptureNode(root, "group/inner", Options{}); err != nil {
		t.Fatalf("CaptureNode: %v", err)
	}
	for key, want := range before {
		if got := os.Getenv(key); got != want {
			t.Fatalf("%s = %q after capture, want %q", key, got, want)
		}
	}
}

// TestCaptureNodeConcurrentNodesDoNotShareWorkDir runs two captures at once.
// With a PID-derived work directory one call would delete the other's tree
// mid-run; this asserts each keeps its own snapshot.
func TestCaptureNodeConcurrentNodesDoNotShareWorkDir(t *testing.T) {
	root := writeNodeTree(t)
	nodes := []string{"group", "group/inner"}
	results := make([]*Result, len(nodes))
	errs := make([]error, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			results[i], errs[i] = CaptureNode(root, node, Options{})
		}(i, node)
	}
	wg.Wait()
	for i, node := range nodes {
		if errs[i] != nil {
			t.Fatalf("%s: %v", node, errs[i])
		}
		if results[i] == nil || results[i].Snapshot == nil {
			t.Fatalf("%s: no snapshot", node)
		}
		if got := results[i].Snapshot.Node; got != node {
			t.Fatalf("snapshot node = %q, want %q (work dirs were shared)", got, node)
		}
		if results[i].Snapshot.Error != "" {
			t.Fatalf("%s: capture failed: %s", node, results[i].Snapshot.Error)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(root, ".doctest-capture", "run-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("work dirs left behind: %v", leftovers)
	}
}

// TestCaptureNodeKeepsScratchOutOfTheTree locks the fix for the transient 400s:
// the synthetic tree carries a DOCTEST.md, so a work dir inside the captured
// tree makes every concurrent reader of that tree see a phantom one.
func TestCaptureNodeKeepsScratchOutOfTheTree(t *testing.T) {
	root := writeNodeTree(t)
	if _, err := CaptureNode(root, "group/inner", Options{}); err != nil {
		t.Fatalf("CaptureNode: %v", err)
	}
	// Nothing may be left inside the tree being captured.
	if _, err := os.Stat(filepath.Join(root, ".doctest-capture")); !os.IsNotExist(err) {
		t.Fatalf("scratch directory was created inside the captured tree: %v", err)
	}
	// Nor inside any of its levels.
	if _, err := os.Stat(filepath.Join(root, "group", ".doctest-capture")); !os.IsNotExist(err) {
		t.Fatalf("scratch directory was created inside a tree level: %v", err)
	}
}

// TestCaptureNodeScratchUnderModuleRoot keeps the location explicit: capture
// shares the module-root scratch area with CaptureRoots, so discovery of the
// captured tree never walks it.
func TestCaptureNodeScratchUnderModuleRoot(t *testing.T) {
	root := writeNodeTree(t)
	modRoot, _, ok := core.FindModuleRoot(root)
	if !ok {
		t.Skip("fixture has no module root")
	}
	if _, err := CaptureNode(root, "group", Options{Keep: true}); err != nil {
		t.Fatalf("CaptureNode: %v", err)
	}
	entries, err := filepath.Glob(filepath.Join(modRoot, ".doctest-capture", "run-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no scratch directory under the module root")
	}
	// Keep=true asks to retain it; cleanup is explicit so the fixture does not
	// leak into the shared module root.
	t.Cleanup(func() {
		for _, dir := range entries {
			_ = os.RemoveAll(dir)
		}
		_ = os.Remove(filepath.Join(modRoot, ".doctest-capture"))
	})
}
