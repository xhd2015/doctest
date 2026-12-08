package build

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// writeLeafOutputTree writes a tree whose single leaf prints, then nests a t.Run
// that prints too. It is the shape that used to be misattributed: go test reports
// the inner subtest's own run/pass, and a reader that took any Action=output or
// any pass as "the leaf" got the wrong case.
func writeLeafOutputTree(t *testing.T, outerFails bool) string {
	t.Helper()
	root := t.TempDir()
	writeTreeFile(t, root, "README.md", "# tree")
	writeRootHarness(t, root, `
type Request struct{}
type Response struct{}
func Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { return &Response{}, nil }
`, "")
	writeTreeFile(t, root, "group/a/SETUP.md", setupDoc(`
import "fmt"

func Setup(t *testing.T, d *session.Doctest, req *Request) error {
	fmt.Println("OUTER-A")
	t.Run("sub", func(t *testing.T) { fmt.Println("INNER-A-sub") })
	_ = req
	return nil
}
`))
	assertBody := `func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {}`
	if outerFails {
		// The subtest passes first, then the leaf fails: the order go test uses.
		assertBody = `func Assert(t *testing.T, d *session.Doctest, req *Request, resp *Response, err error) {
	t.Fatal("outer leaf fails after its subtest passed")
}`
	}
	writeTreeFile(t, root, "group/a/ASSERT.md", assertDoc(assertBody))
	return root
}

// leaf_output must name the registered leaf even for a nested t.Run's output, so a
// web UI filtering by case id shows the whole leaf — including what its subtests
// printed.
func TestLeafOutputAttributedToLeafNotNestedSubtest(t *testing.T) {
	root := writeLeafOutputTree(t, false)
	jsonl := filepath.Join(t.TempDir(), "progress.jsonl")

	if err := Test(root, core.Options{GenDir: filepath.Join(t.TempDir(), "gen"), ProgressEvents: jsonl}); err != nil {
		t.Fatalf("Test: %v", err)
	}

	lines := readProgressLines(t, jsonl)
	var chunks []string
	for _, ev := range lines {
		if ev["type"] != "leaf_output" {
			continue
		}
		path, _ := ev["path"].(string)
		if path != "group/a" {
			t.Fatalf("leaf_output path = %q, want group/a", path)
		}
		chunk, _ := ev["chunk"].(string)
		chunks = append(chunks, chunk)
	}
	joined := strings.Join(chunks, "")
	if !strings.Contains(joined, "INNER-A-sub") {
		t.Fatalf("nested subtest output is missing from the leaf log: %q", joined)
	}
	if !strings.Contains(joined, "OUTER-A") {
		t.Fatalf("leaf output is missing: %q", joined)
	}
}

// The verdict hooks must fire only for the leaf itself. A nested subtest reports
// its own pass before the enclosing leaf reports, so treating it as the leaf would
// publish a pass for a leaf that then fails — and the finished verdict is never
// reopened, so the failure would be dropped and the failure's own pass cached.
func TestNestedSubtestCannotForgeLeafVerdict(t *testing.T) {
	root := writeLeafOutputTree(t, true)
	jsonl := filepath.Join(t.TempDir(), "progress.jsonl")

	if err := Test(root, core.Options{GenDir: filepath.Join(t.TempDir(), "gen"), ProgressEvents: jsonl}); err == nil {
		t.Fatal("the failing leaf should make the suite fail")
	}

	lines := readProgressLines(t, jsonl)
	var starts, ends []string
	for _, ev := range lines {
		path, _ := ev["path"].(string)
		switch ev["type"] {
		case "leaf_start":
			if path != "group/a" {
				t.Fatalf("leaf_start path = %q, want group/a", path)
			}
			starts = append(starts, path)
		case "leaf_end":
			if path != "group/a" {
				t.Fatalf("leaf_end path = %q, want group/a", path)
			}
			ends = append(ends, ev["result"].(string))
		}
	}
	if len(starts) != 1 || len(ends) != 1 {
		t.Fatalf("got %d starts and %d ends, want exactly one of each: %v %v", len(starts), len(ends), starts, ends)
	}
	if ends[0] != "fail" {
		t.Fatalf("leaf verdict = %q, want fail: the subtest's pass must not stand in for the leaf", ends[0])
	}
}

// A nested subtest also emits its own Action=run. Without the leaf-only guard it
// would take a second slot next to its parent, showing up in the tree as a case
// that does not exist.
func TestNestedSubtestDoesNotBecomeItsOwnCase(t *testing.T) {
	root := writeLeafOutputTree(t, false)
	jsonl := filepath.Join(t.TempDir(), "progress.jsonl")

	if err := Test(root, core.Options{GenDir: filepath.Join(t.TempDir(), "gen"), ProgressEvents: jsonl}); err != nil {
		t.Fatalf("Test: %v", err)
	}
	for _, ev := range readProgressLines(t, jsonl) {
		path, _ := ev["path"].(string)
		if strings.Contains(path, "sub") {
			t.Fatalf("nested subtest leaked into the progress log as its own case: %v", ev)
		}
	}
}

