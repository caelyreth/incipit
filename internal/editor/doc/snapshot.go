package doc

import (
	"errors"
	"fmt"
)

// Reader reads a document: a published snapshot, or a transaction's
// current state.
type Reader interface {
	Schema() *Schema
	Marks() *Interner
	Root() *Node
	// Node returns the current version of the node id.
	Node(id ID) (*Node, bool)
	// Parent returns where id stands: its parent and the parent's slot.
	// The root has no parent.
	Parent(id ID) (parent ID, slot int, ok bool)
	// Shape names the page's block structure: two readers of one shape
	// hold the same blocks in the same block slots, in the same order,
	// with the same kinds and attributes. Text, marks and inline content
	// leave it as it is; a change to the structure may give a new one.
	Shape() *Shape
}

// Shape is a block structure: its pointer is its version, as a node's
// is, for the structure has no node of its own.
type Shape struct {
	// A zero-size value may share its address with every other.
	_ byte
}

func newShape() *Shape { return new(Shape) }

// Snapshot is a published, immutable document: a root pointer, the id
// index and the page's mark-set intern table. Taking one costs nothing.
type Snapshot struct {
	schema *Schema
	marks  *Interner
	root   *Node
	index  *trie[entry]
	// seed drives node id generation, so a replay allocates the same ids.
	seed uint64
	// shape is the block structure's (Reader.Shape).
	shape *Shape
	// prov and file carry detached Model C+ file provenance (nil when unused).
	prov *trie[Provenance]
	file *SourceFile
	// intact is true when the snapshot is unmodified since file was attached.
	intact bool
}

var _ Reader = (*Snapshot)(nil)

// ErrInvalid wraps every validity failure.
var ErrInvalid = errors.New("doc: invalid document")

// NewSnapshot checks a whole tree and indexes it. Every node must carry an
// id, and block children their order keys in order.
func NewSnapshot(schema *Schema, marks *Interner, root *Node, seed uint64) (*Snapshot, error) {
	return buildSnapshot(schema, marks, root, seed, 0, nil, nil, nil)
}

type snapshotBuilder struct {
	schema  *Schema
	marks   *Interner
	entries []trieKV[entry]
	mcache  markCache
}

func (sb *snapshotBuilder) visit(n *Node, parent ID, slot int, isRoot bool) error {
	if n.buildOwner != 0 {
		n.buildOwner = 0
	}
	if n.id == 0 {
		return fmt.Errorf("%w: a %s has no id", ErrInvalid, sb.schema.KindName(n.kind))
	}
	spec, ok := sb.schema.Kind(n.kind)
	if !ok {
		return fmt.Errorf("%w: %s has an undeclared kind %d", ErrInvalid, n.id, n.kind)
	}
	if len(n.slots) != len(spec.Slots) {
		return nodeInvalid(spec, n, "has %d slots, its kind declares %d", len(n.slots), len(spec.Slots))
	}
	if err := validAttrs(spec.Name, spec.Fields, n.attrs); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	sb.entries = append(sb.entries, trieKV[entry]{
		key:   n.id,
		value: entry{node: n, parent: parent, slot: slot, root: isRoot},
	})
	for i, slotSpec := range spec.Slots {
		s := n.slots[i]
		if s.inline == slotSpec.Blocks {
			return nodeInvalid(spec, n, "slot %s has the wrong type", slotSpec.Name)
		}
		if slotSpec.Blocks {
			prev := ""
			if s.big == nil {
				for j, child := range s.children {
					cspec, ok := sb.schema.Kind(child.kind)
					if !ok || cspec.Placement != PlaceBlock || slotSpec.Accepts == nil || !slotSpec.Accepts(child.kind) {
						return nodeInvalid(spec, n, "slot %s does not accept a %s", slotSpec.Name, sb.schema.KindName(child.kind))
					}
					if child.ord == "" || (j > 0 && prev >= child.ord) {
						return fmt.Errorf("%w: the children of %s are out of order", ErrInvalid, n.id)
					}
					prev = child.ord
					if err := sb.visit(child, n.id, i, false); err != nil {
						return err
					}
				}
				continue
			}
			j := 0
			for _, ch := range s.big.chunks {
				for _, child := range ch.nodes {
					cspec, ok := sb.schema.Kind(child.kind)
					if !ok || cspec.Placement != PlaceBlock || slotSpec.Accepts == nil || !slotSpec.Accepts(child.kind) {
						return nodeInvalid(spec, n, "slot %s does not accept a %s", slotSpec.Name, sb.schema.KindName(child.kind))
					}
					if child.ord == "" || (j > 0 && prev >= child.ord) {
						return fmt.Errorf("%w: the children of %s are out of order", ErrInvalid, n.id)
					}
					prev = child.ord
					if err := sb.visit(child, n.id, i, false); err != nil {
						return err
					}
					j++
				}
			}
			continue
		}
		if err := validInline(sb.schema, sb.marks, spec, n, i, slotSpec, s.Content(), &sb.mcache, sb); err != nil {
			return err
		}
	}
	if spec.Check != nil {
		if err := spec.Check(n); err != nil {
			return nodeInvalid(spec, n, "%v", err)
		}
	}
	return nil
}

