package capture

import (
	"reflect"
	"testing"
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
