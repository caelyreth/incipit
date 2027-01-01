package page

import (
	"testing"
	"time"

	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/ui/uitest"
	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policies/notation"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// At every stop of a page, among the glyphs notation draws as well as in
// text, an input method's preedit stands where its commit lands: the page
// shows the same text composing as after the commit, and where the commit
// would be kept out, as among a code fence's backticks, nothing is shown.
func TestAPreeditStandsWhereItsCommitLands(t *testing.T) {
	t.Parallel()
	// Each page composes text of its script, which no spacing rewrite
	// sets apart: "zq", or "字" among CJK.
	pages := []struct {
		name  string
		lines []string
		text  string
	}{
		{"emphasis", []string{"a **b** c"}, ""},
		{"marks", []string{"a ~~s~~ _e_ `c` d"}, ""},
		{"heading", []string{"## head"}, ""},
		{"task", []string{"- [ ] task"}, ""},
		{"ordered", []string{"1. item"}, ""},
		{"quote", []string{"> quote"}, ""},
		{"code", []string{"```go", "x := 1"}, ""},
		{"code without info", []string{"```", "x"}, ""},
		{"cjk emphasis", []string{"放 **内** 存 ~~删~~"}, "字"},
		{"link", []string{"a [b](c) d"}, ""},
		{"nested list", []string{"- a", "\t- b"}, ""},
		{"quoted task", []string{"> - [x] done"}, ""},
		{"formula", []string{"a $x$ b"}, ""},
		{"table", []string{"| a | b |", "| - | - |", "| c | d |"}, ""},
	}
	reveal := notation.RevealShown
	open := func(lines []string) *Element {
		el := newElement(t)
		b, err := manifest.Compile(0, policy.Values{notation.ID + ".reveal": reveal}, true)
		if err != nil {
			t.Fatal(err)
		}
		prog := b.Program
		el.Editor.Engine.SetProgram(prog)
		if len(lines) > 1 {
			write(el, lines[:len(lines)-1]...)
		}
		typeText(el, lines[len(lines)-1])
		el.relayout()
		return el
	}
	shown := func(el *Element) string {
		el.relayout()
		var all string
		for _, u := range el.Editor.layout.units {
			for _, s := range u.surfaces {
				all += s.text + "|"
			}
		}
		return all
	}
	for _, r := range []string{notation.RevealShown, notation.RevealHidden} {
		reveal = r
		for _, pg := range pages {
			n := 0
			for _, u := range open(pg.lines).Editor.layout.units {
				for _, s := range u.surfaces {
					n += len(s.stops)
				}
			}
			for i := range n {
				el := open(pg.lines)
				var at vocab.Place
				k := i
				for _, u := range el.Editor.layout.units {
					for _, s := range u.surfaces {
						if k >= 0 && k < len(s.stops) {
							at = vocab.Place{Stop: s.stopAt(k).caret(), Clicks: 1}
						}
						k -= len(s.stops)
					}
				}
				el.Editor.Do(at, time.Unix(900, 0))
				el.relayout()
				before := shown(el)
				text := pg.text
				if text == "" {
					text = "zq"
				}
				el.client.SetMarkedText(nil, text, ui16(utf16Len(text)))
				composing := shown(el)
				el.client.ReplaceText(nil, text)
				if after := shown(el); composing != after {
					t.Errorf("%s (%s), at %+v: composing shows %q, the commit %q (before %q)", pg.name, reveal, at.Stop, composing, after, before)
				}
			}
		}
	}
}

// Composing over a code block's selected info string shows the preedit in
// its place, and the commit takes it.
func TestAPreeditReplacesASelectedInfoString(t *testing.T) {
	t.Parallel()
	el := newElement(t)
	write(el, "```go")
	typeText(el, "x")
	u := el.Editor.layout.units[0]
	// The fence's stops: its backticks to -3, "go" to -1.
	var info vocab.Place
	for i := range u.surfaces[0].stops {
		if c := u.surfaces[0].stopAt(i).caret(); c.Offset == 0 && c.Stop == -2 {
			info = vocab.Place{Stop: c, Clicks: 2, Over: vocab.Forward}
		}
	}
	el.Editor.Do(vocab.Place{Stop: info.Stop, Clicks: 1}, time.Unix(900, 0))
	el.Editor.Do(info, time.Unix(901, 0))
	el.relayout()
	el.client.SetMarkedText(nil, "字", ui16(1))
	el.relayout()
	if got := el.Editor.layout.units[0].surfaces[0].text; got != "```字\nx\n```" {
		t.Fatalf("composing over the info string shows %q", got)
	}
	el.client.ReplaceText(nil, "字")
	el.relayout()
	if got := el.Editor.layout.units[0].surfaces[0].text; got != "```字\nx\n```" {
		t.Fatalf("the commit over the info string shows %q", got)
	}
}

func imeMountedPage(t *testing.T, before string) (*Element, *pageTester, input.TextInputClient) {
	t.Helper()
	el := newElement(t)
	tt := newTester(t, el.View, 900, 600)
	if before != "" {
		typeText(el, before)
	}
	el.Focus()
	tt.Frame()
	st := tt.TextInputState()
	if !st.Active || st.NoInputMethod || st.Client == nil {
		t.Fatalf("expected active IME wrapper client, got active=%v noIME=%v client=%v", st.Active, st.NoInputMethod, st.Client)
	}
	return el, tt, st.Client
}

func viewClientAtomicCommit(t *testing.T, tt *pageTester, c input.TextInputClient, preedit, commit string) {
	t.Helper()
	c.SetMarkedText(nil, preedit, ui16(utf16Len(preedit)))
	if _, ok := c.MarkedRange(); !ok {
		t.Fatalf("no marked range after SetMarkedText(%q)", preedit)
	}
	c.ReplaceText(nil, commit)
	tt.Frame()
}

// End-to-end reproduction through Etch's real viewTextInputClient wrapper and
// Element.OnTextInput: matches the atomic IME commit path across macOS,
// Windows, and Linux Wayland (zwp_text_input_v3).
func TestIMEThroughViewClientAtomicCommit(t *testing.T) {
	t.Parallel()
	el, tt, c := imeMountedPage(t, "- 字")
	viewClientAtomicCommit(t, tt, c, "you de", "有的")
	if got := pageText(el); got != "字有的" {
		t.Fatalf("commit produced %q", got)
	}
	if el.Editor.Engine.Snapshot().Root().Slot(0).Child(0).Kind() != profile.List {
		t.Fatal("commit lost the list")
	}
	el.Editor.Do(vocab.Undo{}, tt.Now().Add(time.Second))
	tt.Frame()
	if got := pageText(el); got != "字" {
		t.Fatalf("one undo left %q", got)
	}
}

func TestIMEThroughTextCompositionAndInputEvents(t *testing.T) {
	t.Parallel()
	el, tt, _ := imeMountedPage(t, "字")
	tt.SendEvent(uitest.Event{Kind: uitest.TextComposition, Text: "you de", Caret: 6})
	tt.SendEvent(uitest.Event{Kind: uitest.TextInput, Text: "有的"})
	tt.Frame()
	if got := pageText(el); got != "字有的" {
		t.Fatalf("commit produced %q", got)
	}
}

func TestIMEEmptyCommitPreservesRedo(t *testing.T) {
	t.Parallel()
	el, tt, c := imeMountedPage(t, "x")
	el.Editor.Do(vocab.Undo{}, tt.Now().Add(time.Second))
	tt.Frame()
	viewClientAtomicCommit(t, tt, c, "ni", "")
	if pageText(el) != "" {
		t.Fatalf("empty commit produced %q", pageText(el))
	}
	el.Editor.Do(vocab.Redo{}, tt.Now().Add(2*time.Second))
	tt.Frame()
	if got := pageText(el); got != "x" {
		t.Fatalf("redo produced %q", got)
	}
}

func TestIMESelectionHistory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget int
	}{{"default", 0}, {"eviction", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			el := newElementWith(t, engine.Options{HistoryBudget: tc.budget})
			tt := newTester(t, el.View, 900, 600)
			typeText(el, "abcd")
			el.Focus()
			tt.Frame()
			ref, ok := vocab.FirstTextSlot(el.Editor.Engine.Snapshot().Root())
			if !ok {
				t.Fatal("no text slot")
			}
			selectSpan(t, el, ref, 1, 3)
			tt.Frame()
			before := el.Editor.Selection()
			c := tt.TextInputState().Client
			viewClientAtomicCommit(t, tt, c, "you", "有")
			if got := pageText(el); got != "a 有 d" {
				t.Fatalf("commit = %q", got)
			}
			el.Editor.Do(vocab.Undo{}, tt.Now().Add(time.Second))
			tt.Frame()
			if got := pageText(el); got != "abcd" || el.Editor.Selection() != before {
				t.Fatalf("undo = %q, selection %v, want %v", got, el.Editor.Selection(), before)
			}
			el.Editor.Do(vocab.Redo{}, tt.Now().Add(2*time.Second))
			tt.Frame()
			if got := pageText(el); got != "a 有 d" {
				t.Fatalf("redo = %q", got)
			}
		})
	}
}

