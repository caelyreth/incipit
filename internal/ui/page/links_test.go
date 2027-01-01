package page

import (
	"testing"
	"time"

	"ekesti.dev/etch/gfx/text"
	"ekesti.dev/etch/sys/input"
	"ekesti.dev/etch/sys/transfer"
	"ekesti.dev/etch/ui/uitest"
	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

func newLinkElement(t *testing.T, prefix, linkText, urlStr, suffix string) (*Element, *pageTester, text.Rect) {
	t.Helper()
	bundle, err := manifest.Compile(vocab.CapsIn, nil, true)
	if err != nil {
		t.Fatalf("manifest.Compile: %v", err)
	}
	marks := doc.NewInterner()
	linkMark := marks.Intern([]doc.Mark{{
		Kind:  profile.Link,
		Attrs: doc.MakeAttrs(doc.Field{Num: profile.FieldURL, Value: doc.Text(urlStr)}),
	}})
	var items []doc.Item
	if prefix != "" {
		items = append(items, doc.TextItem(prefix, marks.Empty()))
	}
	items = append(items, doc.TextItem(linkText, linkMark))
	if suffix != "" {
		items = append(items, doc.TextItem(suffix, marks.Empty()))
	}
	para := doc.NewNode(profile.Paragraph, doc.Attrs{}, doc.InlineSlot(items...))
	bare, err := doc.NewSnapshot(bundle.Schema, marks, doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), 42)
	if err != nil {
		t.Fatalf("NewSnapshot: %v", err)
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: 1, Nodes: []*doc.Node{para}}); err != nil {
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
	tt := newTester(t, el.View, 900, 500)
	tt.Frame()

	pl := el.Editor.layout
	u := pl.units[0]
	s := u.surfaces[0]
	rg := input.TextRange{Start: s.u16Of(len(prefix), 0), End: s.u16Of(len(prefix)+len(linkText), 0)}
	rects := s.layout.SelectionRects(rg)
	if len(rects) == 0 {
		t.Fatal("link selection rect missing")
	}
	ox, oy := u.origin(s)
	r := glyphBox(s, rects[0])
	r.X += ox
	r.Y += oy
	return el, tt, r
}

func TestSafeLinkURLAllowlist(t *testing.T) {
	t.Parallel()
	allowed := []string{
		"https://example.com/docs?a=1#sec",
		"http://localhost:8080/page",
		"HTTPS://EXAMPLE.ORG",
		"mailto:writer@example.com",
		"  https://incipit.app  ",
	}
	for _, raw := range allowed {
		if _, ok := safeLinkURL(raw); !ok {
			t.Errorf("safeLinkURL(%q) = false, want true", raw)
		}
	}
	denied := []string{
		"",
		"   ",
		"file:///etc/passwd",
		"FILE:///C:/Windows/System32",
		"javascript:alert(1)",
		"JavaScript:void(0)",
		"data:text/html,<script>alert(1)</script>",
		"vbscript:msgbox(1)",
		"ftp://example.com/file",
		"ssh://host/repo",
		"https://",
		"http:///no-host",
		"mailto:",
		"relative/path.md",
		"https://example.com/bad\nline",
	}
	for _, raw := range denied {
		if got, ok := safeLinkURL(raw); ok {
			t.Errorf("safeLinkURL(%q) = (%q, true), want rejected", raw, got)
		}
	}
}

func TestLinkThemeStylingScreenAndPrint(t *testing.T) {
	t.Parallel()
	sem := theme.DefaultSettings().Semantic()
	for name, th := range map[string]present.Theme{
		"screen": Theme(sem),
		"print":  printTheme(sem),
	} {
		st := th.Resolve([]vocab.Group{vocab.GroupText, profile.GroupLink})
		if st.Set&present.SetColor == 0 || st.Color != pack(sem.Accent.Foreground) {
			t.Errorf("%s GroupLink color = %#x, want accent %#x", name, st.Color, pack(sem.Accent.Foreground))
		}
		if st.Set&present.SetLine == 0 || st.Line != present.LineUnder {
			t.Errorf("%s GroupLink line = %v, want LineUnder", name, st.Line)
		}
	}
}

