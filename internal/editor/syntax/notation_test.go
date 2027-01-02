package syntax

import (
	"slices"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestNotationSpecIncAndMD(t *testing.T) {
	t.Parallel()

	inNS := CodecFor(FormatIn).AsNotation(vocab.CapsIn, NotationOptions{})
	mdNS := CodecFor(FormatMarkdown).AsNotation(vocab.CapsMarkdown, NotationOptions{})
	mdUnder := CodecFor(FormatMarkdown).AsNotation(vocab.CapsMarkdown, NotationOptions{Underscores: true})

	// Capabilities & trigger tables.
	if inNS.Capabilities() != vocab.CapsIn {
		t.Fatalf("inNS caps = %b, want CapsIn", inNS.Capabilities())
	}
	if mdNS.Capabilities() != vocab.CapsMarkdown {
		t.Fatalf("mdNS caps = %b, want CapsMarkdown", mdNS.Capabilities())
	}
	if inNS.InlineTriggerTable()['_'] != 0 {
		t.Fatal(".in trigger table must keep '_' = 0 (no underscore emphasis)")
	}
	if mdNS.InlineTriggerTable()['_'] == 0 || mdNS.InlineTriggerTable()['~'] == 0 {
		t.Fatal(".md trigger table missing '_' or '~'")
	}

	// Mark spellings & FieldDelim.
	if got := inNS.MarkSpellings(profile.Strike); !slices.Equal(got, []vocab.Spelling{"++"}) {
		t.Fatalf("in strike spellings = %v, want [++]", got)
	}
	if got := mdNS.MarkSpellings(profile.Strike); !slices.Equal(got, []vocab.Spelling{"~~"}) {
		t.Fatalf("md strike spellings = %v, want [~~]", got)
	}
	if o, c := mdNS.MarkDelims(doc.Mark{Kind: profile.Emphasis, Attrs: doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})}); o != "_" || c != "_" {
		t.Fatalf("FieldDelim '_' gave (%q, %q), want (_, _)", o, c)
	}
	if o, c := mdUnder.MarkDelims(doc.Mark{Kind: profile.Strong}); o != "__" || c != "__" {
		t.Fatalf("Underscores opt gave (%q, %q), want (__, __)", o, c)
	}
	if got := mdNS.SpelledMarks(); !slices.Equal(got, []doc.MarkKind{profile.CodeMark, profile.Strike, profile.Emphasis, profile.Strong}) {
		t.Fatalf("SpelledMarks order = %v", got)
	}

	// Dynamic code fence sizing matches Emit 1:1 in both .md and .in.
	mdSnap, err := CodecFor(FormatMarkdown).Parse([]byte("~~~~go\n```\n~~~~\n"))
	if err != nil {
		t.Fatal(err)
	}
	mdCode := mdSnap.Root().Slot(0).Child(0)
	if open, close, ok := mdNS.BlockMarker(mdSnap, mdCode); !ok || open != "~~~~go\n" || close != "\n~~~~" {
		t.Fatalf("md BlockMarker(tilde code) = (%q, %q, %v)", open, close, ok)
	}

	inSnap, err := CodecFor(FormatIn).Parse([]byte("//code go\n/\n//\n"))
	if err != nil {
		t.Fatal(err)
	}
	inCode := inSnap.Root().Slot(0).Child(0)
	if open, close, ok := inNS.BlockMarker(inSnap, inCode); !ok || open != "//code go\n" || close != "\n//" {
		t.Fatalf("in BlockMarker(nested slash code) = (%q, %q, %v)", open, close, ok)
	}

	// Dynamic code span sizing.
	if got := CodeSpanDelim("plain"); got != "`" {
		t.Fatalf("CodeSpanDelim(plain) = %q, want `", got)
	}
	if got := CodeSpanDelim("a`b"); got != "``" {
		t.Fatalf("CodeSpanDelim(a`b) = %q, want ``", got)
	}

	// TableRow / tableAligns / ParseOrdered.
	if got := TableRow(`| a \| b | c |`); !slices.Equal(got, []string{"a | b", "c"}) {
		t.Fatalf("TableRow = %v", got)
	}
	if aligns, ok := tableAligns("| :--- | :---: | ---: |"); !ok || !slices.Equal(aligns, []profile.Align{profile.AlignStart, profile.AlignCenter, profile.AlignEnd}) {
		t.Fatalf("tableAligns = (%v, %v)", aligns, ok)
	}
	if n, ok := ParseOrdered("12."); !ok || n != 12 {
		t.Fatalf("ParseOrdered(12.) = (%d, %v)", n, ok)
	}
}
