package syntax

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func mustParseMD(t *testing.T, src string) *doc.Snapshot {
	t.Helper()
	snap, err := CodecFor(FormatMarkdown).Parse([]byte(src))
	if err != nil {
		t.Fatalf("CodecFor(FormatMarkdown).Parse failed: %v\nsrc:\n%s", err, src)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("Validate failed: %v\nsrc:\n%s", err, src)
	}
	return snap
}

func mustEmitMD(t *testing.T, snap *doc.Snapshot) string {
	t.Helper()
	b, err := CodecFor(FormatMarkdown).EmitBytes(snap)
	if err != nil {
		t.Fatalf("CodecFor(FormatMarkdown).EmitBytes failed: %v", err)
	}
	return string(b)
}

// --- 1. Untouched 0-Byte Diff & Edit+Undo 0-Byte Diff -------------------

func TestMDUntouchedZeroByteDiffAndUndoRestoresRaw(t *testing.T) {
	t.Parallel()
	const messy = "\xEF\xBB\xBF---\r\ntitle: Messy Real-World Doc\r\ntags: [ocean, tides]\r\n---\r\n\r\n" +
		"Setext Heading One\r\n==================\r\n\r\n" +
		"    indented := code()\r\n    return indented\r\n\r\n" +
		"~~~rust\r\nfn main() {}\r\n~~~\r\n\r\n" +
		"> Quote line 1\r\nlazy continuation line\r\n\r\n" +
		"* bullet with _underscore_ and [shortcut]\r\n* [X] done task with uppercase X\r\n* third untouched sibling\r\n\r\n" +
		"Paragraph to edit with **bold**, ~~strike~~, `code`, $x^2$, <span class=\"hi\">tag</span>, and &amp; entity.\r\n\r\n" +
		"Name | Value\r\n--- | ---:\r\nTide | 3.2m\r\n\r\n" +
		"<my-very-long-custom-web-component>\r\ninside custom html\r\n\r\n" +
		"[shortcut]: https://example.com/short \"Short Title\"\r\n"

	snap0 := mustParseMD(t, messy)

	// 1. Untouched emit MUST be exact 0-byte diff (preserving BOM, CRLF, Setext, indented code, ~~~, lazy, HTML, etc.).
	if got := mustEmitMD(t, snap0); got != messy {
		t.Fatalf("untouched emit differed:\ngot:  %q\nwant: %q", got, messy)
	}

	// Verify custom HTML tag (>12 chars) parsed as OpaqueBlock{Flavor: "html"}.
	foundCustomHTML := false
	for _, ch := range snap0.Root().Slot(0).Children() {
		if ch.Kind() == profile.OpaqueBlock && attrText(ch, profile.FieldFlavor) == "html" &&
			strings.Contains(ch.Slot(0).Content().Text(), "<my-very-long-custom-web-component>") {
			foundCustomHTML = true
		}
	}
	if !foundCustomHTML {
		t.Fatal("unbounded custom HTML block tag (>12 chars) was not recognized as CM §4.6 type 7 OpaqueBlock")
	}

	// 2. Edit the paragraph (child 6), verify minimal diff + CRLF fidelity, then Undo -> 0-byte diff!
	var target *doc.Node
	for _, ch := range snap0.Root().Slot(0).Children() {
		if ch.Kind() == profile.Paragraph && strings.HasPrefix(ch.Slot(0).Content().Text(), "Paragraph to edit") {
			target = ch
			break
		}
	}
	if target == nil {
		t.Fatal("target paragraph not found")
	}

	tx := snap0.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{
		At:    doc.SlotRef{Node: target.ID(), Slot: 0},
		From:  0,
		To:    9,
		Items: []doc.Item{doc.TextItem("Modified", snap0.Marks().Empty())},
	}); err != nil {
		t.Fatal(err)
	}
	snap1, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	h := doc.NewHistory(0).Push(doc.NewEntry(tx.Steps(), doc.OriginTyping, 0, doc.Selection{}, doc.Selection{}, time.Unix(100, 0)), false)

	edited := mustEmitMD(t, snap1)
	if !strings.Contains(edited, "Setext Heading One\r\n==================") {
		t.Fatalf("untouched Setext heading altered:\n%q", edited)
	}
	if !strings.Contains(edited, "    indented := code()\r\n    return indented") {
		t.Fatalf("untouched indented code altered:\n%q", edited)
	}
	if !strings.Contains(edited, "~~~rust\r\nfn main() {}\r\n~~~") {
		t.Fatalf("untouched tilde fence altered:\n%q", edited)
	}
	if !strings.Contains(edited, "Modified to edit") {
		t.Fatalf("edited paragraph missing:\n%q", edited)
	}
	if !strings.Contains(edited, "<span class=\"hi\">tag</span>") {
		t.Fatalf("flanking inline HTML lost on dirty emit:\n%q", edited)
	}

	// Undo MUST restore Raw -> exact 0-byte diff!
	plan, err := h.Undo(doc.OriginTyping, false)
	if err != nil {
		t.Fatal(err)
	}
	utx := snap1.Begin(doc.Origin{Class: doc.OriginHistory})
	if err := plan.Apply(utx); err != nil {
		t.Fatal(err)
	}
	snapUndone, err := utx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if got := mustEmitMD(t, snapUndone); got != messy {
		t.Fatalf("after Undo, emit != messy (0-byte diff violated):\ngot:  %q\nwant: %q", got, messy)
	}
}

// --- 2. Adversarial Catch 1: Mechanical Container Prefix Rewriting ------

func TestMDMechanicalPrefixRewritingOnContainerMove(t *testing.T) {
	t.Parallel()
	// Quote with weird CM spacing (">foo", "  > bar", ">", lazy line) + inner _em_ and [ref].
	const src = ">_emph_ line\n  > second [ref]\n>\n>third\nlazy tail\n\n[ref]: https://example.com\n"
	snap0 := mustParseMD(t, src)
	quote := snap0.Root().Slot(0).Children()[0]
	if quote.Kind() != profile.Quote {
		t.Fatalf("expected Quote, got %v", quote.Kind())
	}
	p0 := quote.Slot(0).Children()[0]

	// Move p0 OUT of Quote to top-level page (OrigPrefix "> " -> curPrefix "").
	tx := snap0.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Move{
		ID:     p0.ID(),
		Parent: snap0.Root().ID(),
		Slot:   0,
		Index:  1,
	}); err != nil {
		t.Fatal(err)
	}
	snap1, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	// p0's Raw must STILL be intact (doc.Move only dirties parents).
	if prov, ok := snap1.Provenance(p0.ID()); !ok || !prov.Raw.Valid() {
		t.Fatal("Move cleared moved child's Raw!")
	}
	got := mustEmitMD(t, snap1)
	if !strings.Contains(got, "_emph_ line\nsecond [ref]") {
		t.Fatalf("lifted block did not strip CM quote markers cleanly while keeping _emph_ and [ref]:\n%q", got)
	}

	// Now wrap an untouched top-level paragraph with _em_ into a new Quote!
	const src2 = "Untouched _underscore_ [link][r]\n\n[r]: https://example.com\n"
	snap2 := mustParseMD(t, src2)
	para := snap2.Root().Slot(0).Children()[0]
	tx2 := snap2.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx2.Apply(doc.Insert{
		Parent: snap2.Root().ID(),
		Slot:   0,
		Index:  0,
		Nodes:  []*doc.Node{doc.NewNode(profile.Quote, doc.Attrs{}, doc.BlockSlot())},
	}); err != nil {
		t.Fatal(err)
	}
	sMid, err := tx2.Commit()
	if err != nil {
		t.Fatal(err)
	}
	newQ := sMid.Root().Slot(0).Children()[0]
	tx3 := sMid.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx3.Apply(doc.Move{ID: para.ID(), Parent: newQ.ID(), Slot: 0, Index: 0}); err != nil {
		t.Fatal(err)
	}
	sWrapped, err := tx3.Commit()
	if err != nil {
		t.Fatal(err)
	}
	got2 := mustEmitMD(t, sWrapped)
	if !strings.HasPrefix(got2, "> Untouched _underscore_ [link][r]\n") {
		t.Fatalf("wrapped untouched paragraph lost verbatim bytes:\n%q", got2)
	}
}

