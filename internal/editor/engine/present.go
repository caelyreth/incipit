package engine

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func (e *Engine) presenter(view uint64) *present.Presenter {
	p, ok := e.presenters[view]
	if !ok {
		p = present.NewPresenter(e.prog.Profile())
		e.presenters[view] = p
	}
	return p
}

// Units lists the page's presentation units in order.
func (e *Engine) Units(view uint64) []present.UnitRef {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.presenter(view).Units(e.snap)
}

// Present returns the presentations of units, memoised: an unchanged
// unit returns the same pointer.
func (e *Engine) Present(view uint64, ids []doc.ID) []*present.Presentation {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.views[view]
	if !ok {
		return make([]*present.Presentation, len(ids))
	}
	return e.presenter(view).Present(e.prog, e.store, e.snap, v, ids)
}

// Sketch returns stand-ins for every unit, in the order of Units, as a
// renderer places them without their text far from its view
// (present.Presenter.Sketch).
func (e *Engine) Sketch(view uint64) []*present.Presentation {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.presenter(view).Sketch(e.snap)
}

// UnitAt is the index in Units of the unit holding pos's stops, as
// present.Presenter.UnitAt finds it.
func (e *Engine) UnitAt(view uint64, pos doc.Pos) (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.presenter(view).UnitAt(e.snap, pos)
}

// Decorations returns a view's decorations over every unit.
func (e *Engine) Decorations(view uint64) present.Decorations {
	units := e.Units(view)
	ids := make([]doc.ID, len(units))
	for i, u := range units {
		ids[i] = u.ID
	}
	return e.DecorationsOf(view, e.Present(view, ids))
}

// DecorationsOf returns a view's decorations over the units presented as
// pres, which a renderer has just pulled with Present: they are not
// presented again.
func (e *Engine) DecorationsOf(view uint64, pres []*present.Presentation) present.Decorations {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.views[view]
	if !ok {
		return present.Decorations{}
	}
	d := present.Decorate(e.prog, e.store, e.snap, v, e.stopsFor(view), pres)
	d.Guides = e.guides(view, v, pres)
	return d
}

// guideKey is a comparable memo key for a view's key guides. When the caret is
// a collapsed stop-0 caret in a root-level plain prose paragraph with no
// composition, modes, scoped annotations, adjacent inline nodes, or touching
// guide-demanded facts, and the computed guides are empty, version is 0 so
// subsequent typing keystrokes in that paragraph skip all guide previews.
type guideKey struct {
	progVersion uint64
	shape       *doc.Shape
	blockID     doc.ID
	slot        int
	plainIdle   bool
	version     uint64
	sel         doc.Selection
	presLen     int
	presFirst   *present.Presentation
	presLast    *present.Presentation
}

type guideMemo struct {
	key    guideKey
	guides []present.Guide
}

func (e *Engine) guidePlainIdle(v *policy.View) (doc.ID, int, bool) {
	sel := v.Selection
	if sel.Kind != doc.SelectText || !sel.IsCollapsed() || sel.Head.Stop != 0 ||
		v.Modes.Len() != 0 || hasScopedAnnotations(v.Annotations) {
		return 0, 0, false
	}
	pos := sel.Head.Pos
	n, ok := e.snap.Node(pos.Node)
	if !ok || n.Kind() != e.snap.Schema().Plain() || pos.Slot >= n.NumSlots() || !n.Slot(pos.Slot).IsInline() {
		return 0, 0, false
	}
	parent, _, hasParent := e.snap.Parent(n.ID())
	if !hasParent || parent != e.snap.Root().ID() {
		return 0, 0, false
	}
	spec, ok := vocab.SlotSpec(e.snap, pos.Ref())
	if !ok || spec.Literal {
		return 0, 0, false
	}
	flat := n.Slot(pos.Slot).Content().Flat()
	off := pos.Offset
	// At offset 0, a backward crossing can enter the previous sibling block.
	if off <= 0 || off > len(flat) || flat[off-1] == doc.NodeByte {
		return 0, 0, false
	}
	if e.prog.GuideCrossesForward() && (off >= len(flat) || flat[off] == doc.NodeByte) {
		return 0, 0, false
	}
	if e.prog.GuideFactTouches(e.store, e.snap, v, sel.Head) {
		return 0, 0, false
	}
	return pos.Node, pos.Slot, true
}

