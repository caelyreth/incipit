package pdf

import (
	"image"
	"image/color"
	"image/draw"
	"math"

	"github.com/egoist/mygo/ui"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
	"golang.org/x/image/vector"
)

// Image draws page i as it prints, width pixels wide, on its ground. It
// reads the layout alone: pages may be drawn at once, on any goroutine.
func (l *Layout) Image(i, width int) *image.RGBA {
	paper := l.options.Page
	k := float32(width) / paper.Width
	height := max(int(math.Round(float64(paper.Height*k))), 1)
	c := &canvas{img: image.NewRGBA(image.Rect(0, 0, width, height)), layout: l}
	draw.Draw(c.img, c.img.Bounds(), image.White, image.Point{}, draw.Src)
	if g := l.options.Ground; g.A > 0 {
		draw.Draw(c.img, c.img.Bounds(), image.NewUniform(color.NRGBA{R: g.R, G: g.G, B: g.B, A: g.A}), image.Point{}, draw.Over)
	}
	if i < 0 || i >= len(l.cuts) {
		return c.img
	}
	for _, p := range l.parts(i) {
		s := p.scale * k
		at := affine{s, 0, 0, s, p.x * k, p.y*k - s*p.top}
		c.clips = []clip{{rect: c.img.Bounds()}}
		c.pushClip(at, ui.Rect{Y: p.top, W: p.drawing.Width, H: p.bottom - p.top}, [4]float32{})
		for _, it := range p.shown() {
			c.item(at, it)
		}
	}
	return c.img
}

// affine maps x, y to a x + c y + x, b x + d y + y, as DrawTransform.
type affine struct{ a, b, c, d, x, y float32 }

func (m affine) at(x, y float32) (float32, float32) {
	return m.a*x + m.c*y + m.x, m.b*x + m.d*y + m.y
}

// under is m after t.
func (m affine) under(t ui.DrawTransform) affine {
	if !t.Set {
		return m
	}
	x, y := m.at(t.X, t.Y)
	return affine{m.a*t.A + m.c*t.B, m.b*t.A + m.d*t.B, m.a*t.C + m.c*t.D, m.b*t.C + m.d*t.D, x, y}
}

// clip is what may be drawn on: a rectangle of pixels and, where its edge
// is not the rectangle's, how far each is within it.
type clip struct {
	rect image.Rectangle
	mask *image.Alpha
}

// canvas draws items on a page's picture, shapes as coverage by their
// nonzero winding.
type canvas struct {
	img    *image.RGBA
	layout *Layout
	clips  []clip
	z      vector.Rasterizer
	shape  shape
}

func (c *canvas) item(page affine, it ui.DrawItem) {
	if it.Kind == ui.DrawPopClip {
		if len(c.clips) > 1 {
			c.clips = c.clips[:len(c.clips)-1]
		}
		return
	}
	m := page.under(it.Transform)
	switch it.Kind {
	case ui.DrawPushClip:
		c.pushClip(m, it.Rect, it.Radii)
	case ui.DrawFill:
		if it.Color.A > 0 {
			c.shape.reset(m)
			c.shape.roundRect(it.Rect, it.Radii, false)
			c.fill(it.Color)
		}
		if w := it.Border; it.BorderColor.A > 0 && w != [4]float32{} {
			c.shape.reset(m)
			c.shape.roundRect(it.Rect, it.Radii, false)
			if inner, radii := within(it); inner.W > 0 && inner.H > 0 {
				c.shape.roundRect(inner, radii, true)
			}
			c.fill(it.BorderColor)
		}
	case ui.DrawPath:
		if it.Color.A == 0 {
			return
		}
		c.shape.reset(m)
		if it.Width > 0 {
			c.shape.stroke(it.Path, it.Width)
		} else {
			c.shape.path(it.Path)
		}
		c.fill(it.Color)
	case ui.DrawGlyphs:
		for _, g := range it.Glyphs {
			if pic, ok := c.layout.pictures[glyphKey{g.Font, g.ID}]; ok {
				c.image(m, pic.item(g))
				continue
			}
			if p := c.layout.outline(g.Font, g.ID); p != nil && g.Color.A > 0 {
				c.shape.reset(m.under(ui.DrawTransform{A: 1, D: 1, X: g.X, Y: g.Y, Set: true}))
				c.shape.path(p)
				c.fill(g.Color)
			}
		}
	case ui.DrawImage:
		c.image(m, it)
	}
}

// pushClip clips what follows to r, its corners rounded by radii.
func (c *canvas) pushClip(m affine, r ui.Rect, radii [4]float32) {
	in := c.clips[len(c.clips)-1]
	c.shape.reset(m)
	c.shape.roundRect(r, radii, false)
	out := clip{rect: c.shape.bounds().Intersect(in.rect), mask: in.mask}
	if radii != [4]float32{} && !out.rect.Empty() {
		out.mask = image.NewAlpha(out.rect)
		c.trace(out.rect)
		c.z.Draw(out.mask, out.rect, image.Opaque, image.Point{})
		if in.mask != nil {
			multiply(out.mask, in.mask)
		}
	}
	c.clips = append(c.clips, out)
}

