package session

// Data is the doctest tree's per-level data slot.
//
// A doctest tree declares its data in the SETUP chain: the root SETUP.md
// creates the TestingContext, each level appends the facts that become true
// there, and Run only reads it. Keeping that object on the session — instead
// of a package-level variable — is what lets the harness dump one level's
// data in isolation and diff it against the level above.
//
// The slot is deliberately untyped: datamock's contexts (bff/txn/shared),
// pricing's own context and a hand-written struct all fit, and the harness
// only needs to marshal whatever is there.
//
// Setup is called by every leaf of the tree, so the slot belongs to one
// leaf run; it is never shared between leaves.

// GetOrInitData returns the session data, calling init exactly once when the
// slot has not been filled yet.
//
// A nil init leaves the slot empty. A nil receiver returns nil so that helper
// code can be written without a nil check.
func (d *Doctest) GetOrInitData(init func() any) any {
	if d == nil {
		return nil
	}
	if d.data != nil {
		return d.data
	}
	if init == nil {
		return nil
	}
	d.data = init()
	return d.data
}

// Data returns the session data, or nil when nothing was declared.
//
// This is what the level-data capture marshals after the setup chain has run.
func (d *Doctest) Data() any {
	if d == nil {
		return nil
	}
	return d.data
}

// SetData replaces the session data.
//
// Setups that build their context up-front use this instead of GetOrInitData;
// later levels still call GetOrInitData to extend the same value.
func (d *Doctest) SetData(v any) {
	if d == nil {
		return
	}
	d.data = v
}