// --- 3. Adversarial Catch 2: Dirty Link Auto-Upgrade --------------------

func TestMDDirtyLinkAutoUpgrade(t *testing.T) {
	t.Parallel()
	const src = "See [foo], [bar][], and <https://example.com>.\n\n[foo]: https://a.example\n[bar]: https://b.example\n"
	snap0 := mustParseMD(t, src)
	p0 := snap0.Root().Slot(0).Children()[0]
	text := p0.Slot(0).Content().Text()

	// Edit all three link texts inside the same paragraph (preserving their Link marks via InheritedMarks / explicit marks).
	replaceWord := func(snap *doc.Snapshot, oldWord, newWord string) *doc.Snapshot {
		n, _ := snap.Node(p0.ID())
		in := n.Slot(0).Content()
		idx := strings.Index(in.Text(), oldWord)
		if idx < 0 {
			t.Fatalf("%q not found in %q", oldWord, in.Text())
		}
		ms := in.MarksAt(idx + 1)
		tx := snap.Begin(doc.Origin{Class: doc.OriginTyping})
		if err := tx.Apply(doc.EditText{
			At:    doc.SlotRef{Node: p0.ID(), Slot: 0},
			From:  idx,
			To:    idx + len(oldWord),
			Items: []doc.Item{doc.TextItem(newWord, ms)},
		}); err != nil {
			t.Fatal(err)
		}
		next, err := tx.Commit()
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	_ = text
	snap1 := replaceWord(snap0, "foo", "FOO-EDITED")
	snap2 := replaceWord(snap1, "bar", "BAR-EDITED")
	snap3 := replaceWord(snap2, "https://example.com", "CLICK")

	got := mustEmitMD(t, snap3)
	if !strings.Contains(got, "[FOO-EDITED][foo]") {
		t.Fatalf("shortcut ref link did not auto-upgrade to RefFull:\n%q", got)
	}
	if !strings.Contains(got, "[BAR-EDITED][bar]") {
		t.Fatalf("collapsed ref link did not auto-upgrade to RefFull:\n%q", got)
	}
	if !strings.Contains(got, "[CLICK](https://example.com)") {
		t.Fatalf("edited autolink did not auto-upgrade to inline link:\n%q", got)
	}
}

// --- 4. Adversarial Catch 3: CJK Flanking Fallback & Zero Spurious Escapes ---

func TestMDDirtyCJKFlankingFallbackAndCleanEscaping(t *testing.T) {
	t.Parallel()
	schema := defaultMDCodec.Schema()
	marks := doc.NewInterner()

	em := marks.Intern([]doc.Mark{{Kind: profile.Emphasis}})
	strong := marks.Intern([]doc.Mark{{Kind: profile.Strong}})
	strike := marks.Intern([]doc.Mark{{Kind: profile.Strike}})
	emUnder := marks.Intern([]doc.Mark{{Kind: profile.Emphasis, Attrs: doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})}})
	empty := marks.Empty()

	p1 := doc.NewNodeWithID(2, profile.Paragraph, doc.Attrs{}, "a", doc.InlineSlot(
		doc.TextItem("中文", empty),
		doc.TextItem("「引用」", em),
		doc.TextItem("中文 中文", empty),
		doc.TextItem("「粗体」", strong),
		doc.TextItem("中文 中文", empty),
		doc.TextItem("「删除」", strike),
		doc.TextItem("中文", empty),
	))
	p2 := doc.NewNodeWithID(3, profile.Paragraph, doc.Attrs{}, "b", doc.InlineSlot(
		doc.TextItem("intra", empty),
		doc.TextItem("word", emUnder),
		doc.TextItem("test and clean: 2 * 3 = 6, foo_bar_baz, $5 and $10, a < b, 100%", empty),
	))
	p3 := doc.NewNodeWithID(4, profile.Paragraph, doc.Attrs{}, "c", doc.InlineSlot(
		doc.TextItem("[ref]: https://example.com\n[^1]: footnote\n<div>block\n<custom-very-long-element>", empty),
	))
	root := doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot(p1, p2, p3))
	snap, err := doc.NewSnapshot(schema, marks, root, 10)
	if err != nil {
		t.Fatal(err)
	}

	got := mustEmitMD(t, snap)
	if !strings.Contains(got, "中文<em>「引用」</em>中文") {
		t.Fatalf("missing CJK <em> fallback:\n%s", got)
	}
	if !strings.Contains(got, "中文<strong>「粗体」</strong>中文") {
		t.Fatalf("missing CJK <strong> fallback:\n%s", got)
	}
	if !strings.Contains(got, "中文<del>「删除」</del>中文") {
		t.Fatalf("missing CJK <del> fallback:\n%s", got)
	}
	if !strings.Contains(got, "intra*word*test") {
		t.Fatalf("intraword _ did not switch to *:\n%s", got)
	}
	if !strings.Contains(got, "2 * 3 = 6, foo_bar_baz, $5 and $10, a < b, 100%") {
		t.Fatalf("spurious escapes added to clean prose:\n%s", got)
	}
	if !strings.Contains(got, `\[ref]: https://example.com`) ||
		!strings.Contains(got, `\[^1]: footnote`) ||
		!strings.Contains(got, `\<div>block`) ||
		!strings.Contains(got, `\<custom-very-long-element>`) {
		t.Fatalf("BOL escaping missed refdef/footnote/HTML line:\n%s", got)
	}
}

// --- 5. Adversarial Catch 4 & 5: Frontmatter, LeadTrivia, MDToIn, InToMD ---

