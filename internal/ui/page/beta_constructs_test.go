package page

import (
	"strings"
	"testing"
	"time"

	"ekesti.dev/etch/sys/input"
	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

func newBetaElement(t *testing.T, caps vocab.CapabilitySet, blocks ...*doc.Node) (*Element, *pageTester) {
	t.Helper()
	bundle, err := manifest.Compile(caps, nil, true)
	if err != nil {
		t.Fatalf("manifest.Compile: %v", err)
	}
	marks := doc.NewInterner()
	bare, err := doc.NewSnapshot(bundle.Schema, marks, doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 99)
	if err != nil {
		t.Fatalf("NewSnapshot: %v", err)
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: 1, Nodes: blocks}); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	snap, err := tx.Commit()
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	ed := NewEditor(engine.New(snap, bundle.Program, engine.Options{}), 1)
	fakeClipboard(ed)
	t.Cleanup(ed.Close)
	el := NewElement(ed)
	el.Theme = theme.DefaultSettings().Semantic()
	el.Prose = theme.DefaultSettings().Prose()
	tt := newTester(t, el.View, 900, 600)
	tt.Frame()
	return el, tt
}

func TestOpaqueBlockAlwaysVisibleAndEditable(t *testing.T) {
	t.Parallel()
	ob := doc.NewNode(profile.OpaqueBlock, doc.MakeAttrs(
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text("html")},
		doc.Field{Num: profile.FieldInfo, Value: doc.Text("banner")},
	), doc.InlineSlot(doc.TextItem("<div>raw html</div>", nil)))
	para := profile.NewParagraph(doc.TextItem("After paragraph", nil))

	el, tt := newBetaElement(t, vocab.CapsIn, ob, para)

	// Place caret in the trailing paragraph so OpaqueBlock is NOT held/selected.
	pl := el.Editor.layout
	if len(pl.units) != 2 {
		t.Fatalf("units = %d, want 2", len(pl.units))
	}
	paraUnit := pl.units[1]
	el.Editor.Do(vocab.Place{Stop: paraUnit.surfaces[0].stopAt(0).caret()}, time.Unix(200, 0))
	tt.Frame()

	obUnit := el.Editor.layout.units[0]
	if obUnit.pres.Kind != profile.OpaqueBlock {
		t.Fatalf("unit 0 kind = %v, want OpaqueBlock", obUnit.pres.Kind)
	}
	if len(obUnit.surfaces) != 1 || !obUnit.surfaces[0].shown {
		t.Fatalf("unselected OpaqueBlock surface shown = %v, want true (must never be invisible)", len(obUnit.surfaces) > 0 && obUnit.surfaces[0].shown)
	}
	if obUnit.h <= opaqueHeaderH(el.Editor.metrics) {
		t.Fatalf("OpaqueBlock height = %v, want > header height", obUnit.h)
	}

	// Click inside OpaqueBlock body and type text directly.
	s := obUnit.surfaces[0]
	ox, oy := obUnit.origin(s)
	tt.ClickAt(el.column+ox+4, el.Top+oy+s.h/2-el.offset())
	tt.Type("!")
	tt.Frame()

	n, ok := el.Editor.Engine.Snapshot().Node(obUnit.pres.Unit)
	if !ok || !strings.Contains(n.Text(), "!") {
		t.Fatalf("OpaqueBlock text after direct edit = %q (ok=%v), want '!' inserted", n.Text(), ok)
	}

	// Verify flavor labels across built-in and unknown future flavors.
	for flavor, want := range map[string]string{
		"html":        "HTML",
		"frontmatter": "Frontmatter",
		"refdef":      "Reference",
		"footnote":    "Footnote",
		"raw":         "Raw",
		"callout":     "/callout",
	} {
		node := doc.NewNode(profile.OpaqueBlock, doc.MakeAttrs(
			doc.Field{Num: profile.FieldFlavor, Value: doc.Text(flavor)},
		), doc.InlineSlot())
		if got := opaqueBlockLabel(node); got != want {
			t.Errorf("opaqueBlockLabel(%q) = %q, want %q", flavor, got, want)
		}
	}
	tt.AssertNoDevWarnings(t)
}

