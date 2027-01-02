package storage

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

func seedBenchNotebook(b *testing.B, root string, count int) {
	b.Helper()
	inBody := strings.Repeat("Waves rise and fall along the granite harbor wall #coastal.\n\n", 12)
	mdBody := strings.Repeat("Observing _pelicans_ and **gulls** near the lighthouse #dawn.\n\n", 12)
	for i := range count {
		switch i % 4 {
		case 0:
			// Full .in document with /meta header + tasks.
			p := filepath.Join(root, fmt.Sprintf("note-%03d.in", i))
			src := fmt.Sprintf("/meta\n/title = Sheet %d\n/created = 2026-01-01T00:00:00Z\n/\n\n= Sheet %d\n\n%s-- Check chart %d\n-+ Pack bag\n", i, i, inBody, i)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				b.Fatal(err)
			}
		case 1:
			// Full .md document with YAML frontmatter + tasks.
			p := filepath.Join(root, fmt.Sprintf("note-%03d.md", i))
			src := fmt.Sprintf("---\ntitle: Field %d\ncreated: 2026-01-01T00:00:00Z\nupdated: 2026-02-01T00:00:00Z\n---\n\n# Field %d\n\n%s- [ ] Sketch %d\n- [x] Log tide\n", i, i, mdBody, i)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				b.Fatal(err)
			}
		case 2:
			// Metadata-only .in stub.
			p := filepath.Join(root, fmt.Sprintf("stub-%03d.in", i))
			src := fmt.Sprintf("/meta\n/title = Stub In %d\n/created = 2026-01-01T00:00:00Z\n/updated = 2026-02-01T00:00:00Z\n/\n", i)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				b.Fatal(err)
			}
		case 3:
			// Metadata-only .md stub.
			p := filepath.Join(root, fmt.Sprintf("stub-%03d.md", i))
			src := fmt.Sprintf("---\ntitle: Stub MD %d\ncreated: 2026-01-01T00:00:00Z\nupdated: 2026-02-01T00:00:00Z\n---\n", i)
			if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkColdSyncIndex(b *testing.B) {
	root := b.TempDir()
	seedBenchNotebook(b, root, 64)
	s, err := Open(root)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		for _, q := range []string{`DELETE FROM tasks`, `DELETE FROM summaries`, `DELETE FROM files`} {
			if _, err := s.db.ExecContext(ctx, q); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		res, err := s.syncIndex(ctx)
		if err != nil || len(res.pages) != 64 {
			b.Fatalf("cold syncIndex = %d, %v", len(res.pages), err)
		}
	}
}

func BenchmarkWarmSyncIndex(b *testing.B) {
	root := b.TempDir()
	seedBenchNotebook(b, root, 64)
	s, err := Open(root)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	if res, err := s.syncIndex(ctx); err != nil || len(res.pages) != 64 {
		b.Fatalf("prime syncIndex = %d, %v", len(res.pages), err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, err := s.syncIndex(ctx)
		if err != nil || len(res.pages) != 64 {
			b.Fatalf("warm syncIndex = %d, %v", len(res.pages), err)
		}
	}
}

func BenchmarkScanMetaOnly(b *testing.B) {
	dir := b.TempDir()
	body64K := strings.Repeat("The tide rises and falls across the harbor stones.\n\n", 1250)

	inPath := filepath.Join(dir, "doc.in")
	if err := os.WriteFile(inPath, []byte("/meta\n/title = Harbor In\n/created = 2026-01-01T00:00:00Z\n/tags = sea, tide\n/\n\n"+body64K), 0o644); err != nil {
		b.Fatal(err)
	}
	yamlPath := filepath.Join(dir, "doc_yaml.md")
	if err := os.WriteFile(yamlPath, []byte("---\ntitle: Harbor YAML\ncreated: 2026-01-01T00:00:00Z\ntags: [sea, tide]\n---\n\n"+body64K), 0o644); err != nil {
		b.Fatal(err)
	}
	tomlPath := filepath.Join(dir, "doc_toml.md")
	if err := os.WriteFile(tomlPath, []byte("+++\ntitle = \"Harbor TOML\"\ncreated = \"2026-01-01T00:00:00Z\"\ntags = [\"sea\", \"tide\"]\n+++\n\n"+body64K), 0o644); err != nil {
		b.Fatal(err)
	}
	var longYAML bytes.Buffer
	longYAML.WriteString("---\n")
	for i := range 16 {
		fmt.Fprintf(&longYAML, "extra_%02d: %s\n", i, strings.Repeat("x", 36))
	}
	longYAML.WriteString("title: Expanded YAML\n---\n\n")
	longYAML.WriteString(body64K)
	longYAMLPath := filepath.Join(dir, "doc_yaml_long.md")
	if err := os.WriteFile(longYAMLPath, longYAML.Bytes(), 0o644); err != nil {
		b.Fatal(err)
	}

	cases := []struct {
		name string
		path string
	}{
		{"In_64KiB", inPath},
		{"MD_YAML_64KiB", yamlPath},
		{"MD_TOML_64KiB", tomlPath},
		{"MD_YAML_LongHeader_64KiB", longYAMLPath},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				hdr, ok, err := ScanMetaOnly(tc.path)
				if err != nil || !ok || hdr.Title == "" {
					b.Fatalf("ScanMetaOnly(%s) = (%+v, %v, %v)", tc.name, hdr, ok, err)
				}
			}
		})
	}
}