func TestMDFrontmatterAndLeadTriviaGuards(t *testing.T) {
	t.Parallel()
	// Unclosed byte-0 --- MUST fall back to Divider (not frontmatter!).
	snapUnclosed := mustParseMD(t, "---\nnot frontmatter\n")
	if k := snapUnclosed.Root().Slot(0).Children()[0].Kind(); k != profile.Divider {
		t.Fatalf("unclosed byte-0 --- parsed as %v, want Divider", k)
	}
	// Byte-0 --- followed by blank line MUST fall back to Divider.
	snapBlank := mustParseMD(t, "---\n\n---\n")
	if k := snapBlank.Root().Slot(0).Children()[0].Kind(); k != profile.Divider {
		t.Fatalf("byte-0 --- + blank line parsed as %v, want Divider", k)
	}

	// LeadTrivia guard: deleting block 0 MUST NOT emit leading blank lines on new block 0!
	snap := mustParseMD(t, "First\n\n\nSecond\n")
	b0 := snap.Root().Slot(0).Children()[0]
	tx := snap.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Remove{IDs: []doc.ID{b0.ID()}}); err != nil {
		t.Fatal(err)
	}
	afterDel, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if got := mustEmitMD(t, afterDel); got != "Second\n" {
		t.Fatalf("deleting block 0 leaked inter-block LeadTrivia: %q", got)
	}

	// Inserting a brand-new block at index 1 MUST synthesize "\n\n" separator!
	txIns := afterDel.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := txIns.Apply(doc.Insert{
		Parent: afterDel.Root().ID(),
		Slot:   0,
		Index:  1,
		Nodes:  []*doc.Node{profile.NewParagraph(doc.TextItem("Third", afterDel.Marks().Empty()))},
	}); err != nil {
		t.Fatal(err)
	}
	afterIns, err := txIns.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if got := mustEmitMD(t, afterIns); got != "Second\n\nThird\n" {
		t.Fatalf("inserted block fused without separator: %q", got)
	}
}

func TestMDToInCompleteUpgradeAndIdempotentRoundTrip(t *testing.T) {
	t.Parallel()
	const md = `---
title: Quiet Tides
created: 2026-12-01
tags: [ocean, tides]
ghost.slug: quiet-tides
---

Setext Title
============

Paragraph with [**bold** ` + "`code`" + `][used], _em_, ~~strike~~, $x^2$, <span>hi</span>, and footnote[^1].

    indented_code()

~~~go
fmt.Println("hi")
~~~

> Quoted paragraph
lazy line

* [ ] open task
* [x] done task
  1) nested ordered

| Col A | Col B |
| :--- | ---: |
| one<br>two | 42 |

![Bay at dawn](assets/bay.png)

<div class="raw">keep me</div>

[^1]: Footnote body text

[used]: https://example.com/used
[valid.key]: https://example.com/valid-unref
[1]: https://example.com/numeric-unref
[My Ref]: https://example.com/spaced-unref
[titled]: https://example.com/titled "Has Title"
`
	inBytes, err := MDToIn([]byte(md))
	if err != nil {
		t.Fatalf("MDToIn failed: %v", err)
	}
	inStr := string(inBytes)

	// Verify key semantic upgrades:
	checks := []struct {
		desc, substr string
	}{
		{"flat frontmatter -> /meta", "/meta\n/title = Quiet Tides"},
		{"setext -> = heading", "= Setext Title"},
		{"referenced ref-link inlined", "[**bold** `code`](https://example.com/used)"},
		{"valid unref refdef -> /ref", "/ref\n/valid.key = https://example.com/valid-unref\n/"},
		{"non-key/titled unref refdef -> /raw refdef", "/raw refdef\n"},
		{"raw HTML block -> /raw html", "/raw html\n<div class=\"raw\">keep me</div>\n/"},
		{"inline HTML -> /raw[...](html)", "/raw[<span>](html)"},
		{"table <br> -> |+ continuation row", "|+ two |  |"},
		{"task items -> -- / -+", "-- open task\n-+ done task"},
		{"footnote ref -> /fn[1]", "/fn[1]"},
	}
	for _, c := range checks {
		if !strings.Contains(inStr, c.substr) {
			t.Errorf("%s missing %q in:\n%s", c.desc, c.substr, inStr)
		}
	}
	if strings.Contains(inStr, "[used]:") {
		t.Errorf("referenced [used] refdef was not dropped after inlining:\n%s", inStr)
	}

	// Canonical round-trip check under FormatIn Parse -> Validate -> EmitBytes!
	inCodec := CodecFor(FormatIn)
	snap1, err := inCodec.Parse(inBytes)
	if err != nil {
		t.Fatalf("Parse(MDToIn) failed: %v\n%s", err, inStr)
	}
	if err := snap1.Validate(); err != nil {
		t.Fatalf("Validate(Parse(MDToIn)) failed: %v", err)
	}
	reEmitted, err := inCodec.EmitBytes(stripProv(snap1))
	if err != nil {
		t.Fatalf("EmitBytes failed: %v", err)
	}
	if string(reEmitted) != inStr {
		t.Fatalf("MDToIn output was not canonical .in v1:\nfirst:\n%s\nsecond:\n%s", inStr, string(reEmitted))
	}
}

func TestInToMDStripsCommentsAndReportsLosses(t *testing.T) {
	t.Parallel()
	const inDoc = `/meta
/title = Draft
/

= Title ^h1

Visible paragraph with /ruby[漢字](かんじ) and /math[sum_(i=1)^n i](typst).

/comment
/author = alice
Private margin note.
/

/figure assets/bay.png
/align = start
/span = 750
Caption
/

/table
/columns = start 120 fit, end
/header = false
| A | B |
/
`
	snap := mustParseIn(t, inDoc)
	mdBytes, loss, err := InToMD(snap, func(m string) string { return "media/" + m })
	if err != nil {
		t.Fatalf("InToMD failed: %v", err)
	}
	mdStr := string(mdBytes)
	if strings.Contains(mdStr, "Private margin note") {
		t.Fatalf("writing-only /comment leaked into Markdown export:\n%s", mdStr)
	}
	if !strings.Contains(mdStr, "![Caption](media/assets/bay.png)") {
		t.Fatalf("picture resolver not applied:\n%s", mdStr)
	}
	if !strings.Contains(mdStr, "漢字") {
		t.Fatalf("inline extension text not unwrapped cleanly:\n%s", mdStr)
	}
	if loss.Empty() {
		t.Fatal("expected non-empty LossReport for .in-only features")
	}
	wantKinds := []string{"meta", "anchor", "comment", "figure.layout", "table.header", "table.layout", "ext.inline", "math.typst"}
	seen := map[string]bool{}
	for _, it := range loss.Items {
		seen[it.Kind] = true
	}
	for _, wk := range wantKinds {
		if !seen[wk] {
			t.Errorf("LossReport missing %q (got %+v)", wk, loss.Items)
		}
	}
}

// --- 6. Clipboard Slice, Document Export, and LocalPictures -------------

