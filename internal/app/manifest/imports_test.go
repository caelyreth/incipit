package manifest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const repoModule = "github.com/caelyreth/incipit/"

// TestD14ImportBoundary checks the architectural dependency contract across the repo:
//   - internal/editor/doc imports nothing internal.
//   - Nothing under internal/editor imports internal/app or internal/ui.
//   - Nothing under internal/text imports internal/app, internal/editor, or internal/ui.
//   - Nothing under internal/app imports internal/ui.
//   - internal/app/storage does not import internal/editor/{engine,policy,policies,present}.
//   - internal/app/workspace imports no other internal/app, internal/editor, or internal/ui package.
//   - internal/app/export imports only doc and syntax.
//   - Format converters (internal/app/html) import only
//     doc, vocab, and profile (never engine, policy, policies, storage, or ui).
//   - internal/app/clipboard imports only doc, vocab, profile, syntax and
//     internal/app/html.
func TestD14ImportBoundary(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..")
	checks := []struct {
		dir            string
		allowed        []string
		forbidPrefixes []string
		exactAllow     bool
	}{
		{dir: "internal/editor/doc", allowed: nil, exactAllow: true},
		{dir: "internal/editor", forbidPrefixes: []string{"internal/app/", "internal/ui/"}},
		{dir: "internal/editor/syntax", allowed: []string{"internal/editor/doc", "internal/editor/profile", "internal/editor/vocab"}, exactAllow: true},
		{dir: "internal/text", forbidPrefixes: []string{"internal/app/", "internal/editor/", "internal/ui/"}},
		{dir: "internal/app", forbidPrefixes: []string{"internal/ui/"}},
		{dir: "internal/app/storage", forbidPrefixes: []string{
			"internal/editor/engine",
			"internal/editor/policy",
			"internal/editor/policies",
			"internal/editor/present",
		}},
		{dir: "internal/app/workspace", forbidPrefixes: []string{"internal/app/", "internal/editor/", "internal/ui/"}},
		{dir: "internal/app/export", allowed: []string{"internal/editor/doc", "internal/editor/syntax"}, exactAllow: true},
		{dir: "internal/app/html", allowed: []string{"internal/editor/doc", "internal/editor/profile", "internal/editor/vocab"}, exactAllow: true},
		{dir: "internal/app/clipboard", allowed: []string{"internal/app/html", "internal/editor/doc", "internal/editor/profile", "internal/editor/syntax", "internal/editor/vocab"}, exactAllow: true},
	}

	for _, c := range checks {
		abs := filepath.Join(root, c.dir)
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(abs, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				dep, ok := strings.CutPrefix(p, repoModule)
				if !ok {
					continue
				}
				for _, prefix := range c.forbidPrefixes {
					if dep == prefix || strings.HasPrefix(dep, prefix) && (strings.HasSuffix(prefix, "/") || strings.HasPrefix(dep[len(prefix):], "/")) {
						t.Errorf("%s imports %s (boundary forbids %s -> %s)", filepath.ToSlash(rel), dep, c.dir, prefix)
					}
				}
				if c.exactAllow && !slices.Contains(c.allowed, dep) {
					t.Errorf("%s imports %s (boundary allows only %v)", filepath.ToSlash(rel), dep, c.allowed)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
