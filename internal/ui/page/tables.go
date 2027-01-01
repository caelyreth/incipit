package page

import (
	"ekesti.dev/etch/gfx/text"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/motion"
)

// A table is its cells set out in a grid (profile.Grid): each cell one of
// its surfaces, laid at its column's width in a little room of its own,
// each row as tall as its tallest cell. Its columns take the text's width
// when their text fits on a line, the room to spare shared evenly; a table
// asking more wraps its long columns and keeps its short ones on a line. A
// table wider than the text spreads into the margins, as far each side,
// and one wider still shows as much as they hold, scrolled across within
// them. Set apart from the text around it (GroupTable's room), it reads as
// one thing on the page.
const (
	// cellPadX and cellPadY are a cell's room around its text, as shares
	// of the body's line.
	cellPadX = 0.4
	cellPadY = 0.2
	// leastColumn is the narrowest a column is set, in DIPs, so a table of
	// many columns still shows each; readColumn the least a column that
	// wraps keeps, in the body's lines, its longest word if wider.
	leastColumn = 32
	readColumn  = 4
)

// textShape configures wrapping and alignment when laying out a surface.
type textShape struct {
	Width        float32
	NoBreakWords bool
	Align        text.Align
	Justify      bool
	Balance      bool
}

// acrossScroll tracks a wide unit's horizontal scroll and elastic overscroll
// (used by wide tables and overflowing code blocks).
type acrossScroll struct {
	x     float32
	glide motion.Glide
	axis  components.ScrollAxis
}

// canPan reports whether a scroll state bounded by [0, limit] can pan further in dir.
func (s *acrossScroll) canPan(dir, limit float32) bool {
	if limit <= 0 || dir == 0 {
		return false
	}
	var cur float32
	if s != nil {
		cur = s.x
	}
	return dir < 0 && cur > 0 || dir > 0 && cur < limit
}

// pan shifts s directly by dx within [0, limit], stopping active wheel or glide
// motion, and reports whether s.x changed.
func (s *acrossScroll) pan(dx, limit float32) bool {
	if s == nil || limit <= 0 || dx == 0 {
		return false
	}
	next := max(0, min(s.x+dx, limit))
	if next == s.x {
		return false
	}
	s.glide.Cancel()
	s.axis.Snap(next)
	s.x = next
	return true
}

// tableLayout is a table's grid as it is laid out, in its unit.
type tableLayout struct {
	// columns are each column's left edge from the grid's and widths their
	// widths; rows are each row's top in the unit and heights theirs.
	columns, widths, rows, heights []float32
	// cells are each surface's cell, a row of -1 for one outside the grid.
	cells []profile.CellCoord
	// base and baseY are each surface's place with the grid unscrolled.
	base, baseY []float32
	header      bool
	// left is the grid's left edge in the unit unscrolled; overflow how far
	// it scrolls across what it shows (the unit's box), and scroll how far
	// it is scrolled as drawn, past an end while it pulls elastic there.
	left, overflow, scroll float32
	// in is what the page asked of the layout, and below, rowGap,
	// columnGap and apart the rooms it gave, in the unit, those across
	// unscrolled: under the foot, between two rows, between two columns,
	// and each that a carry opens, as in.apart has them.
	in                       tableIn
	below, rowGap, columnGap text.Rect
	apart                    [maxApart]text.Rect
	// natural are each row's height as its text sets it, before the
	// lines' motion; gone the rooms of the lines that left, as they close,
	// rows then columns.
	natural []float32
	gone    [2][]goneRoom
}

// goneRoom is the room a line that left still has, in the unit, those
// across unscrolled: drawn as it was kept, as strongly as alpha.
type goneRoom struct {
	room  text.Rect
	kept  keptLine
	alpha float32
}

// tableIn is what the page asks of a table's layout while its controls
// show, each as far as it has come: the room an area opens under the foot
// (below), between two rows before row, and between two columns before
// column; the rooms a carry opens before a line; the lines coming in; and
// a column's width as its border's drag sets it. Its zero value asks
// nothing.
type tableIn struct {
	below               float32
	row, column         int
	rowRoom, columnRoom float32
	apart               [maxApart]lineRoom
	// lines are the lines on their way, rows then columns; nil while they stand.
	lines *lineMotion
	sized int
	width float32
}

// lineMotion is how a table's lines are drawn on their way, rows then
// columns, by line: the extent each is drawn at (a row's height, a
// column's share of its width), -1 as laid out; how far each stands from
// its place; and the lines that left, closing.
type lineMotion struct {
	extent, offset [2][]float32
	gone           [2][]lineGone
}

