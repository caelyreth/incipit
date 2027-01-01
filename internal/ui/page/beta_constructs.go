package page

import (
	"strings"
	"time"
	"unicode/utf8"

	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
)

func nodeAttrText(n *doc.Node, field uint16) string {
	if n == nil {
		return ""
	}
	if v, ok := n.Attrs().Get(field); ok {
		return v.Text()
	}
	return ""
}

// --- OpaqueBlock ----------------------------------------------------------

type opaqueBlockKind struct{ baseKind }

func opaqueHeaderH(m Metrics) float32 {
	return max(m.Body*1.45, 24)
}

func opaqueBlockLabel(n *doc.Node) string {
	flavor := strings.TrimSpace(nodeAttrText(n, profile.FieldFlavor))
	info := strings.TrimSpace(nodeAttrText(n, profile.FieldInfo))
	var base string
	switch strings.ToLower(flavor) {
	case "html":
		base = locales.BlockOpaqueHTML()
	case "frontmatter":
		base = locales.BlockOpaqueFrontmatter()
	case "refdef", "ref":
		base = locales.BlockOpaqueReference()
	case "footnote":
		base = locales.BlockOpaqueFootnote()
	case "", "raw":
		base = locales.BlockOpaqueRaw()
	default:
		base = "/" + flavor
	}
	if info != "" {
		return base + " · " + info
	}
	return base
}

func (opaqueBlockKind) lay(lc *layoutCache, u *unitLayout, p *present.Presentation, comp *policy.Composition, th present.Theme, m Metrics, width float32, _ objectIn) {
	padX := panelInset(m) * panelAcross
	padY := panelInset(m)
	hdrH := opaqueHeaderH(m)
	bodyW := max(width-2*padX, m.Body*4)
	y := hdrH + padY*0.65
	for i, s := range p.Surfaces {
		sl := lc.laySurface(i, s, p, comp, th, m, textShape{Width: bodyW})
		// Always show an opaque block's raw slot so unselected raw HTML / refdefs /
		// unknown blocks remain visible and directly editable.
		sl.shown = true
		sl.panel = false
		sl.x, sl.y, sl.left = padX, y, padX
		u.surfaces = append(u.surfaces, sl)
		y += sl.h
	}
	u.h = max(y+padY, hdrH+lineHeight(m, m.Body*0.9)+padY)
	u.box = text.Rect{W: width, H: u.h}
	u.drawn = u.box
	u.frame = panelRadius
}

func (opaqueBlockKind) cover(u *unitLayout, s *surfaceLayout) (text.Rect, bool) {
	if s.card {
		return text.Rect{}, false
	}
	hdrH := max(s.y-4, 0)
	return text.Rect{X: 0, Y: hdrH, W: u.box.W, H: max(u.h-hdrH, s.h)}, true
}

func (opaqueBlockKind) paint(el *Element, p components.VectorPainter, u *unitLayout, ux, uy float32) float32 {
	t, m := el.Theme, el.Editor.metrics
	box := text.Rect{X: ux + u.box.X, Y: uy + u.box.Y, W: u.box.W, H: u.shown}
	hdrH := opaqueHeaderH(m)
	fillRect(p, box, t.Surface.Inset, panelRadius)
	strokeRect(p, box, t.Border.Variant, panelRadius, 1)
	if box.H > hdrH+2 {
		fillRect(p, text.Rect{X: box.X + 1, Y: box.Y + hdrH, W: max(box.W-2, 0), H: 1}, t.Border.Variant, 0)
	}
	label := opaqueBlockLabel(u.pres.Node)
	size := max(el.chromeSize()*0.76, 11)
	lay := shapeSpan(el.textSys(), label, text.Style{Family: theme.MonoFontFamily, Size: size, Weight: 500})
	_, lh := lay.Size()
	padX := panelInset(m) * panelAcross
	paintText(p, lay, box.X+padX, box.Y+(hdrH-lh)/2, t.Text.Muted)
	return 0
}

// --- Meta -----------------------------------------------------------------

const partMetaToggle part = "meta-toggle"

type metaState struct {
	collapsed bool
	inited    bool
}

