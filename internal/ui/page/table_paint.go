package page

import (
	"fmt"
	"time"

	"ekesti.dev/etch/gfx/geom"
	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/ui"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/motion"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
)

// paint draws the grid beneath its cells' text, in each of its parts:
// the header's inset, the lines between the cells, and its edge; and the
// lines that left, as they were, in the rooms they still have.
func (tableKind) paint(el *Element, p components.VectorPainter, u *unitLayout, ux, uy float32) float32 {
	t := u.table
	if t == nil {
		return 0
	}
	for _, part := range t.parts(u.box) {
		part.X += ux
		part.Y += uy
		t.paintGrid(el, p, part, u.frame, ux, uy, true, true)
	}
	for axis, rooms := range t.gone {
		for _, g := range rooms {
			room := g.room
			if axis == 1 {
				room = t.across(room)
			}
			el.paintTableGone(p, axis == 0, g, room, ux, uy)
		}
	}
	return 0
}

// paintTableGone draws a line that left as it was kept, its cells' text within
// the room it still has, fading out.
func (el *Element) paintTableGone(p components.VectorPainter, rows bool, g goneRoom, room text.Rect, ux, uy float32) {
	ku := g.kept.u
	if ku == nil || ku.table == nil || g.alpha < 0.002 || room.W < 0.5 || room.H < 0.5 {
		return
	}
	kt := ku.table
	was := kt.line(ku, rows, g.kept.index)
	dx, dy := room.X-was.X, float32(0)
	if rows {
		dx, dy = 0, room.Y-was.Y
	}
	room.X += ux
	room.Y += uy
	clipRect(p, room, 0, func() {
		for i, s := range ku.surfaces {
			cc := kt.cells[i]
			if cc.Row < 0 || !(rows && cc.Row == g.kept.index || !rows && cc.Column == g.kept.index) {
				continue
			}
			sx, sy := ux+dx+s.x, uy+dy+s.y
			el.paintSurface(p, s, ux+dx, uy+dy, false, 1)
			// It fades into what the grid has under it: the header's
			// inset, or the page.
			ground := el.Theme.Surface.Page
			if kt.header && cc.Row == 0 {
				ground = el.Theme.Surface.Inset
			}
			fillRect(p, text.Rect{X: sx, Y: sy, W: s.w, H: s.h}, ground.WithAlpha(1-g.alpha), 0)
		}
	})
}

// furthest is the line gliding furthest from its place, over those
// gliding with it; false while none glides.
func (t *tableLayout) furthest() (axis, index int, ok bool) {
	lm := t.in.lines
	if lm == nil {
		return 0, 0, false
	}
	far := float32(0.5)
	for a := range lm.offset {
		for i, o := range lm.offset[a] {
			if o = max(o, -o); o > far {
				far, axis, index, ok = o, a, i, true
			}
		}
	}
	return axis, index, ok
}

// paintGrid draws the grid within frame, its corners rounded by radius and
// the unit drawn at ux, uy: the header's inset, the lines between its rows
// and between its columns as asked, and the frame's edge.
func (t *tableLayout) paintGrid(el *Element, p components.VectorPainter, frame text.Rect, radius, ux, uy float32, rows, columns bool) {
	line := el.Theme.Border.Default
	clipRect(p, frame, radius, func() {
		if t.header && len(t.rows) > 0 {
			fillRect(p, text.Rect{X: frame.X, Y: uy + t.rows[0], W: frame.W, H: t.heights[0]}, el.Theme.Surface.Inset, 0)
		}
		for r := range t.rows {
			if at := uy + t.rows[r]; rows && at > frame.Y+0.5 && at < frame.Y+frame.H-0.5 {
				fillRect(p, text.Rect{X: frame.X, Y: at, W: frame.W, H: 1}, line, 0)
			}
		}
		for c := range t.columns {
			if at := ux + t.left - t.scroll + t.columns[c]; columns && at > frame.X+0.5 && at < frame.X+frame.W-0.5 {
				fillRect(p, text.Rect{X: at, Y: frame.Y, W: 1, H: frame.H}, line, 0)
			}
		}
	})
	strokeRect(p, frame, line, radius, 1)
}

