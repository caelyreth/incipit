package components

import (
	"fmt"
	"math"
	"sync"

	"github.com/ekesti/etch"
	sysmenu "github.com/ekesti/etch/sys/menu"
	"github.com/ekesti/etch/ui"
)

type nativeIconKey struct {
	name   IconName
	hasInk bool
	ink    ui.Color
}

var nativeMenuIcons sync.Map // nativeIconKey -> *sysmenu.MenuIcon

func nativeMenuIcon(ic *MenuIcon) *sysmenu.MenuIcon {
	if ic == nil || ic.Name == "" {
		return nil
	}
	key := nativeIconKey{name: ic.Name, hasInk: ic.HasInk, ink: ic.Ink}
	if cached, ok := nativeMenuIcons.Load(key); ok {
		return cached.(*sysmenu.MenuIcon)
	}
	doc := ic.Name.SVG()
	if doc == nil {
		return nil
	}
	var tint ui.Color
	if ic.HasInk {
		tint = ic.Ink
	}
	sysIc, err := ui.NewMenuIconSVG(doc, tint, !ic.HasInk)
	if err != nil || sysIc == nil {
		return nil
	}
	actual, _ := nativeMenuIcons.LoadOrStore(key, sysIc)
	return actual.(*sysmenu.MenuIcon)
}

func showNativeMenu(c *ui.Ctx, m *Menu, rev *ui.State[uint64], x, y float64) bool {
	if c == nil || m == nil {
		return false
	}
	return c.PopupMenu(m.sysMenu(rev), x, y)
}

func colorHexCSS(c ui.Color) string {
	a := max(0, min(1, c.A))
	if a <= 1e-6 {
		return "#00000000"
	}
	inv := float32(1)
	if a < 1 {
		inv = 1 / a
	}
	r := uint8(math.Round(float64(max(0, min(1, c.R*inv))) * 255))
	g := uint8(math.Round(float64(max(0, min(1, c.G*inv))) * 255))
	b := uint8(math.Round(float64(max(0, min(1, c.B*inv))) * 255))
	au := uint8(math.Round(float64(a) * 255))
	if au == 255 {
		return fmt.Sprintf("#%02x%02x%02x", r, g, b)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", r, g, b, au)
}

func (m *Menu) sysItems(rev *ui.State[uint64]) []*sysmenu.MenuItem {
	if m == nil {
		return nil
	}
	out := make([]*sysmenu.MenuItem, 0, len(m.items))
	for _, e := range m.items {
		if e.isSep {
			out = append(out, sysmenu.Separator())
			continue
		}
		var click func(*sysmenu.MenuItem, *etch.Window)
		if e.onSelect != nil {
			fn := e.onSelect
			click = func(*sysmenu.MenuItem, *etch.Window) {
				fn()
				if rev != nil {
					rev.Set(rev.Peek() + 1)
				}
			}
		}
		it := &sysmenu.MenuItem{
			ID:          e.id,
			Label:       e.label,
			Accelerator: e.nativeAccel,
			Disabled:    e.disabled,
			Checked:     e.checked,
			Icon:        nativeMenuIcon(e.icon),
			Click:       click,
		}
		if e.hasSwatch {
			it.Swatch = colorHexCSS(e.swatch)
		}
		switch {
		case e.palette && e.submenu != nil:
			it.Type = sysmenu.MenuItemSubmenu
			it.Palette = true
			it.Submenu = e.submenu.sysItems(rev)
		case e.submenu != nil:
			it.Type = sysmenu.MenuItemSubmenu
			it.Submenu = e.submenu.sysItems(rev)
		case e.radio:
			it.Type = sysmenu.MenuItemRadio
		case e.checked:
			it.Type = sysmenu.MenuItemCheckbox
		}
		out = append(out, it)
	}
	return out
}

func (m *Menu) sysMenu(rev *ui.State[uint64]) *sysmenu.Menu {
	return sysmenu.NewMenu(m.sysItems(rev))
}