func TestOpaqueInlineChipDisplayAndSelectable(t *testing.T) {
	t.Parallel()
	oi := doc.NewNode(profile.OpaqueInline, doc.MakeAttrs(
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text("html")},
		doc.Field{Num: profile.FieldRaw, Value: doc.Text("<br/>")},
	), doc.InlineSlot())
	para := profile.NewParagraph(
		doc.TextItem("Before ", nil),
		doc.NodeItem(oi),
		doc.TextItem(" after", nil),
	)

	el, tt := newBetaElement(t, vocab.CapsMarkdown, para)
	u := el.Editor.layout.units[0]
	s := u.surfaces[0]
	var boxIdx = -1
	for i, sg := range s.segs {
		if sg.kind == segBox && sg.node != nil && sg.node.Kind() == profile.OpaqueInline {
			boxIdx = i
			if sg.text != "<br/>" {
				t.Fatalf("OpaqueInline seg.text = %q, want %q", sg.text, "<br/>")
			}
			if sg.inline == nil {
				t.Fatal("OpaqueInline seg.inline is nil")
			}
			break
		}
	}
	if boxIdx < 0 {
		t.Fatal("OpaqueInline segBox not found")
	}
	rect, ok := s.objectRect(boxIdx)
	if !ok || rect.W <= 0 || rect.H <= 0 {
		t.Fatalf("OpaqueInline objectRect = (%v, %v), want positive size", rect, ok)
	}
	ox, oy := u.origin(s)
	tt.ClickAt(el.column+ox+rect.X+rect.W/2, el.Top+oy+rect.Y+rect.H/2-el.offset())
	tt.Frame()
	if sel := el.Editor.Selection(); sel.Kind != doc.SelectNode || sel.Node != s.segs[boxIdx].node.ID() {
		t.Fatalf("clicking OpaqueInline chip selected %+v, want SelectNode(%v)", sel, s.segs[boxIdx].node.ID())
	}

	// Deleting selected OpaqueInline removes it cleanly without corrupting surrounding text.
	tt.Key(0, input.KeyBackspace)
	tt.Frame()
	got := el.Editor.Engine.Snapshot().Root().Slot(0).Child(0).Text()
	if got != "Before  after" {
		t.Fatalf("paragraph text after deleting OpaqueInline = %q, want %q", got, "Before  after")
	}
	tt.AssertNoDevWarnings(t)
}

func TestExtInlineChipAndCardEditing(t *testing.T) {
	t.Parallel()
	ext := doc.NewNode(profile.ExtInline, doc.MakeAttrs(
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text("ruby")},
		doc.Field{Num: profile.FieldArgs, Value: doc.Text("kanji")},
	), doc.InlineSlot(doc.TextItem("漢字", nil)))
	para := profile.NewParagraph(
		doc.TextItem("Read ", nil),
		doc.NodeItem(ext),
		doc.TextItem(" aloud", nil),
	)

	el, tt := newBetaElement(t, vocab.CapsIn, para)
	u := el.Editor.layout.units[0]
	s := u.surfaces[0]
	boxIdx := -1
	var extID doc.ID
	for i, sg := range s.segs {
		if sg.kind == segBox && sg.node != nil && sg.node.Kind() == profile.ExtInline {
			boxIdx = i
			extID = sg.node.ID()
			if sg.inline == nil || sg.segFace == nil || sg.ext == nil {
				t.Fatal("ExtInline missing inline renderer or extChip layout")
			}
			break
		}
	}
	if boxIdx < 0 {
		t.Fatal("ExtInline segBox not found")
	}
	rect, ok := s.objectRect(boxIdx)
	if !ok || rect.W <= 0 {
		t.Fatalf("ExtInline objectRect = (%v, %v)", rect, ok)
	}
	ox, oy := u.origin(s)
	tt.ClickAt(el.column+ox+rect.X+rect.W/2, el.Top+oy+rect.Y+rect.H/2-el.offset())
	tt.Advance(200 * time.Millisecond)
	tt.Frame()

	u = el.Editor.layout.units[0]
	var card *surfaceLayout
	for _, sf := range u.surfaces {
		if sf.card && sf.anchor == extID {
			card = sf
			break
		}
	}
	if card == nil || !card.shown {
		t.Fatalf("clicking ExtInline did not open its rich-text card: %+v", card)
	}

	// Click inside the open card and type to edit the ExtInline text.
	cx, cy := u.origin(card)
	tt.ClickAt(el.column+cx+card.w/2, el.Top+cy+card.h/2-el.offset())
	tt.Type("語")
	tt.Frame()
	n, ok := el.Editor.Engine.Snapshot().Node(extID)
	if !ok || !strings.Contains(n.Text(), "語") {
		t.Fatalf("ExtInline text after card edit = %q (ok=%v), want '語' present", n.Text(), ok)
	}
	if nodeAttrText(n, profile.FieldFlavor) != "ruby" || nodeAttrText(n, profile.FieldArgs) != "kanji" {
		t.Fatalf("ExtInline attrs lost after edit: flavor=%q args=%q", nodeAttrText(n, profile.FieldFlavor), nodeAttrText(n, profile.FieldArgs))
	}
	tt.AssertNoDevWarnings(t)
}