func TestParseAndEmitMarkdownSliceAndLocalPictures(t *testing.T) {
	t.Parallel()
	// Plain unformatted text -> formatted=false.
	if _, ok := ParseMarkdownSlice("just plain text", MarkdownSliceOptions{}); ok {
		t.Fatal("plain text unexpectedly reported formatted=true")
	}
	// Setext headings MUST be disabled on paste so "foo\n---" is not a heading!
	if sl, ok := ParseMarkdownSlice("hello\n---", MarkdownSliceOptions{}); ok {
		for _, n := range sl.Nodes {
			if n.Kind() == profile.Heading {
				t.Fatal("Setext heading triggered on clipboard paste!")
			}
		}
	}
	// Formatted Markdown slice round-trips through EmitMarkdownSlice.
	sl, ok := ParseMarkdownSlice("# Title\n\nHello **world** and `code`", MarkdownSliceOptions{})
	if !ok || len(sl.Nodes) != 2 {
		t.Fatalf("ParseMarkdownSlice got ok=%v nodes=%d", ok, len(sl.Nodes))
	}
	out := EmitMarkdownSlice(sl)
	if !strings.Contains(out, "# Title") || !strings.Contains(out, "**world**") || !strings.Contains(out, "`code`") {
		t.Fatalf("EmitMarkdownSlice = %q", out)
	}

	// LocalPictures skips code blocks and remote URLs.
	mdPics := "![remote](https://example.com/a.png)\n\n![local](/tmp/bay.png)\n\n```\n![ignored](/tmp/in-code.png)\n```\n"
	pics := LocalPictures(mdPics, func(p string) bool { return strings.HasSuffix(p, ".png") })
	if len(pics) != 1 || pics[0].Path != "/tmp/bay.png" || pics[0].Alt != "local" {
		t.Fatalf("LocalPictures = %+v", pics)
	}
	if p, ok := localFileFor("file:///Users/test/a%20b.png", "darwin"); !ok || p != "/Users/test/a b.png" {
		t.Fatalf("localFileFor file:// = %q, %v", p, ok)
	}
	if p, ok := localFileFor(`C:\pics\bay.png`, "windows"); !ok || p == "" {
		t.Fatalf("localFileFor windows = %q, %v", p, ok)
	}
}

// --- 7. 500 Arbitrary-Byte Fuzz Inputs ----------------------------------

func TestMDFuzz500ArbitraryInputs(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(11223344, 55667788))
	charset := []byte("abc123 \t\n\r#>-*+_=~`$^[]()<>|\\&!;:'\"中\x00\x1a\x7f\xfe\xff")

	for i := range 500 {
		n := rng.IntN(512)
		buf := make([]byte, n)
		for j := range buf {
			if rng.IntN(5) == 0 {
				buf[j] = byte(rng.IntN(256))
			} else {
				buf[j] = charset[rng.IntN(len(charset))]
			}
		}
		mdCodec := CodecFor(FormatMarkdown)
		snap, err := mdCodec.Parse(buf)
		if err != nil {
			t.Fatalf("fuzz %d: Parse error: %v", i, err)
		}
		if err := snap.Validate(); err != nil {
			t.Fatalf("fuzz %d: Validate error: %v", i, err)
		}
		if _, err := mdCodec.EmitBytes(snap); err != nil {
			t.Fatalf("fuzz %d: EmitBytes untouched error: %v", i, err)
		}
		if _, err := mdCodec.EmitBytes(stripProv(snap)); err != nil {
			t.Fatalf("fuzz %d: EmitBytes dirty error: %v", i, err)
		}
	}
}

// --- 8. 12 x 50 KiB Linear-Time O(n) DoS Suite --------------------------

func TestMDLinearTimeDoS12x50K(t *testing.T) {
	t.Parallel()
	const N = 50_000
	payloads := []struct {
		name string
		data string
	}{
		{"unclosed-star", strings.Repeat("*a ", N/3)},
		{"unclosed-underscore", strings.Repeat("_a ", N/3)},
		{"unclosed-tilde", strings.Repeat("~~a ", N/4)},
		{"unclosed-backtick", strings.Repeat("`a ", N/3)},
		{"unclosed-bracket", strings.Repeat("[a", N/2)},
		{"unclosed-link-paren", strings.Repeat("[a](", N/4)},
		{"unclosed-angle", strings.Repeat("<a ", N/3)},
		{"unclosed-dollar", strings.Repeat("$a ", N/3)},
		{"repeated-entity", strings.Repeat("&amp", N/4)},
		{"deep-quotes", strings.Repeat("> ", 500) + "deep"},
		{"deep-lists", func() string {
			var b strings.Builder
			for i := range 200 {
				b.WriteString(strings.Repeat("  ", i))
				b.WriteString("- item\n")
			}
			return b.String()
		}()},
		{"rule-of-3-stars", strings.Repeat("a***b***", N/8)},
	}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			snap, err := CodecFor(FormatMarkdown).Parse([]byte(tc.data))
			if err != nil {
				t.Fatalf("Parse error: %v", err)
			}
			if err := snap.Validate(); err != nil {
				t.Fatalf("Validate error: %v", err)
			}
			if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
				t.Fatalf("%s took %v (possible super-linear blowup!)", tc.name, elapsed)
			}
		})
	}
}

// --- 9. 1 MiB Throughput Benchmarks -------------------------------------

func make1MiBMDDoc() []byte {
	const unit = `## Section Heading

Paragraph with *emphasis*, **strong**, ~~strike~~, ` + "`code`" + `, $E = mc^2$, and [a link](https://example.com/tide).
Second line with _underscores_ and &amp; entity.

- bullet item one
  - nested child item
- [ ] open task item
- [x] done task item

` + "```go\nfunc tide(x int) int {\n\treturn x * 2\n}\n```" + `

| Name | Value | Unit |
| :--- | :---: | ---: |
| High | 3.2 | m |

`
	var b strings.Builder
	b.WriteString("---\ntitle: Benchmark Document\ntags: [bench, perf]\n---\n\n")
	for b.Len() < 1<<20 {
		b.WriteString(unit)
	}
	return []byte(b.String())
}