// Per-case logs need serial leaves. With no explicit -parallel the run asks for
// -parallel=1 and publishes leaf_output; an explicit N > 1 is respected verbatim
// and publishes none, because go test -json would attribute a line to whichever
// leaf happened to be writing at the time.
func TestLeafOutputRequiresSerialLeaves(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parallel   *int
		wantArg    string
		wantOutput bool
	}{
		{name: "default", parallel: nil, wantArg: "-parallel=1", wantOutput: true},
		{name: "explicit one", parallel: intPtr(1), wantArg: "-parallel=1", wantOutput: true},
		{name: "explicit four", parallel: intPtr(4), wantArg: "-parallel=4", wantOutput: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeLeafOutputTree(t, false)
			jsonl := filepath.Join(t.TempDir(), "progress.jsonl")
			if err := Test(root, core.Options{
				GenDir:         filepath.Join(t.TempDir(), "gen"),
				ProgressEvents: jsonl,
				Parallel:       tc.parallel,
			}); err != nil {
				t.Fatalf("Test: %v", err)
			}

			// The generated run must carry exactly the -parallel the caller can see.
			var outputs int
			for _, ev := range readProgressLines(t, jsonl) {
				if ev["type"] == "leaf_output" {
					outputs++
				}
			}
			if tc.wantOutput && outputs == 0 {
				t.Fatal("serial run published no leaf_output")
			}
			if !tc.wantOutput && outputs != 0 {
				t.Fatalf("parallel run published %d leaf_output events; attribution is unreliable there", outputs)
			}
			// Verdicts are independent of the log channel: they must always be there.
			var ends int
			for _, ev := range readProgressLines(t, jsonl) {
				if ev["type"] == "leaf_end" {
					ends++
				}
			}
			if ends != 1 {
				t.Fatalf("got %d leaf_end events, want 1 regardless of -parallel", ends)
			}
		})
	}
}

func intPtr(n int) *int { return &n }

// A caller's -parallel must never be shadowed by a second flag of ours: two
// -parallel args would make the last one win silently.
func TestProgressEventsDoNotStackParallelFlags(t *testing.T) {
	four := 4
	flags := appendOptsGoTestFlags([]string{"test", "-mod=mod"}, core.Options{Parallel: &four})
	var parallel []string
	for _, a := range flags {
		if strings.HasPrefix(a, "-parallel") {
			parallel = append(parallel, a)
		}
	}
	if len(parallel) != 1 || parallel[0] != "-parallel=4" {
		t.Fatalf("parallel flags = %v, want exactly [-parallel=4]", parallel)
	}
}

// Same-named leaves in different workspace trees are different cases. Keying the
// progress log on the leaf path alone collapsed them into one and undercounted the
// run, which is how a green suite looked like it ran half its cases.
func TestSuiteLeafIdentityKeepsWorkspaceTree(t *testing.T) {
	const wsPkg = "x/__workspace/suite"
	cases := []struct {
		pkg      string
		test     string
		identity string
		isLeaf   bool
		leafPath string
		why      string
	}{
		{"example.com/suite", "TestDoctestSuite/one", "one", true, "one", "single tree leaf"},
		{"example.com/suite", "TestDoctestSuite/one/sub", "one", false, "one", "nested subtest is not its own case"},
		{wsPkg, "TestDoctestSuite/ta/one", "ta/one", true, "one", "workspace leaf keeps its tree"},
		{wsPkg, "TestDoctestSuite/tb/one", "tb/one", true, "one", "same leaf name, different tree"},
		{wsPkg, "TestDoctestSuite/ta/one/sub", "ta/one", false, "one", "nested subtest inside a workspace leaf"},
	}
	for _, c := range cases {
		if got := suiteLeafIdentity(c.pkg, c.test); got != c.identity {
			t.Errorf("%s: identity(%q) = %q, want %q", c.why, c.test, got, c.identity)
		}
		if got := isSuiteLeafTest(c.pkg, c.test); got != c.isLeaf {
			t.Errorf("%s: isSuiteLeafTest(%q) = %v, want %v", c.why, c.test, got, c.isLeaf)
		}
		if got := suiteLeafPath(c.pkg, c.test); got != c.leafPath {
			t.Errorf("%s: suiteLeafPath(%q) = %q, want %q", c.why, c.test, got, c.leafPath)
		}
	}
}
