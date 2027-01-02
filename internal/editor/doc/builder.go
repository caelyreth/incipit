package doc

import (
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"sync/atomic"
)

// ProvEntry pairs a node ID with its detached Provenance for bulk snapshot
// construction via Builder.BuildSnapshot.
type ProvEntry struct {
	ID   ID
	Prov Provenance
}

var builderSerial atomic.Uint32

func nextBuilderSerial() uint32 {
	for {
		if s := builderSerial.Add(1); s != 0 {
			return s
		}
	}
}

type slab[T any] struct {
	cur         []T
	nextCap     int
	overflowCap int
	maxCap      int
}

func makeSlab[T any](initCap, overflowCap, maxCap int) slab[T] {
	initCap = min(max(initCap, 16), maxCap)
	return slab[T]{nextCap: initCap, overflowCap: overflowCap, maxCap: maxCap}
}

func (s *slab[T]) grow() {
	s.cur = make([]T, s.nextCap)
	if s.overflowCap > 0 {
		s.nextCap = s.overflowCap
		s.overflowCap = 0
	} else {
		s.nextCap = min(s.nextCap*2, s.maxCap)
	}
}

func (s *slab[T]) allocOne() *T {
	if len(s.cur) == 0 {
		s.grow()
	}
	p := &s.cur[0]
	s.cur = s.cur[1:]
	return p
}

func (s *slab[T]) allocSlice(n int) []T {
	if n == 0 {
		return nil
	}
	if n > len(s.cur) {
		if n > s.nextCap {
			return make([]T, n)
		}
		s.grow()
	}
	out := s.cur[:n:n]
	s.cur = s.cur[n:]
	return out
}

// Builder constructs a fresh immutable *Snapshot in bulk using chunked pure-Go
// slabs for Nodes, Slots, Inlines, runs, child pointer slices, Fields, and HAMT
// trie nodes. A Builder is single-use: once BuildSnapshot is called, the
// builder is sealed and every node it produced is immutable.
type Builder struct {
	serial    uint32
	sealed    bool
	hint      int
	nodeCount int

	nodes   slab[Node]
	slots   slab[Slot]
	inlines slab[Inline]
	runs    slab[run]
	ptrs    slab[*Node]
	fields  slab[Field]

	prov []ProvEntry
}

// NewBuilder returns a single-use slab-backed builder sized for approximately
// nodeHint nodes (0 uses a small default).
func NewBuilder(nodeHint int) *Builder {
	b := &Builder{}
	b.init(nodeHint)
	return b
}

func (b *Builder) init(nodeHint int) {
	b.serial = nextBuilderSerial()
	b.hint = nodeHint
	initCap := 32
	overflowCap := 0
	if nodeHint > 0 {
		initCap = min(max(nodeHint, 32), 8192)
		overflowCap = min(max(initCap/4, 64), 2048)
	}
	b.nodes = makeSlab[Node](initCap, overflowCap, 8192)
	b.slots = makeSlab[Slot](initCap, overflowCap, 8192)
	b.inlines = makeSlab[Inline](initCap, overflowCap, 8192)
	b.runs = makeSlab[run](initCap, overflowCap, 8192)
	b.ptrs = makeSlab[*Node](min(initCap, 2048), min(max(overflowCap, 64), 1024), 4096)
	b.fields = makeSlab[Field](min(initCap, 256), 256, 2048)
}

func (b *Builder) ensureLive() {
	if b.sealed {
		panic("doc: Builder used after BuildSnapshot")
	}
	if b.serial == 0 {
		b.init(0)
	}
}

func (b *Builder) clearSlabs() {
	b.nodes = slab[Node]{}
	b.slots = slab[Slot]{}
	b.inlines = slab[Inline]{}
	b.runs = slab[run]{}
	b.ptrs = slab[*Node]{}
	b.fields = slab[Field]{}
	b.prov = nil
}

// Attrs builds canonical attributes for kind from fields in any order, dropping
// fields equal to their schema default and slab-allocating the backing slice.
// A later field with the same number replaces an earlier one.
func (b *Builder) Attrs(schema *Schema, kind Kind, fields ...Field) Attrs {
	b.ensureLive()
	if len(fields) == 0 {
		return Attrs{}
	}
	var specFields []FieldSpec
	if schema != nil {
		if spec, ok := schema.Kind(kind); ok {
			specFields = spec.Fields
		}
	}
	return b.buildAttrs(specFields, fields)
}

