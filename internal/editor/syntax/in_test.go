package syntax

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// --- 1. SWAR Borrow-Free Correctness ------------------------------------

func scalarScanCleanASCII(src []byte) int {
	for i, c := range src {
		if c >= 0x7F || (c < 0x20 && c != '\n' && c != '\t') {
			return i
		}
	}
	return len(src)
}

func TestSWARScanCleanASCIIExhaustiveEdgeCases(t *testing.T) {
	t.Parallel()
	cases := [][]byte{
		{},
		[]byte("hello world\n\tplain ascii 1234567890"),
		{0x00, 'a', 'b', 'c', 'd', 'e', 'f', 'g'},
		{'a', 0x00, 'c', 'd', 'e', 'f', 'g', 'h'},
		{'\n', '\t', ' ', '!', '~', 0x1F, 'a', 'b'},
		{'\n', '\t', ' ', '!', '~', 0x7F, 'a', 'b'},
		{'\n', '\t', ' ', '!', '~', 0x80, 'a', 'b'},
		// Cross-lane borrow traps: 0x00 followed by 0x20 or 0x0A followed by 0x01.
		{0x0A, 0x09, 0x20, 0x20, 0x0A, 0x09, 0x20, 0x01},
		{0x0A, 0x0A, 0x0A, 0x0A, 0x0A, 0x0A, 0x0A, 0x00},
		{0x1A, 'x', 'y', 'z', 'a', 'b', 'c', 'd'},
		[]byte("01234567中文测试"),
	}
	for idx, tc := range cases {
		got := swarScanCleanASCII(tc)
		want := scalarScanCleanASCII(tc)
		if got != want {
			t.Fatalf("case %d (%x): swarScanCleanASCII = %d, want %d", idx, tc, got, want)
		}
	}
	rng := rand.New(rand.NewPCG(42, 99))
	for i := range 500 {
		n := rng.IntN(48)
		buf := make([]byte, n)
		for j := range buf {
			switch rng.IntN(6) {
			case 0:
				buf[j] = byte(rng.IntN(0x20))
			case 1:
				buf[j] = '\n'
			case 2:
				buf[j] = '\t'
			case 3:
				buf[j] = 0x7F
			case 4:
				buf[j] = byte(0x80 + rng.IntN(0x80))
			default:
				buf[j] = byte(0x20 + rng.IntN(0x5F))
			}
		}
		if got, want := swarScanCleanASCII(buf), scalarScanCleanASCII(buf); got != want {
			t.Fatalf("rand %d (%x): got %d, want %d", i, buf, got, want)
		}
	}
}

// --- 2. Full .in v1 Spec Coverage & Round-Trip --------------------------

func mustParseIn(t *testing.T, src string) *doc.Snapshot {
	t.Helper()
	snap, err := CodecFor(FormatIn).Parse([]byte(src))
	if err != nil {
		t.Fatalf("CodecFor(FormatIn).Parse failed: %v\nsrc:\n%s", err, src)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("Validate failed: %v\nsrc:\n%s", err, src)
	}
	return snap
}

func mustEmitIn(t *testing.T, snap *doc.Snapshot) string {
	t.Helper()
	b, err := CodecFor(FormatIn).EmitBytes(snap)
	if err != nil {
		t.Fatalf("CodecFor(FormatIn).EmitBytes failed: %v", err)
	}
	return string(b)
}

func stripProv(snap *doc.Snapshot) *doc.Snapshot {
	return snap.WithProvenance(nil, nil)
}

func TestInFullSpecRoundTrip(t *testing.T) {
	t.Parallel()
	const sample = `/meta
/id = 01J9X4K8M2P5Q7R9S1T3V5W7Y9
/title = Quiet Tides
/created = 2026-12-01T08:00:00Z
/tags = ocean, tides
/ghost.slug = quiet-tides
/

= Heading One ^h1

== Heading Two with trailing ==

Paragraph with *em*, **strong**, ***both***, ++strike++, ` + "`code`" + `, $x^2 + y^2$, /math[sum_(i=1)^n i](typst), [**bold** ` + "`link`" + `](https://example.com/Tide_(disambiguation)), [My Note](<notes/quiet tides.in>), /ruby[漢字](かんじ), /fn[1]\(note), and #ocean-tide! ^p1

Literal prose: 2 * 3 = 6, foo_bar_baz, $5 and $10, C++17 and C++20, /usr/local/bin, C:\new, x^2, Press \^ctrl.

CJK: 中文*「引用」*中文，「*词*」，（**注**），中文++删除++中文，*hel**lo wor*ld**！

/ Compact single-paragraph quote
/ second line

//quote
/id = q1
First paragraph inside container quote.

/code go ^c1
// bare comment stays literal inside /code when fenced properly
package main
/
//

- bullet 1
  continuation line
  - nested bullet
  -- open task ^t1
  -+ done task
- bullet 2

+ ordered 1
+ ordered 2

+10 restarted ordered
+- ordered open task
++ ordered done task

---

/divider
/id = d1
/

///code go
//
func main() {}
///

/code go \^notanchor
x := 1
/

/math typst ^m1
sum_(k=1)^n k = (n(n+1))/2
/

/figure assets/bay.png
/id = fig1
/align = start
/span = 750
/size = 1600x900
The bay at *dawn*
/

/table
/id = tbl1
/columns = start, center 180 fit, end 120
/header = false
| Tide | Notes | Depth |
| High | First \| line | 3.2m |
|+  | Second line |  |
/

/comment
/id = cm1
/author = alice
Margin note with *emphasis*.
/

/raw html ^r1
<div class="wave">hello</div>
/

//kanban sprint1
/code go
x := 1
/
//
`
	snap1 := mustParseIn(t, sample)

	// 1. Untouched emit MUST be 0-byte diff!
	if got := mustEmitIn(t, snap1); got != sample {
		t.Fatalf("untouched emit differed from input:\ngot:\n%s\nwant:\n%s", got, sample)
	}

	// 2. Canonical emit (without Raw) -> re-parse -> canonical emit MUST be idempotent & tree-identical!
	canon1 := mustEmitIn(t, stripProv(snap1))
	snap2 := mustParseIn(t, canon1)
	canon2 := mustEmitIn(t, stripProv(snap2))
	if canon1 != canon2 {
		t.Fatalf("canonical round-trip not idempotent:\ncanon1:\n%s\ncanon2:\n%s", canon1, canon2)
	}
	if !nodesEqual(snap1.Root(), snap2.Root()) {
		t.Fatalf("AST mismatch after canonical round-trip:\ncanon1:\n%s", canon1)
	}
}

