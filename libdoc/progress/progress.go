// Package progress writes a live per-case JSONL log of a doctest run, so a reader
// (another process, a web UI) can tail the file and show a suite in flight.
//
// The vocabulary is the metrics recorder's (run_start, leaf_start, leaf_end,
// run_end) so one reader can understand both. The difference is timing: metrics
// batches whole suites and is meant to be analysed after the fact, while this
// writer emits every line the moment it happens and never buffers, which is what
// makes a tail useful. Payloads stay small — a leaf consumes two short lines.
package progress

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// SchemaVersion is the event schema version written into every line.
const SchemaVersion = 1

// The line types, named as the metrics recorder names them.
const (
	TypeRunStart  = "run_start"
	TypeLeafStart = "leaf_start"
	TypeLeafEnd   = "leaf_end"
	TypeRunEnd    = "run_end"
)

// MaxOutputBytes caps the failure output carried by one leaf_end, so a panicking
// leaf cannot turn the tail into a multi-megabyte file.
const MaxOutputBytes = 4 * 1024

// Writer appends one JSON object per line to a file, unbuffered: a reader tailing
// the file sees a line as soon as the case it describes finishes.
type Writer struct {
	mu     sync.Mutex
	file   *os.File
	closed bool
}

// Open creates (or truncates) path and returns a writer for it. Truncating is
// deliberate: a file left over from a previous run must not be read as this one.
func Open(path string) (*Writer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("--progress-events: %w", err)
	}
	return &Writer{file: f}, nil
}

// Close flushes nothing (writes are already on disk) and closes the file.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.file.Close()
}

func (w *Writer) write(v map[string]any) error {
	if w == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	_, err = w.file.Write(data)
	return err
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// RunStart opens the log: which tree, and how many cases discovery planned.
func (w *Writer) RunStart(tree string, cases int) error {
	return w.write(map[string]any{
		"type":           TypeRunStart,
		"schema_version": SchemaVersion,
		"tree":           tree,
		"cases":          cases,
		"ts_start":       nowStamp(),
	})
}

// LeafStart reports that one case began executing.
func (w *Writer) LeafStart(path string) error {
	return w.write(map[string]any{
		"type":           TypeLeafStart,
		"schema_version": SchemaVersion,
		"path":           path,
		"ts_start":       nowStamp(),
	})
}

// LeafEnd reports one case's verdict. result is pass, fail or skip; output is only
// kept for a failure, and only its tail.
func (w *Writer) LeafEnd(path, result string, elapsedNS int64, cached bool, output string) error {
	ev := map[string]any{
		"type":           TypeLeafEnd,
		"schema_version": SchemaVersion,
		"path":           path,
		"result":         result,
		"elapsed_ns":     elapsedNS,
		"cached":         cached,
		"ts_end":         nowStamp(),
	}
	if output = tail(output, MaxOutputBytes); output != "" {
		ev["output"] = output
	}
	return w.write(ev)
}

// RunEnd closes the log with the suite's counts.
func (w *Writer) RunEnd(tree string, passed, failed, skipped, total int, exitOK bool, elapsedNS int64) error {
	return w.write(map[string]any{
		"type":           TypeRunEnd,
		"schema_version": SchemaVersion,
		"tree":           tree,
		"passed":         passed,
		"failed":         failed,
		"skipped":        skipped,
		"total":          total,
		"exit_ok":        exitOK,
		"elapsed_ns":     elapsedNS,
		"ts_end":         nowStamp(),
	})
}

// tail keeps the last n bytes of s, cut at a line boundary when one is available,
// so a reader gets whole lines rather than half a sentence.
func tail(s string, n int) string {
	if len(s) <= n {
		return strings.TrimRight(s, "\n")
	}
	cut := s[len(s)-n:]
	if i := strings.IndexByte(cut, '\n'); i >= 0 {
		cut = cut[i+1:]
	}
	return strings.TrimRight(cut, "\n")
}
