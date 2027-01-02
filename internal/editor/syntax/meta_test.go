package syntax

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/profile"
)

func TestMetaHeaderPrefixAndStubAPI(t *testing.T) {
	t.Parallel()

	prefixCases := []struct {
		name   string
		format FormatID
		head   string
		want   bool
	}{
		{"in-basic", FormatIn, "/meta\n/title = A\n/\n", true},
		{"in-multi-slash", FormatIn, "///meta\r\n", true},
		{"in-bom", FormatIn, "\xEF\xBB\xBF/meta\n", true},
		{"in-eof", FormatIn, "/meta", true},
		{"in-space", FormatIn, "/meta \n", true},
		{"in-tab", FormatIn, "/meta\t\n", true},
		{"in-wrong-kind", FormatIn, "/metadata\n", false},
		{"in-no-slash", FormatIn, "meta\n", false},
		{"md-yaml-lf", FormatMarkdown, "---\ntitle: A\n---\n", true},
		{"md-yaml-crlf", FormatMarkdown, "---\r\ntitle: A\r\n---\r\n", true},
		{"md-toml-lf", FormatMarkdown, "+++\ntitle = \"A\"\n+++\n", true},
		{"md-toml-crlf", FormatMarkdown, "\xEF\xBB\xBF+++\r\ntitle = \"A\"\r\n", true},
		{"md-no-nl", FormatMarkdown, "---", false},
		{"md-space-after", FormatMarkdown, "--- \n", false},
		{"unknown-fmt", FormatID(99), "/meta\n", false},
	}
	for _, tc := range prefixCases {
		if got := HasMetaHeaderPrefix(tc.format, []byte(tc.head)); got != tc.want {
			t.Errorf("%s: HasMetaHeaderPrefix = %v, want %v", tc.name, got, tc.want)
		}
		if codec := CodecFor(tc.format); codec != nil {
			if got := codec.HasMetaHeaderPrefix([]byte(tc.head)); got != tc.want {
				t.Errorf("%s: codec.HasMetaHeaderPrefix = %v, want %v", tc.name, got, tc.want)
			}
		}
	}

	created := time.Date(2026, 3, 15, 10, 20, 30, 123000000, time.FixedZone("UTC+2", 2*3600))
	updated := time.Date(2026, 3, 16, 11, 22, 33, 456000000, time.UTC)

	// Exact .in stub format matching storage/notebook.go.
	inStub := FormatMetaStub(FormatIn, "Line1\r\nLine2", created, updated)
	wantIn := "/meta\n/title = Line1  Line2\n/created = 2026-03-15T08:20:30.123Z\n/updated = 2026-03-16T11:22:33.456Z\n/\n"
	if string(inStub) != wantIn {
		t.Fatalf("FormatMetaStub(FormatIn) =\n%q\nwant:\n%q", string(inStub), wantIn)
	}
	if !CodecFor(FormatIn).HasMetaHeaderPrefix(inStub) {
		t.Fatal("inStub missing meta header prefix")
	}
	inHdr, ok := CodecFor(FormatIn).ScanMeta(inStub)
	if !ok || inHdr.Title != "Line1  Line2" || inHdr.Created != "2026-03-15T08:20:30.123Z" || inHdr.Updated != "2026-03-16T11:22:33.456Z" {
		t.Fatalf("ScanMeta(inStub) = (%+v, %v)", inHdr, ok)
	}
	if !CodecFor(FormatIn).IsMetaOnlyStub(inStub, inHdr.EndByte) {
		t.Fatal("inStub should be IsMetaOnlyStub")
	}
	inWithBody := append(bytes.Clone(inStub), []byte("\nHello\n")...)
	if CodecFor(FormatIn).IsMetaOnlyStub(inWithBody, inHdr.EndByte) {
		t.Fatal("inWithBody should not be IsMetaOnlyStub")
	}
	// BOM + CRLF .in stub.
	inBOMCRLF := []byte("\xEF\xBB\xBF" + strings.ReplaceAll(wantIn, "\n", "\r\n") + "\r\n")
	inHdr2, ok := CodecFor(FormatIn).ScanMeta(inBOMCRLF)
	if !ok || !IsMetaOnlyStub(FormatIn, inBOMCRLF, inHdr2.EndByte) {
		t.Fatalf("BOM+CRLF in stub check failed: ok=%v end=%d", ok, inHdr2.EndByte)
	}

	// Markdown YAML stub round-trip + quoting edge cases.
	for _, title := range []string{"My Note", " padded ", `"Quoted"`, `'Single'`} {
		mdStub := CodecFor(FormatMarkdown).FormatMetaStub(title, created, time.Time{})
		if !CodecFor(FormatMarkdown).HasMetaHeaderPrefix(mdStub) {
			t.Fatalf("mdStub(%q) missing prefix: %q", title, mdStub)
		}
		mdHdr, ok := CodecFor(FormatMarkdown).ScanMeta(mdStub)
		if !ok || mdHdr.Title != title || mdHdr.Created != "2026-03-15T08:20:30.123Z" || mdHdr.Updated != "" {
			t.Fatalf("ScanMeta(mdStub %q) = (%+v, %v)", title, mdHdr, ok)
		}
		if !CodecFor(FormatMarkdown).IsMetaOnlyStub(mdStub, mdHdr.EndByte) {
			t.Fatalf("mdStub(%q) should be IsMetaOnlyStub", title)
		}
		mdWithBody := append(bytes.Clone(mdStub), []byte("\nBody\n")...)
		if CodecFor(FormatMarkdown).IsMetaOnlyStub(mdWithBody, mdHdr.EndByte) {
			t.Fatalf("mdWithBody(%q) should not be IsMetaOnlyStub", title)
		}
	}
	if FormatMetaStub(FormatIn, "", created, updated) != nil || FormatMetaStub(FormatID(99), "x", created, updated) != nil {
		t.Fatal("empty title or unknown format must return nil")
	}
}

