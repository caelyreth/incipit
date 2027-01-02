package syntax

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

func mustParseMD(t *testing.T, src string) *doc.Snapshot {
	t.Helper()
	snap, err := ParseMD([]byte(src))
	if err != nil {
		t.Fatalf("ParseMD failed: %v\nsrc:\n%s", err, src)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("Validate failed: %v\nsrc:\n%s", err, src)
	}
	return snap
}

func mustEmitMD(t *testing.T, snap *doc.Snapshot) string {
	t.Helper()
	b, err := EmitMDBytes(snap)
	if err != nil {
		t.Fatalf("EmitMDBytes failed: %v", err)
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

	// Canonical round-trip check under ParseIn -> Validate -> EmitIn!
	snap1, err := ParseIn(inBytes)
	if err != nil {
		t.Fatalf("ParseIn(MDToIn) failed: %v\n%s", err, inStr)
	}
	if err := snap1.Validate(); err != nil {
		t.Fatalf("Validate(ParseIn(MDToIn)) failed: %v", err)
	}
	reEmitted, err := EmitInBytes(stripProv(snap1))
	if err != nil {
		t.Fatalf("EmitInBytes failed: %v", err)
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
		snap, err := ParseMD(buf)
		if err != nil {
			t.Fatalf("fuzz %d: ParseMD error: %v", i, err)
		}
		if err := snap.Validate(); err != nil {
			t.Fatalf("fuzz %d: Validate error: %v", i, err)
		}
		if _, err := EmitMDBytes(snap); err != nil {
			t.Fatalf("fuzz %d: EmitMDBytes untouched error: %v", i, err)
		}
		if _, err := EmitMDBytes(stripProv(snap)); err != nil {
			t.Fatalf("fuzz %d: EmitMDBytes dirty error: %v", i, err)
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
			snap, err := ParseMD([]byte(tc.data))
			if err != nil {
				t.Fatalf("ParseMD error: %v", err)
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
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := ParseMD(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEmitMD_Untouched_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	snap, err := ParseMD(data)
	if err != nil {
		b.Fatal(err)
	}
	var out bytes.Buffer
	out.Grow(len(data))
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		if err := EmitMD(&out, snap); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEmitMD_Dirty_1MiB(b *testing.B) {
	data := make1MiBMDDoc()
	snap, err := ParseMD(data)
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
		if err := EmitMD(&out, dirty); err != nil {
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
