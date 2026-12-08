package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type panickingResponse struct{}

func (panickingResponse) MarshalJSON() ([]byte, error) { panic("unexpected serializer panic") }

func TestRecordResponseIsOptInAndBounded(t *testing.T) {
	dir := t.TempDir()
	d := &Doctest{DOCTEST_ROOT: "/example/tree", Metrics: Metrics{ParentLeaf: "branch/case"}}
	t.Setenv("DOCTEST_RESPONSE_DIR", "")
	d.RecordResponse(map[string]int{"n": 1}, nil)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("wrote without opt-in")
	}
	t.Setenv("DOCTEST_RESPONSE_DIR", dir)
	d.RecordResponse(map[string]int{"n": 1}, errors.New("run failed"))
	sum := sha256.Sum256([]byte("/example/tree\x00branch/case"))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Response map[string]int `json:"response"`
		Error    string         `json:"error"`
	}
	if err := json.Unmarshal(data, &got); err != nil || got.Response["n"] != 1 || got.Error != "run failed" {
		t.Fatalf("got %s: %v", data, err)
	}
	d.RecordResponse(strings.Repeat("x", responseLimit+10), nil)
	data, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"truncated":true`) {
		t.Fatalf("truncated: %s: %v", data, err)
	}
	d.RecordResponse(func() {}, nil)
	data, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"serialization_error"`) {
		t.Fatalf("unmarshalable: %s: %v", data, err)
	}
	d.RecordResponse(panickingResponse{}, nil) // must not panic or change the verdict
}
