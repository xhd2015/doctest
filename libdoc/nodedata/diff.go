package nodedata

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

// Kind is what happened to one path between a parent and a child level.
type Kind string

const (
	// KindAdded means the child declares this fact and the parent does not.
	KindAdded Kind = "added"
	// KindChanged means both declare it with a different value.
	KindChanged Kind = "changed"
	// KindRemoved means the parent declares it and the child dropped it.
	KindRemoved Kind = "removed"
)

// Change is one difference. Added carries only To, Removed only From.
type Change struct {
	// Path is a dot/bracket path rooted at the document, e.g.
	// CheckoutInfos[0].TotalAmount.
	Path string `json:"path"`

	Kind Kind `json:"kind"`

	From json.RawMessage `json:"from,omitempty"`
	To   json.RawMessage `json:"to,omitempty"`
}

// Diff is the child level measured against its parent.
type Diff struct {
	Changes []Change `json:"changes"`

	Added   int `json:"added"`
	Changed int `json:"changed"`
	Removed int `json:"removed"`
}

// Empty reports whether the child declares exactly what the parent does.
func (d *Diff) Empty() bool { return d == nil || len(d.Changes) == 0 }

// Compare returns the differences between two JSON documents.
//
// A nil parent means "empty world": every top-level key of child is Added,
// which is how the root level is reported.
//
// Two rules keep the result readable, and they are deliberate:
//
//   - An added or removed value is reported once, for its whole subtree. Having
//     a level add OrderInfos[0] is one fact, not eleven leaf facts.
//   - Only values present on both sides are compared further. When their JSON
//     kinds differ (object vs string, array vs object) the pair is one Changed.
//
// Array elements are matched by index: reordering reports the moved elements as
// changed, it does not try to align them. Data contexts are keyed collections,
// so a reorder usually means the fixture changed shape and deserves a diff.
func Compare(parent, child json.RawMessage) (*Diff, error) {
	p, err := decode(parent, "parent")
	if err != nil {
		return nil, err
	}
	c, err := decode(child, "child")
	if err != nil {
		return nil, err
	}
	d := &Diff{Changes: []Change{}}
	compareNode("", p, c, d)
	return d, nil
}

// CompareSnapshots compares two captured levels.
//
// Data is the primary document. A level that declares no TestingContext yet is
// compared by its Request instead: that is all it declares today, and showing
// "the leaf adds five request fields" is truer than showing nothing. As soon as
// either side has data, data is what gets compared.
func CompareSnapshots(parent, child *Snapshot) (*Diff, error) {
	pdoc, cdoc := parent.DataOrEmpty(), child.DataOrEmpty()
	if isEmptyJSON(parent.Data) && isEmptyJSON(child.Data) {
		pdoc, cdoc = parent.RequestOrEmpty(), child.RequestOrEmpty()
	}
	return Compare(pdoc, cdoc)
}

// changePaths returns the paths of every change, in order. It exists so tests
// can assert the shape of a diff without repeating the JSON values.
func (d *Diff) changePaths() []string {
	if d == nil {
		return nil
	}
	out := make([]string, len(d.Changes))
	for i, c := range d.Changes {
		out[i] = c.Path
	}
	return out
}

func decode(raw json.RawMessage, side string) (any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep 910015001 exact; float64 would round large ids
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode %s: %w", side, err)
	}
	if v == nil {
		return map[string]any{}, nil
	}
	return v, nil
}

func compareNode(path string, parent, child any, d *Diff) {
	switch pv := parent.(type) {
	case map[string]any:
		cv, ok := child.(map[string]any)
		if !ok {
			d.changed(path, parent, child)
			return
		}
		keys := make([]string, 0, len(pv)+len(cv))
		seen := make(map[string]bool, len(pv))
		for k := range pv {
			seen[k] = true
			keys = append(keys, k)
		}
		for k := range cv {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			pvv, inParent := pv[k]
			cvv, inChild := cv[k]
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			switch {
			case inParent && !inChild:
				d.removed(childPath, pvv)
			case !inParent && inChild:
				d.added(childPath, cvv)
			default:
				compareNode(childPath, pvv, cvv, d)
			}
		}
	case []any:
		cv, ok := child.([]any)
		if !ok {
			d.changed(path, parent, child)
			return
		}
		n := len(pv)
		if len(cv) > n {
			n = len(cv)
		}
		for i := 0; i < n; i++ {
			itemPath := path + "[" + strconv.Itoa(i) + "]"
			switch {
			case i >= len(cv):
				d.removed(itemPath, pv[i])
			case i >= len(pv):
				d.added(itemPath, cv[i])
			default:
				compareNode(itemPath, pv[i], cv[i], d)
			}
		}
	default:
		if !sameScalar(parent, child) {
			d.changed(path, parent, child)
		}
	}
}

func (d *Diff) added(path string, v any) {
	d.Changes = append(d.Changes, Change{Path: path, Kind: KindAdded, To: mustJSON(v)})
	d.Added++
}

func (d *Diff) removed(path string, v any) {
	d.Changes = append(d.Changes, Change{Path: path, Kind: KindRemoved, From: mustJSON(v)})
	d.Removed++
}

func (d *Diff) changed(path string, from, to any) {
	d.Changes = append(d.Changes, Change{Path: path, Kind: KindChanged, From: mustJSON(from), To: mustJSON(to)})
	d.Changed++
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// Values come from decoding JSON, so they are always encodable.
		return json.RawMessage("null")
	}
	return b
}

// sameScalar compares two decoded JSON scalars by their exact encoding, so
// json.Number keeps its literal form (0 and 0.0 stay distinct, and 910015001
// never passes through float64).
func sameScalar(a, b any) bool {
	return bytes.Equal(mustJSON(a), mustJSON(b))
}
