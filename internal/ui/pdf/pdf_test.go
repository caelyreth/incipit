package pdf

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/ekesti/etch/gfx/geom"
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
