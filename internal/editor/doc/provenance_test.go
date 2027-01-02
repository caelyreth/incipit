package doc

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func attachTestProvenance(t testing.TB, snap *Snapshot, raw string) (*Snapshot, *SourceFile) {
	t.Helper()
	file := &SourceFile{Bytes: []byte(raw)}
	entries := map[ID]Provenance{
		snap.Root().ID(): {
			Raw: SourceSlice{File: file, Start: 0, End: uint32(len(raw))},
		},
	}
	var off uint32
	for i := 0; i < snap.Root().Slot(0).Len(); i++ {
		n := snap.Root().Slot(0).Child(i)
		txt := n.Text()
		idx := bytes.Index(file.Bytes[off:], []byte(txt))
		if idx < 0 {
			t.Fatalf("text %q not found in raw %q from %d", txt, raw, off)
		}
		start := off + uint32(idx)
		end := start + uint32(len(txt))
		var lead SourceSlice
		if start > off {
			lead = SourceSlice{File: file, Start: off, End: start}
		}
		entries[n.ID()] = Provenance{
			Raw:        SourceSlice{File: file, Start: start, End: end},
			LeadTrivia: lead,
			OrigPrefix: "> ",
			Style:      StyleToken{Variant: 1, Delim: '*', FenceLen: 3, Indent: 2, Flags: 1},
		}
		off = end
	}
	return snap.WithProvenance(file, entries), file
}

func TestWithProvenancePreservesNodePointers(t *testing.T) {
	base := newPage(t, "first", "second", "third")
	p0, p1, p2 := child(base, 0), child(base, 1), child(base, 2)
	root := base.Root()
	shape := base.Shape()

	s1, f1 := attachTestProvenance(t, base, "first\n\nsecond\n\nthird")
	if s1.SourceFile() != f1 {
		t.Fatal("SourceFile mismatch")
	}
	if s1.Root() != root || s1.Shape() != shape {
		t.Fatal("WithProvenance mutated Root or Shape pointer")
	}
	if child(s1, 0) != p0 || child(s1, 1) != p1 || child(s1, 2) != p2 {
		t.Fatal("WithProvenance mutated child *Node pointers")
	}

	// Simulate post-autosave compaction onto a fresh SourceFile.
	f2 := &SourceFile{Bytes: []byte("first\n\nsecond\n\nthird\n")}
	s2 := s1.WithProvenance(f2, map[ID]Provenance{
		p0.ID(): {Raw: SourceSlice{File: f2, Start: 0, End: 5}},
		p1.ID(): {Raw: SourceSlice{File: f2, Start: 7, End: 13}},
	})
	if s2.Root() != root || s2.Shape() != shape || child(s2, 0) != p0 || child(s2, 1) != p1 || child(s2, 2) != p2 {
		t.Fatal("post-autosave WithProvenance compaction changed *Node or *Shape pointers")
	}
	// Original snapshot s1 stays immutable.
	if s1.SourceFile() != f1 {
		t.Fatal("original snapshot SourceFile mutated")
	}
	if prov, ok := s2.Provenance(p1.ID()); !ok || string(prov.Raw.Bytes()) != "second" {
		t.Fatalf("unexpected p1 provenance: ok=%v bytes=%q", ok, prov.Raw.Bytes())
	}
	if _, ok := s2.Provenance(p2.ID()); ok {
		t.Fatal("expected p2 absent after compaction map omitted it")
	}
}

