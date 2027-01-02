package doc

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

func TestNewInlineZeroCopyAndMultiItem(t *testing.T) {
	if got := NewInline(); got != emptyInline {
		t.Fatal("expected empty NewInline to return shared emptyInline")
	}
	marks := NewInterner()
	strong := marks.Intern([]Mark{{Kind: mStrong}})

	const s = "hello world without extra string copy"
	in := NewInline(TextItem(s, strong))
	if in.Text() != s || in.Len() != len(s) || len(in.runs) != 1 || in.runs[0].marks != strong || in.runs[0].n != len(s) {
		t.Fatalf("unexpected single-item inline: text=%q len=%d runs=%+v", in.Text(), in.Len(), in.runs)
	}
	// Single-item NewInline allocates only &Inline and its 1-element []run (no strings.Builder copy).
	var sink *Inline
	allocs := testing.AllocsPerRun(100, func() {
		sink = NewInline(TextItem(s, strong))
	})
	if sink.Text() != s {
		t.Fatal("unexpected text")
	}
	if allocs > 2 {
		t.Fatalf("single-item NewInline allocated %.1f times, want <= 2 (no string copy)", allocs)
	}

	// Multi-item inline with text + inline node + text.
	fn := NewNodeWithID(99, kFormula, Attrs{}, "", InlineSlot(TextItem("x+y", marks.Empty())))
	multi := NewInline(TextItem("a=", marks.Empty()), NodeItem(fn), TextItem("!", strong))
	if multi.Text() != "a=!" || multi.Len() != 4 || multi.Flat() != "a=\x1a!" {
		t.Fatalf("unexpected multi-item inline: text=%q len=%d flat=%q", multi.Text(), multi.Len(), multi.Flat())
	}
	if off, ok := multi.NodeOffset(99); !ok || off != 2 {
		t.Fatalf("expected inline node at offset 2, got (%d, %v)", off, ok)
	}
}

func TestSchemaCanonicalAndMakeAttrsSinglePass(t *testing.T) {
	schema := testSchema(t)

	// Empty attrs: 0 allocs.
	if a := schema.Canonical(kPara, Attrs{}); a.Len() != 0 {
		t.Fatalf("expected empty attrs, got %v", a)
	}
	allocsEmpty := testing.AllocsPerRun(100, func() {
		_ = schema.Canonical(kPara, Attrs{})
	})
	if allocsEmpty != 0 {
		t.Fatalf("Canonical on empty attrs allocated %.1f times, want 0", allocsEmpty)
	}

	// Already canonical attrs: 0 allocs.
	nonDef := MakeAttrs(Field{Num: 1, Value: Int(3)})
	allocsCanon := testing.AllocsPerRun(100, func() {
		_ = schema.Canonical(kPara, nonDef)
	})
	if allocsCanon != 0 {
		t.Fatalf("Canonical on already-canonical attrs allocated %.1f times, want 0", allocsCanon)
	}

	// All-default attrs: returns empty Attrs with 0 allocs.
	defOnly := MakeAttrs(Field{Num: 1, Value: Int(0)})
	allocsAllDef := testing.AllocsPerRun(100, func() {
		if got := schema.Canonical(kPara, defOnly); got.Len() != 0 {
			t.Fatalf("expected empty, got %v", got)
		}
	})
	if allocsAllDef != 0 {
		t.Fatalf("Canonical on all-default attrs allocated %.1f times, want 0", allocsAllDef)
	}

	// Partial-default attrs: drops defaults, preserves non-default and raw fields in sorted order.
	mixed := MakeAttrs(
		Field{Num: 99, Value: Raw(2, "xyz")},
		Field{Num: 1, Value: Int(0)},
		Field{Num: 100, Value: Raw(1, "abc")},
	)
	got := schema.Canonical(kPara, mixed)
	if got.Len() != 2 {
		t.Fatalf("expected 2 fields, got %v", got)
	}
	if got.Fields()[0].Num != 99 || got.Fields()[1].Num != 100 {
		t.Fatalf("unexpected field order: %v", got)
	}

	// MakeAttrs handles unsorted input and later-wins duplicate numbers in one allocation.
	m2 := MakeAttrs(Field{Num: 5, Value: Int(1)}, Field{Num: 2, Value: Text("a")})
	if m2.Len() != 2 || m2.Fields()[0].Num != 2 || m2.Fields()[1].Num != 5 {
		t.Fatalf("unexpected MakeAttrs(2): %v", m2)
	}
	mDup := MakeAttrs(Field{Num: 5, Value: Int(1)}, Field{Num: 5, Value: Int(2)})
	if mDup.Len() != 1 || mDup.Fields()[0].Value.Int() != 2 {
		t.Fatalf("unexpected MakeAttrs(dup): %v", mDup)
	}
	mMany := MakeAttrs(
		Field{Num: 9, Value: Int(9)},
		Field{Num: 3, Value: Int(3)},
		Field{Num: 7, Value: Int(7)},
		Field{Num: 3, Value: Int(30)},
		Field{Num: 1, Value: Int(1)},
	)
	if mMany.Len() != 4 || mMany.Fields()[0].Num != 1 || mMany.Fields()[1].Value.Int() != 30 || mMany.Fields()[3].Num != 9 {
		t.Fatalf("unexpected MakeAttrs(many): %v", mMany)
	}
}

