package page

import (
	"math"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
)

func keyMetrics(p *present.Presentation, m Metrics) Metrics {
	if !p.Object || !kindOf(p).margins() {
		m.Reach = 0
	}
	// Only a figure reads the window's height: resizing the window lays
	// out again no text.
	if p.Node == nil || p.Node.Kind() != profile.Figure {
		m.Window = 0
	}
	return m
}

// sweepSketches is how many builds go by between lettings go of the
// sketches of units no longer in the page.
const sweepSketches = 64

func (lc *layoutCache) syncSketchedAt(m Metrics) {
	if from := (sketchedAt{m, lc.themeID}); lc.sketchedAt != from || lc.sketchedGen == 0 {
		// Sketches are placed again at the measures and theme they are
		// drawn at now, and the gaps between units resolved again.
		lc.sketchedAt = from
		lc.sketchedGen++
		clear(lc.sketches)
		clear(lc.gapOf)
	}
}

func (lc *layoutCache) canIncremental(snap *doc.Snapshot, sketches []*present.Presentation, w window, m Metrics) bool {
	if w.whole() || lc.print != nil || snap == nil {
		return false
	}
	lc.syncSketchedAt(m)
	ht := &lc.ht
	return ht.shape != nil && ht.shape == snap.Shape() &&
		ht.sketchedGen == lc.sketchedGen &&
		ht.gapMetric == m.Gap &&
		!ht.print &&
		len(ht.units) == len(sketches) &&
		len(ht.rootChunks) > 0
}

func (lc *layoutCache) resolveLaidUnit(p *present.Presentation, deco present.Decorations, th present.Theme, m Metrics, ins map[doc.ID]objectIn, pl *pageLayout) (*unitLayout, objectIn) {
	key := layoutKey{pres: p, metrics: keyMetrics(p, m), theme: lc.themeID, in: objectIn{span: -1}}
	if in, ok := ins[p.Unit]; ok {
		key.in = in
	}
	if p.Node != nil && p.Node.Kind() == profile.Figure && lc.pictures != nil {
		shape := profile.ShapeOf(p.Node)
		if bw, bh, ok := lc.pictures.Size(shape.Media); ok &&
			shape.Width > 0 && shape.Height > 0 && bw != bh && shape.Width != shape.Height &&
			(bw > bh) != (shape.Width > shape.Height) {
			key.in.picW, key.in.picH = shape.Height, shape.Width
		}
	}
	if c := deco.Composition; c != nil && holdsSlot(p, c.At.Ref()) {
		key.comp = compKey{at: c.At, text: c.Text, selected: c.Selected, active: true}
	}
	if s := lc.sugg; s != nil && deco.Composition == nil && holdsSlot(p, s.At.Ref()) {
		key.sugg = suggKey{at: s.At, text: s.Text, active: true}
	}
	size := float32(0)
	if !p.Object && len(p.Surfaces) > 0 {
		size = th.Resolve([]vocab.Group{p.Surfaces[0].Group}).Size
	}
	u, ok := lc.units[p.Unit]
	if !ok || u.key == nil || *u.key != key {
		if ok && size != 0 && u.size != 0 && size != u.size {
			lc.resizedFrom(p.Unit, u)
		}
		lm := m
		if key.in.size != 0 && size != 0 {
			lm.Body = m.Body * key.in.size / size
		}
		u = lc.layUnit(p, deco.Composition, th, lm, key.in)
		if u.drawn == (text.Rect{}) {
			u.drawn = u.box
		}
		kc := key
		u.key, u.size = &kc, size
		lc.units[p.Unit] = u
		lc.measured[p.Unit] = measured{node: p.Node, metrics: key.metrics, theme: lc.themeID, h: u.h, shape: shapeOf(u)}
		delete(lc.estimates, p.Unit)
		if _, was := lc.sketches[p.Unit]; was {
			if pl.unsketched == nil {
				pl.unsketched = map[doc.ID]bool{}
			}
			pl.unsketched[p.Unit] = true
			delete(lc.sketches, p.Unit)
		}
	}
	return u, key.in
}

func (lc *layoutCache) indexLaid(pl *pageLayout, p *present.Presentation, u *unitLayout) {
	pl.laid = append(pl.laid, u)
	pl.byID[p.Unit] = u
	if u.kind != nil || u.across > 0 {
		pl.settleable = append(pl.settleable, u)
	}
	for i, sf := range p.Surfaces {
		if i < len(u.surfaces) {
			pl.slots[sf.Flow.Slot] = u
		}
	}
	for _, g := range u.gaps {
		if g == nil {
			continue
		}
		if _, dup := pl.gaps[g.caret()]; !dup {
			pl.gaps[g.caret()] = place{unit: u, stop: g}
		}
	}
}

