package doc

import (
	"fmt"
	"strings"
)

type markCacheEntry struct {
	ms   *MarkSet
	kind Kind
	slot uint16
}

type markCache [64]markCacheEntry

func nodeInvalid(spec *KindSpec, n *Node, format string, args ...any) error {
	return fmt.Errorf("%w: %s %s: %s", ErrInvalid, spec.Name, n.id, fmt.Sprintf(format, args...))
}

// validateNode checks one node's local validity and canonical form: its
// slots against its kind, the kinds and marks they hold, its attributes,
// and whatever its kind adds.
func validateNode(schema *Schema, marks *Interner, n *Node) error {
	return validateNodeWithCache(schema, marks, n, nil)
}

func validateNodeWithCache(schema *Schema, marks *Interner, n *Node, mcache *markCache) error {
	spec, ok := schema.Kind(n.kind)
	if !ok {
		return fmt.Errorf("%w: %s has an undeclared kind %d", ErrInvalid, n.id, n.kind)
	}
	if len(n.slots) != len(spec.Slots) {
		return nodeInvalid(spec, n, "has %d slots, its kind declares %d", len(n.slots), len(spec.Slots))
	}
	if err := validAttrs(spec.Name, spec.Fields, n.attrs); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	for i, slot := range spec.Slots {
		s := n.slots[i]
		if s.inline == slot.Blocks {
			return nodeInvalid(spec, n, "slot %s has the wrong type", slot.Name)
		}
		if slot.Blocks {
			var err error
			s.each(func(_ int, child *Node) bool {
				cspec, ok := schema.Kind(child.kind)
				if !ok || cspec.Placement != PlaceBlock || slot.Accepts == nil || !slot.Accepts(child.kind) {
					err = nodeInvalid(spec, n, "slot %s does not accept a %s", slot.Name, schema.KindName(child.kind))
				}
				return err == nil
			})
			if err != nil {
				return err
			}
			continue
		}
		if err := validInline(schema, marks, spec, n, i, slot, s.Content(), mcache, nil); err != nil {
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

func validInline(schema *Schema, marks *Interner, spec *KindSpec, n *Node, slotIdx int, slot SlotSpec, in *Inline, mcache *markCache, sb *snapshotBuilder) error {
	if in.size == 0 && len(in.runs) == 0 {
		return nil
	}
	if in.size > 0 && len(in.runs) == 0 {
		return nodeInvalid(spec, n, "slot %s: content without runs", slot.Name)
	}
	if strings.IndexByte(in.text, '\r') >= 0 {
		return nodeInvalid(spec, n, "slot %s: a line break that is not LF", slot.Name)
	}
	if !slot.Lines && strings.IndexByte(in.text, '\n') >= 0 {
		return nodeInvalid(spec, n, "slot %s: a line break where lines are not kept", slot.Name)
	}
	var empty *MarkSet
	if marks != nil {
		empty = marks.Empty()
	}
	for i, r := range in.runs {
		if r.node != nil {
			if slot.Literal {
				return nodeInvalid(spec, n, "slot %s: an inline node in a literal slot", slot.Name)
			}
			cspec, ok := schema.Kind(r.node.kind)
			if !ok || cspec.Placement != PlaceInline || slot.Accepts == nil || !slot.Accepts(r.node.kind) {
				return nodeInvalid(spec, n, "slot %s: an inline %s it does not accept", slot.Name, schema.KindName(r.node.kind))
			}
			if sb != nil {
				if err := sb.visit(r.node, n.id, slotIdx, false); err != nil {
					return err
				}
			}
			continue
		}
		if r.n == 0 {
			return nodeInvalid(spec, n, "slot %s: an empty text run", slot.Name)
		}
		if empty != nil && r.marks == empty {
			if i > 0 && in.runs[i-1].node == nil && in.runs[i-1].marks == r.marks {
				return nodeInvalid(spec, n, "slot %s: adjacent runs with the same marks", slot.Name)
			}
			continue
		}
		if !marks.Owns(r.marks) {
			return nodeInvalid(spec, n, "slot %s: a mark set from another page", slot.Name)
		}
		if i > 0 && in.runs[i-1].node == nil && in.runs[i-1].marks == r.marks {
			return nodeInvalid(spec, n, "slot %s: adjacent runs with the same marks", slot.Name)
		}
		var cacheIdx uint32
		if mcache != nil {
			cacheIdx = (r.marks.id*2654435761 ^ uint32(n.kind)<<3 ^ uint32(slotIdx)) & 63
			ce := mcache[cacheIdx]
			if ce.ms == r.marks && ce.kind == n.kind && ce.slot == uint16(slotIdx) {
				continue
			}
		}
		if slot.Literal && !r.marks.Empty() {
			return nodeInvalid(spec, n, "slot %s: marks in a literal slot", slot.Name)
		}
		for _, m := range r.marks.Marks() {
			mspec, ok := schema.Mark(m.Kind)
			if !ok || slot.Marks == nil || !slot.Marks(m.Kind) {
				return nodeInvalid(spec, n, "slot %s: a mark %d it does not accept", slot.Name, m.Kind)
			}
			if err := validAttrs(mspec.Name, mspec.Fields, m.Attrs); err != nil {
				return nodeInvalid(spec, n, "slot %s: %v", slot.Name, err)
			}
			if mspec.Excludes != nil {
				for _, other := range r.marks.Marks() {
					if other.Kind != m.Kind && mspec.Excludes(other.Kind) {
						return nodeInvalid(spec, n, "slot %s: mark %s excludes mark %d", slot.Name, mspec.Name, other.Kind)
					}
				}
			}
		}
		if mcache != nil {
			mcache[cacheIdx] = markCacheEntry{ms: r.marks, kind: n.kind, slot: uint16(slotIdx)}
		}
	}
	return nil
}

// Validate checks every node of the snapshot; Commit checks only the nodes
// it touched. Tests call this after transactions.
func (s *Snapshot) Validate() error {
	var mcache markCache
	var walk func(n *Node) error
	walk = func(n *Node) error {
		if err := validateNodeWithCache(s.schema, s.marks, n, &mcache); err != nil {
			return err
		}
		for _, sl := range n.slots {
			if sl.inline {
				for _, r := range sl.Content().runs {
					if r.node != nil {
						if err := walk(r.node); err != nil {
							return err
						}
					}
				}
				continue
			}
			var err error
			sl.each(func(_ int, c *Node) bool {
				err = walk(c)
				return err == nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	return walk(s.root)
}
