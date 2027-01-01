package page

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/theme"
	"ekesti.dev/etch/ui"
	"ekesti.dev/etch/ui/uitest"
)

const longParagraph = "Some **marked** text, a #tag and `code`, and plain words after it to fill a line or two. "

// longPage is a page of n paragraphs, or one paragraph n sentences long.
func longPage(n int, oneParagraph bool) string {
	if oneParagraph {
		return strings.Repeat(longParagraph, n)
	}
	return strings.Repeat(longParagraph+"\n\n", n)
}

// A keystroke in the middle of a long page, laid out as the page does
// for a frame: a letter typed, then taken back, so the page stays as long.
func BenchmarkAKeystrokeOnALongPage(b *testing.B) {
	for _, c := range []struct {
		name string
		n    int
		one  bool
	}{{"paragraphs=2000", 2000, false}, {"paragraphs=20000", 20000, false}, {"oneParagraph=16KiB", 16 << 10 / len(longParagraph), true}, {"oneParagraph=64KiB", 64 << 10 / len(longParagraph), true}} {
		b.Run(c.name, func(b *testing.B) {
			el := newBenchElement(b, longPage(c.n, c.one))
			el.viewport.W, el.viewport.H = 900, 600
			now := time.Unix(200, 0)
			el.Editor.Do(vocab.Move{Unit: vocab.ToPageEdge, Dir: vocab.Backward}, now)
			if c.one {
				for range c.n * 8 {
					el.Editor.Do(vocab.Move{Unit: vocab.ByWord, Dir: vocab.Forward}, now)
				}
			} else {
				for range c.n / 2 {
					el.Editor.Do(vocab.Move{Unit: vocab.ByParagraph, Dir: vocab.Forward}, now)
				}
			}
			el.relayout()
			for i := 0; b.Loop(); i++ {
				now = now.Add(time.Second)
				if i%2 == 0 {
					el.Editor.Do(vocab.Type{Text: string(rune('a' + i/2%26))}, now)
				} else {
					el.Editor.Do(vocab.Delete{Unit: vocab.ByGrapheme, Dir: vocab.Backward}, now)
				}
				el.relayout()
			}
		})
	}
}

// What an open, laid-out page holds per byte of its text.
func BenchmarkTheMemoryOfAnOpenPage(b *testing.B) {
	for _, c := range []struct {
		name string
		n    int
		one  bool
	}{{"paragraphs=256KiB", 256 << 10 / (len(longParagraph) + 2), false}, {"oneParagraph=256KiB", 256 << 10 / len(longParagraph), true}} {
		b.Run(c.name, func(b *testing.B) {
			text := longPage(c.n, c.one)
			var held float64
			for b.Loop() {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				el := newBenchElement(b, text)
				el.viewport.W, el.viewport.H = 900, 600
				el.relayout()
				runtime.GC()
				runtime.ReadMemStats(&after)
				held = float64(after.HeapAlloc-before.HeapAlloc) / float64(len(text))
				runtime.KeepAlive(el)
			}
			b.ReportMetric(held, "B/byte")
		})
	}
}

// BenchmarkFirstFrameOnALongPage measures opening a fresh element on an
// existing long document through its first rendered frame.
func BenchmarkFirstFrameOnALongPage(b *testing.B) {
	run := func(b *testing.B, n int, backend uitest.Backend) {
		seed := newBenchElement(b, longPage(n, false))
		seed.Editor.Do(vocab.Move{Unit: vocab.ToPageEdge, Dir: vocab.Backward}, time.Unix(101, 0))
		snap := seed.Editor.Engine.Snapshot()
		prog := seed.Editor.Engine.Program()
		th := theme.DefaultSettings().Semantic()
		prose := theme.DefaultSettings().Prose()

		var laidUnits, relayouts, iters float64
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			ed := NewEditor(engine.New(snap, prog, engine.Options{}), 1)
			el := NewElement(ed)
			el.Theme, el.Prose = th, prose
			el.RestoreScroll(0)
			el.Editor.CancelReveal()
			tv, err := uitest.NewTestRoot(el.View, uitest.TestRootOpts{
				Width:   900,
				Height:  600,
				Scale:   1,
				Backend: backend,
			})
			if err != nil {
				b.Fatal(err)
			}
			tv.StepFrame(0)
			laidUnits += float64(len(ed.cache.measured))
			relayouts += float64(ed.relayouts)
			iters++
			tv.Close()
			ed.Close()
		}
		b.ReportMetric(laidUnits/iters, "laid/op")
		b.ReportMetric(relayouts/iters, "relayouts/op")
	}
	for _, c := range []struct {
		name string
		n    int
	}{{"paragraphs=60", 60}, {"paragraphs=300", 300}} {
		b.Run(c.name, func(b *testing.B) { run(b, c.n, uitest.BackendSoftware) })
	}
	b.Run("noop", func(b *testing.B) {
		for _, c := range []struct {
			name string
			n    int
		}{{"paragraphs=60", 60}, {"paragraphs=300", 300}} {
			b.Run(c.name, func(b *testing.B) {
				seed := newBenchElement(b, longPage(c.n, false))
				seed.Editor.Do(vocab.Move{Unit: vocab.ToPageEdge, Dir: vocab.Backward}, time.Unix(101, 0))
				snap := seed.Editor.Engine.Snapshot()
				prog := seed.Editor.Engine.Program()
				th := theme.DefaultSettings().Semantic()
				prose := theme.DefaultSettings().Prose()

				// Reuse one open window host (matching opening a sheet in an
				// already-running app) while mounting a brand-new Editor +
				// Element under a fresh ui.Key on every iteration.
				rev := ui.NewState[uint64](0)
				var current *Element
				var gen uint64
				tv, err := uitest.NewTestRoot(func(c *ui.Ctx) {
					_ = rev.Get(c)
					if current != nil {
						ui.Key(c, gen, func() {
							current.View(c)
						})
					}
				}, uitest.TestRootOpts{
					Width:   900,
					Height:  600,
					Scale:   1,
					Backend: uitest.BackendNoop,
				})
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(tv.Close)
				tv.StepFrame(0)

				var laidUnits, relayouts, iters float64
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					ed := NewEditor(engine.New(snap, prog, engine.Options{}), 1)
					el := NewElement(ed)
					el.Theme, el.Prose = th, prose
					el.RestoreScroll(0)
					el.Editor.CancelReveal()
					current = el
					gen++
					rev.Touch()
					tv.StepFrame(0)
					laidUnits += float64(len(ed.cache.measured))
					relayouts += float64(ed.relayouts)
					iters++
					ed.Close()
				}
				b.ReportMetric(laidUnits/iters, "laid/op")
				b.ReportMetric(relayouts/iters, "relayouts/op")
			})
		}
	})
}
