package components

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"github.com/ekesti/etch"
	"github.com/ekesti/etch/gfx/geom"
	"github.com/ekesti/etch/gfx/svg"
	sysmenu "github.com/ekesti/etch/sys/menu"
	"github.com/ekesti/etch/ui"
	"golang.org/x/image/vector"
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
	sysIc, err := menuIconFromSVG(doc, tint, !ic.HasInk)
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

func menuIconFromSVG(doc *svg.Doc, tint ui.Color, template bool) (*sysmenu.MenuIcon, error) {
	if doc == nil {
		return nil, nil
	}
	const px = 32
	opts := svg.DrawOptions{CurrentColor: tint.Premul(), Fit: svg.FitContain, AlignX: 0.5, AlignY: 0.5, HasAlign: true}
	if template {
		black := [4]float32{0, 0, 0, 1}
		opts.CurrentColor, opts.OverrideColor, opts.HasOverride = black, black, true
	}
	dst := image.NewNRGBA(image.Rect(0, 0, px, px))
	xf := geom.Identity()
	var xfStack []geom.Transform2D
	opAlpha := float32(1)
	var opStack []float32
	rast := vector.NewRasterizer(px, px)
	doc.Emit(geom.RectF{W: px, H: px}, opts, func(op *svg.Op) {
		switch op.Kind {
		case svg.OpPushTransform:
			xfStack = append(xfStack, xf)
			xf = xf.Mul(op.Transform)
		case svg.OpPopTransform:
			if n := len(xfStack); n > 0 {
				xf = xfStack[n-1]
				xfStack = xfStack[:n-1]
			}
		case svg.OpPushOpacity:
			opStack = append(opStack, opAlpha)
			opAlpha *= op.Opacity
		case svg.OpPopOpacity:
			if n := len(opStack); n > 0 {
				opAlpha = opStack[n-1]
				opStack = opStack[:n-1]
			}
		case svg.OpFillPath, svg.OpStrokePath:
			path := op.Path
			if op.Kind == svg.OpStrokePath {
				path = path.ExpandStroke(op.Stroke)
			}
			if path.Empty() {
				return
			}
			col := op.Paint.Color
			if op.Paint.Kind == svg.PaintLinearGradient || op.Paint.Kind == svg.PaintRadialGradient {
				if op.Paint.StopCount() > 0 {
					col = op.Paint.StopAt(0).Color
				}
			}
			a := max(0, min(1, col[3]*opAlpha))
			if a <= 1e-4 {
				return
			}
			inv := float32(1)
			if col[3] > 1e-4 {
				inv = 1 / col[3]
			}
			c := color.NRGBA{
				R: uint8(math.Round(float64(max(0, min(1, col[0]*inv))) * 255)),
				G: uint8(math.Round(float64(max(0, min(1, col[1]*inv))) * 255)),
				B: uint8(math.Round(float64(max(0, min(1, col[2]*inv))) * 255)),
				A: uint8(math.Round(float64(a) * 255)),
			}
			rast.Reset(px, px)
			for i := range path.Len() {
				cmd := path.At(i)
				switch cmd.Op {
				case svg.PathMove:
					x0, y0 := xf.Apply(cmd.X0, cmd.Y0)
					rast.MoveTo(x0, y0)
				case svg.PathLine:
					x0, y0 := xf.Apply(cmd.X0, cmd.Y0)
					rast.LineTo(x0, y0)
				case svg.PathQuad:
					x0, y0 := xf.Apply(cmd.X0, cmd.Y0)
					x1, y1 := xf.Apply(cmd.X1, cmd.Y1)
					rast.QuadTo(x0, y0, x1, y1)
				case svg.PathCubic:
					x0, y0 := xf.Apply(cmd.X0, cmd.Y0)
					x1, y1 := xf.Apply(cmd.X1, cmd.Y1)
					x2, y2 := xf.Apply(cmd.X2, cmd.Y2)
					rast.CubeTo(x0, y0, x1, y1, x2, y2)
				case svg.PathClose:
					rast.ClosePath()
				}
			}
			rast.Draw(dst, dst.Bounds(), image.NewUniform(c), image.Point{})
		}
	})
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return sysmenu.NewMenuIcon(buf.Bytes(), template)
}

func colorHexCSS(c ui.Color) string {
	cr, cg, cb, ca := c.RGBA()
	if ca <= 1e-6 {
		return "#00000000"
	}
	r := uint8(math.Round(float64(max(0, min(1, cr))) * 255))
	g := uint8(math.Round(float64(max(0, min(1, cg))) * 255))
	b := uint8(math.Round(float64(max(0, min(1, cb))) * 255))
	au := uint8(math.Round(float64(max(0, min(1, ca))) * 255))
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
