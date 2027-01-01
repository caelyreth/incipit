package window

import (
	"slices"
	"time"

	"github.com/caelyreth/incipit/internal/app/workspace"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/page"
)

// captureViews records every open column's selection and scroll in the
// workspace, so a switch, a quit, or a column behind another never loses
// where its caret was.
func (a *AppState) captureViews() {
	if a == nil || a.Workspace == nil {
		return
	}
	for _, session := range a.sessions {
		for col, el := range session.columns {
			if view, ok := savedView(el.Editor.Engine.Snapshot(), el.Editor.Selection()); ok {
				a.Workspace.SetView(col, view)
			}
			a.Workspace.SetScroll(col, workspace.ScrollPosition{Y: el.ScrollY()})
		}
	}
}

// restoreView puts a column's caret and selection back as its editor
// opens, resolving structural anchors against fresh session doc.IDs.
func restoreView(view workspace.ViewState, el *page.Element) {
	if !view.Valid() {
		return
	}
	snap := el.Editor.Engine.Snapshot()
	at := time.Now()
	switch view.Kind {
	case workspace.SelectNode:
		node, ok := resolveNode(snap, view.NodePath, view.NodeAnchor)
		if !ok {
			return
		}
		el.Editor.Do(vocab.Place{Node: node.ID()}, at)
	case workspace.SelectText:
		anchor, ok1 := restoreCaret(snap, view.Anchor)
		head, ok2 := restoreCaret(snap, view.Head)
		if !ok1 || !ok2 {
			return
		}
		if !el.Editor.Do(vocab.Place{Stop: anchor}, at) {
			return
		}
		if anchor != head {
			el.Editor.Do(vocab.Place{Stop: head, Extend: true}, at)
		}
	}
}

func savedView(snap *doc.Snapshot, selection doc.Selection) (workspace.ViewState, bool) {
	if snap == nil {
		return workspace.ViewState{}, false
	}
	switch selection.Kind {
	case doc.SelectText:
		anchor, ok1 := savedCaret(snap, selection.Anchor)
		head, ok2 := savedCaret(snap, selection.Head)
		if !ok1 || !ok2 {
			return workspace.ViewState{}, false
		}
		return workspace.ViewState{
			Kind:   workspace.SelectText,
			Anchor: anchor,
			Head:   head,
		}, true
	case doc.SelectNode:
		path, anchor, ok := structuralAddress(snap, selection.Node)
		if !ok {
			return workspace.ViewState{}, false
		}
		return workspace.ViewState{
			Kind:       workspace.SelectNode,
			NodePath:   path,
			NodeAnchor: anchor,
		}, true
	default:
		return workspace.ViewState{}, false
	}
}

func savedCaret(snap *doc.Snapshot, caret doc.Caret) (workspace.Caret, bool) {
	path, anchor, ok := structuralAddress(snap, caret.Pos.Node)
	if !ok {
		return workspace.Caret{}, false
	}
	return workspace.Caret{
		BlockPath: path,
		Anchor:    anchor,
		Slot:      caret.Pos.Slot,
		Offset:    caret.Pos.Offset,
		Stop:      caret.Stop,
	}, true
}

func restoreCaret(snap *doc.Snapshot, saved workspace.Caret) (doc.Caret, bool) {
	node, ok := resolveNode(snap, saved.BlockPath, saved.Anchor)
	if !ok || saved.Slot < 0 || saved.Slot >= node.NumSlots() {
		return doc.Caret{}, false
	}
	offset := max(0, min(saved.Offset, node.Slot(saved.Slot).Len()))
	return doc.Caret{Pos: doc.Pos{Node: node.ID(), Slot: saved.Slot, Offset: offset}, Stop: saved.Stop}, true
}

// structuralAddress encodes node id as a root-relative path [0, slot, idx, ...]
// plus its optional stable FieldAnchor (#id), independent of session doc.IDs.
func structuralAddress(snap *doc.Snapshot, id doc.ID) (path []int, anchor string, ok bool) {
	node, exists := snap.Node(id)
	if !exists {
		return nil, "", false
	}
	if v, has := node.Attrs().Get(profile.FieldAnchor); has {
		anchor = v.Text()
	}
	var rev []int
	cur := id
	rootID := snap.Root().ID()
	for cur != rootID {
		parentID, slotIdx, hasParent := snap.Parent(cur)
		if !hasParent {
			return nil, "", false
		}
		parent, hasNode := snap.Node(parentID)
		if !hasNode || slotIdx < 0 || slotIdx >= parent.NumSlots() {
			return nil, "", false
		}
		sl := parent.Slot(slotIdx)
		childIdx := -1
		if sl.IsInline() {
			if off, found := sl.Content().NodeOffset(cur); found {
				childIdx = off
			}
		} else {
			for i, c := range sl.Children() {
				if c.ID() == cur {
					childIdx = i
					break
				}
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

// resolveNode locates a node in snap by stable FieldAnchor first, falling back
// to its structural root-relative path [0, slot, idx, ...].
func resolveNode(snap *doc.Snapshot, path []int, anchor string) (*doc.Node, bool) {
	if snap == nil {
		return nil, false
	}
	if anchor != "" {
		if n := findByAnchor(snap.Root(), anchor); n != nil {
			return n, true
		}
	}
	if len(path) == 0 || path[0] != 0 || (len(path)-1)%2 != 0 {
		return nil, false
	}
	cur := snap.Root()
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

func findByAnchor(n *doc.Node, anchor string) *doc.Node {
	if v, ok := n.Attrs().Get(profile.FieldAnchor); ok && v.Text() == anchor {
		return n
	}
	for _, sl := range n.Slots() {
		if sl.IsInline() {
			var found *doc.Node
			sl.Content().Nodes(func(_ int, child *doc.Node) bool {
				if hit := findByAnchor(child, anchor); hit != nil {
					found = hit
					return false
				}
				return true
			})
			if found != nil {
				return found
			}
			continue
		}
		for _, child := range sl.Children() {
			if hit := findByAnchor(child, anchor); hit != nil {
				return hit
			}
		}
	}
	return nil
}