func presTag(pres []*present.Presentation) (int, *present.Presentation, *present.Presentation) {
	n := len(pres)
	if n == 0 {
		return 0, nil, nil
	}
	return n, pres[0], pres[n-1]
}

// guides previews each guide's command and renders either the command's
// explicit PreviewHint or, for pure selection moves with no edits, the
// post-preview caret or selection range. The caller holds mu.
func (e *Engine) guides(viewID uint64, v *policy.View, pres []*present.Presentation) []present.Guide {
	if v.Composition != nil || e.prog.SuppressesGuides(v.Annotations) || len(e.prog.Guides()) == 0 {
		return nil
	}
	blockID, slot, plainIdle := e.guidePlainIdle(v)
	if plainIdle {
		pk := guideKey{
			progVersion: e.prog.Version(),
			shape:       e.snap.Shape(),
			blockID:     blockID,
			slot:        slot,
			plainIdle:   true,
		}
		if m, ok := e.guidesMemo[viewID]; ok && m.key == pk {
			return m.guides
		}
	}
	pLen, pFirst, pLast := presTag(pres)
	exactKey := guideKey{
		progVersion: e.prog.Version(),
		version:     e.version,
		sel:         v.Selection,
		presLen:     pLen,
		presFirst:   pFirst,
		presLast:    pLast,
	}
	if m, ok := e.guidesMemo[viewID]; ok && !m.key.plainIdle && m.key == exactKey {
		return m.guides
	}
	out := e.computeGuides(viewID, v, pres)
	if plainIdle && len(out) == 0 {
		e.guidesMemo[viewID] = guideMemo{
			key: guideKey{
				progVersion: e.prog.Version(),
				shape:       e.snap.Shape(),
				blockID:     blockID,
				slot:        slot,
				plainIdle:   true,
			},
			guides: nil,
		}
	} else {
		e.guidesMemo[viewID] = guideMemo{key: exactKey, guides: out}
	}
	return out
}

func (e *Engine) computeGuides(viewID uint64, v *policy.View, pres []*present.Presentation) []present.Guide {
	if v.Composition != nil || e.prog.SuppressesGuides(v.Annotations) {
		return nil
	}
	point := v.Selection.IsCollapsed()
	claimedKey := map[string]bool{}
	var out []present.Guide
	for _, g := range e.prog.Guides() {
		cmd, ok := e.prog.Command(g.Command)
		if !ok || cmd.Key != "" && claimedKey[cmd.Key] {
			continue
		}
		res, err := e.process(viewID, vocab.Input{Intent: cmd.Intent, At: e.at}, modeGuide)
		to := res.preview.Selection
		if err != nil || !res.preview.Available || to.IsCollapsed() != point {
			continue
		}
		var guide present.Guide
		if h := res.preview.Hint; h != nil {
			if !point {
				continue
			}
			guide = present.Guide{
				Command: g.Command,
				At:      h.At,
				Shift:   h.Shift,
				After:   h.After,
				Label:   h.Label,
			}
			if h.Label != "" {
				guide.At = h.From
				guide.Covers = present.Covers(e.snap, pres, h.From, h.To)
			} else if h.After != 0 {
				guide.At = to.Head
			}
		} else {
			if len(res.preview.Steps) > 0 || to == v.Selection {
				continue
			}
			guide = present.Guide{Command: g.Command, At: to.Head}
			if !point {
				pt, ok := present.SelectionPaint(e.snap, pres, to)
				if !ok {
					continue
				}
				guide.Covers = pt.Covers
			}
		}
		if cmd.Key != "" {
			claimedKey[cmd.Key] = true
		}
		out = append(out, guide)
	}
	return out
}

// Copy is the slice and plain text of what a view's selection covers: the
// range every edit of the selection reads, so a copy from before a marker
// holds its block.
func (e *Engine) Copy(viewID uint64) (vocab.Slice, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	v, ok := e.views[viewID]
	if !ok || (v.Selection.Kind == doc.SelectText && v.Selection.IsCollapsed()) {
		return vocab.Slice{}, ""
	}
	var s vocab.Slice
	if v.Selection.Kind == doc.SelectRegion {
		if rc, ok := v.Selection.Region.(vocab.RegionCopier); ok {
			s, _ = rc.Copy(e.snap)
		}
	} else {
		from, to := policy.SelectionRange(e.snap, e.stopsFor(viewID)(e.snap, v), v.Selection)
		s = vocab.Copy(e.snap, from, to)
	}
	return s, vocab.PlainText(e.prog.Profile(), s)
}
