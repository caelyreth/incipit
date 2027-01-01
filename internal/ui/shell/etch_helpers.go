package shell

import (
	"runtime"
	"time"

	"ekesti.dev/etch/gfx/geom"
	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui"
	"github.com/caelyreth/incipit/internal/ui/components"
)

func shellTextSystem(c *ui.Ctx) *text.System {
	if c != nil && c.TextSystem() != nil {
		return c.TextSystem()
	}
	return text.Shared()
}

var wallClockEpoch = time.Now()

func frameNow(c *ui.Ctx) time.Time {
	if c == nil {
		return wallClockEpoch
	}
	return wallClockEpoch.Add(c.Now())
}

// syncClock aligns the shell's view-relative clock epoch to now (from
// s.Colors.FrameNow(c)) so build and event callbacks share the exact same
// per-View timeline across window reopens and deterministic TestView stepping.
func (s *State) syncClock(c *ui.Ctx, now time.Time) {
	if s == nil || c == nil {
		return
	}
	s.clockEpoch = now.Add(-c.Now())
}

// frameNow returns the current frame timestamp for c in the shell's active
// view clock domain without invoking UI hooks, so it is safe in both build
// code and event callbacks.
func (s *State) frameNow(c *ui.Ctx) time.Time {
	if s != nil && !s.clockEpoch.IsZero() {
		if c == nil {
			return s.clockEpoch
		}
		return s.clockEpoch.Add(c.Now())
	}
	return frameNow(c)
}

// measureText lays out txt at maxW (<=0 disables wrapping) and returns its DIP size.
func measureText(c *ui.Ctx, maxW float32, txt string, style text.Style) (w, h float32) {
	if txt == "" {
		return 0, 0
	}
	sys := shellTextSystem(c)
	l := sys.Layout(text.Params{
		Text:   txt,
		Style:  style,
		Width:  maxW,
		NoWrap: maxW <= 0,
	})
	if l == nil {
		return 0, 0
	}
	return l.Width, l.Height
}

// primaryMod returns the platform primary shortcut modifier (Super on macOS, Ctrl elsewhere).
func primaryMod() input.Modifiers {
	if runtime.GOOS == "darwin" {
		return input.ModSuper
	}
	return input.ModCtrl
}

const shortcutModMask = input.ModCtrl | input.ModAlt | input.ModShift | input.ModSuper

func matchesShortcut(ev *ui.InputEvent, mods input.Modifiers, key input.Key) bool {
	return ev != nil && ev.Key == key && (ev.Mods&shortcutModMask) == mods
}

func handleKey(h ui.Node, name string) uint64 {
	hash := uint64(h.Key()) ^ 0xcbf29ce484222325
	for i := 0; i < len(name); i++ {
		hash ^= uint64(name[i])
		hash *= 0x100000001b3
	}
	return hash
}

func springHandle(c *ui.Ctx, h ui.Node, name string, target float32, d time.Duration, animate bool) ui.Channel {
	if c == nil {
		return ui.ConstChannel(target)
	}
	return components.SpringChannel(c, handleKey(h, name), target, d, animate)
}

func springHandleSpec(c *ui.Ctx, h ui.Node, name string, target float32, spec ui.SpringSpec, animate bool) ui.Channel {
	if c == nil {
		return ui.ConstChannel(target)
	}
	return components.SpringChannelSpec(c, handleKey(h, name), target, spec, animate)
}

func springHandleFrom(c *ui.Ctx, h ui.Node, name string, initial, target float32, d time.Duration, animate bool) ui.Channel {
	if c == nil {
		return ui.ConstChannel(target)
	}
	return components.SpringChannelFrom(c, handleKey(h, name), initial, target, d, animate)
}

func hoverHandle(c *ui.Ctx, h ui.Node, hovered, animate bool) ui.Channel {
	target := float32(0)
	if hovered {
		target = 1
	}
	if !animate || c == nil {
		return ui.ConstChannel(target)
	}
	d := components.HoverOut
	if hovered {
		d = components.HoverIn
	}
	return springHandle(c, h, "hover", target, d, true)
}

func viewportSize(c *ui.Ctx) (w, h float32) {
	if c == nil {
		return 0, 0
	}
	vp := c.Viewport()
	return float32(vp.W), float32(vp.H)
}

func pointInRect(px, py float32, r geom.RectF) bool {
	return float64(px) >= r.X && float64(px) <= r.X+r.W && float64(py) >= r.Y && float64(py) <= r.Y+r.H
}

func rectFromStage(r stageRect) geom.RectF {
	return geom.RectF{X: float64(r.X), Y: float64(r.Y), W: float64(r.W), H: float64(r.H)}
}

func boolFloat(b bool) float32 {
	if b {
		return 1
	}
	return 0
}
