package shell

import (
	"fmt"
	"time"

	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
	"github.com/ekesti/etch/gfx/geom"
	"github.com/ekesti/etch/sys/transfer"
	"github.com/ekesti/etch/ui"
)

const shellDragFormat transfer.Format = "incipit/shell-drag"

// springFor is how long something is held over a group before the field
// goes into it.
const springFor = 700 * time.Millisecond

// dragFrom makes h the source of v, dimmed in place while it is dragged,
// and reports whether it is currently being dragged.
func (s *State) dragFrom(c *ui.Ctx, h ui.Handle, v shellDrag) bool {
	h.DragSource(ui.DragSource{
		OnDragStart: func(*ui.InputEvent) (ui.DragPayload, bool) {
			s.markDirty()
			return ui.DragPayload{
				Data:       transfer.New(transfer.NewItem(transfer.Bytes(shellDragFormat, []byte("shell")))),
				Local:      v,
				Operations: transfer.Move | transfer.Copy,
				HotX:       12,
				HotY:       12,
			}, true
		},
		OnDragEnd: func(transfer.Result) {
			s.markDirty()
		},
		Preview: func(c *ui.Ctx) {
			s.dragPreview(c, v)
		},
	})
	ds, active := c.ActiveDrag()
	if !active || ds.SourceKey != h.Key() {
		return false
	}
	s.field.dragNext = v
	h.Opacity(0.4)
	return true
}

func (s *State) dragPreview(c *ui.Ctx, v shellDrag) {
	semantic, _ := s.Colors.At(s.Settings, s.Colors.FrameNow(c))
	scale := s.Settings.UIFontSize
	k := scale / theme.DefaultUIFontSize
	var icon components.IconName
	var iconColor ui.Color
	var title string
	count := 0
	switch d := v.(type) {
	case sheetDrag:
		icon, iconColor = components.IconFileText, semantic.Icon.Muted
		if sh, ok := s.shownSheet(d.id); ok {
			title = sheetTitle(sh)
		} else {
			for _, held := range s.lane.held {
				if held.ID == d.id {
					title = sheetTitle(held)
					break
				}
			}
		}
		if title == "" {
			title = locales.Untitled()
		}
		count = len(s.carried(d))
	case trayDrag:
		icon, iconColor = components.IconTray, semantic.Icon.Muted
		title = locales.Tray()
		count = len(s.carried(d))
	case groupDrag:
		icon, iconColor = components.IconFolder, semantic.Icon.Muted
		if s.Library != nil {
			if g, ok := s.Library.Group(d.id); ok {
				icon = groupIcon(g)
				iconColor = groupInk(semantic, g, iconColor)
				title = g.Title()
			}
		}
	case queryDrag:
		icon, iconColor = components.IconBookmark, semantic.Accent.Foreground
		title = queryName(d.text)
		if title == "" {
			title = d.text
		}
	}
	if title == "" {
		return
	}
	controls := theme.DefaultControls.Scaled(scale)
	ui.Row(c).
		PadXY(theme.Space08.DIPs(scale), theme.Space06.DIPs(scale)).
		Gap(theme.Space06.DIPs(scale)).
		Align(ui.AlignStart, ui.AlignCenter).
		Radius(controls.Radius).
		Bg(semantic.Surface.Elevated).
		Border(ui.Border{Width: components.Rim, Color: semantic.Border.Default}).
		Shadow(ui.Shadow{OffsetY: 4 * k, Blur: 12 * k, Color: ui.RGBA(0, 0, 0, 0.18)}).
		Body(func() {
			components.Icon(c, icon.SVG(), 14*k, iconColor).Shrink(0)
			components.CenteredLabel(c, title, theme.TextSmall, semantic.Text.Heading).MaxLines(1)
			if count > 1 {
				line := theme.TextXSmall.LineHeight(scale)
				ui.Row(c).H(ui.Px(line)).MinW(ui.Px(line)).PadXY(4*k, 0).Radius(line/2).
					Align(ui.AlignCenter, ui.AlignCenter).Bg(semantic.Accent.Foreground).Body(func() {
					components.TabularCenteredLabel(c, fmt.Sprint(count), theme.TextXSmall, semantic.Accent.OnAccent).MaxLines(1)
				})
			}
		})
}

// springLoad goes into g, the row id at from, once what it takes has been
// held over it springFor: so filing deep needs no letting go.
func (s *State) springLoad(c *ui.Ctx, id string, g GroupItem, over bool, from stageRect) {
	sp := &s.field.spring
	switch {
	case !over:
		if sp.id == id {
			*sp = springing{}
		}
		return
	case sp.id != id:
		*sp = springing{id: id, at: s.frameNow(c)}
	}
	if left := springFor - s.frameNow(c).Sub(sp.at); left > 0 {
		after(c, "spring-"+id, left)
		return
	}
	*sp = springing{}
	s.into(g, from)
}

// springing is the group something has been held over, since when.
type springing struct {
	id string
	at time.Time
}

