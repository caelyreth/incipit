// Package present turns the document into presentation units for the
// renderer: flow items styled by highlight groups, attached surfaces
// (cards), a total and monotonic stop map, and per-view decorations.
//
// A unit is memoised by its key: the node pointer, its container context,
// the program version and the view inputs that affect it. Present returns
// the same pointer when the key is unchanged.
package present

import (
	"slices"
	"strings"
	"sync"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Context is a unit's opaque comparable container context, as the profile tells it.
type Context = vocab.Container

// ItemKind is a flow item's kind.
type ItemKind uint8

const (
	TextRun ItemKind = iota + 1
	GhostItem
	HintItem
	BoxItem
	BreakItem
)

// Item is one flow item.
type Item struct {
	Kind ItemKind
	// From and To are the item's slot offsets; a ghost spans none.
	From, To int
	Text     string
	// Groups style the item, outermost first: the unit's, then marks'.
	Groups []vocab.Group
	// Ghost fields.
	Spelling vocab.Spelling
	StopFrom int
	StopTo   int
	// Box fields: the inline node, the group its source is drawn in, and
	// the surface presenting its slot while it is open (-1 when closed).
	Node    *doc.Node
	Face    vocab.Group
	Surface int
}

// Flow is a slot's items.
type Flow struct {
	Slot  doc.SlotRef
	Items []Item
	// Literal flows keep spaces and have no marks.
	Literal bool
}

// Surface is a flow the renderer lays out: the unit's main flow, an
// object's own slot, or a card anchored to a Box (an inline object's own
// slot).
type Surface struct {
	Flow Flow
	// Group is the flow's base group: the unit's, or the box's face.
	Group vocab.Group
	// Anchor is the box node a card hangs from; zero for the main flow.
	Anchor doc.ID
	Card   bool
	// Open is set on a main flow, and on an object's own slot while the
	// object is held: selected, or holding a selection end. An object's
	// own slots are presented always, their stops with them, so motion
	// enters them as it enters any text; the renderer draws one only open,
	// and gives a closed one no room (§13.4).
	Open bool
}

// StopClass is a caret stop's class.
type StopClass uint8

const (
	StopFlow StopClass = iota + 1
	StopGhost
	StopGap
)

// Stop maps a caret to a surface and an offset in its flow.
type Stop struct {
	Caret doc.Caret
	// Surface is the surface the stop is in; -1 for a gap.
	Surface int32
	Class   StopClass
	// Outside is set on the stop before a block's marker: it stands for
	// the gap before the block, which a range from it starts at (§4.2).
	Outside bool
}

// Offset is the stop's slot offset; for a gap, the gap's index.
func (s Stop) Offset() int { return s.Caret.Pos.Offset }

// Bound is the document position the stop stands for as a range's end.
// The gap before a block is read from the document, so a presentation
// holds no place that moves when blocks before it change.
func (s Stop) Bound(r doc.Reader) doc.Pos {
	if s.Outside {
		if parent, slot, i, ok := vocab.Index(r, s.Caret.Pos.Node); ok {
			return doc.Pos{Node: parent, Slot: slot, Offset: i}
		}
	}
	return s.Caret.Pos
}

// Presentation is one unit as the renderer lays it out.
type Presentation struct {
	Unit     doc.ID
	Kind     doc.Kind
	Node     *doc.Node
	Context  Context
	Group    vocab.Group
	Surfaces []Surface
	Stops    []Stop
	// Gap is set for an object unit: the block slot and index it stands
	// at. Gaps says on which sides it has a gap stop, whose Surface is -1
	// (UnitRef.Gaps).
	Gap  *doc.Pos
	Gaps [2]bool
	// Object is set for a unit the caret selects whole.
	Object bool
	// Sketch is set for a stand-in (Presenter.Sketch): a unit placed
	// without its text, far from a renderer's view.
	Sketch bool

	// Role and Level are what assistive technology reads the unit as;
	// Label, Value and AccessOffsets what it reads in it, made when
	// first read.
	Role  string
	Level int

	access struct {
		once  sync.Once
		label string
		value string
		utf16 []int32
	}
	key unitKey
}

// Label is the unit's accessible name.
func (p *Presentation) Label() string {
	p.accessible()
	return p.access.label
}

// Value is the unit's text without projection, as assistive technology
// reads it.
func (p *Presentation) Value() string {
	p.accessible()
	return p.access.value
}

// AccessOffsets places every presentation stop in Value, by index: a
// UTF-16 offset, as platform accessibility APIs count.
func (p *Presentation) AccessOffsets() []int32 {
	p.accessible()
	return p.access.utf16
}

// Text is the unit's text for accessibility, in stop order.
func (p *Presentation) Text() string { return p.Value() }

func (p *Presentation) accessible() { p.access.once.Do(p.setAccessible) }

// UnitRef is a unit in page order. It holds no node, which a reader
// resolves by ID: the list of units depends only on the page's block
// structure (doc.Reader.Shape), and stands while text is edited.
type UnitRef struct {
	ID      doc.ID
	Context Context
	// Gap is the block slot position before an object unit.
	Gap *doc.Pos
	// Gaps says whether the object has a gap stop before it and after it:
	// only where no block a caret can stand in is beside it on that side,
	// next to another object or at its slot's edge. Elsewhere the text
	// beside it is where the caret goes, and a gap would be a place with
	// nothing to do.
	Gaps [2]bool
}

type unitKey struct {
	node    *doc.Node
	context Context
	gap     doc.Pos
	gapped  bool
	gaps    [2]bool
	program uint64
	// open names the held inline objects, sorted; empty for none.
	open string
	// held is set while an object is selected or holds a selection end,
	// which opens its empty slots.
	held bool
	// facts is what the facts of the unit's text depend on besides it.
	facts policy.FactContextKey
}

type stopsKey struct {
	node    *doc.Node
	context Context
	gap     doc.Pos
	gapped  bool
	gaps    [2]bool
	program uint64
	facts   policy.FactContextKey
}

type stopsEntry struct {
	key   stopsKey
	stops []Stop
}

type unitChunk struct {
	key        any
	start      int
	unitFrom   int
	unitTo     int
	hasObjects bool
}

type cachedChunkUnits struct {
	refs       []UnitRef
	steps      []int32
	at         []int32
	hasObjects bool
}

// Presenter memoises presentations. It is per view.
type Presenter struct {
	look      vocab.Presentation
	mu        sync.Mutex
	memo      map[doc.ID]*Presentation
	stopsMemo map[doc.ID]stopsEntry
	units     *unitList
	// chunkUnits caches per-chunk unit sub-lists for immutable root chunks.
	chunkUnits map[any]*cachedChunkUnits
	// sketches are the stand-ins of units presented without their text
	// (Sketch); gen counts the calls to Present, and used is the call
	// each memoised presentation was last asked for in, so those of
	// units no renderer reads any more, far from its view, go.
	sketches map[doc.ID]*Presentation
	gen      uint64
	used     map[doc.ID]uint64
	// sketched are the stand-ins in the order of sketchedOf's units.
	sketchedOf     *unitList
	sketched       []*Presentation
	sketchedChunks []any
}

// keptCalls is how many calls to Present a presentation not asked for
// is kept through, and sweepEvery how often those past it go.
const (
	keptCalls  = 32
	sweepEvery = 64
)

// unitList is the units of one block structure, never changed once made,
// so a scratch presenter shares it.
type unitList struct {
	shape *doc.Shape
	list  []UnitRef
	index map[doc.ID]int
	// paths are where each unit stands from the root, as slot and child
	// index pairs, path[i] in steps[at[i]:at[i+1]]: the same in every
	// snapshot of the structure, so a unit's node is read down the tree.
	steps  []int32
	at     []int32
	chunks []unitChunk
}

// node is unit i's node in r, a snapshot of the list's structure.
func (ul *unitList) node(r doc.Reader, i int) (*doc.Node, bool) {
	n := r.Root()
	for k := ul.at[i]; k < ul.at[i+1]; k += 2 {
		s := n.Slot(int(ul.steps[k]))
		n = s.Child(int(ul.steps[k+1]))
	}
	if n.ID() != ul.list[i].ID {
		return r.Node(ul.list[i].ID)
	}
	return n, true
}

// NewPresenter returns a presenter of a profile's documents.
func NewPresenter(prof vocab.Profile) *Presenter {
	look, ok := prof.(vocab.Presentation)
	if !ok {
		look = plain{}
	}
	return &Presenter{
		look:       look,
		memo:       map[doc.ID]*Presentation{},
		stopsMemo:  map[doc.ID]stopsEntry{},
		chunkUnits: map[any]*cachedChunkUnits{},
		sketches:   map[doc.ID]*Presentation{},
		used:       map[doc.ID]uint64{},
	}
}

// plain presents a profile that tells nothing: every block is a text unit.
type plain struct{}

func (plain) Contain(_ doc.Reader, _ *doc.Node, outer Context) vocab.Contained {
	return vocab.Contained{Unit: true, Own: outer}
}
func (plain) Style(doc.Reader, *doc.Node, Context) vocab.Style {
	return vocab.Style{Group: vocab.GroupText, Role: "paragraph"}
}
func (plain) MarkGroup(doc.MarkKind) vocab.Group { return 0 }

// Scratch is a presenter of the same profile that shares pr's units but
// none of its presentations, for a transaction whose nodes change in
// place under them.
func (pr *Presenter) Scratch() *Presenter {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	return &Presenter{look: pr.look, memo: map[doc.ID]*Presentation{}, stopsMemo: map[doc.ID]stopsEntry{}, units: pr.units}
}

// Units lists the page's units in order, with their container context.
func (pr *Presenter) Units(r doc.Reader) []UnitRef {
	return pr.unitsOf(r).list
}

// unitsOf is the units of r's block structure, listed again only when
// the structure changed. For chunked root slots, unchanged immutable chunks
// reuse cached sub-lists without re-walking their nodes.
func (pr *Presenter) unitsOf(r doc.Reader) *unitList {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.units != nil && pr.units.shape == r.Shape() {
		return pr.units
	}
	root := r.Root()
	initCap := 0
	if root.NumSlots() == 1 && !root.Slot(0).IsInline() {
		initCap = root.Slot(0).Len()
	}
	out := make([]UnitRef, 0, initCap)
	var path []int32
	steps := make([]int32, 0, initCap*2)
	at := make([]int32, 1, initCap+1)
	var chunks []unitChunk
	var walk func(n *doc.Node, ctx Context)
	walk = func(n *doc.Node, ctx Context) {
		for si, s := range n.Slots() {
			if s.IsInline() {
				continue
			}
			for i, c := range s.Children() {
				path = append(path, int32(si), int32(i))
				in := pr.look.Contain(r, c, ctx)
				if in.Unit {
					steps = append(steps, path...)
					at = append(at, int32(len(steps)))
					ref := UnitRef{ID: c.ID(), Context: in.Own}
					if r.Schema().IsObject(c.Kind()) {
						ref.Gap = &doc.Pos{Node: n.ID(), Slot: si, Offset: i}
						bare := func(j int) bool { return j < 0 || j >= s.Len() || r.Schema().IsObject(s.Child(j).Kind()) }
						ref.Gaps = [2]bool{bare(i - 1), bare(i + 1)}
					}
					out = append(out, ref)
				}
				if in.Open {
					walk(c, in.Inner)
				}
				path = path[:len(path)-2]
			}
		}
	}
	if root.NumSlots() == 1 && !root.Slot(0).IsInline() {
		rootSlot := root.Slot(0)
		rootSlot.EachChunk(func(key any, start int, nodes []*doc.Node) bool {
			unitFrom := len(out)
			if key != nil && pr.chunkUnits != nil {
				if cu, ok := pr.chunkUnits[key]; ok && !cu.hasObjects {
					out = append(out, cu.refs...)
					for ui := range cu.refs {
						s0, s1 := cu.at[ui], cu.at[ui+1]
						off := len(steps)
						steps = append(steps, cu.steps[s0:s1]...)
						if s1-s0 >= 2 {
							steps[off+1] += int32(start)
						}
						at = append(at, int32(len(steps)))
					}
					chunks = append(chunks, unitChunk{key: key, start: start, unitFrom: unitFrom, unitTo: len(out)})
					return true
				}
			}
			hasObj := false
			stepStart := len(steps)
			for li, c := range nodes {
				i := start + li
				path = append(path, 0, int32(i))
				in := pr.look.Contain(r, c, nil)
				if in.Unit {
					steps = append(steps, path...)
					at = append(at, int32(len(steps)))
					ref := UnitRef{ID: c.ID(), Context: in.Own}
					if r.Schema().IsObject(c.Kind()) {
						hasObj = true
						ref.Gap = &doc.Pos{Node: root.ID(), Slot: 0, Offset: i}
						bare := func(j int) bool { return j < 0 || j >= rootSlot.Len() || r.Schema().IsObject(rootSlot.Child(j).Kind()) }
						ref.Gaps = [2]bool{bare(i - 1), bare(i + 1)}
					}
					out = append(out, ref)
				}
				if in.Open {
					walk(c, in.Inner)
				}
				path = path[:len(path)-2]
			}
			if key != nil {
				chunks = append(chunks, unitChunk{key: key, start: start, unitFrom: unitFrom, unitTo: len(out), hasObjects: hasObj})
				if !hasObj && pr.chunkUnits != nil {
					cu := &cachedChunkUnits{
						refs:  slices.Clone(out[unitFrom:]),
						steps: slices.Clone(steps[stepStart:]),
						at:    make([]int32, len(out)-unitFrom+1),
					}
					for ui := range cu.refs {
						s0 := at[unitFrom+ui] - int32(stepStart)
						s1 := at[unitFrom+ui+1] - int32(stepStart)
						cu.at[ui+1] = s1
						if s1-s0 >= 2 {
							cu.steps[s0+1] -= int32(start)
						}
					}
					if len(pr.chunkUnits) > 4096 {
						clear(pr.chunkUnits)
					}
					pr.chunkUnits[key] = cu
				}
			}
			return true
		})
	} else {
		walk(root, nil)
	}
	index := make(map[doc.ID]int, len(out))
	for i, u := range out {
		index[u.ID] = i
	}
	pr.units = &unitList{shape: r.Shape(), list: out, index: index, steps: steps, at: at, chunks: chunks}
	return pr.units
}

// UnitAt is the index in Units of the unit whose stops hold pos: the unit
// owning the inline slot pos is in (through inline nodes), or the object a
// gap stop stands beside.
func (pr *Presenter) UnitAt(r doc.Reader, pos doc.Pos) (int, bool) {
	ul := pr.unitsOf(r)
	units, index := ul.list, ul.index
	n, ok := r.Node(pos.Node)
	if !ok || pos.Slot >= n.NumSlots() {
		return 0, false
	}
	if n.Slot(pos.Slot).IsInline() {
		id, nested := pos.Node, false
		for {
			if i, ok := index[id]; ok {
				// A text unit, or an object whose text it is, however
				// deep in it (§13.4).
				if an, _ := r.Node(id); !nested || r.Schema().IsObject(an.Kind()) {
					return i, true
				}
				return 0, false
			}
			parent, slot, ok := r.Parent(id)
			if !ok {
				return 0, false
			}
			pn, _ := r.Node(parent)
			// Past a slot of blocks only an object presents what it holds;
			// an inline slot of a node that is not a unit otherwise has no
			// stops, as an item's body has not.
			nested = nested || !pn.Slot(slot).IsInline()
			id = parent
		}
	}
	slot := n.Slot(pos.Slot)
	for _, at := range []int{pos.Offset, pos.Offset - 1} {
		if at < 0 || at >= slot.Len() {
			continue
		}
		if i, ok := index[slot.Child(at).ID()]; ok && units[i].Gap != nil {
			return i, true
		}
	}
	return 0, false
}

// Unit presents unit i as the view sees it.
func (pr *Presenter) Unit(prog *policy.Program, store *policy.Store, r doc.Reader, view *policy.View, i int) *Presentation {
	units := pr.Units(r)
	if i < 0 || i >= len(units) {
		return nil
	}
	return pr.present(prog, store, r, view, units[i])
}

// UnitStops returns unit i's caret stops using only projecting (glyph-emitting)
// analyzers, skipping all non-projecting style/spelling analyzers.
func (pr *Presenter) UnitStops(prog *policy.Program, store *policy.Store, r doc.Reader, view *policy.View, i int) []Stop {
	units := pr.Units(r)
	if i < 0 || i >= len(units) {
		return nil
	}
	u := units[i]
	n, ok := r.Node(u.ID)
	if !ok {
		return nil
	}
	key := stopsKey{node: n, context: u.Context, program: prog.Version()}
	if u.Gap != nil {
		key.gap, key.gapped, key.gaps = *u.Gap, true, u.Gaps
	}
	key.facts = prog.ProjectingFactContext(store, r, view, n)
	pr.mu.Lock()
	if e, ok := pr.stopsMemo[u.ID]; ok && e.key == key {
		pr.mu.Unlock()
		return e.stops
	}
	pr.mu.Unlock()
	stops := buildStops(env{prog, store, r, view, pr.look}, u, n)
	if cap(stops) > len(stops)*2 && cap(stops)-len(stops) > 64 {
		stops = slices.Clone(stops)
	}
	pr.mu.Lock()
	if pr.stopsMemo != nil {
		pr.stopsMemo[u.ID] = stopsEntry{key: key, stops: stops}
	}
	pr.mu.Unlock()
	return stops
}

// Present returns presentations for units, memoised.
func (pr *Presenter) Present(prog *policy.Program, store *policy.Store, r doc.Reader, view *policy.View, ids []doc.ID) []*Presentation {
	ul := pr.unitsOf(r)
	out := make([]*Presentation, 0, len(ids))
	pr.mu.Lock()
	pr.gen++
	gen := pr.gen
	pr.mu.Unlock()
	for _, id := range ids {
		i, ok := ul.index[id]
		if !ok {
			out = append(out, nil)
			continue
		}
		out = append(out, pr.present(prog, store, r, view, ul.list[i]))
		pr.mu.Lock()
		pr.used[id] = gen
		pr.mu.Unlock()
	}
	if gen%sweepEvery == 0 {
		pr.sweep(gen)
	}
	return out
}

// sweep lets go the presentations not asked for in the last keptCalls
// calls, and the stand-ins of units the page no longer has.
func (pr *Presenter) sweep(gen uint64) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	for id := range pr.memo {
		if pr.used[id]+keptCalls < gen {
			delete(pr.memo, id)
			delete(pr.stopsMemo, id)
			delete(pr.used, id)
		}
	}
	if pr.units == nil {
		return
	}
	for id := range pr.sketches {
		if _, ok := pr.units.index[id]; !ok {
			delete(pr.sketches, id)
		}
	}
}

