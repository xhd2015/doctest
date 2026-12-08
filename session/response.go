package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const responseLimit = 32 * 1024

// RecordResponse optionally records a leaf's result for a local observer. It is
// deliberately best-effort: an unsupported value or a failed write must never
// alter the doctest verdict. When the environment variable is absent, no data
// is serialized or written.
func (d *Doctest) RecordResponse(response any, runErr error) {
	dir, ok := syscall.Getenv("DOCTEST_RESPONSE_DIR")
	if d == nil || !ok || dir == "" {
		return
	}
	// Custom MarshalJSON implementations can panic; observation must never turn
	// a passing test into a failure.
	defer func() { _ = recover() }()
	payload := map[string]any{}
	if runErr != nil {
		payload["error"] = runErr.Error()
	}
	data, err := json.Marshal(response)
	if err != nil {
		payload["serialization_error"] = err.Error()
	} else if len(data) > responseLimit {
		payload["truncated"] = true
		payload["total_bytes"] = len(data)
		payload["preview"] = strings.ToValidUTF8(string(data[:responseLimit]), "�")
	} else {
		payload["response"] = json.RawMessage(data)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return
	}
	leaf := filepath.ToSlash(d.Metrics.ParentLeaf)
	root := filepath.Clean(d.DOCTEST_ROOT)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	sum := sha256.Sum256([]byte(root + "\x00" + leaf))
	_ = os.WriteFile(filepath.Join(dir, hex.EncodeToString(sum[:])+".json"), encoded, 0600)
}
