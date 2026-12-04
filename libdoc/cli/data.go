package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/doctest/libdoc/capture"
)

const dataUsage = `Usage: doctest data <dir> [options]

Runs the setup chain of every level of a doctest tree and prints the data each
level declares. Nothing but Setup runs: no Run, no Assert, no service call.

Options:
  --json          Print the snapshots as JSON on stdout
  --out FILE      Write the JSON to FILE (implies --json) and print the path
  -v, --verbose   Echo the runner output of every level
  --keep          Keep the temporary capture tree on disk
  -h, --help      Show this help
`

// runData implements `doctest data`.
func runData(io stdio, args []string) error {
	var dir, outPath string
	jsonOut := false
	verbose := false
	keep := false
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
		case a == "--out":
			if i+1 >= len(args) {
				return fmt.Errorf("--out needs a file path")
			}
			i++
			outPath = args[i]
			jsonOut = true
		case strings.HasPrefix(a, "--out="):
			outPath = strings.TrimPrefix(a, "--out=")
			jsonOut = true
		case strings.HasPrefix(a, "-") && a != "":
			return fmt.Errorf("unknown flag %s (see doctest data --help)", a)
		case a == "":
			continue
		default:
			if dir != "" {
				return fmt.Errorf("unexpected argument %s", a)
			}
			dir = a
		}
	}
	if dir == "" {
		dir = "."
	}
	root, err := doctestTreeRoot(dir)
	if err != nil {
		return err
	}

	results, err := capture.Capture(root, capture.Options{
		Verbose: verbose,
		Keep:    keep,
		W:       io.Err(),
	})
	if err != nil {
		return err
	}

	if outPath == "" && !jsonOut {
		printCaptureTable(io.Out(), root, results)
		return nil
	}

	payload := map[string]any{
		"root":  root,
		"nodes": results,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if outPath != "" {
		if err := os.WriteFile(outPath, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintln(io.Out(), outPath)
		return nil
	}
	_, err = io.Out().Write(b)
	return err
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

func printCaptureTable(w interface{ Write([]byte) (int, error) }, root string, results []capture.Result) {
	fmt.Fprintf(w, "tree %s (%d levels)\n", root, len(results))
	for _, r := range results {
		s := r.Snapshot
		name := s.Node
		if name == "" {
			name = "."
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
		fmt.Fprintf(w, "  %-48s %5dms%s%s\n", name, s.DurationMS, counts, status)
	}
}