func TestBuilderMatchesNewSnapshotAndProvenance(t *testing.T) {
	schema := testSchema(t)
	marksB := NewInterner()
	marksN := NewInterner()
	strongB := marksB.Intern([]Mark{{Kind: mStrong}})
	strongN := marksN.Intern([]Mark{{Kind: mStrong}})
	emptyB := marksB.Empty()
	emptyN := marksN.Empty()

	rawBytes := []byte(strings.Repeat("paragraph text\n\n", 320))
	sf := &SourceFile{Bytes: rawBytes, Format: 1}

	const totalTop = 300 // > chunkAt (256) so chunked slot path is exercised
	b := NewBuilder(totalTop + 20)
	topB := make([]*Node, 0, totalTop)
	topN := make([]*Node, 0, totalTop)
	provMap := make(map[ID]Provenance, totalTop+10)
	var extraProv []ProvEntry

	nextID := ID(1)
	alloc := func() ID { nextID++; return nextID }

	for i := range totalTop {
		id := alloc()
		off := uint32(i * 16)
		p := Provenance{
			Raw:        SourceSlice{File: sf, Start: off, End: off + 14},
			LeadTrivia: SourceSlice{File: sf, Start: off + 14, End: off + 16},
			OrigPrefix: "",
			Style:      StyleToken{Variant: uint8(i % 5), Delim: '*'},
		}
		provMap[id] = p
		if i%2 == 0 {
			b.AddProv(id, p)
		} else {
			extraProv = append(extraProv, ProvEntry{ID: id, Prov: p})
		}

		switch i % 4 {
		case 0:
			txt := fmt.Sprintf("plain paragraph %d", i)
			topB = append(topB, b.Node(id, kPara, b.Attrs(schema, kPara, Field{Num: 1, Value: Int(0)}), b.TextSlot(txt, emptyB)))
			topN = append(topN, NewNodeWithID(id, kPara, schema.Canonical(kPara, MakeAttrs(Field{Num: 1, Value: Int(0)})), "", InlineSlot(TextItem(txt, emptyN))))
		case 1:
			fID := alloc()
			fB := b.Node(fID, kFormula, Attrs{}, b.TextSlot("a^2", emptyB))
			fN := NewNodeWithID(fID, kFormula, Attrs{}, "", InlineSlot(TextItem("a^2", emptyN)))
			itemsB := []Item{TextItem("hi ", emptyB), TextItem("bold", strongB), NodeItem(fB), TextItem("!", emptyB)}
			itemsN := []Item{TextItem("hi ", emptyN), TextItem("bold", strongN), NodeItem(fN), TextItem("!", emptyN)}
			topB = append(topB, b.Node(id, kPara, b.Attrs(schema, kPara, Field{Num: 1, Value: Int(2)}), b.InlineSlot(itemsB)))
			topN = append(topN, NewNodeWithID(id, kPara, schema.Canonical(kPara, MakeAttrs(Field{Num: 1, Value: Int(2)})), "", InlineSlot(itemsN...)))
		case 2:
			c1ID, c2ID := alloc(), alloc()
			kidsB := []*Node{
				b.Node(c1ID, kPara, Attrs{}, b.TextSlot("quoted 1", emptyB)),
				b.Node(c2ID, kCode, Attrs{}, b.TextSlot("line1\nline2", emptyB)),
			}
			b.AssignOrds(kidsB)
			topB = append(topB, b.Node(id, kQuote, Attrs{}, b.BlockSlot(kidsB)))

			ords := ordSpread(2)
			kidsN := []*Node{
				NewNodeWithID(c1ID, kPara, Attrs{}, ords[0], InlineSlot(TextItem("quoted 1", emptyN))),
				NewNodeWithID(c2ID, kCode, Attrs{}, ords[1], InlineSlot(TextItem("line1\nline2", emptyN))),
			}
			topN = append(topN, NewNodeWithID(id, kQuote, Attrs{}, "", BlockSlot(kidsN...)))
		case 3:
			topB = append(topB, b.Node(id, kPara, Attrs{}, b.TextSlot("", emptyB)))
			topN = append(topN, NewNodeWithID(id, kPara, Attrs{}, "", InlineSlot()))
		}
	}

	// Test duplicate provenance overwrite semantics (later entry in provEntries overrides AddProv).
	rootProvInitial := Provenance{TrailTrivia: SourceSlice{File: sf, Start: 0, End: 2}, Style: StyleToken{Variant: 1}}
	rootProvFinal := Provenance{TrailTrivia: SourceSlice{File: sf, Start: 2, End: 4}, Style: StyleToken{Variant: 9}}
	b.AddProv(1, rootProvInitial)
	extraProv = append(extraProv, ProvEntry{ID: 1, Prov: rootProvFinal})
	provMap[1] = rootProvFinal

	b.AssignOrds(topB)
	rootB := b.Node(1, kPage, Attrs{}, b.BlockSlot(topB))
	snapB, err := b.BuildSnapshot(schema, marksB, rootB, uint64(nextID)+1, sf, extraProv)
	if err != nil {
		t.Fatalf("BuildSnapshot failed: %v", err)
	}

	ordsTop := ordSpread(len(topN))
	for i, n := range topN {
		topN[i] = NewNodeWithID(n.ID(), n.Kind(), n.Attrs(), ordsTop[i], n.Slots()...)
	}
	rootN := NewNodeWithID(1, kPage, Attrs{}, "", BlockSlot(topN...))
	snapN, err := NewSnapshot(schema, marksN, rootN, uint64(nextID)+1)
	if err != nil {
		t.Fatalf("NewSnapshot failed: %v", err)
	}
	snapN = snapN.WithProvenance(sf, provMap)

	if err := snapB.Validate(); err != nil {
		t.Fatalf("snapB.Validate failed: %v", err)
	}
	if snapB.Len() != snapN.Len() || snapB.Seed() != snapN.Seed() {
		t.Fatalf("Len/Seed mismatch: got (%d, %d), want (%d, %d)", snapB.Len(), snapB.Seed(), snapN.Len(), snapN.Seed())
	}
	if gotSF, ok := snapB.UntouchedSource(); !ok || gotSF != sf {
		t.Fatalf("expected UntouchedSource=(sf, true), got (%v, %v)", gotSF, ok)
	}

	// Verify every node, parent, and provenance matches identically.
	snapN.Root().Walk(func(want *Node) bool {
		got, ok := snapB.Node(want.ID())
		if !ok {
			t.Fatalf("missing node %s in snapB", want.ID())
		}
		if got.Kind() != want.Kind() || got.Ord() != want.Ord() || !got.Attrs().Equal(want.Attrs()) || got.Text() != want.Text() {
			t.Fatalf("node %s mismatch: got=(%v %q %v %q) want=(%v %q %v %q)",
				want.ID(), got.Kind(), got.Ord(), got.Attrs(), got.Text(), want.Kind(), want.Ord(), want.Attrs(), want.Text())
		}
		gp, gs, gok := snapB.Parent(want.ID())
		wp, ws, wok := snapN.Parent(want.ID())
		if gp != wp || gs != ws || gok != wok {
			t.Fatalf("parent mismatch for %s: got (%s,%d,%v) want (%s,%d,%v)", want.ID(), gp, gs, gok, wp, ws, wok)
		}
		gprov, gpok := snapB.Provenance(want.ID())
		wprov, wpok := snapN.Provenance(want.ID())
		if gpok != wpok || gprov != wprov {
			t.Fatalf("provenance mismatch for %s: got (%+v,%v) want (%+v,%v)", want.ID(), gprov, gpok, wprov, wpok)
		}
		return true
	})

	// Zero-value Builder works without NewBuilder.
	var zb Builder
	zp := zb.NodeWithOrd(2, kPara, Attrs{}, "a", zb.TextSlot("zero builder", marksB.Empty()))
	zr := zb.Node(1, kPage, Attrs{}, zb.BlockSlot([]*Node{zp}))
	zs, err := zb.BuildSnapshot(schema, marksB, zr, 10, nil, nil)
	if err != nil {
		t.Fatalf("zero-value Builder failed: %v", err)
	}
	if _, ok := zs.UntouchedSource(); ok {
		t.Fatal("nil SourceFile must not be untouched")
	}
}

