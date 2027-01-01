package profile

import (
	"slices"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Profile is the default product profile with all built-in capabilities enabled.
var Profile vocab.Profile = ProfileFor(vocab.CapsAll)

// ProfileFor returns a vocab.Profile compiled for caps and optional extension
// KindBundles.
func ProfileFor(caps vocab.CapabilitySet, bundles ...KindBundle) vocab.Profile {
	return product{
		caps:    caps,
		schema:  SchemaFor(caps, bundles...),
		bundles: activeBundles(caps, bundles),
	}
}

type product struct {
	caps    vocab.CapabilitySet
	schema  *doc.Schema
	bundles []KindBundle
}

func (p product) Schema() *doc.Schema { return p.schema }

func (p product) Roles(k doc.Kind) []vocab.RoleID {
	roles := kindRoles(k)
	for _, b := range p.bundles {
		if b.Roles != nil {
			roles = append(roles, b.Roles.Roles(k)...)
		}
	}
	if spec, ok := p.schema.Kind(k); ok && spec.Object && len(spec.Slots) > 0 && k != OpaqueInline {
		if !slices.Contains(roles, vocab.RoleLeavable.ID) {
			roles = append([]vocab.RoleID{vocab.RoleLeavable.ID}, roles...)
		}
	}
	return roles
}

func (p product) Role(r doc.Reader, n *doc.Node, role vocab.RoleID) (any, bool) {
	if v, ok := nodeRole(r, n, role, p.Roles); ok {
		return v, true
	}
	for _, b := range p.bundles {
		if b.Roles != nil {
			if v, ok := b.Roles.Role(r, n, role); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func (product) Dissolve(tx *doc.Tx, id doc.ID) (doc.ID, bool, error) {
	n, ok := tx.Node(id)
	if !ok {
		return 0, false, doc.ErrNoNode
	}
	s := tx.Schema()
	switch k := n.Kind(); {
	case k == Item:
		para, err := unlist(tx, id)
		return para, err == nil, err
	case k == Paragraph || !s.IsTextBlock(k) || s.IsObject(k) || !vocab.Accepts(tx, id, Paragraph):
		return 0, false, nil
	}
	if err := vocab.Retype(id, Paragraph, doc.Attrs{})(tx); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

func (p product) PlainText(n *doc.Node) (string, bool) {
	g, ok := GridNode(p.schema, n)
	if !ok {
		return "", false
	}
	var b strings.Builder
	for i, row := range g.Rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		for j, cell := range row.Slot(0).Children() {
			if j > 0 {
				b.WriteByte('\t')
			}
			b.WriteString(strings.Join(strings.Fields(vocab.PlainText(p, vocab.Slice{Nodes: []*doc.Node{cell}})), " "))
		}
	}
	return b.String(), true
}

// Context is a block's marker, for its first slot: what its structure
// spells before its text.
func (product) Context(r doc.Reader, ref doc.SlotRef) any {
	if ref.Slot != 0 {
		return nil
	}
	n, ok := r.Node(ref.Node)
	if !ok {
		return nil
	}
	if m, ok := MarkerOf(r, n); ok {
		return m
	}
	return nil
}

// NodeRoles lists the roles a built-in node kind provides. Every object with a
// slot of its own (except OpaqueInline, which is an atomic inline token) is
// Leavable: its text, however deep, is left beside it and returned to at its
// end, whatever the object.
func NodeRoles(k doc.Kind) []vocab.RoleID {
	roles := kindRoles(k)
	if spec, ok := Schema().Kind(k); ok && spec.Object && len(spec.Slots) > 0 && k != OpaqueInline {
		roles = append([]vocab.RoleID{vocab.RoleLeavable.ID}, roles...)
	}
	return roles
}

func kindRoles(k doc.Kind) []vocab.RoleID {
	switch k {
	case Heading:
		return []vocab.RoleID{vocab.RoleLeveled.ID}
	case Item:
		return []vocab.RoleID{vocab.RoleLeveled.ID}
	case Formula:
		return []vocab.RoleID{vocab.RoleCloser.ID, vocab.RoleStructure.ID}
	case Code:
		return []vocab.RoleID{vocab.RoleLeveled.ID, vocab.RoleStructure.ID}
	case Table:
		return []vocab.RoleID{vocab.RoleStructure.ID, vocab.RoleSpanned.ID}
	case Math, Figure, Divider, OpaqueBlock, Meta, OpaqueInline, ExtInline, Comment:
		return []vocab.RoleID{vocab.RoleStructure.ID}
	}
	return nil
}

// NodeRole returns n's implementation of role for built-in kinds.
func NodeRole(r doc.Reader, n *doc.Node, role vocab.RoleID) (any, bool) {
	return nodeRole(r, n, role, NodeRoles)
}

func nodeRole(r doc.Reader, n *doc.Node, role vocab.RoleID, rolesOf func(doc.Kind) []vocab.RoleID) (any, bool) {
	switch role {
	case vocab.RoleLeveled.ID:
		switch n.Kind() {
		case Heading:
			return headingLevel{id: n.ID(), level: HeadingLevel(n)}, true
		case Item:
			return itemLevel(n.ID()), true
		case Code:
			return plainLevel(n.ID()), true
		}
	case vocab.RoleCloser.ID:
		if n.Kind() == Formula {
			return spelled(FormulaSpelling), true
		}
	case vocab.RoleLeavable.ID:
		if r.Schema().IsObject(n.Kind()) && n.Kind() != OpaqueInline {
			after, ok1 := vocab.Beside(r, n.ID(), vocab.Forward)
			last, ok2 := vocab.LastTextSlot(n)
			if !ok1 || !ok2 {
				return nil, false
			}
			ln, _ := r.Node(last.Node)
			return leavable{
				exit:  doc.CaretAt(after),
				entry: doc.CaretAt(doc.At(last, ln.Slot(last.Slot).Len())),
			}, true
		}
	case vocab.RoleSpanned.ID:
		if n.Kind() == Table {
			return tableGrid{r: r, table: n.ID()}, true
		}
	case vocab.RoleStructure.ID:
		for _, provided := range rolesOf(n.Kind()) {
			if provided == vocab.RoleStructure.ID {
				edge, ok := vocab.NodeEdge(r, n.ID())
				return structure{id: n.ID(), edge: edge}, ok
			}
		}
	}
	return nil, false
}

type headingLevel struct {
	id    doc.ID
	level int
}

// Step moves a heading one level, as one more "#" (Forward) or one fewer
// (Backward); below level 1 it becomes a paragraph, and 6 is the deepest.
func (h headingLevel) Step(dir vocab.Direction) vocab.Edit {
	next := h.level + int(dir)
	switch {
	case next < 1:
		return vocab.Ops(doc.SetNode{ID: h.id, Kind: Paragraph})
	case next > 6:
		next = 6
	}
	return vocab.Ops(doc.SetNode{ID: h.id, Kind: Heading, Attrs: doc.MakeAttrs(doc.Field{Num: FieldLevel, Value: doc.Int(int64(next))})})
}

// itemLevel is an item's nesting depth.
type itemLevel doc.ID

// Step nests the item one level deeper, into the item before it
// (Forward), or one level out (Backward): out of a nested list to follow
// the item holding it, and out of a top-level list as a paragraph.
func (i itemLevel) Step(dir vocab.Direction) vocab.Edit {
	id := doc.ID(i)
	if dir > 0 {
		return func(tx *doc.Tx) error {
			if _, _, index, ok := vocab.Index(tx, id); !ok || index == 0 {
				return nil
			}
			return Sink(id)(tx)
		}
	}
	return Outdent(id)
}

// spelled is a scope its spelling closes, as "$" closes a formula.
type spelled Spelling

func (s spelled) Closes(text string) bool { return text == string(s) }

// plainLevel is a block one level above a paragraph: stepping it down
// makes it one, keeping its text; nothing is above it.
type plainLevel doc.ID

func (p plainLevel) Step(dir vocab.Direction) vocab.Edit {
	if dir > 0 {
		return vocab.Sequence()
	}
	return vocab.Retype(doc.ID(p), Paragraph, doc.Attrs{})
}

// tableGrid is a table's shape: a range between two of its cells selects the
// rectangle of cells between them.
type tableGrid struct {
	r     doc.Reader
	table doc.ID
}

func (g tableGrid) Span(anchor, head doc.Caret) (doc.Selection, bool) {
	a, ok1 := g.cellOf(anchor.Pos)
	h, ok2 := g.cellOf(head.Pos)
	if !ok1 || !ok2 {
		return doc.Selection{}, false
	}
	return CellSelection(CellRange{Table: g.table, Anchor: a, Head: h}), true
}

// cellOf is where in the table the cell holding p stands.
func (g tableGrid) cellOf(p doc.Pos) (CellCoord, bool) {
	for _, id := range append([]doc.ID{p.Node}, doc.Ancestors(g.r, p.Node)...) {
		if t, at, ok := Locate(g.r, id); ok && t.Table.ID() == g.table {
			return at, true
		}
	}
	return CellCoord{}, false
}

type leavable struct{ exit, entry doc.Caret }

func (l leavable) Exit() doc.Caret  { return l.exit }
func (l leavable) Entry() doc.Caret { return l.entry }

// structure is a node as a whole: its place, removed with all it holds.
type structure struct {
	id   doc.ID
	edge vocab.Edge
}

func (s structure) Extent() []vocab.Edge { return []vocab.Edge{s.edge} }
func (s structure) Remove() vocab.Edit   { return vocab.RemoveNode(s.id) }
