package page

import (
	"math"
	"time"

	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

const (
	// tableReach is how near a table the pointer calls up its controls,
	// in DIPs at the default UI size, and tableHold how near it keeps an
	// area open; tableEdge is how far within the table's foot or end the
	// pointer calls up the area there, and tableBorder how near a border
	// between two lines, in the gutter, one between them.
	tableReach  = controlReach
	tableHold   = 56
	tableEdge   = 12
	tableBorder = 8
	// gripLong and gripShort size a grip, gripIcon its icon, gripOff sets
	// it off what it moves; cornerSize is the corner's knob, borderGrab how
	// near a column's border a press takes it, and borderRing how wide it
	// lights.
	gripLong, gripShort, gripIcon, gripOff = 22, 16, 14, 4
	controlLane                            = gripOff + gripShort
	cornerSize                             = 10
	borderGrab                             = 4
	borderRing                             = 2

	dragSlop    = 3
	carryVeil   = 0.6
	madeFade    = 2 * components.MotionNormal
	carrySettle = 120 * time.Millisecond
)

// A table's controls.
const (
	partCells      part = "cells"
	partBorder     part = "border"
	partBelow      part = "below"
	partBeside     part = "beside"
	partRowArea    part = "row-area"
	partColumnArea part = "column-area"
	partCorner     part = "corner"
	partRowGrip    part = "row-grip"
	partColumnGrip part = "column-grip"
)

// tableState is what a table's controls keep besides their springs: where its
// row and column rooms stand, the border lit, the cells it had, the lines
// coming in, and the rooms a carry opens.
type tableState struct {
	below, rows, columns components.CreateGap
	made                 *tableMade
	row, column          int
	borderAt             int
	apart                []*apartRoom
	lines                [2]*flow
	lineOf               [2]map[doc.ID]doc.ID
	ids                  [2][]doc.ID
	wide                 map[doc.ID]float32
}

type apartRoom struct {
	rows   bool
	at     int
	target float32
	frame  bool
}

func (a *apartRoom) key(table doc.ID) springKey {
	name := "apart-columns"
	if a.rows {
		name = "apart-rows"
	}
	return springKey{unit: table, name: name, at: a.at, of: roomValue}
}

func (ts *tableState) apartRoom(rows bool, at int) *apartRoom {
	for _, a := range ts.apart {
		if a.rows == rows && a.at == at {
			return a
		}
	}
	a := &apartRoom{rows: rows, at: at}
	ts.apart = append(ts.apart, a)
	return a
}

func (ts *tableState) framed(rows bool, at int) bool {
	for _, a := range ts.apart {
		if a.rows == rows && a.at == at {
			return a.frame
		}
	}
	return false
}

func (ts *tableState) lineFlow(axis int) *flow {
	if ts.lines[axis] == nil {
		ts.lines[axis] = &flow{}
	}
	return ts.lines[axis]
}

func tableSpring(id doc.ID, name string, of valueKind) springKey {
	return springKey{unit: id, name: name, of: of}
}

func (el *Element) tableAreaRooms() (gap, inner, step, between float32) {
	size, ch := el.chromeSize(), el.controlMetrics().Height
	gap, inner = theme.Space06.DIPs(size), theme.Space08.DIPs(size)
	return gap, inner, ch + gap, ch + 2*inner
}

func tableBox(u *unitLayout) text.Rect {
	return text.Rect{X: u.x + u.box.X, Y: u.y + u.box.Y, W: u.box.W, H: u.box.H}
}

func (el *Element) tableGripRects(u *unitLayout, row, column int) (text.Rect, text.Rect, text.Rect) {
	t, b, scale := u.table, tableBox(u), el.chromeScale()
	long, short, off := gripLong*scale, gripShort*scale, gripOff*scale
	var rr, cr text.Rect
	if row >= 0 && row < len(t.rows) {
		rr = text.Rect{X: b.X - off - short, Y: u.y + t.rows[row] + (t.heights[row]-long)/2, W: short, H: long}
	}
	if column >= 0 && column < len(t.columns) {
		c := t.cellRect(profile.CellCoord{Column: column})
		x := max(b.X, min(u.x+c.X+(c.W-long)/2, b.X+b.W-long))
		cr = text.Rect{X: x, Y: b.Y - off - short, W: long, H: short}
	}
	size := cornerSize * scale
	return rr, cr, text.Rect{X: b.X + b.W - size/2, Y: b.Y + b.H - size/2, W: size, H: size}
}

type tableArea struct {
	part               part
	box                text.Rect
	alpha, icon, label float32
	shift              float32
	compact            bool
}

func (el *Element) tableAreas(u *unitLayout) []tableArea {
	t := u.table
	gap, inner, step, between := el.tableAreaRooms()
	var out []tableArea
	if b := t.below; b.H > 1 {
		reveal := min(1, b.H/step)
		out = append(out, tableArea{part: partBelow, alpha: reveal, icon: reveal, label: components.Smoothstep(reveal),
			box: text.Rect{X: u.x + b.X, Y: u.y + b.Y + gap, W: b.W, H: max(1, b.H-gap)}})
	}
	if reveal := el.springs.value(tableSpring(u.pres.Unit, "beside", shareValue)); reveal > 0.001 {
		b := tableBox(u)
		out = append(out, tableArea{part: partBeside, alpha: reveal, icon: 1, label: 1, shift: (1 - reveal) * -gap, compact: true,
			box: text.Rect{X: b.X + b.W + gap, Y: b.Y, W: el.controlMetrics().Height, H: b.H}})
	}
	if g := t.rowGap; g.H > 1 {
		reveal := min(1, g.H/between)
		out = append(out, tableArea{part: partRowArea, alpha: reveal, icon: reveal, label: components.Smoothstep(reveal),
			box: text.Rect{X: u.x + g.X, Y: u.y + g.Y + inner, W: g.W, H: max(1, g.H-2*inner)}})
	}
	if g := t.across(t.columnGap); g.W > 1 {
		reveal := min(1, g.W/between)
		out = append(out, tableArea{part: partColumnArea, alpha: reveal, icon: reveal, label: 1, compact: true,
			box: text.Rect{X: u.x + g.X + inner, Y: u.y + g.Y, W: max(1, g.W-2*inner), H: g.H}})
	}
	return out
}

func (el *Element) tableLinesAt(u *unitLayout, x, y float32) (int, int) {
	t, b := u.table, tableBox(u)
	reach := (gripOff + gripShort + 4) * el.chromeScale()
	row, column := -1, -1
	if x >= b.X-reach && x < b.X+b.W {
		row = t.rowAt(y - u.y)
	}
	if y >= b.Y-reach && y < b.Y+b.H {
		column = t.columnAt(x - u.x)
	}
	return row, column
}

func (el *Element) tableGripLines(u *unitLayout) (row, column int) {
	if el.near != u.pres.Unit {
		return -1, -1
	}
	x, y := el.toPage(el.pointer.X, el.pointer.Y)
	row, column = el.tableLinesAt(u, x, y)
	if held := el.heldTable(); held != nil && held.table == u.pres.Unit {
		switch held.part {
		case partRowGrip:
			row = held.at
		case partColumnGrip:
			column = held.at
		}
	}
	return row, column
}

func (tableKind) controls(el *Element, u *unitLayout) []control {
	t := u.table
	if t == nil {
		return nil
	}
	id := u.pres.Unit
	key := func(p part, at int) controlKey { return controlKey{unit: id, part: p, at: at} }
	scale := el.chromeScale()
	b := tableBox(u)
	out := []control{{key: key(partCells, 0), rect: b, menu: el.placeForMenu}}
	for c := range t.columns {
		cell := t.cellRect(profile.CellCoord{Column: c})
		edge := u.x + cell.X + cell.W
		if edge < b.X || edge > b.X+b.W+1 {
			continue
		}
		c := c
		out = append(out, control{key: key(partBorder, c), cursor: input.CursorResizeEW,
			rect: text.Rect{X: edge - borderGrab*scale, Y: b.Y, W: 2 * borderGrab * scale, H: b.H},
			press: func(x, y float32, clicks int, extend bool, _ time.Time) drag {
				return &borderDrag{tablePress: newTablePress(el, key(partBorder, c), x, y, clicks, extend), w0: t.widths[c]}
			}})
	}
	for _, a := range el.tableAreas(u) {
		if a.alpha <= 0.5 {
			continue
		}
		p := a.part
		out = append(out, control{key: key(p, 0), rect: a.box, cursor: input.CursorPointer,
			press: func(x, y float32, clicks int, extend bool, _ time.Time) drag {
				return &areaPress{tablePress: newTablePress(el, key(p, 0), x, y, clicks, extend)}
			}})
	}
	if el.near != id {
		return out
	}
	row, column := el.tableGripLines(u)
	rr, cr, corner := el.tableGripRects(u, row, column)
	out = append(out, control{key: key(partCorner, 0), rect: grown(corner, 3*scale, 3*scale), cursor: input.CursorResizeNWSE,
		press: func(x, y float32, clicks int, extend bool, _ time.Time) drag {
			return &cornerDrag{tablePress: newTablePress(el, key(partCorner, 0), x, y, clicks, extend), rows: len(t.rows), columns: len(t.columns)}
		}})
	for _, g := range []struct {
		rect text.Rect
		part part
		at   int
		rows bool
	}{{cr, partColumnGrip, column, false}, {rr, partRowGrip, row, true}} {
		if g.rect.W <= 0 {
			continue
		}
		g := g
		out = append(out, control{key: key(g.part, g.at), rect: g.rect, cursor: input.CursorGrab,
			press: func(x, y float32, clicks int, extend bool, at time.Time) drag {
				return newLineDrag(u, g.rows, newTablePress(el, key(g.part, g.at), x, y, clicks, extend), at)
			},
			menu: func(_, _ float32, at time.Time) {
				el.pickTableForMenu(id, g.rows, g.at, at)
			}})
	}
	return out
}

func (tableKind) reach(el *Element, u *unitLayout) text.Rect {
	t := u.table
	if t == nil {
		return text.Rect{}
	}
	scale := el.chromeScale()
	reach := tableReach * scale
	if _, open := el.tableStateOf(u.pres.Unit, true).below.Open(); open {
		reach = tableHold * scale
	}
	r := grown(tableBox(u), reach, reach)
	r.W += theme.Space06.DIPs(el.chromeSize()) + el.controlMetrics().Height
	r.H += t.below.H
	return r
}

func (tableKind) follow(el *Element, c components.Clock, u *unitLayout) {
	t := u.table
	if t == nil {
		return
	}
	ts := el.tableStateOf(u.pres.Unit, true)
	x, y := el.toPage(el.pointer.X, el.pointer.Y)
	scale := el.chromeScale()
	gap := theme.Space06.DIPs(el.chromeSize())
	beside := gap + el.controlMetrics().Height
	nearAt, nearOpen := ts.below.Open()
	edgeAt, rowAt, columnAt := -1, -1, -1
	rowNear, columnNear := float32(0), float32(0)
	if d, ok := el.drag.(*lineDrag); ok && d.moved {
		ts.below.Close()
		ts.rows.Close()
		ts.columns.Close()
	}
	if el.near == u.pres.Unit && el.drag == nil {
		b := tableBox(u)
		hold := func(side int) float32 {
			if nearOpen && nearAt == side {
				return tableHold * scale
			}
			return tableReach * scale
		}
		edge := tableEdge * scale
		bottom, right := b.Y+b.H, b.X+b.W
		foot := text.Rect{X: b.X - edge, Y: bottom - edge, W: b.W + 2*edge, H: edge + t.below.H + hold(0)}
		end := text.Rect{X: right - edge, Y: b.Y - edge, W: edge + beside + hold(1), H: b.H + 2*edge}
		inFoot, inEnd := contains(foot, x, y), contains(end, x, y)
		switch {
		case inFoot && inEnd && nearOpen:
			edgeAt = nearAt
		case inEnd && (!inFoot || abs32(x-right) < abs32(y-bottom)):
			edgeAt = 1
		case inFoot:
			edgeAt = 0
		}
		gutter, border := tableReach*scale, tableBorder*scale
		inRows := x >= b.X-gutter && x < b.X
		inColumns := y >= b.Y-gutter && y < b.Y && x >= b.X && x <= b.X+b.W
		var rowGap, columnGap text.Rect
		if g := t.rowGap; g.H > 0 {
			rowGap = grown(text.Rect{X: u.x + g.X - gutter, Y: u.y + g.Y, W: g.W + gutter, H: g.H}, 0, border)
		}
		if g := t.across(t.columnGap); g.W > 0 {
			columnGap = grown(text.Rect{X: u.x + g.X, Y: u.y + g.Y - gutter, W: g.W, H: g.H + gutter}, border, 0)
		}
		for r := 1; r < len(t.rows); r++ {
			at := u.y + t.rows[r]
			if inRows && abs32(y-at) <= border || contains(rowGap, x, y) && t.rowGap.Y < t.rows[r] {
				rowAt, rowNear = r, abs32(y-at)
				break
			}
		}
		for col := 1; col < len(t.columns); col++ {
			at := u.x + t.cellRect(profile.CellCoord{Column: col}).X
			if inColumns && abs32(x-at) <= border || contains(columnGap, x, y) && t.columnGap.X < t.columns[col] {
				columnAt, columnNear = col, abs32(x-at)
				break
			}
		}
	}
	_, rowsOpen := ts.rows.Open()
	_, columnsOpen := ts.columns.Open()
	switch {
	case rowsOpen:
		columnAt = -1
	case columnsOpen:
		rowAt = -1
	case rowAt >= 0 && columnAt >= 0 && rowNear <= columnNear:
		columnAt = -1
	case rowAt >= 0 && columnAt >= 0:
		rowAt = -1
	}
	ts.below.Follow(c, edgeAt)
	ts.rows.Follow(c, rowAt)
	ts.columns.Follow(c, columnAt)
	if !el.pointerIn {
		return
	}
	for _, a := range el.tableAreas(u) {
		if !contains(grown(a.box, tableBorder*scale, tableBorder*scale), x, y) {
			continue
		}
		switch a.part {
		case partBelow, partBeside:
			ts.below.HoldOver(true)
		case partRowArea:
			ts.rows.HoldOver(true)
		case partColumnArea:
			ts.columns.HoldOver(true)
		}
	}
}

// placeForMenu puts the caret in the cell a secondary click is on, unless
// the selection holds it already, so the table's commands act there.
func (el *Element) placeForMenu(x, y float32, at time.Time) {
	pl := el.Editor.layout
	if pl == nil {
		return
	}
	h, ok := pl.hit(x, y)
	if !ok {
		return
	}
	c := h.Stop
	r := el.Editor.Engine.Snapshot()
	if _, _, ok := profile.Locate(r, c.Pos.Node); !ok {
		return
	}
	sel := el.Editor.Selection()
	for _, piece := range vocab.SelectionExtent(r, sel) {
		if doc.Compare(r, piece.From, c) <= 0 && doc.Compare(r, c, piece.To) <= 0 {
			return
		}
	}
	el.Editor.Glance(vocab.Input{Intent: vocab.Place{Stop: c}, At: at})
}

func (el *Element) pickTableForMenu(table doc.ID, rows bool, line int, at time.Time) {
	if cr, ok := profile.CellRangeOf(el.Editor.Selection()); ok && cr.Table == table && cr.WholeRows == rows &&
		cr.WholeColumns == !rows && between(line, cr.Anchor, cr.Head, rows) {
		return
	}
	cc := profile.CellCoord{Row: line, Column: line}
	el.Editor.Do(vocab.Place{Region: profile.CellRange{Table: table, WholeRows: rows, WholeColumns: !rows, Anchor: cc, Head: cc}}, at)
}

func between(at int, a, b profile.CellCoord, rows bool) bool {
	from, to := a.Column, b.Column
	if rows {
		from, to = a.Row, b.Row
	}
	return at >= min(from, to) && at <= max(from, to)
}

// --- table motion ---------------------------------------------------------

func (tableKind) step(el *Element, u *unitLayout, in *objectIn) {
	t := u.table
	if t == nil {
		return
	}
	id := u.pres.Unit
	ts := el.tableStateOf(id, true)
	if m := ts.made; m != nil && el.springs.now.Sub(m.at) > madeFade {
		ts.made = nil
	}
	_, _, step, between := el.tableAreaRooms()
	belowAt, belowOpen := ts.below.Open()
	rowsAt, rowsOpen := ts.rows.Open()
	columnsAt, columnsOpen := ts.columns.Open()
	hot, held := el.hotKey, el.heldTable()
	open := func(is bool, v float32) float32 {
		if is {
			return v
		}
		return 0
	}
	follow := func(name string, of valueKind, target float32) float32 {
		return el.springs.follow(tableSpring(id, name, of), target, chromeFollow)
	}
	below := follow("below", roomValue, open(belowOpen && belowAt == 0, step))
	follow("beside", shareValue, open(belowOpen && belowAt == 1, 1))
	if rowsOpen {
		ts.row = rowsAt
	}
	rowRoom := follow("row-room", roomValue, open(rowsOpen, between))
	if columnsOpen {
		ts.column = columnsAt
	}
	columnRoom := follow("column-room", roomValue, open(columnsOpen, between))
	mine := held != nil && held.table == id
	follow("grips", shareValue, open(el.near == id && (el.drag == nil || mine), 1))
	if hot.unit == id && hot.part == partBorder {
		ts.borderAt = hot.at
	}
	follow("border", shareValue, open(hot.unit == id && hot.part == partBorder, 1))
	el.springs.follow(tableSpring(id, "press", shareValue), open(mine && isTableArea(held.part), 1), pressFollow)
	lines := el.flowTableLines(u, ts)
	el.stepTableApart(id, ts)
	tin := tableIn{}
	if below >= 0.5 {
		tin.below = below
	}
	if rowRoom >= 0.5 {
		tin.row, tin.rowRoom = ts.row, rowRoom
	}
	if columnRoom >= 0.5 {
		tin.column, tin.columnRoom = ts.column, columnRoom
	}
	k := 0
	for _, a := range ts.apart {
		if v := el.springs.value(a.key(id)); v >= 0.5 && k < maxApart {
			tin.apart[k] = lineRoom{rows: a.rows, at: a.at, room: v}
			k++
		}
	}
	tin.lines = lines
	in.table = tin
}

func (tableKind) anchor(el *Element, was *unitLayout, wasY float32, u *unitLayout) (float32, bool) {
	id := u.pres.Unit
	ts := el.tableStateOf(id, true)
	_, opening := ts.rows.Open()
	if was.table == nil || u.table == nil || !opening && el.springs.value(tableSpring(id, "row-room", roomValue)) <= 0 {
		return 0, false
	}
	about := func(t *tableLayout) (float32, bool) {
		if ts.row <= 0 || ts.row >= len(t.rows) {
			return 0, false
		}
		y := t.rows[ts.row]
		if t.in.row == ts.row {
			y -= t.rowGap.H / 2
		}
		return y, true
	}
	from, ok := about(was.table)
	to, ok2 := about(u.table)
	if !ok || !ok2 {
		return 0, false
	}
	return u.y + to - (wasY + from), true
}

func isTableArea(p part) bool {
	return p == partBelow || p == partBeside || p == partRowArea || p == partColumnArea
}

func (el *Element) flowTableLines(u *unitLayout, ts *tableState) *lineMotion {
	t := u.table
	now, animate := el.springs.now, el.springs.animate
	n := [2]int{len(t.rows), len(t.columns)}
	var cells [2][][]doc.ID
	for axis := range cells {
		cells[axis] = make([][]doc.ID, n[axis])
	}
	for i, cc := range t.cells {
		if cc.Row < 0 || i >= len(u.pres.Surfaces) {
			continue
		}
		c := u.pres.Surfaces[i].Flow.Slot.Node
		cells[0][cc.Row] = append(cells[0][cc.Row], c)
		cells[1][cc.Column] = append(cells[1][cc.Column], c)
	}
	if ts.wide == nil {
		ts.wide = map[doc.ID]float32{}
	}
	lm := &lineMotion{}
	moving, any := false, false
	for axis := range 2 {
		ids := make([]doc.ID, n[axis])
		of := map[doc.ID]doc.ID{}
		taken := map[doc.ID]bool{}
		for k, cs := range cells[axis] {
			for _, c := range cs {
				if was, ok := ts.lineOf[axis][c]; ok && !taken[was] {
					ids[k] = was
					break
				}
			}
			for _, c := range cs {
				if ids[k] != 0 {
					break
				}
				if !taken[c] {
					ids[k] = c
				}
			}
			taken[ids[k]] = true
			for _, c := range cs {
				of[c] = ids[k]
			}
		}
		f := ts.lineFlow(axis)
		same := f.holds(ids)
		in := make([]flowIn, n[axis])
		at := float32(0)
		for k, id := range ids {
			extent, drawn := float32(0), float32(0)
			if axis == 0 {
				extent, drawn = t.natural[k], t.rows[k]
			} else {
				drawn = t.columns[k]
				if _, asked := t.in.lines.extentOf(1, k); !asked || !f.knows(id) {
					ts.wide[id] = t.widths[k]
				}
				extent = ts.wide[id]
			}
			if same {
				f.saw(id, drawn)
			}
			in[k] = flowIn{id: id, place: at, extent: extent, moves: true, kept: keptLine{u: u, index: k}}
			if m := ts.made; m != nil && m.column == (axis == 1) && m.index == k && !f.knows(id) {
				in[k].from = m.from * extent
			}
			at += extent
		}
		f.tell(in, nil, now, animate)
		ts.lineOf[axis], ts.ids[axis] = of, ids
		moving = f.step(now, animate) || moving
		lm.extent[axis] = make([]float32, n[axis])
		lm.offset[axis] = make([]float32, n[axis])
		index := make(map[doc.ID]int, n[axis])
		for k, id := range ids {
			index[id] = k
			e, _, o := f.drawn(id, in[k].extent)
			lm.extent[axis][k], lm.offset[axis][k] = -1, o
			if e != in[k].extent {
				lm.extent[axis][k] = e
				if axis == 1 {
					lm.extent[axis][k] = e / max(in[k].extent, 1)
				}
				any = true
			}
			any = any || o != 0
		}
		for _, x := range f.exits {
			after, cover := -1, -1
			if k, ok := index[x.after]; ok {
				after = k
			} else if x.after != 0 {
				continue
			}
			if x.cover != 0 {
				k, ok := index[x.cover]
				if !ok {
					continue
				}
				cover = k
			}
			lm.gone[axis] = append(lm.gone[axis], lineGone{after: after, cover: cover, room: x.extent.Value(), lead: x.lead,
				alpha: x.alpha.Value(), kept: x.kept.(keptLine)})
			any = true
		}
	}
	if moving {
		el.springs.moving = true
	}
	if !any {
		return nil
	}
	return lm
}

func (el *Element) stepTableApart(id doc.ID, ts *tableState) {
	if d, ok := el.drag.(*lineDrag); ok && d.moved && d.table == id {
		if d.over != d.to {
			if left := carrySettle - el.springs.now.Sub(d.since); el.springs.animate && left > 0 {
				el.springs.moving = true
			} else {
				d.to = d.over
			}
		}
		for _, a := range ts.apart {
			if a.frame && (a.rows != d.rows || a.at != d.to) {
				a.target = 0
			}
		}
		if d.moves(d.to) {
			a := ts.apartRoom(d.rows, d.to)
			a.target, a.frame = d.size, true
		}
	}
	kept := ts.apart[:0]
	for _, a := range ts.apart {
		v := el.springs.follow(a.key(id), a.target, carryPart)
		if a.target > 0 || v >= 0.5 {
			kept = append(kept, a)
		}
	}
	ts.apart = kept
}

// --- table drags ----------------------------------------------------------

type tablePress struct {
	el           *Element
	table        doc.ID
	part         part
	at           int
	clicks       int
	extend       bool
	x0, y0, x, y float32
	moved        bool
}

func newTablePress(el *Element, k controlKey, x, y float32, clicks int, extend bool) tablePress {
	return tablePress{el: el, table: k.unit, part: k.part, at: k.at, clicks: clicks, extend: extend, x0: x, y0: y, x: x, y: y}
}

func (p *tablePress) key() controlKey      { return controlKey{unit: p.table, part: p.part, at: p.at} }
func (p *tablePress) pressOf() *tablePress { return p }

func (p *tablePress) follow(x, y float32) bool {
	p.x, p.y = x, y
	if !p.moved && max(abs32(x-p.x0), abs32(y-p.y0)) >= dragSlop {
		p.moved = true
	}
	return p.moved
}

func (p *tablePress) unit() *unitLayout {
	if p.el.Editor.layout == nil {
		return nil
	}
	u := p.el.Editor.layout.unitOf(p.table)
	if u == nil || u.table == nil {
		return nil
	}
	return u
}

func (el *Element) heldTable() *tablePress {
	if d, ok := el.drag.(interface{ pressOf() *tablePress }); ok {
		return d.pressOf()
	}
	return nil
}

type lineDrag struct {
	tablePress
	rows  bool
	start text.Rect
	mids  []float32
	size  float32
	over  int
	since time.Time
	to    int
}

func newLineDrag(u *unitLayout, rows bool, p tablePress, at time.Time) *lineDrag {
	t := u.table
	d := &lineDrag{tablePress: p, rows: rows, start: t.line(u, rows, p.at), over: p.at, to: p.at, since: at}
	n := len(t.columns)
	if rows {
		n = len(t.rows)
	}
	for i := range n {
		r := t.line(u, rows, i)
		if rows {
			d.mids = append(d.mids, r.Y+r.H/2)
		} else {
			d.mids = append(d.mids, r.X+r.W/2)
		}
	}
	d.size = d.start.W
	if rows {
		d.size = d.start.H
	}
	return d
}

func (d *lineDrag) cursor() input.Cursor {
	if d.moved {
		return input.CursorGrabbing
	}
	return input.CursorGrab
}

func (d *lineDrag) corner() components.PtF {
	if d.rows {
		return components.PtF{X: d.start.X, Y: d.start.Y + d.y - d.y0}
	}
	return components.PtF{X: d.start.X + d.x - d.x0, Y: d.start.Y}
}

func (d *lineDrag) moves(slot int) bool { return slot != d.tablePress.at && slot != d.tablePress.at+1 }

func (d *lineDrag) move(x, y float32, at time.Time) {
	if !d.follow(x, y) {
		return
	}
	corner := d.corner()
	middle := corner.X + d.size/2
	if d.rows {
		middle = corner.Y + d.size/2
	}
	over := 0
	for _, mid := range d.mids {
		if mid < middle {
			over++
		}
	}
	if over != d.over {
		d.over, d.since = over, at
	}
}

func (d *lineDrag) finish(canceled bool, at time.Time) {
	switch {
	case d.moved:
		d.drop(canceled, at)
	case !canceled:
		axis := profile.Rows
		if !d.rows {
			axis = profile.Columns
		}
		cr := profile.CellRange{Table: d.table, WholeRows: axis == profile.Rows, WholeColumns: axis == profile.Columns}
		line := profile.CellCoord{Row: d.tablePress.at, Column: d.tablePress.at}
		cr.Anchor, cr.Head = line, line
		if prev, ok := profile.CellRangeOf(d.el.Editor.Selection()); d.extend && ok && prev.Table == d.table &&
			prev.WholeRows == cr.WholeRows && prev.WholeColumns == cr.WholeColumns {
			cr.Anchor = prev.Anchor
		}
		d.el.Editor.Do(vocab.Place{Region: cr}, at)
	}
}

func (d *lineDrag) drop(canceled bool, at time.Time) {
	el := d.el
	from := d.tablePress.at
	d.to = d.over
	ts := el.tableStateOf(d.table, true)
	axis, corner := 1, d.corner().X
	if d.rows {
		axis, corner = 0, d.corner().Y
	}
	if from < len(ts.ids[axis]) {
		ts.lineFlow(axis).from(ts.ids[axis][from], corner, el.springs.now)
	}
	for _, a := range ts.apart {
		if a.frame && a.target > 0 {
			a.target = 0
			el.springs.jump(a.key(d.table), 0)
		}
		a.frame = false
	}
	if canceled || !d.moves(d.to) {
		return
	}
	grid := profile.Columns
	if d.rows {
		grid = profile.Rows
	}
	to := carryIndex(from, d.to)
	el.Editor.Do(profile.EditGrid{Op: profile.GridMove, Axis: grid, Table: d.table, At: from, Count: 1, To: to}, at)
}

func carryIndex(from, slot int) int {
	if slot > from {
		return slot - 1
	}
	return slot
}

type cornerDrag struct {
	tablePress
	rows, columns int
}

func (d *cornerDrag) cursor() input.Cursor { return input.CursorResizeNWSE }

func (d *cornerDrag) move(x, y float32, _ time.Time) {
	u := d.unit()
	if !d.follow(x, y) || u == nil {
		return
	}
	t := u.table
	rows, columns := len(t.rows), len(t.columns)
	cellW := t.columns[columns-1] + t.widths[columns-1]
	cellH := t.rows[rows-1] + t.heights[rows-1]
	d.columns = max(1, columns+int(math.Round(float64((x-d.x0)/(cellW/float32(columns))))))
	d.rows = max(1, rows+int(math.Round(float64((y-d.y0)/(cellH/float32(rows))))))
}

func (d *cornerDrag) finish(canceled bool, at time.Time) {
	u := d.unit()
	switch {
	case canceled || u == nil:
	case !d.moved:
		d.el.Editor.Do(vocab.Place{Node: d.table}, at)
	case d.rows != len(u.table.rows) || d.columns != len(u.table.columns):
		d.el.Editor.Do(profile.ResizeTable{Table: d.table, Rows: d.rows, Columns: d.columns}, at)
	}
}

type borderDrag struct {
	tablePress
	w0 float32
}

func (d *borderDrag) cursor() input.Cursor           { return input.CursorResizeEW }
func (d *borderDrag) move(x, y float32, _ time.Time) { d.follow(x, y) }
func (d *borderDrag) width() float32                 { return max(d.w0+d.x-d.x0, leastColumn) }

func (d *borderDrag) ask(asks map[doc.ID]objectIn) {
	if !d.moved {
		return
	}
	in := askOf(asks, d.table)
	in.table = tableIn{sized: d.tablePress.at, width: d.width()}
	asks[d.table] = in
}

func (d *borderDrag) finish(canceled bool, at time.Time) {
	u := d.unit()
	if canceled || u == nil {
		return
	}
	var col profile.Column
	if shape := profile.TableShapeOf(u.pres.Node); d.tablePress.at < len(shape.Columns) {
		col = shape.Columns[d.tablePress.at]
	}
	switch {
	case vocab.StepOf(d.clicks) == vocab.DoubleClick && !d.moved:
		col.Fit, col.Width = !col.Fit, 0
	case d.moved:
		col.Width, col.Fit = int(math.Round(float64(d.width()))), false
	default:
		return
	}
	d.el.Editor.Do(profile.ShapeColumn{Table: d.table, Column: d.tablePress.at, Shape: col}, at)
}

type areaPress struct {
	tablePress
}

func (d *areaPress) cursor() input.Cursor           { return input.CursorPointer }
func (d *areaPress) move(x, y float32, _ time.Time) { d.x, d.y = x, y }

func (d *areaPress) finish(canceled bool, at time.Time) {
	if u := d.unit(); !canceled && u != nil {
		d.el.useTableArea(u, d.part, at)
	}
}

type tableMade struct {
	column bool
	index  int
	from   float32
	at     time.Time
}

func (el *Element) useTableArea(u *unitLayout, p part, at time.Time) {
	t, id := u.table, u.pres.Unit
	ts := el.tableStateOf(id, true)
	rows, columns := len(t.rows), len(t.columns)
	rowShare := func(size float32) float32 { return min(1, size/max(1, t.heights[rows-1])) }
	room := func(name string) springKey { return tableSpring(id, name, roomValue) }
	axis, index, share := profile.Rows, rows, float32(0)
	switch p {
	case partBelow:
		ts.below.Use()
		index, share = rows, rowShare(t.below.H)
		el.springs.jump(room("below"), 0)
	case partBeside:
		ts.below.Use()
		axis, index = profile.Columns, columns
		el.springs.jump(tableSpring(id, "beside", shareValue), 0)
	case partRowArea:
		ts.rows.Use()
		index, share = ts.row, rowShare(t.rowGap.H)
		el.springs.jump(room("row-room"), 0)
	case partColumnArea:
		ts.columns.Use()
		axis, index = profile.Columns, ts.column
		share = min(1, t.columnGap.W*float32(columns+1)/max(1, u.box.W))
		el.springs.jump(room("column-room"), 0)
	}
	n := rows
	if axis == profile.Columns {
		n = columns
	}
	ts.made = &tableMade{column: axis == profile.Columns, index: index, from: share, at: at}
	in := profile.EditGrid{Op: profile.GridInsert, Axis: axis, Table: id, At: index, Count: 1, Before: true}
	if index >= n {
		in = profile.EditGrid{Op: profile.GridInsert, Axis: axis, Table: id, At: n - 1, Count: 1}
	}
	el.Editor.Do(in, at)
}
