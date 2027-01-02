package engine_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policies/history"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestApplyExternalReconcilePointersViewsCacheAndUndoRebase(t *testing.T) {
	t.Parallel()

	var blockAnalyzeRuns atomic.Int64
	var fk *policy.FactKind[int]
	probe := policy.Define("reconcile-probe", func(p *policy.P) {
		fk = policy.Facts[int](p, "len")
		p.Analyze(policy.Slots, func(u *policy.Unit, e *policy.Emit) {
			blockAnalyzeRuns.Add(1)
			e.Fact(fk.Span(u.From, u.To, u.To-u.From))
		}, []policy.FactID{fk.Kind()})
	})

	prog, err := policy.Compile(policy.Manifest{
		Profile: profile.ProfileFor(vocab.CapsMarkdown),
		Caps:    vocab.CapsMarkdown,
		Enabled: []*policy.Policy{core.Policy, history.Policy, probe},
		Strict:  true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Open an initial Markdown document with 3 paragraphs.
	mdCodec := syntax.CodecFor(syntax.FormatMarkdown)
	initialMD := []byte("alpha line\n\nbeta *middle* line\n\ngamma tail\n")
	snap0, err := mdCodec.Parse(initialMD)
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(snap0, prog, engine.Options{})

	// Open two split views: View 1 on paragraph 0 ("alpha| line"), View 2 on paragraph 2 ("gamma |tail").
	p0ID := snap0.Root().Slot(0).Child(0).ID()
	p1ID := snap0.Root().Slot(0).Child(1).ID()
	p2ID := snap0.Root().Slot(0).Child(2).ID()
	p0PtrBefore := snap0.Root().Slot(0).Child(0)
	p2PtrBefore := snap0.Root().Slot(0).Child(2)

	const v1, v2 uint64 = 1, 2
	eng.OpenView(v1)
	eng.OpenView(v2)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := eng.Do(v1, vocab.Input{Intent: vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: p0ID}, 5))}, At: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Do(v2, vocab.Input{Intent: vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: p2ID}, 6))}, At: now}); err != nil {
		t.Fatal(err)
	}

	// Warm presentation & store cache on all 3 paragraphs.
	eng.Present(v1, []doc.ID{p0ID, p1ID, p2ID})
	// User edits paragraph 0 via View 1: "alpha" -> "alpha!"
	if _, err := eng.Do(v1, vocab.Input{Intent: vocab.Type{Text: "!"}, At: now.Add(time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	p0AfterUser, _ := eng.Snapshot().Node(p0ID)
	if got := p0AfterUser.Text(); got != "alpha! line" {
		t.Fatalf("after user edit, p0 = %q, want %q", got, "alpha! line")
	}

	// Re-warm presentation on p2 (unchanged) and reset counter before external reload.
	eng.Present(v2, []doc.ID{p2ID})
	blockAnalyzeRuns.Store(0)

	// External disk update arrives (parsed independently with fresh doc.IDs & fresh Interner!):
	// - p0 kept user's text "alpha! line" (untouched by disk relative to current snap!)
	// - p1 modified externally: "beta *middle* line" -> "beta **updated** line"
	// - a new paragraph inserted between p1 and p2
	// - p2 untouched: "gamma tail"
	extMD := []byte("alpha! line\n\nbeta **updated** line\n\nbrand new block\n\ngamma tail\n")
	extParsed, err := mdCodec.Parse(extMD)
	if err != nil {
		t.Fatal(err)
	}

	pub, err := eng.ApplyExternal(extParsed, now.Add(time.Second))
	if err != nil {
		t.Fatalf("ApplyExternal failed: %v", err)
	}
	if !pub.Changed {
		t.Fatal("expected ApplyExternal to report Changed=true")
	}

	after := eng.Snapshot()
	if got := after.Root().Slot(0).Len(); got != 4 {
		t.Fatalf("root children = %d, want 4", got)
	}
	// 1. Unchanged blocks p0 and p2 MUST keep exact *doc.Node pointers and session IDs!
	if after.Root().Slot(0).Child(0) != p0AfterUser || after.Root().Slot(0).Child(0).ID() != p0ID {
		t.Fatalf("p0 pointer or ID changed across ApplyExternal (p0Before=%p p0AfterUser=%p got=%p)", p0PtrBefore, p0AfterUser, after.Root().Slot(0).Child(0))
	}
	if after.Root().Slot(0).Child(3) != p2PtrBefore || after.Root().Slot(0).Child(3).ID() != p2ID {
		t.Fatalf("p2 pointer or ID changed across ApplyExternal")
	}
	// 2. Modified p1 MUST preserve its session ID and have updated text + re-interned marks!
	if got := after.Root().Slot(0).Child(1); got.ID() != p1ID || got.Text() != "beta updated line" {
		t.Fatalf("p1 after reconcile: id=%v (want %v) text=%q", got.ID(), p1ID, got.Text())
	}
	// 3. Detached provenance from extParsed MUST be attached to preserved session IDs (enabling 0-byte EmitMD)!
	if after.SourceFile() != extParsed.SourceFile() {
		t.Fatal("ApplyExternal did not attach extParsed's SourceFile")
	}
	if _, has := after.Provenance(p2ID); !has {
		t.Fatal("preserved p2ID missing reattached provenance")
	}
	emitted, err := mdCodec.EmitBytes(after)
	if err != nil {
		t.Fatal(err)
	}
	if string(emitted) != string(extMD) {
		t.Fatalf("EmitBytes after ApplyExternal =\n%q\nwant\n%q", string(emitted), string(extMD))
	}

	// 4. Split view selections MUST stay anchored to their preserved session IDs and offsets!
	sv1, _ := eng.View(v1)
	if sv1.Selection.Head.Pos != doc.At(doc.SlotRef{Node: p0ID}, 6) {
		t.Fatalf("v1 caret = %+v, want p0@6", sv1.Selection.Head.Pos)
	}
	sv2, _ := eng.View(v2)
	if sv2.Selection.Head.Pos != doc.At(doc.SlotRef{Node: p2ID}, 6) {
		t.Fatalf("v2 caret = %+v, want p2@6", sv2.Selection.Head.Pos)
	}

	// 5. Untouched p2's Presenter/Store cache stays warm (0 re-analyses when presenting p2 again!).
	eng.Present(v2, []doc.ID{p2ID})
	if got := blockAnalyzeRuns.Load(); got != 0 {
		t.Fatalf("untouched p2 re-analyzed %d times after ApplyExternal", got)
	}

	// 6. User Cmd+Z (OriginCommand) MUST rebase cleanly over OriginExternal:
	// reverts user's "!" in p0 while KEEPING the external edit in p1 and inserted block!
	if _, err := eng.Do(v1, vocab.Input{Intent: vocab.Undo{}, At: now.Add(2 * time.Second)}); err != nil {
		t.Fatalf("user Undo over OriginExternal failed: %v", err)
	}
	afterUndo := eng.Snapshot()
	if got := afterUndo.Root().Slot(0).Child(0).Text(); got != "alpha line" {
		t.Fatalf("after user Undo, p0 = %q, want %q", got, "alpha line")
	}
	if got := afterUndo.Root().Slot(0).Child(1).Text(); got != "beta updated line" {
		t.Fatalf("user Undo wrongly reverted external edit in p1: got %q", got)
	}
	if got := afterUndo.Root().Slot(0).Len(); got != 4 {
		t.Fatalf("user Undo wrongly reverted externally inserted block: len=%d, want 4", got)
	}
}