// over fades the sides of a table wider than its room where more of it
// lies past them, as far as it does, up to a line's width.
func (tableKind) over(el *Element, p components.VectorPainter, u *unitLayout, ux, uy float32) {
	t := u.table
	if t == nil || t.overflow <= 0 {
		return
	}
	m := el.Editor.metrics
	reach := m.Body * m.Spacing
	page := el.Theme.Surface.Page
	box := text.Rect{X: ux + u.box.X, Y: uy + u.box.Y, W: u.box.W, H: u.box.H}
	if past := min(t.scroll, reach); past > 0.5 {
		p.FillBrush(geom.RectF{X: float64(box.X), Y: float64(box.Y), W: float64(past), H: float64(box.H)}, [4]float32{},
			ui.LinearGradientPoints(0, 0, 1, 0, ui.ColorStop(0, page), ui.ColorStop(1, page.WithAlpha(0))))
	}
	if past := min(t.overflow-t.scroll, reach); past > 0.5 {
		x0 := box.X + box.W - past
		p.FillBrush(geom.RectF{X: float64(x0), Y: float64(box.Y), W: float64(past), H: float64(box.H)}, [4]float32{},
			ui.LinearGradientPoints(0, 0, 1, 0, ui.ColorStop(0, page.WithAlpha(0)), ui.ColorStop(1, page)))
	}
}

// cover is a cell's box.
func (tableKind) cover(u *unitLayout, s *surfaceLayout) (text.Rect, bool) {
	t := u.table
	if t == nil || s.index >= len(t.cells) || t.cells[s.index].Row < 0 {
		return text.Rect{}, false
	}
	return t.cellRect(t.cells[s.index]), true
}

// settle draws a table scrolled as far as it is, within what it scrolls;
// a paint steps its scroll at its own time.
func (tableKind) settle(el *Element, u *unitLayout, frame bool) bool {
	t := u.table
	if t == nil {
		return false
	}
	prev := t.scroll
	ts := el.tableScroll(u.pres.Unit, false)
	if ts == nil && t.overflow <= 0 {
		t.scrollTo(u, 0)
		return false
	}
	ts = el.tableScroll(u.pres.Unit, true)
	moving := false
	if frame {
		var scrolling, gliding bool
		ts.x, scrolling = components.OverscrollPanel.Step(&ts.axis,
			ts.x, 0, t.overflow, u.box.W, el.UIFontSize, el.springs.now, el.springs.animate)
		ts.x, gliding = ts.glide.Step(ts.x, el.springs.now, el.springs.animate)
		moving = scrolling || gliding
	}
	ts.x = max(0, min(ts.x, t.overflow))
	t.scrollTo(u, ts.x-ts.axis.Overscroll())
	if frame && t.scroll != prev {
		el.acrossDirty = true
	}
	return moving
}

// wheel scrolls a table wider than its room across by dx, by hand, with
// the pointer over it: a notch of a mouse wheel glides it across, a
// touchpad's precise gesture moves it as it comes.
func (tableKind) wheel(el *Element, u *unitLayout, x, y float32, ev ui.InputEvent, dx float32, at time.Time) bool {
	t := u.table
	if t == nil || t.overflow <= 0 || y < u.y || y >= u.bottom() || x < u.x+u.box.X || x >= u.x+u.box.X+u.box.W {
		return false
	}
	if at.IsZero() {
		at = el.springs.now
	}
	ts := el.tableScroll(u.pres.Unit, true)
	ts.glide.Cancel()
	ts.x = components.OverscrollPanel.ScrollAt(&ts.axis, ts.x, dx, 0, t.overflow, u.box.W, el.UIFontSize, ev, at)
	t.scrollTo(u, ts.x-ts.axis.Overscroll())
	el.acrossDirty = true
	return true
}

