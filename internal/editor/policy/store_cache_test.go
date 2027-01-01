package policy_test

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func buildSnapshot(t *testing.T, blocks ...*doc.Node) *doc.Snapshot {
	t.Helper()
	bare, err := doc.NewSnapshot(profile.Schema(), doc.NewInterner(), doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 1)
	if err != nil {
		t.Fatal(err)
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: 1, Nodes: blocks}); err != nil {
		t.Fatal(err)
	}
	snap, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestLocalContextStoreDoesNotInvalidateUntouchedBlocks(t *testing.T) {
	t.Parallel()

	var slotRuns, lineRuns atomic.Int64
	var slotFK, lineFK *policy.FactKind[int]
	pol := policy.Define("localctx", func(p *policy.P) {
		slotFK = policy.Facts[int](p, "slot")
		lineFK = policy.Facts[int](p, "line")
		p.Analyze(policy.Slots, func(u *policy.Unit, e *policy.Emit) {
			slotRuns.Add(1)
			e.Fact(slotFK.Span(u.From, u.To, u.To-u.From))
		}, []policy.FactID{slotFK.Kind()})
		p.Analyze(policy.Lines, func(u *policy.Unit, e *policy.Emit) {
			lineRuns.Add(1)
			e.Fact(lineFK.Span(u.From, u.To, u.To-u.From))
		}, []policy.FactID{lineFK.Kind()})
	})
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := policy.NewStore()

	// Build 60 paragraphs + an ordered list with 3 items.
	blocks := make([]*doc.Node, 0, 61)
	for i := range 60 {
		blocks = append(blocks, profile.NewParagraph(doc.TextItem("paragraph "+strings.Repeat("x", i%5+1), nil)))
	}
	orderedList := doc.NewNode(profile.List, doc.MakeAttrs(
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(profile.Ordered))},
	), doc.BlockSlot(
		doc.NewNode(profile.Item, doc.Attrs{}, doc.InlineSlot(doc.TextItem("one", nil)), doc.BlockSlot()),
		doc.NewNode(profile.Item, doc.Attrs{}, doc.InlineSlot(doc.TextItem("two", nil)), doc.BlockSlot()),
		doc.NewNode(profile.Item, doc.Attrs{}, doc.InlineSlot(doc.TextItem("three", nil)), doc.BlockSlot()),
	))
	blocks = append(blocks, orderedList)
	snap := buildSnapshot(t, blocks...)

	p50 := snap.Root().Slot(0).Child(50)
	listNode := snap.Root().Slot(0).Child(60)
	item1 := listNode.Slot(0).Child(0)
	item3 := listNode.Slot(0).Child(2)

	// Warm caches for p50, item1, item3.
	ctx := policy.NewCtx(prog, store, snap, nil, vocab.Input{}, nil)
	ctx.Facts(doc.SlotRef{Node: p50.ID()}, slotFK.Kind())
	ctx.Facts(doc.SlotRef{Node: p50.ID()}, lineFK.Kind())
	ctx.Facts(doc.SlotRef{Node: item1.ID()}, slotFK.Kind())
	ctx.Facts(doc.SlotRef{Node: item3.ID()}, slotFK.Kind())
	fc50Before := prog.FactContext(store, snap, nil, p50)
	fcItem1Before := prog.FactContext(store, snap, nil, item1)
	fcItem3Before := prog.FactContext(store, snap, nil, item3)

	slotRuns.Store(0)
	lineRuns.Store(0)

	// Edit block 0 by inserting a new paragraph (changes global snap.Shape()!).
	tx := snap.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.Insert{Parent: 1, Index: 1, Nodes: []*doc.Node{profile.NewParagraph(doc.TextItem("inserted", nil))}}); err != nil {
		t.Fatal(err)
	}
	snap2, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Shape() == snap.Shape() {
		t.Fatal("expected global Shape to change after block insert")
	}

	// Untouched p50 must get a 100% cache hit (0 analyzer runs, identical FactContext).
	p50After, _ := snap2.Node(p50.ID())
	ctx2 := policy.NewCtx(prog, store, snap2, nil, vocab.Input{}, nil)
	ctx2.Facts(doc.SlotRef{Node: p50After.ID()}, slotFK.Kind())
	ctx2.Facts(doc.SlotRef{Node: p50After.ID()}, lineFK.Kind())
	if slotRuns.Load() != 0 || lineRuns.Load() != 0 {
		t.Fatalf("untouched block re-analyzed after unrelated shape edit: slotRuns=%d lineRuns=%d", slotRuns.Load(), lineRuns.Load())
	}
	if got := prog.FactContext(store, snap2, nil, p50After); got != fc50Before {
		t.Fatalf("FactContext changed for untouched block: %v != %v", got, fc50Before)
	}

	// Now insert a new item at index 1 in the ordered list:
	// item1 stays ordinal 1 (must stay cached!), item3 shifts ordinal 3 -> 4 (must invalidate!).
	tx3 := snap2.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx3.Apply(doc.Insert{
		Parent: listNode.ID(),
		Slot:   0,
		Index:  1,
		Nodes:  []*doc.Node{doc.NewNode(profile.Item, doc.Attrs{}, doc.InlineSlot(doc.TextItem("mid", nil)), doc.BlockSlot())},
	}); err != nil {
		t.Fatal(err)
	}
	snap3, err := tx3.Commit()
	if err != nil {
		t.Fatal(err)
	}
	item1After, _ := snap3.Node(item1.ID())
	item3After, _ := snap3.Node(item3.ID())
	ctx3 := policy.NewCtx(prog, store, snap3, nil, vocab.Input{}, nil)

	slotRuns.Store(0)
	ctx3.Facts(doc.SlotRef{Node: item1After.ID()}, slotFK.Kind())
	if slotRuns.Load() != 0 {
		t.Fatalf("ordered list item 1 (unchanged ordinal) re-analyzed %d times", slotRuns.Load())
	}
	if got := prog.FactContext(store, snap3, nil, item1After); got != fcItem1Before {
		t.Fatalf("FactContext changed for item 1 with unchanged ordinal")
	}

	slotRuns.Store(0)
	ctx3.Facts(doc.SlotRef{Node: item3After.ID()}, slotFK.Kind())
	if slotRuns.Load() != 1 {
		t.Fatalf("ordered list item 3 (ordinal 3->4) slotRuns = %d, want 1", slotRuns.Load())
	}
	if got := prog.FactContext(store, snap3, nil, item3After); got == fcItem3Before {
		t.Fatal("FactContext must change when ordered list item ordinal shifts 3->4")
	}
}

