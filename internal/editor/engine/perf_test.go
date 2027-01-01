package engine

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func perfTestSchema(t *testing.T) *doc.Schema {
	t.Helper()
	blocks := func(k doc.Kind) bool { return k == 2 || k == 3 }
	s, err := doc.NewSchema(1, []doc.KindSpec{
		{Kind: 1, Name: "page", Placement: doc.PlaceRoot, Slots: []doc.SlotSpec{{Name: "blocks", Blocks: true, Accepts: blocks}}},
		{Kind: 2, Name: "para", Placement: doc.PlaceBlock, Plain: true, Slots: []doc.SlotSpec{{Name: "text", Marks: func(doc.MarkKind) bool { return true }}}},
		{Kind: 3, Name: "heading", Placement: doc.PlaceBlock, Slots: []doc.SlotSpec{{Name: "text", Marks: func(doc.MarkKind) bool { return true }}}},
	}, []doc.MarkSpec{
		{Kind: 1, Name: "strong"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func perfTestCore() *policy.Policy {
	return policy.Define(policy.CoreID, func(p *policy.P) {
		in := policy.Slot.Inside()
		policy.On(p, "type", policy.Typed(), in, func(c *policy.Ctx, in vocab.Type, _ policy.At[doc.SlotRef]) policy.Result {
			pos := c.Head().Pos
			return policy.Do(func(tx *doc.Tx) error {
				return tx.Apply(doc.EditText{At: pos.Ref(), From: pos.Offset, To: pos.Offset, Items: []doc.Item{doc.TextItem(in.Text, c.TypedMarks())}})
			})
		}).Caret()
		policy.On(p, "move", policy.Moving(vocab.ByGrapheme, 0), in, func(c *policy.Ctx, in vocab.Move, _ policy.At[doc.SlotRef]) policy.Result {
			if next, ok := c.Stops().Step(c.Head(), in.Dir); ok {
				return policy.Select(doc.Collapsed(next))
			}
			return policy.Swallow
		}).Caret()
		policy.On(p, "place", policy.Intent[vocab.Place](), in, func(_ *policy.Ctx, in vocab.Place, _ policy.At[doc.SlotRef]) policy.Result {
			return policy.Select(doc.Collapsed(in.Stop))
		}).Any()
		for _, k := range vocab.IntentKinds() {
			policy.On(p, "fallback-"+k.String(), policy.Kind(k), in, func(*policy.Ctx, vocab.Intent, policy.At[doc.SlotRef]) policy.Result {
				return policy.Swallow
			}).Any()
		}
	})
}

// TestStopsSkipStyledAnalyzers verifies that engine stop queries (note, carry,
// settleSelection, Move) invoke only projecting analyzers and never run
// Styled()-only analyzers (such as spelling) until Present() is called.
func TestStopsSkipStyledAnalyzers(t *testing.T) {
	t.Parallel()
	var styledRuns atomic.Int64
	var projRuns atomic.Int64
	group := vocab.NewGroup("test.style", 0)

	pol := policy.Define("test-analyzers", func(p *policy.P) {
		styledFact := policy.Facts[string](p, "styled", policy.Styles(group))
		projFact := policy.Facts[string](p, "proj", policy.Projects())
		p.Analyze(policy.Lines, func(u *policy.Unit, _ *policy.Emit) {
			styledRuns.Add(1)
		}, []policy.FactID{styledFact.Kind()})
		p.Analyze(policy.Lines, func(u *policy.Unit, _ *policy.Emit) {
			projRuns.Add(1)
		}, []policy.FactID{projFact.Kind()})
	})

	prog, err := policy.Compile(policy.Manifest{Enabled: []*policy.Policy{perfTestCore(), pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := perfTestSchema(t)
	root := doc.NewNodeWithID(1, 1, doc.Attrs{}, "", doc.BlockSlot(doc.NewNodeWithID(2, 2, doc.Attrs{}, "a", doc.InlineSlot())))
	snap, err := doc.NewSnapshot(s, doc.NewInterner(), root, 1)
	if err != nil {
		t.Fatal(err)
	}
	e := New(snap, prog, Options{})
	e.OpenView(1)

	now := time.Unix(10, 0)
	for _, ch := range []string{"h", "e", "l", "l", "o"} {
		now = now.Add(time.Second)
		if _, err := e.Do(1, vocab.Input{Intent: vocab.Type{Text: ch}, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		now = now.Add(time.Second)
		if _, err := e.Do(1, vocab.Input{Intent: vocab.Move{Unit: vocab.ByGrapheme, Dir: vocab.Backward}, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	if got := styledRuns.Load(); got != 0 {
		t.Fatalf("styled-only analyzer ran %d times during typing+motion, want 0", got)
	}
	if got := projRuns.Load(); got == 0 {
		t.Fatal("projecting analyzer never ran for stops")
	}
	// Presenting the unit must invoke the styled analyzer.
	units := e.Units(1)
	e.Present(1, []doc.ID{units[0].ID})
	if got := styledRuns.Load(); got == 0 {
		t.Fatal("styled analyzer did not run on Present")
	}
}

// TestJournalMaskGatesObserversAndRewrites verifies that observers and rewrites
// whose TriggerMask does not match the transaction's journal are skipped.
func TestJournalMaskGatesObserversAndRewrites(t *testing.T) {
	t.Parallel()
	var textObsRuns, selObsRuns, rwRuns atomic.Int64

	pol := policy.Define("test-mask", func(p *policy.P) {
		p.Observe("on-text", policy.Trigger{Kinds: []doc.RecordKind{doc.RecordTextInserted}}, func(*policy.Ctx, []doc.Record) policy.Result {
			textObsRuns.Add(1)
			return policy.Result{}
		})
		p.Observe("on-sel", policy.Trigger{Kinds: []doc.RecordKind{doc.RecordSelection}}, func(*policy.Ctx, []doc.Record) policy.Result {
			selObsRuns.Add(1)
			return policy.Result{}
		})
		p.Rewrite("on-paste-only", policy.PhaseCharacters).
			Trigger(policy.Trigger{Kinds: []doc.RecordKind{doc.RecordTextInserted}, Classes: []doc.OriginClass{doc.OriginPaste}}).
			Do(func(*policy.Ctx, policy.Site) policy.Result {
				rwRuns.Add(1)
				return policy.Result{}
			})
	})

	prog, err := policy.Compile(policy.Manifest{Enabled: []*policy.Policy{perfTestCore(), pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := perfTestSchema(t)
	root := doc.NewNodeWithID(1, 1, doc.Attrs{}, "", doc.BlockSlot(doc.NewNodeWithID(2, 2, doc.Attrs{}, "a", doc.InlineSlot())))
	snap, err := doc.NewSnapshot(s, doc.NewInterner(), root, 1)
	if err != nil {
		t.Fatal(err)
	}
	e := New(snap, prog, Options{})
	e.OpenView(1)
	selObsRuns.Store(0)

	now := time.Unix(10, 0)
	if _, err := e.Do(1, vocab.Input{Intent: vocab.Type{Text: "a"}, At: now}); err != nil {
		t.Fatal(err)
	}
	if textObsRuns.Load() != 1 || rwRuns.Load() != 0 {
		t.Fatalf("after type: textObs=%d rw=%d, want 1, 0", textObsRuns.Load(), rwRuns.Load())
	}
	textObsRuns.Store(0)
	selObsRuns.Store(0)
	if _, err := e.Do(1, vocab.Input{Intent: vocab.Move{Unit: vocab.ByGrapheme, Dir: vocab.Backward}, At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if textObsRuns.Load() != 0 || selObsRuns.Load() != 1 || rwRuns.Load() != 0 {
		t.Fatalf("after move: textObs=%d selObs=%d rw=%d, want 0, 1, 0", textObsRuns.Load(), selObsRuns.Load(), rwRuns.Load())
	}
}

type toggleHeading struct{}

var toggleHeadingKind = vocab.NewIntentKind("test.ToggleHeading")

func (toggleHeading) Kind() vocab.IntentKind { return toggleHeadingKind }

// TestOfferAndGuideMemoSoundness verifies that memoised Offers and guides
// always match uncached evaluation and that modeAvailable matches modeGuide.
func TestOfferAndGuideMemoSoundness(t *testing.T) {
	t.Parallel()
	const surface vocab.Surface = 1
	group := vocab.OfferGroup{ID: "test.grp", In: surface}

	pol := policy.Define("test-offers", func(p *policy.P) {
		p.Command("test.heading", "test.heading", toggleHeading{}, policy.Offer(group, 0, "h"))
		policy.On(p, "toggle-heading", policy.Intent[toggleHeading](), policy.Slot.Inside(), func(c *policy.Ctx, _ toggleHeading, _ policy.At[doc.SlotRef]) policy.Result {
			id := c.Head().Pos.Node
			n, _ := c.Doc().Node(id)
			to := doc.Kind(3)
			if n.Kind() == 3 {
				to = 2
			}
			return policy.Do(func(tx *doc.Tx) error {
				return tx.Apply(doc.SetNode{ID: id, Kind: to})
			})
		}).Caret()
		policy.State(p, policy.Intent[toggleHeading](), func(c *policy.Ctx, _ toggleHeading) bool {
			n, ok := c.Doc().Node(c.Head().Pos.Node)
			return ok && n.Kind() == 3
		})
		p.Command("test.leave", "test.leave", vocab.Leave{}, policy.Key("tab"))
		p.Guide("test.leave")
	})

	prog, err := policy.Compile(policy.Manifest{Enabled: []*policy.Policy{perfTestCore(), pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := perfTestSchema(t)
	root := doc.NewNodeWithID(1, 1, doc.Attrs{}, "", doc.BlockSlot(doc.NewNodeWithID(2, 2, doc.Attrs{}, "a", doc.InlineSlot())))
	snap, err := doc.NewSnapshot(s, doc.NewInterner(), root, 1)
	if err != nil {
		t.Fatal(err)
	}
	e := New(snap, prog, Options{})
	e.OpenView(1)

	check := func(step string) {
		t.Helper()
		got := e.Offers(1, surface)
		want := e.offersUncached(1, surface)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: memoised Offers=%+v != uncached=%+v", step, got, want)
		}
		// Verify modeAvailable agrees with modeGuide.
		e.mu.Lock()
		av, avErr := e.process(1, vocab.Input{Intent: toggleHeading{}, At: e.at}, modeAvailable)
		gd, gdErr := e.process(1, vocab.Input{Intent: toggleHeading{}, At: e.at}, modeGuide)
		v := *e.views[1]
		e.mu.Unlock()
		if (avErr == nil) != (gdErr == nil) || av.preview.Available != gd.preview.Available {
			t.Fatalf("%s: modeAvailable=(%v,%v) != modeGuide=(%v,%v)", step, av.preview.Available, avErr, gd.preview.Available, gdErr)
		}
		pres := e.Present(1, []doc.ID{2})
		e.mu.Lock()
		gotG := e.guides(1, &v, pres)
		wantG := e.computeGuides(1, &v, pres)
		e.mu.Unlock()
		if !reflect.DeepEqual(gotG, wantG) {
			t.Fatalf("%s: memoised guides=%+v != uncached=%+v", step, gotG, wantG)
		}
	}

	now := time.Unix(10, 0)
	check("empty")
	for _, ch := range []string{"a", "b", " ", "c", "."} {
		now = now.Add(time.Second)
		if _, err := e.Do(1, vocab.Input{Intent: vocab.Type{Text: ch}, At: now}); err != nil {
			t.Fatal(err)
		}
		check("type " + ch)
	}
	now = now.Add(time.Second)
	if _, err := e.Do(1, vocab.Input{Intent: toggleHeading{}, At: now}); err != nil {
		t.Fatal(err)
	}
	check("after toggleHeading")
}
