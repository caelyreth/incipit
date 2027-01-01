package engine

import (
	"slices"
	"time"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Reconcile diffs newParsed against oldSnap and applies the minimal sequence of
// operations to tx so unchanged blocks keep their exact *doc.Node pointers and
// session doc.IDs, modified text blocks receive minimal inline text diffs, and
// newly inserted nodes have their marks re-interned into tx.Marks().
//
// It returns idMap mapping node IDs in newParsed to their corresponding session
// node IDs in tx (used to attach newParsed's detached provenance onto the
// reconciled snapshot).
func Reconcile(tx *doc.Tx, oldSnap, newParsed *doc.Snapshot) (map[doc.ID]doc.ID, error) {
	if oldSnap == nil || newParsed == nil {
		return nil, nil
	}
	idMap := map[doc.ID]doc.ID{
		newParsed.Root().ID(): oldSnap.Root().ID(),
	}
	oldRoot := oldSnap.Root()
	newRoot := newParsed.Root()
	if err := reconcileBlockSlot(tx, oldRoot.ID(), 0, oldRoot.Slot(0).Children(), newRoot.Slot(0).Children(), idMap); err != nil {
		return nil, err
	}
	return idMap, nil
}

// ApplyExternal reconciles an externally parsed snapshot (for example, after an
// external disk edit or git pull) into the engine as a single synthetic
// doc.OriginExternal transaction. Unchanged blocks retain their exact *doc.Node
// pointers and session IDs (keeping policy.Store and Presenter caches warm),
// open views map their selections cleanly, and user Cmd+Z rebases cleanly over
// the external edit without silently reverting it.
func (e *Engine) ApplyExternal(newParsed *doc.Snapshot, at time.Time) (*Published, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if newParsed == nil {
		return nil, nil
	}

	// Capture pre-change stop snapshots for every open view.
	preNotes := make(map[uint64]noted, len(e.views))
	for id, v := range e.views {
		preNotes[id] = e.note(id, e.snap, v)
	}

	tx := e.snap.Begin(doc.Origin{Class: doc.OriginExternal, Phase: doc.PhaseHandler})
	idMap, err := Reconcile(tx, e.snap, newParsed)
	if err != nil {
		return nil, err
	}

	allSteps := tx.Steps()
	changed := len(allSteps) > 0
	var next *doc.Snapshot
	if changed {
		next, err = tx.Commit()
		if err != nil {
			return nil, err
		}
	} else {
		next = e.snap
	}

	// Reattach detached provenance from newParsed onto preserved session IDs.
	if newParsed.SourceFile() != nil {
		entries := map[doc.ID]doc.Provenance{}
		for newID, sessionID := range idMap {
			if prov, ok := newParsed.Provenance(newID); ok {
				entries[sessionID] = prov
			}
		}
		next = next.WithProvenance(newParsed.SourceFile(), entries)
	}

	var records []doc.Record
	seq := e.seq
	if changed {
		seq++
		records = slices.Clone(tx.Journal().Records)
		entry := doc.NewEntry(allSteps, doc.OriginExternal, 0, doc.Selection{}, doc.Selection{}, at)
		e.history = e.history.Push(entry, false)
		e.groupOpen = false

		steps := doc.Steps(allSteps)
		for id, v := range e.views {
			carry := e.carry(id, preNotes[id], next, v, steps)
			v.Annotations = v.Annotations.Map(carry)
			v.Pending = v.Pending.Map(carry)
			v.Selection = doc.MapSelection(steps, v.Selection, carry)
			v.Selection = e.settleSelection(id, next, v)
			mapComposition(v, steps)
			v.Annotations = v.Annotations.Settle(policy.Settlement{
				Tx: seq, Edited: true, Head: headCaret(next, v.Selection), Selection: v.Selection,
				Composing: v.Composition != nil, Now: at, Kinds: e.prog.HasAnnotationKind,
			})
			v.Pending = v.Pending.Settle(seq, headCaret(next, v.Selection))
			v.Annotations = v.Annotations.Drop(func(a policy.Annotation) bool { return !e.prog.CheckAnnotation(next, a) })
		}
		clear(e.offers)
		clear(e.guidesMemo)
		e.seq = seq
		e.version++
		e.store.Sweep(16)
	}

	e.snap = next
	if changed {
		for id, v := range e.views {
			e.syncViewObservers(id, e.snap, v)
		}
	}

	pub := &Published{
		Seq:      e.seq,
		Snapshot: next,
		Views:    make(map[uint64]policy.View, len(e.views)),
		CanUndo:  e.history.CanUndo(doc.OriginCommand),
		CanRedo:  e.history.CanRedo(doc.OriginCommand),
		Records:  records,
		Changed:  changed,
	}
	for id, v := range e.views {
		pub.Views[id] = *v
	}
	return pub, nil
}

// --- Patience / LCS Block Diff & Recursive Reconciliation ----------------

type blockMatch struct {
	oldIdx int
	newIdx int
}

// reconcileBlockSlot reconciles parent.Slot(slot) from oldKids to newKids.
func reconcileBlockSlot(tx *doc.Tx, parent doc.ID, slot int, oldKids, newKids []*doc.Node, idMap map[doc.ID]doc.ID) error {
	matches := matchBlocks(oldKids, newKids)
	// Sentinel at end to flush trailing gap uniformly.
	matches = append(matches, blockMatch{oldIdx: len(oldKids), newIdx: len(newKids)})

	oldPos, newPos := 0, 0
	// curIdx tracks the live child index inside parent.Slot(slot) as we edit.
	curIdx := 0
	for _, m := range matches {
		if oldPos < m.oldIdx || newPos < m.newIdx {
			var err error
			curIdx, err = reconcileGap(tx, parent, slot, curIdx, oldKids[oldPos:m.oldIdx], newKids[newPos:m.newIdx], idMap)
			if err != nil {
				return err
			}
		}
		if m.oldIdx < len(oldKids) && m.newIdx < len(newKids) {
			// Exact structural match: zero edits, preserve exact *doc.Node pointer and IDs!
			mapSubtreeIDs(oldKids[m.oldIdx], newKids[m.newIdx], idMap)
			curIdx++
		}
		oldPos = m.oldIdx + 1
		newPos = m.newIdx + 1
	}
	return nil
}

func reconcileGap(tx *doc.Tx, parent doc.ID, slot, startIdx int, oldGap, newGap []*doc.Node, idMap map[doc.ID]doc.ID) (int, error) {
	shared := min(len(oldGap), len(newGap))
	idx := startIdx
	for i := range shared {
		oldB, newB := oldGap[i], newGap[i]
		if canReconcileInPlace(tx.Schema(), oldB, newB) {
			if err := reconcileNodeInPlace(tx, oldB, newB, idMap); err != nil {
				return 0, err
			}
			idx++
			continue
		}
		// Different kinds or non-in-place complex object: replace at idx.
		if err := tx.Apply(doc.Remove{IDs: []doc.ID{oldB.ID()}}); err != nil {
			return 0, err
		}
		fresh := reinternNode(tx.Marks(), newB)
		if err := tx.Apply(doc.Insert{Parent: parent, Slot: slot, Index: idx, Nodes: []*doc.Node{fresh}}); err != nil {
			return 0, err
		}
		if pn, ok := tx.Node(parent); ok {
			mapSubtreeIDs(pn.Slot(slot).Child(idx), newB, idMap)
		}
		idx++
	}
	if len(oldGap) > shared {
		ids := make([]doc.ID, len(oldGap)-shared)
		for i, b := range oldGap[shared:] {
			ids[i] = b.ID()
		}
		if err := tx.Apply(doc.Remove{IDs: ids}); err != nil {
			return 0, err
		}
	}
	if len(newGap) > shared {
		extras := newGap[shared:]
		fresh := make([]*doc.Node, len(extras))
		for i, b := range extras {
			fresh[i] = reinternNode(tx.Marks(), b)
		}
		if err := tx.Apply(doc.Insert{Parent: parent, Slot: slot, Index: idx, Nodes: fresh}); err != nil {
			return 0, err
		}
		if pn, ok := tx.Node(parent); ok {
			for i, b := range extras {
				mapSubtreeIDs(pn.Slot(slot).Child(idx+i), b, idMap)
			}
		}
		idx += len(extras)
	}
	return idx, nil
}

func canReconcileInPlace(s *doc.Schema, oldB, newB *doc.Node) bool {
	if oldB.Kind() != newB.Kind() || oldB.NumSlots() != newB.NumSlots() {
		return false
	}
	// Complex block objects with custom subtree Check (like Table) replace cleanly
	// as a unit if their structure changed.
	if spec, ok := s.Kind(oldB.Kind()); ok && spec.Check != nil {
		return false
	}
	return true
}

func reconcileNodeInPlace(tx *doc.Tx, oldB, newB *doc.Node, idMap map[doc.ID]doc.ID) error {
	idMap[newB.ID()] = oldB.ID()
	if !oldB.Attrs().Equal(newB.Attrs()) {
		if err := tx.Apply(doc.SetNode{ID: oldB.ID(), Kind: newB.Kind(), Attrs: newB.Attrs()}); err != nil {
			return err
		}
	}
	for s := 0; s < oldB.NumSlots(); s++ {
		os, ns := oldB.Slot(s), newB.Slot(s)
		if os.IsInline() {
			if err := diffInlineSlot(tx, doc.SlotRef{Node: oldB.ID(), Slot: s}, os.Content(), ns.Content(), idMap); err != nil {
				return err
			}
		} else {
			if err := reconcileBlockSlot(tx, oldB.ID(), s, os.Children(), ns.Children(), idMap); err != nil {
				return err
			}
		}
	}
	return nil
}

// diffInlineSlot computes a minimal UTF-8-aligned common-prefix/suffix
// doc.EditText diff between oldIn and newIn, preserving unaffected inline
// prefix/suffix offsets (and caret positions) and re-interning new marks.
func diffInlineSlot(tx *doc.Tx, ref doc.SlotRef, oldIn, newIn *doc.Inline, idMap map[doc.ID]doc.ID) error {
	if sameInline(oldIn, newIn) {
		mapInlineNodeIDs(oldIn, newIn, idMap)
		return nil
	}
	oldFlat, newFlat := oldIn.Flat(), newIn.Flat()
	minLen := min(len(oldFlat), len(newFlat))

	// Maximal common prefix where both text bytes and item marks/inline nodes match.
	pre := 0
	for pre < minLen {
		oi, os, ok1 := oldIn.ItemAt(pre)
		ni, ns, ok2 := newIn.ItemAt(pre)
		if !ok1 || !ok2 {
			break
		}
		if oi.Node != nil || ni.Node != nil {
			if oi.Node != nil && ni.Node != nil && sameNode(oi.Node, ni.Node) {
				mapSubtreeIDs(oi.Node, ni.Node, idMap)
				pre++
				continue
			}
			break
		}
		if !sameMarkSet(oi.Marks, ni.Marks) {
			break
		}
		oRem := oi.Text[pre-os:]
		nRem := ni.Text[pre-ns:]
		step := min(len(oRem), len(nRem))
		j := 0
		for j < step && oRem[j] == nRem[j] {
			j++
		}
		pre += j
		if j < step {
			break
		}
	}
	// Back up pre to a UTF-8 rune boundary so we never split a multi-byte rune.
	for pre > 0 && pre < len(oldFlat) && !utf8.RuneStart(oldFlat[pre]) {
		pre--
	}

	// Maximal common suffix without overlapping pre.
	suf := 0
	maxSuf := minLen - pre
	for suf < maxSuf {
		oOff := len(oldFlat) - 1 - suf
		nOff := len(newFlat) - 1 - suf
		oi, os, ok1 := oldIn.ItemAt(oOff)
		ni, ns, ok2 := newIn.ItemAt(nOff)
		if !ok1 || !ok2 {
			break
		}
		if oi.Node != nil || ni.Node != nil {
			if oi.Node != nil && ni.Node != nil && sameNode(oi.Node, ni.Node) {
				mapSubtreeIDs(oi.Node, ni.Node, idMap)
				suf++
				continue
			}
			break
		}
		if !sameMarkSet(oi.Marks, ni.Marks) {
			break
		}
		if oi.Text[oOff-os] != ni.Text[nOff-ns] {
			break
		}
		suf++
	}
	// Shrink suf to a UTF-8 rune boundary.
	for suf > 0 && !utf8.RuneStart(oldFlat[len(oldFlat)-suf]) {
		suf--
	}

	newMid := newIn.Slice(pre, len(newFlat)-suf)
	items := make([]doc.Item, len(newMid))
	for i, it := range newMid {
		items[i] = reinternItem(tx.Marks(), it)
	}
	if err := tx.Apply(doc.EditText{
		At:    ref,
		From:  pre,
		To:    len(oldFlat) - suf,
		Items: items,
	}); err != nil {
		return err
	}
	// Map newly inserted inline nodes in [pre, len(newFlat)-suf) to their session IDs.
	if n, ok := tx.Node(ref.Node); ok && ref.Slot < n.NumSlots() {
		updated := n.Slot(ref.Slot).Content()
		newMidStart := pre
		newMidEnd := len(newFlat) - suf
		if newMidStart < newMidEnd {
			uSlice := updated.Slice(newMidStart, newMidEnd)
			if len(uSlice) == len(newMid) {
				for i := range uSlice {
					if uSlice[i].Node != nil && newMid[i].Node != nil {
						mapSubtreeIDs(uSlice[i].Node, newMid[i].Node, idMap)
					}
				}
			}
		}
	}
	return nil
}

// matchBlocks runs Patience matching (unique structural digests first) followed
// by standard LCS on gaps between anchors, returning strictly increasing pairs
// of structurally equal nodes.
func matchBlocks(oldKids, newKids []*doc.Node) []blockMatch {
	if len(oldKids) == 0 || len(newKids) == 0 {
		return nil
	}
	oldHash := make([]uint64, len(oldKids))
	for i, n := range oldKids {
		oldHash[i] = nodeDigest(n)
	}
	newHash := make([]uint64, len(newKids))
	for i, n := range newKids {
		newHash[i] = nodeDigest(n)
	}
	var out []blockMatch
	matchRange(oldKids, newKids, oldHash, newHash, 0, len(oldKids), 0, len(newKids), &out)
	return out
}

func matchRange(oldKids, newKids []*doc.Node, oldHash, newHash []uint64, oLo, oHi, nLo, nHi int, out *[]blockMatch) {
	// Trim matching prefix.
	for oLo < oHi && nLo < nHi && oldHash[oLo] == newHash[nLo] && sameNode(oldKids[oLo], newKids[nLo]) {
		*out = append(*out, blockMatch{oldIdx: oLo, newIdx: nLo})
		oLo++
		nLo++
	}
	// Trim matching suffix (collected in reverse, appended at the end).
	var tail []blockMatch
	for oLo < oHi && nLo < nHi && oldHash[oHi-1] == newHash[nHi-1] && sameNode(oldKids[oHi-1], newKids[nHi-1]) {
		oHi--
		nHi--
		tail = append(tail, blockMatch{oldIdx: oHi, newIdx: nHi})
	}
	if oLo < oHi && nLo < nHi {
		anchors := patienceAnchors(oldKids, newKids, oldHash, newHash, oLo, oHi, nLo, nHi)
		if len(anchors) > 0 {
			oCur, nCur := oLo, nLo
			for _, a := range anchors {
				matchRange(oldKids, newKids, oldHash, newHash, oCur, a.oldIdx, nCur, a.newIdx, out)
				*out = append(*out, a)
				oCur, nCur = a.oldIdx+1, a.newIdx+1
			}
			matchRange(oldKids, newKids, oldHash, newHash, oCur, oHi, nCur, nHi, out)
		} else {
			// Fallback LCS on small non-unique gaps.
			lcsMatch(oldKids, newKids, oldHash, newHash, oLo, oHi, nLo, nHi, out)
		}
	}
	for i := len(tail) - 1; i >= 0; i-- {
		*out = append(*out, tail[i])
	}
}

func patienceAnchors(oldKids, newKids []*doc.Node, oldHash, newHash []uint64, oLo, oHi, nLo, nHi int) []blockMatch {
	oldCount := make(map[uint64]int, oHi-oLo)
	oldPos := make(map[uint64]int, oHi-oLo)
	for i := oLo; i < oHi; i++ {
		h := oldHash[i]
		oldCount[h]++
		oldPos[h] = i
	}
	newCount := make(map[uint64]int, nHi-nLo)
	for j := nLo; j < nHi; j++ {
		newCount[newHash[j]]++
	}
	type pair struct{ o, n int }
	var cands []pair
	for j := nLo; j < nHi; j++ {
		h := newHash[j]
		if oldCount[h] == 1 && newCount[h] == 1 {
			oi := oldPos[h]
			if sameNode(oldKids[oi], newKids[j]) {
				cands = append(cands, pair{o: oi, n: j})
			}
		}
	}
	if len(cands) == 0 {
		return nil
	}
	// Longest increasing subsequence on cands[k].o (since cands is sorted by n).
	tails := make([]int, 0, len(cands))
	prev := make([]int, len(cands))
	for i, c := range cands {
		pos, _ := slices.BinarySearchFunc(tails, c.o, func(idx, target int) int {
			return cands[idx].o - target
		})
		if pos > 0 {
			prev[i] = tails[pos-1]
		} else {
			prev[i] = -1
		}
		if pos == len(tails) {
			tails = append(tails, i)
		} else {
			tails[pos] = i
		}
	}
	res := make([]blockMatch, len(tails))
	cur := tails[len(tails)-1]
	for k := len(res) - 1; k >= 0; k-- {
		res[k] = blockMatch{oldIdx: cands[cur].o, newIdx: cands[cur].n}
		cur = prev[cur]
	}
	return res
}

func lcsMatch(oldKids, newKids []*doc.Node, oldHash, newHash []uint64, oLo, oHi, nLo, nHi int, out *[]blockMatch) {
	m, n := oHi-oLo, nHi-nLo
	// Guard memory/time on very large non-unique gaps.
	if m*n > 256*256 {
		return
	}
	dp := make([]int, (m+1)*(n+1))
	stride := n + 1
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if oldHash[oLo+i] == newHash[nLo+j] && sameNode(oldKids[oLo+i], newKids[nLo+j]) {
				dp[i*stride+j] = dp[(i+1)*stride+(j+1)] + 1
			} else {
				dp[i*stride+j] = max(dp[(i+1)*stride+j], dp[i*stride+(j+1)])
			}
		}
	}
	i, j := 0, 0
	for i < m && j < n {
		if oldHash[oLo+i] == newHash[nLo+j] && sameNode(oldKids[oLo+i], newKids[nLo+j]) {
			*out = append(*out, blockMatch{oldIdx: oLo + i, newIdx: nLo + j})
			i++
			j++
		} else if dp[(i+1)*stride+j] >= dp[i*stride+(j+1)] {
			i++
		} else {
			j++
		}
	}
}