func TestInlineNodeContentHashingSharesLineCache(t *testing.T) {
	t.Parallel()

	var runs atomic.Int64
	var fk *policy.FactKind[int]
	pol := policy.Define("inlinehash", func(p *policy.P) {
		fk = policy.Facts[int](p, "f")
		p.Analyze(policy.Lines, func(u *policy.Unit, e *policy.Emit) {
			runs.Add(1)
			e.Fact(fk.Span(u.From, u.To, u.To-u.From))
		}, []policy.FactID{fk.Kind()})
	})
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := policy.NewStore()

	f1 := doc.NewNode(profile.Formula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("x^2", nil)))
	f2 := doc.NewNode(profile.Formula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("x^2", nil)))
	f3 := doc.NewNode(profile.Formula, profile.MathDialectAttrs(profile.DialectTypst), doc.InlineSlot(doc.TextItem("x^2", nil)))
	f4 := doc.NewNode(profile.Formula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("y^2", nil)))

	snap := buildSnapshot(t,
		profile.NewParagraph(doc.TextItem("a ", nil), doc.NodeItem(f1)),
		profile.NewParagraph(doc.TextItem("a ", nil), doc.NodeItem(f2)),
		profile.NewParagraph(doc.TextItem("a ", nil), doc.NodeItem(f3)),
		profile.NewParagraph(doc.TextItem("a ", nil), doc.NodeItem(f4)),
	)
	ctx := policy.NewCtx(prog, store, snap, nil, vocab.Input{}, nil)

	// First paragraph runs analyzer once.
	ctx.Facts(doc.SlotRef{Node: snap.Root().Slot(0).Child(0).ID()}, fk.Kind())
	if runs.Load() != 1 {
		t.Fatalf("runs = %d, want 1", runs.Load())
	}
	// Second paragraph has distinct Formula pointer but identical content -> MUST hit line cache!
	ctx.Facts(doc.SlotRef{Node: snap.Root().Slot(0).Child(1).ID()}, fk.Kind())
	if runs.Load() != 1 {
		t.Fatalf("structurally equal inline Formula missed line cache: runs = %d, want 1", runs.Load())
	}
	// Third paragraph has different Dialect attr -> MUST miss cache!
	ctx.Facts(doc.SlotRef{Node: snap.Root().Slot(0).Child(2).ID()}, fk.Kind())
	if runs.Load() != 2 {
		t.Fatalf("Formula with different Dialect attr wrongly hit cache: runs = %d, want 2", runs.Load())
	}
	// Fourth paragraph has different source text -> MUST miss cache!
	ctx.Facts(doc.SlotRef{Node: snap.Root().Slot(0).Child(3).ID()}, fk.Kind())
	if runs.Load() != 3 {
		t.Fatalf("Formula with different source text wrongly hit cache: runs = %d, want 3", runs.Load())
	}
}

