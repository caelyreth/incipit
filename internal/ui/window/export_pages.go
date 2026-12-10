package window

import (
	"slices"
	"sync"

	"github.com/caelyreth/incipit/internal/app/export"
	"github.com/caelyreth/incipit/internal/ui/components"
	"github.com/caelyreth/incipit/internal/ui/pdf"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"github.com/caelyreth/incipit/locales"
	"github.com/egoist/mygo/ui"
)

// A sheet's PDF is previewed as its pages, one under another, as they will
// be: the preview lays the sheet out as the PDF was and draws the same
// layout (pdf.Layout.Image). The plan says how many pages there are, so
// their paper stands at once; each is drawn, off the UI thread, as it comes
// into view, at the pixels it shows at.

const (
	// exportPagesKept is how many drawn pages the preview keeps; more would
	// hold a long sheet's every page at the display's pixels.
	exportPagesKept = 12
	// exportPageWidth is the widest a page is shown, in the window's units:
	// about its size on paper.
	exportPageWidth = 640
)

// pagePreview is the preview of one file's pages.
type pagePreview struct {
	// lay lays the file's sheet out; wake asks for a frame.
	lay  func() (*pdf.Layout, error)
	wake func()

	mu     sync.Mutex
	layout *pdf.Layout
	err    error
	// drawn are the pages drawn, wanted the pages and widths asked for and
	// not drawn yet, and asked the pages in the order last asked for.
	drawn  map[int]drawnPage
	wanted map[int]int
	asked  []int
	// working is whether a goroutine draws what is wanted, and closed
	// whether the preview shows no more.
	working, closed bool
}

type drawnPage struct {
	width  int
	bitmap *ui.Bitmap
}

// page is page i as last drawn, nil until it is; it is drawn again where it
// now shows width pixels wide.
func (v *pagePreview) page(i, width int) *ui.Bitmap {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(slices.DeleteFunc(v.asked, func(j int) bool { return j == i }), i)
	got := v.drawn[i]
	if got.width != width && width > 0 && v.err == nil && !v.closed {
		if v.wanted == nil {
			v.wanted = map[int]int{}
		}
		v.wanted[i] = width
		if !v.working {
			v.working = true
			go v.work()
		}
	}
	return got.bitmap
}

// failed is why the pages cannot be shown, nil while they can.
func (v *pagePreview) failed() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// close stops the preview drawing.
func (v *pagePreview) close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
}

// work draws the pages wanted, the last asked for first, until none is.
func (v *pagePreview) work() {
	for {
		v.mu.Lock()
		i := -1
		for _, j := range slices.Backward(v.asked) {
			if _, ok := v.wanted[j]; ok {
				i = j
				break
			}
		}
		if i < 0 || v.closed {
			v.working = false
			v.mu.Unlock()
			return
		}
		width, layout := v.wanted[i], v.layout
		v.mu.Unlock()

		var err error
		var bitmap *ui.Bitmap
		if layout == nil {
			layout, err = v.lay()
		}
		if err == nil {
			bitmap = ui.NewBitmap(layout.Image(i, width))
		}

		v.mu.Lock()
		v.layout, v.err = layout, err
		if err != nil {
			clear(v.wanted)
		} else {
			if v.drawn == nil {
				v.drawn = map[int]drawnPage{}
			}
			v.drawn[i] = drawnPage{width, bitmap}
			if v.wanted[i] == width {
				delete(v.wanted, i)
			}
			for len(v.asked) > exportPagesKept {
				delete(v.drawn, v.asked[0])
				delete(v.wanted, v.asked[0])
				v.asked = v.asked[1:]
			}
		}
		wake := v.wake
		v.mu.Unlock()
		if wake != nil {
			wake()
		}
	}
}

// exportPages is the preview of the pages of f, of the plan shown.
func (a *AppState) exportPages(job *exportJob, f export.File) *pagePreview {
	if job.pages != nil && job.pagesOf == f.Path {
		return job.pages
	}
	job.dropPages()
	lay, sheet := a.exportLayout(), f.Sheet
	job.pagesOf = f.Path
	job.pages = &pagePreview{wake: func() { a.onUI(a.invalidateExport) }, lay: func() (*pdf.Layout, error) {
		snap, err := sheet.Snapshot()
		if err != nil {
			return nil, err
		}
		return lay(snap, sheet.Title)
	}}
	return job.pages
}

// dropPages lets go of the pages previewed, as the plan they are of is.
func (job *exportJob) dropPages() {
	if job.pages != nil {
		job.pages.close()
	}
	job.pages, job.pagesOf = nil, ""
}

// previewPages shows a sheet's PDF as its pages, in the colors they are in,
// on the window's ground.
func (a *AppState) previewPages(c *ui.Context, semantic theme.Theme, m exportMetrics, job *exportJob, f export.File) {
	pages, paper := a.exportPages(job, f), a.exportPaper()
	if err := pages.failed(); err != nil {
		ui.Column(c).Grow(1).WidthPercent(100).MinWidth(0).Padding(m.inset, m.inset, m.inset, m.inset).Justify(ui.Center).Children(func() {
			exportFailure(c, semantic, m, err)
		})
		return
	}
	gap := theme.Space16.DIPs(m.scale)
	look := a.exportLook()
	ground, dark := look.Surface.Page, look.Dark && semantic.Dark
	ui.Scroll(c.Key("pages:" + f.Path)).Grow(1).MinHeight(0).WidthPercent(100).Background(semantic.Surface.Background).Children(func() {
		ui.Column(c).WidthPercent(100).Padding(gap, gap, gap, gap).Gap(gap).AlignItems(ui.Center).Children(func() {
			for i := range f.Pages {
				ui.Box(c.Key(i)).WidthPercent(100).MaxWidth(exportPageWidth*m.k).AspectRatio(paper.Width/paper.Height).Shrink(0).
					Background(ground).Radius(2*m.k).Shadow(0, 1*m.k, 6*m.k, 0, ui.RGBA(0, 0, 0, 0.16)).
					Role(ui.RoleImage).Label(locales.ExportPage(components.Thousands(i+1), components.Thousands(f.Pages))).
					Draw(func(p *ui.Painter, r ui.Rect) {
						seen := p.Visible()
						if r.Y > seen.Y+seen.H || r.Y+r.H < seen.Y {
							return
						}
						if b := pages.page(i, int(r.W*p.Scale()+0.5)); b != nil {
							p.Clip(r, 2*m.k, func() {
								p.ImageRegion(b, ui.Rect{}, r, ui.ImageOptions{})
							})
						}
						if dark {
							// A shadow does not show an edge dark on dark.
							p.Stroke(r, semantic.Border.Default, 2*m.k, 1)
						}
					})
			}
		})
	})
}
