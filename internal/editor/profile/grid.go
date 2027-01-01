package profile

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// CellCoord is a cell by row and column.
type CellCoord struct{ Row, Column int }

// CellRange is a rectangle of a table's cells between an anchor and a head,
// or whole rows or columns of it. It implements doc.Region and vocab.RegionCopier.
type CellRange struct {
	Table        doc.ID
	Anchor, Head CellCoord
	WholeRows    bool
	WholeColumns bool
}

var (
	_ doc.Region         = CellRange{}
	_ vocab.RegionCopier = CellRange{}
)

// Owner is the table node owning this cell range.
func (cr CellRange) Owner() doc.ID { return cr.Table }

// AnchorCaret is the anchor cell's text start.
func (cr CellRange) AnchorCaret(r doc.Reader) doc.Caret { return cr.cellCaret(r, cr.Anchor) }

// HeadCaret is the head cell's text start.
func (cr CellRange) HeadCaret(r doc.Reader) doc.Caret { return cr.cellCaret(r, cr.Head) }

func (cr CellRange) cellCaret(r doc.Reader, at CellCoord) doc.Caret {
	if g, ok := GridOf(r, cr.Table); ok {
		rows, cols := g.Size()
		if at.Row >= 0 && at.Row < rows && at.Column >= 0 && at.Column < cols {
			if ref, ok := vocab.FirstTextSlot(g.Cell(at)); ok {
				return doc.CaretAt(doc.At(ref, 0))
			}
		}
	}
	return doc.CaretAt(doc.Pos{Node: cr.Table})
}

// Extent returns the cells covered by cr in reading order, clamped to its grid.
func (cr CellRange) Extent(r doc.Reader) []*doc.Node { return Cells(r, cr) }

// Map keeps cr when its table survives m, or drops it when the table is gone.
func (cr CellRange) Map(m doc.Mapper) (doc.Region, bool) {
	if _, ok := m.Map(doc.Pos{Node: cr.Table}, doc.BiasAfter); !ok {
		return nil, false
	}
	return cr, true
}

// Copy is a cell range's cells as a table of their own: the rows and columns
// it covers, their columns' shape, and the header when it holds the first row.
func (cr CellRange) Copy(r doc.Reader) (vocab.Slice, bool) {
	cells := Cells(r, cr)
	t, ok := r.Node(cr.Table)
	if len(cells) == 0 || !ok {
		return vocab.Slice{}, false
	}
	_, first, _ := Locate(r, cells[0].ID())
	_, last, _ := Locate(r, cells[len(cells)-1].ID())
	shape := TableShapeOf(t)
	shape.Columns = shape.Columns[first.Column : last.Column+1]
	shape.Header = shape.Header && first.Row == 0
	width := last.Column - first.Column + 1
	var rows []*doc.Node
	for i := 0; i < len(cells); i += width {
		row := make([]*doc.Node, width)
		for j := range row {
			row[j] = vocab.Fresh(cells[i+j])
		}
		rows = append(rows, doc.NewNode(Row, doc.Attrs{}, doc.BlockSlot(row...)))
	}
	return vocab.Slice{Nodes: []*doc.Node{doc.NewNode(Table, shape.Attrs(), doc.BlockSlot(rows...))}}, true
}

// CellSelection selects a table's cell range as a doc.Region selection.
func CellSelection(cr CellRange) doc.Selection { return doc.RegionSelection(cr) }

// CellRangeOf extracts a CellRange from sel when sel is a CellRange region.
func CellRangeOf(sel doc.Selection) (CellRange, bool) {
	if sel.Kind != doc.SelectRegion {
		return CellRange{}, false
	}
	cr, ok := sel.Region.(CellRange)
	return cr, ok
}

// Grid is a table grid read at one version.
type Grid struct {
	Table *doc.Node
	Rows  []*doc.Node
}

// GridOf reads the grid object id, false when id is no grid.
func GridOf(r doc.Reader, id doc.ID) (Grid, bool) {
	t, ok := r.Node(id)
	if !ok {
		return Grid{}, false
	}
	return GridNode(r.Schema(), t)
}