func TestEditClearsRawOnTouchedAndAncestorsOnly(t *testing.T) {
	base := newPage(t, "alpha", "beta", "gamma")
	snap, _ := attachTestProvenance(t, base, "alpha\n\nbeta\n\ngamma")
	p0, p1, p2 := child(snap, 0).ID(), child(snap, 1).ID(), child(snap, 2).ID()

	tx := snap.Begin(Origin{Class: OriginTyping})
	if err := tx.Apply(EditText{At: SlotRef{Node: p1}, From: 4, To: 4, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	next, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}

	// Touched node p1 and ancestor root have Raw cleared, while Style/trivia/OrigPrefix stay intact.
	prov1, ok := next.Provenance(p1)
	if !ok || prov1.Raw.Valid() {
		t.Fatalf("expected p1 Raw cleared, got ok=%v raw=%v", ok, prov1.Raw)
	}
	if prov1.Style.Delim != '*' || prov1.OrigPrefix != "> " || !prov1.LeadTrivia.Valid() || string(prov1.LeadTrivia.Bytes()) != "\n\n" {
		t.Fatalf("expected p1 Style/OrigPrefix/LeadTrivia preserved, got %+v", prov1)
	}
	if provRoot, ok := next.Provenance(next.Root().ID()); !ok || provRoot.Raw.Valid() {
		t.Fatalf("expected root Raw cleared, got ok=%v raw=%v", ok, provRoot.Raw)
	}

	// Untouched siblings p0 and p2 keep their exact Raw slices.
	if prov0, ok := next.Provenance(p0); !ok || !prov0.Raw.Valid() || string(prov0.Raw.Bytes()) != "alpha" {
		t.Fatalf("expected sibling p0 Raw intact, got %+v", prov0)
	}
	if prov2, ok := next.Provenance(p2); !ok || !prov2.Raw.Valid() || string(prov2.Raw.Bytes()) != "gamma" {
		t.Fatalf("expected sibling p2 Raw intact, got %+v", prov2)
	}

	// Move preserves the moved node's own Raw & OrigPrefix while dirtying parents.
	txMove := snap.Begin(Origin{Class: OriginCommand})
	if err := txMove.Apply(Move{ID: p2, Parent: snap.Root().ID(), Slot: 0, Index: 0}); err != nil {
		t.Fatal(err)
	}
	moved, err := txMove.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if prov2, ok := moved.Provenance(p2); !ok || !prov2.Raw.Valid() || string(prov2.Raw.Bytes()) != "gamma" || prov2.OrigPrefix != "> " {
		t.Fatalf("expected moved node Raw and OrigPrefix preserved, got %+v", prov2)
	}
	if provRoot, ok := moved.Provenance(moved.Root().ID()); !ok || provRoot.Raw.Valid() {
		t.Fatalf("expected parent root Raw cleared on Move, got %+v", provRoot)
	}
}

func TestUndoAndTopLayerRestoreRawProvenance(t *testing.T) {
	base := newPage(t, "Wait", "sibling")
	snap, _ := attachTestProvenance(t, base, "Wait\n\nsibling")
	p0, p1 := child(snap, 0).ID(), child(snap, 1).ID()
	rootID := snap.Root().ID()
	now := time.Unix(1000, 0)
	h := NewHistory(0)

	// 1. Multi-layer transaction: PhaseHandler edits p0; Phase 1 rewrite edits p1.
	tx := snap.Begin(Origin{Class: OriginTyping, Phase: PhaseHandler})
	if err := tx.Apply(EditText{At: SlotRef{Node: p0}, From: 4, To: 4, Items: []Item{TextItem("--", nil)}}); err != nil {
		t.Fatal(err)
	}
	tx.SetOrigin(Origin{Class: OriginTyping, Phase: 1})
	if err := tx.Apply(EditText{At: SlotRef{Node: p1}, From: 7, To: 7, Items: []Item{TextItem(".", nil)}}); err != nil {
		t.Fatal(err)
	}
	s1, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Push(NewEntry(tx.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)

	// Both p0, p1, and root are dirty after the transaction.
	for _, id := range []ID{p0, p1, rootID} {
		if prov, _ := s1.Provenance(id); prov.Raw.Valid() {
			t.Fatalf("expected node %s dirty after edit", id)
		}
	}

	// TopLayer undo reverts only Phase 1 (p1): p1 Raw MUST restore; p0 & root stay dirty.
	planTop, err := h.Undo(OriginCommand, true)
	if err != nil {
		t.Fatal(err)
	}
	txTop := s1.Begin(Origin{Class: OriginHistory})
	if err := planTop.Apply(txTop); err != nil {
		t.Fatal(err)
	}
	sTop, err := txTop.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planTop, txTop.Steps(), now.Add(time.Second), Selection{})
	if prov1, ok := sTop.Provenance(p1); !ok || !prov1.Raw.Valid() || string(prov1.Raw.Bytes()) != "sibling" {
		t.Fatalf("expected TopLayer undo to restore p1 Raw, got %+v", prov1)
	}
	if prov0, _ := sTop.Provenance(p0); prov0.Raw.Valid() {
		t.Fatalf("expected p0 to remain dirty after TopLayer undo")
	}

	// Second undo reverts PhaseHandler (p0): p0 and root Raw MUST both restore.
	planFull, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txFull := sTop.Begin(Origin{Class: OriginHistory})
	if err := planFull.Apply(txFull); err != nil {
		t.Fatal(err)
	}
	sUndone, err := txFull.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planFull, txFull.Steps(), now.Add(2*time.Second), Selection{})
	if prov0, ok := sUndone.Provenance(p0); !ok || !prov0.Raw.Valid() || string(prov0.Raw.Bytes()) != "Wait" {
		t.Fatalf("expected full undo to restore p0 Raw, got %+v", prov0)
	}
	if provRoot, ok := sUndone.Provenance(rootID); !ok || !provRoot.Raw.Valid() || string(provRoot.Raw.Bytes()) != "Wait\n\nsibling" {
		t.Fatalf("expected full undo to restore root Raw, got %+v", provRoot)
	}

	// Redo -> Undo cycle must restore Raw again cleanly.
	planRedo, err := h.Redo(OriginCommand)
	if err != nil {
		t.Fatal(err)
	}
	txRedo := sUndone.Begin(Origin{Class: OriginHistory})
	if err := planRedo.Apply(txRedo); err != nil {
		t.Fatal(err)
	}
	sRedone, err := txRedo.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planRedo, txRedo.Steps(), now.Add(3*time.Second), Selection{})
	if prov0, _ := sRedone.Provenance(p0); prov0.Raw.Valid() {
		t.Fatal("expected p0 dirty after Redo")
	}

	planUndo2, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndo2 := sRedone.Begin(Origin{Class: OriginHistory})
	if err := planUndo2.Apply(txUndo2); err != nil {
		t.Fatal(err)
	}
	sUndone2, err := txUndo2.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if prov0, ok := sUndone2.Provenance(p0); !ok || !prov0.Raw.Valid() || string(prov0.Raw.Bytes()) != "Wait" {
		t.Fatalf("expected second undo after redo to restore p0 Raw, got %+v", prov0)
	}

	// Remove + Undo restores removed node's provenance and parent's Raw.
	txRem := snap.Begin(Origin{Class: OriginCommand})
	if err := txRem.Apply(Remove{IDs: []ID{p1}}); err != nil {
		t.Fatal(err)
	}
	sRem, err := txRem.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sRem.Provenance(p1); ok {
		t.Fatal("expected removed node provenance deleted")
	}
	hRem := NewHistory(0).Push(NewEntry(txRem.Steps(), OriginCommand, 0, Selection{}, Selection{}, now), false)
	planRem, err := hRem.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txRemUndo := sRem.Begin(Origin{Class: OriginHistory})
	if err := planRem.Apply(txRemUndo); err != nil {
		t.Fatal(err)
	}
	sRemUndone, err := txRemUndo.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if prov1, ok := sRemUndone.Provenance(p1); !ok || !prov1.Raw.Valid() || string(prov1.Raw.Bytes()) != "sibling" {
		t.Fatalf("expected Remove undo to restore p1 provenance, got %+v", prov1)
	}
	if provRoot, ok := sRemUndone.Provenance(rootID); !ok || !provRoot.Raw.Valid() {
		t.Fatalf("expected Remove undo to restore root Raw, got %+v", provRoot)
	}
}