// MakeAttrs builds sorted attributes from fields in any order, slab-allocating
// the backing slice without dropping defaults. A later field with the same
// number replaces an earlier one.
func (b *Builder) MakeAttrs(fields ...Field) Attrs {
	b.ensureLive()
	if len(fields) == 0 {
		return Attrs{}
	}
	return b.buildAttrs(nil, fields)
}

func (b *Builder) buildAttrs(specFields []FieldSpec, fields []Field) Attrs {
	switch len(fields) {
	case 1:
		f0 := fields[0]
		if len(specFields) > 0 && isDefaultField(specFields, f0) {
			return Attrs{}
		}
		dst := b.fields.allocSlice(1)
		dst[0] = f0
		return Attrs{fields: dst}
	case 2:
		f0, f1 := fields[0], fields[1]
		if f0.Num == f1.Num {
			if len(specFields) > 0 && isDefaultField(specFields, f1) {
				return Attrs{}
			}
			dst := b.fields.allocSlice(1)
			dst[0] = f1
			return Attrs{fields: dst}
		}
		if f0.Num > f1.Num {
			f0, f1 = f1, f0
		}
		d0 := len(specFields) > 0 && isDefaultField(specFields, f0)
		d1 := len(specFields) > 0 && isDefaultField(specFields, f1)
		switch {
		case d0 && d1:
			return Attrs{}
		case d0:
			dst := b.fields.allocSlice(1)
			dst[0] = f1
			return Attrs{fields: dst}
		case d1:
			dst := b.fields.allocSlice(1)
			dst[0] = f0
			return Attrs{fields: dst}
		default:
			dst := b.fields.allocSlice(2)
			dst[0], dst[1] = f0, f1
			return Attrs{fields: dst}
		}
	}
	var stackBuf [8]Field
	var tmp []Field
	if len(fields) <= len(stackBuf) {
		tmp = stackBuf[:0]
	} else {
		tmp = make([]Field, 0, len(fields))
	}
	for _, f := range fields {
		i, ok := slices.BinarySearchFunc(tmp, f.Num, func(x Field, n uint16) int { return int(x.Num) - int(n) })
		if ok {
			tmp[i] = f
		} else {
			tmp = slices.Insert(tmp, i, f)
		}
	}
	if len(specFields) > 0 {
		w := 0
		for _, f := range tmp {
			if !isDefaultField(specFields, f) {
				tmp[w] = f
				w++
			}
		}
		tmp = tmp[:w]
	}
	if len(tmp) == 0 {
		return Attrs{}
	}
	dst := b.fields.allocSlice(len(tmp))
	copy(dst, tmp)
	return Attrs{fields: dst}
}

// TextInline returns an immutable *Inline holding a single text run with marks.
// Empty text returns the shared empty inline. Zero string copy; slab-allocates
// Inline and its run.
func (b *Builder) TextInline(text string, marks *MarkSet) *Inline {
	b.ensureLive()
	if text == "" {
		return emptyInline
	}
	in := b.inlines.allocOne()
	runs := b.runs.allocSlice(1)
	runs[0] = run{n: len(text), marks: marks}
	*in = Inline{text: text, runs: runs, size: len(text)}
	return in
}

// TextSlot returns an inline Slot holding a single text run with marks.
func (b *Builder) TextSlot(text string, marks *MarkSet) Slot {
	return Slot{inline: true, content: b.TextInline(text, marks)}
}

