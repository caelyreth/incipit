package profile

import (
	"fmt"
	"slices"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// IntoList puts a text block into an item, joining adjacent lists of the
// same style. Moving its text keeps the selection on what was selected.
func IntoList(id doc.ID, attrs doc.Attrs) vocab.Edit { return intoList(id, attrs, doc.Attrs{}) }

// IntoTask makes block id an open task: a text block becomes the task
// item of a list of attrs, as IntoList makes it an item; an item that is
// no task becomes one.
func IntoTask(id doc.ID, attrs doc.Attrs) vocab.Edit {
	task := doc.MakeAttrs(doc.Field{Num: FieldTask, Value: doc.Int(int64(TaskOpen))})
	return func(tx *doc.Tx) error {
		n, ok := tx.Node(id)
		if !ok {
			return doc.ErrNoNode
		}
		if n.Kind() == Item {
			return tx.Apply(doc.SetNode{ID: id, Kind: Item, Attrs: n.Attrs().With(FieldTask, doc.Int(int64(TaskOpen)))})
		}
		return intoList(id, attrs, task)(tx)
	}
}

// intoList is IntoList, its new item taking item.
func intoList(id doc.ID, attrs, item doc.Attrs) vocab.Edit {
	return func(tx *doc.Tx) error {
		n, ok := tx.Node(id)
		if !ok {
			return doc.ErrNoNode
		}
		attrs = tx.Schema().Canonical(List, attrs)
		if n.Kind() == Item {
			list, _, _, ok := vocab.Index(tx, id)
			if !ok {
				return doc.ErrNoNode
			}
			if err := tx.Apply(doc.SetNode{ID: list, Kind: List, Attrs: attrs}); err != nil {
				return err
			}
			return JoinLists(tx, list)
		}
		if !tx.Schema().IsTextBlock(n.Kind()) {
			return nil
		}
		spec, ok := vocab.SlotSpec(tx, doc.SlotRef{Node: id})
		if !ok || spec.Blocks || spec.Literal {
			return nil
		}
		parent, slot, index, ok := vocab.Index(tx, id)
		if !ok {
			return doc.ErrNoNode
		}
		ps, ok := vocab.SlotSpec(tx, doc.SlotRef{Node: parent, Slot: slot})
		if !ok || !ps.Blocks || ps.Accepts == nil || !ps.Accepts(List) {
			return nil
		}

		node := doc.NewNode(Item, item, doc.InlineSlot(), doc.BlockSlot())
		list := doc.NewNode(List, attrs, doc.BlockSlot(node))
		if err := tx.Apply(doc.Insert{Parent: parent, Slot: slot, Index: index, Nodes: []*doc.Node{list}}); err != nil {
			return err
		}
		pn, _ := tx.Node(parent)
		listID := pn.Slot(slot).Child(index).ID()
		ln, _ := tx.Node(listID)
		itemID := ln.Slot(0).Child(0).ID()
		sn, _ := tx.Node(id)
		// The block's text is the item's head, empty or not.
		if err := tx.Apply(doc.Transfer{From: doc.SlotRef{Node: id}, Start: 0, End: sn.Slot(0).Len(),
			To: doc.SlotRef{Node: itemID}, At: 0, Whole: true}); err != nil {
			return err
		}
		if err := tx.Apply(doc.Remove{IDs: []doc.ID{id}}); err != nil {
			return err
		}
		return JoinLists(tx, listID)
	}
}

// JoinLists makes adjacent lists of one style one list, keeping their
// items in reading order. A list joins the one before it first.
func JoinLists(tx *doc.Tx, id doc.ID) error {
	for {
		ln, ok := tx.Node(id)
		if !ok {
			return nil
		}
		parent, slot, index, ok := vocab.Index(tx, id)
		if !ok {
			return doc.ErrNoNode
		}
		pn, _ := tx.Node(parent)
		children := pn.Slot(slot).Children()
		if index > 0 {
			prev := children[index-1]
			if prev.Kind() == List && sameListStyle(prev, ln) {
				if err := moveItems(tx, id, prev.ID()); err != nil {
					return err
				}
				if err := tx.Apply(doc.Remove{IDs: []doc.ID{id}}); err != nil {
					return err
				}
				id = prev.ID()
				continue
			}
		}
		if index+1 < len(children) {
			next := children[index+1]
			if next.Kind() == List && sameListStyle(ln, next) {
				if err := moveItems(tx, next.ID(), id); err != nil {
					return err
				}
				if err := tx.Apply(doc.Remove{IDs: []doc.ID{next.ID()}}); err != nil {
					return err
				}
				continue
			}
		}
		return nil
	}
}

// moveItems appends from's items to to and leaves from empty.
func moveItems(tx *doc.Tx, from, to doc.ID) error {
	fn, _ := tx.Node(from)
	tn, _ := tx.Node(to)
	items := fn.Slot(0).Children()
	at := tn.Slot(0).Len()
	for i, item := range items {
		if err := tx.Apply(doc.Move{ID: item.ID(), Parent: to, Slot: 0, Index: at + i}); err != nil {
			return err
		}
	}
	return nil
}

func sameListStyle(a, b *doc.Node) bool {
	return a.Kind() == List && b.Kind() == List && ListStyleOf(a) == ListStyleOf(b)
}

// FlipTask completes an open task item or reopens a done one; an item
// that is no task is left alone.
func FlipTask(id doc.ID) vocab.Edit {
	return func(tx *doc.Tx) error {
		n, ok := tx.Node(id)
		if !ok || n.Kind() != Item || TaskOf(n) == NoTask {
			return nil
		}
		next := TaskDone
		if TaskOf(n) == TaskDone {
			next = TaskOpen
		}
		return tx.Apply(doc.SetNode{ID: id, Kind: Item, Attrs: n.Attrs().With(FieldTask, doc.Int(int64(next)))})
	}
}

// Sink moves an item into the body of the item before it, into the list
// that body ends with, or a new list of its own list's style.
func Sink(item doc.ID) vocab.Edit {
	return func(tx *doc.Tx) error {
		list, slot, index, ok := vocab.Index(tx, item)
		if !ok || index == 0 {
			return fmt.Errorf("%w: no item before to sink into", vocab.ErrHelper)
		}
		ln, _ := tx.Node(list)
		prev := ln.Slot(slot).Child(index - 1)
		body := prev.Slot(1)
		target := doc.ID(0)
		if n := body.Len(); n > 0 && body.Child(n-1).Kind() == ln.Kind() {
			target = body.Child(n - 1).ID()
		} else {
			if err := tx.Apply(doc.Insert{Parent: prev.ID(), Slot: 1, Index: n, Nodes: []*doc.Node{vocab.NewBlock(tx.Schema(), ln.Kind(), ln.Attrs())}}); err != nil {
				return err
			}
			pn, _ := tx.Node(prev.ID())
			target = pn.Slot(1).Child(n).ID()
		}
		tn, _ := tx.Node(target)
		return tx.Apply(doc.Move{ID: item, Parent: target, Slot: 0, Index: tn.Slot(0).Len()})
	}
}

// Outdent moves an item one level out: from a nested list to just after
// the item holding that list, the items after it in its list moving into
// its body to keep their order; an item of a top-level list leaves it as a
// paragraph (Unlist).
func Outdent(item doc.ID) vocab.Edit {
	return func(tx *doc.Tx) error {
		list, slot, index, ok := vocab.Index(tx, item)
		if !ok {
			return doc.ErrNoNode
		}
		owner, _, _, ok := vocab.Index(tx, list)
		if !ok {
			return doc.ErrNoNode
		}
		if on, _ := tx.Node(owner); on.Kind() != Item {
			return Unlist(item)(tx)
		}
		ln, _ := tx.Node(list)
		rest := slices.Clone(ln.Slot(slot).Children()[index+1:])
		outer, oslot, oindex, _ := vocab.Index(tx, owner)
		if err := tx.Apply(doc.Move{ID: item, Parent: outer, Slot: oslot, Index: oindex + 1}); err != nil {
			return err
		}
		if len(rest) > 0 {
			n, _ := tx.Node(item)
			at := n.Slot(1).Len()
			if err := tx.Apply(doc.Insert{Parent: item, Slot: 1, Index: at, Nodes: []*doc.Node{vocab.NewBlock(tx.Schema(), ln.Kind(), ln.Attrs())}}); err != nil {
				return err
			}
			n, _ = tx.Node(item)
			tail := n.Slot(1).Child(at).ID()
			for i, r := range rest {
				if err := tx.Apply(doc.Move{ID: r.ID(), Parent: tail, Slot: 0, Index: i}); err != nil {
					return err
				}
			}
		}
		return vocab.RemoveIfEmpty(list)(tx)
	}
}

// Unlist takes an item out of its list as a paragraph holding its head,
// followed by its body's blocks. The list splits around it, and is removed
// when it is left empty.
func Unlist(item doc.ID) vocab.Edit {
	return func(tx *doc.Tx) error {
		_, err := unlist(tx, item)
		return err
	}
}

// unlist is Unlist, returning the paragraph the item became.
func unlist(tx *doc.Tx, item doc.ID) (doc.ID, error) {
	if err := vocab.Lift(item)(tx); err != nil {
		return 0, err
	}
	parent, slot, index, ok := vocab.Index(tx, item)
	if !ok {
		return 0, doc.ErrNoNode
	}
	if err := tx.Apply(doc.Insert{Parent: parent, Slot: slot, Index: index, Nodes: []*doc.Node{NewParagraph()}}); err != nil {
		return 0, err
	}
	pn, _ := tx.Node(parent)
	para := pn.Slot(slot).Child(index).ID()
	n, _ := tx.Node(item)
	// The item's head is the paragraph's text, empty or not.
	if err := tx.Apply(doc.Transfer{From: doc.SlotRef{Node: item}, Start: 0, End: n.Slot(0).Len(), To: doc.SlotRef{Node: para}, At: 0, Whole: true}); err != nil {
		return 0, err
	}
	n, _ = tx.Node(item)
	if err := vocab.MoveChildrenAfter(tx, n, para); err != nil {
		return 0, err
	}
	return para, tx.Apply(doc.Remove{IDs: []doc.ID{item}})
}
