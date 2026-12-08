package build

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/doctest/libdoc/core"
)

// writeProgressTree writes a tree with one passing and one failing leaf: the two
// verdicts a reader has to tell apart.
func writeProgressTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeTreeFile(t, root, "README.md", "# tree")
	writeRootHarness(t, root, `
type Request struct{}
type Response struct{}
func Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { return &Response{}, nil }
`, "")
	for _, leaf := range []string{"ok", "bad"} {
		writeTreeFile(t, root, leaf+"/SETUP.md", setupDoc(`
func Setup(t *testing.T, d *session.Doctest, req *Request) error { _ = req; return nil }
`))
	}
	writeTreeFile(t, root, "ok/ASSERT.md", assertDoc(`
func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {}
`))
	writeTreeFile(t, root, "bad/ASSERT.md", assertDoc(`
func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {
	t.Fatal("this leaf is meant to fail")
}
`))
	return root
}

func readProgressLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		out = append(out, ev)
	}
	return out
}

// The flag has to describe the run it belongs to: which tree, which leaves, and
// how each of them came out — with the leaf paths the review's tree uses as ids.
func TestProgressEventsDescribeEveryLeaf(t *testing.T) {
	root := writeProgressTree(t)
	jsonl := filepath.Join(t.TempDir(), "progress.jsonl")

	err := Test(root, core.Options{GenDir: filepath.Join(t.TempDir(), "gen"), ProgressEvents: jsonl})
	if err == nil {
		t.Fatal("the failing leaf should make the suite fail")
	}

	lines := readProgressLines(t, jsonl)
	if len(lines) == 0 {
		t.Fatal("no progress lines were written")
	}
	if lines[0]["type"] != "run_start" {
		t.Fatalf("first line = %v, want run_start", lines[0]["type"])
	}
	if lines[0]["tree"] != root {
		t.Errorf("run_start tree = %v, want %s", lines[0]["tree"], root)
	}
	if lines[0]["cases"] != float64(2) {
		t.Errorf("run_start cases = %v, want 2", lines[0]["cases"])
	}

	results := map[string]string{}
	started := map[string]bool{}
	for _, ev := range lines {
		path, _ := ev["path"].(string)
		switch ev["type"] {
		case "leaf_start":
			started[path] = true
		case "leaf_end":
			if !started[path] {
				t.Errorf("leaf_end for %q arrived before its leaf_start", path)
			}
			results[path] = ev["result"].(string)
			if path == "bad" {
				out, _ := ev["output"].(string)
				if out == "" {
					t.Errorf("failing leaf_end should carry the output: %v", ev)
				}
			} else if _, ok := ev["output"]; ok {
				t.Errorf("passing leaf_end should carry no output: %v", ev)
			}
		}
	}
	if results["ok"] != "pass" || results["bad"] != "fail" {
		t.Fatalf("results = %v, want ok:pass bad:fail", results)
	}

	last := lines[len(lines)-1]
	if last["type"] != "run_end" {
		t.Fatalf("last line = %v, want run_end", last["type"])
	}
	if last["passed"] != float64(1) || last["failed"] != float64(1) || last["exit_ok"] != false {
		t.Errorf("run_end = %v, want 1 passed, 1 failed, exit_ok false", last)
	}
}

// Without the flag nothing is written: the feature must not touch a normal run.
func TestProgressEventsOffWritesNothing(t *testing.T) {
	root := writeProgressTree(t)
	dir := t.TempDir()
	if err := Test(root, core.Options{GenDir: filepath.Join(dir, "gen")}); err == nil {
		t.Fatal("the failing leaf should make the suite fail")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, ent := range entries {
		if filepath.Ext(ent.Name()) == ".jsonl" {
			t.Fatalf("a progress file was written without the flag: %s", ent.Name())
		}
	}
}

func TestProgressResponseCaptureForPassAndFailure(t *testing.T) {
	root := writeProgressTree(t)
	dir := t.TempDir()
	t.Setenv("DOCTEST_RESPONSE_DIR", dir)
	if err := Test(root, core.Options{GenDir: filepath.Join(t.TempDir(), "gen"), ProgressEvents: filepath.Join(t.TempDir(), "progress.jsonl")}); err == nil {
		t.Fatal("expected failing assertion")
	}
	for _, leaf := range []string{"ok", "bad"} {
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256([]byte(resolved + "\x00" + leaf))
		path := filepath.Join(dir, hex.EncodeToString(hash[:])+".json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s response not recorded: %v", leaf, err)
		}
		var value struct {
			Response map[string]any `json:"response"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.Response == nil {
			t.Fatalf("%s response = %s, %v", leaf, data, err)
		}
	}
}
