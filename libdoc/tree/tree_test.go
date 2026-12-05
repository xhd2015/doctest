package tree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fences turns the ~~~ placeholders in the fixtures into real code fences; a
// raw string cannot hold ``` without ending itself.
func fences(s string) string { return strings.ReplaceAll(s, "~~~", "```") }

func write(t *testing.T, path, content string) {
	content = fences(content)
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const rootDoc = `---
api: GeneratePayments
---

# Activate & Pay

~~~go
func Run() {}
~~~
`

const setupDoc = `# Scenario

**Feature**: an activated user is not routed into Activate & Pay

# L2 split: user status

Whether the user is activated is what this level splits on.

~~~go
func Setup() error { return nil }
~~~
`

const leafSetup = `# Scenario

Set the platform user id.

~~~go
func Setup() error { return nil }
~~~
`

const leafAssert = `---
explanation: the router keeps the request
---

# Leaf

## Expected

- Routed is false
- No error

~~~go
func Assert() {}
~~~
`

func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "GeneratePayments", "DOCTEST.md"), rootDoc)
	write(t, filepath.Join(dir, "GeneratePayments", "SETUP.md"), setupDoc)
	write(t, filepath.Join(dir, "GeneratePayments", "1.activated", "SETUP.md"), leafSetup)
	write(t, filepath.Join(dir, "GeneratePayments", "1.activated", "ASSERT.md"), leafAssert)
	write(t, filepath.Join(dir, "GeneratePayments", "2.not-activated", "1.entry-is-set", "SETUP.md"), leafSetup)
	write(t, filepath.Join(dir, "GeneratePayments", "2.not-activated", "1.entry-is-set", "ASSERT.md"), leafAssert)
	write(t, filepath.Join(dir, "GeneratePayments", "2.not-activated", "2.entry-is-not-set", "ASSERT.md"), leafAssert)
	write(t, filepath.Join(dir, "GeneratePayments", "testdata", "x", "DOCTEST.md"), rootDoc)
	return dir
}

func TestParseTree(t *testing.T) {
	dir := fixture(t)
	tr, err := Parse(filepath.Join(dir, "GeneratePayments"), "GeneratePayments")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tr.API != "GeneratePayments" || tr.Name != "GeneratePayments" || tr.Kind != KindAPI {
		t.Fatalf("tree meta = %+v", tr)
	}
	if got := tr.Root.Split; got != "user status" {
		t.Fatalf("split = %q, want user status", got)
	}
	if strings.Contains(tr.Root.Setup, "```") || strings.Contains(tr.Root.Setup, "**Feature**") {
		t.Fatalf("setup still holds scaffolding: %q", tr.Root.Setup)
	}
	if !strings.Contains(tr.Root.Setup, "Whether the user is activated") {
		t.Fatalf("setup prose lost: %q", tr.Root.Setup)
	}
	if len(tr.Root.Children) != 2 {
		t.Fatalf("children = %d, want 2 (testdata skipped, empty branch dropped)", len(tr.Root.Children))
	}
	if got := tr.Leaves(); got != 3 {
		t.Fatalf("leaves = %d, want 3", got)
	}

	leaf := tr.Root.Children[0]
	if leaf.Kind != NodeLeaf || leaf.ID != "1.activated" {
		t.Fatalf("leaf = %+v", leaf)
	}
	if leaf.Explanation != "the router keeps the request" {
		t.Fatalf("explanation = %q", leaf.Explanation)
	}
	if !strings.Contains(leaf.Expect, "Routed is false") || strings.Contains(leaf.Expect, "```") {
		t.Fatalf("expect = %q", leaf.Expect)
	}
}

func TestParseKindFromPrefix(t *testing.T) {
	dir := fixture(t)
	tr, err := Parse(filepath.Join(dir, "GeneratePayments"), "component/GeneratePayments")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if tr.Kind != KindComponent {
		t.Fatalf("kind = %q, want component", tr.Kind)
	}
}

func TestScan(t *testing.T) {
	dir := fixture(t)
	write(t, filepath.Join(dir, "component", "CardView", "DOCTEST.md"), rootDoc)
	write(t, filepath.Join(dir, "component", "CardView", "1.a", "ASSERT.md"), leafAssert)

	trees, err := Scan(dir)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(trees) != 2 {
		t.Fatalf("trees = %d, want 2 (testdata skipped)", len(trees))
	}
	if trees[0].Path != "GeneratePayments" || trees[0].Kind != KindAPI {
		t.Fatalf("first = %+v", trees[0])
	}
	if trees[1].Path != "component/CardView" || trees[1].Kind != KindComponent {
		t.Fatalf("second = %+v", trees[1])
	}
}

func TestScanMissingDir(t *testing.T) {
	trees, err := Scan(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(trees) != 0 {
		t.Fatalf("trees = %d, want 0", len(trees))
	}
}

func TestNestedRootIsItsOwnTree(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "Outer", "DOCTEST.md"), rootDoc)
	write(t, filepath.Join(dir, "Outer", "SETUP.md"), setupDoc)
	write(t, filepath.Join(dir, "Outer", "Inner", "DOCTEST.md"), rootDoc)
	write(t, filepath.Join(dir, "Outer", "Inner", "1.a", "ASSERT.md"), leafAssert)

	trees, err := Scan(dir)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(trees) != 2 {
		t.Fatalf("trees = %d, want 2", len(trees))
	}
	for _, tr := range trees {
		if tr.Path == "Outer" && len(tr.Root.Children) != 0 {
			t.Fatalf("nested root leaked into the outer tree: %+v", tr.Root.Children)
		}
	}
}