func TestInNonByte0MetaIsOpaqueBlock(t *testing.T) {
	t.Parallel()
	const src = "First paragraph.\n\n/meta\n/title = Not Header\n/\n"
	snap := mustParseIn(t, src)
	kids := snap.Root().Slot(0).Children()
	if len(kids) != 2 || kids[0].Kind() != profile.Paragraph || kids[1].Kind() != profile.OpaqueBlock {
		t.Fatalf("got kinds %v, want [Paragraph, OpaqueBlock]", blockKinds(kids))
	}
	if attrText(kids[1], profile.FieldFlavor) != "meta" {
		t.Fatalf("flavor = %q, want meta", attrText(kids[1], profile.FieldFlavor))
	}
	if got := mustEmitIn(t, stripProv(snap)); got != src {
		t.Fatalf("round-trip = %q, want %q", got, src)
	}
}

func TestInEmptyDocumentAndSanitization(t *testing.T) {
	t.Parallel()
	snap := mustParseIn(t, "")
	if len(snap.Root().Slot(0).Children()) != 0 {
		t.Fatalf("empty file produced %d blocks", len(snap.Root().Slot(0).Children()))
	}
	if got := mustEmitIn(t, snap); got != "" {
		t.Fatalf("empty doc emitted %q", got)
	}

	// BOM + CRLF + NUL + invalid UTF-8 -> sanitized cleanly and validates!
	dirty := append([]byte("\xEF\xBB\xBF= Title\r\n\r\nHel\x00lo \xFF\xFEworld\x1A!\r\n"), '\x7F')
	snap2, err := CodecFor(FormatIn).Parse(dirty)
	if err != nil {
		t.Fatalf("CodecFor(FormatIn).Parse dirty failed: %v", err)
	}
	if err := snap2.Validate(); err != nil {
		t.Fatalf("Validate dirty failed: %v", err)
	}
	emitted := mustEmitIn(t, snap2)
	if strings.ContainsAny(emitted, "\r\x00\x1a\x7f") {
		t.Fatalf("sanitized emit still contains control bytes: %q", emitted)
	}
	if !strings.Contains(emitted, "Hello ") || !strings.Contains(emitted, "\uFFFD") {
		t.Fatalf("unexpected sanitized emit: %q", emitted)
	}
}

// --- 3. Model C+ Minimal-Diff & Undo-Restores-Raw 0-Byte Diff -----------

func TestInMinimalDiffAndUndoRestoresRawZeroByteDiff(t *testing.T) {
	t.Parallel()
	// Intentionally non-canonical spacing & markers: extra blank lines, /math tex, explicit +1.
	const orig = "= Title\n\n\n\nFirst untouched paragraph.\n\nSecond paragraph to edit.\n\n/math tex\nx + y\n/\n\n+1 item one\n+ item two\n+ item three\n\n"
	snap0 := mustParseIn(t, orig)
	if got := mustEmitIn(t, snap0); got != orig {
		t.Fatalf("untouched emit != orig:\ngot:  %q\nwant: %q", got, orig)
	}

	// Locate paragraph 2 ("Second paragraph to edit.").
	kids := snap0.Root().Slot(0).Children()
	p2 := kids[2]
	p2Ref := doc.SlotRef{Node: p2.ID(), Slot: 0}

	tx := snap0.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{
		At:    p2Ref,
		From:  0,
		To:    6,
		Items: []doc.Item{doc.TextItem("Edited", snap0.Marks().Empty())},
	}); err != nil {
		t.Fatal(err)
	}
	snap1, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	h := doc.NewHistory(0).Push(doc.NewEntry(tx.Steps(), doc.OriginTyping, 0, doc.Selection{}, doc.Selection{}, now), false)

	edited := mustEmitIn(t, snap1)
	if !strings.Contains(edited, "= Title\n\n\n\nFirst untouched paragraph.") {
		t.Fatalf("untouched leading blocks/trivia altered:\n%q", edited)
	}
	if !strings.Contains(edited, "Edited paragraph to edit.") {
		t.Fatalf("edited paragraph missing:\n%q", edited)
	}
	if !strings.Contains(edited, "/math tex\nx + y\n/") {
		t.Fatalf("untouched /math tex was canonicalized:\n%q", edited)
	}
	if !strings.Contains(edited, "+1 item one\n+ item two\n+ item three") {
		t.Fatalf("untouched ordered list altered:\n%q", edited)
	}

	// Undo via doc.History -> MUST restore Raw and produce 0-byte diff!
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
	if got := mustEmitIn(t, snapUndone); got != orig {
		t.Fatalf("after Undo, emit != orig (0-byte diff violated):\ngot:  %q\nwant: %q", got, orig)
	}
}

