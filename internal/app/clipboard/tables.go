package clipboard

import (
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// TableText reads plain text another application copied as a spreadsheet table
// (lines of cells separated by tabs). A single line without a tab is no table.
// Markdown pipe tables are parsed by syntax.ParseMarkdownSlice instead.
func TableText(text string) (vocab.Slice, bool) {
	if !strings.Contains(text, "\t") {
		return vocab.Slice{}, false
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	rows := make([][]string, 0, len(lines))
	for _, l := range lines {
		rows = append(rows, strings.Split(l, "\t"))
	}
	t := profile.TableOf(rows)
	shape := profile.TableShapeOf(t)
	shape.Header = false
	// A spreadsheet's lines have no header.
	return vocab.Slice{Nodes: []*doc.Node{doc.NewNode(profile.Table, shape.Attrs(), t.Slots()...)}}, true
}
