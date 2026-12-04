package nodedata

import (
	"encoding/json"
	"reflect"
	"testing"
)

func diffOf(t *testing.T, parent, child string) *Diff {
	t.Helper()
	d, err := Compare(json.RawMessage(parent), json.RawMessage(child))
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	return d
}

func pathsOf(d *Diff) []string { return d.changePaths() }

func kindsOf(d *Diff) []Kind {
	out := make([]Kind, len(d.Changes))
	for i, c := range d.Changes {
		out[i] = c.Kind
	}
	return out
}

func TestCompareIdentical(t *testing.T) {
	doc := `{"Region":"ID","Users":[{"ID":1,"Status":2}]}`
	d := diffOf(t, doc, doc)
	if !d.Empty() {
		t.Fatalf("expected empty diff, got %v", pathsOf(d))
	}
	if d.Added+d.Changed+d.Removed != 0 {
		t.Fatalf("counts = %+v", d)
	}
}

func TestCompareAddedSubtreeIsOneChange(t *testing.T) {
	d := diffOf(t, `{"Region":"ID"}`, `{"Region":"ID","OrderInfos":[{"ID":1,"Amount":"2"}]}`)
	if got, want := pathsOf(d), []string{"OrderInfos"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if got, want := kindsOf(d), []Kind{KindAdded}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	if d.Added != 1 || d.Changed != 0 || d.Removed != 0 {
		t.Fatalf("counts = %+v", d)
	}
	// The whole subtree travels with the change, so the UI can show the row.
	var to []map[string]any
	if err := json.Unmarshal(d.Changes[0].To, &to); err != nil {
		t.Fatalf("unmarshal to: %v", err)
	}
	if len(to) != 1 || to[0]["Amount"] != "2" {
		t.Fatalf("to = %s", d.Changes[0].To)
	}
}

func TestCompareChangedScalar(t *testing.T) {
	d := diffOf(t, `{"TotalTermNum":0}`, `{"TotalTermNum":6}`)
	if got, want := pathsOf(d), []string{"TotalTermNum"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if string(d.Changes[0].From) != "0" || string(d.Changes[0].To) != "6" {
		t.Fatalf("from/to = %s/%s", d.Changes[0].From, d.Changes[0].To)
	}
}

func TestCompareRemovedSubtreeIsOneChange(t *testing.T) {
	d := diffOf(t, `{"OrderFees":[{"ID":1}]}`, `{}`)
	if got, want := pathsOf(d), []string{"OrderFees"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Removed != 1 || d.Added != 0 || d.Changed != 0 {
		t.Fatalf("counts = %+v", d)
	}
}

func TestCompareTypeChangeIsOneChange(t *testing.T) {
	d := diffOf(t, `{"Region":"ID"}`, `{"Region":{"Code":"ID"}}`)
	if got, want := pathsOf(d), []string{"Region"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Changes[0].Kind != KindChanged {
		t.Fatalf("kind = %s", d.Changes[0].Kind)
	}
	if string(d.Changes[0].From) != `"ID"` || string(d.Changes[0].To) != `{"Code":"ID"}` {
		t.Fatalf("from/to = %s/%s", d.Changes[0].From, d.Changes[0].To)
	}
}

func TestCompareArrayGrowAndShrink(t *testing.T) {
	grow := diffOf(t, `{"a":[1]}`, `{"a":[1,2]}`)
	if got, want := pathsOf(grow), []string{"a[1]"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("grow paths = %v, want %v", got, want)
	}
	shrink := diffOf(t, `{"a":[1,2]}`, `{"a":[1]}`)
	if got, want := pathsOf(shrink), []string{"a[1]"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("shrink paths = %v, want %v", got, want)
	}
}

func TestCompareArrayItemDescends(t *testing.T) {
	d := diffOf(t,
		`{"CheckoutInfos":[{"TotalAmount":"0"}]}`,
		`{"CheckoutInfos":[{"TotalAmount":"1500000.00"}]}`)
	if got, want := pathsOf(d), []string{"CheckoutInfos[0].TotalAmount"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestCompareNilParentIsEmptyWorld(t *testing.T) {
	d := diffOf(t, ``, `{"Region":"ID","Now":"t"}`)
	if got, want := pathsOf(d), []string{"Now", "Region"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Added != 2 || d.Changed != 0 || d.Removed != 0 {
		t.Fatalf("counts = %+v", d)
	}
}

func TestCompareNilChildIsAllRemoved(t *testing.T) {
	d := diffOf(t, `{"Region":"ID"}`, ``)
	if got, want := pathsOf(d), []string{"Region"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Removed != 1 {
		t.Fatalf("counts = %+v", d)
	}
}

func TestCompareKeepsLargeNumbersExact(t *testing.T) {
	d := diffOf(t, `{"ID":910015001}`, `{"ID":910015002}`)
	if string(d.Changes[0].From) != "910015001" || string(d.Changes[0].To) != "910015002" {
		t.Fatalf("from/to = %s/%s", d.Changes[0].From, d.Changes[0].To)
	}
}

func TestCompareStableOrder(t *testing.T) {
	// Keys are visited in sorted order so the panel does not jump between runs.
	d := diffOf(t, `{}`, `{"b":1,"a":2,"c":3}`)
	if got, want := pathsOf(d), []string{"a", "b", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

// TestCompareCheckCommitLevel is the shape the Testing Context panel is built
// around: three field changes, one added row, one removed row.
func TestCompareCheckCommitLevel(t *testing.T) {
	parent := `{
	  "Region": "ID",
	  "CheckoutInfos": [{
	    "CheckoutStatus": 1,
	    "TotalTermNum": 0,
	    "TotalAmount": "0"
	  }],
	  "OrderFees": [{"ID": 4017001, "FeeType": 1, "Amount": "30000.00"}]
	}`
	child := `{
	  "Region": "ID",
	  "CheckoutInfos": [{
	    "CheckoutStatus": 2,
	    "TotalTermNum": 6,
	    "TotalAmount": "1500000.00"
	  }],
	  "OrderInfos": [{"ID": 6017001, "TotalTermNum": 6}]
	}`
	d := diffOf(t, parent, child)
	want := []string{
		"CheckoutInfos[0].CheckoutStatus",
		"CheckoutInfos[0].TotalAmount",
		"CheckoutInfos[0].TotalTermNum",
		"OrderFees",
		"OrderInfos",
	}
	if got := pathsOf(d); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if d.Changed != 3 || d.Added != 1 || d.Removed != 1 {
		t.Fatalf("counts = %+v", d)
	}
}

func TestCompareInvalidJSON(t *testing.T) {
	if _, err := Compare(json.RawMessage("{"), json.RawMessage("{}")); err == nil {
		t.Fatal("expected error for invalid parent")
	}
	if _, err := Compare(json.RawMessage("{}"), json.RawMessage("{")); err == nil {
		t.Fatal("expected error for invalid child")
	}
}

func TestCompareSnapshotsFallsBackToRequest(t *testing.T) {
	parent := NewSnapshot("", nil)
	if err := parent.SetRequest(map[string]any{"PlatformUserID": "", "UserStatus": 0}); err != nil {
		t.Fatal(err)
	}
	child := NewSnapshot("1.a", nil)
	if err := child.SetRequest(map[string]any{"PlatformUserID": "doctest-1", "UserStatus": 2}); err != nil {
		t.Fatal(err)
	}
	d, err := CompareSnapshots(parent, child)
	if err != nil {
		t.Fatalf("CompareSnapshots: %v", err)
	}
	got := pathsOf(d)
	want := []string{"PlatformUserID", "UserStatus"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestCompareSnapshotsPrefersData(t *testing.T) {
	parent := NewSnapshot("", nil)
	if err := parent.SetData(map[string]any{"Region": "ID"}); err != nil {
		t.Fatal(err)
	}
	if err := parent.SetRequest(map[string]any{"PlatformUserID": "x"}); err != nil {
		t.Fatal(err)
	}
	child := NewSnapshot("1.a", nil)
	if err := child.SetData(map[string]any{"Region": "ID"}); err != nil {
		t.Fatal(err)
	}
	if err := child.SetRequest(map[string]any{"PlatformUserID": "y"}); err != nil {
		t.Fatal(err)
	}
	d, err := CompareSnapshots(parent, child)
	if err != nil {
		t.Fatalf("CompareSnapshots: %v", err)
	}
	if !d.Empty() {
		t.Fatalf("expected data comparison (empty), got %v", pathsOf(d))
	}
}
