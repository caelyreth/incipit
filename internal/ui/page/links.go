package page

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/sys/transfer"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/locales"
)

// linkTarget is a link mark read directly from the document snapshot on demand.
type linkTarget struct {
	url   string
	title string
	slot  doc.SlotRef
	from  int
	to    int
}

type linkHover struct {
	target linkTarget
	rect   text.Rect // in page coordinates
}

// safeLinkURL validates that raw uses an allowlisted external scheme
// (http, https, or mailto) and rejects control characters and unsafe schemes
// such as file:, javascript:, or data:.
func safeLinkURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return "", false
		}
		return s, true
	case "mailto":
		if strings.TrimSpace(u.Opaque) == "" && strings.TrimSpace(u.Path) == "" {
			return "", false
		}
		return s, true
	default:
		return "", false
	}
}

// openLink validates raw against safeLinkURL and dispatches to Editor.OpenURL.
func (ed *Editor) openLink(raw string) bool {
	safe, ok := safeLinkURL(raw)
	if !ok {
		return false
	}
	if ed.OpenURL != nil {
		ed.OpenURL(safe)
	}
	return true
}

// copyText writes plain UTF-8 text to the system clipboard through the editor's hook.
func (ed *Editor) copyText(s string) bool {
	if s == "" {
		return false
	}
	data := transfer.New(transfer.NewItem(transfer.Bytes(transfer.Text, []byte(s))))
	if err := ed.writeClipboardData(data); err != nil {
		if ed.OnClipboardError != nil {
			ed.OnClipboardError(err)
		}
		return false
	}
	return true
}

func linkMarkOf(ms *doc.MarkSet) (doc.Mark, string, string, bool) {
	if ms == nil {
		return doc.Mark{}, "", "", false
	}
	m, ok := ms.Get(profile.Link)
	if !ok {
		return doc.Mark{}, "", "", false
	}
	var dest, title string
	if v, has := m.Attrs.Get(profile.FieldURL); has {
		dest = v.Text()
	}
	if v, has := m.Attrs.Get(profile.FieldTitle); has {
		title = v.Text()
	}
	if dest == "" {
		return doc.Mark{}, "", "", false
	}
	return m, dest, title, true
}

func sameLinkMark(a, b doc.Mark) bool {
	return a.Kind == b.Kind && a.Attrs.Equal(b.Attrs)
}

// linkAtSlotOffset finds the contiguous profile.Link run covering probe inside slot.
func linkAtSlotOffset(snap *doc.Snapshot, slot doc.SlotRef, probe int) (linkTarget, bool) {
	if snap == nil || probe < 0 {
		return linkTarget{}, false
	}
	n, ok := snap.Node(slot.Node)
	if !ok || slot.Slot < 0 || slot.Slot >= n.NumSlots() || !n.Slot(slot.Slot).IsInline() {
		return linkTarget{}, false
	}
	content := n.Slot(slot.Slot).Content()
	if probe >= content.Len() {
		return linkTarget{}, false
	}
	it, _, ok := content.ItemAt(probe)
	if !ok || it.Node != nil {
		return linkTarget{}, false
	}
	mark, dest, title, ok := linkMarkOf(it.Marks)
	if !ok {
		return linkTarget{}, false
	}
	// Expand across contiguous runs sharing the exact same link mark.
	from, to := -1, -1
	content.Each(func(at int, run doc.Item) bool {
		end := at + run.Len()
		if run.Node == nil {
			if m, _, _, has := linkMarkOf(run.Marks); has && sameLinkMark(m, mark) {
				if from < 0 {
					from, to = at, end
				} else if to == at {
					to = end
				} else if probe >= to {
					from, to = at, end
				}
				return true
			}
		}
		if from >= 0 && probe >= from && probe < to {
			return false
		}
		from, to = -1, -1
		return true
	})
	if from < 0 || probe < from || probe >= to {
		return linkTarget{}, false
	}
	return linkTarget{url: dest, title: title, slot: slot, from: from, to: to}, true
}

