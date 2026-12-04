package nodedata

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSnapshotMarshalsContract(t *testing.T) {
	s := NewSnapshot("CheckCommitPayment/3.activation-result-is-approved", []string{
		"test/doctests/CheckCommitPayment/SETUP.md",
		"test/doctests/CheckCommitPayment/3.activation-result-is-approved/SETUP.md",
	})
	if err := s.SetData(map[string]any{"Region": "ID"}); err != nil {
		t.Fatalf("SetData: %v", err)
	}
	if err := s.SetRequest(map[string]any{"TotalTermNum": 6}); err != nil {
		t.Fatalf("SetRequest: %v", err)
	}
	s.Patches = []string{"uc.BffClient.CallUCReturn"}
	s.DurationMS = 812

	b, err := s.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"node", "setup", "data", "request", "patches", "duration_ms"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing %q in %s", key, b)
		}
	}
	if string(got["data"]) != `{"Region":"ID"}` {
		t.Fatalf("data = %s", got["data"])
	}
	if !strings.Contains(string(b), `"duration_ms":812`) {
		t.Fatalf("duration missing: %s", b)
	}
}

func TestSnapshotOmitsEmptyFields(t *testing.T) {
	s := NewSnapshot("", nil)
	b, err := s.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	for _, key := range []string{"setup", "data", "request", "patches", "error"} {
		if strings.Contains(string(b), `"`+key+`"`) {
			t.Fatalf("%q should be omitted: %s", key, b)
		}
	}
}

func TestSnapshotSetDataNilClears(t *testing.T) {
	s := NewSnapshot("a", nil)
	if err := s.SetData(map[string]any{"x": 1}); err != nil {
		t.Fatalf("SetData: %v", err)
	}
	if err := s.SetData(nil); err != nil {
		t.Fatalf("SetData(nil): %v", err)
	}
	if s.Data != nil {
		t.Fatalf("data = %s, want nil", s.Data)
	}
	if string(s.DataOrEmpty()) != "{}" {
		t.Fatalf("DataOrEmpty = %s", s.DataOrEmpty())
	}
}

func TestSnapshotSetDataUnsupported(t *testing.T) {
	s := NewSnapshot("a", nil)
	if err := s.SetData(func() {}); err == nil {
		t.Fatal("expected marshal error for func value")
	}
}

func TestCompareSnapshotsUsesEmptyData(t *testing.T) {
	parent := NewSnapshot("root", nil)
	child := NewSnapshot("root/1.a", nil)
	if err := child.SetData(map[string]any{"Region": "ID"}); err != nil {
		t.Fatalf("SetData: %v", err)
	}
	d, err := CompareSnapshots(parent, child)
	if err != nil {
		t.Fatalf("CompareSnapshots: %v", err)
	}
	if got, want := pathsOf(d), []string{"Region"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Added != 1 {
		t.Fatalf("counts = %+v", d)
	}
}