type metaRow struct {
	keyLay *textLayout
	valLay *textLayout
	y, h   float32
}

type metaLayout struct {
	entries   int
	rows      []metaRow
	hdrH      float32
	keyW      float32
	padX      float32
	collapsed bool
}

type metaKind struct{ baseKind }

func (el *Element) metaStateOf(id doc.ID, create bool) *metaState {
	if !create {
		return recalled[metaState](el, id, "meta")
	}
	return memo(el, id, "meta", func() *metaState { return &metaState{} })
}

func metaEntries(n *doc.Node) [][2]string {
	if n == nil {
		return nil
	}
	v, ok := n.Attrs().Get(profile.FieldMetaEntries)
	if !ok || v.Kind() != doc.ValueList {
		return nil
	}
	recs := v.Records()
	out := make([][2]string, 0, len(recs))
	for _, rec := range recs {
		var k, val string
		if fk, has := rec.Get(profile.FieldMetaKey); has {
			k = fk.Text()
		}
		if fv, has := rec.Get(profile.FieldMetaValue); has {
			val = fv.Text()
		}
		out = append(out, [2]string{k, val})
	}
	return out
}

func (metaKind) holds(u *unitLayout) int {
	if u.meta != nil && !u.meta.collapsed && u.meta.entries > 0 {
		return 1
	}
	return 0
}

func (metaKind) step(el *Element, u *unitLayout, in *objectIn) {
	ms := el.metaStateOf(u.pres.Unit, true)
	if !ms.inited {
		ms.inited = true
		ms.collapsed = len(metaEntries(u.pres.Node)) > 4
	}
	in.metaCollapsed = ms.collapsed
}

func (metaKind) reach(_ *Element, u *unitLayout) text.Rect {
	if u.meta == nil {
		return text.Rect{}
	}
	return text.Rect{X: u.x + u.box.X, Y: u.y + u.box.Y, W: u.box.W, H: u.meta.hdrH}
}

func (metaKind) controls(el *Element, u *unitLayout) []control {
	if u.meta == nil {
		return nil
	}
	rect := text.Rect{X: u.x + u.box.X, Y: u.y + u.box.Y, W: u.box.W, H: u.meta.hdrH}
	key := controlKey{unit: u.pres.Unit, part: partMetaToggle}
	id := u.pres.Unit
	return []control{{
		key:    key,
		rect:   rect,
		cursor: input.CursorPointer,
		press: func(x, y float32, _ int, _ bool, _ time.Time) drag {
			return &clickControlDrag{
				id:   key,
				rect: rect,
				last: components.PtF{X: x, Y: y},
				action: func(_ time.Time) {
					ms := el.metaStateOf(id, true)
					if !ms.inited {
						ms.inited = true
						ms.collapsed = len(metaEntries(u.pres.Node)) > 4
					}
					ms.collapsed = !ms.collapsed
					el.wake()
				},
			}
		},
	}}
}

func (metaKind) lay(lc *layoutCache, u *unitLayout, p *present.Presentation, _ *policy.Composition, _ present.Theme, m Metrics, width float32, in objectIn) {
	entries := metaEntries(p.Node)
	hdrH := max(m.Body*1.65, 28)
	padX := panelInset(m) * panelAcross
	padY := panelInset(m) * 0.7
	collapsed := in.metaCollapsed
	if len(entries) == 0 {
		collapsed = true
	}
	keyW := min(max(width*0.26, 72), 160)
	colGap := m.Body * 0.75
	valW := max(width-2*padX-keyW-colGap, m.Body*4)
	ml := &metaLayout{
		entries:   len(entries),
		hdrH:      hdrH,
		keyW:      keyW,
		padX:      padX,
		collapsed: collapsed,
	}
	y := hdrH
	if !collapsed && len(entries) > 0 {
		y += padY
		rowGap := m.Body * 0.3
		keySize := m.Body * 0.82
		valSize := m.Body * 0.86
		keyStyle := text.Style{Family: theme.MonoFontFamily, Size: keySize, Weight: 500, LineHeight: m.Spacing}
		valStyle := text.Style{Family: theme.UIFontFamily, Size: valSize, Weight: 400, LineHeight: m.Spacing}
		for i, kv := range entries {
			if i > 0 {
				y += rowGap
			}
			kLay := shapeRichText(lc.textSystem, kv[0], nil, nil, utf8.RuneCountInString(kv[0]), utf16Len(kv[0]), keyStyle, textShape{Width: keyW})
			vLay := shapeRichText(lc.textSystem, kv[1], nil, nil, utf8.RuneCountInString(kv[1]), utf16Len(kv[1]), valStyle, textShape{Width: valW})
			_, kh := kLay.Size()
			_, vh := vLay.Size()
			rh := max(kh, vh, lineHeight(m, valSize))
			ml.rows = append(ml.rows, metaRow{keyLay: kLay, valLay: vLay, y: y, h: rh})
			y += rh
		}
		y += padY
	}
	u.meta = ml
	u.h = y
	u.box = text.Rect{W: width, H: u.h}
	u.drawn = u.box
	u.frame = panelRadius
}