// Sketch returns read-only stand-ins for every unit, in the order of Units,
// as a renderer places a unit far from its view without its text: its kind,
// look, context and gaps, and no surfaces or stops. A unit's stand-in is
// the same pointer while what it is drawn from is unchanged. The returned
// slice must not be mutated by callers and is valid until the next Sketch call.
func (pr *Presenter) Sketch(r doc.Reader) []*Presentation {
	ul := pr.unitsOf(r)
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.sketchedOf != ul {
		// Another structure: the stand-ins kept by unit go over to it.
		kept := make([]*Presentation, len(ul.list))
		if len(pr.sketches) == 0 {
			pr.sketches = make(map[doc.ID]*Presentation, len(ul.list))
		} else {
			for i, u := range ul.list {
				kept[i] = pr.sketches[u.ID]
			}
			clear(pr.sketches)
			for i, u := range ul.list {
				if kept[i] != nil {
					pr.sketches[u.ID] = kept[i]
				}
			}
		}
		pr.sketchedOf, pr.sketched = ul, kept
		if len(ul.chunks) > 0 {
			pr.sketchedChunks = make([]any, len(ul.chunks))
		} else {
			pr.sketchedChunks = nil
		}
	}
	var slab []Presentation
	slabIdx := 0
	if len(pr.sketches) == 0 && len(ul.list) > 0 {
		slab = make([]Presentation, len(ul.list))
	}
	updateUnit := func(i int) {
		u := ul.list[i]
		n, ok := ul.node(r, i)
		if !ok {
			return
		}
		if p := pr.sketched[i]; p != nil && p.Node == n && p.Context == u.Context && samePos(p.Gap, u.Gap) && p.Gaps == u.Gaps {
			return
		}
		style := pr.look.Style(r, n, u.Context)
		var p *Presentation
		if slabIdx < len(slab) {
			p = &slab[slabIdx]
			slabIdx++
		} else {
			p = &Presentation{}
		}
		*p = Presentation{Unit: u.ID, Kind: n.Kind(), Node: n, Context: u.Context, Group: style.Group,
			Role: style.Role, Level: style.Level, Gap: u.Gap, Gaps: u.Gaps, Object: r.Schema().IsObject(n.Kind()), Sketch: true}
		pr.sketched[i], pr.sketches[u.ID] = p, p
	}
	if len(ul.chunks) > 0 && r.Root().NumSlots() == 1 && !r.Root().Slot(0).IsInline() {
		ci := 0
		matchedAll := true
		r.Root().Slot(0).EachChunk(func(key any, _ int, _ []*doc.Node) bool {
			if ci >= len(ul.chunks) {
				matchedAll = false
				return false
			}
			if key != nil && key == pr.sketchedChunks[ci] {
				ci++
				return true
			}
			uc := ul.chunks[ci]
			for i := uc.unitFrom; i < uc.unitTo; i++ {
				updateUnit(i)
			}
			pr.sketchedChunks[ci] = key
			ci++
			return true
		})
		if matchedAll && ci == len(ul.chunks) {
			return pr.sketched
		}
		// Fallback if chunk count differed (e.g. owned Tx).
		clear(pr.sketchedChunks)
	}
	for i := range ul.list {
		updateUnit(i)
	}
	return pr.sketched
}

