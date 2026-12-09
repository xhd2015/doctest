package preview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree lays out a self-contained module with one doctest tree, so a batch
// preview can be built and run for real: the point of the batch is a link, and a
// link cannot be faked.
//
// The Setups declare `d any` rather than `*session.Doctest` on purpose: the
// generated call is `setupN(t, nil, &req)`, so any nil-able parameter type works,
// and this tree then needs no dependency beyond the standard library.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	base := map[string]string{
		"go.mod": "module example.com/previewbatch\n\ngo 1.21\n",
		"test/doctests/Pay/DOCTEST.md": "" +
			"# Pay\n\n```go\ntype Request struct {\n\tValue string\n}\n```\n",
		"test/doctests/Pay/SETUP.md": "" +
			"# Base\n\n```go\nconst base = \"root\"\n\nfunc Setup(t *testing.T, d any, req *Request) error {\n\treq.Value = base\n\treturn nil\n}\n```\n",
		"test/doctests/Pay/1.a/SETUP.md": "" +
			"# A\n\n```go\nfunc Setup(t *testing.T, d any, req *Request) error {\n\treq.Value = base + \"-a\"\n\treturn nil\n}\n```\n",
		"test/doctests/Pay/1.b/SETUP.md": "" +
			"# B\n\n```go\nfunc Setup(t *testing.T, d any, req *Request) error {\n\treq.Value = base + \"-b\"\n\treturn nil\n}\n```\n",
	}
	if files == nil {
		files = map[string]string{}
	}
	for name, text := range base {
		files[name] = text
	}
	for name, text := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func requestValue(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var out struct {
		Value string
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("request is not JSON: %v (%s)", err, raw)
	}
	return out.Value
}

// TestRunTreesGivesEveryItemItsOwnRequest is the whole point of the batch: one
// build, one run, and each item still answers with its own world.
//
// A naive share would have been to run one chain once: then every item of a tree
// reports the same Request, which is the bug this test names.
func TestRunTreesGivesEveryItemItsOwnRequest(t *testing.T) {
	tree := filepath.Join(writeTree(t, nil), "test/doctests/Pay")

	res, err := RunTrees(TreeOptions{TreeRoot: tree, Nodes: []string{"", "1.a", "1.b"}})
	if err != nil {
		t.Fatalf("RunTrees: %v", err)
	}
	if len(res.Nodes) != 3 {
		t.Fatalf("got %d results, want 3", len(res.Nodes))
	}
	for i, want := range []string{"root", "root-a", "root-b"} {
		if res.Nodes[i].Error != "" {
			t.Fatalf("item %d failed: %s", i, res.Nodes[i].Error)
		}
		if got := requestValue(t, res.Nodes[i].Request); got != want {
			t.Fatalf("item %s = %q, want %q", res.Nodes[i].Node, got, want)
		}
	}
	// The root's constant is one declaration however many items read it.
	if got := strings.Count(sourceOf(t, tree, res.ModuleDir), `const base = "root"`); got != 1 {
		t.Fatalf("the shared root declaration appears %d times, want 1", got)
	}
}

// sourceOf reads the generated package back, so an assertion about the generated
// shape is about the bytes the go command saw.
func sourceOf(t *testing.T, tree, moduleDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleDir, "preview_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRunTreesIsolatesAFailingItem keeps one broken file from sinking its
// siblings: a tree of fifty items must not be all-or-nothing.
func TestRunTreesIsolatesAFailingItem(t *testing.T) {
	tree := filepath.Join(writeTree(t, map[string]string{
		"test/doctests/Pay/2.bad/SETUP.md": "# Bad\n\n```go\nfunc Setup(t *testing.T, d any, req *Request) error {\n\tthis is not go\n}\n```\n",
	}), "test/doctests/Pay")

	res, err := RunTrees(TreeOptions{TreeRoot: tree, Nodes: []string{"1.a", "2.bad"}})
	if err != nil {
		t.Fatalf("RunTrees: %v", err)
	}
	if res.Nodes[0].Error != "" || requestValue(t, res.Nodes[0].Request) != "root-a" {
		t.Fatalf("the healthy item lost its Request: %+v", res.Nodes[0])
	}
	if res.Nodes[1].Error == "" {
		t.Fatalf("the broken item reported success")
	}
	if !strings.Contains(res.Nodes[1].Error, "2.bad") {
		t.Fatalf("the failure does not name the file: %s", res.Nodes[1].Error)
	}
}

// TestRunTreesReusesTheBuiltBinary pins the cache: a second look at an unchanged
// tree must not link again, which is what makes reopening the page cheap.
func TestRunTreesReusesTheBuiltBinary(t *testing.T) {
	tree := filepath.Join(writeTree(t, nil), "test/doctests/Pay")
	first, err := RunTrees(TreeOptions{TreeRoot: tree, Nodes: []string{"1.a"}})
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if first.Cached {
		t.Fatalf("the first preview reported a cached binary")
	}
	second, err := RunTrees(TreeOptions{TreeRoot: tree, Nodes: []string{"1.a"}})
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if !second.Cached {
		t.Fatalf("the second preview linked again")
	}
	if requestValue(t, second.Nodes[0].Request) != "root-a" {
		t.Fatalf("the cached binary answered with a different Request")
	}
}

// TestRunIsTheOneItemCaseOfRunTrees: a single-item capture and a tree batch must
// agree about what a chain means, or the Request tab would show one world and the
// batch another.
func TestRunIsTheOneItemCaseOfRunTrees(t *testing.T) {
	tree := filepath.Join(writeTree(t, nil), "test/doctests/Pay")
	single, err := Run(Options{TreeRoot: tree, Node: "1.b"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := requestValue(t, single.Request); got != "root-b" {
		t.Fatalf("Run = %q, want root-b", got)
	}
	if len(single.SetupChain) != 2 {
		t.Fatalf("chain = %v, want the root and the item", single.SetupChain)
	}
}

func TestNormalizeNodesKeepsOrderAndDropsDuplicates(t *testing.T) {
	got := normalizeNodes([]string{"1.a", "1.a", "", "/2.b/", "."})
	want := []string{"1.a", "", "2.b"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if got := normalizeNodes(nil); len(got) != 1 || got[0] != "" {
		t.Fatalf("an empty list must mean the tree's root, got %v", got)
	}
}