func BenchmarkAutosaveFlush(b *testing.B) {
	inBaseSrc := []byte("= Autosave Benchmark\n\n" + strings.Repeat("Waves roll steadily into the quiet harbor cove with **strong** and *italic* prose #tide.\n\n", 40))
	mdBaseSrc := []byte("# Autosave Benchmark\n\n" + strings.Repeat("Waves roll steadily into the quiet harbor cove with **strong** and _italic_ prose #tide.\n\n", 40))

	cases := []struct {
		name      string
		format    syntax.FormatID
		src       []byte
		untouched bool
	}{
		{"Modified_In", FormatIn, inBaseSrc, false},
		{"Modified_MD", FormatMarkdown, mdBaseSrc, false},
		{"Untouched_In", FormatIn, inBaseSrc, true},
		{"Untouched_MD", FormatMarkdown, mdBaseSrc, true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			root := b.TempDir()
			s, err := Open(root)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = s.Close() })
			saver := s.Autosave()
			b.Cleanup(func() { _ = saver.Close() })

			base, err := syntax.CodecFor(tc.format).Parse(tc.src)
			if err != nil {
				b.Fatal(err)
			}
			// Prime page 1 on disk so each iteration measures steady-state autosave.
			saver.ContentWithFormat(1, tc.format, Summarize(base.Root()), base)
			if err := saver.Flush(); err != nil {
				b.Fatal(err)
			}

			para := base.Root().Slot(0).Child(1)
			paraID := para.ID()
			paraLen := para.Slot(0).Len()
			txA := base.Begin(doc.Origin{Class: doc.OriginTyping})
			if err := txA.Apply(doc.EditText{At: doc.SlotRef{Node: paraID}, To: paraLen, Items: []doc.Item{doc.TextItem("Edited paragraph alpha.", nil)}}); err != nil {
				b.Fatal(err)
			}
			editedA, _ := txA.Commit()
			txB := base.Begin(doc.Origin{Class: doc.OriginTyping})
			if err := txB.Apply(doc.EditText{At: doc.SlotRef{Node: paraID}, To: paraLen, Items: []doc.Item{doc.TextItem("Edited paragraph beta.", nil)}}); err != nil {
				b.Fatal(err)
			}
			editedB, _ := txB.Commit()

			sumBase := Summarize(base.Root())
			sumA := Summarize(editedA.Root())
			sumB := Summarize(editedB.Root())

			b.ReportAllocs()
			b.ResetTimer()
			iter := 0
			for b.Loop() {
				if tc.untouched {
					saver.ContentWithFormat(1, tc.format, sumBase, base)
				} else if iter%2 == 0 {
					saver.ContentWithFormat(1, tc.format, sumA, editedA)
				} else {
					saver.ContentWithFormat(1, tc.format, sumB, editedB)
				}
				iter++
				if err := saver.Flush(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
