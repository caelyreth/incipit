package syntax

import (
	"slices"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestScanTagsMatchesProfileTagsIn(t *testing.T) {
	t.Parallel()
	schema := profile.Schema()
	intern := doc.NewInterner()
	code := intern.Intern([]doc.Mark{{Kind: profile.CodeMark}})
	em := intern.Intern([]doc.Mark{{Kind: profile.Emphasis}})
	formula := doc.NewNode(profile.Formula, doc.Attrs{}, doc.InlineSlot(doc.TextItem("x", nil)))

	cases := []struct {
		name  string
		items []doc.Item
	}{
		{"plain", []doc.Item{doc.TextItem("notes on #ocean and #moon-phase and #tag_1!", nil)}},
		{"trailing-hyphen", []doc.Item{doc.TextItem("#foo- #bar--baz- #a-", nil)}},
		{"non-tags", []doc.Item{doc.TextItem("# heading C# #1 a/#b #foo#bar", nil)}},
		{"open-punct", []doc.Item{doc.TextItem("(#paren) [#brack] {#brace} “#quote” 「#cjk」", nil)}},
		{"unicode", []doc.Item{doc.TextItem("#日本語 #café #über_2", nil)}},
		{"with-code-mark", []doc.Item{
			doc.TextItem("before #a ", nil),
			doc.TextItem("#inCode", code),
			doc.TextItem("#afterCode #ok", nil),
		}},
		{"tag-cut-by-code", []doc.Item{
			doc.TextItem("#pre", nil),
			doc.TextItem("code", code),
			doc.TextItem(" #post", em),
		}},
		{"tag-cut-by-node", []doc.Item{
			doc.TextItem("#pre", nil),
			doc.NodeItem(formula),
			doc.TextItem("#afterNode #ok", nil),
		}},
		{"empty-prose", []doc.Item{doc.TextItem("no triggers anywhere on this entire line", nil)}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := doc.NewInline(tc.items...)
			want := profile.TagsIn(in, 0, in.Len())
			ls := vocab.BuildLineSlice(schema, in, 0, in.Len(), false)
			got := ScanTags(ls, 0)
			if !slices.Equal(got, want) {
				t.Fatalf("ScanTags = %+v, want %+v", got, want)
			}
		})
	}
}

func TestScanLineFusedAndZeroedLUT(t *testing.T) {
	t.Parallel()
	schema := profile.Schema()
	intern := doc.NewInterner()
	code := intern.Intern([]doc.Mark{{Kind: profile.CodeMark}})
	in := doc.NewInline(
		doc.TextItem("See #ocean_tag **bold** _em_ ~~del~~ `c` $x ", nil),
		doc.TextItem("#no *no* $no", code),
	)
	ls := vocab.BuildLineSlice(schema, in, 0, in.Len(), false)

	// Full fused pass collects tags, delims, and math in one scan while skipping CodeMark.
	full := NewLineScanner(LineScanOptions{
		Tags: true, Asterisks: true, Underscores: true, Strike: true, Code: true, Math: true,
	})
	res := full.ScanLine(ls, 10)
	if len(res.Tags) != 1 || res.Tags[0].Name != "ocean_tag" || res.Tags[0].From != 14 {
		t.Fatalf("tags = %+v", res.Tags)
	}
	if len(res.Math) != 1 {
		t.Fatalf("math = %+v, want 1 prose $", res.Math)
	}
	// ** (x2), _ (x2), ~~ (x2), ` (x2) = 8 runs (underscore inside #ocean_tag is consumed by tag).
	if len(res.Delims) != 8 {
		t.Fatalf("delims = %+v (len %d), want 8", res.Delims, len(res.Delims))
	}

	// Disabled options MUST have zeroed LUT entries and return no spans for them.
	onlyAsterisks := NewLineScanner(LineScanOptions{Asterisks: true})
	lut := onlyAsterisks.LUT()
	for _, b := range []byte{'#', '_', '~', '`', '$'} {
		if lut[b] != 0 {
			t.Fatalf("disabled trigger %q has non-zero LUT entry %d", b, lut[b])
		}
	}
	if lut['*'] == 0 {
		t.Fatal("enabled trigger '*' has zero LUT entry")
	}
	res2 := onlyAsterisks.ScanLine(ls, 0)
	if len(res2.Tags) != 0 || len(res2.Math) != 0 || len(res2.Delims) != 2 {
		t.Fatalf("onlyAsterisks scan = %+v, want 0 tags, 0 math, 2 '*' runs", res2)
	}

	// Zero-option scanner is inactive and returns empty immediately.
	empty := NewLineScanner(LineScanOptions{})
	if empty.Active() {
		t.Fatal("empty scanner reported Active() == true")
	}
}

func TestScanLinePlainProseZeroAlloc(t *testing.T) {
	// Not parallel: testing.AllocsPerRun requires GOMAXPROCS(1).
	schema := profile.Schema()
	full := NewLineScanner(LineScanOptions{
		Tags: true, Asterisks: true, Underscores: true, Strike: true, Code: true, Math: true,
	})
	plainIn := doc.NewInline(doc.TextItem("The tide went out quietly across the bay at dawn.", nil))
	plainLS := vocab.BuildLineSlice(schema, plainIn, 0, plainIn.Len(), false)
	allocs := testing.AllocsPerRun(100, func() {
		r := full.ScanLine(plainLS, 0)
		if len(r.Tags) != 0 || len(r.Delims) != 0 || len(r.Math) != 0 {
			t.Fatal("unexpected trigger in plain prose")
		}
	})
	if allocs != 0 {
		t.Fatalf("ScanLine on plain prose allocated %.1f times, want 0", allocs)
	}
}