func (tableKind) canPan(el *Element, u *unitLayout, dir float32) bool {
	if u.table == nil {
		return false
	}
	return el.tableScroll(u.pres.Unit, false).canPan(dir, u.table.overflow)
}

func (tableKind) pan(el *Element, u *unitLayout, dx float32) bool {
	t := u.table
	if t == nil {
		return false
	}
	ts := el.tableScroll(u.pres.Unit, true)
	if !ts.pan(dx, t.overflow) {
		return false
	}
	t.scrollTo(u, ts.x)
	el.acrossDirty = true
	return true
}

// reveal glides a table the caret is in across, as far as brings
// the caret's cell into view clear of the fades at its edges (over), or,
// in a cell wider than that, the caret.
func (tableKind) reveal(el *Element, pc place, now time.Time) {
	if pc.surface == nil {
		return
	}
	u, s := pc.unit, pc.surface
	t := u.table
	if t == nil || t.overflow <= 0 {
		return
	}
	if s.index >= len(t.cells) || t.cells[s.index].Row < 0 {
		return
	}
	caretX := s.caretRect(pc.stop.u).X
	from, w := t.columnBand(el.Editor.metrics, t.cells[s.index].Column)
	if w > u.box.W {
		reach := el.Editor.metrics.Body * el.Editor.metrics.Spacing
		from, w = t.base[s.index]-t.left+caretX-reach, 2*reach
	}
	t.revealBand(el, u, from, w, now)
}

// revealRegion glides a wide table across so a cell range's head column stands in view.
func (tableKind) revealRegion(el *Element, u *unitLayout, region doc.Region, now time.Time) {
	cr, ok := region.(profile.CellRange)
	if !ok || cr.WholeRows {
		return
	}
	t := u.table
	if t == nil || t.overflow <= 0 || cr.Head.Column < 0 || cr.Head.Column >= len(t.columns) {
		return
	}
	from, w := t.columnBand(el.Editor.metrics, cr.Head.Column)
	t.revealBand(el, u, from, w, now)
}

// regionRect returns the vertical/horizontal bounds of a cell-range head in page coordinates.
func (tableKind) regionRect(u *unitLayout, region doc.Region) (text.Rect, bool) {
	cr, ok := region.(profile.CellRange)
	if !ok || u.table == nil {
		return text.Rect{}, false
	}
	if cr.WholeColumns {
		return text.Rect{Y: u.y + u.box.Y, H: u.box.H}, true
	}
	rows, cols := len(u.table.rows), len(u.table.columns)
	if rows == 0 || cols == 0 {
		return text.Rect{}, false
	}
	cc := profile.CellCoord{
		Row:    max(0, min(cr.Head.Row, rows-1)),
		Column: max(0, min(cr.Head.Column, cols-1)),
	}
	r := u.table.cellRect(cc)
	r.Y += u.y
	return r, true
}

func (t *tableLayout) columnBand(m Metrics, col int) (float32, float32) {
	reach := m.Body * m.Spacing
	return t.columns[col] - reach, t.widths[col] + 2*reach
}

func (t *tableLayout) revealBand(el *Element, u *unitLayout, from, w float32, now time.Time) {
	ts := el.tableScroll(u.pres.Unit, true)
	target, changed := motion.Reveal(ts.x, u.box.W, from, w, false, false)
	if !changed {
		return
	}
	target = max(0, min(target, t.overflow))
	if target != ts.x || ts.glide.Moving() {
		// A reveal takes the table across from the wheel's notches still on
		// their way.
		ts.axis.CancelWheel(ts.x)
		ts.glide.To(ts.x, target, now)
	}
}

// --- table chrome painting -----------------------------------------------