// shellDrag is anything the shell drags: a sheet, the tray whole, a group,
// or a condition.
type shellDrag interface{ shellDrag() }

func (sheetDrag) shellDrag() {}
func (groupDrag) shellDrag() {}

// takes is what a drop target takes of the shell's drags.
type takes struct {
	sheets, groups, queries bool
}

// of reports whether t takes v.
func (t takes) of(v shellDrag) bool {
	switch v.(type) {
	case sheetDrag, trayDrag:
		return t.sheets
	case groupDrag:
		return t.groups
	case queryDrag:
		return t.queries
	}
	return false
}

type dropSlot struct {
	over    bool
	dropped shellDrag
	hasDrop bool
}

// dropOn makes target take what t allows of the shell's drags: it lights
// the target while one it takes goes on, more while it is over it, and
// reports whether one is, and the one dropped on it.
func (s *State) dropOn(c *ui.Ctx, semantic theme.Theme, target ui.Handle, t takes, animate bool) (over bool, dropped shellDrag, ok bool) {
	over, dropped, ok = s.dragOn(c, target, t)
	s.dropHighlight(c, semantic, target, s.field.drag != nil && t.of(s.field.drag), over, animate)
	return over, dropped, ok
}

// dropReach is how far past a small target's edge a drag still reaches
// it, at the reference type size.
const dropReach = 16

// reachFor is a zone the caller places around a small target, or one
// that rests mostly past the window's edge, which takes what t takes
// while a drag of it goes on, so the target is found without aiming at
// it; it is not built otherwise, and stands under the target, which keeps
// its own hover. It reports whether a drag is over it, and the one dropped
// on it.
type dropSlotKey struct {
	target ui.NodeKey
}

func (s *State) reachFor(c *ui.Ctx, key string, t takes) (zone ui.Handle, over bool, dropped shellDrag, ok bool) {
	if s.field.drag == nil || !t.of(s.field.drag) {
		return ui.Handle{}, false, nil, false
	}
	ui.Key(c, key, func() {
		zone = ui.Box(c).Float()
		over, dropped, ok = s.dragOn(c, zone, t)
	})
	return zone, over, dropped, ok
}

// dragOn makes target take what t allows of the shell's drags, for a
// target that shows it takes them its own way: it reports whether one is
// over it, and returns the one dropped on it.
func (s *State) dragOn(c *ui.Ctx, target ui.Handle, t takes) (over bool, dropped shellDrag, ok bool) {
	if c == nil || target.Key() == 0 {
		return false, nil, false
	}
	var slot *dropSlot
	ui.Key(c, dropSlotKey{target: target.Key()}, func() {
		slot = ui.Use(c, func() *dropSlot { return &dropSlot{} })
	})
	target.DropTarget(ui.DropTarget{
		AcceptFormats: []transfer.Format{shellDragFormat},
		OnDragOver: func(ev *ui.DragEvent) transfer.Operation {
			if v, ok := ev.Local.(shellDrag); ok && t.of(v) {
				if !slot.over {
					slot.over = true
					s.markDirty()
				}
				return transfer.Move
			}
			return transfer.None
		},
		OnDragLeave: func() {
			if slot.over {
				slot.over = false
				s.markDirty()
			}
		},
		OnDrop: func(ev *ui.DragEvent) bool {
			slot.over = false
			if v, ok := ev.Local.(shellDrag); ok && t.of(v) {
				slot.dropped = v
				slot.hasDrop = true
				s.markDirty()
				return true
			}
			return false
		},
	})
	// Check live active drag status if active drag stopped without leave.
	if slot.over {
		if _, active := c.ActiveDrag(); !active {
			slot.over = false
		}
	}
	if slot.hasDrop {
		d := slot.dropped
		slot.dropped = nil
		slot.hasDrop = false
		return false, d, true
	}
	return slot.over, nil, false
}

// dropHighlight lights a target: the accent's hint while something it
// takes is dragged, its tint and rim while it is over it.
func (s *State) dropHighlight(c *ui.Ctx, semantic theme.Theme, target ui.Handle, takes, over bool, animate bool) {
	var can, amount float32
	if takes || over {
		can = 1
	}
	if over {
		amount = 1
	}
	if animate {
		can = followHandle(c, target, "drop-can", can, components.MotionQuick, animate)
		amount = followHandle(c, target, "drop", amount, components.MotionQuick, animate)
	}
	if can > 0.001 {
		hint := components.Blend(ui.Transparent(), semantic.Accent.Hint, can)
		target.Bg(components.Blend(hint, semantic.Accent.Tint, amount))
		target.Border(ui.Border{Width: 1, Color: components.Blend(ui.Transparent(), semantic.Accent.Foreground, amount)})
	}
}

func posStageRect(h ui.Handle, r geom.RectF) {
	h.Pos(float32(r.X), float32(r.Y)).Size(ui.Px(float32(r.W)), ui.Px(float32(r.H)))
}