func TestMetaCardLayoutAndCollapseToggle(t *testing.T) {
	t.Parallel()
	entries := doc.List(
		doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("title")},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text("Chapter One")},
		),
		doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("author")},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text("Ada")},
		),
		doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("status")},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text("draft")},
		),
	)
	meta := doc.NewNode(profile.Meta, doc.MakeAttrs(
		doc.Field{Num: profile.FieldMetaEntries, Value: entries},
	))
	para := profile.NewParagraph(doc.TextItem("Body prose", nil))

	el, tt := newBetaElement(t, vocab.CapsIn, meta, para)
	u := el.Editor.layout.units[0]
	if u.meta == nil {
		t.Fatal("Meta unit has nil metaLayout (fell back to ruleKind?)")
	}
	if u.meta.collapsed || len(u.meta.rows) != 3 {
		t.Fatalf("Meta initial state: collapsed=%v rows=%d, want expanded with 3 rows", u.meta.collapsed, len(u.meta.rows))
	}
	expandedH := u.h
	if expandedH <= u.meta.hdrH {
		t.Fatalf("expanded Meta height %v <= header %v", expandedH, u.meta.hdrH)
	}

	// Click Meta header bar to collapse.
	hx := el.column + u.x + u.box.X + u.box.W/2
	hy := el.Top + u.y + u.meta.hdrH/2 - el.offset()
	tt.ClickAt(hx, hy)
	tt.Advance(500 * time.Millisecond)
	tt.Frame()

	u = el.Editor.layout.units[0]
	if !u.meta.collapsed || u.h >= expandedH {
		t.Fatalf("after collapse click: collapsed=%v h=%v (was %v)", u.meta.collapsed, u.h, expandedH)
	}

	// Click header again to expand.
	tt.ClickAt(hx, hy)
	tt.Advance(500 * time.Millisecond)
	tt.Frame()

	u = el.Editor.layout.units[0]
	if u.meta.collapsed || u.h != expandedH {
		t.Fatalf("after expand click: collapsed=%v h=%v (want %v)", u.meta.collapsed, u.h, expandedH)
	}
	tt.AssertNoDevWarnings(t)
}

func TestCommentWritingOnlyStylingAndContainer(t *testing.T) {
	t.Parallel()
	before := profile.NewParagraph(doc.TextItem("Public before", nil))
	noteBody := profile.NewParagraph(doc.TextItem("Private scratch note", nil))
	comment := doc.NewNode(profile.Comment, doc.MakeAttrs(
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text("scratch")},
		doc.Field{Num: profile.FieldAuthor, Value: doc.Text("alice")},
	), doc.BlockSlot(noteBody))
	after := profile.NewParagraph(doc.TextItem("Public after", nil))

	el, tt := newBetaElement(t, vocab.CapsIn, before, comment, after)
	pl := el.Editor.layout
	if len(pl.units) != 3 {
		t.Fatalf("units = %d, want 3", len(pl.units))
	}
	uNote := pl.units[1]
	ctx := profile.ContainerOf(uNote.pres.Context)
	if ctx.Comments != 1 || ctx.CommentFlavor != "scratch" || ctx.CommentAuthor != "alice" {
		t.Fatalf("comment Container = %+v, want Comments=1 flavor=scratch author=alice", ctx)
	}
	if uNote.pres.Group != profile.GroupComment {
		t.Fatalf("comment paragraph group = %v, want GroupComment", uNote.pres.Group)
	}
	if uNote.pres.Role != "note" {
		t.Fatalf("comment paragraph role = %q, want note", uNote.pres.Role)
	}
	if uNote.x <= pl.units[0].x {
		t.Fatalf("comment indent x=%v should be > normal paragraph x=%v", uNote.x, pl.units[0].x)
	}
	st := el.Editor.theme.Resolve([]vocab.Group{uNote.pres.Group})
	if !st.Italic {
		t.Fatal("GroupComment style should be italic")
	}
	if role, desc := accessRole(uNote.pres); role != input.RoleText || desc == "" {
		t.Fatalf("accessRole(note) = (%v, %q), want RoleText with localized description", role, desc)
	}
	tt.AssertNoDevWarnings(t)
}
