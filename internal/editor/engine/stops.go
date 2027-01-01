package engine

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// stopModel is a view's stop model over one document state, read from the
// presentation (§13.5): each unit's stop map, in page order. Notation is
// presented the same wherever the caret is, so every unit's stops are
// those the view shows.
type stopModel struct {
	pr    *present.Presenter
	prog  *policy.Program
	store *policy.Store
	r     doc.Reader
	view  *policy.View
}

// stopsFor returns the stop model builder of a view.
func (e *Engine) stopsFor(viewID uint64) policy.StopsFunc {
	pr := e.presenter(viewID)
	prog, store := e.prog, e.store
	return func(r doc.Reader, view *policy.View) policy.Stops {
		p := pr
		switch tx := r.(type) {
		case *doc.Snapshot:
			if tx.Root() != e.snap.Root() {
				// A snapshot that is not the page's, as what a guide's
				// trial of a command would make, must not take the view's
				// memo from the page's own nodes: each caret move would
				// present the page anew.
				p = pr.Scratch()
			}
		case *doc.Tx:
			if tx.Root() == tx.Base().Root() {
				// A transaction that has changed nothing reads as its
				// snapshot, which the view's presenter knows: a model
				// lives no longer than the reader it was made with.
				r = tx.Base()
				break
			}
			// A transaction changes its nodes in place, so the view's
			// presentations, memoised by node pointer, must not see it;
			// its units, which hold no node, it may share.
			p = pr.Scratch()
		default:
			p = present.NewPresenter(prog.Profile())
		}
		return &stopModel{pr: p, prog: prog, store: store, r: r, view: view}
	}
}

// Stops is the stop model of a view over the current document, as policies
// read it: for tests, and for hosts that need logical order.
func (e *Engine) Stops(viewID uint64) (policy.Stops, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.views[viewID]
	if !ok {
		return nil, false
	}
	view := *v
	return e.stopsFor(viewID)(e.snap, &view), true
}

// stops are unit i's stops, computed using projecting facts only (zero
// styling analyzers or item allocations), none for no unit.
func (m *stopModel) stops(i int) []present.Stop {
	return m.pr.UnitStops(m.prog, m.store, m.r, m.view, i)
}

// locate finds c among stops: exactly, or else the place it would stand,
// as the index of the last stop before it (-1 when none is).
func locate(r doc.Reader, stops []present.Stop, c doc.Caret) (int, bool) {
	before := -1
	for i, s := range stops {
		if s.Caret == c {
			return i, true
		}
		if s.Caret.Pos.Ref() == c.Pos.Ref() && doc.Compare(r, s.Caret, c) < 0 {
			before = i
		}
	}
	return before, false
}

func (m *stopModel) Step(c doc.Caret, dir vocab.Direction) (doc.Caret, bool) {
	if dir == 0 {
		dir = vocab.Forward
	}
	i, ok := m.pr.UnitAt(m.r, c.Pos)
	if !ok {
		return c, false
	}
	// A card's stops stand inside its box, between the box's two flow
	// stops, so motion passes through an inline object's own slot as it
	// passes through a block object's.
	stops := m.stops(i)
	if stops == nil {
		return c, false
	}
	j, exact := locate(m.r, stops, c)
	k := j
	if !exact && dir < 0 {
		// Not a stop itself: the stop before it is the first backward.
		k++
	}
	for {
		k += int(dir)
		if k < 0 || k >= len(stops) {
			break
		}
		if stops[k].Caret != c {
			return stops[k].Caret, true
		}
	}
	// Past the unit's edge: the nearest stop of the next unit with any.
	for u := i + int(dir); u >= 0; u += int(dir) {
		fs := m.stops(u)
		if fs == nil {
			break
		}
		if dir < 0 {
			for x := len(fs) - 1; x >= 0; x-- {
				if fs[x].Caret != c {
					return fs[x].Caret, true
				}
			}
			continue
		}
		for _, s := range fs {
			if s.Caret != c {
				return s.Caret, true
			}
		}
	}
	return c, false
}

