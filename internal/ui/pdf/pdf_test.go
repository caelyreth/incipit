package pdf

import (
	"bytes"
	"compress/zlib"
	"image"
	"image/color"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func lines(n int) func(c *ui.Context) {
	return func(c *ui.Context) {
		ui.Column(c).Fill().Background(ui.Color{R: 255, G: 255, B: 255, A: 255}).Padding(8, 8, 8, 8).Children(func() {
			for i := range n {
				ui.Text(c, strings.Repeat("Tide and moon ", 1+i%3))
			}
		})
	}
}

// A drawing writes as a PDF whose text is glyphs that spell it.
func TestADrawingWritesAsAPDFOfItsText(t *testing.T) {
	var out bytes.Buffer
	if _, err := Write(&out, ui.Record(lines(3), 400, 200), Options{Title: "Tide"}); err != nil {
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
	d := ui.Record(lines(120), 400, 120*24)
	cuts := cutsOf(d, 300)
	if len(cuts) < 5 {
		t.Fatalf("%d pages", len(cuts))
	}
	for _, it := range d.Items {
		if it.Kind != ui.DrawGlyphs {
			continue
		}
		b, _ := bounds(it)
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

// A flow's pages end where it costs least: not after a heading, though
// more would fit, nor further up than that takes.
func TestAFlowIsCutWhereItReadsWell(t *testing.T) {
	f := &Flow{End: 190, Breaks: []Break{{End: 40, Start: 45}, {End: 80, Start: 85}, {End: 95, Start: 98, Cost: Keep}, {End: 130, Start: 130, Cost: 3}}}
	cuts := f.cuts(100)
	if len(cuts) != 3 || cuts[0].body != (span{0, 80}) || cuts[1].body != (span{85, 130}) || cuts[2].body != (span{130, 190}) {
		t.Fatalf("cuts = %+v", cuts)
	}
	// Nothing may be cut: the pages are full.
	if cuts := (&Flow{End: 250}).cuts(100); len(cuts) != 3 || cuts[0].body != (span{0, 100}) {
		t.Fatalf("cuts = %+v", cuts)
	}
}

// What is cut is closed at a page's end and headed on the next, within the
// page's height.
func TestWhatIsCutIsHeadedAndClosedAgain(t *testing.T) {
	f := &Flow{End: 300, Heads: []Again{{Top: 0, Bottom: 10, From: 10, To: 300}}, Tails: []Again{{Top: 295, Bottom: 300, From: 10, To: 300}}}
	for y := float32(10); y < 300; y += 10 {
		f.Breaks = append(f.Breaks, Break{End: y, Start: y, Cost: 1})
	}
	cuts := f.cuts(100)
	next := float32(0)
	for i, c := range cuts {
		if c.body.top != next || c.head.tall()+c.body.tall()+c.tail.tall() > 100 {
			t.Fatalf("page %d is %+v", i, c)
		}
		if (c.head.tall() > 0) != (i > 0) || (c.tail.tall() > 0) != (i < len(cuts)-1) {
			t.Fatalf("page %d is %+v", i, c)
		}
		next = c.body.bottom
	}
	if next != 300 {
		t.Fatalf("the pages end at %v", next)
	}
}

// Pages of a color of their own are it to their edges, as written and as
// drawn.
func TestPagesAreTheirGround(t *testing.T) {
	ground := ui.Color{R: 51, G: 0, B: 102, A: 255}
	d := ui.Record(func(c *ui.Context) { c.Root().Background(ui.Transparent) }, 100, 100)
	l, err := Lay(d, Options{Page: A4, Ground: ground})
	if err != nil {
		t.Fatal(err)
	}
	img := l.Image(0, 60)
	for _, at := range []image.Point{{}, {X: 30, Y: 40}, {X: 59, Y: img.Bounds().Dy() - 1}} {
		if got := img.RGBAAt(at.X, at.Y); got != (color.RGBA{R: 51, B: 102, A: 255}) {
			t.Errorf("%v is %v", at, got)
		}
	}
	var out bytes.Buffer
	if err := l.Write(&out); err != nil {
		t.Fatal(err)
	}
	written := false
	for _, part := range bytes.Split(out.Bytes(), []byte("stream\n"))[1:] {
		if r, err := zlib.NewReader(bytes.NewReader(part)); err == nil {
			content, _ := io.ReadAll(r)
			written = written || bytes.Contains(content, []byte("0.2 0 0.4 rg"))
		}
	}
	if !written {
		t.Error("the ground is not written")
	}
}

// A page is drawn as it is written: white paper, ink where its text stands,
// within its margins.
func TestAPageIsDrawnAsItPrints(t *testing.T) {
	l, err := Lay(ui.Record(lines(120), 400, 120*24), Options{Page: A4, Foot: func(pages int) *ui.Drawing {
		return ui.Record(lines(pages), 400, pages*24)
	}})
	if err != nil {
		t.Fatal(err)
	}
	img := l.Image(1, 600)
	if b := img.Bounds(); b.Dx() != 600 || b.Dy() != 849 {
		t.Fatalf("drawn %v", b)
	}
	margin := int(A4.Margin*600/A4.Width) - 1
	ink := 0
	for y := range img.Rect.Dy() {
		for x := range img.Rect.Dx() {
			if img.RGBAAt(x, y).R > 128 {
				continue
			}
			ink++
			if x < margin || x > 600-margin || y < margin {
				t.Fatalf("ink in the margin, at %d, %d", x, y)
			}
		}
	}
	if ink < 500 {
		t.Fatalf("%d pixels of ink", ink)
	}
}

// Headings are a reader's outline, each under the one it is in.
func TestHeadingsAreBookmarks(t *testing.T) {
	var out bytes.Buffer
	flow := &Flow{End: 200, Marks: []Mark{{"A", 1, 0}, {"B", 2, 50}, {"C", 1, 100}}}
	if _, err := Write(&out, ui.Record(lines(3), 400, 200), Options{Title: "Tide", Flow: flow}); err != nil {
		t.Fatal(err)
	}
	pdf := out.String()
	for _, want := range []string{"/Type /Outlines", "/Count 3", "<FEFF0042>", "/XYZ null"} {
		if !strings.Contains(pdf, want) {
			t.Errorf("no %q in the PDF", want)
		}
	}
}

// A glyph with no outline, as an emoji, is drawn as its picture.
func TestAColorGlyphIsAPicture(t *testing.T) {
	d := ui.Record(func(c *ui.Context) { ui.Text(c, "🌊") }, 100, 40)
	l, err := Lay(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	outlined := false
	for _, it := range d.Items {
		for _, g := range it.Glyphs {
			outlined = outlined || d.Outline(g.Font, g.ID) != nil
		}
	}
	if outlined {
		t.Skip("the system's emoji are outlines")
	}
	if len(l.pictures) == 0 {
		t.Skip("the system has no emoji")
	}
	colored := false
	img := l.Image(0, 600)
	for i := 0; i < len(img.Pix); i += 4 {
		colored = colored || img.Pix[i] != img.Pix[i+2]
	}
	if !colored {
		t.Fatal("the emoji is not drawn")
	}
}

func TestFlowHardCutInsideGapDoesNotInvertSpan(t *testing.T) {
	// On page 1 (room=100), the break at End=95 needs a 10pt tail (used=105 > 100.5),
	// forcing a hard cut at top=100 that lands inside [End=95, Start=115].
	// Page 2 must skip that break rather than emitting an inverted body span.
	f := &Flow{
		End: 240,
		Tails: []Again{
			{Top: 0, Bottom: 10, From: 0, To: 240},
		},
		Breaks: []Break{
			{End: 95, Start: 115, Cost: 0},
			{End: 180, Start: 185, Cost: 0},
		},
	}
	cuts := f.cuts(100)
	for i, c := range cuts {
		if c.body.bottom <= c.body.top {
			t.Fatalf("page %d has inverted/empty body span: %+v (all cuts: %+v)", i, c, cuts)
		}
	}
	if last := cuts[len(cuts)-1]; last.body.bottom != f.End {
		t.Fatalf("last page ends at %v, want %v (cuts: %+v)", last.body.bottom, f.End, cuts)
	}
}

func TestPartShownExcludesBoundaryTouchingItems(t *testing.T) {
	d := &ui.Drawing{
		Width:  200,
		Height: 40,
		Items: []ui.DrawItem{
			{Kind: ui.DrawFill, Rect: ui.Rect{X: 0, Y: 0, W: 100, H: 10}, Color: ui.Color{A: 255}},
			{Kind: ui.DrawFill, Rect: ui.Rect{X: 0, Y: 12, W: 100, H: 6}, Color: ui.Color{A: 255}},
			{Kind: ui.DrawFill, Rect: ui.Rect{X: 0, Y: 20, W: 100, H: 10}, Color: ui.Color{A: 255}},
		},
	}
	got := (part{drawing: d, span: span{top: 10, bottom: 20}}).shown()
	if len(got) != 1 || got[0].Rect.Y != 12 {
		t.Fatalf("shown = %+v, want only the overlapping item at Y=12", got)
	}
}

func TestWhiteGlyphDiffFoundAgainstBlack(t *testing.T) {
	white := image.NewRGBA(image.Rect(0, 0, 16, 16))
	black := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			white.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			black.SetRGBA(x, y, color.RGBA{R: 0, G: 0, B: 0, A: 255})
		}
	}
	// A pure-white glyph at [4, 12) is invisible against white, visible against black.
	for y := 4; y < 12; y++ {
		for x := 4; x < 12; x++ {
			black.SetRGBA(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	if !differ(white).Empty() {
		t.Fatalf("expected differ(white) to be empty for pure-white glyph")
	}
	seen := differ(white).Union(differ(black))
	if want := image.Rect(4, 4, 12, 12); seen != want {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
}
