package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xhd2015/doctest/libdoc/capture"
	"github.com/xhd2015/doctest/libdoc/path_resolve"
)

const dataUsage = `Usage: doctest data <path>... [options]

Runs the setup chain of every level of every doctest tree under <path> and shows
the data each level declares. Nothing but Setup runs: no Run, no Assert, no
service call.

<path> is a directory, several directories, or a ./... pattern. Trees found
inside another tree are skipped with a warning.

Options:
  --web             Serve the explorer after capturing (blocks; ctrl-c to stop)
  --open            Open the browser (with --web)
  --addr HOST:PORT  Listen address (default 127.0.0.1:0, with --web)
  --monaco-base URL Monaco AMD base (default the jsDelivr CDN; also
                    DOCTEST_MONACO_BASE). Point it at a local mirror offline.
  --json            Print {"roots":[...]} on stdout
  --out FILE        Write that JSON to FILE (implies --json) and print the path
  -v, --verbose     Echo the runner output of every level
  --keep            Keep the temporary capture trees on disk
  -h, --help        Show this help
`

// dataPayload is the explorer payload: one entry per captured tree.
//
// A tree that failed to capture is kept with Error so the page can show the
// hole instead of silently dropping a root.
type dataPayload struct {
	Roots []capture.RootResult `json:"roots"`
}

// runData implements `doctest data` and, through --web, the explorer.
func runData(io stdio, args []string) error {
	var patterns []string
	var outPath string
	jsonOut, verbose, keep := false, false, false
	web, open := false, false
	addr := "127.0.0.1:0"
	monacoBase := os.Getenv("DOCTEST_MONACO_BASE")
	if monacoBase == "" {
		monacoBase = defaultMonacoBase
	}

	value := func(i *int, flag string) (string, error) {
		if *i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		*i++
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprint(io.Out(), dataUsage)
			return nil
		case a == "--json":
			jsonOut = true
		case a == "-v" || a == "--verbose":
			verbose = true
		case a == "--keep":
			keep = true
		case a == "--web":
			web = true
		case a == "--open":
			open = true
		case a == "--out":
			v, err := value(&i, "--out")
			if err != nil {
				return err
			}
			outPath, jsonOut = v, true
		case strings.HasPrefix(a, "--out="):
			outPath, jsonOut = strings.TrimPrefix(a, "--out="), true
		case a == "--addr":
			v, err := value(&i, "--addr")
			if err != nil {
				return err
			}
			addr = v
		case strings.HasPrefix(a, "--addr="):
			addr = strings.TrimPrefix(a, "--addr=")
		case a == "--monaco-base":
			v, err := value(&i, "--monaco-base")
			if err != nil {
				return err
			}
			monacoBase = v
		case strings.HasPrefix(a, "--monaco-base="):
			monacoBase = strings.TrimPrefix(a, "--monaco-base=")
		case strings.HasPrefix(a, "-") && a != "":
			return fmt.Errorf("unknown flag %s (see doctest data --help)", a)
		case a == "":
			continue
		default:
			patterns = append(patterns, a)
		}
	}
	if len(patterns) == 0 {
		patterns = []string{"."}
	}

	roots, warnings, err := expandDataRoots(patterns)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintf(io.Err(), "warning: %s\n", w)
	}
	if len(roots) == 0 {
		return fmt.Errorf("no doctest tree found under %s", strings.Join(patterns, ", "))
	}

	fmt.Fprintf(io.Err(), "capturing %d tree(s) ...\n", len(roots))
	results, err := capture.CaptureRoots(roots, capture.Options{
		Verbose: verbose,
		Keep:    keep,
		W:       io.Err(),
	})
	if err != nil {
		return err
	}

	payload := dataPayload{Roots: results}
	failed := 0
	for _, r := range results {
		if r.Error != "" {
			failed++
		}
	}
	if failed == len(results) {
		return fmt.Errorf("capture failed for all %d tree(s): %s", failed, results[0].Error)
	}
	if failed > 0 {
		fmt.Fprintf(io.Err(), "warning: %d of %d tree(s) failed to capture\n", failed, len(results))
	}

	if outPath != "" {
		if err := writeJSON(outPath, payload); err != nil {
			return err
		}
		fmt.Fprintln(io.Out(), outPath)
	} else if jsonOut {
		b, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		if _, err := io.Out().Write(append(b, '\n')); err != nil {
			return err
		}
	} else if !web {
		printCaptureTable(io.Out(), results)
	}

	if web {
		return serveExplorer(io, payload, addr, open, monacoBase)
	}
	return nil
}