// --- Structural Equality, Digest, ID Mapping & Re-Interning --------------

func mapSubtreeIDs(oldN, newN *doc.Node, idMap map[doc.ID]doc.ID) {
	if oldN == nil || newN == nil {
		return
	}
	idMap[newN.ID()] = oldN.ID()
	slots := min(oldN.NumSlots(), newN.NumSlots())
	for s := range slots {
		os, ns := oldN.Slot(s), newN.Slot(s)
		if os.IsInline() && ns.IsInline() {
			mapInlineNodeIDs(os.Content(), ns.Content(), idMap)
		} else if !os.IsInline() && !ns.IsInline() {
			oc, nc := os.Children(), ns.Children()
			for i := range min(len(oc), len(nc)) {
				mapSubtreeIDs(oc[i], nc[i], idMap)
			}
		}
	}
}

func mapInlineNodeIDs(oldIn, newIn *doc.Inline, idMap map[doc.ID]doc.ID) {
	if oldIn == nil || newIn == nil || oldIn.Len() == len(oldIn.Text()) || newIn.Len() == len(newIn.Text()) {
		return
	}
	var oldNodes, newNodes []*doc.Node
	oldIn.Nodes(func(_ int, n *doc.Node) bool { oldNodes = append(oldNodes, n); return true })
	newIn.Nodes(func(_ int, n *doc.Node) bool { newNodes = append(newNodes, n); return true })
	for i := range min(len(oldNodes), len(newNodes)) {
		mapSubtreeIDs(oldNodes[i], newNodes[i], idMap)
	}
}