func (lc *layoutCache) finishLayout(pl *pageLayout, full bool) {
	for _, u := range pl.laid {
		if st, ok := edgeStop(u, false); ok {
			pl.first = st.stop
			break
		}
	}
	for i := len(pl.laid) - 1; i >= 0; i-- {
		if st, ok := edgeStop(pl.laid[i], true); ok {
			pl.last = st.stop
			break
		}
	}
	for id, u := range lc.units {
		if u.gen != lc.gen {
			delete(lc.units, id)
		}
	}
	if full && lc.gen%sweepSketches == 0 {
		// Sketches of units gone are let go on full builds now and then,
		// not at every build: a long page holds thousands.
		for id, u := range lc.sketches {
			if u.gen != lc.gen {
				delete(lc.sketches, id)
			}
		}
	}
	if full && len(lc.measured) > len(lc.units)+len(lc.sketches) {
		for id := range lc.measured {
			if lc.units[id] == nil && lc.sketches[id] == nil {
				delete(lc.measured, id)
				delete(lc.estimates, id)
			}
		}
	}
}

// build lays the presentations out in full and refreshes the chunked height
// table. sketches is read-only; near[i] selects nearPres[j] instead of sketches[i].
func (lc *layoutCache) build(snap *doc.Snapshot, units []present.UnitRef, sketches []*present.Presentation, near []bool, nearPres []*present.Presentation, hint []*unitLayout, deco present.Decorations, th present.Theme, m Metrics, ins map[doc.ID]objectIn) *pageLayout {
	lc.sugg = spelling.SuggestionOf(deco.Annotations)
	defer func() { lc.sugg = nil }()
	lc.gen++
	lc.syncSketchedAt(m)

	n := len(sketches)
	pl := &pageLayout{
		laid:  make([]*unitLayout, 0, len(nearPres)),
		byID:  make(map[doc.ID]*unitLayout, len(nearPres)),
		slots: make(map[doc.SlotRef]*unitLayout, len(nearPres)),
		gaps:  map[doc.Caret]place{},
	}
	ht := &lc.ht
	ht.shape = nil
	if snap != nil {
		ht.shape = snap.Shape()
	}
	ht.sketchedGen = lc.sketchedGen
	ht.gapMetric = m.Gap
	ht.print = lc.print != nil
	ht.units = make([]*unitLayout, 0, n)
	ht.unitRelTop = slices.Grow(ht.unitRelTop[:0], n)[:0]
	ht.unitGapDIP = slices.Grow(ht.unitGapDIP[:0], n)[:0]
	ht.laidIndices = ht.laidIndices[:0]

	// Pre-allocate sketch slab on cold full builds to avoid N individual
	// heap allocations for off-screen sketch units.
	var sketchSlab []unitLayout
	slabIdx := 0
	if n > len(nearPres) && len(lc.sketches) == 0 {
		need := n - len(nearPres)
		sketchSlab = make([]unitLayout, need)
		lc.sketches = make(map[doc.ID]*unitLayout, need)
	}
	y := float32(0)
	var prev *present.Presentation
	nearJ := 0
	for i := 0; i < n; i++ {
		var p *present.Presentation
		if i < len(near) && near[i] {
			p = nearPres[nearJ]
			nearJ++
		} else {
			p = sketches[i]
		}
		if p == nil {
			continue
		}
		if lc.print != nil && printExcluded(p) {
			continue
		}
		idx := len(ht.units)
		if p.Sketch && i < len(hint) && hint[i].sketch && hint[i].pres == p && lc.sketchedGen == hint[i].placedGen {
			// A sketch as it was: only its place is new.
			u := hint[i]
			u.gen = lc.gen
			u.index = idx
			gapDIP := float32(0)
			if prev != nil {
				if u.gapFrom[0] != prev {
					u.gap, u.gapFrom = lc.gapBetween(prev, p, th), [2]*present.Presentation{prev, p}
				}
				gapDIP = m.Gap * u.gap
				y += gapDIP
			}
			prev = p
			u.y, u.top = y, y
			y += u.h
			ht.units = append(ht.units, u)
			ht.unitGapDIP = append(ht.unitGapDIP, gapDIP)
			ht.unitRelTop = append(ht.unitRelTop, 0)
			continue
		}
		var u *unitLayout
		var inObj objectIn
		if p.Sketch {
			if slabIdx < len(sketchSlab) {
				u = lc.sketchInto(&sketchSlab[slabIdx], p, th, m)
				slabIdx++
			} else {
				u = lc.sketchOf(p, th, m)
			}
		} else {
			u, inObj = lc.resolveLaidUnit(p, deco, th, m, ins, pl)
		}
		u.gen = lc.gen
		u.index = idx
		u.gap, u.gapFrom = 0, [2]*present.Presentation{prev, p}
		gapDIP := float32(0)
		if prev != nil {
			u.gap = lc.gapBetween(prev, p, th)
			if lc.print != nil {
				u.gap = lc.print.gap(prev, p, u.gap)
			}
			gap := u.gap
			if inObj.size != 0 {
				gap = inObj.gap
			}
			gapDIP = m.Gap * gap
			y += gapDIP
		}
		prev = p
		u.y, u.top, u.shown, u.fade = y, y, u.h, 1
		y += u.h
		ht.units = append(ht.units, u)
		ht.unitGapDIP = append(ht.unitGapDIP, gapDIP)
		ht.unitRelTop = append(ht.unitRelTop, 0)
		if !u.sketch {
			ht.laidIndices = append(ht.laidIndices, idx)
			lc.indexLaid(pl, p, u)
		}
	}

	numChunks := (len(ht.units) + heightChunkSize - 1) / heightChunkSize
	ht.chunkSum = slices.Grow(ht.chunkSum[:0], numChunks)[:numChunks]
	ht.chunkTop = slices.Grow(ht.chunkTop[:0], numChunks)[:numChunks]
	for c := 0; c < numChunks; c++ {
		ht.recomputeChunk(c)
	}
	ht.refreshChunkTops(0)
	if len(ht.units) == len(units) && lc.print == nil {
		ht.indexRootChunks(snap, units)
	} else {
		ht.rootChunks = ht.rootChunks[:0]
	}

	pl.units = ht.units
	pl.ht = ht
	pl.height, pl.rest = ht.total, ht.total
	lc.finishLayout(pl, true)
	return pl
}

