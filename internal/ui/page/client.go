package page

import (
	"ekesti.dev/etch/gfx/geom"
	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/components"
)

// lastUnmark is the temporary commit UnmarkText writes so a following
// ReplaceText can roll it back: etch caches MarkedRange, unmarks, then
// replaces that cached range, which policies may already have rewritten.
type lastUnmark struct {
	valid   bool
	marked  input.TextRange
	version uint64
}

// client is the page's text-input client: the system's input methods see
// the surface the caret is in as their text, in UTF-16 indices of its
// laid-out text, and edit it through intents.
type client struct {
	el         *Element
	lastUnmark lastUnmark
}

func (c *client) clearLastUnmark() { c.lastUnmark = lastUnmark{} }

// surface is the laid-out surface holding the caret.
func (c *client) surface() (*surfaceLayout, *unitLayout, *stopAt) {
	ed := c.el.Editor
	if ed.layout == nil {
		return nil, nil, nil
	}
	pc, ok := ed.layout.lookup(ed.Selection().Head)
	if !ok || pc.surface == nil {
		return nil, nil, nil
	}
	return pc.surface, pc.unit, pc.stop
}

func clampRange(r input.TextRange, n int) input.TextRange {
	r.Start = min(max(r.Start, 0), n)
	r.End = min(max(r.End, r.Start), n)
	return r
}

func (c *client) TextForRange(r input.TextRange) (string, input.TextRange) {
	s, _, _ := c.surface()
	if s == nil {
		return "", input.TextRange{}
	}
	r = clampRange(r, utf16Len(s.text))
	return s.text[byteIndex(s.text, r.Start):byteIndex(s.text, r.End)], r
}

func (c *client) Selection() input.TextSelection {
	s, _, head := c.surface()
	if s == nil {
		return input.TextSelection{}
	}
	if s.hasMarked {
		return input.TextSelection{Range: input.TextRange{Start: s.compSel, End: s.compSel}}
	}
	ed := c.el.Editor
	sel := ed.Selection()
	anchor := head.u
	if pc, ok := ed.layout.lookup(sel.Anchor); ok && pc.surface == s {
		anchor = pc.stop.u
	}
	if anchor > head.u {
		return input.TextSelection{Range: input.TextRange{Start: head.u, End: anchor}, Reversed: true}
	}
	return input.TextSelection{Range: input.TextRange{Start: anchor, End: head.u}}
}

func (c *client) MarkedRange() (input.TextRange, bool) {
	s, _, _ := c.surface()
	if s == nil || !s.hasMarked {
		return input.TextRange{}, false
	}
	return s.marked, true
}

// selectRange selects a range of the caret's surface, as an input method
// replacing text other than the selection asks.
func (c *client) selectRange(r input.TextRange) {
	s, _, _ := c.surface()
	if s == nil {
		return
	}
	cur := c.Selection().Range
	if cur == r {
		return
	}
	a, b := s.nearest(r.Start), s.nearest(r.End)
	if a == nil || b == nil {
		return
	}
	ed := c.el.Editor
	ed.Do(vocab.Place{Stop: a.caret(), Clicks: 1}, ed.now())
	if b.caret() != a.caret() {
		ed.Do(vocab.Place{Stop: b.caret(), Clicks: 1, Extend: true}, ed.now())
	}
}

func (c *client) syncLayout() {
	ed := c.el.Editor
	if ed.layout == nil || ed.built.version != ed.Engine.Version() {
		ed.Relayout()
	}
}

func (c *client) ReplaceText(r *input.TextRange, text string) {
	ed := c.el.Editor
	c.syncLayout()
	composing := ed.view().Composition != nil
	lu := c.lastUnmark
	c.clearLastUnmark()
	if !composing && lu.valid && r != nil && *r == lu.marked && ed.Engine.Version() == lu.version {
		ed.Do(vocab.ReplaceUnmarked{Text: text}, ed.now())
		ed.Relayout()
		return
	}
	if r != nil && !composing {
		c.selectRange(*r)
	}
	switch {
	case composing:
		// The input method commits: its composition ends, and what it
		// commits is typed, whichever rule answers the typing.
		ed.Do(vocab.CancelComposition{}, ed.now())
		ed.Do(vocab.Type{Text: text}, ed.now())
	case text == "\n":
		ed.Do(vocab.Break{}, ed.now())
	default:
		// Text replaces the selection; empty text deletes it.
		ed.Do(vocab.Type{Text: text}, ed.now())
	}
	ed.Relayout()
}

func (c *client) SetMarkedText(r *input.TextRange, text string, sel input.TextRange) {
	c.el.tools.took = false
	c.clearLastUnmark()
	ed := c.el.Editor
	c.syncLayout()
	composing := ed.view().Composition != nil
	if text == "" {
		if composing {
			ed.Do(vocab.CancelComposition{}, ed.now())
		}
		ed.Relayout()
		return
	}
	if r != nil && !composing {
		c.selectRange(*r)
	}
	sel = clampRange(sel, utf16Len(text))
	ed.Do(vocab.Compose{Preedit: text, Selected: [2]int{byteIndex(text, sel.Start), byteIndex(text, sel.End)}}, ed.now())
	ed.Relayout()
}

func (c *client) UnmarkText() {
	ed := c.el.Editor
	if ed.view().Composition == nil {
		return
	}
	c.syncLayout()
	marked, ok := c.MarkedRange()
	if !ed.Do(vocab.UnmarkComposition{}, ed.now()) || !ok {
		ed.Relayout()
		return
	}
	ed.Relayout()
	c.lastUnmark = lastUnmark{valid: true, marked: marked, version: ed.Engine.Version()}
}

func (c *client) BoundsForRange(r input.TextRange) (geom.RectF, input.TextRange, bool) {
	s, u, _ := c.surface()
	if s == nil {
		return geom.RectF{}, r, false
	}
	r = clampRange(r, utf16Len(s.text))
	cr := s.caretRect(r.Start)
	if r.End > r.Start {
		if rects := s.layout.SelectionRects(r); len(rects) > 0 {
			cr = rects[0]
		}
	}
	x, y := u.origin(s)
	cr.X += x
	cr.Y += y
	return rectF(c.el.fromPage(cr)), r, true
}

func (c *client) IndexForPoint(x, y float64) (int, bool) {
	s, u, _ := c.surface()
	if s == nil {
		return 0, false
	}
	px, py := c.el.toPage(float32(x), float32(y))
	sx, sy := u.origin(s)
	if py < sy || py >= sy+s.h {
		return 0, false
	}
	return s.layout.IndexAt(components.PtF{X: px - sx, Y: py - sy}), true
}

var _ = text.Start
