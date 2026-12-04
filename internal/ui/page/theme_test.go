package page

import (
	"testing"

	"github.com/caelyreth/incipit/internal/app/fonts"
	"github.com/caelyreth/incipit/internal/editor/present"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

func TestFamilyAndAppendSpansRouting(t *testing.T) {
	t.Parallel()
	m := Metrics{
		Body: 17,
		Fonts: fonts.Families{
			Latin: "Georgia, serif",
			CJK:   "Noto Serif SC, serif",
			Code:  "JetBrains Mono, monospace",
		},
	}

	if got := family(present.FontBody, m); got != "Georgia, serif" {
		t.Fatalf("FontBody family = %q", got)
	}
	if got := family(present.FontMono, m); got != "JetBrains Mono, monospace" {
		t.Fatalf("FontMono family = %q", got)
	}
	if got := family(present.FontMono, Metrics{}); got != theme.MonoFontFamily {
		t.Fatalf("default FontMono family = %q, want %q", got, theme.MonoFontFamily)
	}

	// Mixed Latin + CJK prose splits into contiguous script runs.
	got := appendSpans(nil, "Hello 世界，test 漢字!", present.Style{Font: present.FontBody, Size: 1}, m)
	want := []struct{ text, font string }{
		{"Hello ", "Georgia, serif"},
		{"世界，", "Noto Serif SC, serif"},
		{"test ", "Georgia, serif"},
		{"漢字", "Noto Serif SC, serif"},
		{"!", "Georgia, serif"},
	}
	if len(got) != len(want) {
		t.Fatalf("appendSpans count = %d (%+v), want %d", len(got), got, len(want))
	}
	for i, w := range want {
		if got[i].Text != w.text || got[i].Font != w.font {
			t.Errorf("span[%d] = (%q, %q), want (%q, %q)", i, got[i].Text, got[i].Font, w.text, w.font)
		}
	}

	// Code spans stay on Code without CJK splitting.
	code := appendSpans(nil, "x := \"中文\"", present.Style{Font: present.FontMono, Size: 0.9}, m)
	if len(code) != 1 || code[0].Font != "JetBrains Mono, monospace" {
		t.Fatalf("code spans = %+v", code)
	}

	// Without a distinct CJK stack, prose stays a single span.
	uniform := appendSpans(nil, "Hello 世界", present.Style{Font: present.FontBody, Size: 1}, Metrics{
		Body:  17,
		Fonts: fonts.Families{Latin: "Georgia, serif"},
	})
	if len(uniform) != 1 || uniform[0].Font != "Georgia, serif" {
		t.Fatalf("uniform spans = %+v", uniform)
	}
}