// buildIncremental patches only the units in oldLaid ∪ nearIdx ∪ dirtyIdx in
// O(sqrt(B) + V) while preserving exact chunked prefix heights and grewAbove.
func (lc *layoutCache) buildIncremental(sketches []*present.Presentation, nearIdx []int, nearPres []*present.Presentation, dirtyIdx []int, deco present.Decorations, th present.Theme, m Metrics, ins map[doc.ID]objectIn, win window) (*pageLayout, float32) {
	lc.sugg = spelling.SuggestionOf(deco.Annotations)
	defer func() { lc.sugg = nil }()
	lc.gen++
	ht := &lc.ht

	pl := &pageLayout{
		laid:  make([]*unitLayout, 0, len(nearIdx)),
		byID:  make(map[doc.ID]*unitLayout, len(nearIdx)),
		slots: make(map[doc.SlotRef]*unitLayout, len(nearIdx)),
		gaps:  map[doc.Caret]place{},
	}

	// Build sorted unique union of oldLaid, nearIdx, and dirtyIdx.
	touched := make([]int, 0, len(ht.laidIndices)+len(nearIdx)+len(dirtyIdx))
	touched = append(touched, ht.laidIndices...)
	touched = append(touched, nearIdx...)
	touched = append(touched, dirtyIdx...)
	slices.Sort(touched)
	touched = slices.Compact(touched)

	var dirtyChunks []int
	minDirtyChunk := len(ht.chunkSum)
	markChunkDirty := func(c int) {
		if len(dirtyChunks) == 0 || dirtyChunks[len(dirtyChunks)-1] != c {
			dirtyChunks = append(dirtyChunks, c)
		}
		if c < minDirtyChunk {
			minDirtyChunk = c
		}
	}

	grewDelta := float32(0)
	ni := 0
	for _, i := range touched {
		oldU := ht.units[i]
		oldTop := ht.topOf(i)
		oldH := oldU.h
		oldGapDIP := ht.unitGapDIP[i]

		for ni < len(nearIdx) && nearIdx[ni] < i {
			ni++
		}
		isNear := ni < len(nearIdx) && nearIdx[ni] == i

		var p *present.Presentation
		var u *unitLayout
		var inObj objectIn
		if isNear {
			p = nearPres[ni]
			u, inObj = lc.resolveLaidUnit(p, deco, th, m, ins, pl)
		} else {
			p = sketches[i]
			u = lc.sketchOf(p, th, m)
		}
		u.gen = lc.gen
		u.index = i
		var prev *present.Presentation
		gapDIP := float32(0)
		if i > 0 {
			prev = sketches[i-1]
			u.gap = lc.gapBetween(prev, p, th)
			u.gapFrom = [2]*present.Presentation{prev, p}
			gap := u.gap
			if inObj.size != 0 {
				gap = inObj.gap
			}
			gapDIP = m.Gap * gap
		} else {
			u.gap, u.gapFrom = 0, [2]*present.Presentation{}
		}

		if !win.whole() && oldTop+oldH <= win.top && u.pres.Unit == oldU.pres.Unit && u.pres.Node == oldU.pres.Node {
			grewDelta += u.h - oldH
		}
		ht.units[i] = u
		ht.unitGapDIP[i] = gapDIP
		if u.h != oldH || gapDIP != oldGapDIP {
			markChunkDirty(i / heightChunkSize)
		}
		if isNear {
			lc.indexLaid(pl, p, u)
		}
	}

	if len(dirtyChunks) > 0 {
		for _, c := range dirtyChunks {
			ht.recomputeChunk(c)
		}
		ht.refreshChunkTops(minDirtyChunk)
	}

	for _, u := range pl.laid {
		top := ht.topOf(u.index)
		u.top, u.y, u.shown, u.fade = top, top, u.h, 1
	}
	ht.laidIndices = append(ht.laidIndices[:0], nearIdx...)

	pl.units = ht.units
	pl.ht = ht
	pl.height, pl.rest = ht.total, ht.total
	lc.finishLayout(pl, false)
	return pl, grewDelta
}

