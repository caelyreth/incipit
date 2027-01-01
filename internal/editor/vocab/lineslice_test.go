package vocab

import (
	"strings"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
)

func TestBuildLineSliceProseMask(t *testing.T) {
	t.Parallel()

	const (
		kPage    doc.Kind     = 1
		kPara    doc.Kind     = 2
		kFormula doc.Kind     = 3
		mEm      doc.MarkKind = 1
		mCode    doc.MarkKind = 2
	)
	s, err := doc.NewSchema(kPage, []doc.KindSpec{
		{Kind: kPage, Name: "page", Placement: doc.PlaceRoot, Slots: []doc.SlotSpec{{Name: "b", Blocks: true, Accepts: func(k doc.Kind) bool { return k == kPara }}}},
		{Kind: kPara, Name: "para", Placement: doc.PlaceBlock, Plain: true, Slots: []doc.SlotSpec{{Name: "t", Lines: true, Marks: func(doc.MarkKind) bool { return true }, Accepts: func(k doc.Kind) bool { return k == kFormula }}}},
		{Kind: kFormula, Name: "formula", Placement: doc.PlaceInline, Object: true, Slots: []doc.SlotSpec{{Name: "s", Literal: true}}},
	}, []doc.MarkSpec{
		{Kind: mEm, Name: "em"},
		{Kind: mCode, Name: "code", Literal: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	interner := doc.NewInterner()
	em := interner.Intern([]doc.Mark{{Kind: mEm}})
	code := interner.Intern([]doc.Mark{{Kind: mCode}})
	fn := doc.NewNode(kFormula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("x", nil)))

	// Construct >130 bytes to exercise multi-word 64-bit mask spans.
	longProse := strings.Repeat("a", 70)
	in := doc.NewInline(
		doc.TextItem(longProse, nil),
		doc.TextItem("code", code),
		doc.NodeItem(fn),
		doc.TextItem("em", em),
		doc.TextItem(strings.Repeat("z", 65), nil),
	)

	ls := BuildLineSlice(s, in, 0, in.Len(), false)
	if len(ls.Raw) != in.Len() {
		t.Fatalf("Raw len = %d, want %d", len(ls.Raw), in.Len())
	}
	for i := range len(ls.Raw) {
		want := !(i >= 70 && i < 75) // [70,74) is code, 74 is formula node
		if got := ls.IsProse(i); got != want {
			t.Fatalf("IsProse(%d) = %v, want %v", i, got, want)
		}
	}
	if ls.IsProse(-1) || ls.IsProse(len(ls.Raw)) {
		t.Fatal("out-of-bounds IsProse must be false")
	}

	// Literal slot masks every byte to non-prose.
	lit := BuildLineSlice(s, in, 0, in.Len(), true)
	if lit.Raw != ls.Raw || lit.ProseMask != nil || lit.IsProse(0) {
		t.Fatalf("literal slot LineSlice = %+v, want nil ProseMask", lit)
	}
}
