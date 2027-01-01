package profile

import (
	"slices"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func snapWith(s *doc.Schema, interner *doc.Interner, blocks ...*doc.Node) (*doc.Snapshot, error) {
	bare, err := doc.NewSnapshot(s, interner, doc.NewNodeWithID(1, Page, doc.Attrs{}, "", doc.BlockSlot()), 42)
	if err != nil {
		return nil, err
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: 1, Nodes: blocks}); err != nil {
		return nil, err
	}
	return tx.Commit()
}

func TestSchemaForCapsIsolation(t *testing.T) {
	t.Parallel()

	inS := SchemaFor(vocab.CapsIn)
	mdS := SchemaFor(vocab.CapsMarkdown)
	allS := Schema()

	// Cached identity checks.
	if SchemaFor(vocab.CapsIn) != inS {
		t.Fatal("SchemaFor(CapsIn) should return cached *doc.Schema")
	}
	if SchemaFor(vocab.CapsMarkdown) != mdS {
		t.Fatal("SchemaFor(CapsMarkdown) should return cached *doc.Schema")
	}
	if SchemaFor(vocab.CapsAll) != allS {
		t.Fatal("Schema() should match SchemaFor(CapsAll)")
	}

	// .in-only kinds: Meta, ExtInline, Comment are ON in CapsIn and OFF in CapsMarkdown.
	for _, k := range []doc.Kind{Meta, ExtInline, Comment} {
		if _, ok := inS.Kind(k); !ok {
			t.Errorf("CapsIn missing expected kind %d", k)
		}
		if _, ok := mdS.Kind(k); ok {
			t.Errorf("CapsMarkdown must not declare .in-only kind %d", k)
		}
	}

	// .md-compat kind: OpaqueInline is ON in CapsMarkdown and OFF in CapsIn.
	if _, ok := mdS.Kind(OpaqueInline); !ok {
		t.Error("CapsMarkdown missing OpaqueInline")
	}
	if _, ok := inS.Kind(OpaqueInline); ok {
		t.Error("CapsIn must not declare OpaqueInline")
	}

	// OpaqueBlock is enabled in BOTH CapsIn (CapExtBlocks) and CapsMarkdown (CapOpaqueHTML|CapRefLinks|CapFrontmatter),
	// and absent when none of those capabilities are enabled.
	if _, ok := inS.Kind(OpaqueBlock); !ok {
		t.Error("CapsIn missing OpaqueBlock")
	}
	if _, ok := mdS.Kind(OpaqueBlock); !ok {
		t.Error("CapsMarkdown missing OpaqueBlock")
	}
	if _, ok := SchemaFor(vocab.CapBase).Kind(OpaqueBlock); ok {
		t.Error("CapBase-only schema must not declare OpaqueBlock")
	}

	// Link mark is present in both CapsIn and CapsMarkdown, absent in CapProse-only.
	if _, ok := inS.Mark(Link); !ok {
		t.Error("CapsIn missing Link mark")
	}
	if _, ok := mdS.Mark(Link); !ok {
		t.Error("CapsMarkdown missing Link mark")
	}
	if _, ok := SchemaFor(vocab.CapProse).Mark(Link); ok {
		t.Error("CapProse-only schema must not declare Link mark")
	}

	// FieldDelim on Emphasis/Strong: ON in CapsMarkdown, OFF in CapsIn.
	hasField := func(fields []doc.FieldSpec, num uint16) bool {
		for _, f := range fields {
			if f.Num == num {
				return true
			}
		}
		return false
	}
	for _, mk := range []doc.MarkKind{Emphasis, Strong} {
		mdSpec, _ := mdS.Mark(mk)
		inSpec, _ := inS.Mark(mk)
		if !hasField(mdSpec.Fields, FieldDelim) {
			t.Errorf("CapsMarkdown mark %d missing FieldDelim", mk)
		}
		if hasField(inSpec.Fields, FieldDelim) {
			t.Errorf("CapsIn mark %d must not declare FieldDelim", mk)
		}
	}

	// FieldAnchor on flow blocks and items: ON in CapsIn, OFF in CapsMarkdown.
	for _, k := range []doc.Kind{Paragraph, Heading, Quote, List, Item, Code, Math, Divider, Figure, Table, OpaqueBlock} {
		inSpec, _ := inS.Kind(k)
		mdSpec, _ := mdS.Kind(k)
		if !hasField(inSpec.Fields, FieldAnchor) {
			t.Errorf("CapsIn flow block %d missing FieldAnchor", k)
		}
		if hasField(mdSpec.Fields, FieldAnchor) {
			t.Errorf("CapsMarkdown flow block %d must not declare FieldAnchor", k)
		}
	}

	// DialectTypst: valid in CapsIn, rejected in CapsMarkdown.
	typstMath := doc.NewNode(Math, MathDialectAttrs(DialectTypst), doc.InlineSlot(doc.TextItem("x^2", nil)))
	if _, err := snapWith(inS, doc.NewInterner(), typstMath); err != nil {
		t.Fatalf("CapsIn rejected Typst math block: %v", err)
	}
	if _, err := snapWith(mdS, doc.NewInterner(), typstMath); err == nil {
		t.Fatal("CapsMarkdown must reject DialectTypst math block")
	}
}