func TestPluggableChunkerAndAnnotationIndependentLineSlice(t *testing.T) {
	t.Parallel()

	pipeChunker := policy.ChunkerFunc{
		ID: "pipes",
		Fn: func(in *doc.Inline) [][2]int {
			text := in.Flat()
			var out [][2]int
			start := 0
			for i := 0; i < len(text); i++ {
				if text[i] == '|' {
					out = append(out, [2]int{start, i + 1})
					start = i + 1
				}
			}
			return append(out, [2]int{start, len(text)})
		},
	}

	var chunkRuns atomic.Int64
	var fk *policy.FactKind[string]
	annKind := policy.NewAnnotationKind("test.typing-word", false)
	var maskPtrs []*uint64

	pol := policy.Define("chunked", func(p *policy.P) {
		p.Annotation(annKind, nil)
		fk = policy.Facts[string](p, "chunk")
		p.AnalyzeChunked(pipeChunker, func(u *policy.Unit, e *policy.Emit) {
			chunkRuns.Add(1)
			ls := u.LineSlice()
			if len(ls.ProseMask) > 0 {
				maskPtrs = append(maskPtrs, &ls.ProseMask[0])
			}
			e.Fact(fk.Span(u.From, u.To, ls.Raw))
		}, []policy.FactID{fk.Kind()})
	})
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, pol}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := policy.NewStore()
	snap := buildSnapshot(t, profile.NewParagraph(doc.TextItem("aaa|bbb|ccc", nil)))
	pID := snap.Root().Slot(0).Child(0).ID()
	ref := doc.SlotRef{Node: pID}

	// Initial analysis scans all 3 pipe-separated chunks.
	fs := policy.NewCtx(prog, store, snap, nil, vocab.Input{}, nil).Facts(ref, fk.Kind())
	if chunkRuns.Load() != 3 || len(fs) != 3 {
		t.Fatalf("initial chunkRuns=%d facts=%d, want 3/3", chunkRuns.Load(), len(fs))
	}

	// Edit only chunk 0 ("aaa|" -> "aXa|"): only chunk 0 re-analyzes; chunks 1 and 2 hit cache!
	tx := snap.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{At: ref, From: 1, To: 2, Items: []doc.Item{doc.TextItem("X", nil)}}); err != nil {
		t.Fatal(err)
	}
	snap2, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	chunkRuns.Store(0)
	fs2 := policy.NewCtx(prog, store, snap2, nil, vocab.Input{}, nil).Facts(ref, fk.Kind())
	if chunkRuns.Load() != 1 || len(fs2) != 3 {
		t.Fatalf("after chunk-0 edit: chunkRuns=%d facts=%d, want 1/3", chunkRuns.Load(), len(fs2))
	}

	// Annotation churn on chunk 0 re-runs the analyzer (because chunk 0's Annotations
	// changed), but u.LineSlice() MUST return the exact cached LineSlice (same backing
	// ProseMask array pointer — annotation-independent!).
	maskPtrs = nil
	view1 := &policy.View{}
	view1.Annotations, _ = view1.Annotations.Add(policy.Annotation{
		Kind:   annKind,
		Owner:  "chunked",
		Anchor: policy.Anchor{From: doc.CaretAt(doc.At(ref, 0)), To: doc.CaretAt(doc.At(ref, 2))},
	})
	policy.NewCtx(prog, store, snap2, view1, vocab.Input{}, nil).Facts(ref, fk.Kind())

	view2 := &policy.View{}
	view2.Annotations, _ = view2.Annotations.Add(policy.Annotation{
		Kind:   annKind,
		Owner:  "chunked",
		Anchor: policy.Anchor{From: doc.CaretAt(doc.At(ref, 0)), To: doc.CaretAt(doc.At(ref, 3))},
	})
	policy.NewCtx(prog, store, snap2, view2, vocab.Input{}, nil).Facts(ref, fk.Kind())

	if len(maskPtrs) != 2 {
		t.Fatalf("expected 2 LineSlice fetches on chunk 0 under annotation churn, got %d", len(maskPtrs))
	}
	if maskPtrs[0] != maskPtrs[1] {
		t.Fatal("LineSlice was recomputed under annotation churn (expected annotation-independent cache hit)")
	}
}