func BenchmarkParseMD_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	codec := CodecFor(FormatMarkdown)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := codec.Parse(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEmitMD_Untouched_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	codec := CodecFor(FormatMarkdown)
	snap, err := codec.Parse(data)
	if err != nil {
		b.Fatal(err)
	}
	var out bytes.Buffer
	out.Grow(len(data))
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		if err := codec.Emit(&out, snap); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEmitMD_Dirty_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	codec := CodecFor(FormatMarkdown)
	snap, err := codec.Parse(data)
	if err != nil {
		b.Fatal(err)
	}
	dirty := stripProv(snap)
	var out bytes.Buffer
	out.Grow(len(data))
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		if err := codec.Emit(&out, dirty); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMDToIn_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := MDToIn(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScanMetaMD_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	b.ResetTimer()
	for b.Loop() {
		hdr, ok := defaultMDCodec.ScanMeta(data)
		if !ok || hdr.Title != "Benchmark Document" {
			b.Fatal("ScanMeta failed")
		}
	}
}

// --- 10. Untouched Emit Fast Path, ScanMeta, and Recursive Scratch Reuse ---

func TestMDUntouchedEmitFastPathAndFormatGuard(t *testing.T) {
	t.Parallel()
	const raw = "\xEF\xBB\xBF---\r\ntitle: Fast Path\r\n---\r\n\r\n# Heading\r\n\r\nUntouched _emphasis_ line.\r\n"
	snap := mustParseMD(t, raw)

	sf, ok := snap.UntouchedSource()
	if !ok || sf == nil {
		t.Fatal("expected UntouchedSource() == true for freshly parsed Markdown snapshot")
	}
	if sf.Format != uint8(FormatMarkdown) {
		t.Fatalf("SourceFile.Format = %d, want %d (FormatMarkdown)", sf.Format, FormatMarkdown)
	}
	if got := mustEmitMD(t, snap); got != raw {
		t.Fatalf("untouched emit mismatch:\ngot:  %q\nwant: %q", got, raw)
	}

	// Mutating via Tx.Commit must clear UntouchedSource and fall back to normal emit.
	var para *doc.Node
	for _, ch := range snap.Root().Slot(0).Children() {
		if ch.Kind() == profile.Paragraph {
			para = ch
			break
		}
	}
	if para == nil {
		t.Fatal("paragraph not found")
	}
	tx := snap.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{
		At:    doc.SlotRef{Node: para.ID(), Slot: 0},
		From:  0,
		To:    9,
		Items: []doc.Item{doc.TextItem("Modified", snap.Marks().Empty())},
	}); err != nil {
		t.Fatal(err)
	}
	edited, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := edited.UntouchedSource(); ok {
		t.Fatal("expected UntouchedSource() == false after Tx.Commit")
	}
	gotEdited := mustEmitMD(t, edited)
	if !strings.HasPrefix(gotEdited, "\xEF\xBB\xBF---\r\ntitle: Fast Path\r\n---\r\n") || !strings.Contains(gotEdited, "Modified _emphasis_ line.") {
		t.Fatalf("dirty fallback emit failed:\n%q", gotEdited)
	}

	// Format guard: UntouchedSource with Format != FormatMarkdown MUST NOT trigger MD fast path!
	for _, wrongFmt := range []uint8{0, uint8(FormatIn)} {
		sentinel := []byte("WRONG-FORMAT-SENTINEL-BYTES")
		wrongSF := &doc.SourceFile{Bytes: sentinel, Format: wrongFmt}
		bare := stripProv(snap).WithProvenance(wrongSF, nil)
		if gotSF, intact := bare.UntouchedSource(); !intact || gotSF != wrongSF {
			t.Fatalf("setup failed for format=%d: intact=%v", wrongFmt, intact)
		}
		out := mustEmitMD(t, bare)
		if out == string(sentinel) {
			t.Fatalf("EmitMD fast path erroneously triggered for SourceFile.Format=%d", wrongFmt)
		}
		if !strings.Contains(out, "# Heading") || !strings.Contains(out, "Untouched _emphasis_ line.") {
			t.Fatalf("EmitMD fallback output for format=%d unexpected:\n%q", wrongFmt, out)
		}
	}

	// Cross-format FormatIn -> FormatMarkdown must NOT trigger untouched fast path or leak .in raw slices.
	inSnap, err := CodecFor(FormatIn).Parse([]byte("= In Heading\n\nHello *world*\n"))
	if err != nil {
		t.Fatal(err)
	}
	gotCross := mustEmitMD(t, inSnap)
	if strings.HasPrefix(gotCross, "= In Heading") || !strings.Contains(gotCross, "# In Heading") {
		t.Fatalf("cross-format ParseIn -> EmitMD leaked .in raw bytes:\n%q", gotCross)
	}
}