// Inline builds an immutable *Inline from items using slab-allocated Inline and
// runs. Empty text items are dropped and adjacent text items with identical
// marks are coalesced. Single-text-item inlines reuse the string without copy.
func (b *Builder) Inline(items []Item) *Inline {
	b.ensureLive()
	if len(items) == 0 {
		return emptyInline
	}
	if len(items) == 1 && items[0].Node == nil {
		return b.TextInline(items[0].Text, items[0].Marks)
	}
	totalText := 0
	runCount := 0
	nodeCount := 0
	singleTextIdx := -1
	var prevText bool
	var prevMarks *MarkSet
	for i, it := range items {
		if it.Node != nil {
			runCount++
			nodeCount++
			prevText = false
			continue
		}
		if len(it.Text) == 0 {
			continue
		}
		totalText += len(it.Text)
		if prevText && prevMarks == it.Marks {
			continue
		}
		runCount++
		singleTextIdx = i
		prevText = true
		prevMarks = it.Marks
	}
	if runCount == 0 {
		return emptyInline
	}
	if runCount == 1 && nodeCount == 0 && singleTextIdx >= 0 && len(items[singleTextIdx].Text) == totalText {
		it := items[singleTextIdx]
		return b.TextInline(it.Text, it.Marks)
	}
	var sb strings.Builder
	if totalText > 0 {
		sb.Grow(totalText)
	}
	runs := b.runs.allocSlice(runCount)
	w := 0
	size := 0
	for _, it := range items {
		if it.Node != nil {
			runs[w] = run{n: 1, node: it.Node}
			w++
			size++
			continue
		}
		if len(it.Text) == 0 {
			continue
		}
		sb.WriteString(it.Text)
		size += len(it.Text)
		if w > 0 && runs[w-1].node == nil && runs[w-1].marks == it.Marks {
			runs[w-1].n += len(it.Text)
			continue
		}
		runs[w] = run{n: len(it.Text), marks: it.Marks}
		w++
	}
	in := b.inlines.allocOne()
	*in = Inline{text: sb.String(), runs: runs[:w:w], size: size}
	return in
}

// InlineSlot returns an inline Slot built from items.
func (b *Builder) InlineSlot(items []Item) Slot {
	return Slot{inline: true, content: b.Inline(items)}
}

// BlockSlot returns a block Slot holding a private copy of children. Callers
// may safely mutate or reuse the children slice afterwards.
func (b *Builder) BlockSlot(children []*Node) Slot {
	b.ensureLive()
	if len(children) == 0 {
		return Slot{}
	}
	if len(children) <= chunkAt {
		dst := b.ptrs.allocSlice(len(children))
		copy(dst, children)
		return Slot{children: dst}
	}
	dst := make([]*Node, len(children))
	copy(dst, children)
	return Slot{big: chunkNodes(dst, 0)}
}

// Node allocates a new unshared *Node from the builder's slabs.
func (b *Builder) Node(id ID, kind Kind, attrs Attrs, slots ...Slot) *Node {
	return b.NodeWithOrd(id, kind, attrs, "", slots...)
}

// NodeWithOrd allocates a new unshared *Node with an explicit order key.
func (b *Builder) NodeWithOrd(id ID, kind Kind, attrs Attrs, ord string, slots ...Slot) *Node {
	b.ensureLive()
	n := b.nodes.allocOne()
	b.nodeCount++
	var sl []Slot
	if len(slots) > 0 {
		sl = b.slots.allocSlice(len(slots))
		copy(sl, slots)
	}
	*n = Node{id: id, kind: kind, buildOwner: b.serial, attrs: attrs, slots: sl, ord: ord}
	return n
}

// SetOrd sets ord on n in place when n is an unshared node created by this
// builder before BuildSnapshot; otherwise it returns a cloned node with ord
// set so published or foreign nodes are never mutated.
func (b *Builder) SetOrd(n *Node, ord string) *Node {
	if !b.sealed && b.serial != 0 && n.buildOwner == b.serial {
		n.ord = ord
		return n
	}
	c := n.clone()
	c.ord = ord
	return c
}

// AssignOrds assigns evenly spaced order keys to nodes in place for unshared
// nodes created by this builder (cloning any foreign or published node so
// immutability is never violated).
func (b *Builder) AssignOrds(nodes []*Node) {
	if len(nodes) == 0 {
		return
	}
	canMut := !b.sealed && b.serial != 0
	serial := b.serial
	spreadOrdsEach(len(nodes), func(i int, key string) {
		n := nodes[i]
		if canMut && n.buildOwner == serial {
			n.ord = key
			return
		}
		c := n.clone()
		c.ord = key
		nodes[i] = c
	})
}

// AddProv records a detached provenance entry to be attached when BuildSnapshot
// publishes the snapshot.
func (b *Builder) AddProv(id ID, p Provenance) {
	b.ensureLive()
	if b.prov == nil && b.hint > 0 {
		b.prov = make([]ProvEntry, 0, b.hint)
	}
	b.prov = append(b.prov, ProvEntry{ID: id, Prov: p})
}

