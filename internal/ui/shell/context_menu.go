package shell

import (
	"runtime"

	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

type shellContextMenu struct {
	open    ui.State[bool]
	rev     ui.State[uint64]
	mounted bool
	label   string
	x, y    float32
	target  *ui.Ref
	build   func(*components.Menu)
}

func (s *State) openContextMenu(label string, x, y float32, target *ui.Ref, build func(*components.Menu)) {
	if s == nil || build == nil {
		return
	}
	s.ctxMenu.mounted = true
	s.ctxMenu.label = label
	s.ctxMenu.x, s.ctxMenu.y = x, y
	s.ctxMenu.target = target
	s.ctxMenu.build = build
	s.ctxMenu.rev.Touch()
	s.ctxMenu.open.Set(true)
}

func (s *State) openContextMenuAtEdge(ref *ui.Ref, rtl bool, label string, build func(*components.Menu)) {
	var x, y float32
	if ref != nil {
		if b, ok := ref.Bounds(); ok {
			if rtl {
				x = float32(b.X + b.W)
			} else {
				x = float32(b.X)
			}
			y = float32(b.Y + b.H)
		}
	}
	s.openContextMenu(label, x, y, ref, build)
}

type ctxMenuSlot struct {
	s      *State
	ref    ui.Ref
	rtl    bool
	label  string
	build  func(*components.Menu)
	onDown func(*ui.InputEvent)
	onKey  func(*ui.InputEvent)
}

func (sl *ctxMenuSlot) init(s *State) {
	sl.s = s
	if sl.onDown == nil {
		sl.onDown = func(ev *ui.InputEvent) {
			secondary := ev.Button == input.ButtonSecondary ||
				(runtime.GOOS == "darwin" && ev.Button == input.ButtonPrimary && ev.Mods&input.ModCtrl != 0)
			if secondary {
				sl.s.openContextMenu(sl.label, ev.WindowX, ev.WindowY, &sl.ref, sl.build)
				ev.PreventDefault()
				ev.StopPropagation()
			}
		}
		sl.onKey = func(ev *ui.InputEvent) {
			if ev.Key == input.KeyContextMenu || (ev.Key == input.KeyF10 && ev.Mods&input.ModShift != 0) {
				sl.s.openContextMenuAtEdge(&sl.ref, sl.rtl, sl.label, sl.build)
				ev.StopPropagation()
			}
		}
	}
}

// bindContextMenu attaches secondary-click (plus macOS Ctrl+click) and
// KeyContextMenu/Shift+F10 handling to node, opening the shell's single
// hoisted PopupContextMenu without per-row scopes or per-rebuild handler allocs.
func (s *State) bindContextMenu(c *ui.Ctx, node ui.Node, label string, build func(*components.Menu)) ui.Node {
	if s == nil || node.Key() == 0 || build == nil {
		return node
	}
	var sl *ctxMenuSlot
	ui.Key(c, uint64(node.Key())^0x6a09e667f3bcc908, func() {
		sl = ui.Use[ctxMenuSlot](c)
	})
	sl.init(s)
	sl.rtl = c != nil && c.EffectiveDir() == ui.DirRTL
	sl.label = label
	sl.build = build
	return node.Ref(&sl.ref).
		OnPointerDown(sl.onDown).
		OnKeyDown(sl.onKey)
}

func (s *State) viewContextMenu(c *ui.Ctx, semantic theme.Theme) {
	ui.Key(c, "shell-ctx-menu", func() {
		ui.Scope(c, func(c *ui.Ctx) {
			_ = s.ctxMenu.rev.Get(c)
			if !s.ctxMenu.open.Get(c) && !s.ctxMenu.mounted {
				return
			}
			components.PopupContextMenu(c, semantic, &s.ctxMenu.open, s.ctxMenu.label, s.ctxMenu.x, s.ctxMenu.y, s.ctxMenu.target, s.ctxMenu.build)
		})
	})
}
