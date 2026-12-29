package engine_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policies/formats"
	"github.com/caelyreth/incipit/internal/editor/policies/history"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

type harness struct {
	t   *testing.T
	e   *engine.Engine
	now time.Time
}

func newHarness(t *testing.T, policies ...*policy.Policy) *harness {
	t.Helper()
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: append([]*policy.Policy{core.Policy, history.Policy}, policies...), Strict: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := profile.EmptyPage(1, 99, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(snap, prog, engine.Options{Trace: true, Log: true})
	e.OpenView(1)
	return &harness{t: t, e: e, now: time.Unix(1000, 0)}
}

func (h *harness) do(in vocab.Intent) *engine.Published {
	h.t.Helper()
	h.now = h.now.Add(100 * time.Millisecond)
	pub, err := h.e.Do(1, vocab.Input{Intent: in, At: h.now})
	if err != nil {
		h.t.Fatal(err)
	}
	return pub
}

func (h *harness) typeText(s string) {
	for _, r := range s {
		h.do(vocab.Type{Text: string(r)})
	}
}

func (h *harness) text() string {
	var lines []string
	for _, c := range h.e.Snapshot().Root().Slot(0).Children() {
		lines = append(lines, c.Text())
	}
	return strings.Join(lines, "|")
}

func (h *harness) want(text string) {
	h.t.Helper()
	if got := h.text(); got != text {
		h.t.Fatalf("got %q, want %q", got, text)
	}
}

func TestTypingBreakingAndDeleting(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.typeText("hello")
	h.do(vocab.Break{})
	h.typeText("world")
	h.want("hello|world")
	h.do(vocab.Move{Unit: vocab.ToSlotEdge, Dir: vocab.Backward})
	h.do(vocab.Delete{Unit: vocab.ByGrapheme, Dir: vocab.Backward})
	h.want("helloworld")
	h.do(vocab.Delete{Unit: vocab.ByGrapheme, Dir: vocab.Backward})
	h.want("hellworld")
	h.do(vocab.Paste{Text: "A\nB"})
	h.want("hellA|Bworld")
}

func TestUndoGroupsTyping(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.typeText("abc")
	h.do(vocab.Break{})
	h.typeText("de")
	pub := h.do(vocab.Undo{})
	h.want("abc|")
	if !pub.CanRedo {
		t.Fatal("no redo after undo")
	}
	h.do(vocab.Undo{})
	h.want("abc")
	h.do(vocab.Undo{})
	h.want("")
	h.do(vocab.Redo{})
	h.want("abc")
}

// A starting snapshot plus the intent log reproduces the state.
func TestReplayIsDeterministic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.typeText("one")
	h.do(vocab.Break{})
	h.typeText("two")
	h.do(vocab.Move{Unit: vocab.ByGrapheme, Dir: vocab.Backward, Extend: true})
	h.do(profile.Format{Mark: profile.Strong})
	h.do(vocab.Undo{})
	h.do(vocab.Redo{})
	r := newHarness(t)
	for _, l := range h.e.Log() {
		if _, err := r.e.Do(l.View, l.Input); err != nil {
			t.Fatal(err)
		}
	}
	if r.text() != h.text() {
		t.Fatalf("replay %q != %q", r.text(), h.text())
	}
	a, _ := h.e.View(1)
	b, _ := r.e.View(1)
	if a.Selection != b.Selection {
		t.Fatalf("selections differ: %v %v", a.Selection, b.Selection)
	}
}

func TestPendingMarksAndFormat(t *testing.T) {
	t.Parallel()
	h := newHarness(t, formats.Policy)
	h.do(profile.Format{Mark: profile.Strong})
	h.typeText("bo")
	n := h.e.Snapshot().Root().Slot(0).Child(0)
	if ms := n.Slot(0).Content().MarksAt(1); ms == nil || !ms.Has(profile.Strong) {
		t.Fatal("pending strong mark not applied")
	}
	h.do(vocab.SelectScope{})
	h.do(profile.Format{Mark: profile.Strong})
	n = h.e.Snapshot().Root().Slot(0).Child(0)
	if ms := n.Slot(0).Content().MarksAt(1); ms != nil && ms.Has(profile.Strong) {
		t.Fatal("format did not toggle strong off")
	}
}

func TestOtherIntentDropsPendingUnmark(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.do(vocab.Type{Text: "字"})
	h.do(vocab.Compose{Preedit: "you", Selected: [2]int{3, 3}})
	h.do(vocab.UnmarkComposition{})
	h.do(vocab.Type{Text: "x"})
	h.do(vocab.ReplaceUnmarked{Text: "有"})
	h.want("字youx")
}

func TestUnmarkCompositionReplay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.do(vocab.Type{Text: "字"})
	h.do(vocab.Compose{Preedit: "you de", Selected: [2]int{6, 6}})
	h.do(vocab.UnmarkComposition{})
	h.do(vocab.ReplaceUnmarked{Text: "有的"})
	h.want("字有的")
	start, err := profile.EmptyPage(1, 99, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	again := engine.New(start, h.e.Program(), engine.Options{})
	again.OpenView(1)
	for i, l := range h.e.Log() {
		if _, err := again.Do(l.View, l.Input); err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
	}
	if got := again.Snapshot().Root().Slot(0).Child(0).Text(); got != "字有的" {
		t.Fatalf("replay got %q, want %q", got, "字有的")
	}
}

