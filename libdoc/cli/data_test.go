package cli

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xhd2015/doctest/libdoc/capture"
)

func TestDedupeRootsKeepsOutermost(t *testing.T) {
	roots := []string{"/m/a", "/m/a/b", "/m/c"}
	kept, warnings := dedupeRoots(roots)
	if got, want := kept, []string{"/m/a", "/m/c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept = %v, want %v", got, want)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "/m/a/b") {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestDedupeRootsDropsDuplicates(t *testing.T) {
	kept, warnings := dedupeRoots([]string{"/m/b", "/m/a", "/m/b"})
	if got, want := kept, []string{"/m/a", "/m/b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept = %v, want %v", got, want)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
}

func TestIsDescendant(t *testing.T) {
	if !isDescendant("/m/a", "/m/a/b") {
		t.Fatal("/m/a/b should be below /m/a")
	}
	if isDescendant("/m/a", "/m/ab") {
		t.Fatal("/m/ab is not below /m/a")
	}
	if isDescendant("/m/a", "/m/a") {
		t.Fatal("a root is not below itself")
	}
}

func TestExpandDataRootsExplicitDirs(t *testing.T) {
	roots, warnings, err := expandDataRoots([]string{"../../tests/leveldata", "../../tests/leveldata-b"})
	if err != nil {
		t.Fatalf("expandDataRoots: %v", err)
	}
	if len(roots) != 2 {
		t.Fatalf("roots = %v, want 2", roots)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v", warnings)
	}
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			t.Fatalf("root %q is not absolute", r)
		}
	}
}

func TestExpandDataRootsSubdirPatternStaysInSubdir(t *testing.T) {
	roots, _, err := expandDataRoots([]string{"../../tests/leveldata/..."})
	if err != nil {
		t.Fatalf("expandDataRoots: %v", err)
	}
	if len(roots) != 1 || filepath.Base(roots[0]) != "leveldata" {
		t.Fatalf("roots = %v, want only tests/leveldata", roots)
	}
}

func TestExpandDataRootsMissing(t *testing.T) {
	if _, _, err := expandDataRoots([]string{"../../libdoc"}); err == nil {
		t.Fatal("expected an error for a directory with no DOCTEST.md above it")
	}
}

func TestDataPayloadMarshalsRoots(t *testing.T) {
	payload := dataPayload{Roots: []capture.RootResult{
		{Root: "/m/a", Nodes: []capture.Result{{}}},
		{Root: "/m/b", Error: "build failed"},
	}}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got struct {
		Roots []struct {
			Root  string            `json:"root"`
			Error string            `json:"error"`
			Nodes []json.RawMessage `json:"nodes"`
		} `json:"roots"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Roots) != 2 {
		t.Fatalf("roots = %d, want 2", len(got.Roots))
	}
	if got.Roots[1].Error != "build failed" {
		t.Fatalf("error = %q", got.Roots[1].Error)
	}
}