func TestOriginExternalIndependentActorAndRebase(t *testing.T) {
	if OriginExternal.Actor() != OriginExternal {
		t.Fatalf("expected OriginExternal.Actor() == OriginExternal, got %v", OriginExternal.Actor())
	}
	if OriginTyping.Actor() == OriginExternal || OriginAgent.Actor() == OriginExternal {
		t.Fatal("OriginExternal must be an independent actor")
	}
	if ClassBit(OriginExternal)&(KindBit(RecordTextInserted)|PhaseBit(1)) != 0 {
		t.Fatal("ClassBit(OriginExternal) collides with KindBit/PhaseBit")
	}

	s0 := newPage(t, "hello", "world")
	p0, p1 := child(s0, 0).ID(), child(s0, 1).ID()
	now := time.Unix(2000, 0)
	h := NewHistory(0)

	// User edits p0 ("hello" -> "hello!").
	tx1 := s0.Begin(Origin{Class: OriginTyping})
	if err := tx1.Apply(EditText{At: SlotRef{Node: p0}, From: 5, To: 5, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	s1, err := tx1.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Push(NewEntry(tx1.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)

	// External disk reload (git pull) edits p1 ("world" -> "earth").
	txExt := s1.Begin(Origin{Class: OriginExternal})
	if err := txExt.Apply(EditText{At: SlotRef{Node: p1}, From: 0, To: 5, Items: []Item{TextItem("earth", nil)}}); err != nil {
		t.Fatal(err)
	}
	s2, err := txExt.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Push(NewEntry(txExt.Steps(), OriginExternal, 0, Selection{}, Selection{}, now.Add(time.Second)), false)

	// Non-conflicting user Undo reverts p0 cleanly over OriginExternal without touching p1.
	plan, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndo := s2.Begin(Origin{Class: OriginHistory})
	if err := plan.Apply(txUndo); err != nil {
		t.Fatalf("expected non-conflicting user undo over OriginExternal to succeed: %v", err)
	}
	s3, err := txUndo.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if text(s3, 0) != "hello" || text(s3, 1) != "earth" {
		t.Fatalf("unexpected texts after rebase undo: %q, %q", text(s3, 0), text(s3, 1))
	}

	// Conflicting OriginExternal edit overwriting user's edit on p0 returns ErrRebase.
	h2 := NewHistory(0)
	txU := s0.Begin(Origin{Class: OriginTyping})
	if err := txU.Apply(EditText{At: SlotRef{Node: p0}, From: 2, To: 2, Items: []Item{TextItem("XX", nil)}}); err != nil {
		t.Fatal(err)
	}
	su, _ := txU.Commit()
	h2 = h2.Push(NewEntry(txU.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)

	txE := su.Begin(Origin{Class: OriginExternal})
	if err := txE.Apply(EditText{At: SlotRef{Node: p0}, From: 0, To: 7, Items: []Item{TextItem("replaced", nil)}}); err != nil {
		t.Fatal(err)
	}
	se, _ := txE.Commit()
	h2 = h2.Push(NewEntry(txE.Steps(), OriginExternal, 0, Selection{}, Selection{}, now.Add(time.Second)), false)

	planConflict, err := h2.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := planConflict.Apply(se.Begin(Origin{Class: OriginHistory})); !errors.Is(err, ErrRebase) {
		t.Fatalf("expected ErrRebase on conflicting user undo over OriginExternal, got %v", err)
	}
}

func TestUndoGuardsAgainstStaleSourceFile(t *testing.T) {
	base := newPage(t, "alpha", "beta")
	s0, f1 := attachTestProvenance(t, base, "alpha\n\nbeta")
	p0, p1 := child(s0, 0).ID(), child(s0, 1).ID()
	now := time.Unix(3000, 0)

	// Edit p0 on f1 ("alpha" -> "alpha!").
	tx1 := s0.Begin(Origin{Class: OriginTyping})
	if err := tx1.Apply(EditText{At: SlotRef{Node: p0}, From: 5, To: 5, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	s1, err := tx1.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h := NewHistory(0).Push(NewEntry(tx1.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)

	// (a) Swap backing file via WithProvenance(f2, ...) (e.g. autosave / format upgrade).
	f2 := &SourceFile{Bytes: []byte("alpha!\r\n\r\nbeta\r\n"), HasCRLF: true}
	s2 := s1.WithProvenance(f2, map[ID]Provenance{
		p0: {Raw: SourceSlice{File: f2, Start: 0, End: 6}},
		p1: {Raw: SourceSlice{File: f2, Start: 10, End: 14}},
	})
	planA, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndoA := s2.Begin(Origin{Class: OriginHistory})
	if err := planA.Apply(txUndoA); err != nil {
		t.Fatal(err)
	}
	sUndoneA, err := txUndoA.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if text(sUndoneA, 0) != "alpha" {
		t.Fatalf("expected text reverted to alpha, got %q", text(sUndoneA, 0))
	}
	if prov0, ok := sUndoneA.Provenance(p0); !ok || prov0.Raw.Valid() {
		t.Fatalf("expected p0 Raw to stay zero (not stale f1 slice), got ok=%v raw=%+v (f1=%p)", ok, prov0.Raw, f1)
	}
	if prov1, ok := sUndoneA.Provenance(p1); !ok || !prov1.Raw.Valid() || prov1.Raw.File != f2 {
		t.Fatalf("expected untouched sibling p1 to keep f2 provenance, got %+v", prov1)
	}

	// (b) Strip provenance via WithProvenance(nil, nil) -> Undo must NOT resurrect provenance.
	sNil := s1.WithProvenance(nil, nil)
	planB, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndoB := sNil.Begin(Origin{Class: OriginHistory})
	if err := planB.Apply(txUndoB); err != nil {
		t.Fatal(err)
	}
	sUndoneB, err := txUndoB.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if sUndoneB.SourceFile() != nil {
		t.Fatal("expected nil SourceFile after Undo on stripped snapshot")
	}
	if _, ok := sUndoneB.Provenance(p0); ok {
		t.Fatal("expected Undo on stripped snapshot not to resurrect provenance")
	}

	// (c) New edit on f2 -> Undo DOES restore f2's Raw cleanly.
	tx2 := s2.Begin(Origin{Class: OriginTyping})
	if err := tx2.Apply(EditText{At: SlotRef{Node: p1}, From: 4, To: 4, Items: []Item{TextItem("?", nil)}}); err != nil {
		t.Fatal(err)
	}
	s3, err := tx2.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h2 := NewHistory(0).Push(NewEntry(tx2.Steps(), OriginTyping, 0, Selection{}, Selection{}, now.Add(time.Second)), false)
	planC, err := h2.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndoC := s3.Begin(Origin{Class: OriginHistory})
	if err := planC.Apply(txUndoC); err != nil {
		t.Fatal(err)
	}
	sUndoneC, err := txUndoC.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if prov1, ok := sUndoneC.Provenance(p1); !ok || !prov1.Raw.Valid() || prov1.Raw.File != f2 || string(prov1.Raw.Bytes()) != "beta" {
		t.Fatalf("expected Undo on f2 to restore f2 Raw, got %+v", prov1)
	}
}

func TestUntouchedSourceLifecycle(t *testing.T) {
	base := newPage(t, "alpha", "beta", "gamma")
	if sf, ok := base.UntouchedSource(); ok || sf != nil {
		t.Fatalf("NewSnapshot without provenance must not be untouched: sf=%v ok=%v", sf, ok)
	}
	var nilSnap *Snapshot
	if sf, ok := nilSnap.UntouchedSource(); ok || sf != nil {
		t.Fatalf("nil Snapshot must not be untouched: sf=%v ok=%v", sf, ok)
	}

	// Attaching SourceFile via WithProvenance marks snapshot untouched and preserves Format.
	s0, f1 := attachTestProvenance(t, base, "alpha\n\nbeta\n\ngamma")
	f1.Format = 2
	if sf, ok := s0.UntouchedSource(); !ok || sf != f1 || sf.Format != 2 {
		t.Fatalf("expected UntouchedSource=(f1, true), got (%v, %v)", sf, ok)
	}

	// Empty transaction (0 steps) preserves untouched status.
	txEmpty := s0.Begin(Origin{Class: OriginCommand})
	sEmpty, err := txEmpty.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if sf, ok := sEmpty.UntouchedSource(); !ok || sf != f1 {
		t.Fatalf("expected empty Tx.Commit to keep untouched, got (%v, %v)", sf, ok)
	}

	// Stripping provenance via WithProvenance(nil, nil) clears untouched.
	sStripped := s0.WithProvenance(nil, nil)
	if sf, ok := sStripped.UntouchedSource(); ok || sf != nil {
		t.Fatalf("expected WithProvenance(nil, nil) to clear untouched, got (%v, %v)", sf, ok)
	}

	// Every mutation op clears untouched.
	p0, p1, p2 := child(s0, 0).ID(), child(s0, 1).ID(), child(s0, 2).ID()
	mutOps := []struct {
		name string
		op   Op
	}{
		{"EditText", EditText{At: SlotRef{Node: p0}, From: 5, To: 5, Items: []Item{TextItem("!", nil)}}},
		{"MarkText", MarkText{At: SlotRef{Node: p0}, From: 0, To: 5, Add: []Mark{{Kind: mStrong}}}},
		{"SetNode", SetNode{ID: p0, Kind: kPara, Attrs: MakeAttrs(Field{Num: 1, Value: Int(2)})}},
		{"Insert", Insert{Parent: s0.Root().ID(), Index: 3, Nodes: []*Node{NewNode(kPara, Attrs{}, InlineSlot(TextItem("delta", nil)))}}},
		{"Remove", Remove{IDs: []ID{p2}}},
		{"Move", Move{ID: p2, Parent: s0.Root().ID(), Index: 0}},
	}
	for _, tc := range mutOps {
		tx := s0.Begin(Origin{Class: OriginCommand})
		if err := tx.Apply(tc.op); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		mut, err := tx.Commit()
		if err != nil {
			t.Fatalf("%s commit: %v", tc.name, err)
		}
		if sf, ok := mut.UntouchedSource(); ok || sf != nil {
			t.Fatalf("%s: expected UntouchedSource=(nil, false), got (%v, %v)", tc.name, sf, ok)
		}
		// Original s0 stays untouched.
		if sf, ok := s0.UntouchedSource(); !ok || sf != f1 {
			t.Fatalf("%s: mutated original snapshot untouched flag", tc.name)
		}
	}

	// Direct Tx provenance mutations clear untouched.
	txClear := s0.Begin(Origin{Class: OriginCommand})
	txClear.ClearRaw(p0)
	if s, _ := txClear.Commit(); func() bool { _, ok := s.UntouchedSource(); return ok }() {
		t.Fatal("ClearRaw must clear untouched")
	}
	txSetProv := s0.Begin(Origin{Class: OriginCommand})
	txSetProv.SetProvenance(p0, Provenance{Style: StyleToken{Delim: '-'}})
	if s, _ := txSetProv.Commit(); func() bool { _, ok := s.UntouchedSource(); return ok }() {
		t.Fatal("SetProvenance must clear untouched")
	}
	txSetFile := s0.Begin(Origin{Class: OriginCommand})
	txSetFile.SetSourceFile(&SourceFile{Bytes: []byte("other")})
	if s, _ := txSetFile.Commit(); func() bool { _, ok := s.UntouchedSource(); return ok }() {
		t.Fatal("SetSourceFile(new) must clear untouched")
	}

	// Compaction WithProvenance(newSF, newProv) restores untouched to newSF.
	txEdit := s0.Begin(Origin{Class: OriginTyping})
	if err := txEdit.Apply(EditText{At: SlotRef{Node: p1}, From: 4, To: 4, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	sEdited, err := txEdit.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sEdited.UntouchedSource(); ok {
		t.Fatal("edited snapshot must not be untouched")
	}
	f2 := &SourceFile{Bytes: []byte("alpha\n\nbeta!\n\ngamma"), Format: 1}
	sCompacted := sEdited.WithProvenance(f2, map[ID]Provenance{
		p0: {Raw: SourceSlice{File: f2, Start: 0, End: 5}},
		p1: {Raw: SourceSlice{File: f2, Start: 7, End: 12}},
		p2: {Raw: SourceSlice{File: f2, Start: 14, End: 19}},
	})
	if sf, ok := sCompacted.UntouchedSource(); !ok || sf != f2 {
		t.Fatalf("compacted snapshot expected (f2, true), got (%v, %v)", sf, ok)
	}

	// Multi-layer edit -> TopLayer undo (stays false) -> Full undo (restores true) -> Redo (false) -> Undo (true).
	now := time.Unix(5000, 0)
	h := NewHistory(0)
	txMulti := s0.Begin(Origin{Class: OriginTyping, Phase: PhaseHandler})
	if err := txMulti.Apply(EditText{At: SlotRef{Node: p0}, From: 5, To: 5, Items: []Item{TextItem("--", nil)}}); err != nil {
		t.Fatal(err)
	}
	txMulti.SetOrigin(Origin{Class: OriginTyping, Phase: 1})
	if err := txMulti.Apply(EditText{At: SlotRef{Node: p1}, From: 4, To: 4, Items: []Item{TextItem(".", nil)}}); err != nil {
		t.Fatal(err)
	}
	s1, err := txMulti.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Push(NewEntry(txMulti.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)
	if _, ok := s1.UntouchedSource(); ok {
		t.Fatal("multi-layer edited snapshot must not be untouched")
	}

	planTop, err := h.Undo(OriginCommand, true)
	if err != nil {
		t.Fatal(err)
	}
	txTop := s1.Begin(Origin{Class: OriginHistory})
	if err := planTop.Apply(txTop); err != nil {
		t.Fatal(err)
	}
	sTop, err := txTop.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planTop, txTop.Steps(), now.Add(time.Second), Selection{})
	if _, ok := sTop.UntouchedSource(); ok {
		t.Fatal("TopLayer undo (partial) must NOT restore untouched")
	}

	planFull, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txFull := sTop.Begin(Origin{Class: OriginHistory})
	if err := planFull.Apply(txFull); err != nil {
		t.Fatal(err)
	}
	sUndone, err := txFull.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planFull, txFull.Steps(), now.Add(2*time.Second), Selection{})
	if sf, ok := sUndone.UntouchedSource(); !ok || sf != f1 {
		t.Fatalf("full undo back to initial state expected (f1, true), got (%v, %v)", sf, ok)
	}

	planRedo, err := h.Redo(OriginCommand)
	if err != nil {
		t.Fatal(err)
	}
	txRedo := sUndone.Begin(Origin{Class: OriginHistory})
	if err := planRedo.Apply(txRedo); err != nil {
		t.Fatal(err)
	}
	sRedone, err := txRedo.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h = h.Applied(planRedo, txRedo.Steps(), now.Add(3*time.Second), Selection{})
	if _, ok := sRedone.UntouchedSource(); ok {
		t.Fatal("Redo must clear untouched")
	}

	planUndo2, err := h.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txUndo2 := sRedone.Begin(Origin{Class: OriginHistory})
	if err := planUndo2.Apply(txUndo2); err != nil {
		t.Fatal(err)
	}
	sUndone2, err := txUndo2.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if sf, ok := sUndone2.UntouchedSource(); !ok || sf != f1 {
		t.Fatalf("second undo after redo expected (f1, true), got (%v, %v)", sf, ok)
	}

	// Rebased undo over another actor MUST NOT restore untouched.
	hRebase := NewHistory(0)
	txU := s0.Begin(Origin{Class: OriginTyping})
	if err := txU.Apply(EditText{At: SlotRef{Node: p0}, From: 5, To: 5, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	sU, _ := txU.Commit()
	hRebase = hRebase.Push(NewEntry(txU.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)

	txA := sU.Begin(Origin{Class: OriginAgent})
	if err := txA.Apply(EditText{At: SlotRef{Node: p2}, From: 5, To: 5, Items: []Item{TextItem("?", nil)}}); err != nil {
		t.Fatal(err)
	}
	sA, _ := txA.Commit()
	hRebase = hRebase.Push(NewEntry(txA.Steps(), OriginAgent, 0, Selection{}, Selection{}, now.Add(time.Second)), false)

	planOver, err := hRebase.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txOver := sA.Begin(Origin{Class: OriginHistory})
	if err := planOver.Apply(txOver); err != nil {
		t.Fatal(err)
	}
	sOver, _ := txOver.Commit()
	if _, ok := sOver.UntouchedSource(); ok {
		t.Fatal("rebased undo over another actor's edit must NOT restore untouched")
	}

	// Undo after SourceFile compaction swap must NOT restore untouched for stale f1,
	// while Redo back to the compacted state restores untouched for f2.
	hSwap := NewHistory(0).Push(NewEntry(txEdit.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)
	planSwapUndo, err := hSwap.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txSwapUndo := sCompacted.Begin(Origin{Class: OriginHistory})
	if err := planSwapUndo.Apply(txSwapUndo); err != nil {
		t.Fatal(err)
	}
	sSwapUndone, _ := txSwapUndo.Commit()
	hSwap = hSwap.Applied(planSwapUndo, txSwapUndo.Steps(), now.Add(time.Second), Selection{})
	if _, ok := sSwapUndone.UntouchedSource(); ok {
		t.Fatal("undoing pre-compaction edit on compacted f2 must NOT mark untouched")
	}
	planSwapRedo, err := hSwap.Redo(OriginCommand)
	if err != nil {
		t.Fatal(err)
	}
	txSwapRedo := sSwapUndone.Begin(Origin{Class: OriginHistory})
	if err := planSwapRedo.Apply(txSwapRedo); err != nil {
		t.Fatal(err)
	}
	sSwapRedone, _ := txSwapRedo.Commit()
	if sf, ok := sSwapRedone.UntouchedSource(); !ok || sf != f2 {
		t.Fatalf("redoing back to compacted state expected (f2, true), got (%v, %v)", sf, ok)
	}

	// Plan.Apply on a Tx that already applied pre-existing ops (start > 0) or
	// manually cleared provenance MUST NOT restore untouched.
	hPre := NewHistory(0).Push(NewEntry(txEdit.Steps(), OriginTyping, 0, Selection{}, Selection{}, now), false)
	planPre, err := hPre.Undo(OriginCommand, false)
	if err != nil {
		t.Fatal(err)
	}
	txPre := sEdited.Begin(Origin{Class: OriginHistory})
	if err := txPre.Apply(EditText{At: SlotRef{Node: p2}, From: 5, To: 5, Items: []Item{TextItem("!", nil)}}); err != nil {
		t.Fatal(err)
	}
	if err := planPre.Apply(txPre); err != nil {
		t.Fatal(err)
	}
	if sPre, err := txPre.Commit(); err != nil {
		t.Fatal(err)
	} else if _, ok := sPre.UntouchedSource(); ok {
		t.Fatal("Plan.Apply after pre-existing Tx ops (start > 0) must NOT restore untouched")
	}

	txDirtyProv := sEdited.Begin(Origin{Class: OriginHistory})
	txDirtyProv.ClearRaw(p2)
	if err := planPre.Apply(txDirtyProv); err != nil {
		t.Fatal(err)
	}
	if sDirtyProv, err := txDirtyProv.Commit(); err != nil {
		t.Fatal(err)
	} else if _, ok := sDirtyProv.UntouchedSource(); ok {
		t.Fatal("Plan.Apply after ClearRaw on Tx must NOT restore untouched")
	}
}

func TestProvTriePersistence(t *testing.T) {
	file := &SourceFile{Bytes: []byte("abcdef")}
	var pt *trie[Provenance]
	const n = 256
	for i := 1; i <= n; i++ {
		id := ID(uint64(i) * 0x9E3779B97F4A7C15)
		pt = pt.set(id, Provenance{
			Raw:   SourceSlice{File: file, Start: 0, End: uint32(i % 7)},
			Style: StyleToken{Delim: byte(i)},
		})
	}
	if pt.Len() != n {
		t.Fatalf("expected Len=%d, got %d", n, pt.Len())
	}
	snapTrie := pt
	for i := 1; i <= n/2; i++ {
		id := ID(uint64(i) * 0x9E3779B97F4A7C15)
		pt = pt.delete(id)
	}
	if pt.Len() != n/2 || snapTrie.Len() != n {
		t.Fatalf("unexpected lengths after delete: pt=%d snapTrie=%d", pt.Len(), snapTrie.Len())
	}
	for i := 1; i <= n; i++ {
		id := ID(uint64(i) * 0x9E3779B97F4A7C15)
		if _, ok := snapTrie.get(id); !ok {
			t.Fatalf("snapTrie lost id %d", i)
		}
		_, ok := pt.get(id)
		if (i <= n/2 && ok) || (i > n/2 && !ok) {
			t.Fatalf("pt membership mismatch for %d: ok=%v", i, ok)
		}
	}
}

func BenchmarkEditTextNoProvenance(b *testing.B) {
	snap := newPage(b, "first paragraph", "second paragraph", "third paragraph")
	p1 := child(snap, 1).ID()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx := snap.Begin(Origin{Class: OriginTyping})
		if err := tx.Apply(EditText{At: SlotRef{Node: p1}, From: 6, To: 6, Items: []Item{TextItem("x", nil)}}); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEditTextWithProvenance(b *testing.B) {
	base := newPage(b, "first paragraph", "second paragraph", "third paragraph")
	snap, _ := attachTestProvenance(b, base, "first paragraph\n\nsecond paragraph\n\nthird paragraph")
	p1 := child(snap, 1).ID()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tx := snap.Begin(Origin{Class: OriginTyping})
		if err := tx.Apply(EditText{At: SlotRef{Node: p1}, From: 6, To: 6, Items: []Item{TextItem("x", nil)}}); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Commit(); err != nil {
			b.Fatal(err)
		}
	}
}
