package profile

import (
	"slices"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestEmptyPageWithSchema(t *testing.T) {
	t.Parallel()
	mdSchema := SchemaFor(vocab.CapsMarkdown)
	snap, err := EmptyPageWithSchema(mdSchema, 1, 99, doc.NewInterner())
	if err != nil {
		t.Fatalf("EmptyPageWithSchema failed: %v", err)
	}
	if snap.Schema() != mdSchema {
		t.Fatal("snapshot did not preserve custom schema")
	}
	if snap.Root().Slot(0).Len() != 1 || snap.Root().Slot(0).Child(0).Kind() != Paragraph {
		t.Fatalf("expected 1 empty paragraph, got %v", snap.Root().Slot(0).Len())
	}

	// Nil schema falls back to default Schema().
	defSnap, err := EmptyPageWithSchema(nil, 1, 99, doc.NewInterner())
	if err != nil {
		t.Fatalf("EmptyPageWithSchema(nil) failed: %v", err)
	}
	if defSnap.Schema() != Schema() {
		t.Fatal("nil schema did not fall back to default Schema()")
	}
}

func TestTaskAnchor(t *testing.T) {
	t.Parallel()
	anchored := doc.NewNode(Item, doc.MakeAttrs(
		doc.Field{Num: FieldTask, Value: doc.Int(int64(TaskOpen))},
		doc.Field{Num: FieldAnchor, Value: doc.Text("todo-1")},
	), doc.InlineSlot(), doc.BlockSlot())
	if got := TaskAnchor(anchored, []int{0, 2, 0, 1}); got != "#todo-1" {
		t.Fatalf("got %q, want #todo-1", got)
	}

	plain := doc.NewNode(Item, doc.MakeAttrs(
		doc.Field{Num: FieldTask, Value: doc.Int(int64(TaskDone))},
	), doc.InlineSlot(), doc.BlockSlot())
	if got := TaskAnchor(plain, []int{0, 2, 0, 1}); got != "0.2.0.1" {
		t.Fatalf("got %q, want 0.2.0.1", got)
	}
	if got := TaskAnchor(nil, []int{0, 3}); got != "0.3" {
		t.Fatalf("got %q, want 0.3", got)
	}
	if got := TaskAnchor(plain, nil); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestStructuralAddressResolveAndFindByAnchor(t *testing.T) {
	t.Parallel()
	anchoredPara := doc.NewNode(Paragraph,
		doc.MakeAttrs(doc.Field{Num: FieldAnchor, Value: doc.Text("sec-a")}),
		doc.InlineSlot(doc.TextItem("anchored", nil)),
	)
	formula := doc.NewNode(Formula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("x^2", nil)))
	withInline := doc.NewNode(Paragraph, doc.Attrs{}, doc.InlineSlot(
		doc.TextItem("see ", nil),
		doc.NodeItem(formula),
	))
	quote := doc.NewNode(Quote, doc.Attrs{}, doc.BlockSlot(anchoredPara, withInline))
	snap := page(t, para("intro"), quote)

	// Root itself.
	rootPath, rootAnchor, ok := StructuralAddress(snap, snap.Root().ID())
	if !ok || !slices.Equal(rootPath, []int{0}) || rootAnchor != "" {
		t.Fatalf("root address = (%v, %q, %v)", rootPath, rootAnchor, ok)
	}
	if got, ok := ResolveNode(snap.Root(), rootPath, rootAnchor); !ok || got.ID() != snap.Root().ID() {
		t.Fatalf("ResolveNode(root) = (%v, %v)", got, ok)
	}

	// Anchored nested block.
	qNode := snap.Root().Slot(0).Child(1)
	pAnch := qNode.Slot(0).Child(0)
	path, anchor, ok := StructuralAddress(snap, pAnch.ID())
	if !ok || !slices.Equal(path, []int{0, 0, 1, 0, 0}) || anchor != "sec-a" {
		t.Fatalf("anchored address = (%v, %q, %v)", path, anchor, ok)
	}

	// Resolve prefers anchor even when structural path moved or is stale.
	if got, ok := ResolveNode(snap.Root(), []int{0, 0, 0}, "sec-a"); !ok || got.ID() != pAnch.ID() {
		t.Fatalf("ResolveNode did not prefer anchor: got %v ok=%v want %v", got, ok, pAnch.ID())
	}
	// Resolve falls back to path when anchor is missing.
	if got, ok := ResolveNode(snap.Root(), path, "nonexistent"); !ok || got.ID() != pAnch.ID() {
		t.Fatalf("ResolveNode did not fall back to path: got %v ok=%v want %v", got, ok, pAnch.ID())
	}

	// Inline node addressing (formula at byte offset 4 inside quote->child 1->slot 0).
	pInline := qNode.Slot(0).Child(1)
	it, _, _ := pInline.Slot(0).Content().ItemAt(4)
	fPath, fAnchor, ok := StructuralAddress(snap, it.Node.ID())
	if !ok || !slices.Equal(fPath, []int{0, 0, 1, 0, 1, 0, 4}) || fAnchor != "" {
		t.Fatalf("formula address = (%v, %q, %v)", fPath, fAnchor, ok)
	}
	if got, ok := ResolveNode(snap.Root(), fPath, fAnchor); !ok || got.ID() != it.Node.ID() {
		t.Fatalf("ResolveNode(formula) = (%v, %v), want %v", got, ok, it.Node.ID())
	}

	// FindByAnchor negative & nil cases.
	if _, ok := FindByAnchor(snap.Root(), "missing"); ok {
		t.Fatal("expected missing anchor to return false")
	}
	if _, ok := FindByAnchor(nil, "sec-a"); ok {
		t.Fatal("expected nil root to return false")
	}
	if _, _, ok := StructuralAddress(nil, 1); ok {
		t.Fatal("expected nil reader to return false")
	}
	if _, ok := ResolveNode(snap.Root(), []int{1, 0, 0}, ""); ok {
		t.Fatal("expected invalid root path to return false")
	}
}
