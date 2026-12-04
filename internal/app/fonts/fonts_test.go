package fonts

import "testing"

func TestCatalogLatinAndLanguages(t *testing.T) {
	langs := Languages()
	if len(langs) != 4 {
		t.Fatalf("Languages() = %d faces, want 4", len(langs))
	}
	for _, f := range langs {
		if f.IsLatin() {
			t.Errorf("Languages() included Latin face %q", f.ID)
		}
	}
	for _, style := range []Style{Serif, Sans} {
		lat, ok := Latin(style)
		if !ok || !lat.IsLatin() {
			t.Fatalf("Latin(%v) missing: %+v, %v", style, lat, ok)
		}
		if len(lat.Files) < 4 {
			t.Errorf("Latin(%v) expected upright+italic weights, got %d files", style, len(lat.Files))
		}
		if got, ok := LookupFamily(lat.Family); !ok || got.ID != lat.ID {
			t.Errorf("LookupFamily(%q) = %+v, %v", lat.Family, got, ok)
		}
	}
}

func TestResolveFamily(t *testing.T) {
	cases := []struct {
		base, primary string
		want          string
	}{
		{"serif", "", "serif"},
		{"sans-serif", "", "sans-serif"},
		{"serif", "Georgia", "Georgia, serif"},
		{"serif", "serif", "serif"},
		{"monospace", "JetBrains Mono", "JetBrains Mono, monospace"},
	}
	for _, c := range cases {
		if got := ResolveFamily(c.base, c.primary); got != c.want {
			t.Errorf("ResolveFamily(%q, %q) = %q, want %q", c.base, c.primary, got, c.want)
		}
	}
}

func TestResolve(t *testing.T) {
	kept := map[string]bool{"serif-latin": true, "serif-sc": true}
	isKept := func(id string) bool { return kept[id] }

	if got := Resolve(Serif, "", "", "", "", nil); got != (Families{Latin: "serif", Code: "monospace"}) {
		t.Fatalf("default serif = %+v", got)
	}
	if got := Resolve(Serif, "", "", "", "sc", isKept); got != (Families{Latin: "serif", CJK: "Noto Serif SC, serif", Code: "monospace"}) {
		t.Fatalf("default latin + kept sc = %+v", got)
	}
	if got := Resolve(Serif, "Georgia", "Songti SC", "JetBrains Mono", "sc", isKept); got != (Families{
		Latin: "Georgia, serif",
		CJK:   "Songti SC, serif",
		Code:  "JetBrains Mono, monospace",
	}) {
		t.Fatalf("pinned slots = %+v", got)
	}
	if got := Resolve(Sans, "Noto Sans", "Noto Sans SC", "", "sc", isKept); got != (Families{Latin: "sans-serif", Code: "monospace"}) {
		t.Fatalf("unkept managed sans = %+v", got)
	}
}
