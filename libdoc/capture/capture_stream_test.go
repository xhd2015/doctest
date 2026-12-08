package capture

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type captureTestWriter struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	notify chan struct{}
}

func (w *captureTestWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buffer.Write(p)
	select {
	case w.notify <- struct{}{}:
	default:
	}
	return n, err
}
func (w *captureTestWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buffer.String()
}

func TestCaptureVerboseStreamsSetupBeforeItCompletes(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":     "module example.com/capture-live\n\ngo 1.25.0\n",
		"DOCTEST.md": "# Test\n\n```go\ntype Request struct{}\ntype Response struct{}\nfunc Run(t *testing.T, d *session.Doctest, req *Request) (*Response, error) { t.Fatal(\"unexpected Run\"); return nil, nil }\n```\n",
		"SETUP.md":   "# Setup\n\n```go\nimport (\"os\"; \"time\")\nfunc Setup(t *testing.T, d *session.Doctest, req *Request) error { t.Log(\"verbose-live-marker\"); for { if _, err := os.Stat(os.Getenv(\"CAPTURE_TEST_RELEASE\")); err == nil { break }; time.Sleep(50*time.Millisecond) }; return nil }\n```\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	release := filepath.Join(root, "release")
	t.Setenv("CAPTURE_TEST_RELEASE", release)
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0644) })
	writer := &captureTestWriter{notify: make(chan struct{}, 1)}
	done := make(chan error, 1)
	go func() { _, err := CaptureRoots([]string{root}, Options{Verbose: true, W: writer}); done <- err }()
	timeout := time.After(45 * time.Second)
	for !strings.Contains(writer.String(), "verbose-live-marker") {
		select {
		case err := <-done:
			t.Fatalf("capture ended before streamed marker: %v; %s", err, writer.String())
		case <-writer.notify:
		case <-timeout:
			t.Fatal("no live setup marker")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("capture finished before release: %v", err)
	default:
	}
	if err := os.WriteFile(release, nil, 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("capture did not finish")
	}
}