func TestMDCodecScanMeta(t *testing.T) {
	t.Parallel()

	// 1. YAML with BOM, CRLF, quoted values, inline [a, b] tags, extra, raw line, and "..." closer.
	yamlDoc := "\xEF\xBB\xBF---\r\n" +
		"id: \"01J9X4\"\r\n" +
		"title: 'Ocean Tides'\r\n" +
		"created: 2027-01-01\r\n" +
		"updated: 2027-01-02\r\n" +
		"tags: [ocean, \"deep tides\", 'bay']\r\n" +
		"author: Caelyreth\r\n" +
		"# raw comment line\r\n" +
		"...\r\n\r\n# Body\r\n"
	hdr, ok := defaultMDCodec.ScanMeta([]byte(yamlDoc))
	if !ok || hdr == nil {
		t.Fatal("ScanMeta missed BOM+CRLF YAML frontmatter")
	}
	if hdr.ID != "01J9X4" || hdr.Title != "Ocean Tides" || hdr.Created != "2027-01-01" || hdr.Updated != "2027-01-02" {
		t.Fatalf("unexpected YAML MetaHeader: %+v", hdr)
	}
	wantTags := []string{"ocean", "deep tides", "bay"}
	if len(hdr.Tags) != len(wantTags) {
		t.Fatalf("YAML tags = %v, want %v", hdr.Tags, wantTags)
	}
	for i, wt := range wantTags {
		if hdr.Tags[i] != wt {
			t.Fatalf("YAML tag[%d] = %q, want %q", i, hdr.Tags[i], wt)
		}
	}
	if len(hdr.Extra) != 1 || hdr.Extra[0] != (KV{Key: "author", Value: "Caelyreth"}) {
		t.Fatalf("YAML Extra = %+v", hdr.Extra)
	}
	if len(hdr.RawLines) != 1 || hdr.RawLines[0] != "# raw comment line" {
		t.Fatalf("YAML RawLines = %+v", hdr.RawLines)
	}
	if !strings.HasSuffix(yamlDoc[:hdr.EndByte], "...") {
		t.Fatalf("EndByte = %d, prefix ends with %q", hdr.EndByte, yamlDoc[:hdr.EndByte])
	}

	// 2. YAML multi-line `- tag` list under `tags:` (indented and unindented) + comma-separated tags.
	yamlListDoc := "---\n" +
		"title: List Tags\n" +
		"tags:\n" +
		"  - alpha\n" +
		"  - \"beta gamma\"\n" +
		"- 'delta'\n" +
		"updated: 2027-01-03\n" +
		"---\n\nBody\n"
	hdrList, ok := defaultMDCodec.ScanMeta([]byte(yamlListDoc))
	if !ok || hdrList == nil {
		t.Fatal("ScanMeta missed YAML block-list tags frontmatter")
	}
	wantListTags := []string{"alpha", "beta gamma", "delta"}
	if hdrList.Title != "List Tags" || hdrList.Updated != "2027-01-03" || len(hdrList.Tags) != len(wantListTags) {
		t.Fatalf("unexpected YAML list MetaHeader: %+v", hdrList)
	}
	for i, wt := range wantListTags {
		if hdrList.Tags[i] != wt {
			t.Fatalf("YAML list tag[%d] = %q, want %q", i, hdrList.Tags[i], wt)
		}
	}

	csvTagsDoc := "---\ntags: one, two, three\n---\n"
	if hdrCSV, ok := defaultMDCodec.ScanMeta([]byte(csvTagsDoc)); !ok || len(hdrCSV.Tags) != 3 || hdrCSV.Tags[1] != "two" {
		t.Fatalf("comma-separated tags = %+v, %v", hdrCSV, ok)
	}

	// 3. TOML frontmatter (`+++ ... +++`).
	tomlDoc := "+++\n" +
		"id = \"toml-1\"\n" +
		"title = \"TOML Note\"\n" +
		"created = \"2027-01-01\"\n" +
		"updated = \"2027-01-02\"\n" +
		"tags = [\"go\", \"markdown\"]\n" +
		"slug = \"toml-note\"\n" +
		"+++\n\nHello\n"
	hdrToml, ok := defaultMDCodec.ScanMeta([]byte(tomlDoc))
	if !ok || hdrToml == nil {
		t.Fatal("ScanMeta missed TOML frontmatter")
	}
	if hdrToml.ID != "toml-1" || hdrToml.Title != "TOML Note" || hdrToml.Created != "2027-01-01" || hdrToml.Updated != "2027-01-02" {
		t.Fatalf("unexpected TOML MetaHeader: %+v", hdrToml)
	}
	if len(hdrToml.Tags) != 2 || hdrToml.Tags[0] != "go" || hdrToml.Tags[1] != "markdown" {
		t.Fatalf("TOML tags = %v", hdrToml.Tags)
	}
	if len(hdrToml.Extra) != 1 || hdrToml.Extra[0] != (KV{Key: "slug", Value: "toml-note"}) {
		t.Fatalf("TOML Extra = %+v", hdrToml.Extra)
	}

	// 4. Negative cases: unclosed, blank line after open, non-byte-0 ---, empty, disabled cap.
	negCases := []struct {
		name string
		src  string
	}{
		{"empty", ""},
		{"unclosed-yaml", "---\ntitle: Unclosed\nno closing fence\n"},
		{"unclosed-toml", "+++\ntitle = \"Unclosed\"\n"},
		{"blank-after-open", "---\n\n---\n"},
		{"non-byte-0-leading-nl", "\n---\ntitle: Late\n---\n"},
		{"non-byte-0-mid-doc", "# Title\n\n---\ntitle: Mid\n---\n"},
		{"indented-open", " ---\ntitle: Indented\n---\n"},
		{"plain-doc", "# Just Markdown\n\nHello world.\n"},
	}
	for _, tc := range negCases {
		if h, ok := defaultMDCodec.ScanMeta([]byte(tc.src)); ok || h != nil {
			t.Errorf("%s: expected (nil, false), got (%+v, %v)", tc.name, h, ok)
		}
	}
	noFMCodec := newMDCodecWithSchema(defaultMDCodec.Schema(), vocab.CapsMarkdown&^vocab.CapFrontmatter)
	if h, ok := noFMCodec.ScanMeta([]byte(yamlDoc)); ok || h != nil {
		t.Fatalf("ScanMeta with CapFrontmatter disabled returned (%+v, %v)", h, ok)
	}

	// 5. O(|frontmatter|) latency check on 1 MiB document!
	bigDoc := make1MiBMDDoc()
	_, _ = defaultMDCodec.ScanMeta(bigDoc)
	start := time.Now()
	const iters = 200
	for range iters {
		h, ok := defaultMDCodec.ScanMeta(bigDoc)
		if !ok || h.Title != "Benchmark Document" {
			t.Fatal("ScanMeta on 1 MiB doc failed")
		}
	}
	if perCall := time.Since(start) / iters; perCall > 50*time.Microsecond {
		t.Fatalf("ScanMeta on 1 MiB doc took %v/op (not O(|frontmatter|)!)", perCall)
	}

	// Fast-reject on 1 MiB doc with no frontmatter.
	noFMBig := []byte(strings.Repeat("Regular paragraph text without any frontmatter.\n\n", 20000))
	start = time.Now()
	for range iters {
		if h, ok := defaultMDCodec.ScanMeta(noFMBig); ok || h != nil {
			t.Fatal("unexpected frontmatter match on plain 1 MiB doc")
		}
	}
	if perCall := time.Since(start) / iters; perCall > 50*time.Microsecond {
		t.Fatalf("ScanMeta fast-reject on 1 MiB doc took %v/op", perCall)
	}
}

func TestMDRecursiveLinkInlineScratchNoAliasing(t *testing.T) {
	t.Parallel()
	const src = "Before &amp; [*em* **strong** ~~strike~~ `code` &lt;tag&gt;](https://example.com/1 \"Title 1\") and [](https://empty.example) and [plain](https://example.com/2) after &amp; end.\n\n" +
		"**Outer bold with [_inner em_ and &quot;quoted&quot;](https://example.com/3) still bold** and *outer em*.\n\n" +
		"Escape \\*before\\* [label with \\*esc\\* and &amp; entity](https://example.com/4) and \\[not link\\].\n\n" +
		"Ref link [**bold ref** &amp; _em_][r1] tail.\n\n" +
		"[r1]: https://example.com/r1 \"Ref Title\"\n"

	snap := mustParseMD(t, src)
	children := snap.Root().Slot(0).Children()
	if len(children) != 5 {
		t.Fatalf("got %d blocks, want 5", len(children))
	}

	// Paragraph 0: check decoded text & marks (including unconsumed empty link [](https://empty.example)).
	p0In := children[0].Slot(0).Content()
	wantP0 := "Before & em strong strike code <tag> and [](https://empty.example) and plain after & end."
	if got := p0In.Text(); got != wantP0 {
		t.Fatalf("p0 text:\ngot:  %q\nwant: %q", got, wantP0)
	}
	var seenEmLink, seenStrongLink, seenStrikeLink, seenCodeLink, seenPlainLink bool
	p0In.Each(func(_ int, it doc.Item) bool {
		if it.Marks == nil {
			return true
		}
		if url, title, _, _, isLink := linkInfoOf(it.Marks); isLink {
			if url == "https://example.com/1" && title == "Title 1" {
				if it.Text == "em" && it.Marks.Has(profile.Emphasis) {
					seenEmLink = true
				}
				if it.Text == "strong" && it.Marks.Has(profile.Strong) {
					seenStrongLink = true
				}
				if it.Text == "strike" && it.Marks.Has(profile.Strike) {
					seenStrikeLink = true
				}
				if it.Text == "code" && it.Marks.Has(profile.CodeMark) {
					seenCodeLink = true
				}
			}
			if url == "https://example.com/2" && it.Text == "plain" {
				seenPlainLink = true
			}
		}
		return true
	})
	if !seenEmLink || !seenStrongLink || !seenStrikeLink || !seenCodeLink || !seenPlainLink {
		t.Fatalf("p0 missing expected link marks: em=%v strong=%v strike=%v code=%v plain=%v",
			seenEmLink, seenStrongLink, seenStrikeLink, seenCodeLink, seenPlainLink)
	}

	// Paragraph 1: outer strong merges cleanly into inner link marks without corrupting outer text.
	p1In := children[1].Slot(0).Content()
	wantP1 := "Outer bold with inner em and \"quoted\" still bold and outer em."
	if got := p1In.Text(); got != wantP1 {
		t.Fatalf("p1 text:\ngot:  %q\nwant: %q", got, wantP1)
	}
	foundInnerEmStrongLink := false
	p1In.Each(func(_ int, it doc.Item) bool {
		if it.Text == "inner em" && it.Marks != nil &&
			it.Marks.Has(profile.Emphasis) && it.Marks.Has(profile.Strong) && it.Marks.Has(profile.Link) {
			foundInnerEmStrongLink = true
		}
		return true
	})
	if !foundInnerEmStrongLink {
		t.Fatal("p1 did not preserve merged Strong+Emphasis+Link on inner link label")
	}

	// Paragraph 2: escapes & entities inside and around link.
	p2In := children[2].Slot(0).Content()
	wantP2 := "Escape *before* label with *esc* and & entity and [not link]."
	if got := p2In.Text(); got != wantP2 {
		t.Fatalf("p2 text:\ngot:  %q\nwant: %q", got, wantP2)
	}

	// Paragraph 3: reference link with formatted label.
	p3In := children[3].Slot(0).Content()
	wantP3 := "Ref link bold ref & em tail."
	if got := p3In.Text(); got != wantP3 {
		t.Fatalf("p3 text:\ngot:  %q\nwant: %q", got, wantP3)
	}
	foundRefLink := false
	p3In.Each(func(_ int, it doc.Item) bool {
		if url, title, style, refLbl, ok := linkInfoOf(it.Marks); ok &&
			url == "https://example.com/r1" && title == "Ref Title" && style == profile.LinkRefFull && refLbl == "r1" {
			foundRefLink = true
		}
		return true
	})
	if !foundRefLink {
		t.Fatal("p3 reference link metadata lost or aliased")
	}

	// Dirty emit and re-parse must preserve all text identically.
	dirtyMD := mustEmitMD(t, stripProv(snap))
	reparsed := mustParseMD(t, dirtyMD)
	for i := range 4 {
		got := reparsed.Root().Slot(0).Children()[i].Slot(0).Content().Text()
		want := children[i].Slot(0).Content().Text()
		if got != want {
			t.Fatalf("dirty reparse block %d mismatch:\ngot:  %q\nwant: %q", i, got, want)
		}
	}
}

