package profile

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// WrapRun is the run of siblings that wrapping ids in a container of kind
// takes: each id lifts to its nearest ancestor-or-self the container
// holds and whose slot holds the container, as a list for one of its
// items, then to a common slot, and the run spans every sibling between
// them. It is false when no such run exists.
func WrapRun(r doc.Reader, ids []doc.ID, kind doc.Kind) ([]doc.ID, bool) {
	spec, ok := r.Schema().Kind(kind)
	if !ok || len(ids) == 0 {
		return nil, false
	}
	bodyIdx := -1
	for i, s := range spec.Slots {
		if s.Blocks {
			bodyIdx = i
			break
		}
	}
	if bodyIdx < 0 {
		return nil, false
	}
	body := spec.Slots[bodyIdx]
	fits := func(id doc.ID) bool {
		n, ok := r.Node(id)
		if !ok || body.Accepts == nil || !body.Accepts(n.Kind()) {
			return false
		}
		parent, slot, ok := r.Parent(id)
		if !ok {
			return false
		}
		ps, ok := vocab.SlotSpec(r, doc.SlotRef{Node: parent, Slot: slot})
		return ok && ps.Blocks && ps.Accepts != nil && ps.Accepts(kind)
	}
	lift := func(id doc.ID) (doc.ID, bool) {
		for !fits(id) {
			parent, _, ok := r.Parent(id)
			if !ok {
				return 0, false
			}
			id = parent
		}
		return id, true
	}
	depth := func(id doc.ID) int {
		d := 0
		for {
			parent, _, ok := r.Parent(id)
			if !ok {
				return d
			}
			id, d = parent, d+1
		}
	}
	targets := make([]doc.ID, len(ids))
	for i, id := range ids {
		t, ok := lift(id)
		if !ok {
			return nil, false
		}
		targets[i] = t
	}
	for {
		p0, s0, _ := r.Parent(targets[0])
		deepest, same := 0, true
		for i, t := range targets {
			p, s, _ := r.Parent(t)
			if p != p0 || s != s0 {
				same = false
			}
			if depth(t) > depth(targets[deepest]) {
				deepest = i
			}
		}
		if same {
			break
		}
		parent, _, ok := r.Parent(targets[deepest])
		if !ok {
			return nil, false
		}
		t, ok := lift(parent)
		if !ok {
			return nil, false
		}
		targets[deepest] = t
	}
	parent, slot, _ := r.Parent(targets[0])
	lo, hi := -1, -1
	for _, t := range targets {
		_, _, i, ok := vocab.Index(r, t)
		if !ok {
			return nil, false
		}
		if lo < 0 || i < lo {
			lo = i
		}
		if i > hi {
			hi = i
		}
	}
	pn, _ := r.Node(parent)
	run := make([]doc.ID, 0, hi-lo+1)
	for i := lo; i <= hi; i++ {
		run = append(run, pn.Slot(slot).Child(i).ID())
	}
	return run, true
}