// multiply scales mask by what of it by leaves.
func multiply(mask, by *image.Alpha) {
	r := mask.Rect
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := mask.PixOffset(x, y)
			mask.Pix[i] = uint8(int(mask.Pix[i]) * int(by.AlphaAt(x, y).A) / 255)
		}
	}
}

// trace sets the rasterizer to the shape, in the pixels r.
func (c *canvas) trace(r image.Rectangle) {
	c.z.Reset(r.Dx(), r.Dy())
	dx, dy := float32(r.Min.X), float32(r.Min.Y)
	for _, o := range c.shape.ops {
		p := o.pts
		switch o.op {
		case ui.PathMoveTo:
			c.z.MoveTo(p[0][0]-dx, p[0][1]-dy)
		case ui.PathLineTo:
			c.z.LineTo(p[0][0]-dx, p[0][1]-dy)
		case ui.PathQuadTo:
			c.z.QuadTo(p[0][0]-dx, p[0][1]-dy, p[1][0]-dx, p[1][1]-dy)
		case ui.PathCubeTo:
			c.z.CubeTo(p[0][0]-dx, p[0][1]-dy, p[1][0]-dx, p[1][1]-dy, p[2][0]-dx, p[2][1]-dy)
		case ui.PathClose:
			c.z.ClosePath()
		}
	}
}

// fill fills the shape with col, within the clip.
func (c *canvas) fill(col ui.Color) {
	in := c.clips[len(c.clips)-1]
	r := c.shape.bounds().Intersect(in.rect)
	if r.Empty() {
		return
	}
	src := image.NewUniform(color.NRGBA{R: col.R, G: col.G, B: col.B, A: col.A})
	c.trace(r)
	if in.mask == nil {
		c.z.Draw(c.img, r, src, image.Point{})
		return
	}
	mask := image.NewAlpha(r)
	c.z.Draw(mask, r, image.Opaque, image.Point{})
	multiply(mask, in.mask)
	draw.DrawMask(c.img, r, src, image.Point{}, mask, r.Min, draw.Over)
}

// image draws a picture's pixels, smoothed to the size they show at.
func (c *canvas) image(m affine, it ui.DrawItem) {
	in := c.clips[len(c.clips)-1]
	src := it.Src
	if src.W == 0 || src.H == 0 {
		src = ui.Rect{W: float32(it.Image.W), H: float32(it.Image.H)}
	}
	c.shape.reset(m)
	c.shape.roundRect(it.Rect, [4]float32{}, false)
	r := c.shape.bounds().Intersect(in.rect)
	if r.Empty() || src.W <= 0 || src.H <= 0 {
		return
	}
	pix := &image.RGBA{Pix: it.Image.Pix, Stride: 4 * it.Image.W, Rect: image.Rect(0, 0, it.Image.W, it.Image.H)}
	part := image.Rect(int(src.X), int(src.Y), int(math.Ceil(float64(src.X+src.W))), int(math.Ceil(float64(src.Y+src.H)))).Intersect(pix.Rect)
	// The picture's pixels to the page's.
	sx, sy := it.Rect.W/src.W, it.Rect.H/src.H
	to := m.under(ui.DrawTransform{A: sx, D: sy, X: it.Rect.X - src.X*sx, Y: it.Rect.Y - src.Y*sy, Set: true})
	layer := image.NewRGBA(r)
	xdraw.CatmullRom.Transform(layer, f64.Aff3{float64(to.a), float64(to.c), float64(to.x), float64(to.b), float64(to.d), float64(to.y)},
		pix, part, xdraw.Src, nil)
	mask := image.NewAlpha(r)
	draw.Draw(mask, r, image.NewUniform(color.Alpha{A: it.Color.A}), image.Point{}, draw.Src)
	if in.mask != nil {
		multiply(mask, in.mask)
	}
	draw.DrawMask(c.img, r, layer, r.Min, mask, r.Min, draw.Over)
}

// shape is an outline in the page's pixels.
type shape struct {
	m                      affine
	ops                    []shapeOp
	minX, minY, maxX, maxY float32
}

type shapeOp struct {
	op  ui.PathOp
	pts [3][2]float32
}

func (s *shape) reset(m affine) {
	inf := float32(math.Inf(1))
	s.m, s.ops, s.minX, s.minY, s.maxX, s.maxY = m, s.ops[:0], inf, inf, -inf, -inf
}

// bounds are the pixels the shape touches.
func (s *shape) bounds() image.Rectangle {
	if s.minX > s.maxX {
		return image.Rectangle{}
	}
	const far = 1 << 20
	in := func(v float32) float64 { return float64(max(min(v, far), -far)) }
	return image.Rect(int(math.Floor(in(s.minX))), int(math.Floor(in(s.minY))), int(math.Ceil(in(s.maxX))), int(math.Ceil(in(s.maxY))))
}