func (m *stopModel) Edge(dir vocab.Direction) (doc.Caret, bool) {
	units := m.pr.Units(m.r)
	if dir < 0 {
		for i := range units {
			if fs := m.stops(i); len(fs) > 0 {
				return fs[0].Caret, true
			}
		}
		return doc.Caret{}, false
	}
	for i := len(units) - 1; i >= 0; i-- {
		if fs := m.stops(i); len(fs) > 0 {
			return fs[len(fs)-1].Caret, true
		}
	}
	return doc.Caret{}, false
}

// Normalize is total: a caret that is a stop stays; one at a position
// whose stop it is not takes the stop there nearest it toward the
// boundary, stop 0, so a place whose projected items went keeps its side
// of the content; a place between blocks that is no stop, as an object's
// gap with text beside it, takes the stop on its side in page order; any
// other takes the last stop before it in its unit, or the nearest stop of
// the page when no unit holds it, such as a gap between two text blocks.
func (m *stopModel) Normalize(c doc.Caret) doc.Caret {
	i, ok := m.pr.UnitAt(m.r, c.Pos)
	if !ok {
		return m.nearest(c)
	}
	stops := m.stops(i)
	if len(stops) == 0 {
		return m.nearest(c)
	}
	best := -1
	for k, s := range stops {
		if s.Caret == c {
			return c
		}
		if s.Caret.Pos != c.Pos {
			continue
		}
		toward := s.Caret.Stop <= c.Stop
		if c.Stop < 0 {
			toward = s.Caret.Stop >= c.Stop
		}
		if toward && (best < 0 || abs(s.Caret.Stop-c.Stop) < abs(stops[best].Caret.Stop-c.Stop)) {
			best = k
		}
	}
	if best >= 0 {
		return stops[best].Caret
	}
	if !isInline(m.r, c.Pos) {
		// A place between blocks that is no stop, as an object's gap where
		// text stands beside it: the text on its side, in page order.
		if doc.Compare(m.r, c, stops[0].Caret) < 0 {
			if prev, ok := m.previous(i); ok {
				return prev
			}
			return stops[0].Caret
		}
		return m.nearest(c)
	}
	if j, _ := locate(m.r, stops, doc.CaretAt(c.Pos)); j >= 0 {
		return stops[j].Caret
	}
	return stops[0].Caret
}

func isInline(r doc.Reader, pos doc.Pos) bool {
	n, ok := r.Node(pos.Node)
	return ok && pos.Slot < n.NumSlots() && n.Slot(pos.Slot).IsInline()
}

// previous is the last flow stop of the units before unit i.
func (m *stopModel) previous(i int) (doc.Caret, bool) {
	for u := i - 1; u >= 0; u-- {
		if fs := m.stops(u); len(fs) > 0 {
			return fs[len(fs)-1].Caret, true
		}
	}
	return doc.Caret{}, false
}

func (m *stopModel) Around(pos doc.Pos) (first, last int) {
	i, ok := m.pr.UnitAt(m.r, pos)
	if !ok {
		return 0, 0
	}
	for _, s := range m.stops(i) {
		if s.Caret.Pos == pos {
			first, last = min(first, s.Caret.Stop), max(last, s.Caret.Stop)
		}
	}
	return first, last
}

func (m *stopModel) Bound(c doc.Caret) doc.Pos {
	i, ok := m.pr.UnitAt(m.r, c.Pos)
	if !ok {
		return c.Pos
	}
	for _, s := range m.stops(i) {
		if s.Caret == c {
			return s.Bound(m.r)
		}
	}
	return c.Pos
}

// nearest is the first flow stop at or after c in page order, or the
// page's last stop when none is.
func (m *stopModel) nearest(c doc.Caret) doc.Caret {
	units := m.pr.Units(m.r)
	var last *doc.Caret
	for i := range units {
		fs := m.stops(i)
		if len(fs) == 0 {
			continue
		}
		if doc.Compare(m.r, fs[len(fs)-1].Caret, c) >= 0 {
			for _, s := range fs {
				if doc.Compare(m.r, s.Caret, c) >= 0 {
					return s.Caret
				}
			}
		}
		end := fs[len(fs)-1].Caret
		last = &end
	}
	if last != nil {
		return *last
	}
	return c
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