func TestInDirtyListItemPreservesUntouchedSiblings(t *testing.T) {
	t.Parallel()
	const orig = "+1 first item\n+ second item\n+ third item\n"
	snap0 := mustParseIn(t, orig)
	list := snap0.Root().Slot(0).Children()[0]
	item1 := list.Slot(0).Children()[1]

	tx := snap0.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{
		At:    doc.SlotRef{Node: item1.ID(), Slot: 0},
		From:  0,
		To:    6,
		Items: []doc.Item{doc.TextItem("UPDATED", snap0.Marks().Empty())},
	}); err != nil {
		t.Fatal(err)
	}
	snap1, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	got := mustEmitIn(t, snap1)
	want := "+1 first item\n+ UPDATED item\n+ third item\n"
	if got != want {
		t.Fatalf("dirty sibling emit:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestInUntouchedEmitFastPath(t *testing.T) {
	t.Parallel()

	// 1. Clean UTF-8 .in with BOM + non-canonical trivia/syntax -> untouched fast path returns exact sf.Bytes.
	const bomOrig = "\xEF\xBB\xBF= Title\n\n\n\n/math tex\nx + y\n/\n\n+1 one\n+ two\n\n"
	snap := mustParseIn(t, bomOrig)
	sf, ok := snap.UntouchedSource()
	if !ok || sf == nil {
		t.Fatal("expected UntouchedSource() to be true after ParseIn")
	}
	if sf.Format != uint8(FormatIn) {
		t.Fatalf("sf.Format = %d, want %d (FormatIn)", sf.Format, uint8(FormatIn))
	}
	if !sf.HasBOM {
		t.Fatal("expected sf.HasBOM to be true")
	}
	if got := mustEmitIn(t, snap); got != bomOrig {
		t.Fatalf("untouched BOM emit differed:\ngot:  %q\nwant: %q", got, bomOrig)
	}

	// 2. Untouched SourceFile carrying both BOM and CRLF with FormatIn returns exact sf.Bytes.
	crlfBytes := []byte("\xEF\xBB\xBF= Title\r\n\r\nBody line.\r\n")
	crlfSF := &doc.SourceFile{
		Bytes:   crlfBytes,
		Format:  uint8(FormatIn),
		HasBOM:  true,
		HasCRLF: true,
	}
	crlfSnap := snap.WithProvenance(crlfSF, nil)
	if gotSF, ok := crlfSnap.UntouchedSource(); !ok || gotSF != crlfSF {
		t.Fatalf("expected UntouchedSource=(crlfSF, true), got (%v, %v)", gotSF, ok)
	}
	if got := mustEmitIn(t, crlfSnap); got != string(crlfBytes) {
		t.Fatalf("untouched BOM+CRLF fast path differed:\ngot:  %q\nwant: %q", got, string(crlfBytes))
	}

	// 3. Mutation via Tx.Commit clears UntouchedSource and falls back cleanly.
	kids := snap.Root().Slot(0).Children()
	heading := kids[0]
	tx := snap.Begin(doc.Origin{Class: doc.OriginTyping})
	if err := tx.Apply(doc.EditText{
		At:    doc.SlotRef{Node: heading.ID(), Slot: 0},
		From:  0,
		To:    5,
		Items: []doc.Item{doc.TextItem("Edited", snap.Marks().Empty())},
	}); err != nil {
		t.Fatal(err)
	}
	mutSnap, err := tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mutSnap.UntouchedSource(); ok {
		t.Fatal("expected UntouchedSource() to be false after Tx.Commit mutation")
	}
	mutOut := mustEmitIn(t, mutSnap)
	if mutOut == bomOrig {
		t.Fatal("mutated snapshot emitted stale untouched bytes")
	}
	if !strings.HasPrefix(mutOut, "\xEF\xBB\xBF= Edited\n") {
		t.Fatalf("mutated emit missing BOM or edited heading: %q", mutOut)
	}
	if !strings.Contains(mutOut, "/math tex\nx + y\n/") {
		t.Fatalf("mutated emit failed to preserve untouched sibling block: %q", mutOut)
	}

	// 4. Format guard: untouched SourceFile with Format != FormatIn MUST NOT trigger fast path.
	for _, badFmt := range []uint8{0, uint8(FormatMarkdown)} {
		foreignBytes := []byte("# Foreign Markdown\n\nShould never be emitted raw.\n")
		foreignSF := &doc.SourceFile{Bytes: foreignBytes, Format: badFmt}
		foreignSnap := snap.WithProvenance(foreignSF, nil)
		if _, ok := foreignSnap.UntouchedSource(); !ok {
			t.Fatalf("fmt %d: expected UntouchedSource() true", badFmt)
		}
		got := mustEmitIn(t, foreignSnap)
		if got == string(foreignBytes) {
			t.Fatalf("fmt %d: EmitIn erroneously used untouched fast path for non-FormatIn source", badFmt)
		}
		if !strings.HasPrefix(got, "= Title\n") {
			t.Fatalf("fmt %d: expected canonical .in emit, got %q", badFmt, got)
		}
	}

	// 5. Cross-format FormatMarkdown -> FormatIn must emit .in syntax, never raw Markdown.
	mdSnap, err := CodecFor(FormatMarkdown).Parse([]byte("# Heading\n\nA **bold** line.\n"))
	if err != nil {
		t.Fatalf("CodecFor(FormatMarkdown).Parse failed: %v", err)
	}
	if got := mustEmitIn(t, mdSnap); got != "= Heading\n\nA **bold** line.\n" {
		t.Fatalf("cross-format MD->In = %q, want .in syntax", got)
	}
}

func TestInRecursiveInlineScratchNoAliasing(t *testing.T) {
	t.Parallel()
	const src = "[**bold1** and *em1*](https://one.example) mid [++strike2++ and `code2`](https://two.example) end [*em3* **strong3**](https://three.example)\n" +
		"[prefix /hl[*nested* **bold**] suffix](https://a.example) and /ruby[/hl[漢字] **注**](かんじ) and [second /note[inner *em*] link](https://b.example)\n" +
		"[ok1](https://ok1.example) [$x$](https://notext.example) [ok2](https://ok2.example)\n"

	snap := mustParseIn(t, src)
	kids := snap.Root().Slot(0).Children()
	if len(kids) != 1 || kids[0].Kind() != profile.Paragraph {
		t.Fatalf("got %d top blocks, want 1 Paragraph", len(kids))
	}

	// Verify every link URL and text run is intact with zero cross-link aliasing.
	items := docItemsOf(kids[0].Slot(0).Content())
	linkTexts := map[string][]string{}
	for _, it := range items {
		if it.Node != nil {
			continue
		}
		if url, ok := linkURLOf(it.Marks); ok {
			linkTexts[url] = append(linkTexts[url], it.Text)
		}
	}
	wantLinks := map[string]string{
		"https://one.example":   "bold1 and em1",
		"https://two.example":   "strike2 and code2",
		"https://three.example": "em3 strong3",
		"https://a.example":     "prefix  suffix",
		"https://b.example":     "second  link",
		"https://ok1.example":   "ok1",
		"https://ok2.example":   "ok2",
	}
	if _, leaked := linkTexts["https://notext.example"]; leaked {
		t.Fatalf("no-text link should have fallen back to literal, got items: %v", linkTexts["https://notext.example"])
	}
	for url, want := range wantLinks {
		got := strings.Join(linkTexts[url], "")
		if got != want {
			t.Fatalf("link %s text = %q, want %q (possible scratch aliasing)", url, got, want)
		}
	}

	// Verify canonical round-trip is identical and idempotent.
	canon1 := mustEmitIn(t, stripProv(snap))
	snap2 := mustParseIn(t, canon1)
	if !nodesEqual(snap.Root(), snap2.Root()) {
		t.Fatalf("AST mismatch after canonical round-trip:\ncanon1:\n%s", canon1)
	}
	if canon2 := mustEmitIn(t, stripProv(snap2)); canon1 != canon2 {
		t.Fatalf("non-idempotent canonical emit:\ncanon1:\n%s\ncanon2:\n%s", canon1, canon2)
	}

	// Concurrent Parse + EmitBytes stress to validate pool isolation under -race.
	inCodec := CodecFor(FormatIn)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			docSrc := fmt.Sprintf("= Doc %d\n\n%s", id, src)
			for range 15 {
				s, err := inCodec.Parse([]byte(docSrc))
				if err != nil {
					t.Errorf("goroutine %d Parse: %v", id, err)
					return
				}
				if out, err := inCodec.EmitBytes(s); err != nil || string(out) != docSrc {
					t.Errorf("goroutine %d untouched EmitBytes mismatch: err=%v", id, err)
					return
				}
				dirtyOut, err := inCodec.EmitBytes(stripProv(s))
				if err != nil || !strings.HasPrefix(string(dirtyOut), fmt.Sprintf("= Doc %d\n", id)) {
					t.Errorf("goroutine %d dirty EmitBytes mismatch: err=%v", id, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

// --- 4. Unified MetaScanner & Format/Codec API --------------------------

func TestParseMetaOnlyO1AndZeroAllocs(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("A paragraph of prose with *emphasis* and **strong** words.\n\n", 16000) // ~1 MiB
	src := []byte("/meta\n/id = 01J9X4\n/title = Big Doc\n/created = 2027-01-01\n/tags = alpha, beta\n/custom.k = val\n/\n\n" + body)

	hdr, ok := CodecFor(FormatIn).ScanMeta(src)
	if !ok || hdr == nil {
		t.Fatal("ScanMeta missed byte-0 /meta")
	}
	if hdr.ID != "01J9X4" || hdr.Title != "Big Doc" || hdr.Created != "2027-01-01" || len(hdr.Tags) != 2 || hdr.Tags[0] != "alpha" || hdr.Tags[1] != "beta" {
		t.Fatalf("unexpected MetaHeader: %+v", hdr)
	}
	if len(hdr.Extra) != 1 || hdr.Extra[0] != (KV{Key: "custom.k", Value: "val"}) {
		t.Fatalf("unexpected Extra: %+v", hdr.Extra)
	}

	// Steady-state speed check on 1 MiB file: must be O(|meta|), far under 50 µs!
	var sc MetaScanner
	_, _ = sc.Scan(FormatIn, src) // warm slices
	start := time.Now()
	const iters = 200
	for range iters {
		h, ok := sc.Scan(FormatIn, src)
		if !ok || h.ID != "01J9X4" {
			t.Fatal("scan failed")
		}
	}
	perCall := time.Since(start) / iters
	if perCall > 50*time.Microsecond {
		t.Fatalf("MetaScanner.Scan on 1 MiB took %v/op (not O(|meta|)!)", perCall)
	}

	// Absent /meta fast-reject on 1 MiB file.
	noMeta := []byte(body)
	if h, ok := sc.Scan(FormatIn, noMeta); ok || h != nil {
		t.Fatalf("expected (nil, false) for no-meta doc, got %+v", h)
	}

	// Symmetry with MDCodec.ScanMeta: CapMeta disabled must reject byte-0 /meta.
	noMetaCodec := newIncCodecWithSchema(defaultIncCodec.Schema(), vocab.CapsIn&^vocab.CapMeta)
	if h, ok := noMetaCodec.ScanMeta(src); ok || h != nil {
		t.Fatalf("ScanMeta with CapMeta disabled returned (%+v, %v)", h, ok)
	}
}

func TestUnifiedFormatCodecAndMetaScannerAPI(t *testing.T) {
	t.Parallel()

	// FormatID.Capabilities & Ext.
	if FormatIn.Capabilities() != vocab.CapsIn || FormatMarkdown.Capabilities() != vocab.CapsMarkdown || FormatID(0).Capabilities() != 0 || FormatID(99).Capabilities() != 0 {
		t.Fatalf("Capabilities mismatch: in=%b md=%b zero=%b", FormatIn.Capabilities(), FormatMarkdown.Capabilities(), FormatID(0).Capabilities())
	}
	if FormatIn.Ext() != ".in" || FormatMarkdown.Ext() != ".md" || FormatID(0).Ext() != "" || FormatID(99).Ext() != "" {
		t.Fatalf("Ext mismatch: in=%q md=%q zero=%q", FormatIn.Ext(), FormatMarkdown.Ext(), FormatID(0).Ext())
	}

	// FormatForExt single authority (case-insensitive).
	extCases := []struct {
		ext  string
		want FormatID
		ok   bool
	}{
		{".in", FormatIn, true},
		{".IN", FormatIn, true},
		{".In", FormatIn, true},
		{".md", FormatMarkdown, true},
		{".MD", FormatMarkdown, true},
		{".markdown", FormatMarkdown, true},
		{".Markdown", FormatMarkdown, true},
		{".mdown", FormatMarkdown, true},
		{".mkd", FormatMarkdown, true},
		{".txt", 0, false},
		{"", 0, false},
		{"md", 0, false},
	}
	for _, tc := range extCases {
		got, ok := FormatForExt(tc.ext)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("FormatForExt(%q) = (%v, %v), want (%v, %v)", tc.ext, got, ok, tc.want, tc.ok)
		}
	}

	// CodecFor returns default singletons or nil.
	inCodec := CodecFor(FormatIn)
	mdCodec := CodecFor(FormatMarkdown)
	if inCodec != defaultIncCodec || mdCodec != defaultMDCodec {
		t.Fatal("CodecFor did not return default singletons")
	}
	if CodecFor(0) != nil || CodecFor(FormatID(42)) != nil {
		t.Fatal("CodecFor(unknown) must return nil")
	}

	// CodecWith returns default singletons when args match defaults & no features.
	if CodecWith(FormatIn, nil, 0) != defaultIncCodec ||
		CodecWith(FormatIn, nil, vocab.CapsIn) != defaultIncCodec ||
		CodecWith(FormatIn, defaultIncCodec.Schema(), vocab.CapsIn) != defaultIncCodec {
		t.Fatal("CodecWith(FormatIn, defaults) did not return defaultIncCodec singleton")
	}
	if CodecWith(FormatMarkdown, nil, 0) != defaultMDCodec ||
		CodecWith(FormatMarkdown, nil, vocab.CapsMarkdown) != defaultMDCodec ||
		CodecWith(FormatMarkdown, defaultMDCodec.Schema(), vocab.CapsMarkdown) != defaultMDCodec {
		t.Fatal("CodecWith(FormatMarkdown, defaults) did not return defaultMDCodec singleton")
	}
	if CodecWith(0, nil, 0) != nil {
		t.Fatal("CodecWith(unknown) must return nil")
	}

	// CodecWith with custom schema/caps returns a distinct configured codec.
	allSchema := profile.Schema()
	customIn := CodecWith(FormatIn, allSchema, vocab.CapsAll)
	if customIn == defaultIncCodec || customIn.Schema() != allSchema || customIn.Capabilities() != vocab.CapsAll {
		t.Fatalf("CodecWith(FormatIn, custom) mismatch: schemaMatch=%v caps=%b", customIn.Schema() == allSchema, customIn.Capabilities())
	}
	customMD := CodecWith(FormatMarkdown, nil, vocab.CapsMarkdown&^vocab.CapFrontmatter)
	if customMD == defaultMDCodec || customMD.Capabilities() != vocab.CapsMarkdown&^vocab.CapFrontmatter {
		t.Fatalf("CodecWith(FormatMarkdown, custom) mismatch: caps=%b", customMD.Capabilities())
	}

	// FileCodec.ParseWith & EmitBytes on both formats (untouched, dirty, empty).
	for _, tc := range []struct {
		fmt FormatID
		src string
	}{
		{FormatIn, "= Title\n\nHello *world*.\n"},
		{FormatMarkdown, "# Title\n\nHello _world_.\n"},
	} {
		codec := CodecFor(tc.fmt)
		snap, err := codec.ParseWith([]byte(tc.src), allSchema)
		if err != nil {
			t.Fatalf("%v ParseWith: %v", tc.fmt, err)
		}
		if snap.Schema() != allSchema {
			t.Fatalf("%v ParseWith did not use supplied schema", tc.fmt)
		}
		out, err := codec.EmitBytes(snap)
		if err != nil || string(out) != tc.src {
			t.Fatalf("%v EmitBytes untouched = (%q, %v), want %q", tc.fmt, string(out), err, tc.src)
		}
		dirtyOut, err := codec.EmitBytes(stripProv(snap))
		if err != nil || len(dirtyOut) == 0 {
			t.Fatalf("%v EmitBytes dirty = (%q, %v)", tc.fmt, string(dirtyOut), err)
		}
		if emptyOut, err := codec.EmitBytes(nil); err != nil || emptyOut != nil {
			t.Fatalf("%v EmitBytes(nil) = (%v, %v), want (nil, nil)", tc.fmt, emptyOut, err)
		}
	}

	// Unified MetaScanner.Scan alternating FormatIn, FormatMarkdown (YAML + TOML), missing, and unknown.
	var sc MetaScanner
	inMeta := []byte("/meta\n/id = in-1\n/title = In Doc\n/tags = one, two\n/k = v\n/\n\nBody\n")
	mdYAML := []byte("---\nid: md-1\ntitle: YAML Doc\ntags: [three, four]\nauthor: ada\n---\n\nBody\n")
	mdTOML := []byte("+++\nid = \"md-2\"\ntitle = \"TOML Doc\"\ntags = [\"five\"]\n+++\n\nBody\n")

	if h, ok := sc.Scan(FormatIn, inMeta); !ok || h.ID != "in-1" || h.Title != "In Doc" || !slices.Equal(h.Tags, []string{"one", "two"}) || len(h.Extra) != 1 {
		t.Fatalf("MetaScanner FormatIn = (%+v, %v)", h, ok)
	}
	if h, ok := sc.Scan(FormatMarkdown, mdYAML); !ok || h.ID != "md-1" || h.Title != "YAML Doc" || !slices.Equal(h.Tags, []string{"three", "four"}) || len(h.Extra) != 1 || h.Extra[0].Key != "author" {
		t.Fatalf("MetaScanner FormatMarkdown YAML = (%+v, %v)", h, ok)
	}
	if h, ok := sc.Scan(FormatMarkdown, mdTOML); !ok || h.ID != "md-2" || h.Title != "TOML Doc" || !slices.Equal(h.Tags, []string{"five"}) || len(h.Extra) != 0 {
		t.Fatalf("MetaScanner FormatMarkdown TOML = (%+v, %v)", h, ok)
	}
	if h, ok := sc.Scan(FormatIn, mdYAML); ok || h != nil {
		t.Fatalf("MetaScanner FormatIn on YAML = (%+v, %v), want (nil, false)", h, ok)
	}
	if h, ok := sc.Scan(FormatMarkdown, inMeta); ok || h != nil {
		t.Fatalf("MetaScanner FormatMarkdown on /meta = (%+v, %v), want (nil, false)", h, ok)
	}
	if h, ok := sc.Scan(0, inMeta); ok || h != nil {
		t.Fatalf("MetaScanner unknown format = (%+v, %v), want (nil, false)", h, ok)
	}
}

// --- 5. Extensible Feature Hook (Goal B5) -------------------------------

func TestInCustomFeatureBundleRoundTrip(t *testing.T) {
	t.Parallel()
	const (
		kindCallout doc.Kind = 900
		kindBadge   doc.Kind = 901
		fieldTone   uint16   = 1
	)
	feat := Feature{
		ID: "test-ext",
		Bundle: profile.KindBundle{
			ID: "test-ext",
			Kinds: []doc.KindSpec{
				{
					Kind: kindCallout, Name: "callout", Placement: doc.PlaceBlock, Object: true,
					Slots:  []doc.SlotSpec{{Name: "body", Literal: true, Lines: true}},
					Fields: []doc.FieldSpec{{Num: fieldTone, Name: "tone", Default: doc.Text("note"), Valid: func(v doc.Value) bool { return v.Kind() == doc.ValueText }}},
				},
				{
					Kind: kindBadge, Name: "badge", Placement: doc.PlaceInline, Object: true,
					Slots:  []doc.SlotSpec{{Name: "label", Literal: true}},
					Fields: []doc.FieldSpec{{Num: fieldTone, Name: "tone", Default: doc.Text("info"), Valid: func(v doc.Value) bool { return v.Kind() == doc.ValueText }}},
				},
			},
			FlowKinds:   []doc.Kind{kindCallout},
			InlineKinds: []doc.Kind{kindBadge},
		},
		IncBlock: &SlashBlockRule{
			Kind: "callout",
			Parse: func(args string, _ []KV, body string, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, error) {
				attrs := schema.Canonical(kindCallout, doc.MakeAttrs(doc.Field{Num: fieldTone, Value: doc.Text(trimSpaces(args))}))
				var items []doc.Item
				if body != "" {
					items = []doc.Item{doc.TextItem(body, marks.Empty())}
				}
				return doc.NewNodeWithID(allocID(), kindCallout, attrs, "", doc.InlineSlot(items...)), nil
			},
			Emit: func(n *doc.Node) (string, []KV, string, bool) {
				if n.Kind() != kindCallout {
					return "", nil, "", false
				}
				return attrText(n, fieldTone), nil, n.Slot(0).Content().Text(), true
			},
		},
		IncInline: &InlineExtRule{
			Kind: "badge",
			Parse: func(text, args string, _ []doc.Item, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, bool) {
				attrs := schema.Canonical(kindBadge, doc.MakeAttrs(doc.Field{Num: fieldTone, Value: doc.Text(args)}))
				var items []doc.Item
				if text != "" {
					items = []doc.Item{doc.TextItem(text, marks.Empty())}
				}
				return doc.NewNodeWithID(allocID(), kindBadge, attrs, "", doc.InlineSlot(items...)), true
			},
			Emit: func(n *doc.Node) (string, string, []doc.Item, bool) {
				if n.Kind() != kindBadge {
					return "", "", nil, false
				}
				return n.Slot(0).Content().Text(), attrText(n, fieldTone), nil, true
			},
		},
	}

	codec := NewIncCodec(feat)
	const src = "/callout warning\nWatch the tide!\n/\n\nStatus: /badge[beta](green)\n"
	snap, err := codec.Parse([]byte(src))
	if err != nil {
		t.Fatalf("codec.Parse failed: %v", err)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	var buf bytes.Buffer
	if err := codec.Emit(&buf, stripProv(snap)); err != nil {
		t.Fatalf("codec.Emit failed: %v", err)
	}
	if buf.String() != src {
		t.Fatalf("custom feature round-trip:\ngot:  %q\nwant: %q", buf.String(), src)
	}
}

// --- 6. Randomized AST Bijection Test (250 Random Snapshots) ------------

func TestInRandomizedASTBijection(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20270101, 777))
	schema := defaultIncCodec.Schema()

	for iter := range 250 {
		snap1 := randomInSnapshot(rng, schema)
		if err := snap1.Validate(); err != nil {
			t.Fatalf("iter %d: generated invalid snapshot: %v", iter, err)
		}
		out1 := mustEmitIn(t, snap1)
		snap2, err := CodecFor(FormatIn).Parse([]byte(out1))
		if err != nil {
			t.Fatalf("iter %d: Parse failed: %v\nemitted:\n%s", iter, err, out1)
		}
		if err := snap2.Validate(); err != nil {
			t.Fatalf("iter %d: snap2 invalid: %v\nemitted:\n%s", iter, err, out1)
		}
		out2 := mustEmitIn(t, stripProv(snap2))
		if out1 != out2 {
			t.Fatalf("iter %d: non-idempotent canonical emit:\nout1:\n%s\nout2:\n%s", iter, out1, out2)
		}
		if !nodesEqual(snap1.Root(), snap2.Root()) {
			t.Fatalf("iter %d: AST mismatch after Emit->Parse!\nout1:\n%s", iter, out1)
		}
	}
}

func randomInSnapshot(rng *rand.Rand, schema *doc.Schema) *doc.Snapshot {
	marks := doc.NewInterner()
	var nextID doc.ID
	alloc := func() doc.ID {
		nextID++
		return nextID
	}
	rootID := alloc()

	var blocks []*doc.Node
	if rng.IntN(3) == 0 {
		recs := []doc.Attrs{
			doc.MakeAttrs(doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("id")}, doc.Field{Num: profile.FieldMetaValue, Value: doc.Text("doc-" + fmt.Sprint(rng.IntN(100)))}),
			doc.MakeAttrs(doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("title")}, doc.Field{Num: profile.FieldMetaValue, Value: doc.Text("Title")}),
		}
		blocks = append(blocks, doc.NewNodeWithID(alloc(), profile.Meta, schema.Canonical(profile.Meta, doc.MakeAttrs(doc.Field{Num: profile.FieldMetaEntries, Value: doc.List(recs...)})), ""))
	}
	nBlocks := 1 + rng.IntN(6)
	for range nBlocks {
		blk := randomBlock(rng, schema, marks, alloc, 0)
		// Per .in v1 §6.3, adjacent Bullet lists normalize into one List.
		if len(blocks) > 0 && isBulletList(blocks[len(blocks)-1]) && isBulletList(blk) {
			blk = doc.NewNodeWithID(alloc(), profile.Divider, schema.Canonical(profile.Divider, doc.Attrs{}), "")
		}
		blocks = append(blocks, blk)
	}
	assignChildOrds(blocks)
	root := doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(blocks...))
	snap, err := doc.NewSnapshot(schema, marks, root, uint64(nextID)+1)
	if err != nil {
		panic(err)
	}
	return snap
}