func (metaKind) paint(el *Element, p components.VectorPainter, u *unitLayout, ux, uy float32) float32 {
	ml := u.meta
	if ml == nil {
		return 0
	}
	t := el.Theme
	box := text.Rect{X: ux + u.box.X, Y: uy + u.box.Y, W: u.box.W, H: u.shown}
	fillRect(p, box, t.Surface.Inset, panelRadius)
	strokeRect(p, box, t.Border.Variant, panelRadius, 1)

	scale := el.chromeScale()
	lit := el.lit(controlKey{unit: u.pres.Unit, part: partMetaToggle})
	if lit > 0.004 {
		hdr := text.Rect{X: box.X, Y: box.Y, W: box.W, H: min(ml.hdrH, box.H)}
		fillRect(p, hdr, t.GhostElement.Hover.ScaleAlpha(lit), panelRadius)
	}
	iconSize := 12 * scale
	chev := components.IconChevronDown
	if ml.collapsed {
		chev = components.IconChevronRight
	}
	ix := box.X + ml.padX
	iy := box.Y + (ml.hdrH-iconSize)/2
	paintIcon(p, chev.SVG(), text.Rect{X: ix, Y: iy, W: iconSize, H: iconSize}, t.Icon.Muted)

	hdrSize := max(el.chromeSize()*0.8, 11)
	titleLay := shapeSpan(el.textSys(), locales.BlockMeta(), text.Style{Family: theme.UIFontFamily, Size: hdrSize, Weight: 600})
	_, th := titleLay.Size()
	paintText(p, titleLay, ix+iconSize+6*scale, box.Y+(ml.hdrH-th)/2, t.Text.Muted)

	if ml.entries > 0 {
		countLay := shapeSpan(el.textSys(), locales.MetaEntriesCount(ml.entries), text.Style{Family: theme.UIFontFamily, Size: hdrSize * 0.92, Weight: 400})
		cw, ch := countLay.Size()
		paintText(p, countLay, box.X+box.W-ml.padX-cw, box.Y+(ml.hdrH-ch)/2, t.Text.Muted.ScaleAlpha(0.8))
	}

	if !ml.collapsed && len(ml.rows) > 0 && box.H > ml.hdrH+2 {
		fillRect(p, text.Rect{X: box.X + 1, Y: box.Y + ml.hdrH, W: max(box.W-2, 0), H: 1}, t.Border.Variant, 0)
		colGap := el.Editor.metrics.Body * 0.75
		clipRect(p, box, panelRadius, func() {
			for _, row := range ml.rows {
				ry := box.Y + row.y
				if ry >= box.Y+box.H {
					break
				}
				paintText(p, row.keyLay, box.X+ml.padX, ry, t.Text.Muted)
				paintText(p, row.valLay, box.X+ml.padX+ml.keyW+colGap, ry, t.Text.Default)
			}
		})
	}
	return 0
}

// --- OpaqueInline ---------------------------------------------------------

type opaqueInlineKind struct{}

func opaqueInlineDisplay(n *doc.Node) string {
	if raw := nodeAttrText(n, profile.FieldRaw); raw != "" {
		return raw
	}
	if txt := n.Text(); txt != "" {
		return txt
	}
	if flavor := nodeAttrText(n, profile.FieldFlavor); flavor != "" {
		return flavor
	}
	return "□"
}

