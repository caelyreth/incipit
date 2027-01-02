package profile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
)

// TaskAnchor returns the canonical task identifier for n: "#<FieldAnchor>"
// when n carries a non-empty FieldAnchor, or its dotted structural path
// otherwise.
func TaskAnchor(n *doc.Node, path []int) string {
	if n != nil {
		if v, ok := n.Attrs().Get(FieldAnchor); ok && v.Text() != "" {
			return "#" + v.Text()
		}
	}
	if len(path) == 0 {
		return ""
	}
	var b strings.Builder
	for i, idx := range path {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.Itoa(idx))
	}
	return b.String()
}

// StructuralAddress encodes node id in r as a root-relative structural path
// [0, slot, idx, ...] plus its optional stable FieldAnchor, independent of
// session doc.IDs.
func StructuralAddress(r doc.Reader, id doc.ID) (path []int, anchor string, ok bool) {
	if r == nil || r.Root() == nil {
		return nil, "", false
	}
	node, exists := r.Node(id)
	if !exists {
		return nil, "", false
	}
	if v, has := node.Attrs().Get(FieldAnchor); has {
		anchor = v.Text()
	}
	var rev []int
	cur := id
	rootID := r.Root().ID()
	for cur != rootID {
		parentID, slotIdx, hasParent := r.Parent(cur)
		if !hasParent {
			return nil, "", false
		}
		parent, hasNode := r.Node(parentID)
		if !hasNode || slotIdx < 0 || slotIdx >= parent.NumSlots() {
			return nil, "", false
		}
		sl := parent.Slot(slotIdx)
		childIdx := -1
		if sl.IsInline() {
			if off, found := sl.Content().NodeOffset(cur); found {
				childIdx = off
			}
		} else if child, found := r.Node(cur); found {
			if idx, ok := sl.IndexOf(child); ok {
				childIdx = idx
			}
		}
		if childIdx < 0 {
			return nil, "", false
		}
		rev = append(rev, childIdx, slotIdx)
		cur = parentID
	}
	rev = append(rev, 0)
	slices.Reverse(rev)
	return rev, anchor, true
}

// ResolveNode locates a node under root by stable FieldAnchor first, falling
// back to its root-relative structural path [0, slot, idx, ...].
func ResolveNode(root *doc.Node, path []int, anchor string) (*doc.Node, bool) {
	if root == nil {
		return nil, false
	}
	if anchor != "" {
		if n, ok := FindByAnchor(root, anchor); ok {
			return n, true
		}
	}
	if len(path) == 0 || path[0] != 0 || (len(path)-1)%2 != 0 {
		return nil, false
	}
	cur := root
	for i := 1; i+1 < len(path); i += 2 {
		slotIdx, childIdx := path[i], path[i+1]
		if slotIdx < 0 || slotIdx >= cur.NumSlots() {
			return nil, false
		}
		sl := cur.Slot(slotIdx)
		if sl.IsInline() {
			it, _, ok := sl.Content().ItemAt(childIdx)
			if !ok || it.Node == nil {
				return nil, false
			}
			cur = it.Node
		} else {
			if childIdx < 0 || childIdx >= sl.Len() {
				return nil, false
			}
			cur = sl.Child(childIdx)
		}
	}
	return cur, true
}

// FindByAnchor searches root and its descendants (both inline and block) for
// the first node carrying FieldAnchor == anchor.
func FindByAnchor(root *doc.Node, anchor string) (*doc.Node, bool) {
	if root == nil || anchor == "" {
		return nil, false
	}
	if v, ok := root.Attrs().Get(FieldAnchor); ok && v.Text() == anchor {
		return root, true
	}
	for _, sl := range root.Slots() {
		if sl.IsInline() {
			var found *doc.Node
			sl.Content().Nodes(func(_ int, child *doc.Node) bool {
				if hit, ok := FindByAnchor(child, anchor); ok {
					found = hit
					return false
				}
				return true
			})
			if found != nil {
				return found, true
			}
			continue
		}
		var found *doc.Node
		sl.EachChunk(func(_ any, _ int, nodes []*doc.Node) bool {
			for _, child := range nodes {
				if hit, ok := FindByAnchor(child, anchor); ok {
					found = hit
					return false
				}
			}
			return true
		})
		if found != nil {
			return found, true
		}
	}
	return nil, false
}
