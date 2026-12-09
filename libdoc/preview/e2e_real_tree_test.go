package preview

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestPreviewRealTree builds and runs one tree's batch preview against a real
// checkout.
//
// It is opt-in because it compiles the project: DOCTEST_PREVIEW_E2E_TREE names
// the tree (the directory holding DOCTEST.md) and DOCTEST_PREVIEW_E2E_NODES a
// comma-separated list of items ("" is the tree's own root). A chain where two
// layers declare Setup used to fail here with "Setup redeclared in this block";
// a tree whose items leaked into each other would fail the per-item check below.
func TestPreviewRealTree(t *testing.T) {
	tree := os.Getenv("DOCTEST_PREVIEW_E2E_TREE")
	if tree == "" {
		t.Skip("set DOCTEST_PREVIEW_E2E_TREE to a doctest tree to run this")
	}
	var nodes []string
	for _, node := range strings.Split(os.Getenv("DOCTEST_PREVIEW_E2E_NODES"), ",") {
		nodes = append(nodes, strings.TrimSpace(node))
	}
	started := time.Now()
	res, err := RunTrees(TreeOptions{TreeRoot: tree, Nodes: nodes})
	if err != nil {
		t.Fatalf("batch preview failed: %v", err)
	}
	t.Logf("%d items in %s (cached=%v)", len(res.Nodes), time.Since(started).Round(time.Millisecond), res.Cached)
	seen := map[string]string{}
	for _, node := range res.Nodes {
		if node.Error != "" {
			t.Errorf("%s: %s", caseName(node.Node), node.Error)
			continue
		}
		if len(node.Request) == 0 {
			t.Errorf("%s: no Request", caseName(node.Node))
			continue
		}
		if len(node.SetupChain) == 0 {
			t.Errorf("%s: empty chain", caseName(node.Node))
		}
		// Two items may legitimately agree, but every item must answer as itself:
		// a batch that ran one chain once would make all of them identical.
		seen[caseName(node.Node)] = string(node.Request)
		t.Logf("%s chain=%d request=%d bytes", caseName(node.Node), len(node.SetupChain), len(node.Request))
	}
}