func (opaqueInlineKind) lay(lc *layoutCache, sg seg, style present.Style, m Metrics) (seg, text.Span) {
	label := opaqueInlineDisplay(sg.node)
	size := m.Body * style.Size * 0.85
	face := text.Style{Family: theme.MonoFontFamily, Size: size, Weight: 400}
	lay := shapeSpan(lc.textSystem, label, face)
	w, h := lay.Size()
	padX := float32(5)
	padY := float32(1.5)
	sp := textSpanFor(style, m)
	sp.ObjectWidth = max(w, size*0.6) + 2*padX
	sp.ObjectHeight = max(h*0.78, size*0.78) + padY
	sp.ObjectDescent = max(h*0.22, size*0.22) + padY
	sg.text = label
	sg.segFace = &segFace{face: face, shaped: lay}
	return sg, sp
}

func (opaqueInlineKind) paint(el *Element, p components.VectorPainter, sg seg, o text.Rect) {
	t := el.Theme
	bg := t.Surface.Inset
	border := t.Border.Variant
	if sg.open {
		bg = t.Prose.Selection
		border = t.Accent.Foreground
	}
	fillRect(p, o, bg, 4)
	strokeRect(p, o, border, 4, 1)
	if sg.segFace != nil && sg.shaped != nil {
		w, h := sg.shaped.Size()
		paintText(p, sg.shaped, o.X+(o.W-w)/2, o.Y+(o.H-h)/2, t.Text.Muted)
	}
}

func (opaqueInlineKind) step(*Element, seg) {}

// --- ExtInline ------------------------------------------------------------

type extChip struct {
	prefix  *textLayout
	body    *textLayout
	args    *textLayout
	prefixW float32
	bodyW   float32
	argsW   float32
	gap     float32
	padX    float32
}

type extInlineKind struct{}

