// Package nodedata captures what one doctest tree level declares and compares
// it with the level above.
//
// A doctest tree is a directory tree. The root DOCTEST.md declares
// Request/Response/Run, every SETUP.md in the chain contributes facts, and a
// leaf's ASSERT.md checks the result. The facts live in the session data slot
// (session.Doctest.Data): the root SETUP creates the TestingContext, each
// deeper level appends its own part, Run only reads it.
//
// Capture runs the setup chain up to one level and marshals that slot. Nothing
// here runs tests: the value is already JSON-serialisable, which is the whole
// reason a DOM-free diff is possible.
//
// The diff is what the Testing Context panel shows behind "Diff with Parent":
// the child snapshot minus its parent, so a level reads as "this is the fact I
// introduce", not as "here is the whole world again".
package nodedata

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Snapshot is one level's captured data.
//
// Data holds whatever the level put in session.Doctest.Data (datamock's
// TxnTestingContext, a bff context, or a plain struct). Request holds the
// leaf's Request when the level is a leaf, because a leaf also states which
// request it asks; a container level leaves it empty.
type Snapshot struct {
	// Node is the tree-relative directory, "" for the root.
	Node string `json:"node"`

	// Setup is the setup chain that produced Data, root first.
	Setup []string `json:"setup,omitempty"`

	// Data is the TestingContext after the chain ran, or nil.
	Data json.RawMessage `json:"data,omitempty"`

	// Request is the leaf's Request after the chain ran, or nil.
	Request json.RawMessage `json:"request,omitempty"`

	// Patches names the seams this level replaces (mock.Patch targets, the
	// data-based adapter list). It answers "which mocks are installed here",
	// which Data alone cannot.
	Patches []string `json:"patches,omitempty"`

	// DurationMS is how long the setup-only run took.
	DurationMS int64 `json:"duration_ms"`

	// Error is set when the chain failed; Data is then the state at the
	// failure, which is still worth showing.
	Error string `json:"error,omitempty"`
}

// NewSnapshot starts a snapshot for one level.
func NewSnapshot(node string, setup []string) *Snapshot {
	return &Snapshot{Node: node, Setup: append([]string(nil), setup...)}
}

// SetData marshals v into the snapshot's data slot.
func (s *Snapshot) SetData(v any) error { return s.setJSON(&s.Data, "data", v) }

// SetRequest marshals v into the snapshot's request slot.
func (s *Snapshot) SetRequest(v any) error { return s.setJSON(&s.Request, "request", v) }

func (s *Snapshot) setJSON(dst *json.RawMessage, field string, v any) error {
	if v == nil {
		*dst = nil
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", field, err)
	}
	*dst = b
	return nil
}

// DataOrEmpty returns the data document, or an empty object when the level
// declared nothing. Compare uses it so an undeclared level behaves like {}.
func (s *Snapshot) DataOrEmpty() json.RawMessage {
	if s == nil || isEmptyJSON(s.Data) {
		return json.RawMessage("{}")
	}
	return s.Data
}

// isEmptyJSON reports whether a raw document is absent. A generated test that
// marshals a nil context writes "null", which is the same statement as "not
// declared" and must not count as data.
func isEmptyJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed == "" || trimmed == "null"
}

// RequestOrEmpty returns the request document, or an empty object.
func (s *Snapshot) RequestOrEmpty() json.RawMessage {
	if s == nil || isEmptyJSON(s.Request) {
		return json.RawMessage("{}")
	}
	return s.Request
}

// Bytes marshals the snapshot as reported to the UI.
func (s *Snapshot) Bytes() ([]byte, error) {
	return json.Marshal(s)
}

// EnvCaptureOut names the directory a capture run writes snapshot.json to.
// libdoc/capture sets it before invoking the runner; the generated test reads
// it at run time (see the capture block in libdoc/core).
const EnvCaptureOut = "DOCTEST_CAPTURE_OUT"

// ReadFile loads one snapshot written by a capture run.
func ReadFile(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	return &s, nil
}