func TestMDDirtyEmitMultilinePlainLinkBOLEscaping(t *testing.T) {
	t.Parallel()
	schema := defaultMDCodec.Schema()
	marks := doc.NewInterner()
	empty := marks.Empty()

	linkPlain := marks.Intern([]doc.Mark{{
		Kind:  profile.Link,
		Attrs: buildLinkAttrs(nil, "https://example.com", "", profile.LinkInline, ""),
	}})
	linkMultilineTitle := marks.Intern([]doc.Mark{{
		Kind:  profile.Link,
		Attrs: buildLinkAttrs(nil, "https://example.com/t", "line1\n# title", profile.LinkInline, ""),
	}})

	p1 := doc.NewNodeWithID(2, profile.Paragraph, doc.Attrs{}, "a", doc.InlineSlot(
		doc.TextItem("hello ", empty),
		doc.TextItem("line1\n# heading", linkPlain),
	))
	p2 := doc.NewNodeWithID(3, profile.Paragraph, doc.Attrs{}, "b", doc.InlineSlot(
		doc.TextItem("hello ", empty),
		doc.TextItem("titled", linkMultilineTitle),
	))
	h1 := doc.NewNodeWithID(4, profile.Heading, doc.Attrs{}, "c", doc.InlineSlot(
		doc.TextItem("head ", empty),
		doc.TextItem("titled", linkMultilineTitle),
	))
	root := doc.NewNodeWithID(1, profile.Page, doc.Attrs{}, "", doc.BlockSlot(p1, p2, h1))
	snap, err := doc.NewSnapshot(schema, marks, root, 10)
	if err != nil {
		t.Fatal(err)
	}

	got := mustEmitMD(t, snap)
	if !strings.Contains(got, "hello [line1\n\\# heading](https://example.com)") {
		t.Fatalf("multiline plain link did not escape BOL '# heading':\n%q", got)
	}
	if !strings.Contains(got, "hello [titled](https://example.com/t \"line1\n\\# title\")") {
		t.Fatalf("multiline link title did not escape BOL '# title':\n%q", got)
	}
	if !strings.Contains(got, "# head [titled](https://example.com/t \"line1 # title\")") {
		t.Fatalf("multiline link title inside ATX heading was not flattened to single line:\n%q", got)
	}
}