// BuildSnapshot validates and indexes root (preserving every validation check
// of NewSnapshot) and attaches sf and provenance entries (both recorded via
// AddProv and passed in provEntries) in a single bulk pass using slab-backed
// HAMT tries. After BuildSnapshot returns, b is sealed and all produced nodes
// are immutable.
func (b *Builder) BuildSnapshot(schema *Schema, marks *Interner, root *Node, seed uint64, sf *SourceFile, provEntries []ProvEntry) (*Snapshot, error) {
	if b.sealed {
		panic("doc: Builder.BuildSnapshot called twice")
	}
	recorded := b.prov
	hint := b.nodeCount
	b.sealed = true
	defer b.clearSlabs()

	if root == nil || root.kind != schema.Root() {
		return nil, fmt.Errorf("%w: the root is not a %s", ErrInvalid, schema.KindName(schema.Root()))
	}

	entries := make([]trieKV[entry], 0, max(hint, 16))
	var err error
	var visit func(n *Node, parent ID, slot int, isRoot bool)
	visit = func(n *Node, parent ID, slot int, isRoot bool) {
		if err != nil {
			return
		}
		if n.buildOwner != 0 {
			n.buildOwner = 0
		}
		if n.id == 0 {
			err = fmt.Errorf("%w: a %s has no id", ErrInvalid, schema.KindName(n.kind))
			return
		}
		if verr := validateNode(schema, marks, n); verr != nil {
			err = verr
			return
		}
		entries = append(entries, trieKV[entry]{
			key:   n.id,
			value: entry{node: n, parent: parent, slot: slot, root: isRoot},
		})
		for i, sl := range n.slots {
			if sl.inline {
				for _, r := range sl.Content().runs {
					if r.node != nil {
						visit(r.node, n.id, i, false)
						if err != nil {
							return
						}
					}
				}
				continue
			}
			prev := ""
			if sl.big == nil {
				for j, child := range sl.children {
					if child.ord == "" || (j > 0 && prev >= child.ord) {
						err = fmt.Errorf("%w: the children of %s are out of order", ErrInvalid, n.id)
						return
					}
					prev = child.ord
					visit(child, n.id, i, false)
					if err != nil {
						return
					}
				}
				continue
			}
			j := 0
			for _, ch := range sl.big.chunks {
				for _, child := range ch.nodes {
					if child.ord == "" || (j > 0 && prev >= child.ord) {
						err = fmt.Errorf("%w: the children of %s are out of order", ErrInvalid, n.id)
						return
					}
					prev = child.ord
					visit(child, n.id, i, false)
					if err != nil {
						return
					}
					j++
				}
			}
		}
	}
	visit(root, 0, 0, true)
	if err != nil {
		return nil, err
	}

	index, dupID, hasDup := buildTrie(entries, true)
	if hasDup {
		return nil, fmt.Errorf("%w: id %s is used twice", ErrInvalid, dupID)
	}

	var pt *trie[Provenance]
	if totalProv := len(recorded) + len(provEntries); totalProv > 0 {
		pt = buildProvTrie(recorded, provEntries)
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

// --- Slab-backed top-down indexed radix HAMT builder ----------------------

type trieKV[V any] struct {
	key   ID
	value V
}

type keyIdx struct {
	key ID
	idx uint32
}

type trieBuilder[V any] struct {
	nodes     slab[trie[V]]
	slots     slab[trieSlot[V]]
	valAt     func(idx uint32) V
	rejectDup bool
}

// buildTrie constructs a canonical immutable HAMT from items using top-down
// 5-bit radix partitioning over compact 16-byte (key, idx) pairs and
// slab-allocated trie nodes and exact-cap slot slices. Values are copied once
// straight into their final leaf slot; items is never mutated.
func buildTrie[V any](items []trieKV[V], rejectDup bool) (*trie[V], ID, bool) {
	if len(items) == 0 {
		return nil, 0, false
	}
	buf := make([]keyIdx, 2*len(items))
	src, dst := buf[:len(items)], buf[len(items):]
	for i, it := range items {
		src[i] = keyIdx{key: it.key, idx: uint32(i)}
	}
	return buildTrieIndexed(src, dst, rejectDup, func(idx uint32) V { return items[idx].value })
}

func buildProvTrie(recorded, extra []ProvEntry) *trie[Provenance] {
	n := len(recorded) + len(extra)
	if n == 0 {
		return nil
	}
	buf := make([]keyIdx, 2*n)
	src, dst := buf[:n], buf[n:]
	for i, pe := range recorded {
		src[i] = keyIdx{key: pe.ID, idx: uint32(i)}
	}
	base := uint32(len(recorded))
	for i, pe := range extra {
		src[len(recorded)+i] = keyIdx{key: pe.ID, idx: base + uint32(i)}
	}
	pt, _, _ := buildTrieIndexed(src, dst, false, func(idx uint32) Provenance {
		if idx < base {
			return recorded[idx].Prov
		}
		return extra[idx-base].Prov
	})
	return pt
}

func buildTrieIndexed[V any](src, dst []keyIdx, rejectDup bool, valAt func(uint32) V) (*trie[V], ID, bool) {
	n := len(src)
	nodeInit := min(max(n/16, 16), 2048)
	slotInit := min(max(n+n/16+16, 32), 8192)
	tb := trieBuilder[V]{
		nodes:     makeSlab[trie[V]](nodeInit, 256, 4096),
		slots:     makeSlab[trieSlot[V]](slotInit, 1024, 8192),
		valAt:     valAt,
		rejectDup: rejectDup,
	}
	slot, _, dup, hasDup := tb.buildSlot(src, dst, 0)
	if hasDup {
		return nil, dup, true
	}
	if slot.leaf {
		t := tb.nodes.allocOne()
		sl := tb.slots.allocSlice(1)
		sl[0] = slot
		b := uint64(slot.key) & 31
		*t = trie[V]{bitmap: uint32(1) << b, slots: sl, size: 1}
		return t, 0, false
	}
	return slot.sub, 0, false
}

func (tb *trieBuilder[V]) buildSlot(src, dst []keyIdx, shift uint) (trieSlot[V], int, ID, bool) {
	if len(src) == 1 {
		ki := src[0]
		return trieSlot[V]{key: ki.key, value: tb.valAt(ki.idx), leaf: true}, 1, 0, false
	}
	if len(src) == 2 && src[0].key == src[1].key {
		if tb.rejectDup {
			return trieSlot[V]{}, 0, src[0].key, true
		}
		ki := src[1]
		return trieSlot[V]{key: ki.key, value: tb.valAt(ki.idx), leaf: true}, 1, 0, false
	}
	if shift >= 65 {
		if tb.rejectDup {
			return trieSlot[V]{}, 0, src[0].key, true
		}
		ki := src[len(src)-1]
		return trieSlot[V]{key: ki.key, value: tb.valAt(ki.idx), leaf: true}, 1, 0, false
	}

	var counts [32]int
	var bitmap uint32
	for _, ki := range src {
		b := (uint64(ki.key) >> shift) & 31
		counts[b]++
		bitmap |= uint32(1) << b
	}

	k := bits.OnesCount32(bitmap)
	if k == 1 {
		child, childSize, dup, hasDup := tb.buildSlot(src, dst, shift+trieBits)
		if hasDup {
			return trieSlot[V]{}, 0, dup, true
		}
		if child.leaf {
			return child, 1, 0, false
		}
		t := tb.nodes.allocOne()
		sl := tb.slots.allocSlice(1)
		sl[0] = child
		*t = trie[V]{bitmap: bitmap, slots: sl, size: childSize}
		return trieSlot[V]{sub: t}, childSize, 0, false
	}

	var starts, pos [32]int
	off := 0
	for rem := bitmap; rem != 0; rem &= rem - 1 {
		b := bits.TrailingZeros32(rem)
		starts[b] = off
		pos[b] = off
		off += counts[b]
	}
	for _, ki := range src {
		b := (uint64(ki.key) >> shift) & 31
		dst[pos[b]] = ki
		pos[b]++
	}

	t := tb.nodes.allocOne()
	sl := tb.slots.allocSlice(k)
	totalSize := 0
	slotIdx := 0
	for rem := bitmap; rem != 0; rem &= rem - 1 {
		b := bits.TrailingZeros32(rem)
		lo, hi := starts[b], pos[b]
		if hi-lo == 1 {
			ki := dst[lo]
			sl[slotIdx] = trieSlot[V]{key: ki.key, value: tb.valAt(ki.idx), leaf: true}
			totalSize++
		} else {
			child, childSize, dup, hasDup := tb.buildSlot(dst[lo:hi], src[lo:hi], shift+trieBits)
			if hasDup {
				return trieSlot[V]{}, 0, dup, true
			}
			sl[slotIdx] = child
			totalSize += childSize
		}
		slotIdx++
	}
	*t = trie[V]{bitmap: bitmap, slots: sl, size: totalSize}
	return trieSlot[V]{sub: t}, totalSize, 0, false
}