func TestStripCommentsMDToInAndSinglePassPaste(t *testing.T) {
	t.Parallel()

	// StripComments: nested comments, comment-only quote pruning, marks preserved.
	inDoc := "/meta\n/title = T\n/\n\n**bold** and [link](https://example.com) and `code` and $x^2$\n\n/comment\n/author = Ada\nSecret note\n/\n\n//quote\n/comment\nOnly comment inside quote\n/\n//\n\n//quote\nKept quote body\n\n/comment\nInner note\n/\n//\n"
	snap, err := CodecFor(FormatIn).Parse([]byte(inDoc))
	if err != nil {
		t.Fatal(err)
	}
	stripped := StripComments(snap)
	if stripped == snap {
		t.Fatal("StripComments returned original snapshot unchanged")
	}
	outBytes, err := CodecFor(FormatIn).EmitBytes(stripped)
	if err != nil {
		t.Fatal(err)
	}
	outStr := string(outBytes)
	if strings.Contains(outStr, "Secret note") || strings.Contains(outStr, "Only comment") || strings.Contains(outStr, "Inner note") {
		t.Fatalf("StripComments leaked comment text:\n%s", outStr)
	}
	if !strings.Contains(outStr, "**bold**") || !strings.Contains(outStr, "https://example.com") || !strings.Contains(outStr, "Kept quote body") {
		t.Fatalf("StripComments lost content:\n%s", outStr)
	}
	// Calling StripComments again is a zero-work no-op returning the same pointer.
	if StripComments(stripped) != stripped {
		t.Fatal("second StripComments should return same snapshot")
	}
	// Document containing only comments yields a valid single empty paragraph.
	onlyComment, err := CodecFor(FormatIn).Parse([]byte("/comment\njust a note\n/\n"))
	if err != nil {
		t.Fatal(err)
	}
	onlyStripped := StripComments(onlyComment)
	if kids := onlyStripped.Root().Slot(0).Children(); len(kids) != 1 || kids[0].Kind() != profile.Paragraph {
		t.Fatalf("comment-only StripComments children = %d", len(kids))
	}

	// MDToIn (direct emitRootBytes) must match EmitBytes(MDToInSnapshot) byte-for-byte.
	mdSample := []byte("---\ntitle: Parity\ntags: [a, b]\n---\n\n# Heading\n\nParagraph with **bold**, *em*, `code`, [ref][r1], and $a+b$.\n\n> Quoted line\n>\n> > Nested quote\n\n- item 1\n  - nested\n- [x] done\n\n| A | B |\n| :--- | ---: |\n| 1 | 2 |\n\n```go\nfmt.Println(1)\n```\n\n[r1]: https://example.com\n[unused]: https://unused.example\n")
	direct, err := MDToIn(mdSample)
	if err != nil {
		t.Fatal(err)
	}
	mdSnap, err := CodecFor(FormatMarkdown).Parse(mdSample)
	if err != nil {
		t.Fatal(err)
	}
	inSnap, err := MDToInSnapshot(mdSnap)
	if err != nil {
		t.Fatal(err)
	}
	viaSnap, err := CodecFor(FormatIn).EmitBytes(inSnap)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(direct, viaSnap) {
		t.Fatalf("MDToIn != EmitBytes(MDToInSnapshot):\ndirect:\n%s\nviaSnap:\n%s", direct, viaSnap)
	}

	// Nested slash container whose body begins with a /key = val-looking line (in-place shift).
	kvQuote := "//quote\n/id = q1\n\n\\/fake = val\n//\n"
	kvSnap, err := CodecFor(FormatIn).Parse([]byte(kvQuote))
	if err != nil {
		t.Fatal(err)
	}
	// Force dirty emit by clearing provenance.
	dirtyKV, err := CodecFor(FormatIn).EmitBytes(kvSnap.WithProvenance(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	reparsedKV, err := CodecFor(FormatIn).Parse(dirtyKV)
	if err != nil {
		t.Fatal(err)
	}
	if got := reparsedKV.Root().Slot(0).Child(0).Slot(0).Child(0).Slot(0).Content().Text(); got != "/fake = val" {
		t.Fatalf("in-place container shift round-trip got %q, want %q (emitted:\n%s)", got, "/fake = val", dirtyKV)
	}

	// Single-pass ParseMarkdownSliceWithPictures.
	accept := func(string) bool { return true }
	remote := []byte("## Title\n\n![remote](https://example.com/pic.png)\n")
	sl, pics, ok := ParseMarkdownSliceWithPictures(remote, accept)
	if !ok || len(pics) != 0 || len(sl.Nodes) != 2 {
		t.Fatalf("remote ParseMarkdownSliceWithPictures = (nodes=%d, pics=%v, ok=%v)", len(sl.Nodes), pics, ok)
	}
	local := []byte("\xEF\xBB\xBFIntro\r\n\r\n![local](/tmp/test.png)\r\n")
	sl2, pics2, ok2 := ParseMarkdownSliceWithPictures(local, accept)
	if ok2 || !sl2.Empty() || len(pics2) != 1 || pics2[0].Path != "/tmp/test.png" {
		t.Fatalf("local ParseMarkdownSliceWithPictures = (empty=%v, pics=%+v, ok=%v)", sl2.Empty(), pics2, ok2)
	}
}
