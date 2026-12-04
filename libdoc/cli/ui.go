package cli

import (
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sync"

	"github.com/xhd2015/doctest/libdoc/capture"
)

const uiUsage = `Usage: doctest ui [<dir>] [options]

Alias for ` + "`doctest data <dir> --web`" + `: captures the tree and serves the
level-data explorer. Prefer ` + "`doctest data ./... --web`" + ` when you want every
tree in one page.

Options:
  --addr HOST:PORT   Listen address (default 127.0.0.1:0)
  --monaco-base URL  Monaco AMD base (default the jsDelivr CDN; also
                     DOCTEST_MONACO_BASE). Point it at a local mirror offline.
  --open             Open the page in the browser
  -h, --help         Show this help
`

//go:embed ui_page.html
var uiFS embed.FS

// defaultMonacoBase is the AMD loader root for the diff editor. The page falls
// back to plain JSON if it cannot be fetched, so an offline machine still gets
// readable data.
const defaultMonacoBase = "https://cdn.jsdelivr.net/npm/monaco-editor@0.52.2/min/vs"

// runUI keeps `doctest ui` working: it is `doctest data <dir> --web` with its
// own help text, so there is exactly one capture + serve implementation.
func runUI(io stdio, args []string) error {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprint(io.Out(), uiUsage)
			return nil
		}
	}
	return runData(io, append(append([]string(nil), args...), "--web"))
}

// serveExplorer serves the page and its JSON API until the process is stopped.
func serveExplorer(io stdio, payload dataPayload, addr string, open bool, monacoBase string) error {
	var mu sync.Mutex

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		b, readErr := uiFS.ReadFile("ui_page.html")
		if readErr != nil {
			http.Error(w, readErr.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]string{"monacoBase": monacoBase})
	})
	mux.HandleFunc("/api/nodes", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.Encode(payload)
	})
	mux.HandleFunc("/api/refresh", func(w http.ResponseWriter, r *http.Request) {
		next, refreshErr := refreshPayload(payload)
		if refreshErr != nil {
			http.Error(w, refreshErr.Error(), 500)
			return
		}
		mu.Lock()
		payload = next
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(payload)
	})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Fprintf(io.Out(), "serving %s\n", url)
	fmt.Fprintf(io.Err(), "ctrl-c to stop\n")
	if open {
		openBrowser(url)
	}
	srv := &http.Server{Handler: mux}
	return srv.Serve(ln)
}

// refreshPayload re-captures the same roots (the page's Reload button).
func refreshPayload(prev dataPayload) (dataPayload, error) {
	roots := make([]string, 0, len(prev.Roots))
	for _, r := range prev.Roots {
		roots = append(roots, r.Root)
	}
	results, err := capture.CaptureRoots(roots, capture.Options{})
	if err != nil {
		return prev, err
	}
	return dataPayload{Roots: results}, nil
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Stdout = nil
	cmd.Stderr = nil
	_ = cmd.Start()
}

var _ = os.Getenv