// sketchedAt is what sketches were placed at: the measures and theme.
type sketchedAt struct {
	m     Metrics
	theme uintptr
}

// gapKey is what the gap between two units is resolved from.
type gapKey struct {
	above, below vocab.Group
	marked       bool
}

// gapBetween is gapBetween as the cache resolved it last for the same
// looks, at the theme sketches were placed at.
func (lc *layoutCache) gapBetween(above, p *present.Presentation, th present.Theme) float32 {
	k := gapKey{above.Group, p.Group, profile.ContainerOf(p.Context).HasMarker}
	if g, ok := lc.gapOf[k]; ok {
		return g
	}
	g := gapBetween(above, p, th)
	lc.gapOf[k] = g
	return g
}

// sketchOf is the layout of a unit sketched far from the window: only its
// place, at its height as last laid out or an estimate (window.go). It is
// the one last made while its stand-in is the same and the unit was not
// laid out since, at the same measures and theme.
func (lc *layoutCache) sketchOf(p *present.Presentation, th present.Theme, m Metrics) *unitLayout {
	if u, ok := lc.sketches[p.Unit]; ok && u.pres == p {
		return u
	}
	return lc.sketchInto(&unitLayout{}, p, th, m)
}

func (lc *layoutCache) sketchInto(u *unitLayout, p *present.Presentation, th present.Theme, m Metrics) *unitLayout {
	h, _ := lc.heightOf(p, th, m)
	shape := -1
	if ms, ok := lc.measured[p.Unit]; ok && ms.node == p.Node {
		shape = ms.shape
	}
	*u = unitLayout{pres: p, sketch: true, shape: shape, x: indentOf(p.Context, m), h: h, shown: h, fade: 1, placedGen: lc.sketchedGen}
	if lc.sketches == nil {
		lc.sketches = map[doc.ID]*unitLayout{}
	}
	lc.sketches[p.Unit] = u
	return u
}

type surfStop struct {
	surface *surfaceLayout
	stop    *stopAt
}

// orderedStops are a unit's stops in the presentation's order, which puts
// a card's stops inside its box and an object's gaps around its surfaces.
func orderedStops(u *unitLayout) []surfStop {
	var out []surfStop
	next := make([]int, len(u.surfaces))
	for _, st := range u.pres.Stops {
		if st.Surface < 0 {
			for _, g := range u.gaps {
				if g != nil && g.caret() == st.Caret {
					out = append(out, surfStop{nil, g})
				}
			}
			continue
		}
		if int(st.Surface) >= len(u.surfaces) {
			continue
		}
		s := u.surfaces[st.Surface]
		i := next[st.Surface]
		if i < len(s.stops) {
			sa := s.stopAt(i)
			if sa.caret() == st.Caret {
				out = append(out, surfStop{s, &sa})
				next[st.Surface]++
			}
		}
	}
	return out
}

// edgeStop is the first of orderedStops, or the last, found without the
// others: the first stop, from that edge, that its surface holds at its own
// edge.
func edgeStop(u *unitLayout, last bool) (surfStop, bool) {
	stops := u.pres.Stops
	for k := range stops {
		st := stops[k]
		if last {
			st = stops[len(stops)-1-k]
		}
		if st.Surface < 0 {
			for j := range u.gaps {
				g := u.gaps[j]
				if last {
					g = u.gaps[len(u.gaps)-1-j]
				}
				if g != nil && g.caret() == st.Caret {
					return surfStop{nil, g}, true
				}
			}
			continue
		}
		if int(st.Surface) >= len(u.surfaces) {
			continue
		}
		s := u.surfaces[st.Surface]
		i := 0
		if last {
			i = len(s.stops) - 1
		}
		if i >= 0 && i < len(s.stops) {
			sa := s.stopAt(i)
			if sa.caret() == st.Caret {
				return surfStop{s, &sa}, true
			}
		}
	}
	return surfStop{}, false
}

// gapBetween is the room between two units, in gaps: the larger of what
// the upper keeps after it and the lower before it, its group's, or tight
// under the one before for a unit carrying an item's marker.
func gapBetween(above, p *present.Presentation, th present.Theme) float32 {
	before := float32(1)
	if st := th.Resolve([]vocab.Group{p.Group}); st.Set&present.SetSpace != 0 {
		before = st.Space
	} else if profile.ContainerOf(p.Context).HasMarker {
		before = 0.35
	}
	if st := th.Resolve([]vocab.Group{above.Group}); st.Set&present.SetAfter != 0 {
		return max(before, st.After)
	}
	return before
}