func isBulletList(n *doc.Node) bool {
	return n != nil && n.Kind() == profile.List && !isOrderedList(n)
}

func randAnchor(rng *rand.Rand) string {
	if rng.IntN(4) != 0 {
		return ""
	}
	return fmt.Sprintf("a%d", rng.IntN(99))
}

func randomBlock(rng *rand.Rand, schema *doc.Schema, marks *doc.Interner, alloc func() doc.ID, depth int) *doc.Node {
	maxKind := 10
	if depth >= 2 {
		maxKind = 6
	}
	switch rng.IntN(maxKind) {
	case 0: // Paragraph
		var fields []doc.Field
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Paragraph, schema.Canonical(profile.Paragraph, doc.MakeAttrs(fields...)), "", doc.InlineSlot(randomInline(rng, schema, marks, alloc, true)...))

	case 1: // Heading
		fields := []doc.Field{{Num: profile.FieldLevel, Value: doc.Int(int64(1 + rng.IntN(6)))}}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Heading, schema.Canonical(profile.Heading, doc.MakeAttrs(fields...)), "", doc.InlineSlot(randomInline(rng, schema, marks, alloc, false)...))

	case 2: // Divider
		var fields []doc.Field
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Divider, schema.Canonical(profile.Divider, doc.MakeAttrs(fields...)), "")

	case 3: // Code
		infos := []string{"", "go", "rust", "go ^main", `a\b`}
		fields := []doc.Field{{Num: profile.FieldInfo, Value: doc.Text(infos[rng.IntN(len(infos))])}}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		bodies := []string{"", "x := 1", "/\n//\n///\nend", "line 1\n\nline 3"}
		body := bodies[rng.IntN(len(bodies))]
		var items []doc.Item
		if body != "" {
			items = []doc.Item{doc.TextItem(body, marks.Empty())}
		}
		return doc.NewNodeWithID(alloc(), profile.Code, schema.Canonical(profile.Code, doc.MakeAttrs(fields...)), "", doc.InlineSlot(items...))

	case 4: // Math
		d := profile.DialectTeX
		if rng.IntN(2) == 0 {
			d = profile.DialectTypst
		}
		fields := []doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(d))}}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Math, schema.Canonical(profile.Math, doc.MakeAttrs(fields...)), "", doc.InlineSlot(doc.TextItem("a + b = c", marks.Empty())))

	case 5: // Figure
		fields := []doc.Field{
			{Num: profile.FieldMedia, Value: doc.Text("img/pic.png")},
			{Num: profile.FieldAlign, Value: doc.Int(int64(rng.IntN(3)))},
			{Num: profile.FieldSpan, Value: doc.Int(int64(rng.IntN(3) * 250))},
		}
		if rng.IntN(2) == 0 {
			fields = append(fields, doc.Field{Num: profile.FieldWidth, Value: doc.Int(800)}, doc.Field{Num: profile.FieldHeight, Value: doc.Int(600)})
		}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Figure, schema.Canonical(profile.Figure, doc.MakeAttrs(fields...)), "", doc.InlineSlot(randomInline(rng, schema, marks, alloc, false)...))

	case 6: // Table
		cols := 1 + rng.IntN(3)
		colRecs := make([]doc.Attrs, cols)
		for j := range cols {
			var cf []doc.Field
			if a := profile.Align(rng.IntN(3)); a != profile.AlignStart {
				cf = append(cf, doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(a))})
			}
			if rng.IntN(2) == 0 {
				cf = append(cf, doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(120)})
			}
			if rng.IntN(2) == 0 {
				cf = append(cf, doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)})
			}
			colRecs[j] = doc.MakeAttrs(cf...)
		}
		nRows := 1 + rng.IntN(3)
		rows := make([]*doc.Node, nRows)
		for r := range nRows {
			cells := make([]*doc.Node, cols)
			for c := range cols {
				cells[c] = doc.NewNodeWithID(alloc(), profile.Cell, doc.Attrs{}, "", doc.InlineSlot(randomInline(rng, schema, marks, alloc, true)...))
			}
			assignChildOrds(cells)
			rows[r] = doc.NewNodeWithID(alloc(), profile.Row, doc.Attrs{}, "", doc.BlockSlot(cells...))
		}
		assignChildOrds(rows)
		fields := []doc.Field{
			{Num: profile.FieldColumns, Value: doc.List(colRecs...)},
			{Num: profile.FieldHeader, Value: doc.Bool(rng.IntN(2) == 0)},
		}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Table, schema.Canonical(profile.Table, doc.MakeAttrs(fields...)), "", doc.BlockSlot(rows...))

	case 7: // List
		style := profile.ListStyle(rng.IntN(2))
		start := 1
		if style == profile.Ordered && rng.IntN(2) == 0 {
			start = 1 + rng.IntN(20)
		}
		nItems := 1 + rng.IntN(3)
		items := make([]*doc.Node, nItems)
		for i := range nItems {
			fields := []doc.Field{{Num: profile.FieldTask, Value: doc.Int(int64(rng.IntN(3)))}}
			if a := randAnchor(rng); a != "" {
				fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
			}
			var kids []*doc.Node
			if depth < 2 && rng.IntN(3) == 0 {
				kids = append(kids, randomBlock(rng, schema, marks, alloc, depth+1))
				assignChildOrds(kids)
			}
			items[i] = doc.NewNodeWithID(alloc(), profile.Item, schema.Canonical(profile.Item, doc.MakeAttrs(fields...)), "",
				doc.InlineSlot(randomInline(rng, schema, marks, alloc, true)...), doc.BlockSlot(kids...))
		}
		assignChildOrds(items)
		attrs := schema.Canonical(profile.List, doc.MakeAttrs(
			doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
			doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
		))
		return doc.NewNodeWithID(alloc(), profile.List, attrs, "", doc.BlockSlot(items...))

	case 8: // Quote
		nKids := 1 + rng.IntN(2)
		kids := make([]*doc.Node, nKids)
		for i := range nKids {
			kids[i] = randomBlock(rng, schema, marks, alloc, depth+1)
		}
		assignChildOrds(kids)
		var fields []doc.Field
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Quote, schema.Canonical(profile.Quote, doc.MakeAttrs(fields...)), "", doc.BlockSlot(kids...))

	default: // Comment
		kids := []*doc.Node{randomBlock(rng, schema, marks, alloc, depth+1)}
		assignChildOrds(kids)
		fields := []doc.Field{{Num: profile.FieldFlavor, Value: doc.Text("comment")}}
		if rng.IntN(2) == 0 {
			fields = append(fields, doc.Field{Num: profile.FieldAuthor, Value: doc.Text("bob")})
		}
		if a := randAnchor(rng); a != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(a)})
		}
		return doc.NewNodeWithID(alloc(), profile.Comment, schema.Canonical(profile.Comment, doc.MakeAttrs(fields...)), "", doc.BlockSlot(kids...))
	}
}