// chrome draws a table's controls over the page. It reports whether any
// still moves besides their springs.
func (tableKind) chrome(el *Element, p components.VectorPainter, u *unitLayout, ox, oy float32) bool {
	if u.table == nil {
		return false
	}
	now := el.springs.now
	for _, a := range el.tableAreas(u) {
		el.paintTableArea(p, u, a, ox, oy)
	}
	moving := el.paintTableMade(p, u, ox, oy, now)
	el.paintTableCarry(p, u, ox, oy)
	el.paintTableBorder(p, u, ox, oy)
	el.paintTableGrips(p, u, ox, oy)
	el.paintTableResize(p, u, ox, oy)
	return moving
}

// paintTableArea draws an insertion area.
func (el *Element) paintTableArea(p components.VectorPainter, u *unitLayout, a tableArea, ox, oy float32) {
	th := el.Theme
	size, scale := el.chromeSize(), el.chromeScale()
	metrics := el.controlMetrics()
	key := controlKey{unit: u.pres.Unit, part: a.part}
	hover := el.lit(key)
	box := a.box
	box.X += ox + a.shift
	box.Y += oy
	press := float32(0)
	if el.holding() == key {
		press = el.springs.value(tableSpring(u.pres.Unit, "press", shareValue))
	}
	alpha := a.alpha
	draw := func() {
		fillRect(p, box, components.Blend(ui.Transparent(), th.Accent.Tint, hover).WithAlpha(alpha), metrics.Radius)
		components.DashedOutline(p, rectF(box), metrics.Radius, 1, components.Blend(th.Border.Default, th.Accent.Foreground, hover).WithAlpha(alpha))
		ink := components.Blend(th.Text.Muted, th.Accent.Foreground, hover)
		icon := 16 * scale
		labelText := locales.TableRow()
		if a.part == partColumnArea || a.part == partBeside {
			labelText = locales.TableColumn()
		}
		iconBox := text.Rect{X: box.X + (box.W-icon)/2, Y: box.Y + (box.H-icon)/2, W: icon, H: icon}
		if !a.compact {
			iconBox.X = box.X + theme.Space08.DIPs(size)
		}
		clipRect(p, box, metrics.Radius, func() {
			paintIcon(p, components.IconPlus.SVG(), iconBox, ink.WithAlpha(alpha*a.icon))
			if !a.compact {
				if sys := el.textSys(); sys != nil {
					laid := sys.Shape(text.Params{
						Text:  labelText,
						Style: text.Style{Family: theme.UIFontFamily, Size: theme.TextSmall.Size(size), Weight: 400},
					})
					p.DrawText(iconBox.X+icon+theme.Space06.DIPs(size), box.Y+(box.H-laid.Height)/2, laid, ink.WithAlpha(alpha*a.label))
				}
			}
		})
	}
	if press > 0.001 {
		k := 1 - 0.02*press
		cx, cy := box.X+box.W/2, box.Y+box.H/2
		p.PushTranslate(cx, cy)
		p.PushScale(k, k)
		p.PushTranslate(-cx, -cy)
		draw()
		p.PopTransform()
		p.PopTransform()
		p.PopTransform()
		return
	}
	draw()
}

// paintTableMade shows a line an area made as the area it was, its tint and
// dashed outline fading into the cells.
func (el *Element) paintTableMade(p components.VectorPainter, u *unitLayout, ox, oy float32, now time.Time) bool {
	ts := el.tableStateOf(u.pres.Unit, false)
	if ts == nil || ts.made == nil {
		return false
	}
	m, t := ts.made, u.table
	n := len(t.rows)
	if m.column {
		n = len(t.columns)
	}
	if m.index >= n {
		return false
	}
	r := t.line(u, !m.column, m.index)
	r.X += ox + u.x
	r.Y += oy + u.y
	f := components.Smoothstep(1 - float32(now.Sub(m.at))/float32(madeFade))
	radius := objectRadius(el.Editor.metrics)
	fillRect(p, r, el.Theme.Accent.Tint.WithAlpha(f), radius)
	components.DashedOutline(p, rectF(r), radius, 1, el.Theme.Accent.Foreground.WithAlpha(f))
	return true
}