// linkAtPoint returns the link mark and its laid-out line rectangle (in page
// coordinates) strictly containing page point (x, y).
func (el *Element) linkAtPoint(x, y float32) (linkTarget, text.Rect, bool) {
	ed := el.Editor
	if ed == nil || ed.layout == nil {
		return linkTarget{}, text.Rect{}, false
	}
	pl := ed.layout
	u, _ := pl.unitAtY(y)
	if u == nil || u.sketch || y < u.y || y >= u.bottom() {
		return linkTarget{}, text.Rect{}, false
	}
	if v := u.view; v.W > 0 && (x < u.x+v.X || x >= u.x+v.X+v.W) {
		return linkTarget{}, text.Rect{}, false
	}
	var s *surfaceLayout
	for _, cand := range u.surfaces {
		if !cand.shown {
			continue
		}
		ox, oy := u.origin(cand)
		if y >= oy && y < oy+cand.h && x >= ox && x <= ox+max(cand.w, cand.reach) {
			s = cand
			break
		}
	}
	if s == nil || s.layout == nil {
		return linkTarget{}, text.Rect{}, false
	}
	ox, oy := u.origin(s)
	lx, ly := x-ox, y-oy
	pos := s.layout.PositionAt(components.PtF{X: lx, Y: ly})
	st := s.nearest(s.layout.runeToU16(pos.Index))
	if st == nil {
		return linkTarget{}, text.Rect{}, false
	}
	c := st.caret()
	over := over(s.layout, pos, lx)
	probe := c.Pos.Offset
	if over == vocab.Backward && probe > 0 {
		probe--
	}
	snap := ed.Engine.Snapshot()
	lt, ok := linkAtSlotOffset(snap, c.Pos.Ref(), probe)
	if !ok && over == 0 && c.Pos.Offset > 0 {
		lt, ok = linkAtSlotOffset(snap, c.Pos.Ref(), c.Pos.Offset-1)
	}
	if !ok {
		return linkTarget{}, text.Rect{}, false
	}
	rg := input.TextRange{Start: s.u16Of(lt.from, 0), End: s.u16Of(lt.to, 0)}
	if rg.End <= rg.Start {
		return linkTarget{}, text.Rect{}, false
	}
	for _, r := range s.layout.SelectionRects(rg) {
		gb := glyphBox(s, r)
		gb.X += ox
		gb.Y += oy
		if contains(gb, x, y) {
			return lt, gb, true
		}
	}
	return linkTarget{}, text.Rect{}, false
}

// linkAtCaret returns the link mark at the current text selection head, if any.
func (el *Element) linkAtCaret() (linkTarget, bool) {
	ed := el.Editor
	if ed == nil {
		return linkTarget{}, false
	}
	sel := ed.Selection()
	if sel.Kind != doc.SelectText {
		return linkTarget{}, false
	}
	snap := ed.Engine.Snapshot()
	pos := sel.Head.Pos
	if lt, ok := linkAtSlotOffset(snap, pos.Ref(), pos.Offset); ok {
		return lt, true
	}
	if pos.Offset > 0 {
		return linkAtSlotOffset(snap, pos.Ref(), pos.Offset-1)
	}
	return linkTarget{}, false
}

// syncHoverLink updates el.hoverLink for page coordinates (x, y) while ModPrimary is held.
func (el *Element) syncHoverLink(x, y float32) bool {
	var next *linkHover
	if el.pointerIn && el.drag == nil && el.pointerMods&input.ModPrimary != 0 {
		if lt, r, ok := el.linkAtPoint(x, y); ok {
			next = &linkHover{target: lt, rect: r}
		}
	}
	prev := el.hoverLink
	el.hoverLink = next
	if prev == nil && next == nil {
		return false
	}
	if prev != nil && next != nil && prev.target == next.target && prev.rect == next.rect {
		return false
	}
	return true
}

// activeMenuLink returns the link targeted by an open context menu, if any.
func (el *Element) activeMenuLink() *linkTarget {
	if el.menuChosen {
		return el.menuLink
	}
	if lt, ok := el.linkAtCaret(); ok {
		return &lt
	}
	return nil
}

// linkMenuItems adds Open Link / Copy Link actions when the context menu targets a link.
func (el *Element) linkMenuItems(m *components.Menu) bool {
	lt := el.activeMenuLink()
	if lt == nil {
		return false
	}
	urlStr := lt.url
	added := false
	if safe, ok := safeLinkURL(urlStr); ok {
		m.Item(locales.OpenLink(), func() {
			el.Editor.openLink(safe)
		})
		added = true
	}
	m.Item(locales.CopyLink(), func() {
		el.Editor.copyText(urlStr)
	})
	return added || urlStr != ""
}

const maxLinkChipRunes = 56

func formatLinkChip(raw string) string {
	s := strings.TrimSpace(raw)
	if utf8.RuneCountInString(s) <= maxLinkChipRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxLinkChipRunes-1 {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteRune('…')
	return b.String()
}

// paintLinkChip draws a quiet floating URL chip near the hovered link while ModPrimary is held.
func (el *Element) paintLinkChip(p components.VectorPainter, view text.Rect, ox, oy float32) {
	if el.still || el.print != nil || el.hoverLink == nil || !el.pointerIn || el.drag != nil || el.pointerMods&input.ModPrimary == 0 {
		return
	}
	label := formatLinkChip(el.hoverLink.target.url)
	if label == "" {
		return
	}
	linkRect := el.hoverLink.rect
	linkRect.X += ox
	linkRect.Y += oy
	gap := float32(6)
	pad := float32(6)
	el.paintChip(p, label, func(chip text.Rect) (text.Rect, bool) {
		chip.X = max(view.X+pad, min(linkRect.X, view.X+view.W-chip.W-pad))
		chip.Y = linkRect.Y + linkRect.H + gap
		if chip.Y+chip.H > view.Y+view.H-pad {
			chip.Y = max(view.Y+pad, linkRect.Y-chip.H-gap)
		}
		return chip, true
	})
}
