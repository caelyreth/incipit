package profile

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Container is a flat, comparable value describing a unit's enclosing
// product containers (quotes, comments, lists, item marker, indentation).
type Container struct {
	Quotes        int
	Comments      int
	CommentAuthor string
	CommentFlavor string
	Depth         int
	Indent        int
	HasMarker     bool
	Marker        ItemMarker
}

// ItemMarker is a list item's marker: the item id and its comparable Marker.
type ItemMarker struct {
	Item doc.ID
	Data Marker
}

// Marker is the semantic metadata of a block's structure before its text: a
// heading's level, an item's list style, ordinal and task state, or a code
// block's info string. Concrete spelling belongs to internal/editor/syntax.
type Marker struct {
	Kind    doc.Kind
	Level   int
	Style   ListStyle
	Ordinal int
	Task    Task
	// Info is a code block's info string, its language first.
	Info string
}

// Hash128 returns a zero-allocation 128-bit digest of m for policy.Store cache keying.
func (m Marker) Hash128() (uint64, uint64) {
	const (
		o1 uint64 = 14695981039346656037
		p1 uint64 = 1099511628211
		o2 uint64 = 0x9e3779b97f4a7c15
		p2 uint64 = 0xbf58476d1ce4e5b9
	)
	lo, hi := o1, o2
	mix := func(v uint64) {
		lo = (lo ^ v) * p1
		hi = (hi ^ (v + 0x9e3779b97f4a7c15)) * p2
	}
	mix(uint64(m.Kind))
	mix(uint64(m.Level))
	mix(uint64(m.Style))
	mix(uint64(m.Ordinal))
	mix(uint64(m.Task))
	mix(uint64(len(m.Info)))
	for i := 0; i < len(m.Info); i++ {
		c := uint64(m.Info[i])
		lo = (lo ^ c) * p1
		hi = (hi ^ (c + uint64(i)*31)) * p2
	}
	return lo, hi
}

// MarkerOf returns the semantic Marker of block n when its structure has one.
func MarkerOf(r doc.Reader, n *doc.Node) (Marker, bool) {
	switch n.Kind() {
	case Heading:
		return Marker{Kind: Heading, Level: HeadingLevel(n)}, true
	case Code:
		return Marker{Kind: Code, Info: CodeInfo(n)}, true
	case Item:
		m := Marker{Kind: Item, Task: TaskOf(n)}
		list, slot, index, ok := vocab.Index(r, n.ID())
		if !ok {
			return Marker{}, false
		}
		ln, _ := r.Node(list)
		if ln.Slot(slot).IsInline() {
			return Marker{}, false
		}
		m.Style, m.Ordinal = ListStyleOf(ln), ListStart(ln)+index
		return m, true
	}
	return Marker{}, false
}

// ContainerOf extracts the profile's Container from an opaque vocab.Container.
func ContainerOf(c vocab.Container) Container {
	v, _ := c.(Container)
	return v
}

// Contain: quotes and lists open their slots to the units inside; an item
// is a unit carrying its marker and opens its body.
var zeroContainer vocab.Container = Container{}

func (p product) Contain(r doc.Reader, n *doc.Node, outer vocab.Container) vocab.Contained {
	out := ContainerOf(outer)
	switch n.Kind() {
	case Quote:
		inner := out
		inner.Quotes++
		inner.HasMarker = false
		inner.Marker = ItemMarker{}
		return vocab.Contained{Open: true, Inner: inner}
	case Comment:
		inner := out
		inner.Comments++
		if v, ok := n.Attrs().Get(FieldAuthor); ok && v.Text() != "" {
			inner.CommentAuthor = v.Text()
		}
		if v, ok := n.Attrs().Get(FieldFlavor); ok && v.Text() != "" {
			inner.CommentFlavor = v.Text()
		}
		inner.HasMarker = false
		inner.Marker = ItemMarker{}
		return vocab.Contained{Open: true, Inner: inner}
	case List:
		inner := out
		inner.Depth++
		inner.Indent++
		inner.HasMarker = false
		inner.Marker = ItemMarker{}
		return vocab.Contained{Open: true, Inner: inner}
	case Item:
		own := out
		mk, _ := MarkerOf(r, n)
		own.HasMarker = true
		own.Marker = ItemMarker{Item: n.ID(), Data: mk}
		return vocab.Contained{Unit: true, Own: own, Open: true, Inner: out}
	}
	if spec, ok := p.schema.Kind(n.Kind()); ok && !spec.Object && len(spec.Slots) > 0 && spec.Slots[0].Blocks {
		inner := out
		inner.HasMarker = false
		inner.Marker = ItemMarker{}
		return vocab.Contained{Open: true, Inner: inner}
	}
	if out == (Container{}) {
		return vocab.Contained{Unit: true, Own: zeroContainer}
	}
	return vocab.Contained{Unit: true, Own: out}
}

// Style is a kind's group and accessible role; text in a quote reads as
// quoted.
func (product) Style(r doc.Reader, n *doc.Node, ctx vocab.Container) vocab.Style {
	s := vocab.Style{Group: vocab.GroupText, Role: "paragraph"}
	switch n.Kind() {
	case Heading:
		s.Level = HeadingLevel(n)
		s.Group, s.Role = GroupHeadings[s.Level], "heading"
	case Item:
		s.Role = "listitem"
	case Code:
		s.Group, s.Role = GroupCode, "code"
	case OpaqueBlock:
		s.Group, s.Role = GroupCode, "region"
	case Meta:
		s.Group, s.Role = GroupCode, "region"
	case OpaqueInline:
		s.Group, s.Role = GroupCode, "code"
	case ExtInline:
		s.Group, s.Role = vocab.GroupText, "group"
	case Comment:
		s.Group, s.Role = GroupComment, "note"
	case Math:
		s.Group, s.Role = GroupFormulaSource, "math"
	case Formula:
		s.Group, s.Role = GroupFormulaSource, "math"
	case Divider:
		s.Role = "separator"
	case Figure:
		s.Group, s.Role = GroupCaption, "figure"
	case Table:
		s.Group, s.Role = GroupTable, "table"
	case Cell:
		s.Group, s.Role = GroupCell, "cell"
		// A header row's cells head their columns.
		if g, at, ok := Locate(r, n.ID()); ok && at.Row == 0 && TableShapeOf(g.Table).Header {
			s.Group, s.Role = GroupCellHeader, "columnheader"
		}
	}
	c := ContainerOf(ctx)
	if c.Comments > 0 {
		if s.Group == vocab.GroupText {
			s.Group = GroupComment
		}
		if s.Role == "paragraph" {
			s.Role = "note"
		}
	} else if c.Quotes > 0 && s.Group == vocab.GroupText {
		s.Group = GroupQuote
	}
	return s
}

func (product) MarkGroup(k doc.MarkKind) vocab.Group { return MarkGroup(k) }