// paintTableCarry shows a carry under way: the frame where it would land, the
// line veiled in its place, and its copy where the pointer carries it; or,
// as lines glide to new places, the one going furthest over the others,
// so their text never crosses.
func (el *Element) paintTableCarry(p components.VectorPainter, u *unitLayout, ox, oy float32) {
	ts := el.tableStateOf(u.pres.Unit, false)
	if ts == nil {
		return
	}
	t := u.table
	id := u.pres.Unit
	radius := objectRadius(el.Editor.metrics)
	if axis, index, ok := t.furthest(); ok {
		place := t.line(u, axis == 0, index)
		el.paintTableCarried(p, u, axis == 0, index, components.PtF{X: place.X, Y: place.Y}, 1, ox, oy)
	}
	d, ok := el.drag.(*lineDrag)
	if !ok || !d.moved || d.table != id {
		return
	}
	for k, in := range t.in.apart {
		frame := t.apart[k]
		if in.room <= 0 || !ts.framed(in.rows, in.at) {
			continue
		}
		// The frame takes the line's size within its room, and comes in
		// as its room opens.
		frame = t.across(frame)
		if d.rows {
			frame.H = min(frame.H, d.size)
		} else {
			frame.W = min(frame.W, d.size)
		}
		frame.X += ox + u.x
		frame.Y += oy + u.y
		components.DropFrame(p, rectF(frame), radius, min(1, in.room/max(1, d.size)), el.Theme)
	}
	el.paintTableCarried(p, u, d.rows, d.tablePress.at, d.corner(), carryVeil, ox, oy)
}

// paintTableCarried veils a line in its place and draws its copy with its
// corner at, in the unit: the lines between its cells, its edge, and its
// cells' text.
func (el *Element) paintTableCarried(p components.VectorPainter, u *unitLayout, rows bool, index int, at components.PtF, veil, ox, oy float32) {
	t := u.table
	n := len(t.columns)
	if rows {
		n = len(t.rows)
	}
	if index < 0 || index >= n {
		return
	}
	ux, uy := ox+u.x, oy+u.y
	place := t.line(u, rows, index)
	place.X += ux
	place.Y += uy
	fillRect(p, place, el.Theme.Surface.Page.WithAlpha(veil), 0)
	dx, dy := at.X+ux-place.X, at.Y+uy-place.Y
	copied := place
	copied.X += dx
	copied.Y += dy
	clipRect(p, grown(copied, 1, 1), 0, func() {
		t.paintGrid(el, p, copied, 0, ux+dx, uy+dy, !rows, rows)
		for i, s := range u.surfaces {
			cc := t.cells[i]
			if cc.Row >= 0 && (rows && cc.Row == index || !rows && cc.Column == index) {
				el.paintSurface(p, s, ux+dx, uy+dy, false, 1)
			}
		}
	})
}

// paintTableBorder lights the column border the pointer is on or a drag holds.
func (el *Element) paintTableBorder(p components.VectorPainter, u *unitLayout, ox, oy float32) {
	t := u.table
	ts := el.tableStateOf(u.pres.Unit, false)
	lit := el.springs.value(tableSpring(u.pres.Unit, "border", shareValue))
	if ts == nil || lit < 0.01 || ts.borderAt < 0 || ts.borderAt >= len(t.columns) {
		return
	}
	b := tableBox(u)
	b.X += ox
	b.Y += oy
	c := t.cellRect(profile.CellCoord{Column: ts.borderAt})
	x := ox + u.x + c.X + c.W
	clipRect(p, b, u.frame, func() {
		fillRect(p, text.Rect{X: x - borderRing/2, Y: b.Y, W: borderRing, H: b.H}, el.Theme.Accent.Foreground.WithAlpha(0.85*lit), 0)
	})
}