// expandDataRoots turns the command line into tree roots.
//
// A ./... pattern uses the same discovery as test/vet/list; a plain directory
// resolves to the tree root above it. A tree inside another tree is skipped:
// the outer tree already contains those levels, and capturing both would show
// the same file twice.
func expandDataRoots(patterns []string) ([]string, []string, error) {
	var roots []string
	for _, p := range patterns {
		if path_resolve.IsDotDotDotPattern(p) {
			base := path_resolve.ExtractBasePath(p)
			// FindDOCTestDirs walks the module of the base path, not the base
			// path itself; keep only what actually sits under the requested
			// subdirectory so `./a/...` cannot pick up `./b`.
			absBase, err := filepath.Abs(base)
			if err != nil {
				return nil, nil, err
			}
			dirs, err := path_resolve.FindDOCTestDirs(base)
			if err != nil {
				return nil, nil, err
			}
			for _, d := range dirs {
				if d == absBase || isDescendant(absBase, d) {
					roots = append(roots, d)
				}
			}
			continue
		}
		root, err := doctestTreeRoot(p)
		if err != nil {
			return nil, nil, err
		}
		roots = append(roots, root)
	}

	kept, warnings := dedupeRoots(roots)
	return kept, warnings, nil
}

// dedupeRoots sorts, drops duplicates, and keeps only the outermost tree of
// any nested pair: the outer tree already captures those levels, and showing
// the same files twice would make the page lie about the level count.
func dedupeRoots(roots []string) ([]string, []string) {
	sort.Strings(roots)
	var kept []string
	var warnings []string
	for _, r := range roots {
		if len(kept) > 0 && kept[len(kept)-1] == r {
			continue
		}
		nested := false
		for _, outer := range kept {
			if isDescendant(outer, r) {
				warnings = append(warnings, fmt.Sprintf("skipping nested tree %s (inside %s)", r, outer))
				nested = true
				break
			}
		}
		if !nested {
			kept = append(kept, r)
		}
	}
	return kept, warnings
}

// isDescendant reports whether child sits below parent in the directory tree.
func isDescendant(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func writeJSON(path string, payload dataPayload) error {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// doctestTreeRoot accepts the tree root or any directory inside it.
func doctestTreeRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		if _, statErr := os.Stat(filepath.Join(abs, "DOCTEST.md")); statErr == nil {
			return abs, nil
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", fmt.Errorf("no DOCTEST.md found above %s", dir)
		}
		abs = parent
	}
}

func printCaptureTable(w interface{ Write([]byte) (int, error) }, results []capture.RootResult) {
	for i, root := range results {
		if i > 0 {
			fmt.Fprintln(w)
		}
		name := root.Root
		if root.Error != "" {
			fmt.Fprintf(w, "tree %s (failed: %s)\n", name, root.Error)
			continue
		}
		fmt.Fprintf(w, "tree %s (%d levels)\n", name, len(root.Nodes))
		for _, r := range root.Nodes {
			s := r.Snapshot
			level := s.Node
			if level == "" {
				level = "."
			}
			counts := ""
			if r.Diff != nil && !r.Diff.Empty() {
				var parts []string
				if r.Diff.Added > 0 {
					parts = append(parts, fmt.Sprintf("+%d", r.Diff.Added))
				}
				if r.Diff.Changed > 0 {
					parts = append(parts, fmt.Sprintf("~%d", r.Diff.Changed))
				}
				if r.Diff.Removed > 0 {
					parts = append(parts, fmt.Sprintf("-%d", r.Diff.Removed))
				}
				counts = "  " + strings.Join(parts, " ")
			}
			status := ""
			if s.Error != "" {
				status = "  error: " + s.Error
			}
			fmt.Fprintf(w, "  %-44s %5dms%s%s\n", level, s.DurationMS, counts, status)
		}
	}
}