func TestUnmarkPendingIsBoundToItsView(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.e.OpenView(2)
	h.do(vocab.Compose{Preedit: "ni", Selected: [2]int{2, 2}})
	h.do(vocab.UnmarkComposition{})
	h.want("ni")
	if _, err := h.e.Do(2, vocab.Input{Intent: vocab.ReplaceUnmarked{Text: "你"}, At: h.now.Add(time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.e.View(2); !ok {
		t.Fatal("ReplaceUnmarked on another view dropped View(2)")
	}
	h.want("ni")
	h.do(vocab.ReplaceUnmarked{Text: "你"})
	h.want("你")
}

func TestUnmarkPreviewLeavesTheEngineAndMatchesDo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.do(vocab.Type{Text: "字"})
	h.do(vocab.Compose{Preedit: "you", Selected: [2]int{3, 3}})
	beforeText := h.text()
	beforeView, _ := h.e.View(1)
	beforeVersion := h.e.Version()
	preview, err := h.e.Preview(1, vocab.Input{Intent: vocab.UnmarkComposition{}, At: h.now.Add(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	h.want(beforeText)
	if v, _ := h.e.View(1); v.Composition == nil || v.Selection != beforeView.Selection {
		t.Fatal("Preview(UnmarkComposition) changed the live view")
	}
	if h.e.Version() != beforeVersion {
		t.Fatal("Preview(UnmarkComposition) advanced the version")
	}
	if !preview.Available || preview.Rule == "" {
		t.Fatalf("preview = %+v, want an available ruled outcome", preview)
	}
	pub := h.do(vocab.UnmarkComposition{})
	if preview.Selection != pub.Views[1].Selection {
		t.Fatalf("preview selection %v, applied %v", preview.Selection, pub.Views[1].Selection)
	}
	if len(preview.Steps) == 0 {
		t.Fatal("preview of UnmarkComposition reported no steps")
	}

	replacePreview, err := h.e.Preview(1, vocab.Input{Intent: vocab.ReplaceUnmarked{Text: "有"}, At: h.now.Add(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	if h.e.Snapshot().Root().Slot(0).Child(0).Text() != "字you" {
		t.Fatal("Preview(ReplaceUnmarked) changed the live document")
	}
	replaced := h.do(vocab.ReplaceUnmarked{Text: "有"})
	if replacePreview.Selection != replaced.Views[1].Selection {
		t.Fatalf("replace preview selection %v, applied %v", replacePreview.Selection, replaced.Views[1].Selection)
	}
	h.want("字有")
}

func TestUnmarkAcrossViewClosure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		closeID uint64
		reopen  bool
		want    string
	}{
		{"reopen owner", 1, true, "ni"},
		{"close peer", 2, false, "你"},
		{"reopen peer", 2, true, "你"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.e.OpenView(2)
			if _, err := h.e.Do(2, vocab.Input{Intent: vocab.Compose{Preedit: "old"}, At: h.now}); err != nil {
				t.Fatal(err)
			}
			h.do(vocab.Compose{Preedit: "ni"})
			h.do(vocab.UnmarkComposition{})
			h.e.CloseView(tc.closeID)
			if tc.reopen {
				h.e.OpenView(tc.closeID)
			}
			h.do(vocab.ReplaceUnmarked{Text: "你"})
			h.want(tc.want)
			v, ok := h.e.View(tc.closeID)
			if ok != tc.reopen || (ok && v.Composition != nil) {
				t.Fatal("replace restored a closed view or its composition")
			}
		})
	}
}

type panicCorrector struct{}

func (panicCorrector) Check(string, bool) []spelling.Issue { return nil }
func (panicCorrector) Correction(string, int, int) string  { panic("correction") }

func TestReplaceUnmarkedCanRetryAfterFault(t *testing.T) {
	spelling.Use(panicCorrector{})
	t.Cleanup(func() { spelling.Use(nil) })
	prog, err := policy.Compile(policy.Manifest{Profile: profile.Profile, Enabled: []*policy.Policy{core.Policy, history.Policy, spelling.Policy}, Strict: true}, policy.Values{spelling.ID + ".correct": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                  string
		preview, panicOnFault bool
	}{
		{"rule error", false, false}, {"commit callback panic", false, true}, {"preview callback panic", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			opts := engine.Options{Log: true}
			if tc.panicOnFault {
				opts.Fault = func(error) { panic("fault callback") }
			}
			h.e = engine.New(h.e.Snapshot(), prog, opts)
			h.e.OpenView(1)
			h.do(vocab.Compose{Preedit: "ni", Selected: [2]int{2, 2}})
			h.do(vocab.UnmarkComposition{})
			before, _ := h.e.View(1)
			version, logged := h.e.Version(), len(h.e.Log())
			in := vocab.Input{Intent: vocab.ReplaceUnmarked{Text: "teh "}, At: h.now.Add(time.Millisecond)}
			func() {
				if tc.panicOnFault {
					defer func() {
						if got := recover(); got != "fault callback" {
							t.Fatalf("callback panic = %v", got)
						}
					}()
				}
				if tc.preview {
					_, _ = h.e.Preview(1, in)
				} else if _, err := h.e.Do(1, in); !errors.Is(err, engine.ErrFault) {
					t.Fatalf("replace error = %v", err)
				}
			}()
			h.want("ni")
			if v, ok := h.e.View(1); !ok || v.Selection != before.Selection || v.Composition != nil || h.e.Version() != version || len(h.e.Log()) != logged {
				t.Fatal("failed replacement changed view, version or intent log")
			}
			h.do(vocab.ReplaceUnmarked{Text: "你"})
			h.want("你")
			h.do(vocab.Undo{})
			h.want("")
		})
	}
}