func TestNewKindsValidationAndRoles(t *testing.T) {
	t.Parallel()

	s := Schema()
	interner := doc.NewInterner()

	linkMarks := interner.Intern([]doc.Mark{
		{
			Kind: Link,
			Attrs: doc.MakeAttrs(
				doc.Field{Num: FieldURL, Value: doc.Text("https://example.com")},
				doc.Field{Num: FieldTitle, Value: doc.Text("Example")},
				doc.Field{Num: FieldRefStyle, Value: doc.Int(int64(LinkRefFull))},
				doc.Field{Num: FieldRefLabel, Value: doc.Text("ex")},
			),
		},
		{
			Kind:  Emphasis,
			Attrs: doc.MakeAttrs(doc.Field{Num: FieldDelim, Value: doc.Int('_')}),
		},
	})

	metaNode := doc.NewNode(Meta, doc.MakeAttrs(doc.Field{
		Num: FieldMetaEntries,
		Value: doc.List(
			doc.MakeAttrs(
				doc.Field{Num: FieldMetaKey, Value: doc.Text("title")},
				doc.Field{Num: FieldMetaValue, Value: doc.Text("Beta Spec")},
			),
		),
	}))
	opaqueBlock := doc.NewNode(OpaqueBlock, doc.MakeAttrs(
		doc.Field{Num: FieldFlavor, Value: doc.Text("html")},
		doc.Field{Num: FieldAnchor, Value: doc.Text("blk-1")},
	), doc.InlineSlot(doc.TextItem("<div>hi</div>", nil)))
	opaqueInline := doc.NewNode(OpaqueInline, doc.MakeAttrs(
		doc.Field{Num: FieldFlavor, Value: doc.Text("html")},
		doc.Field{Num: FieldRaw, Value: doc.Text("<br/>")},
	), doc.InlineSlot(doc.TextItem("<br/>", nil)))
	extInline := doc.NewNode(ExtInline, doc.MakeAttrs(
		doc.Field{Num: FieldFlavor, Value: doc.Text("ruby")},
		doc.Field{Num: FieldArgs, Value: doc.Text("かんじ")},
	), doc.InlineSlot(doc.TextItem("漢字", nil)))
	linkedCodeMarks := interner.Intern([]doc.Mark{
		{
			Kind:  Link,
			Attrs: doc.MakeAttrs(doc.Field{Num: FieldURL, Value: doc.Text("https://example.com/code")}),
		},
		{Kind: CodeMark},
	})
	paraNode := doc.NewNode(Paragraph, doc.MakeAttrs(
		doc.Field{Num: FieldAnchor, Value: doc.Text("p-1")},
	), doc.InlineSlot(
		doc.TextItem("see ", nil),
		doc.TextItem("link", linkMarks),
		doc.TextItem("code", linkedCodeMarks),
		doc.NodeItem(opaqueInline),
		doc.NodeItem(extInline),
	))
	commentNode := doc.NewNode(Comment, doc.MakeAttrs(
		doc.Field{Num: FieldAuthor, Value: doc.Text("alice")},
		doc.Field{Num: FieldFlavor, Value: doc.Text("note")},
		doc.Field{Num: FieldAnchor, Value: doc.Text("c-1")},
	), doc.BlockSlot(NewParagraph(doc.TextItem("draft note", nil))))

	snap, err := snapWith(s, interner, metaNode, opaqueBlock, paraNode, commentNode)
	if err != nil {
		t.Fatalf("snapshot validation failed for new kinds: %v", err)
	}

	// Verify exact roles on every new kind.
	wantRoles := map[doc.Kind][]vocab.RoleID{
		OpaqueBlock:  {vocab.RoleLeavable.ID, vocab.RoleStructure.ID},
		Meta:         {vocab.RoleStructure.ID},
		OpaqueInline: {vocab.RoleStructure.ID},
		ExtInline:    {vocab.RoleLeavable.ID, vocab.RoleStructure.ID},
		Comment:      {vocab.RoleStructure.ID},
	}
	for k, want := range wantRoles {
		got := Profile.Roles(k)
		if !slices.Equal(got, want) {
			t.Errorf("Roles(%s) = %v, want %v", s.KindName(k), got, want)
		}
	}

	// Verify Role implementations resolve cleanly on live snapshot nodes.
	ob := snap.Root().Slot(0).Child(1)
	if _, ok := Profile.Role(snap, ob, vocab.RoleLeavable.ID); !ok {
		t.Fatal("OpaqueBlock must provide RoleLeavable")
	}
	if _, ok := Profile.Role(snap, ob, vocab.RoleStructure.ID); !ok {
		t.Fatal("OpaqueBlock must provide RoleStructure")
	}
	// OpaqueInline must NOT provide RoleLeavable, only RoleStructure.
	p := snap.Root().Slot(0).Child(2)
	oi := p.Slot(0).Content().Slice(0, p.Slot(0).Len())[3].Node
	if _, ok := Profile.Role(snap, oi, vocab.RoleLeavable.ID); ok {
		t.Fatal("OpaqueInline must not provide RoleLeavable")
	}
	if _, ok := Profile.Role(snap, oi, vocab.RoleStructure.ID); !ok {
		t.Fatal("OpaqueInline must provide RoleStructure")
	}
	ei := p.Slot(0).Content().Slice(0, p.Slot(0).Len())[4].Node
	if _, ok := Profile.Role(snap, ei, vocab.RoleLeavable.ID); !ok {
		t.Fatal("ExtInline must provide RoleLeavable")
	}
	if _, ok := Profile.Role(snap, ei, vocab.RoleStructure.ID); !ok {
		t.Fatal("ExtInline must provide RoleStructure")
	}
	cm := snap.Root().Slot(0).Child(3)
	if _, ok := Profile.Role(snap, cm, vocab.RoleStructure.ID); !ok {
		t.Fatal("Comment must provide RoleStructure")
	}
	// Meta must NOT be accepted inside Quote.
	badQuote := doc.NewNode(Quote, doc.Attrs{}, doc.BlockSlot(metaNode))
	if _, err := snapWith(s, interner, badQuote); err == nil {
		t.Fatal("Quote must reject Meta block")
	}
}