// paintTableGrips draws the grips of the row and the column under the pointer
// and the table's corner, as far as they have come in.
func (el *Element) paintTableGrips(p components.VectorPainter, u *unitLayout, ox, oy float32) {
	id := u.pres.Unit
	shown := el.springs.value(tableSpring(id, "grips", shareValue))
	if shown < 0.01 {
		return
	}
	th := el.Theme
	metrics := el.controlMetrics()
	row, column := el.tableGripLines(u)
	rr, cr, corner := el.tableGripRects(u, row, column)
	carrying := false
	if d, ok := el.drag.(*lineDrag); ok {
		carrying = d.moved
	}
	for k, g := range []struct {
		rect text.Rect
		part part
		at   int
	}{{rr, partRowGrip, row}, {cr, partColumnGrip, column}, {corner, partCorner, 0}} {
		r := g.rect
		if r.W <= 0 {
			continue
		}
		// It glides from where it was, but comes in where it is from out
		// of view.
		xKey, yKey := springKey{unit: id, name: "grip-x", at: k, of: placeValue}, springKey{unit: id, name: "grip-y", at: k, of: placeValue}
		if top := r.Y + oy; top+r.H < 0 || top > el.viewport.Y+el.viewport.H {
			el.springs.jump(xKey, r.X)
			el.springs.jump(yKey, r.Y)
		}
		r.X = el.springs.follow(xKey, r.X, chromeFollow) + ox
		r.Y = el.springs.follow(yKey, r.Y, chromeFollow) + oy
		key := controlKey{unit: id, part: g.part, at: g.at}
		hover := el.lit(key)
		if g.part == partCorner {
			radius := min(r.W, r.H) / 2
			p.Shadow(rectF(r), [4]float32{radius, radius, radius, radius}, ui.Shadow{Blur: 4, OffsetY: 1, Color: ui.RGBA(0, 0, 0, 0.2*shown)})
			fillRect(p, r, components.Blend(th.Surface.Elevated, th.Accent.Foreground, hover).WithAlpha(shown), radius)
			strokeRect(p, r, components.Blend(th.Border.Default, th.Accent.Foreground, hover).WithAlpha(shown), radius, 1)
			continue
		}
		icon := components.IconGrip
		if g.part == partColumnGrip {
			icon = components.IconGripAcross
		}
		fillRect(p, r, th.GhostElement.Hover.WithAlpha(hover*shown), metrics.Radius)
		ink := components.Blend(th.Icon.Muted, th.Icon.Default, hover)
		if el.holding() == key || carrying {
			ink = th.Accent.Foreground
		}
		size := gripIcon * el.chromeScale()
		paintIcon(p, icon.SVG(), text.Rect{X: r.X + (r.W-size)/2, Y: r.Y + (r.H-size)/2, W: size, H: size}, ink.WithAlpha(shown))
	}
}

// paintTableResize shows the size a corner's drag would make the table,
// outlined and named under its far corner.
func (el *Element) paintTableResize(p components.VectorPainter, u *unitLayout, ox, oy float32) {
	d, ok := el.drag.(*cornerDrag)
	if !ok || d.table != u.pres.Unit || !d.moved {
		return
	}
	t := u.table
	scale := el.chromeScale()
	b := tableBox(u)
	b.X += ox
	b.Y += oy
	rows, columns := len(t.rows), len(t.columns)
	r := text.Rect{
		X: b.X, Y: b.Y,
		W: max(b.W/float32(columns), b.W*float32(d.columns)/float32(columns)),
		H: max(b.H/float32(rows), b.H*float32(d.rows)/float32(rows)),
	}
	components.DashedOutline(p, rectF(r), objectRadius(el.Editor.metrics), 1.5, el.Theme.Accent.Foreground)
	el.paintChip(p, fmt.Sprintf("%d × %d", d.rows, d.columns), func(chip text.Rect) (text.Rect, bool) {
		// The view's right edge, in the paint's frame.
		right := ox - el.column + el.viewport.W - 8*scale
		chip.X, chip.Y = min(r.X+r.W, right)-chip.W, r.Y+r.H+4*scale
		return chip, true
	})
}
