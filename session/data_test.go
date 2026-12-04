package session

import (
	"sync/atomic"
	"testing"
)

func TestGetOrInitDataCallsInitOnce(t *testing.T) {
	var d Doctest
	var calls int32
	init := func() any {
		atomic.AddInt32(&calls, 1)
		return "ctx"
	}
	if got := d.GetOrInitData(init); got != "ctx" {
		t.Fatalf("first call = %v, want ctx", got)
	}
	if got := d.GetOrInitData(init); got != "ctx" {
		t.Fatalf("second call = %v, want ctx", got)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("init called %d times, want 1", got)
	}
	if got := d.Data(); got != "ctx" {
		t.Fatalf("Data() = %v, want ctx", got)
	}
}

func TestGetOrInitDataKeepsZeroValue(t *testing.T) {
	// A nil return is a legitimate "nothing declared" answer for the first
	// call; the next call must be able to fill the slot.
	var d Doctest
	if got := d.GetOrInitData(func() any { return nil }); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	if got := d.GetOrInitData(func() any { return 7 }); got != 7 {
		t.Fatalf("got %v, want 7", got)
	}
}

func TestGetOrInitDataNilInit(t *testing.T) {
	var d Doctest
	if got := d.GetOrInitData(nil); got != nil {
		t.Fatalf("got %v, want nil", got)
	}
	if d.Data() != nil {
		t.Fatalf("Data() = %v, want nil", d.Data())
	}
}

func TestSetDataOverrides(t *testing.T) {
	var d Doctest
	d.SetData("a")
	if got := d.Data(); got != "a" {
		t.Fatalf("Data() = %v, want a", got)
	}
	d.SetData("b")
	if got := d.Data(); got != "b" {
		t.Fatalf("Data() = %v, want b", got)
	}
	if got := d.GetOrInitData(func() any { return "c" }); got != "b" {
		t.Fatalf("GetOrInitData = %v, want b", got)
	}
}

func TestNilDoctestData(t *testing.T) {
	var d *Doctest
	if got := d.GetOrInitData(func() any { return 1 }); got != nil {
		t.Fatalf("GetOrInitData on nil receiver = %v, want nil", got)
	}
	if got := d.Data(); got != nil {
		t.Fatalf("Data on nil receiver = %v, want nil", got)
	}
	d.SetData(1) // must not panic
}