func TestMDToInSnapshotParityAndEdgeCases(t *testing.T) {
	t.Parallel()

	// Nil snapshot and empty input edge cases.
	emptySnap, err := MDToInSnapshot(nil)
	if err != nil {
		t.Fatalf("MDToInSnapshot(nil) error: %v", err)
	}
	if err := emptySnap.Validate(); err != nil {
		t.Fatalf("MDToInSnapshot(nil) invalid: %v", err)
	}
	if len(emptySnap.Root().Slot(0).Children()) != 0 {
		t.Fatalf("MDToInSnapshot(nil) had %d children, want 0", len(emptySnap.Root().Slot(0).Children()))
	}
	if out, err := MDToIn(nil); err != nil || out != nil {
		t.Fatalf("MDToIn(nil) = (%q, %v), want (nil, nil)", out, err)
	}

	cases := []struct {
		name     string
		md       string
		mustHave []string
		mustOmit []string
	}{
		{
			name: "no-refdefs-full-constructs",
			md: "\xEF\xBB\xBF+++\r\ntitle = \"TOML Note\"\r\ntags = [\"go\", \"perf\"]\r\n+++\r\n\r\n" +
				"# H1\r\n\r\n###### H6\r\n\r\n---\r\n\r\n" +
				"Plain paragraph.\r\n\r\n" +
				"Marks: *em1*_em2_, **strong**, ~~strike~~, `code`, $a+b$, [link](https://example.com \"DropTitle\"), <em>raw</em>, inline ![alt](pic.png) here, and[^n1].\r\n\r\n" +
				"```\r\nplain code\r\n```\r\n\r\n" +
				"```go\r\nvar x = 1\r\n```\r\n\r\n" +
				"```go\r\nvar y = 2\r\n```\r\n\r\n" +
				"$$\r\nx^2 + y^2 = z^2\r\n$$\r\n\r\n" +
				"> Outer quote\r\n>\r\n> > Inner quote\r\n\r\n" +
				"- [ ] open\r\n- [x] done\r\n  5. ordered from 5\r\n  6. ordered six\r\n\r\n" +
				"| A | B | C |\r\n| :--- | :---: | ---: |\r\n| l1<br>l2<br/>l3<br />l4 | *cell* | $m$ |\r\n\r\n" +
				"[^n1]: Footnote text\r\n",
			mustHave: []string{
				"/meta\n/title = TOML Note\n/tags = go, perf\n/",
				"= H1",
				"====== H6",
				"---",
				"*em1em2*",
				"[link](https://example.com)",
				"/raw[<em>](html)",
				"/raw[!\\[alt\\](pic.png)](md)",
				"/fn[n1]",
				"/code\nplain code\n/",
				"/code go\nvar x = 1\n/",
				"/code go\nvar y = 2\n/",
				"/math\nx^2 + y^2 = z^2\n/",
				"-- open",
				"-+ done",
				"|+ l2 |  |  |",
				"|+ l4 |  |  |",
			},
			mustOmit: []string{"DropTitle", "/ref\n"},
		},
		{
			name: "with-refdefs-in-nested-containers",
			md: "---\ntitle: Nested Refs\n---\n\n" +
				"> Quote with [qref]\n\n" +
				"- List item with [lref][]\n\n" +
				"| Col |\n| --- |\n| Cell [tref][t-id] |\n\n" +
				"[qref]: https://example.com/q\n" +
				"[lref]: https://example.com/l\n" +
				"[t-id]: https://example.com/t\n" +
				"[unused.key]: https://example.com/u\n" +
				"[Bad Key]: https://example.com/bad\n",
			mustHave: []string{
				"[qref](https://example.com/q)",
				"[lref](https://example.com/l)",
				"[tref](https://example.com/t)",
				"/ref\n/unused.key = https://example.com/u\n/",
				"/raw refdef\n[Bad Key]: https://example.com/bad\n/",
			},
			mustOmit: []string{"[qref]:", "[lref]:", "[t-id]:"},
		},
		{
			name:     "non-flat-frontmatter-fallback",
			md:       "---\nnested:\n  - a\n  - b\n---\n\nBody.\n",
			mustHave: []string{"/raw frontmatter\n", "Body."},
			mustOmit: []string{"/meta\n"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			direct, err := MDToIn([]byte(tc.md))
			if err != nil {
				t.Fatalf("MDToIn failed: %v", err)
			}
			mdSnap, err := CodecFor(FormatMarkdown).Parse([]byte(tc.md))
			if err != nil {
				t.Fatalf("Parse(.md) failed: %v", err)
			}
			inSnap, err := MDToInSnapshot(mdSnap)
			if err != nil {
				t.Fatalf("MDToInSnapshot failed: %v", err)
			}
			if err := inSnap.Validate(); err != nil {
				t.Fatalf("Validate(MDToInSnapshot) failed: %v", err)
			}
			viaSnap, err := CodecFor(FormatIn).EmitBytes(inSnap)
			if err != nil {
				t.Fatalf("EmitBytes(.in) failed: %v", err)
			}
			if !bytes.Equal(direct, viaSnap) {
				t.Fatalf("MDToIn != Parse(.md)+MDToInSnapshot+EmitBytes(.in):\ndirect:\n%s\nviaSnap:\n%s", direct, viaSnap)
			}
			s := string(direct)
			for _, sub := range tc.mustHave {
				if !strings.Contains(s, sub) {
					t.Errorf("missing %q in:\n%s", sub, s)
				}
			}
			for _, sub := range tc.mustOmit {
				if strings.Contains(s, sub) {
					t.Errorf("unexpected %q in:\n%s", sub, s)
				}
			}
			// Round-trip parse & validate the emitted .in bytes.
			rt, err := CodecFor(FormatIn).Parse(direct)
			if err != nil {
				t.Fatalf("Parse(.in)(MDToIn) failed: %v\n%s", err, s)
			}
			if err := rt.Validate(); err != nil {
				t.Fatalf("Validate(Parse(.in)) failed: %v", err)
			}
		})
	}
}

func TestParseMarkdownSliceBOMCRLFAndInlineImages(t *testing.T) {
	t.Parallel()

	// BOM-only / empty returns false for both string and bytes entrypoints.
	for _, raw := range []string{"", "\xEF\xBB\xBF"} {
		if _, ok := ParseMarkdownSlice(raw, MarkdownSliceOptions{}); ok {
			t.Fatalf("ParseMarkdownSlice(%q) unexpectedly succeeded", raw)
		}
		if _, ok := ParseMarkdownSliceBytes([]byte(raw), MarkdownSliceOptions{}); ok {
			t.Fatalf("ParseMarkdownSliceBytes(%q) unexpectedly succeeded", raw)
		}
	}

	// Clean LF vs BOM+CRLF vs bare CR produce identical slices for both string & bytes.
	const lf = "## Heading\n\nParagraph with **bold** and $x^2$.\n\n- one\n- two\n"
	const bomCRLF = "\xEF\xBB\xBF## Heading\r\n\r\nParagraph with **bold** and $x^2$.\r\n\r\n- one\r\n- two\r\n"
	const bareCR = "## Heading\r\rParagraph with **bold** and $x^2$.\r\r- one\r- two\r"

	for _, variant := range []string{lf, bomCRLF, bareCR} {
		s1, ok1 := ParseMarkdownSlice(variant, MarkdownSliceOptions{})
		s2, ok2 := ParseMarkdownSliceBytes([]byte(variant), MarkdownSliceOptions{})
		if !ok1 || !ok2 || len(s1.Nodes) != 3 || len(s2.Nodes) != 3 {
			t.Fatalf("variant %q: ok=(%v,%v) nodes=(%d,%d)", variant, ok1, ok2, len(s1.Nodes), len(s2.Nodes))
		}
		if s1.Nodes[0].Kind() != profile.Heading || s1.Nodes[1].Kind() != profile.Paragraph || s1.Nodes[2].Kind() != profile.List {
			t.Fatalf("unexpected kinds: %v %v %v", s1.Nodes[0].Kind(), s1.Nodes[1].Kind(), s1.Nodes[2].Kind())
		}
	}

	// Standalone image line inside a multi-line paragraph splits cleanly into Figure when Picture resolves.
	mixed := "Before **bold**\n![bay](/tmp/bay.png)\nAfter line\n"
	sl, ok := ParseMarkdownSlice(mixed, MarkdownSliceOptions{
		Picture: func(src string) (profile.Picture, bool) {
			if src == "/tmp/bay.png" {
				return profile.Picture{Media: "media-bay"}, true
			}
			return profile.Picture{}, false
		},
	})
	if !ok || len(sl.Nodes) != 3 || sl.Nodes[0].Kind() != profile.Paragraph || sl.Nodes[1].Kind() != profile.Figure || sl.Nodes[2].Kind() != profile.Paragraph {
		t.Fatalf("standalone image split failed: ok=%v nodes=%d", ok, len(sl.Nodes))
	}

	// LocalPictures fast-path returns nil when no "![" exists, and finds standalone images when present.
	if pics := LocalPictures("# Heading\n\nPlain **bold** without images.", func(string) bool { return true }); len(pics) != 0 {
		t.Fatalf("expected 0 pictures, got %+v", pics)
	}
	if pics := LocalPictures(mixed, func(p string) bool { return strings.HasSuffix(p, ".png") }); len(pics) != 1 || pics[0].Source != "/tmp/bay.png" || pics[0].Alt != "bay" {
		t.Fatalf("unexpected LocalPictures: %+v", pics)
	}
}