// buildSnapshot validates and indexes root in a single fused tree walk and
// publishes a Snapshot using slab-backed HAMT tries.
func buildSnapshot(schema *Schema, marks *Interner, root *Node, seed uint64, hint int, sf *SourceFile, recorded, extra []ProvEntry) (*Snapshot, error) {
	if root == nil || root.kind != schema.Root() {
		return nil, fmt.Errorf("%w: the root is not a %s", ErrInvalid, schema.KindName(schema.Root()))
	}
	if hint <= 0 && len(root.slots) > 0 && !root.slots[0].inline {
		hint = root.slots[0].Len() + 1
	}
	sb := snapshotBuilder{
		schema:  schema,
		marks:   marks,
		entries: make([]trieKV[entry], 0, max(hint, 16)),
	}
	if err := sb.visit(root, 0, 0, true); err != nil {
		return nil, err
	}
	index, dupID, hasDup := buildTrie(sb.entries, true)
	if hasDup {
		return nil, fmt.Errorf("%w: id %s is used twice", ErrInvalid, dupID)
	}
	var pt *trie[Provenance]
	if len(recorded)+len(extra) > 0 {
		pt = buildProvTrie(recorded, extra)
	}
	return &Snapshot{
		schema: schema,
		marks:  marks,
		root:   root,
		index:  index,
		seed:   seed,
		shape:  newShape(),
		prov:   pt,
		file:   sf,
		intact: sf != nil,
	}, nil
}

func (s *Snapshot) Schema() *Schema  { return s.schema }
func (s *Snapshot) Marks() *Interner { return s.marks }
func (s *Snapshot) Root() *Node      { return s.root }
func (s *Snapshot) Shape() *Shape    { return s.shape }

// Len is the number of nodes, block and inline.
func (s *Snapshot) Len() int { return s.index.Len() }

func (s *Snapshot) Node(id ID) (*Node, bool) {
	e, ok := s.index.get(id)
	return e.node, ok
}

func (s *Snapshot) Parent(id ID) (ID, int, bool) {
	e, ok := s.index.get(id)
	if !ok || e.root {
		return 0, 0, false
	}
	return e.parent, e.slot, true
}

// Seed is the state of the id stream, which storage keeps with the page.
func (s *Snapshot) Seed() uint64 { return s.seed }

// Ancestors returns id's ancestors, nearest first, ending at the root.
func Ancestors(r Reader, id ID) []ID {
	var out []ID
	for {
		parent, _, ok := r.Parent(id)
		if !ok {
			return out
		}
		out = append(out, parent)
		id = parent
	}
}

// Contains reports whether id is outer or below it.
func Contains(r Reader, outer, id ID) bool {
	for {
		if id == outer {
			return true
		}
		parent, _, ok := r.Parent(id)
		if !ok {
			return false
		}
		id = parent
	}
}
