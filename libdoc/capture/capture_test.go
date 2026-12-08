package capture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xhd2015/doctest/libdoc/nodedata"
)

func TestDiscoverNodes(t *testing.T) {
	nodes, err := DiscoverNodes("../../tests/leveldata")
	if err != nil {
		t.Fatalf("DiscoverNodes: %v", err)
	}
	var got []string
	for _, n := range nodes {
		got = append(got, n.Path)
	}
	want := []string{"", "1.a", "1.a/1.b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("nodes = %v, want %v", got, want)
	}
	if got, want := nodes[2].Setup, []string{"SETUP.md", "1.a/SETUP.md", "1.a/1.b/SETUP.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

func TestDiscoverNodesRejectsNonTree(t *testing.T) {
	if _, err := DiscoverNodes("."); err == nil {
		t.Fatal("expected error for a directory without DOCTEST.md")
	}
}

func TestDiscoverNodesIncludesLeafWithoutSetupAndSkipsNestedTree(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"DOCTEST.md", "group/one/ASSERT.md", "nested/DOCTEST.md", "nested/leaf/ASSERT.md"} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := DiscoverNodes(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Path != "" || nodes[1].Path != "group/one" {
		t.Fatalf("nodes = %+v", nodes)
	}
}

func TestLinkParentsUsesNearestCapturedAncestor(t *testing.T) {
	results := []Result{
		{Snapshot: &nodedata.Snapshot{Node: "", Data: json.RawMessage(`{"value":1}`)}},
		{Snapshot: &nodedata.Snapshot{Node: "branch/leaf", Data: json.RawMessage(`{"value":2}`)}},
	}
	linkParents(results)
	if results[1].Diff == nil || len(results[1].Diff.Changes) != 1 {
		t.Fatalf("diff = %+v", results[1].Diff)
	}
}

func TestCaptureLeafWithoutSetupUsesInheritedRequest(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":                "module example.com/capture\n\ngo 1.25.0\n",
		"DOCTEST.md":            "# Test\n\n```go\ntype Request struct { User string }\ntype Response struct{}\nfunc Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { return &Response{}, nil }\n```\n",
		"SETUP.md":              "# Setup\n\n```go\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error { req.User = \"inherited\"; d.SetData(map[string]int{\"n\": 1}); return nil }\n```\n",
		"branch/leaf/ASSERT.md": "# Assert\n\n```go\nfunc Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {}\n```\n",
	}
	for name, contents := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sentinel := filepath.Join(root, ".doctest-capture", "other-run", "keep")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err := Capture(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("another capture was removed: %v", err)
	}
	if len(results) != 2 || results[1].Snapshot.Node != "branch/leaf" || results[1].Snapshot.Error != "" {
		t.Fatalf("capture = %+v", results)
	}
	if !reflect.DeepEqual(results[1].Snapshot.Setup, []string{"SETUP.md"}) {
		t.Fatalf("setup chain = %v", results[1].Snapshot.Setup)
	}
	var request map[string]string
	var data map[string]int
	if json.Unmarshal(results[1].Snapshot.Request, &request) != nil || json.Unmarshal(results[1].Snapshot.Data, &data) != nil || request["User"] != "inherited" || data["n"] != 1 {
		t.Fatalf("snapshot = %+v", results[1].Snapshot)
	}
}