func (s *shape) add(op ui.PathOp, pts ...[2]float32) {
	o := shapeOp{op: op}
	for i, p := range pts {
		x, y := s.m.at(p[0], p[1])
		o.pts[i] = [2]float32{x, y}
		s.minX, s.minY, s.maxX, s.maxY = min(s.minX, x), min(s.minY, y), max(s.maxX, x), max(s.maxY, y)
	}
	s.ops = append(s.ops, o)
}

func (s *shape) path(p *ui.Path) {
	open := false
	p.Each(func(op ui.PathOp, pts [][2]float32) {
		if op == ui.PathMoveTo && open {
			s.add(ui.PathClose) // a fill closes what its path leaves open
		}
		s.add(op, pts...)
		open = op != ui.PathClose
	})
	if open {
		s.add(ui.PathClose)
	}
}

// roundRect adds r, its corners rounded by radii, wound the other way
// round where it is a hole.
func (s *shape) roundRect(r ui.Rect, radii [4]float32, hole bool) {
	for i := range radii {
		radii[i] = min(abs(radii[i]), r.W/2, r.H/2)
	}
	const k = 1 - 0.5523
	x0, y0, x1, y1 := r.X, r.Y, r.X+r.W, r.Y+r.H
	tl, tr, br, bl := radii[0], radii[1], radii[2], radii[3]
	// The corners clockwise, each where its curve starts, is pulled to and
	// ends.
	corners := [4][4][2]float32{
		{{x0, y0 + tl}, {x0, y0 + tl*k}, {x0 + tl*k, y0}, {x0 + tl, y0}},
		{{x1 - tr, y0}, {x1 - tr*k, y0}, {x1, y0 + tr*k}, {x1, y0 + tr}},
		{{x1, y1 - br}, {x1, y1 - br*k}, {x1 - br*k, y1}, {x1 - br, y1}},
		{{x0 + bl, y1}, {x0 + bl*k, y1}, {x0, y1 - bl*k}, {x0, y1 - bl}},
	}
	for i := range 4 {
		c := corners[i]
		if hole {
			c = corners[3-i]
			c[0], c[1], c[2], c[3] = c[3], c[2], c[1], c[0]
		}
		op := ui.PathLineTo
		if i == 0 {
			op = ui.PathMoveTo
		}
		s.add(op, c[0])
		if c[0] != c[3] {
			s.add(ui.PathCubeTo, c[1], c[2], c[3])
		}
	}
	s.add(ui.PathClose)
}

// stroke adds p's line, width wide, its ends and joins round: a quad along
// each of its short segments and a disc where they meet, all wound one
// way, so where they lie over one another they are one.
func (s *shape) stroke(p *ui.Path, width float32) {
	half := width / 2
	disc := func(q [2]float32) {
		s.roundRect(ui.Rect{X: q[0] - half, Y: q[1] - half, W: width, H: width}, [4]float32{half, half, half, half}, false)
	}
	var at, from [2]float32
	line := func(to [2]float32) {
		dx, dy := to[0]-at[0], to[1]-at[1]
		if n := float32(math.Hypot(float64(dx), float64(dy))); n > 1e-4 {
			nx, ny := -dy/n*half, dx/n*half
			s.add(ui.PathMoveTo, [2]float32{at[0] - nx, at[1] - ny})
			s.add(ui.PathLineTo, [2]float32{to[0] - nx, to[1] - ny})
			s.add(ui.PathLineTo, [2]float32{to[0] + nx, to[1] + ny})
			s.add(ui.PathLineTo, [2]float32{at[0] + nx, at[1] + ny})
			s.add(ui.PathClose)
		}
		disc(to)
		at = to
	}
	const pieces = 12
	p.Each(func(op ui.PathOp, pts [][2]float32) {
		a := at
		switch op {
		case ui.PathMoveTo:
			at, from = pts[0], pts[0]
			disc(at)
		case ui.PathLineTo:
			line(pts[0])
		case ui.PathQuadTo:
			for i := 1; i <= pieces; i++ {
				t := float32(i) / pieces
				u := 1 - t
				line([2]float32{u*u*a[0] + 2*u*t*pts[0][0] + t*t*pts[1][0], u*u*a[1] + 2*u*t*pts[0][1] + t*t*pts[1][1]})
			}
		case ui.PathCubeTo:
			for i := 1; i <= pieces; i++ {
				t := float32(i) / pieces
				u := 1 - t
				b0, b1, b2, b3 := u*u*u, 3*u*u*t, 3*u*t*t, t*t*t
				line([2]float32{b0*a[0] + b1*pts[0][0] + b2*pts[1][0] + b3*pts[2][0], b0*a[1] + b1*pts[0][1] + b2*pts[1][1] + b3*pts[2][1]})
			}
		case ui.PathClose:
			line(from)
		}
	})
}
