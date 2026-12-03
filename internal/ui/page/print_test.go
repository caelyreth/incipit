package page

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/app/markdown"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/pdf"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/egoist/mygo/ui"
)

// printed is a page of what source spells, printed 700 DIPs wide, 1080 to
// a sheet, after the intents given.
func printed(t *testing.T, source string, pictures *Pictures, then ...vocab.Intent) (*ui.Drawing, *pdf.Flow) {
	t.Helper()
	prog, err := manifest.Compile(nil, true)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := profile.EmptyPage(1, 7, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(snap, prog, engine.Options{})
	e.OpenView(printView)
	slice, _ := markdown.Parse(source)
	at := time.Unix(100, 0)
	for _, in := range append([]vocab.Intent{vocab.Paste{Slice: slice, Text: source}}, then...) {
		at = at.Add(time.Second)
		if _, err := e.Do(printView, vocab.Input{Intent: in, At: at}); err != nil {
			t.Fatal(err)
		}
	}
	settings := theme.DefaultSettings()
	settings.Appearance = theme.Daybreak
	return Print(e, Inked(settings.Semantic()), settings.Prose(), pictures, 700, 1080)
}

// spelled is what a drawing's glyphs spell, each item's on a line.
func spelled(d *ui.Drawing) string {
	var b strings.Builder
	for _, it := range d.Items {
		if it.Kind != ui.DrawGlyphs {
			continue
		}
		for _, g := range it.Glyphs {
			b.WriteString(g.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// right is how far right a drawing's glyphs reach.
func right(d *ui.Drawing) float32 {
	var x float32
	for _, it := range d.Items {
		for _, g := range it.Glyphs {
			if strings.TrimSpace(g.Text) != "" {
				x = max(x, g.X+g.Advance)
			}
		}
	}
	return x
}

// A page prints as what it shows, still: its text as glyphs, every
// block in its place, and no caret.
func TestAPagePrintsWhatItShows(t *testing.T) {
	source := "# The tide\n\nPlain *emphasis* and **bold** with `code` and $x^2+y^2=z^2$ inline.\n\n- one\n  - two\n\n> a quote\n\n"
	for i := range 30 {
		source += "A paragraph that goes on long enough to wrap across the width of the page, number " + strings.Repeat("x", i%5+1) + ".\n\n"
	}
	d, flow := printed(t, source, nil)
	glyphs := 0
	for _, it := range d.Items {
		glyphs += len(it.Glyphs)
	}
	if glyphs < 2000 || d.Height < 1000 {
		t.Fatalf("%d glyphs over %v", glyphs, d.Height)
	}
	var out bytes.Buffer
	if _, err := pdf.Write(&out, d, pdf.Options{Title: "The tide", Flow: flow}); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("INCIPIT_PDF_OUT"); dir != "" {
		os.WriteFile(dir+"/page.pdf", out.Bytes(), 0o644)
	}
}

// Print has no notation: a heading is its words, an item hangs from a
// marker, code stands without its fences.
func TestAPagePrintsWithoutItsNotation(t *testing.T) {
	d, flow := printed(t, "## Ebb **and** flow\n\n- bullet\n- [x] done\n\n1. first\n\n```go\nreturn\n```\n", nil)
	got := spelled(d)
	for _, sign := range []string{"#", "*", "`", "[x]", "- "} {
		if strings.Contains(got, sign) {
			t.Errorf("%q is printed in %q", sign, got)
		}
	}
	for _, want := range []string{"Ebb and flow", "bullet", "•", "1.", "done", "return"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not printed in %q", want, got)
		}
	}
	if len(flow.Marks) != 1 || flow.Marks[0].Title != "Ebb and flow" || flow.Marks[0].Level != 2 {
		t.Errorf("marks = %+v", flow.Marks)
	}
}

// Paper does not scroll: a long line of code wraps, and a table of many
// columns is set to fit.
func TestPrintKeepsWithinTheColumn(t *testing.T) {
	row := func(cell string) string { return "|" + strings.Repeat(" "+cell+" |", 12) + "\n" }
	for name, source := range map[string]string{
		"code":  "```\n" + strings.Repeat("a_long_line_of_code ", 20) + "\n```\n",
		"table": row("head") + row("---") + row("words in a cell"),
	} {
		d, _ := printed(t, source, nil)
		if x := right(d); x > 700 {
			t.Errorf("%s reaches %v", name, x)
		}
	}
}

// A picture prints whole, however tall, on one page.
func TestAPicturePrintsWhole(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 2400))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.SetRGBA(0, 0, color.RGBA{A: 255})
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	pictures := &Pictures{Read: func(string) ([]byte, error) { return data.Bytes(), nil }}
	d, flow := printed(t, "Before.", pictures, profile.PlaceFigures{Pictures: []profile.Picture{{Media: "tall", Width: 300, Height: 2400}}})
	for _, it := range d.Items {
		if it.Kind != ui.DrawImage {
			continue
		}
		// Every pixel of it, scaled onto one page.
		if it.Image.H != 2400 || it.Src.H != 0 && it.Src.H != 2400 || it.Rect.H*it.Transform.D > 1080 {
			t.Fatalf("%d pixels drawn in %+v of %+v under %+v", it.Image.H, it.Rect, it.Src, it.Transform)
		}
		l, err := pdf.Lay(d, pdf.Options{Page: pdf.Page{Width: 700, Height: 1080}, Flow: flow})
		if err != nil || l.Pages() != 2 {
			t.Fatalf("%d pages: %v", l.Pages(), err)
		}
		return
	}
	t.Fatal("no picture is printed")
}

// A page is not cut between a heading and its text, nor a table's header
// and its rows.
func TestPrintKeepsWhatBelongsTogether(t *testing.T) {
	var rows strings.Builder
	for i := range 4 {
		fmt.Fprintf(&rows, "| %d | %d |\n", i, i)
	}
	_, flow := printed(t, "Before.\n\n# Head\n\nText.\n\n| a | b |\n|---|---|\n"+rows.String(), nil)
	kept := 0
	for _, b := range flow.Breaks {
		if b.Cost >= pdf.Keep {
			kept++
		}
	}
	if kept != 2 || len(flow.Heads) != 1 || len(flow.Tails) != 1 {
		t.Fatalf("%d kept, %d heads, %d tails in %+v", kept, len(flow.Heads), len(flow.Tails), flow)
	}
}