func TestLinkHoverChipCursorAndPrimaryClick(t *testing.T) {
	t.Parallel()
	el, tt, r := newLinkElement(t, "See ", "Incipit", "https://example.com/guide", " now.")
	var opened []string
	el.Editor.OpenURL = func(u string) { opened = append(opened, u) }

	px, py := r.X+r.W/2, r.Y+r.H/2
	wx, wy := px+el.column, py+el.Top-el.offset()

	// Hover without ModPrimary: plain text cursor, no hover chip.
	tt.SendEvent(uitest.Event{Kind: uitest.PointerMove, X: float64(wx), Y: float64(wy), Pointer: input.PointerMouse})
	tt.StepFrame(16 * time.Millisecond)
	if el.hoverLink != nil {
		t.Fatalf("hoverLink without ModPrimary = %+v, want nil", el.hoverLink)
	}
	if cur, ok := el.cursorAt(px, py); ok && cur == input.CursorPointer {
		t.Fatal("cursorAt without ModPrimary returned CursorPointer, want text cursor")
	}

	// Hover with ModPrimary: CursorPointer + hover URL chip populated and painted.
	tt.SendEvent(uitest.Event{Kind: uitest.PointerMove, X: float64(wx), Y: float64(wy), Mods: input.ModPrimary, Pointer: input.PointerMouse})
	tt.StepFrame(16 * time.Millisecond)
	if el.hoverLink == nil || el.hoverLink.target.url != "https://example.com/guide" {
		t.Fatalf("hoverLink with ModPrimary = %+v, want https://example.com/guide", el.hoverLink)
	}
	if cur, ok := el.cursorAt(px, py); !ok || cur != input.CursorPointer {
		t.Fatalf("cursorAt with ModPrimary = (%v, %v), want CursorPointer", cur, ok)
	}

	// ModPrimary + Click opens the allowlisted URL.
	tt.SendEvent(uitest.Event{Kind: uitest.PointerDown, X: float64(wx), Y: float64(wy), Button: 0, Buttons: 1, Clicks: 1, Mods: input.ModPrimary, Pointer: input.PointerMouse})
	tt.SendEvent(uitest.Event{Kind: uitest.PointerUp, X: float64(wx), Y: float64(wy), Button: 0, Buttons: 0, Clicks: 1, Mods: input.ModPrimary, Pointer: input.PointerMouse})
	tt.StepFrame(16 * time.Millisecond)
	if len(opened) != 1 || opened[0] != "https://example.com/guide" {
		t.Fatalf("opened URLs = %v, want [https://example.com/guide]", opened)
	}
	tt.AssertNoDevWarnings(t)
}

func TestLinkRejectedSchemesNeverOpen(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,hi"} {
		t.Run(bad, func(t *testing.T) {
			t.Parallel()
			el, tt, r := newLinkElement(t, "Click ", "here", bad, ".")
			var opened []string
			el.Editor.OpenURL = func(u string) { opened = append(opened, u) }

			px, py := r.X+r.W/2, r.Y+r.H/2
			wx, wy := px+el.column, py+el.Top-el.offset()

			tt.SendEvent(uitest.Event{Kind: uitest.PointerMove, X: float64(wx), Y: float64(wy), Mods: input.ModPrimary, Pointer: input.PointerMouse})
			tt.StepFrame(16 * time.Millisecond)
			if cur, ok := el.cursorAt(px, py); ok && cur == input.CursorPointer {
				t.Fatalf("rejected URL %q showed CursorPointer", bad)
			}
			tt.SendEvent(uitest.Event{Kind: uitest.PointerDown, X: float64(wx), Y: float64(wy), Button: 0, Buttons: 1, Clicks: 1, Mods: input.ModPrimary, Pointer: input.PointerMouse})
			tt.SendEvent(uitest.Event{Kind: uitest.PointerUp, X: float64(wx), Y: float64(wy), Button: 0, Buttons: 0, Clicks: 1, Mods: input.ModPrimary, Pointer: input.PointerMouse})
			tt.StepFrame(16 * time.Millisecond)
			if len(opened) != 0 {
				t.Fatalf("rejected URL %q triggered OpenURL: %v", bad, opened)
			}
		})
	}
}

func TestLinkContextMenuOpenAndCopy(t *testing.T) {
	t.Parallel()
	el, tt, r := newLinkElement(t, "Visit ", "Docs", "https://incipit.example/docs", ".")
	stored := fakeClipboard(el.Editor)
	var opened []string
	el.Editor.OpenURL = func(u string) { opened = append(opened, u) }

	px, py := r.X+r.W/2, r.Y+r.H/2
	wx, wy := px+el.column, py+el.Top-el.offset()

	tt.RightClickAt(wx, wy)
	tt.Advance(50 * time.Millisecond)
	items := tt.Menu()
	has := func(want string) bool {
		for _, it := range items {
			if it == want {
				return true
			}
		}
		return false
	}
	if !has("Open Link") || !has("Copy Link") {
		t.Fatalf("link context menu = %q, want Open Link and Copy Link", items)
	}
	if err := tt.ChooseMenuItem("Open Link"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(50 * time.Millisecond)
	if len(opened) != 1 || opened[0] != "https://incipit.example/docs" {
		t.Fatalf("Open Link menu opened %v, want [https://incipit.example/docs]", opened)
	}

	// Reopen and choose Copy Link.
	tt.RightClickAt(wx, wy)
	tt.Advance(50 * time.Millisecond)
	if err := tt.ChooseMenuItem("Copy Link"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(50 * time.Millisecond)
	got, err := stored.Read(transfer.Text)
	if err != nil || string(got) != "https://incipit.example/docs" {
		t.Fatalf("Copy Link clipboard = (%q, %v), want https://incipit.example/docs", string(got), err)
	}

	// Rejected scheme omits Open Link in context menu.
	elBad, ttBad, rBad := newLinkElement(t, "Bad ", "link", "file:///etc/passwd", ".")
	pxBad, pyBad := rBad.X+rBad.W/2, rBad.Y+rBad.H/2
	ttBad.RightClickAt(pxBad+elBad.column, pyBad+elBad.Top-elBad.offset())
	ttBad.Advance(50 * time.Millisecond)
	for _, it := range ttBad.Menu() {
		if it == "Open Link" {
			t.Fatal("rejected file: link offered Open Link in context menu")
		}
	}
	tt.AssertNoDevWarnings(t)
}