func samePos(a, b *doc.Pos) bool { return a == b || a != nil && b != nil && *a == *b }

// keyOf is a unit's key apart from the view's selection.
func (pr *Presenter) keyOf(prog *policy.Program, u UnitRef, n *doc.Node) unitKey {
	key := unitKey{node: n, context: u.Context, program: prog.Version()}
	if u.Gap != nil {
		key.gap, key.gapped, key.gaps = *u.Gap, true, u.Gaps
	}
	return key
}

func (pr *Presenter) present(prog *policy.Program, store *policy.Store, r doc.Reader, view *policy.View, u UnitRef) *Presentation {
	n, ok := r.Node(u.ID)
	if !ok {
		return nil
	}
	key := pr.keyOf(prog, u, n)
	if view != nil {
		if cards := openCards(r, n, view.Selection); len(cards) > 0 {
			ids := make([]string, len(cards))
			for i, id := range cards {
				ids[i] = id.String()
			}
			key.open = strings.Join(ids, ",")
		}
		key.held = u.Gap != nil && held(r, n, view.Selection)
	}
	key.facts = prog.FactContext(store, r, view, n)
	skey := stopsKey{node: n, context: u.Context, program: prog.Version()}
	if u.Gap != nil {
		skey.gap, skey.gapped, skey.gaps = *u.Gap, true, u.Gaps
	}
	skey.facts = prog.ProjectingFactContext(store, r, view, n)
	pr.mu.Lock()
	m, ok := pr.memo[u.ID]
	var cachedStops []Stop
	if !(ok && m.key == key) {
		if se, sok := pr.stopsMemo[u.ID]; sok && se.key == skey {
			cachedStops = se.stops
		}
	}
	pr.mu.Unlock()
	if ok && m.key == key {
		return m
	}
	p := build(env{prog, store, r, view, pr.look}, u, n, key, cachedStops)
	if cachedStops == nil && cap(p.Stops) > len(p.Stops)*2 && cap(p.Stops)-len(p.Stops) > 64 {
		p.Stops = slices.Clone(p.Stops)
	}
	pr.mu.Lock()
	pr.memo[u.ID] = p
	if cachedStops == nil && pr.stopsMemo != nil {
		pr.stopsMemo[u.ID] = stopsEntry{key: skey, stops: p.Stops}
	}
	pr.mu.Unlock()
	return p
}

