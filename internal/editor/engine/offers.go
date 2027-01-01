package engine

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Offered is a command offered for a view's selection (policy.Offer): the
// key that runs it where its surface reads keys, whether it can run now
// (its preview), and whether it is on (policy.State).
type Offered struct {
	Command   vocab.CommandID
	Key       string
	Available bool
	On        bool
}

// OfferedGroup is a group's commands offered for a selection.
type OfferedGroup struct {
	Group  vocab.OfferGroup
	Offers []Offered
}

// offerKey is a comparable cache key for one offered group. When a group has
// no scope-fact demand and the caret is a plain collapsed text caret with no
// composition, modes, or scoped annotations, version is 0 so the cached group
// is soundly reused across typing/motion edits within the same block.
type offerKey struct {
	progVersion uint64
	shape       *doc.Shape
	blockID     doc.ID
	slot        int
	slotEmpty   bool
	caretStop   int
	prevClass   vocab.CharClass
	nextClass   vocab.CharClass
	typedMarks  *doc.MarkSet
	canUndo     bool
	canRedo     bool
	version     uint64
}

// offers is a view's cached offers per declared group.
type offers struct {
	keys   []offerKey
	groups []*OfferedGroup
}

func hasScopedAnnotations(anns policy.Annotations) bool {
	for _, a := range anns.All() {
		if a.Kind.Scoped() {
			return true
		}
	}
	return false
}

// offerBaseKey builds the base cache key for cur and reports whether non-fact
// groups may reuse entries across versions (version == 0).
func (e *Engine) offerBaseKey(cur *policy.View) (offerKey, bool) {
	base := offerKey{
		progVersion: e.prog.Version(),
		shape:       e.snap.Shape(),
		canUndo:     e.history.CanUndo(doc.OriginCommand),
		canRedo:     e.history.CanRedo(doc.OriginCommand),
	}
	sel := cur.Selection
	if sel.Kind != doc.SelectText || !sel.IsCollapsed() ||
		cur.Composition != nil || cur.Modes.Len() != 0 || hasScopedAnnotations(cur.Annotations) {
		return base, false
	}
	head := sel.Head
	pos := head.Pos
	n, ok := e.snap.Node(pos.Node)
	if !ok || pos.Slot >= n.NumSlots() || !n.Slot(pos.Slot).IsInline() {
		return base, false
	}
	// Inline child nodes (such as inline math) may change kind/attrs without
	// reshaping the document; only reuse across versions for block nodes.
	if parent, ps, hasParent := e.snap.Parent(n.ID()); hasParent {
		if pn, ok := e.snap.Node(parent); !ok || pn.Slot(ps).IsInline() {
			return base, false
		}
	}
	content := n.Slot(pos.Slot).Content()
	flat := content.Flat()
	off := pos.Offset
	if off < 0 || off > len(flat) {
		return base, false
	}
	var prevCls, nextCls vocab.CharClass
	ambiguous := false
	if off > 0 {
		if flat[off-1] == doc.NodeByte {
			ambiguous = true
		} else {
			prevCls, _ = vocab.GraphemeClassAt(flat, off, true)
		}
	}
	if off < len(flat) {
		if flat[off] == doc.NodeByte {
			ambiguous = true
		} else {
			nextCls, _ = vocab.GraphemeClassAt(flat, off, false)
		}
	}
	// Punctuation / line breaks beside the caret with no adjacent word character
	// can affect UAX #29 word membership (e.g. LookUp inside "a__b"), so fall
	// back to per-version caching there.
	if !ambiguous && prevCls&vocab.ClassWord == 0 && nextCls&vocab.ClassWord == 0 {
		if (off > 0 && prevCls == 0) || (off < len(flat) && nextCls == 0) {
			ambiguous = true
		}
	}
	if ambiguous {
		return base, false
	}
	var typedMarks *doc.MarkSet
	if p := cur.Pending; p != nil && p.At == head {
		typedMarks = p.Marks
	} else {
		typedMarks = vocab.InheritedMarks(e.snap.Schema(), content, off)
	}
	base.blockID = pos.Node
	base.slot = pos.Slot
	base.slotEmpty = content.Len() == 0
	base.caretStop = head.Stop
	base.prevClass = prevCls
	base.nextClass = nextCls
	base.typedMarks = typedMarks
	return base, true
}

// Offers are the commands offered for a view's selection in the groups
// shown on surface: each where its conditions hold, its group left out
// where none does. A group is read once per sound offer key, when a surface
// showing it first asks, however many ask.
func (e *Engine) Offers(viewID uint64, surface vocab.Surface) []OfferedGroup {
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.views[viewID]
	if !ok {
		return nil
	}
	declared := e.prog.Offered()
	memo, ok := e.offers[viewID]
	if !ok || len(memo.groups) != len(declared) {
		memo = offers{
			keys:   make([]offerKey, len(declared)),
			groups: make([]*OfferedGroup, len(declared)),
		}
	}
	baseKey, reusable := e.offerBaseKey(cur)
	var c *policy.Ctx
	var out []OfferedGroup
	for i, g := range declared {
		if g.Group.In&surface == 0 {
			continue
		}
		key := baseKey
		if !reusable || g.HasFactDemand {
			key.version = e.version
		}
		if memo.groups[i] == nil || memo.keys[i] != key {
			if c == nil {
				view := *cur
				c = policy.NewCtx(e.prog, e.store, e.snap, &view, vocab.Input{At: e.at}, e.stopsFor(viewID))
			}
			memo.groups[i] = e.offer(viewID, c, g)
			memo.keys[i] = key
		}
		if len(memo.groups[i].Offers) > 0 {
			out = append(out, *memo.groups[i])
		}
	}
	e.offers[viewID] = memo
	return out
}

// offersUncached computes Offers bypassing memoisation, for soundness tests.
func (e *Engine) offersUncached(viewID uint64, surface vocab.Surface) []OfferedGroup {
	e.mu.Lock()
	defer e.mu.Unlock()
	cur, ok := e.views[viewID]
	if !ok {
		return nil
	}
	view := *cur
	c := policy.NewCtx(e.prog, e.store, e.snap, &view, vocab.Input{At: e.at}, e.stopsFor(viewID))
	var out []OfferedGroup
	for _, g := range e.prog.Offered() {
		if g.Group.In&surface == 0 {
			continue
		}
		og := e.offer(viewID, c, g)
		if len(og.Offers) > 0 {
			out = append(out, *og)
		}
	}
	return out
}

// offer reads a group's offers where c stands.
func (e *Engine) offer(viewID uint64, c *policy.Ctx, g policy.OfferedGroup) *OfferedGroup {
	group := &OfferedGroup{Group: g.Group}
	for _, cmd := range g.Commands {
		if !cmd.Offer.Holds(c) {
			continue
		}
		res, err := e.process(viewID, vocab.Input{Intent: cmd.Intent, At: e.at}, modeAvailable)
		group.Offers = append(group.Offers, Offered{Command: cmd.ID, Key: cmd.Offer.Key,
			Available: err == nil && res.preview.Available, On: e.prog.On(c, cmd.Intent)})
	}
	return group
}