// lineGone is a line that left: after line after (-1 before the first),
// its room, as strongly as alpha, drawn as kept; or, where a line took its
// place, within line cover at lead from its start.
type lineGone struct {
	after, cover int
	room, lead   float32
	alpha        float32
	kept         keptLine
}

// keptLine is a line as it was last laid out: its table's unit then, and
// its number there.
type keptLine struct {
	u     *unitLayout
	index int
}

// extentOf is how a line is drawn: as laid out, or as its motion has it.
func (lm *lineMotion) extentOf(axis, i int) (float32, bool) {
	if lm == nil || i >= len(lm.extent[axis]) || lm.extent[axis][i] < 0 {
		return 0, false
	}
	return lm.extent[axis][i], true
}

func (lm *lineMotion) offsetOf(axis, i int) float32 {
	if lm == nil || i >= len(lm.offset[axis]) {
		return 0
	}
	return lm.offset[axis][i]
}

// goneAfter are the lines that left after line i, uncovered.
func (lm *lineMotion) goneAfter(axis, i int) []lineGone {
	if lm == nil {
		return nil
	}
	var out []lineGone
	for _, g := range lm.gone[axis] {
		if g.after == i && g.cover < 0 {
			out = append(out, g)
		}
	}
	return out
}

// maxApart is how many rooms a carry has open at once in a table: the one
// it would land in and those it left, closing.
const maxApart = 3

// lineRoom is room before line at, among the rows or the columns.
type lineRoom struct {
	rows bool
	at   int
	room float32
}

// apartAt is the room the carry opens before line at.
func (in tableIn) apartAt(rows bool, at int) float32 {
	room := float32(0)
	for _, a := range in.apart {
		if a.rows == rows && a.at == at {
			room += a.room
		}
	}
	return room
}

// share is the share of its width a column is drawn at.
func (in tableIn) share(c int) float32 {
	if e, ok := in.lines.extentOf(1, c); ok {
		return e
	}
	return 1
}

// cellRect returns a cell's box in its unit, as the grid is scrolled.
func (t *tableLayout) cellRect(cc profile.CellCoord) text.Rect {
	return text.Rect{X: t.left - t.scroll + t.columns[cc.Column], Y: t.rows[cc.Row], W: t.widths[cc.Column], H: t.heights[cc.Row]}
}

// line is a row's box across what the table shows, or a column's down
// it, in its unit, as the grid is scrolled.
func (t *tableLayout) line(u *unitLayout, rows bool, i int) text.Rect {
	if rows {
		return text.Rect{X: u.box.X, Y: t.rows[i], W: u.box.W, H: t.heights[i]}
	}
	return text.Rect{X: t.left - t.scroll + t.columns[i], Y: u.box.Y, W: t.widths[i], H: u.box.H}
}

// rowAt and columnAt are the row and the column at a place across the
// unit, -1 past the grid.
func (t *tableLayout) rowAt(y float32) int {
	for r := range t.rows {
		if top := t.rows[r]; y >= top && y < top+t.heights[r] {
			return r
		}
	}
	return -1
}

func (t *tableLayout) columnAt(x float32) int {
	for c := range t.columns {
		if left := t.left - t.scroll + t.columns[c]; x >= left && x < left+t.widths[c] {
			return c
		}
	}
	return -1
}

// holdsCell reports whether surface index i is one of the grid's cells.
func (t *tableLayout) holdsCell(i int) bool {
	return t != nil && i < len(t.cells) && t.cells[i].Row >= 0
}

// cell returns the cell coordinate for surface index i.
func (t *tableLayout) cell(i int) profile.CellCoord {
	if t == nil || i < 0 || i >= len(t.cells) {
		return profile.CellCoord{Row: -1}
	}
	return t.cells[i]
}

// across is a room across the grid as it is scrolled.
func (t *tableLayout) across(r text.Rect) text.Rect {
	r.X -= t.scroll
	return r
}

// tableKind lays out, paints, animates, and handles pointer controls for tables.
type tableKind struct{ baseKind }

func (tableKind) margins() bool { return true }

// tableScroll returns a table's horizontal scroll state, creating it when create is true.
func (el *Element) tableScroll(id doc.ID, create bool) *acrossScroll {
	if !create {
		return recalled[acrossScroll](el, id, "scroll")
	}
	return memo(el, id, "scroll", func() *acrossScroll { return &acrossScroll{} })
}

// tableStateOf returns a table's control/flow state, creating it when create is true.
func (el *Element) tableStateOf(id doc.ID, create bool) *tableState {
	if !create {
		return recalled[tableState](el, id, "table")
	}
	return memo(el, id, "table", func() *tableState { return &tableState{row: -1, column: -1} })
}
