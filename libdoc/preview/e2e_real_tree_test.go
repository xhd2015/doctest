package preview

import (
	"os"
	"strings"
	"testing"
)

// TestPreviewRealTree builds and runs a preview for a real checkout.
//
// It is opt-in because it compiles the project: DOCTEST_PREVIEW_E2E_TREE names
// the tree (the directory holding DOCTEST.md) and DOCTEST_PREVIEW_E2E_NODES a
// comma-separated list of items to preview. A chain where two layers declare
// Setup used to fail here with "Setup redeclared in this block".
func TestPreviewRealTree(t *testing.T) {
	tree := os.Getenv("DOCTEST_PREVIEW_E2E_TREE")
	if tree == "" {
		t.Skip("set DOCTEST_PREVIEW_E2E_TREE to a doctest tree to run this")
	}
	nodes := strings.Split(os.Getenv("DOCTEST_PREVIEW_E2E_NODES"), ",")
	for _, node := range nodes {
		node = strings.TrimSpace(node)
		t.Run("node="+node, func(t *testing.T) {
			res, err := Run(Options{TreeRoot: tree, Node: node})
			if err != nil {
				t.Fatalf("preview failed: %v", err)
			}
			if len(res.Request) == 0 {
				t.Fatalf("preview produced no Request")
			}
			if len(res.SetupChain) < 2 {
				t.Fatalf("expected a multi-layer chain, got %v", res.SetupChain)
			}
			t.Logf("chain=%v request=%s", res.SetupChain, res.Request)
		})
	}
}
