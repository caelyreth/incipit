package window

import (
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
	if snap == nil {
		return
	}
	at := time.Now()
	switch view.Kind {
	case workspace.SelectNode:
		node, ok := profile.ResolveNode(snap.Root(), view.NodePath, view.NodeAnchor)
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
		path, anchor, ok := profile.StructuralAddress(snap, selection.Node)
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
	path, anchor, ok := profile.StructuralAddress(snap, caret.Pos.Node)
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
	if snap == nil {
		return doc.Caret{}, false
	}
	node, ok := profile.ResolveNode(snap.Root(), saved.BlockPath, saved.Anchor)
	if !ok || saved.Slot < 0 || saved.Slot >= node.NumSlots() {
		return doc.Caret{}, false
	}
	offset := max(0, min(saved.Offset, node.Slot(saved.Slot).Len()))
	return doc.Caret{Pos: doc.Pos{Node: node.ID(), Slot: saved.Slot, Offset: offset}, Stop: saved.Stop}, true
}