type calloutRoles struct{ kind doc.Kind }

func (cr calloutRoles) Roles(k doc.Kind) []vocab.RoleID {
	if k == cr.kind {
		return []vocab.RoleID{vocab.RoleStructure.ID}
	}
	return nil
}

func (cr calloutRoles) Role(r doc.Reader, n *doc.Node, role vocab.RoleID) (any, bool) {
	return nil, false
}

func TestKindBundleExtensibility(t *testing.T) {
	t.Parallel()

	const calloutKind doc.Kind = 100
	const fieldTone uint16 = 1

	bundle := KindBundle{
		ID:  "test.callout",
		Cap: vocab.CapExtBlocks,
		Kinds: []doc.KindSpec{
			{
				Kind:      calloutKind,
				Name:      "callout",
				Placement: doc.PlaceBlock,
				Slots: []doc.SlotSpec{{
					Name:   "body",
					Blocks: true,
					Accepts: func(k doc.Kind) bool {
						return k == Paragraph || k == Heading || k == List || k == Quote
					},
				}},
				Fields: []doc.FieldSpec{
					{Num: fieldTone, Name: "tone", Default: doc.Text("note"), Valid: isText},
				},
			},
		},
		FlowKinds: []doc.Kind{calloutKind},
		Roles:     calloutRoles{kind: calloutKind},
	}

	// Enabled under CapsIn (which has CapExtBlocks), absent under CapsMarkdown.
	inProfile := ProfileFor(vocab.CapsIn, bundle)
	mdProfile := ProfileFor(vocab.CapsMarkdown, bundle)

	if _, ok := mdProfile.Schema().Kind(calloutKind); ok {
		t.Fatal("callout KindBundle must not register when CapExtBlocks is off")
	}
	spec, ok := inProfile.Schema().Kind(calloutKind)
	if !ok {
		t.Fatal("callout KindBundle did not register under CapsIn")
	}
	// Because calloutKind is in FlowKinds and CapsIn has CapBlockAnchors, FieldAnchor is auto-attached.
	hasAnchor := false
	for _, f := range spec.Fields {
		if f.Num == FieldAnchor {
			hasAnchor = true
		}
	}
	if !hasAnchor {
		t.Fatal("custom FlowKind should inherit FieldAnchor when CapBlockAnchors is enabled")
	}

	// Build and validate a snapshot with a top-level callout and a callout nested inside a Quote.
	callout1 := doc.NewNode(calloutKind, doc.MakeAttrs(
		doc.Field{Num: fieldTone, Value: doc.Text("warning")},
		doc.Field{Num: FieldAnchor, Value: doc.Text("call-1")},
	), doc.BlockSlot(NewParagraph(doc.TextItem("Watch out!", nil))))
	callout2 := doc.NewNode(calloutKind, doc.Attrs{}, doc.BlockSlot(NewParagraph(doc.TextItem("Nested", nil))))
	quote := doc.NewNode(Quote, doc.Attrs{}, doc.BlockSlot(callout2))
	snap, err := snapWith(inProfile.Schema(), doc.NewInterner(), callout1, quote)
	if err != nil {
		t.Fatalf("snapshot with custom KindBundle failed validation: %v", err)
	}

	// Verify RoleStructure dispatch works via ProfileFor without any edits to doc/vocab/policy/present/engine.
	c1 := snap.Root().Slot(0).Child(0)
	if !slices.Contains(inProfile.Roles(calloutKind), vocab.RoleStructure.ID) {
		t.Fatalf("expected RoleStructure on custom callout kind, got %v", inProfile.Roles(calloutKind))
	}
	if _, ok := inProfile.Role(snap, c1, vocab.RoleStructure.ID); !ok {
		t.Fatal("expected RoleStructure implementation on custom callout node")
	}
	// Verify Contain opens custom container blocks automatically.
	pres, ok := inProfile.(vocab.Presentation)
	if !ok {
		t.Fatal("ProfileFor must implement vocab.Presentation")
	}
	contained := pres.Contain(snap, c1, Container{})
	if !contained.Open || contained.Unit {
		t.Fatalf("expected custom container block to open its children, got %+v", contained)
	}
}