// holdsSlot reports whether a presentation shows a slot.
func holdsSlot(p *present.Presentation, ref doc.SlotRef) bool {
	for _, s := range p.Surfaces {
		if s.Flow.Slot == ref {
			return true
		}
	}
	return false
}

func lineHeight(m Metrics, size float32) float32 {
	return float32(math.Round(float64(size * m.Spacing)))
}

// listIndent is how far list levels of nesting indent: the first its own
// short step, each deeper one a full one.
func listIndent(levels int, m Metrics) float32 {
	if levels <= 0 {
		return 0
	}
	return m.ListIndent + float32(levels-1)*m.Indent
}

// indentOf is how far a unit in c stands in from the column: its lists'
// indentation and a step for each quote or comment container.
func indentOf(c present.Context, m Metrics) float32 {
	ctx := profile.ContainerOf(c)
	return listIndent(ctx.Indent, m) + float32(ctx.Quotes+ctx.Comments)*m.Indent
}

// layUnit shapes a unit's surfaces, an object's as in asks.
func (lc *layoutCache) layUnit(p *present.Presentation, comp *policy.Composition, th present.Theme, m Metrics, in objectIn) *unitLayout {
	u := &unitLayout{pres: p}
	u.x = indentOf(p.Context, m)
	width := max(m.Width-u.x, m.Body*4)
	if lc.print != nil && !p.Object {
		m = lc.print.text(p, th, m)
	}
	if p.Object {
		for i, st := range p.Stops {
			if st.Surface < 0 {
				side := 0
				if p.Gap != nil && st.Caret.Pos != *p.Gap {
					side = 1
				}
				u.gaps[side] = &stopAt{pres: p, i: int32(i)}
			}
		}
		// Its kind's renderer lays it out; the text it holds is its
		// surfaces.
		u.kind = kindOf(p)
		u.kind.lay(lc, u, p, comp, th, m, width, in)
		return u
	}
	lc.layStack(u, p, comp, th, m, width, th.Resolve([]vocab.Group{p.Group}).Panel)
	return u
}

// layStack lays out u's surfaces one under another: its main text, then
// each open card under it, fitted to its text under its formula; a closed
// card takes no room. With panel, every surface but a card stands inset on
// a panel, as a math block's source does.
func (lc *layoutCache) layStack(u *unitLayout, p *present.Presentation, comp *policy.Composition, th present.Theme, m Metrics, width float32, panel bool) {
	for i, s := range p.Surfaces {
		w := width
		switch {
		case panel && !p.Object && !s.Card:
			w = width - 2*panelInset(m)*panelAcross
		case s.Card || panel:
			w = width - 2*cardPad(m)
		}
		var formulaNode *doc.Node
		if s.Card {
			formulaNode = inlineFormulaNode(u, s.Anchor)
			if formulaNode != nil {
				w = max(w-cardPillRoom(m), m.Body*4)
			}
		}
		shape := textShape{Width: w}
		// A text unit on a panel, as a code block, keeps its lines whole:
		// they run past the panel, which scrolls across them.
		unwrapped := panel && !p.Object && !s.Card && lc.print == nil
		if unwrapped {
			shape.Width = 0
		}
		if lc.print != nil && !s.Card {
			shape = lc.print.shape(p, shape)
		}
		sl := lc.laySurface(i, s, p, comp, th, m, shape)
		sl.panel = panel && !s.Card
		if unwrapped {
			sl.w = w
			for _, l := range sl.layout.Lines() {
				u.across = max(u.across, l.Rect.X+l.Rect.W-w)
			}
		}
		if formulaNode != nil {
			sl.cardFormula = formulaNode.ID()
			sl.cardDialect = profile.MathDialectOf(formulaNode)
		}
		u.surfaces = append(u.surfaces, sl)
	}
	y := float32(0)
	// A text unit on a panel, as a code block, stands inset on it, the
	// panel as wide as the column.
	inset := float32(0)
	if panel && !p.Object {
		inset = panelInset(m)
		y = inset
	}
	for _, s := range u.surfaces {
		if s.card {
			if !s.shown {
				continue
			}
			reserve := float32(0)
			if s.cardFormula != 0 {
				reserve = cardPillRoom(m)
			}
			owner, _ := cardOwner(u, s.anchor)
			fitCardIn(s, owner, m, 0, width, reserve)
			y += cardPad(m) / 2
			s.y = y + cardPad(m)/2
			y += s.h + cardPad(m)*1.5
			continue
		}
		s.x, s.y, s.inset, s.left = inset*panelAcross, y, inset, inset*panelAcross
		y += s.h
	}
	u.h = y + inset
	if u.across > 0 {
		// What it shows is its panel's inside, the panel standing whole
		// around it.
		across := inset * panelAcross
		u.view = text.Rect{X: across, W: width - 2*across, H: u.h}
	}
}

