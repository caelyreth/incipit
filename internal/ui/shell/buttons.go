package shell

import (
	"math"

	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/ekesti/etch/sys/input"
	"github.com/ekesti/etch/ui"
)

// chromeButton is one of the shell's icon buttons on the desk's column
// heads: subtle, its glyph in the icons' muted ink (16 at the reference
// type size), at the type size around it (components.UIFontSize). label
// names it; tooltip is what its hint says, the label when empty, binding
// its key and side where the hint stands.
type chromeButton struct {
	key, label, tooltip string
	binding             string
	side                components.HintSide
	icon                components.IconName
	action              func()
}

func (b chromeButton) view(c *ui.Ctx, semantic theme.Theme, animate bool) ui.Handle {
	tooltip := b.tooltip
	if tooltip == "" {
		tooltip = b.label
	}
	action := b.action
	if action == nil {
		action = func() {}
	}
	return components.IconButton{
		Key: b.key, Label: b.label, Tooltip: tooltip, Binding: b.binding, HintSide: b.side, Icon: b.icon.SVG(),
		Style: components.SubtleButton, Size: components.MediumButton,
		IconSize: 16 * components.UIFontSize(c) / theme.DefaultUIFontSize, IconColor: semantic.Icon.Muted,
		Animate: animate, Action: action,
	}.View(c, semantic)
}

// laneCircleButton is a round field-lane control button sized size wide,
// its hint, hint and its key binding, standing past it, into the field.
func laneCircleButton(c *ui.Ctx, semantic theme.Theme, key string, icon components.IconName, label, hint, binding string, selected bool, size float32, animate bool, onClick func()) ui.Handle {
	var btn ui.Handle
	ui.Key(c, key, func() {
		btn = ui.Box(c).Size(ui.Px(size), ui.Px(size)).Radius(size/2).
			Align(ui.AlignCenter, ui.AlignCenter).PreserveFocus().Cursor(input.CursorPointer).
			Access(ui.Access{
				Role:    input.RoleButton,
				Label:   label,
				Actions: input.ActionPress,
			}).
			OnClick(func(ev *ui.InputEvent) {
				ev.StopPropagation()
				if onClick != nil {
					onClick()
				}
			})
		components.Hint(c, semantic, btn, hint, binding, components.HintAfter)
		// The place the field shows stands inverse among them.
		on := float32(0)
		if selected {
			on = 1
		}
		if animate {
			on = followHandle(c, btn, "selected", on, components.MotionQuick, animate)
		}
		ground := components.Blend(semantic.Surface.Page, semantic.Surface.Inverse, on)
		ink := components.Blend(semantic.Icon.Muted, semantic.Text.OnInverse, on)
		rim := semantic.Border.Variant.ScaleAlpha(1 - on)
		btn.Bg(ground).
			Interactive(ui.Style{}.Bg(components.Blend(ground, semantic.GhostElement.Hover, 1)), components.HoverSpring(animate)).
			Border(ui.Border{Width: 1, Color: rim})
		btn.Body(func() {
			components.Icon(c, icon.SVG(), size/2, ink)
		})
	})
	return btn
}

type miniCloseSlot struct {
	pressed bool
	fired   bool
	downX   float32
	downY   float32
}

// miniCloseButton renders a compact round × icon button with a faded hover
// fill, used on kept bookmarks and query ribbons.
func (s *State) miniCloseButton(
	c *ui.Ctx,
	semantic theme.Theme,
	key, label, tooltip string,
	size, glyph float32,
	ink, hoverFill ui.Color,
	animate bool,
	onClick func(),
) ui.Handle {
	slot := ui.Use(c, func() *miniCloseSlot { return &miniCloseSlot{} })
	btn := ui.Box(c).Size(ui.Px(size), ui.Px(size)).Radius(size/2).
		Align(ui.AlignCenter, ui.AlignCenter).PreserveFocus().Cursor(input.CursorPointer).
		Access(ui.Access{
			Role:    input.RoleButton,
			Label:   label,
			Actions: input.ActionPress,
		}).
		Input(ui.Input{
			Opaque:        true,
			PreserveFocus: true,
			OnPointerDown: func(ev *ui.InputEvent) {
				if ev == nil || ev.Button != 0 {
					return
				}
				slot.pressed = true
				slot.fired = false
				slot.downX, slot.downY = ev.WindowX, ev.WindowY
				ev.SetCapture()
				ev.PreventDefault()
				ev.StopPropagation()
			},
			OnPointerUp: func(ev *ui.InputEvent) {
				if !slot.pressed || ev == nil || ev.Button != 0 {
					return
				}
				wasPressed := slot.pressed
				slot.pressed = false
				ev.ReleaseCapture()
				ev.StopPropagation()
				if wasPressed && math.Hypot(float64(ev.WindowX-slot.downX), float64(ev.WindowY-slot.downY)) <= input.TouchSlop {
					slot.fired = true
					if onClick != nil {
						onClick()
					}
					s.markDirty()
				}
			},
			OnPointerCancel: func(*ui.InputEvent) {
				slot.pressed = false
			},
		}).
		OnClick(func(ev *ui.InputEvent) {
			ev.StopPropagation()
			if slot.fired {
				slot.fired = false
				return
			}
			if onClick != nil {
				onClick()
			}
		})
	components.Hint(c, semantic, btn, tooltip, "", components.HintAbove)
	btn.Bg(hoverFill.WithAlpha(0)).
		Interactive(ui.Style{}.Bg(hoverFill), components.HoverSpring(animate))
	btn.Body(func() {
		components.Icon(c, components.IconClose.SVG(), glyph, ink)
	})
	return btn
}