// GridNode reads n as a grid, attached to a page or not, as a slice holds it.
func GridNode(s *doc.Schema, n *doc.Node) (Grid, bool) {
	if !s.IsObject(n.Kind()) || n.NumSlots() == 0 || n.Slot(0).IsInline() || n.Slot(0).Len() == 0 {
		return Grid{}, false
	}
	rows := n.Slot(0).Children()
	for _, row := range rows {
		if row.NumSlots() == 0 || row.Slot(0).IsInline() || row.Slot(0).Len() != rows[0].Slot(0).Len() {
			return Grid{}, false
		}
	}
	return Grid{Table: n, Rows: rows}, true
}

// Size is how many rows and columns the grid has.
func (g Grid) Size() (rows, columns int) { return len(g.Rows), g.Rows[0].Slot(0).Len() }

// Cell is the cell at c.
func (g Grid) Cell(c CellCoord) *doc.Node { return g.Rows[c.Row].Slot(0).Child(c.Column) }

// Locate is the grid a cell stands in and where in it.
func Locate(r doc.Reader, cell doc.ID) (Grid, CellCoord, bool) {
	row, _, ok := r.Parent(cell)
	if !ok {
		return Grid{}, CellCoord{}, false
	}
	table, _, ok := r.Parent(row)
	if !ok {
		return Grid{}, CellCoord{}, false
	}
	g, ok := GridOf(r, table)
	if !ok {
		return Grid{}, CellCoord{}, false
	}
	for i, rn := range g.Rows {
		if rn.ID() == row {
			n, _ := r.Node(cell)
			j, _ := rn.Slot(0).IndexOf(n)
			return g, CellCoord{Row: i, Column: j}, true
		}
	}
	return Grid{}, CellCoord{}, false
}

// Cells are the cells a cell range covers, in reading order, clamped to
// its grid.
func Cells(r doc.Reader, cr CellRange) []*doc.Node {
	g, ok := GridOf(r, cr.Table)
	if !ok {
		return nil
	}
	rows, columns := g.Size()
	r0, r1 := min(cr.Anchor.Row, cr.Head.Row), max(cr.Anchor.Row, cr.Head.Row)
	c0, c1 := min(cr.Anchor.Column, cr.Head.Column), max(cr.Anchor.Column, cr.Head.Column)
	if cr.WholeColumns {
		r0, r1 = 0, rows-1
	}
	if cr.WholeRows {
		c0, c1 = 0, columns-1
	}
	var out []*doc.Node
	for i := max(r0, 0); i <= min(r1, rows-1); i++ {
		for j := max(c0, 0); j <= min(c1, columns-1); j++ {
			out = append(out, g.Cell(CellCoord{Row: i, Column: j}))
		}
	}
	return out
}

// blank is an empty copy of n: its kinds and attributes, without text.
func blank(n *doc.Node) *doc.Node {
	slots := make([]doc.Slot, n.NumSlots())
	for i, s := range n.Slots() {
		if s.IsInline() {
			slots[i] = doc.InlineSlot()
			continue
		}
		children := make([]*doc.Node, s.Len())
		for j, c := range s.Children() {
			children[j] = blank(c)
		}
		slots[i] = doc.BlockSlot(children...)
	}
	return doc.NewNode(n.Kind(), n.Attrs(), slots...)
}

func gridEdit(table doc.ID, edit func(tx *doc.Tx, g Grid) error) vocab.Edit {
	return func(tx *doc.Tx) error {
		g, ok := GridOf(tx, table)
		if !ok {
			return doc.ErrNoNode
		}
		return edit(tx, g)
	}
}