type imeCorrector struct{}

func (imeCorrector) Check(string, bool) []spelling.Issue { return nil }
func (imeCorrector) Correction(text string, from, to int) string {
	if text[from:to] == "teh" {
		return "the"
	}
	return ""
}

func TestIMECommitAppliesPoliciesOnlyToCommittedText(t *testing.T) {
	spelling.Use(imeCorrector{})
	t.Cleanup(func() { spelling.Use(nil) })
	b, err := manifest.Compile(0, policy.Values{spelling.ID + ".correct": true}, true)
	if err != nil {
		t.Fatal(err)
	}
	prog := b.Program
	for _, tc := range []struct {
		name, preedit, commit, want string
	}{
		{"pairs", "(", "（", "（）"},
		{"markdown", "- ", "—", "—"},
		{"autocorrect", "teh ", "你", "你"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			el, tt, c := imeMountedPage(t, "")
			el.Editor.Engine.SetProgram(prog)
			viewClientAtomicCommit(t, tt, c, tc.preedit, tc.commit)
			isList := el.Editor.Engine.Snapshot().Root().Slot(0).Child(0).Kind() == profile.List
			if got := pageText(el); got != tc.want || isList {
				t.Fatalf("commit = %q, list = %v, want %q", got, isList, tc.want)
			}
		})
	}
}
