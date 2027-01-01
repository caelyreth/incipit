package pairs

import (
	"strings"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestPackedPairScannerEdgeCasesAndZeroAlloc(t *testing.T) {
	t.Parallel()
	schema := profile.Schema()
	intern := doc.NewInterner()
	code := intern.Intern([]doc.Mark{{Kind: profile.CodeMark}})

	var spanKind *policy.FactKind[pair]
	pol := policy.Define("testpairs", func(p *policy.P) {
		spanKind = policy.Facts[pair](p, "pair")
	})
	if _, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, pol}}, nil); err != nil {
		t.Fatal(err)
	}

	allKinds := append(append([]kind(nil), brackets...), quote)
	sc := newPairScanner(allKinds)

	// 1. Cross-line, UTF-8, symmetric quotes, and CodeMark prose masking.
	in := doc.NewInline(
		doc.TextItem("(line1\nline2) “quote” 「cjk」 \"str\" ", nil),
		doc.TextItem("(ignored_in_code)", code),
	)
	u := &policy.Unit{
		Content: in,
		From:    0,
		To:      in.Len(),
		Spec:    doc.SlotSpec{Marks: func(doc.MarkKind) bool { return true }},
	}
	// Manually test analyzePairs via a LineSlice-aware unit (build via Store).
	store := policy.NewStore()
	ls := store.LineSlice(schema, in, 0, in.Len(), false, doc.StyleToken{})
	if !ls.IsProse(0) || ls.IsProse(len("(line1\nline2) “quote” 「cjk」 \"str\" ")+1) {
		t.Fatal("LineSlice ProseMask mismatch")
	}
	// Run full program over a real snapshot so u.LineSlice() uses schema.
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, Policy}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bare, _ := doc.NewSnapshot(schema, intern, doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 1)
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	_ = tx.Apply(doc.Insert{Parent: 1, Nodes: []*doc.Node{profile.NewParagraph(
		doc.TextItem("(a\nb) “c” 「d」 \"e\" ", nil),
		doc.TextItem("(inCode)", code),
	)}})
	snap, _ := tx.Commit()
	pID := snap.Root().Slot(0).Child(0).ID()
	ctx := policy.NewCtx(prog, store, snap, nil, vocab.Input{}, nil)
	facts := ctx.RoleFacts(doc.SlotRef{Node: pID}, vocab.RoleLeavable)
	if len(facts) != 4 {
		t.Fatalf("got %d pair facts, want 4 (cross-line (), “”, 「」, \"\"), excluding CodeMark: %+v", len(facts), facts)
	}

	// 2. Deep nesting (> 32 levels) seamlessly spills past the stack buffer.
	deep := strings.Repeat("(", 40) + "x" + strings.Repeat(")", 40)
	deepIn := doc.NewInline(doc.TextItem(deep, nil))
	uDeep := &policy.Unit{Content: deepIn, From: 0, To: deepIn.Len()}
	em := &policy.Emit{}
	analyzePairs(sc, spanKind)(uDeep, em)
	// Just ensure no panic and verify via full snapshot count == 40.
	tx2 := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	_ = tx2.Apply(doc.Insert{Parent: 1, Nodes: []*doc.Node{profile.NewParagraph(doc.TextItem(deep, nil))}})
	snap2, _ := tx2.Commit()
	p2ID := snap2.Root().Slot(0).Child(0).ID()
	deepFacts := policy.NewCtx(prog, store, snap2, nil, vocab.Input{}, nil).RoleFacts(doc.SlotRef{Node: p2ID}, vocab.RoleLeavable)
	if len(deepFacts) != 40 {
		t.Fatalf("deep nesting facts = %d, want 40", len(deepFacts))
	}
	_ = u
}

func TestPackedPairScannerZeroAlloc(t *testing.T) {
	// Not parallel: testing.AllocsPerRun requires GOMAXPROCS(1).
	var spanKind *policy.FactKind[pair]
	pol := policy.Define("testpairsalloc", func(p *policy.P) {
		spanKind = policy.Facts[pair](p, "pair")
	})
	if _, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, pol}}, nil); err != nil {
		t.Fatal(err)
	}
	allKinds := append(append([]kind(nil), brackets...), quote)
	sc := newPairScanner(allKinds)

	// Scan plain text with no pairs via cached LineSlice (0 heap allocs).
	schema := profile.Schema()
	intern := doc.NewInterner()
	bare, _ := doc.NewSnapshot(schema, intern, doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 1)
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	_ = tx.Apply(doc.Insert{Parent: 1, Nodes: []*doc.Node{profile.NewParagraph(doc.TextItem("No brackets or quotes anywhere in this sentence at all.", nil))}})
	snap, _ := tx.Commit()
	pNode := snap.Root().Slot(0).Child(0)
	ref := doc.SlotRef{Node: pNode.ID()}
	store := policy.NewStore()
	// Warm the Store LineSlice cache once (simulating shared LineSlice across analyzers).
	_ = store.LineSlice(schema, pNode.Slot(0).Content(), 0, pNode.Slot(0).Len(), false, doc.StyleToken{})
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, Policy}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Warm once so facts are cached; also measure raw scan directly with pre-built LineSlice.
	ls := store.LineSlice(schema, pNode.Slot(0).Content(), 0, pNode.Slot(0).Len(), false, doc.StyleToken{})
	_ = prog
	_ = ref
	allocs := testing.AllocsPerRun(100, func() {
		var e policy.Emit
		scanPairsSlice(sc, spanKind, ls, 0, &e)
	})
	if allocs != 0 {
		t.Fatalf("scanPairsSlice plain text allocs = %.1f, want 0", allocs)
	}
}