func trimExtArgs(args string) string {
	const maxRunes = 24
	if utf8.RuneCountInString(args) <= maxRunes {
		return args
	}
	var b strings.Builder
	n := 0
	for _, r := range args {
		if n >= maxRunes-1 {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteRune('…')
	return b.String()
}

func (extInlineKind) lay(lc *layoutCache, sg seg, style present.Style, m Metrics) (seg, text.Span) {
	flavor := strings.TrimSpace(nodeAttrText(sg.node, profile.FieldFlavor))
	args := strings.TrimSpace(nodeAttrText(sg.node, profile.FieldArgs))
	bodyText := sg.node.Text()

	baseSize := m.Body * style.Size
	metaSize := baseSize * 0.8
	prefixStr := "/" + flavor
	prefixLay := shapeSpan(lc.textSystem, prefixStr, text.Style{Family: theme.MonoFontFamily, Size: metaSize, Weight: 500})
	pw, ph := prefixLay.Size()

	var bodyLay *textLayout
	var bw, bh float32
	if bodyText != "" {
		bodyLay = shapeSpan(lc.textSystem, bodyText, textStyleFor(style, m))
		bw, bh = bodyLay.Size()
	}

	var argsLay *textLayout
	var aw, ah float32
	if args != "" {
		argsLay = shapeSpan(lc.textSystem, "("+trimExtArgs(args)+")", text.Style{Family: theme.MonoFontFamily, Size: metaSize, Weight: 400})
		aw, ah = argsLay.Size()
	}

	padX := float32(6)
	gap := float32(4)
	totalW := pw
	if bw > 0 {
		totalW += gap + bw
	}
	if aw > 0 {
		totalW += gap + aw
	}
	maxH := max(ph, bh, ah, baseSize)
	sp := textSpanFor(style, m)
	sp.ObjectWidth = totalW + 2*padX
	sp.ObjectHeight = maxH*0.78 + 2
	sp.ObjectDescent = maxH*0.22 + 2

	sg.text = bodyText
	sg.segFace = &segFace{
		face: textStyleFor(style, m),
		ext: &extChip{
			prefix:  prefixLay,
			body:    bodyLay,
			args:    argsLay,
			prefixW: pw,
			bodyW:   bw,
			argsW:   aw,
			gap:     gap,
			padX:    padX,
		},
	}
	return sg, sp
}

func (extInlineKind) paint(el *Element, p components.VectorPainter, sg seg, o text.Rect) {
	t := el.Theme
	bg := t.Surface.Inset
	border := t.Border.Variant
	if sg.open {
		border = t.Accent.Foreground
	}
	fillRect(p, o, bg, 5)
	strokeRect(p, o, border, 5, 1)
	if sg.open {
		fillRect(p, text.Rect{X: o.X + 4, Y: o.Y + o.H + 1.5, W: max(o.W-8, 0), H: 1.5}, t.Accent.Foreground, 1)
	}
	if sg.segFace == nil || sg.ext == nil {
		return
	}
	ec := sg.ext
	x := o.X + ec.padX
	_, ph := ec.prefix.Size()
	paintText(p, ec.prefix, x, o.Y+(o.H-ph)/2, t.Accent.Foreground.ScaleAlpha(0.85))
	x += ec.prefixW
	if ec.body != nil {
		x += ec.gap
		_, bh := ec.body.Size()
		paintText(p, ec.body, x, o.Y+(o.H-bh)/2, t.Prose.Text)
		x += ec.bodyW
	}
	if ec.args != nil {
		x += ec.gap
		_, ah := ec.args.Size()
		paintText(p, ec.args, x, o.Y+(o.H-ah)/2, t.Text.Muted)
	}
}

func (extInlineKind) step(*Element, seg) {}

// --- Comment writing-only chrome ------------------------------------------

func commentLabel(ctx profile.Container) string {
	base := locales.BlockCommentNote()
	if strings.EqualFold(ctx.CommentFlavor, "scratch") {
		base = locales.BlockCommentScratch()
	}
	if ctx.CommentAuthor != "" {
		return base + " · " + ctx.CommentAuthor
	}
	return base
}

func (el *Element) paintCommentChrome(p components.VectorPainter, pl *pageLayout, idx int, u *unitLayout, ctx profile.Container, ox, uy float32) {
	if el.print != nil || ctx.Comments <= 0 {
		return
	}
	t, m := el.Theme, el.Editor.metrics
	prevIn := idx > 0 && profile.ContainerOf(pl.units[idx-1].pres.Context).Comments > 0
	nextIn := idx+1 < len(pl.units) && profile.ContainerOf(pl.units[idx+1].pres.Context).Comments > 0

	left := ox + listIndent(ctx.Indent, m) + float32(ctx.Quotes)*m.Indent + float32(ctx.Comments-1)*m.Indent
	right := ox + m.Width
	bandTop := uy - m.Gap/2
	bandH := u.h + m.Gap
	if !prevIn {
		bandTop = uy - m.Gap*0.25
		bandH = u.h + m.Gap*0.75
	}
	if !nextIn {
		bandH -= m.Gap * 0.5
	}
	if !prevIn && !nextIn {
		bandH = u.h + m.Gap*0.5
	}
	band := text.Rect{X: left, Y: bandTop, W: max(right-left, m.Body*4), H: max(bandH, u.h)}
	fillRect(p, band, t.Surface.Inset.ScaleAlpha(0.55), 4)
	barX := left + m.Indent*0.25
	fillRect(p, text.Rect{X: barX, Y: band.Y + 2, W: 2, H: max(band.H-4, 2)}, t.Text.Muted.ScaleAlpha(0.45), 1)
	if !prevIn {
		label := commentLabel(ctx)
		size := max(el.chromeSize()*0.72, 10)
		lay := shapeSpan(el.textSys(), label, text.Style{Family: theme.UIFontFamily, Size: size, Weight: 500})
		lw, _ := lay.Size()
		paintText(p, lay, band.X+band.W-lw-8, band.Y+3, t.Text.Muted.ScaleAlpha(0.75))
	}
}

// printExcluded reports whether a presentation unit is writing-only or
// metadata and must be omitted from printed PDF output and page-break flows.
func printExcluded(p *present.Presentation) bool {
	if p == nil {
		return true
	}
	return p.Kind == profile.Meta || profile.ContainerOf(p.Context).Comments > 0
}
