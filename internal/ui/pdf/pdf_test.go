package pdf

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/ekesti/etch/gfx/geom"
	"github.com/ekesti/etch/gfx/svg"
	"github.com/ekesti/etch/gfx/text"
	"github.com/ekesti/etch/ui"
)

func recordLines(n int, width float32) *Drawing {
	sys := text.New()
	rec := NewRecorder()
	y := float32(8)
	white := ui.RGBA(1, 1, 1, 1)
	black := ui.RGBA(0, 0, 0, 1)
	rec.FillRect(geom.RectF{X: 0, Y: 0, W: float64(width), H: float64(n*24 + 16)}, white)
	for i := range n {
		lay := sys.Layout(text.Params{
			Text:  strings.Repeat("Tide and moon ", 1+i%3),
			Style: text.Style{Size: 16},
			Width: width - 16,
		})
		rec.DrawText(8, y, lay, black)
		y += max(lay.Height, 20)
	}
	return &Drawing{Width: width, Height: y + 8, Recorder: rec, TextSystem: sys}
}

// A drawing writes as a PDF whose text is glyphs that spell it.
func TestADrawingWritesAsAPDFOfItsText(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if _, err := Write(&out, recordLines(3, 400), Options{Title: "Tide"}); err != nil {
		t.Fatal(err)
	}
	pdf := out.String()
	for _, want := range []string{"%PDF-1.7", "/Subtype /Type3", "/ToUnicode", "/Count 1", "%%EOF"} {
		if !strings.Contains(pdf, want) {
			t.Fatalf("no %q in the PDF", want)
		}
	}
	if dir := os.Getenv("INCIPIT_PDF_OUT"); dir != "" {
		os.WriteFile(dir+"/short.pdf", out.Bytes(), 0o644)
	}
}

// A long drawing goes on as many pages as it needs, each cut between
// lines.
func TestALongDrawingIsCutBetweenLines(t *testing.T) {
	t.Parallel()
	d := recordLines(120, 400)
	cuts := cutsOf(d, 300)
	if len(cuts) < 5 {
		t.Fatalf("%d pages", len(cuts))
	}
	for _, op := range d.Recorder.Ops() {
		if op.Kind != OpText {
			continue
		}
		b, _ := bounds(op)
		for _, c := range cuts[:len(cuts)-1] {
			if b.Y < c.body.bottom && b.Y+b.H > c.body.bottom {
				t.Fatalf("a line at %v is cut at %v", b, c.body.bottom)
			}
		}
	}
	var out bytes.Buffer
	scale := (A4.Width - 2*A4.Margin) / d.Width
	if pages, err := Write(&out, d, Options{}); err != nil || pages != len(cutsOf(d, (A4.Height-2*A4.Margin)/scale)) {
		t.Fatalf("%d pages: %v", pages, err)
	}
	if dir := os.Getenv("INCIPIT_PDF_OUT"); dir != "" {
		os.WriteFile(dir+"/long.pdf", out.Bytes(), 0o644)
	}
}