// panelInset is how far a text unit's text stands in from the panel it
// stands on, above and below; across it stands panelAcross times as far.
func panelInset(m Metrics) float32 { return m.Body * 0.55 }

const panelAcross = 1.6

// cardMin is the least a card's text is given, in body sizes.
const cardMin = 8

// cardOwner finds the non-card surface and inline node in u anchored by anchor.
func cardOwner(u *unitLayout, anchor doc.ID) (*surfaceLayout, *doc.Node) {
	if u == nil {
		return nil, nil
	}
	for _, s := range u.surfaces {
		if s.card {
			continue
		}
		for _, sg := range s.segs {
			if sg.kind == segBox && sg.node != nil && sg.node.ID() == anchor {
				return s, sg.node
			}
		}
	}
	return nil, nil
}

// fitCardIn sizes an open card to its text, with room to type on and any
// trailing pill room, and puts it under its box, kept inside [left, right]
// (§14.1's card host).
func fitCardIn(s, main *surfaceLayout, m Metrics, left, right, reserve float32) {
	natural := float32(0)
	for _, l := range s.layout.Lines() {
		natural = max(natural, l.Rect.W)
	}
	avail := max(right-left-2*cardPad(m), 1)
	s.w = min(max(natural+m.Body+reserve, min(m.Body*cardMin, avail)), avail)
	x := left + cardPad(m)
	if main != nil {
		for i, sg := range main.segs {
			if sg.kind == segBox && sg.node != nil && sg.node.ID() == s.anchor {
				if r, ok := main.objectRect(i); ok {
					x = main.x + r.X
				}
				break
			}
		}
	}
	s.x = max(min(x, right-s.w-cardPad(m)), left+cardPad(m))
}

// boxPad is the room either side of a box's text.
const boxPad = 3