func TestBuilderValidationParity(t *testing.T) {
	schema := testSchema(t)
	marks := NewInterner()
	otherMarks := NewInterner()
	empty := marks.Empty()

	// Helper schema with a KindSpec.Check to verify Check runs on BuildSnapshot.
	checkErr := errors.New("custom check failed")
	checkSchema, err := NewSchema(kPage, []KindSpec{
		{Kind: kPage, Name: "page", Placement: PlaceRoot, Slots: []SlotSpec{{Name: "blocks", Blocks: true, Accepts: func(k Kind) bool { return k == kPara }}}},
		{Kind: kPara, Name: "paragraph", Placement: PlaceBlock, Plain: true, Slots: []SlotSpec{{Name: "text"}}, Check: func(n *Node) error { return checkErr }},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		build func() (*Snapshot, error)
	}{
		{
			name: "nil root",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				return b.BuildSnapshot(schema, marks, nil, 1, nil, nil)
			},
		},
		{
			name: "wrong root kind",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				r := b.Node(1, kPara, Attrs{}, b.TextSlot("hi", empty))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "zero id on child",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(0, kPara, Attrs{}, "a", b.TextSlot("hi", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "duplicate id",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p1 := b.NodeWithOrd(2, kPara, Attrs{}, "a", b.TextSlot("a", empty))
				p2 := b.NodeWithOrd(2, kPara, Attrs{}, "b", b.TextSlot("b", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p1, p2}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "duplicate id nested",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				inner := b.NodeWithOrd(1, kPara, Attrs{}, "a", b.TextSlot("a", empty))
				q := b.NodeWithOrd(2, kQuote, Attrs{}, "a", b.BlockSlot([]*Node{inner}))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{q}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "missing ord",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.Node(2, kPara, Attrs{}, b.TextSlot("a", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "out-of-order ord",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p1 := b.NodeWithOrd(2, kPara, Attrs{}, "z", b.TextSlot("a", empty))
				p2 := b.NodeWithOrd(3, kPara, Attrs{}, "a", b.TextSlot("b", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p1, p2}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "out-of-order ord in chunked slot",
			build: func() (*Snapshot, error) {
				b := NewBuilder(300)
				kids := make([]*Node, 270)
				for i := range kids {
					kids[i] = b.Node(ID(i+2), kPara, Attrs{}, b.TextSlot("x", empty))
				}
				b.AssignOrds(kids)
				kids[260], kids[261] = kids[261], kids[260]
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot(kids))
				return b.BuildSnapshot(schema, marks, r, 500, nil, nil)
			},
		},
		{
			name: "default attr stored",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, b.MakeAttrs(Field{Num: 1, Value: Int(0)}), "a", b.TextSlot("a", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "out-of-domain attr",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, b.Attrs(schema, kPara, Field{Num: 1, Value: Int(99)}), "a", b.TextSlot("a", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "wrong slot count",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, Attrs{}, "a")
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "wrong slot type",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, Attrs{}, "a", b.BlockSlot(nil))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "disallowed child kind",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				f := b.NodeWithOrd(2, kFormula, Attrs{}, "a", b.TextSlot("x", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{f}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "unowned mark set",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, Attrs{}, "a", b.TextSlot("hi", otherMarks.Empty()))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "CR in inline text",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kCode, Attrs{}, "a", b.TextSlot("a\r\nb", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "LF in single-line slot",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, Attrs{}, "a", b.TextSlot("a\nb", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(schema, marks, r, 1, nil, nil)
			},
		},
		{
			name: "KindSpec.Check failure",
			build: func() (*Snapshot, error) {
				b := NewBuilder(4)
				p := b.NodeWithOrd(2, kPara, Attrs{}, "a", b.TextSlot("a", empty))
				r := b.Node(1, kPage, Attrs{}, b.BlockSlot([]*Node{p}))
				return b.BuildSnapshot(checkSchema, marks, r, 1, nil, nil)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := tc.build()
			if !errors.Is(err, ErrInvalid) || snap != nil {
				t.Fatalf("expected (nil, ErrInvalid), got (%v, %v)", snap, err)
			}
		})
	}
}

func TestBuilderImmutabilityAndIsolation(t *testing.T) {
	schema := testSchema(t)
	marks := NewInterner()
	empty := marks.Empty()
	strong := marks.Intern([]Mark{{Kind: mStrong}})

	sf := &SourceFile{Bytes: []byte("one\n\ntwo\n\nthree")}
	b := NewBuilder(8)
	p1 := b.Node(2, kPara, Attrs{}, b.TextSlot("one", empty))
	items := []Item{TextItem("t", empty), TextItem("wo", strong)}
	p2 := b.Node(3, kPara, Attrs{}, b.InlineSlot(items))
	// Mutate caller's items slice after InlineSlot: must NOT affect p2.
	items[0] = TextItem("CORRUPTED", strong)

	kids := []*Node{p1, p2}
	b.AssignOrds(kids)
	slot := b.BlockSlot(kids)
	// Mutate caller's kids slice after BlockSlot: must NOT affect slot.
	kids[0] = nil

	provSlice := []ProvEntry{
		{ID: 2, Prov: Provenance{Raw: SourceSlice{File: sf, Start: 0, End: 3}}},
		{ID: 3, Prov: Provenance{Raw: SourceSlice{File: sf, Start: 5, End: 8}}},
	}
	root := b.Node(1, kPage, Attrs{}, slot)
	snap, err := b.BuildSnapshot(schema, marks, root, 10, sf, provSlice)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate caller's provSlice after BuildSnapshot: must NOT affect snap.
	provSlice[0] = ProvEntry{ID: 2, Prov: Provenance{}}

	if snap.Root().Slot(0).Child(0) != p1 || p1.Text() != "one" {
		t.Fatal("BlockSlot aliased caller slice")
	}
	if p2.Text() != "two" {
		t.Fatalf("InlineSlot aliased caller slice: got %q", p2.Text())
	}
	if pr, ok := snap.Provenance(2); !ok || string(pr.Raw.Bytes()) != "one" {
		t.Fatalf("BuildSnapshot aliased caller provEntries: got (%+v, %v)", pr, ok)
	}

	// SetOrd and AssignOrds on published nodes MUST NOT mutate published nodes.
	origOrd := p1.Ord()
	b2 := NewBuilder(4)
	rekeyed := b2.SetOrd(p1, "ZZZZ")
	if p1.Ord() != origOrd || rekeyed == p1 || rekeyed.Ord() != "ZZZZ" {
		t.Fatalf("SetOrd mutated published node: p1.Ord=%q want %q", p1.Ord(), origOrd)
	}
	publishedSlice := []*Node{p1, p2}
	b2.AssignOrds(publishedSlice)
	if p1.Ord() != origOrd || publishedSlice[0] == p1 {
		t.Fatal("AssignOrds mutated published node")
	}
	// Calling SetOrd on the sealed builder b also clones rather than mutating.
	afterSeal := b.SetOrd(p1, "YYYY")
	if p1.Ord() != origOrd || afterSeal == p1 || afterSeal.Ord() != "YYYY" {
		t.Fatal("sealed Builder.SetOrd mutated published node")
	}

	// Publishing a live Builder's nodes via NewSnapshot must clear buildOwner so
	// subsequent SetOrd/AssignOrds on the still-live builder cannot mutate them.
	bLive := NewBuilder(4)
	lp := bLive.NodeWithOrd(2, kPara, Attrs{}, "a", bLive.TextSlot("via NewSnapshot", empty))
	lr := bLive.Node(1, kPage, Attrs{}, bLive.BlockSlot([]*Node{lp}))
	snapViaNew, err := NewSnapshot(schema, marks, lr, 10)
	if err != nil {
		t.Fatal(err)
	}
	if rekeyed := bLive.SetOrd(lp, "z"); lp.Ord() != "a" || rekeyed == lp || snapViaNew.Root().Slot(0).Child(0).Ord() != "a" {
		t.Fatalf("live Builder.SetOrd mutated node published via NewSnapshot: ord=%q", lp.Ord())
	}
	liveSlice := []*Node{lp}
	bLive.AssignOrds(liveSlice)
	if lp.Ord() != "a" || liveSlice[0] == lp {
		t.Fatalf("live Builder.AssignOrds mutated node published via NewSnapshot: ord=%q", lp.Ord())
	}

	// Inserting a live Builder's node (with pre-assigned ID) into a Tx also clears buildOwner.
	bIns := NewBuilder(4)
	ip := bIns.NodeWithOrd(55, kPara, Attrs{}, "m", bIns.TextSlot("inserted", empty))
	txIns := snapViaNew.Begin(Origin{Class: OriginCommand})
	if err := txIns.Apply(Insert{Parent: 1, Index: 1, Nodes: []*Node{ip}}); err != nil {
		t.Fatal(err)
	}
	snapIns, err := txIns.Commit()
	if err != nil {
		t.Fatal(err)
	}
	insOrd := ip.Ord()
	if rekeyed := bIns.SetOrd(ip, "z"); ip.Ord() != insOrd || rekeyed == ip || snapIns.Root().Slot(0).Child(1).Ord() != insOrd {
		t.Fatalf("live Builder.SetOrd mutated node published via Tx.Insert: ord=%q want %q", ip.Ord(), insOrd)
	}

	// Using sealed Builder to allocate panics cleanly.
	assertPanics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s: expected panic on sealed Builder", name)
			}
		}()
		fn()
	}
	assertPanics("Node", func() { b.Node(99, kPara, Attrs{}) })
	assertPanics("BuildSnapshot", func() { _, _ = b.BuildSnapshot(schema, marks, root, 10, nil, nil) })

	// Mutating snap via Tx must preserve snap's full immutability (HAMT, slots, provenance).
	tx := snap.Begin(Origin{Class: OriginTyping})
	if err := tx.Apply(EditText{At: SlotRef{Node: 2}, From: 3, To: 3, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Apply(Insert{Parent: 1, Index: 2, Nodes: []*Node{NewNode(kPara, Attrs{}, InlineSlot(TextItem("three", nil)))}}); err != nil {
		t.Fatal(err)
	}
	next, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Len() != 3 || next.Len() != 4 {
		t.Fatalf("unexpected lengths: snap=%d next=%d", snap.Len(), next.Len())
	}
	if child(snap, 0).Text() != "one" || child(next, 0).Text() != "one!" {
		t.Fatalf("Tx mutated original builder snapshot: snap=%q next=%q", child(snap, 0).Text(), child(next, 0).Text())
	}
	if pr, ok := snap.Provenance(2); !ok || !pr.Raw.Valid() {
		t.Fatal("Tx mutated original builder snapshot provenance")
	}
	if pr, ok := next.Provenance(2); !ok || pr.Raw.Valid() {
		t.Fatal("expected edited snapshot provenance Raw cleared")
	}
}

func TestBuildTrieRandomAndEdgeCases(t *testing.T) {
	// Empty.
	if tr, _, dup := buildTrie[int](nil, true); tr != nil || dup {
		t.Fatalf("empty buildTrie: tr=%v dup=%v", tr, dup)
	}
	// Single entry.
	tr1, _, dup := buildTrie([]trieKV[int]{{key: 42, value: 7}}, true)
	if dup || tr1.Len() != 1 {
		t.Fatalf("single buildTrie failed: len=%d dup=%v", tr1.Len(), dup)
	}
	if v, ok := tr1.get(42); !ok || v != 7 {
		t.Fatalf("single get failed: (%d, %v)", v, ok)
	}
	// Duplicate detection vs overwrite on identical keys (2 and 3 copies, colliding low bits).
	dups2 := []trieKV[int]{{key: 99, value: 1}, {key: 99, value: 2}}
	if _, dupKey, hasDup := buildTrie(dups2, true); !hasDup || dupKey != 99 {
		t.Fatalf("expected dup=99, got (%s, %v)", dupKey, hasDup)
	}
	trOver2, _, hasDup := buildTrie([]trieKV[int]{{key: 99, value: 1}, {key: 99, value: 2}}, false)
	if hasDup || trOver2.Len() != 1 {
		t.Fatalf("overwrite(2) failed: len=%d hasDup=%v", trOver2.Len(), hasDup)
	}
	if v, ok := trOver2.get(99); !ok || v != 2 {
		t.Fatalf("overwrite(2) value=%d ok=%v, want 2", v, ok)
	}
	trOver3, _, hasDup := buildTrie([]trieKV[int]{
		{key: 1, value: 10},
		{key: 33, value: 20},
		{key: 33, value: 30},
		{key: 33, value: 40},
	}, false)
	if hasDup || trOver3.Len() != 2 {
		t.Fatalf("overwrite(3) failed: len=%d hasDup=%v", trOver3.Len(), hasDup)
	}
	if v, ok := trOver3.get(33); !ok || v != 40 {
		t.Fatalf("overwrite(3) key 33 got (%d, %v), want 40", v, ok)
	}

	// Random 4000 keys: verify equality with persistent set/delete and immutability of original trie.
	rng := rand.New(rand.NewSource(12345))
	want := make(map[ID]int, 4000)
	kvs := make([]trieKV[int], 0, 4000)
	for len(want) < 4000 {
		id := ID(rng.Uint64())
		if id == 0 {
			continue
		}
		if _, exists := want[id]; exists {
			continue
		}
		v := len(want) + 1
		want[id] = v
		kvs = append(kvs, trieKV[int]{key: id, value: v})
	}
	tr, _, hasDup := buildTrie(kvs, true)
	if hasDup || tr.Len() != len(want) {
		t.Fatalf("random buildTrie: len=%d want=%d hasDup=%v", tr.Len(), len(want), hasDup)
	}
	for id, wv := range want {
		if gv, ok := tr.get(id); !ok || gv != wv {
			t.Fatalf("get(%s) = (%d, %v), want (%d, true)", id, gv, ok, wv)
		}
	}
	// Mutate via persistent set/delete and verify original tr stays completely intact.
	tr2 := tr
	i := 0
	for id := range want {
		if i%2 == 0 {
			tr2 = tr2.delete(id)
		} else {
			tr2 = tr2.set(id, -1)
		}
		i++
	}
	if tr.Len() != len(want) || tr2.Len() != len(want)/2 {
		t.Fatalf("persistence length mismatch: tr=%d tr2=%d", tr.Len(), tr2.Len())
	}
	for id, wv := range want {
		if gv, ok := tr.get(id); !ok || gv != wv {
			t.Fatalf("original trie corrupted at %s: got (%d, %v), want %d", id, gv, ok, wv)
		}
	}
}

func BenchmarkNewSnapshot_5000(b *testing.B) {
	schema := testSchema(b)
	const n = 5000
	sf := &SourceFile{Bytes: []byte(strings.Repeat("hello world paragraph!\n\n", n))}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		marks := NewInterner()
		empty := marks.Empty()
		kids := make([]*Node, n)
		prov := make(map[ID]Provenance, n)
		ords := ordSpread(n)
		for i := range n {
			id := ID(i + 2)
			kids[i] = NewNodeWithID(id, kPara, schema.Canonical(kPara, Attrs{}), ords[i], InlineSlot(TextItem("hello world paragraph!", empty)))
			off := uint32(i * 24)
			prov[id] = Provenance{Raw: SourceSlice{File: sf, Start: off, End: off + 22}}
		}
		root := NewNodeWithID(1, kPage, Attrs{}, "", BlockSlot(kids...))
		snap, err := NewSnapshot(schema, marks, root, n+2)
		if err != nil {
			b.Fatal(err)
		}
		snap = snap.WithProvenance(sf, prov)
		if snap.Len() != n+1 {
			b.Fatal("bad len")
		}
	}
}

func BenchmarkBuilder_5000(b *testing.B) {
	schema := testSchema(b)
	const n = 5000
	sf := &SourceFile{Bytes: []byte(strings.Repeat("hello world paragraph!\n\n", n))}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		marks := NewInterner()
		empty := marks.Empty()
		bld := NewBuilder(n + 1)
		kids := make([]*Node, n)
		for i := range n {
			id := ID(i + 2)
			kids[i] = bld.Node(id, kPara, Attrs{}, bld.TextSlot("hello world paragraph!", empty))
			off := uint32(i * 24)
			bld.AddProv(id, Provenance{Raw: SourceSlice{File: sf, Start: off, End: off + 22}})
		}
		bld.AssignOrds(kids)
		root := bld.Node(1, kPage, Attrs{}, bld.BlockSlot(kids))
		snap, err := bld.BuildSnapshot(schema, marks, root, n+2, sf, nil)
		if err != nil {
			b.Fatal(err)
		}
		if snap.Len() != n+1 {
			b.Fatal("bad len")
		}
	}
}