func TestLayoutImageAndOutline(t *testing.T) {
	t.Parallel()
	d := recordLines(6, 400)
	l, err := Lay(d, Options{
		Page:   A4,
		Title:  "Preview",
		Ground: ui.RGBA(0.95, 0.94, 0.92, 1),
		Flow: &Flow{
			Marks: []Mark{{Title: "Chapter 1", Level: 1, Y: 8}},
			End:   d.Height,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.Pages() < 1 {
		t.Fatalf("pages = %d, want >= 1", l.Pages())
	}
	img := l.Image(0, 320)
	if img == nil || img.Bounds().Dx() != 320 || img.Bounds().Dy() <= 0 {
		t.Fatalf("unexpected image bounds: %+v", img)
	}
	var out bytes.Buffer
	if err := l.Write(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "/Outlines") {
		t.Fatal("expected /Outlines in PDF with flow marks")
	}
}

func TestLayoutImageConcurrentRaceFree(t *testing.T) {
	t.Parallel()
	d := recordLines(60, 400)
	l, err := Lay(d, Options{Page: A4, Title: "Concurrent"})
	if err != nil {
		t.Fatal(err)
	}
	pages := l.Pages()
	if pages < 2 {
		t.Fatalf("pages = %d, want >= 2", pages)
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for p := range pages {
				img := l.Image((p+g)%pages, 240)
				if img == nil || img.Bounds().Dx() != 240 || img.Bounds().Dy() <= 0 {
					t.Errorf("page %d bad image bounds: %+v", p, img)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestSVGClipPathTransformedAcrossPages(t *testing.T) {
	t.Parallel()
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" width="20" height="20">
		<defs>
			<clipPath id="half"><rect x="0" y="0" width="10" height="20"/></clipPath>
		</defs>
		<g clip-path="url(#half)">
			<rect x="0" y="0" width="20" height="20" fill="#ff0000"/>
		</g>
	</svg>`)
	doc, err := svg.Parse(raw)
	if err != nil {
		t.Fatalf("svg.Parse: %v", err)
	}

	const width = float32(400)
	// Place SVG well onto page 2 (Y = 800, size 100x100).
	rec := NewRecorder()
	rec.FillRect(geom.RectF{X: 0, Y: 0, W: float64(width), H: 20}, ui.RGBA(0, 0, 0, 1))
	rec.DrawSVG(doc, geom.RectF{X: 50, Y: 800, W: 100, H: 100})

	// Verify Recorder transformed clip rect into drawing DIP space (50, 800, 50, 100).
	foundClip := false
	for _, op := range rec.Ops() {
		if op.Kind == OpFillPath && op.State.Clip.HasClip {
			foundClip = true
			cr := op.State.Clip.Rect
			if cr.X != 50 || cr.Y != 800 || cr.W != 50 || cr.H != 100 {
				t.Fatalf("transformed SVG clip rect = %+v, want {X:50 Y:800 W:50 H:100}", cr)
			}
		}
	}
	if !foundClip {
		t.Fatal("expected OpFillPath with active transformed Clip")
	}

	d := &Drawing{Width: width, Height: 950, Recorder: rec}
	l, err := Lay(d, Options{
		Page: Page{Width: 400, Height: 500, Margin: 20},
		Flow: &Flow{End: 950},
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.Pages() < 2 {
		t.Fatalf("pages = %d, want >= 2", l.Pages())
	}

	// Render the page containing Y=800..900 and verify left half is red and right half is clipped (white).
	pageIdx := -1
	for i := range l.Pages() {
		for _, p := range l.parts(i) {
			if p.top <= 850 && p.bottom >= 850 {
				pageIdx = i
				break
			}
		}
	}
	if pageIdx < 0 {
		t.Fatal("could not locate page covering Y=850")
	}
	img := l.Image(pageIdx, 400)
	// Map drawing coords (75, 850) [inside left clip] and (125, 850) [clipped out right half] to pixels.
	parts := l.parts(pageIdx)
	p := parts[0]
	k := float32(400) / l.Paper().Width
	toPx := func(dx, dy float32) (int, int) {
		s := p.scale * k
		return int(s*dx + p.x*k), int(s*(dy-p.top) + p.y*k)
	}
	lx, ly := toPx(75, 850)
	rx, ry := toPx(125, 850)
	leftC := img.RGBAAt(lx, ly)
	rightC := img.RGBAAt(rx, ry)
	if leftC.R < 200 || leftC.G > 40 || leftC.B > 40 {
		t.Fatalf("left half inside SVG clipPath at (%d,%d) = %+v, want red", lx, ly, leftC)
	}
	if rightC.R < 240 || rightC.G < 240 || rightC.B < 240 {
		t.Fatalf("right half outside SVG clipPath at (%d,%d) = %+v, want clipped white", rx, ry, rightC)
	}
}