func reinternItem(marks *doc.Interner, it doc.Item) doc.Item {
	if it.Node != nil {
		return doc.NodeItem(reinternNode(marks, it.Node))
	}
	var ms *doc.MarkSet
	if it.Marks != nil && !it.Marks.Empty() {
		ms = marks.Intern(it.Marks.Marks())
	}
	return doc.TextItem(it.Text, ms)
}

func reinternNode(marks *doc.Interner, n *doc.Node) *doc.Node {
	if n == nil {
		return nil
	}
	slots := make([]doc.Slot, n.NumSlots())
	for i := 0; i < n.NumSlots(); i++ {
		sl := n.Slot(i)
		if sl.IsInline() {
			in := sl.Content()
			raw := in.Slice(0, in.Len())
			items := make([]doc.Item, len(raw))
			for j, it := range raw {
				items[j] = reinternItem(marks, it)
			}
			slots[i] = doc.InlineSlot(items...)
		} else {
			kids := sl.Children()
			freshKids := make([]*doc.Node, len(kids))
			for j, c := range kids {
				freshKids[j] = reinternNode(marks, c)
			}
			slots[i] = doc.BlockSlot(freshKids...)
		}
	}
	return doc.NewNode(n.Kind(), n.Attrs(), slots...)
}

func sameNode(a, b *doc.Node) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Kind() != b.Kind() || a.NumSlots() != b.NumSlots() || !a.Attrs().Equal(b.Attrs()) {
		return false
	}
	for i := 0; i < a.NumSlots(); i++ {
		sa, sb := a.Slot(i), b.Slot(i)
		if sa.IsInline() != sb.IsInline() {
			return false
		}
		if sa.IsInline() {
			if !sameInline(sa.Content(), sb.Content()) {
				return false
			}
		} else {
			ca, cb := sa.Children(), sb.Children()
			if len(ca) != len(cb) {
				return false
			}
			for j := range ca {
				if !sameNode(ca[j], cb[j]) {
					return false
				}
			}
		}
	}
	return true
}