// InsertRows puts count empty rows before row at, at the row count after
// the last; each is a blank of the row it stands by.
func InsertRows(table doc.ID, at, count int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		if at < 0 || at > len(g.Rows) || count < 1 {
			return doc.ErrRange
		}
		like := g.Rows[min(at, len(g.Rows)-1)]
		rows := make([]*doc.Node, count)
		for i := range rows {
			rows[i] = blank(like)
		}
		return tx.Apply(doc.Insert{Parent: table, Slot: 0, Index: at, Nodes: rows})
	})
}

func insertGridColumns(table doc.ID, at, count int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		_, columns := g.Size()
		if at < 0 || at > columns || count < 1 {
			return doc.ErrRange
		}
		for _, row := range g.Rows {
			like := row.Slot(0).Child(min(at, columns-1))
			cells := make([]*doc.Node, count)
			for i := range cells {
				cells[i] = blank(like)
			}
			if err := tx.Apply(doc.Insert{Parent: row.ID(), Slot: 0, Index: at, Nodes: cells}); err != nil {
				return err
			}
		}
		return nil
	})
}

// RemoveRows takes rows from up to to away. A grid keeps a row: taking
// them all is the table's going, which is its owner's.
func RemoveRows(table doc.ID, from, to int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		if from < 0 || to > len(g.Rows) || from >= to || to-from == len(g.Rows) {
			return doc.ErrRange
		}
		ids := make([]doc.ID, 0, to-from)
		for _, row := range g.Rows[from:to] {
			ids = append(ids, row.ID())
		}
		return tx.Apply(doc.Remove{IDs: ids})
	})
}

func removeGridColumns(table doc.ID, from, to int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		_, columns := g.Size()
		if from < 0 || to > columns || from >= to || to-from == columns {
			return doc.ErrRange
		}
		var ids []doc.ID
		for _, row := range g.Rows {
			for _, c := range row.Slot(0).Children()[from:to] {
				ids = append(ids, c.ID())
			}
		}
		return tx.Apply(doc.Remove{IDs: ids})
	})
}

// MoveRow moves row from to stand at to, the rows between making room.
func MoveRow(table doc.ID, from, to int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		if from < 0 || from >= len(g.Rows) || to < 0 || to >= len(g.Rows) {
			return doc.ErrRange
		}
		if from == to {
			return nil
		}
		return tx.Apply(doc.Move{ID: g.Rows[from].ID(), Parent: table, Slot: 0, Index: gapFor(from, to)})
	})
}

func moveGridColumn(table doc.ID, from, to int) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		_, columns := g.Size()
		if from < 0 || from >= columns || to < 0 || to >= columns {
			return doc.ErrRange
		}
		if from == to {
			return nil
		}
		for _, row := range g.Rows {
			if err := tx.Apply(doc.Move{ID: row.Slot(0).Child(from).ID(), Parent: row.ID(), Slot: 0, Index: gapFor(from, to)}); err != nil {
				return err
			}
		}
		return nil
	})
}

func gapFor(from, to int) int {
	if to > from {
		return to + 1
	}
	return to
}

// FillCells writes the text of src's cells into table's cells from at on,
// row by row, each cell's text replacing what the cell held. The table
// must already reach as far as src does.
func FillCells(table doc.ID, at CellCoord, src Grid) vocab.Edit {
	return gridEdit(table, func(tx *doc.Tx, g Grid) error {
		rows, cols := g.Size()
		srows, scols := src.Size()
		if at.Row < 0 || at.Column < 0 || at.Row+srows > rows || at.Column+scols > cols {
			return doc.ErrRange
		}
		for i := range srows {
			for j := range scols {
				from := src.Cell(CellCoord{Row: i, Column: j})
				to := g.Cell(CellCoord{Row: at.Row + i, Column: at.Column + j})
				fref, ok1 := vocab.FirstTextSlot(from)
				tref, ok2 := vocab.FirstTextSlot(to)
				if !ok1 || !ok2 {
					continue
				}
				in := from.Slot(fref.Slot)
				items := vocab.FreshItems(in.Content().Slice(0, in.Len()))
				if err := tx.Apply(doc.EditText{At: tref, From: 0, To: to.Slot(tref.Slot).Len(), Items: items}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
