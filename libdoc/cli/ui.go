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
	"strings"
	"sync"

	"github.com/xhd2015/doctest/libdoc/capture"
)

const uiUsage = `Usage: doctest ui [<dir>] [options]

Serves the level-data explorer: one row per tree level, and for the selected
level its TestingContext compared with the level above (side by side, or inline
on narrow screens).

Options:
  --addr HOST:PORT        Listen address (default 127.0.0.1:0)
  --monaco-base URL       Monaco AMD base (default the jsDelivr CDN; also
                          DOCTEST_MONACO_BASE). Point it at a local mirror offline.
  --open                  Open the page in the browser
  -h, --help              Show this help
`

//go:embed ui_page.html
var uiFS embed.FS

// defaultMonacoBase is the AMD loader root for the diff editor. The page falls
// back to plain JSON if it cannot be fetched, so an offline machine still gets
// readable data.
const defaultMonacoBase = "https://cdn.jsdelivr.net/npm/monaco-editor@0.52.2/min/vs"

// runUI implements `doctest ui`.
func runUI(io stdio, args []string) error {
	addr := "127.0.0.1:0"
	open := false
	monacoBase := os.Getenv("DOCTEST_MONACO_BASE")
	if monacoBase == "" {
		monacoBase = defaultMonacoBase
	}
	dir := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fmt.Fprint(io.Out(), uiUsage)
			return nil
		case a == "--open":
			open = true
		case a == "--monaco-base":
			if i+1 >= len(args) {
				return fmt.Errorf("--monaco-base needs a URL")
			}
			i++
			monacoBase = args[i]
		case strings.HasPrefix(a, "--monaco-base="):
			monacoBase = strings.TrimPrefix(a, "--monaco-base=")
		case a == "--addr":
			if i+1 >= len(args) {
				return fmt.Errorf("--addr needs a value")
			}
			i++
			addr = args[i]
		case strings.HasPrefix(a, "--addr="):
			addr = strings.TrimPrefix(a, "--addr=")
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s (see doctest ui --help)", a)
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

	fmt.Fprintf(io.Err(), "capturing %s ...\n", root)
	var mu sync.Mutex
	payload, err := capturePayload(root)
	if err != nil {
		return err
	}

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
		next, refreshErr := capturePayload(root)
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

func capturePayload(root string) (map[string]any, error) {
	results, err := capture.Capture(root, capture.Options{})
	if err != nil {
		return nil, err
	}
	return map[string]any{"root": root, "nodes": results}, nil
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