// within: id is n or a descendant in n's own slots (for an object unit such
// as a table, any descendant inside it; otherwise only inline nodes in n's
// own slots, not in an item's body, which holds units of its own).
func within(r doc.Reader, n *doc.Node, id doc.ID) bool {
	object := r.Schema().IsObject(n.Kind())
	for id != 0 {
		if id == n.ID() {
			return true
		}
		parent, slot, ok := r.Parent(id)
		if !ok {
			return false
		}
		if !object {
			pn, _ := r.Node(parent)
			if !pn.Slot(slot).IsInline() {
				return false
			}
		}
		id = parent
	}
	return false
}

// isInlineChild reports whether id sits inside an inline slot of its parent.
func isInlineChild(r doc.Reader, id doc.ID) bool {
	parent, slot, ok := r.Parent(id)
	if !ok {
		return false
	}
	pn, _ := r.Node(parent)
	return pn.Slot(slot).IsInline()
}

// held reports whether an object is selected, or holds a selection end in
// its own slots.
func held(r doc.Reader, n *doc.Node, s doc.Selection) bool {
	switch s.Kind {
	case doc.SelectNode:
		return s.Node == n.ID()
	case doc.SelectText:
		return within(r, n, s.Anchor.Pos.Node) || within(r, n, s.Head.Pos.Node)
	}
	return false
}

// openCards names the inline objects of n that are held: selected, or
// holding a selection end in their slot.
func openCards(r doc.Reader, n *doc.Node, s doc.Selection) []doc.ID {
	if s.Kind == doc.SelectNode {
		if s.Node != n.ID() && within(r, n, s.Node) && isInlineChild(r, s.Node) {
			return []doc.ID{s.Node}
		}
		return nil
	}
	if s.Kind != doc.SelectText {
		return nil
	}
	var open []doc.ID
	for _, end := range []doc.Pos{s.Anchor.Pos, s.Head.Pos} {
		// Every inline node between the end and the unit is open.
		for id := end.Node; id != n.ID() && within(r, n, id); {
			if isInlineChild(r, id) {
				open = append(open, id)
			}
			parent, _, ok := r.Parent(id)
			if !ok {
				break
			}
			id = parent
		}
	}
	slices.Sort(open)
	return slices.Compact(open)
}