func sameInline(a, b *doc.Inline) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Len() != b.Len() || a.Flat() != b.Flat() {
		return false
	}
	sa := a.Slice(0, a.Len())
	sb := b.Slice(0, b.Len())
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i].Node != nil || sb[i].Node != nil {
			if !sameNode(sa[i].Node, sb[i].Node) {
				return false
			}
			continue
		}
		if sa[i].Text != sb[i].Text || !sameMarkSet(sa[i].Marks, sb[i].Marks) {
			return false
		}
	}
	return true
}

func sameMarkSet(a, b *doc.MarkSet) bool {
	if a == b {
		return true
	}
	var ma, mb []doc.Mark
	if a != nil {
		ma = a.Marks()
	}
	if b != nil {
		mb = b.Marks()
	}
	if len(ma) != len(mb) {
		return false
	}
	for i := range ma {
		if ma[i].Kind != mb[i].Kind || !ma[i].Attrs.Equal(mb[i].Attrs) {
			return false
		}
	}
	return true
}

func nodeDigest(n *doc.Node) uint64 {
	const (
		offset uint64 = 14695981039346656037
		prime  uint64 = 1099511628211
	)
	h := offset
	mixU64 := func(v uint64) { h = (h ^ v) * prime }
	mixStr := func(s string) {
		mixU64(uint64(len(s)))
		for i := 0; i < len(s); i++ {
			h = (h ^ uint64(s[i])) * prime
		}
	}
	var mixAttrs func(doc.Attrs)
	mixAttrs = func(a doc.Attrs) {
		fs := a.Fields()
		mixU64(uint64(len(fs)))
		for _, f := range fs {
			mixU64(uint64(f.Num))
			mixU64(uint64(f.Value.Kind()))
			switch f.Value.Kind() {
			case doc.ValueInt:
				mixU64(uint64(f.Value.Int()))
			case doc.ValueBool:
				if f.Value.Bool() {
					mixU64(1)
				} else {
					mixU64(0)
				}
			case doc.ValueText:
				mixStr(f.Value.Text())
			case doc.ValueList:
				for _, r := range f.Value.Records() {
					mixAttrs(r)
				}
			case doc.ValueRaw:
				w, raw := f.Value.RawWire()
				mixU64(uint64(w))
				mixStr(raw)
			}
		}
	}
	var walk func(*doc.Node)
	walk = func(cur *doc.Node) {
		if cur == nil {
			mixU64(0)
			return
		}
		mixU64(uint64(cur.Kind()))
		mixAttrs(cur.Attrs())
		mixU64(uint64(cur.NumSlots()))
		for i := 0; i < cur.NumSlots(); i++ {
			sl := cur.Slot(i)
			if sl.IsInline() {
				mixU64(1)
				in := sl.Content()
				in.Each(func(_ int, it doc.Item) bool {
					if it.Node != nil {
						mixU64(2)
						walk(it.Node)
					} else {
						mixU64(3)
						if it.Marks != nil {
							for _, m := range it.Marks.Marks() {
								mixU64(uint64(m.Kind))
								mixAttrs(m.Attrs)
							}
						}
						mixStr(it.Text)
					}
					return true
				})
			} else {
				mixU64(4)
				kids := sl.Children()
				mixU64(uint64(len(kids)))
				for _, c := range kids {
					walk(c)
				}
			}
		}
	}
	walk(n)
	return h
}

// Keep vocab import referenced cleanly when helpers are needed.
var _ = vocab.ErrHelper