func cardPad(m Metrics) float32 { return m.Body * 0.6 }

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// laySurface shapes one surface's flow as shape sets it, and maps its
// stops.
func (lc *layoutCache) laySurface(index int, s present.Surface, p *present.Presentation, comp *policy.Composition, th present.Theme, m Metrics, shape textShape) *surfaceLayout {
	sl := &surfaceLayout{index: index, card: s.Card, unit: p.Unit, anchor: s.Anchor, slot: s.Flow.Slot, pres: p, w: shape.Width, open: s.Open, shown: s.Open}
	base := th.Resolve([]vocab.Group{s.Group})
	tspans := make([]text.Span, 0, len(s.Flow.Items)+1)
	var objSpecs []objSpanSpec
	var textBuf strings.Builder
	estBytes := 0
	for _, it := range s.Flow.Items {
		switch it.Kind {
		case present.TextRun:
			estBytes += len(it.Text)
		case present.GhostItem:
			estBytes += len(it.Spelling)
		case present.BreakItem:
			estBytes++
		case present.BoxItem:
			estBytes += 3
		}
	}
	textBuf.Grow(estBytes)
	u, runePos := 0, 0
	add := func(sg seg, content string, sp text.Span, st present.Style, groups []vocab.Group) {
		sg.u0 = u
		u += utf16Len(content)
		sg.u1 = u
		if sg.groups == nil {
			sg.groups = groups
		}
		if d := decoOf(input.TextRange{Start: sg.u0, End: sg.u1}, st); d.drawn() {
			if n := len(sl.decos); n > 0 && sl.decos[n-1].rg.End == d.rg.Start && slices.Equal(sl.decos[n-1].groups, groups) {
				sl.decos[n-1].rg.End = d.rg.End
			} else {
				sl.decos = append(sl.decos, decoSpec{rg: d.rg, groups: groups, hash: groupsHash(groups)})
			}
		}
		if sp.ObjectWidth > 0 {
			objSpecs = append(objSpecs, objSpanSpec{
				cluster: runePos,
				height:  sp.ObjectHeight,
				descent: sp.ObjectDescent,
			})
		}
		runePos += utf8.RuneCountInString(content)
		if content != "" {
			sp.End = runePos
			tspans = append(tspans, sp)
		}
		sl.segs = append(sl.segs, sg)
		textBuf.WriteString(content)
	}
	// The composition stands where the caret at its stop is drawn: a
	// ghost at its offset holding the stop, its edges included, holds it,
	// before the ghost, among its glyphs or after it; else it stands in
	// the text at its offset.
	compAt, compStop, compGhost := -1, 0, false
	if comp != nil && comp.At.Ref() == s.Flow.Slot {
		compAt, compStop = comp.At.Offset, comp.At.Stop
		for _, it := range s.Flow.Items {
			if it.Kind == present.GhostItem && it.From == compAt && it.StopFrom <= compStop && compStop <= it.StopTo {
				compGhost = true
				break
			}
		}
	}
	addComp := func(groups []vocab.Group) {
		if compAt < 0 {
			return
		}
		compGroups := append(slices.Clone(groups), vocab.GroupComposition)
		cs := th.Resolve(compGroups)
		start := u
		add(seg{kind: segComposition, from: compAt, to: compAt}, comp.Text, textSpanFor(cs, m), cs, compGroups)
		sl.marked = input.TextRange{Start: start, End: u}
		sl.hasMarked = true
		sl.compSel = start + utf16Len(comp.Text[:min(max(comp.Selected[1], 0), len(comp.Text))])
		compAt = -1
	}
	suggAt := -1
	var suggText string
	if lc.sugg != nil && comp == nil && lc.sugg.At.Ref() == s.Flow.Slot && lc.sugg.Text != "" {
		suggAt = lc.sugg.At.Offset
		suggText = lc.sugg.Text
	}
	addSugg := func(groups []vocab.Group) {
		if suggAt < 0 {
			return
		}
		suggGroups := append(slices.Clone(groups), profile.GroupSuggestion)
		ss := th.Resolve(suggGroups)
		face := textStyleFor(ss, m)
		lay := shapeSpan(lc.textSystem, suggText, face)
		add(seg{kind: segSuggestion, from: suggAt, to: suggAt, text: suggText, segFace: &segFace{face: face, shaped: lay}}, suggText, textSpanFor(ss, m), ss, suggGroups)
		sl.suggEnd = u
		sl.hasSugg = true
		suggAt = -1
	}
	// addGhost adds a ghost's spelling, or the part of it holding stops
	// stopFrom to stopFrom+stops where the composition cuts it.
	addGhost := func(it present.Item, spelling string, stopFrom, stops int, style present.Style) {
		// Hidden ghosts have empty spelling: they hold stops without taking
		// room or shaping text.
		if spelling == "" {
			add(seg{kind: segGhost, from: it.From, to: it.From, stopFrom: stopFrom, stops: stops}, "", text.Span{}, style, it.Groups)
			return
		}
		// A ghost takes its room in the line and is drawn on its own,
		// in its group's ink resolved at paint time.
		// TODO(ghosts): a setting to draw ghosts over the text, without
		// taking room, once the page can keep their stops visible.
		// A line break in its spelling breaks the line, and each line
		// of it is drawn where the line puts it.
		first, rest, broken := strings.Cut(spelling, "\n")
		face := textStyleFor(style, m)
		sf := &segFace{face: face, shaped: shapeSpan(lc.textSystem, first, face)}
		for at := u + utf16Len(first) + 1; broken; {
			var line string
			line, rest, broken = strings.Cut(rest, "\n")
			if line != "" {
				sf.lines = append(sf.lines, ghostLine{u: at, shaped: shapeSpan(lc.textSystem, line, face)})
			}
			at += utf16Len(line) + 1
		}
		add(seg{kind: segGhost, from: it.From, to: it.From, text: spelling, stopFrom: stopFrom, stops: stops,
			segFace: sf}, spelling, textSpanFor(style, m), style, it.Groups)
	}
	// A segment per item, and one more where the composition or suggestion cuts one.
	sl.segs = make([]seg, 0, len(s.Flow.Items)+1)
	for _, it := range s.Flow.Items {
		if lc.print != nil && (it.Kind == present.GhostItem || it.Kind == present.HintItem) {
			// Print has no notation: what it spells shows as what it makes.
			continue
		}
		style := th.Resolve(it.Groups)
		switch it.Kind {
		case present.TextRun:
			// A composition at a run's end stands with it, before what
			// follows, as a mark's closing spelling: what it commits joins
			// the text before it.
			if !compGhost && compAt >= it.From && compAt <= it.To {
				cut := compAt - it.From
				sp := textSpanFor(style, m)
				if cut > 0 {
					add(seg{kind: segText, from: it.From, to: compAt, text: it.Text[:cut]}, it.Text[:cut], sp, style, it.Groups)
				}
				addComp(it.Groups)
				if cut < len(it.Text) {
					add(seg{kind: segText, from: it.From + cut, to: it.To, text: it.Text[cut:]}, it.Text[cut:], sp, style, it.Groups)
				}
				continue
			}
			if suggAt >= it.From && suggAt < it.To {
				cut := suggAt - it.From
				sp := textSpanFor(style, m)
				if cut > 0 {
					add(seg{kind: segText, from: it.From, to: suggAt, text: it.Text[:cut]}, it.Text[:cut], sp, style, it.Groups)
				}
				addSugg(it.Groups)
				add(seg{kind: segText, from: it.From + cut, to: it.To, text: it.Text[cut:]}, it.Text[cut:], sp, style, it.Groups)
				continue
			}
			add(seg{kind: segText, from: it.From, to: it.To, text: it.Text}, it.Text, textSpanFor(style, m), style, it.Groups)
		case present.BreakItem:
			if !compGhost && compAt == it.From {
				addComp(it.Groups)
			}
			if suggAt == it.From {
				addSugg(it.Groups)
			}
			add(seg{kind: segBreak, from: it.From, to: it.To, text: "\n"}, "\n", textSpanFor(style, m), style, it.Groups)
		case present.GhostItem:
			k := compStop - it.StopFrom
			if !compGhost || compAt != it.From || k < 0 || k > it.StopTo-it.StopFrom {
				addGhost(it, string(it.Spelling), it.StopFrom, it.StopTo-it.StopFrom, style)
				continue
			}
			spelling := string(it.Spelling)
			cut := graphemeOffset(spelling, k)
			if cut > 0 {
				addGhost(it, spelling[:cut], it.StopFrom, k, style)
			}
			addComp(it.Groups)
			if cut < len(spelling) {
				addGhost(it, spelling[cut:], compStop, it.StopTo-compStop, style)
			}
		case present.HintItem:
			if n := len(sl.segs); n > 0 && sl.segs[n-1].kind == segGhost && strings.HasSuffix(sl.segs[n-1].text, "\n") {
				shaped := shapeSpan(lc.textSystem, string(it.Spelling), textStyleFor(style, m))
				sl.hints = append(sl.hints, surfaceHint{u: sl.segs[n-1].u1 - 1, shaped: shaped, groups: it.Groups})
			}
		case present.BoxItem:
			if !compGhost && compAt == it.From {
				addComp(it.Groups)
			}
			if suggAt == it.From {
				addSugg(it.Groups)
			}
			if k, ok := inlineKinds[it.Node.Kind()]; ok {
				sg, sp := k.lay(lc, seg{kind: segBox, from: it.From, to: it.To, node: it.Node, card: it.Surface, open: cardOpen(p, it.Surface), inline: k}, style, m)
				add(sg, "\uFFFC", sp, style, it.Groups)
				continue
			}
			src := boxText(it.Node)
			faceGroups := append(slices.Clone(it.Groups), it.Face)
			bs := th.Resolve(faceGroups)
			face := textStyleFor(bs, m)
			lay := shapeSpan(lc.textSystem, src, text.Style{Family: face.Family, Size: face.Size})
			w, h := lay.Size()
			sp := textSpanFor(style, m)
			sp.ObjectWidth, sp.ObjectHeight = max(w, m.Body*0.6)+boxPad*2, max(h*0.8, m.Body)
			add(seg{kind: segBox, from: it.From, to: it.To, text: src, node: it.Node, card: it.Surface, open: cardOpen(p, it.Surface), segFace: &segFace{face: face, shaped: lay}, groups: faceGroups}, "\uFFFC", sp, style, it.Groups)
		}
	}
	addComp([]vocab.Group{s.Group})
	addSugg([]vocab.Group{s.Group})
	sl.text = textBuf.String()
	font := text.Style{Family: family(base.Font, m), Size: m.Body * base.Size, Weight: base.Weight, Italic: base.Italic, LineHeight: m.Spacing}
	sl.layout = shapeRichText(lc.textSystem, sl.text, tspans, objSpecs, runePos, u, font, shape)
	sl.fontSize = font.Size
	_, sl.h = sl.layout.Size()
	sl.h = max(sl.h, lineHeight(m, m.Body*base.Size))
	for _, line := range sl.layout.Lines() {
		sl.reach = max(sl.reach, line.Rect.X+line.Rect.W)
	}
	if len(p.Surfaces) == 1 && !p.Object {
		sl.stops = make([]surfStopAt, len(p.Stops))
		at := newU16Cursor(sl)
		for i, st := range p.Stops {
			sl.stops[i] = surfStopAt{i: int32(i), u: int32(at.of(st.Offset(), st.Caret.Stop))}
		}
	} else {
		n := 0
		for _, st := range p.Stops {
			if int(st.Surface) == index {
				n++
			}
		}
		sl.stops = make([]surfStopAt, 0, n)
		at := newU16Cursor(sl)
		for i, st := range p.Stops {
			if int(st.Surface) != index {
				continue
			}
			sl.stops = append(sl.stops, surfStopAt{i: int32(i), u: int32(at.of(st.Offset(), st.Caret.Stop))})
		}
	}
	return sl
}

// boxText is what a closed inline node shows: its source text.
func boxText(n *doc.Node) string {
	if t := n.Text(); t != "" {
		return t
	}
	return "□"
}

// u16Of is the UTF-16 index of a slot offset and the stop chosen there:
// a ghost's stops stand before each of its glyphs and at its end (a
// marker's separator is a gap, not a stop, so its end is past it); a stop
// no ghost holds is the text's.