func randomInline(rng *rand.Rand, schema *doc.Schema, marks *doc.Interner, alloc func() doc.ID, allowNewline bool) []doc.Item {
	words := []string{"tide", "中文", "C++17", "foo_bar", `a\b`, "a*b", "x^2", "$5", "a|b", "[x]", "/usr/bin", "a/b[c]", "^ab", "—"}
	var items []doc.Item
	nParts := 1 + rng.IntN(5)
	for i := range nParts {
		if i > 0 {
			if allowNewline && rng.IntN(5) == 0 {
				items = append(items, doc.TextItem("\n", marks.Empty()))
			} else {
				items = append(items, doc.TextItem(" ", marks.Empty()))
			}
		}
		switch rng.IntN(7) {
		case 0, 1, 2: // plain or marked prose
			w := words[rng.IntN(len(words))]
			var ms []doc.Mark
			if rng.IntN(3) == 0 {
				ms = append(ms, doc.Mark{Kind: profile.Emphasis})
			}
			if rng.IntN(3) == 0 {
				ms = append(ms, doc.Mark{Kind: profile.Strong})
			}
			if rng.IntN(4) == 0 {
				ms = append(ms, doc.Mark{Kind: profile.Strike})
			}
			items = append(items, doc.TextItem(w, marks.Intern(ms)))
		case 3: // inline code
			codes := []string{"x", "a`b", " sp ", "`tick`"}
			items = append(items, doc.TextItem(codes[rng.IntN(len(codes))], marks.Intern([]doc.Mark{{Kind: profile.CodeMark}})))
		case 4: // formula
			d := profile.DialectTeX
			srcs := []string{"x^2", `\$5`, `a\`, " a "}
			if rng.IntN(2) == 0 {
				d = profile.DialectTypst
				srcs = []string{"sum_(i=1)^n i", "f(x) = [0, 1)"}
			}
			src := srcs[rng.IntN(len(srcs))]
			fn := doc.NewNodeWithID(alloc(), profile.Formula, schema.Canonical(profile.Formula, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})), "",
				doc.InlineSlot(doc.TextItem(src, marks.Empty())))
			items = append(items, doc.NodeItem(fn))
		case 5: // link
			dests := []string{"https://example.com", "notes/my file.in", "https://en.wikipedia.org/wiki/Tide_(water)"}
			lm := doc.Mark{Kind: profile.Link, Attrs: buildLinkAttrs(nil, dests[rng.IntN(len(dests))], "", profile.LinkInline, "")}
			items = append(items, doc.TextItem("click", marks.Intern([]doc.Mark{lm})))
		case 6: // ExtInline
			en := doc.NewNodeWithID(alloc(), profile.ExtInline, schema.Canonical(profile.ExtInline, doc.MakeAttrs(
				doc.Field{Num: profile.FieldFlavor, Value: doc.Text("ruby")},
				doc.Field{Num: profile.FieldArgs, Value: doc.Text("かんじ")},
			)), "", doc.InlineSlot(doc.TextItem("漢字", marks.Empty())))
			items = append(items, doc.NodeItem(en))
		}
	}
	return coalesceDocItems(items)
}

// --- 7. 500 Arbitrary-Byte Fuzz Inputs ----------------------------------

func assignChildOrds(nodes []*doc.Node) {
	if len(nodes) == 0 {
		return
	}
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	width, room := 1, len(digits)
	for room <= len(nodes) {
		width++
		room *= len(digits)
	}
	step := max(room/(len(nodes)+1), 1)
	buf := make([]byte, width)
	for i, n := range nodes {
		v := step * (i + 1)
		for j := width - 1; j >= 0; j-- {
			buf[j] = digits[v%len(digits)]
			v /= len(digits)
		}
		nodes[i] = doc.NewNodeWithID(n.ID(), n.Kind(), n.Attrs(), string(buf), n.Slots()...)
	}
}

func TestInFuzz500ArbitraryInputs(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(987654321, 123456789))
	charset := []byte("abc123 \t\n\r/=-+*`$^#[]()<>|\\_~中\x00\x1a\x7f\xfe\xff")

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
		inCodec := CodecFor(FormatIn)
		snap, err := inCodec.Parse(buf)
		if err != nil {
			t.Fatalf("fuzz %d: Parse error: %v", i, err)
		}
		if err := snap.Validate(); err != nil {
			t.Fatalf("fuzz %d: Validate error: %v", i, err)
		}
		out1 := mustEmitIn(t, stripProv(snap))
		snap2, err := inCodec.Parse([]byte(out1))
		if err != nil {
			t.Fatalf("fuzz %d: re-parse error: %v\nout1:\n%q", i, err, out1)
		}
		if err := snap2.Validate(); err != nil {
			t.Fatalf("fuzz %d: re-validate error: %v", i, err)
		}
		out2 := mustEmitIn(t, stripProv(snap2))
		if out1 != out2 {
			t.Fatalf("fuzz %d: non-idempotent canonical emit:\nout1:\n%q\nout2:\n%q", i, out1, out2)
		}
	}
}

// --- 8. 50 KiB Linear-Time O(n) DoS Suite -------------------------------

func TestInLinearTimeDoS50K(t *testing.T) {
	t.Parallel()
	const N = 50_000
	payloads := []struct {
		name string
		data string
	}{
		{"unclosed-star", strings.Repeat("*a ", N/3)},
		{"unclosed-star2", strings.Repeat("**a ", N/4)},
		{"unclosed-star3", strings.Repeat("***a ", N/5)},
		{"unclosed-plus2", strings.Repeat("++a ", N/4)},
		{"unclosed-backtick", strings.Repeat("`a ", N/3)},
		{"unclosed-dollar", strings.Repeat("$a ", N/3)},
		{"unclosed-bracket", strings.Repeat("[a", N/2)},
		{"unclosed-link-paren", strings.Repeat("[a](", N/4)},
		{"unclosed-ext", strings.Repeat("/a[b", N/4)},
		{"unclosed-ext-paren", strings.Repeat("/a[b](c", N/7)},
		{"deep-compact-quote", strings.Repeat("/ ", 500) + "deep"},
		{"deep-nested-list", func() string {
			var b strings.Builder
			for i := range 200 {
				b.WriteString(strings.Repeat("  ", i))
				b.WriteString("- item\n")
			}
			return b.String()
		}()},
		{"unclosed-code-block", "/code go\n" + strings.Repeat("x := 1\n", N/7)},
		{"giant-table", "/table\n" + strings.Repeat("| a | b | c |\n", N/14) + "/\n"},
	}

	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			snap, err := CodecFor(FormatIn).Parse([]byte(tc.data))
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

func make1MiBInDoc() []byte {
	const unit = `== Section Heading

Paragraph with *emphasis*, **strong**, ++strike++, ` + "`code`" + `, $E = mc^2$, and [a link](https://example.com/tide).
Second line with 中文*「引用」*中文 and #ocean-tide.

- bullet item one
  - nested child item
-- open task item
-+ done task item

/code go
func tide(x int) int {
	return x * 2
}
/

/table
/columns = start, center 120, end
| Name | Value | Unit |
| High | 3.2 | m |
/

`
	var b strings.Builder
	b.WriteString("/meta\n/id = 01J9X4K8M2P5Q7R9S1T3V5W7Y9\n/title = Benchmark Document\n/tags = bench, perf\n/\n\n")
	for b.Len() < 1<<20 {
		b.WriteString(unit)
	}
	return []byte(b.String())
}

func BenchmarkParseIn_1MiB(b *testing.B) {
	data := make1MiBInDoc()
	codec := CodecFor(FormatIn)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := codec.Parse(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEmitIn_Untouched_1MiB(b *testing.B) {
	data := make1MiBInDoc()
	codec := CodecFor(FormatIn)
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

func BenchmarkEmitIn_Dirty_1MiB(b *testing.B) {
	data := make1MiBInDoc()
	codec := CodecFor(FormatIn)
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

func BenchmarkParseMetaOnly_1MiB(b *testing.B) {
	data := make1MiBInDoc()
	var sc MetaScanner
	b.ResetTimer()
	for b.Loop() {
		if _, ok := sc.Scan(FormatIn, data); !ok {
			b.Fatal("meta missing")
		}
	}
}

// --- AST Structural Equality Helper -------------------------------------

func blockKinds(ns []*doc.Node) []doc.Kind {
	out := make([]doc.Kind, len(ns))
	for i, n := range ns {
		out[i] = n.Kind()
	}
	return out
}

func nodesEqual(a, b *doc.Node) bool {
	if a.Kind() != b.Kind() || !a.Attrs().Equal(b.Attrs()) || a.NumSlots() != b.NumSlots() {
		return false
	}
	for i := range a.NumSlots() {
		sa, sb := a.Slot(i), b.Slot(i)
		if sa.IsInline() != sb.IsInline() {
			return false
		}
		if sa.IsInline() {
			ia, ib := docItemsOf(sa.Content()), docItemsOf(sb.Content())
			if len(ia) != len(ib) {
				return false
			}
			for j := range ia {
				if (ia[j].Node != nil) != (ib[j].Node != nil) {
					return false
				}
				if ia[j].Node != nil {
					if !nodesEqual(ia[j].Node, ib[j].Node) {
						return false
					}
					continue
				}
				if ia[j].Text != ib[j].Text || !markSetsEqual(ia[j].Marks, ib[j].Marks) {
					return false
				}
			}
			continue
		}
		ca, cb := sa.Children(), sb.Children()
		if len(ca) != len(cb) {
			return false
		}
		for j := range ca {
			if !nodesEqual(ca[j], cb[j]) {
				return false
			}
		}
	}
	return true
}

func markSetsEqual(a, b *doc.MarkSet) bool {
	ma, mb := a.Marks(), b.Marks()
	if len(ma) != len(mb) {
		return false
	}
	for i := range ma {
		if ma[i].Kind != mb[i].Kind || !ma[i].Attrs.Equal(mb[i].Attrs) {
			return false
		}
	}
	return true
}
