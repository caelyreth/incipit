package engine

import (
	"slices"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// unmarkHold is the engine state before a temporary UnmarkComposition.
// Sequence, version and the intent log stay with the live engine: a
// restore puts the document, views, history and typing group back, and
// the following commit is a new publication.
type unmarkHold struct {
	view      uint64
	snap      *doc.Snapshot
	views     map[uint64]*policy.View
	history   *doc.History
	groupOpen bool
}

// liveHold is the whole engine, for a preview or a failed composite
// intent that must leave it as it was.
type liveHold struct {
	unmarkHold
	seq      uint64
	version  uint64
	last     *Published
	at       time.Time
	pending  *unmarkHold
	log      []Logged
	storeGen uint64
}

func (e *Engine) run(view uint64, in vocab.Input, commit bool) (processed, error) {
	switch intent := in.Intent.(type) {
	case vocab.UnmarkComposition:
		return e.unmarkComposition(view, in, commit)
	case vocab.ReplaceUnmarked:
		return e.replaceUnmarked(view, in, intent, commit)
	default:
		if commit {
			e.pendingUnmark = nil
		}
		return e.process(view, in, commit)
	}
}

func (e *Engine) unmarkComposition(viewID uint64, in vocab.Input, commit bool) (processed, error) {
	cur, ok := e.views[viewID]
	if !ok {
		return processed{}, ErrNoView
	}
	if cur.Composition == nil {
		// Nothing to unmark: leave the document, the typing group, any
		// suggestion and a pending snapshot as they are.
		return e.noop(viewID, commit)
	}
	preedit := cur.Composition.Text
	if !commit {
		out, err := e.previewText(viewID, in, preedit)
		if err != nil {
			return processed{}, err
		}
		return processed{preview: out}, nil
	}
	saved := e.captureCommit()
	committed := false
	defer func() {
		if !committed {
			e.restoreLive(saved)
		}
	}()
	e.pendingUnmark = e.captureUnmark(viewID)
	out, err := e.commitText(viewID, in, preedit)
	if err != nil {
		return processed{}, err
	}
	committed = true
	return processed{published: out}, nil
}

func (e *Engine) replaceUnmarked(viewID uint64, in vocab.Input, intent vocab.ReplaceUnmarked, commit bool) (processed, error) {
	if _, ok := e.views[viewID]; !ok {
		return processed{}, ErrNoView
	}
	held := e.pendingUnmark
	if held == nil || held.view != viewID {
		return e.noop(viewID, commit)
	}
	if !commit {
		saved := e.captureLive()
		defer e.restoreLive(saved)
		e.restoreUnmark(held)
		out, err := e.previewText(viewID, in, intent.Text)
		if err != nil {
			return processed{}, err
		}
		return processed{preview: out}, nil
	}
	saved := e.captureCommit()
	committed := false
	defer func() {
		if !committed {
			e.restoreLive(saved)
		}
	}()
	beforeSnap := e.snap
	e.pendingUnmark = nil
	e.restoreUnmark(held)
	out, err := e.commitText(viewID, in, intent.Text)
	if err != nil {
		return processed{}, err
	}
	if out != nil && snapshotChanged(beforeSnap, out.Snapshot) {
		out.Changed = true
	}
	committed = true
	return processed{published: out}, nil
}

func snapshotChanged(before, after *doc.Snapshot) bool {
	return before != nil && after != nil && before.Root() != after.Root()
}

func (e *Engine) commitText(viewID uint64, in vocab.Input, text string) (*Published, error) {
	if _, err := e.processNoSweep(viewID, vocab.Input{Intent: vocab.CancelComposition{}, At: in.At, Class: in.ClassOf()}, true); err != nil {
		return nil, err
	}
	out, err := e.process(viewID, vocab.Input{Intent: vocab.Type{Text: text}, At: in.At, Class: in.ClassOf()}, true)
	if err != nil {
		return nil, err
	}
	return out.published, nil
}

func (e *Engine) processNoSweep(viewID uint64, in vocab.Input, commit bool) (processed, error) {
	prev := e.holdSweep
	e.holdSweep = true
	defer func() { e.holdSweep = prev }()
	return e.process(viewID, in, commit)
}

func (e *Engine) previewText(viewID uint64, in vocab.Input, text string) (Outcome, error) {
	saved := e.captureLive()
	defer e.restoreLive(saved)
	cancel, err := e.process(viewID, vocab.Input{Intent: vocab.CancelComposition{}, At: in.At, Class: in.ClassOf()}, false)
	if err != nil {
		return Outcome{}, err
	}
	e.applyPreview(viewID, cancel)
	typed, err := e.process(viewID, vocab.Input{Intent: vocab.Type{Text: text}, At: in.At, Class: in.ClassOf()}, false)
	if err != nil {
		return Outcome{}, err
	}
	return typed.preview, nil
}

func (e *Engine) applyPreview(viewID uint64, out processed) {
	if out.snap != nil {
		e.snap = out.snap
	}
	if cur, ok := e.views[viewID]; ok {
		*cur = out.view
	}
}

func (e *Engine) noop(viewID uint64, commit bool) (processed, error) {
	cur, ok := e.views[viewID]
	if !ok {
		return processed{}, ErrNoView
	}
	if !commit {
		return processed{preview: Outcome{Available: false, Selection: cur.Selection}}, nil
	}
	return processed{published: e.currentPublished()}, nil
}

func (e *Engine) currentPublished() *Published {
	pub := &Published{
		Seq: e.seq, Snapshot: e.snap, Views: map[uint64]policy.View{},
		CanUndo: e.history.CanUndo(doc.OriginCommand), CanRedo: e.history.CanRedo(doc.OriginCommand),
	}
	for id, v := range e.views {
		pub.Views[id] = *v
	}
	if e.last != nil {
		pub.Deadlines = e.last.Deadlines
	}
	return pub
}

func (e *Engine) captureUnmark(viewID uint64) *unmarkHold {
	return &unmarkHold{
		view:      viewID,
		snap:      e.snap,
		views:     cloneViews(e.views),
		history:   e.history,
		groupOpen: e.groupOpen,
	}
}

func (e *Engine) restoreUnmark(h *unmarkHold) {
	if h == nil {
		return
	}
	e.snap = h.snap
	e.history = h.history
	e.groupOpen = h.groupOpen
	views := make(map[uint64]*policy.View, len(e.views))
	for id, cur := range e.views {
		if held, ok := h.views[id]; ok {
			views[id] = cloneView(held)
			continue
		}
		v := cloneView(cur)
		v.Composition = nil
		v.Suggestion = nil
		v.Pending = nil
		v.Selection = e.settleSelection(id, e.snap, v)
		views[id] = v
	}
	e.views = views
}

func (e *Engine) captureLive() liveHold {
	return liveHold{
		unmarkHold: unmarkHold{
			snap:      e.snap,
			views:     cloneViews(e.views),
			history:   e.history,
			groupOpen: e.groupOpen,
		},
		seq:     e.seq,
		version: e.version,
		last:    e.last,
		at:      e.at,
		pending: e.pendingUnmark,
		log:     slices.Clone(e.log),
	}
}

func (e *Engine) captureCommit() liveHold {
	h := e.captureLive()
	if e.opts.Log && len(h.log) > 0 {
		h.log = h.log[:len(h.log)-1]
	}
	return h
}

func (e *Engine) restoreLive(h liveHold) {
	e.snap = h.snap
	e.views = cloneViews(h.views)
	e.history = h.history
	e.groupOpen = h.groupOpen
	e.seq = h.seq
	e.version = h.version
	e.last = h.last
	e.at = h.at
	e.pendingUnmark = h.pending
	e.log = slices.Clone(h.log)
}

func cloneView(v *policy.View) *policy.View {
	c := *v
	if v.Composition != nil {
		comp := *v.Composition
		c.Composition = &comp
	}
	if v.Suggestion != nil {
		sug := *v.Suggestion
		c.Suggestion = &sug
	}
	if v.Pending != nil {
		pending := *v.Pending
		c.Pending = &pending
	}
	return &c
}

func cloneViews(in map[uint64]*policy.View) map[uint64]*policy.View {
	out := make(map[uint64]*policy.View, len(in))
	for id, v := range in {
		out[id] = cloneView(v)
	}
	return out
}
