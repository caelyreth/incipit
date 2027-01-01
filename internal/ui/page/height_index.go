package page

import (
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/present"
)

const heightChunkSize = 128

// rootChunkSpan maps one immutable B-tree chunk of root.Slot(0) to its
// contiguous range of unit indices [unitFrom, unitTo) under a fixed doc.Shape.
type rootChunkSpan struct {
	key      any
	start    int
	count    int
	unitFrom int
	unitTo   int
}

// roomShift records a cumulative vertical offset introduced by animating rooms
// or exiting units for all units at index > afterIdx.
type roomShift struct {
	afterIdx int
	delta    float32
}

// heightTable maintains a flat chunked prefix-sum of settled unit heights
// (chunkSize = 128) so Y lookups, visible-band range queries, and single-unit
// height updates run in O(sqrt(B)) instead of O(B).
type heightTable struct {
	shape       *doc.Shape
	sketchedGen uint64
	gapMetric   float32
	print       bool

	units      []*unitLayout
	unitRelTop []float32 // unit top relative to chunkTop[i/heightChunkSize]
	unitGapDIP []float32 // resolved gap above unit i in DIPs
	chunkSum   []float32 // sum of (unitGapDIP + h) for chunk c
	chunkTop   []float32 // prefix sum of chunkSum[0:c]
	total      float32

	laidIndices []int // sorted unit indices currently laid out (non-sketch)
	rootChunks  []rootChunkSpan
}

func (ht *heightTable) topOf(i int) float32 {
	if i < 0 || i >= len(ht.units) {
		return 0
	}
	return ht.chunkTop[i/heightChunkSize] + ht.unitRelTop[i]
}

func shiftAt(shifts []roomShift, idx int) float32 {
	if len(shifts) == 0 {
		return 0
	}
	// shifts is sorted by afterIdx and tiny (at most len(pl.laid)+1).
	lo, hi := 0, len(shifts)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if shifts[mid].afterIdx < idx {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return 0
	}
	return shifts[lo-1].delta
}

func (ht *heightTable) unitY(i int, shifts []roomShift) float32 {
	u := ht.units[i]
	if !u.sketch {
		return u.y
	}
	return ht.topOf(i) + shiftAt(shifts, i)
}

func (ht *heightTable) unitBottom(i int, shifts []roomShift) float32 {
	u := ht.units[i]
	if !u.sketch {
		return u.y + u.shown
	}
	return ht.topOf(i) + shiftAt(shifts, i) + u.h
}

func (ht *heightTable) recomputeChunk(c int) {
	start := c * heightChunkSize
	end := min(start+heightChunkSize, len(ht.units))
	rel := float32(0)
	for i := start; i < end; i++ {
		rel += ht.unitGapDIP[i]
		ht.unitRelTop[i] = rel
		rel += ht.units[i].h
	}
	ht.chunkSum[c] = rel
}

func (ht *heightTable) refreshChunkTops(fromChunk int) {
	if len(ht.chunkSum) == 0 {
		ht.total = 0
		return
	}
	if fromChunk < 0 {
		fromChunk = 0
	}
	y := float32(0)
	if fromChunk > 0 {
		y = ht.chunkTop[fromChunk-1] + ht.chunkSum[fromChunk-1]
	}
	for c := fromChunk; c < len(ht.chunkSum); c++ {
		ht.chunkTop[c] = y
		y += ht.chunkSum[c]
	}
	ht.total = y
}

// rangeForY returns the half-open index range [start, end) of units whose
// settled [top, top+h] overlaps [fromY, toY].
func (ht *heightTable) rangeForY(fromY, toY float32) (int, int) {
	n := len(ht.units)
	if n == 0 || toY < 0 {
		return 0, 0
	}
	numChunks := len(ht.chunkSum)
	// Binary search first chunk whose bottom >= fromY.
	lo, hi := 0, numChunks
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if ht.chunkTop[mid]+ht.chunkSum[mid] < fromY {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= numChunks {
		return n, n
	}
	start := lo * heightChunkSize
	for start < n && ht.topOf(start)+ht.units[start].h < fromY {
		start++
	}
	end := start
	for end < n && ht.topOf(end) <= toY {
		end++
	}
	return start, end
}

// visibleRange returns the half-open index range [start, end) of units whose
// drawn [y, y+h] (accounting for active room shifts) overlaps [fromY, toY].
func (ht *heightTable) visibleRange(fromY, toY float32, shifts []roomShift) (int, int) {
	n := len(ht.units)
	if n == 0 {
		return 0, 0
	}
	if len(shifts) == 0 {
		return ht.rangeForY(fromY, toY)
	}
	// Find conservative bounds accounting for min/max shift across active rooms.
	minShift, maxShift := float32(0), float32(0)
	for _, s := range shifts {
		minShift = min(minShift, s.delta)
		maxShift = max(maxShift, s.delta)
	}
	// Include room height adjustments by widening the settled search window.
	start, end := ht.rangeForY(fromY-maxShift, toY-minShift)
	for start > 0 && ht.unitBottom(start-1, shifts) >= fromY {
		start--
	}
	for start < n && ht.unitBottom(start, shifts) < fromY {
		start++
	}
	for end < n && ht.unitY(end, shifts) <= toY {
		end++
	}
	for end > start && ht.unitY(end-1, shifts) > toY {
		end--
	}
	return start, end
}

// indexAtY returns the index of the unit under y (or nearest across a gap),
// matching layout_hit.go's exact tie-breaking semantics.
func (ht *heightTable) indexAtY(y float32, shifts []roomShift) int {
	n := len(ht.units)
	if n == 0 {
		return -1
	}
	if len(shifts) == 0 {
		numChunks := len(ht.chunkSum)
		lo, hi := 0, numChunks
		for lo < hi {
			mid := int(uint(lo+hi) >> 1)
			if ht.chunkTop[mid]+ht.chunkSum[mid] <= y {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo >= numChunks {
			return n - 1
		}
		start := lo * heightChunkSize
		end := min(start+heightChunkSize, n)
		for i := start; i < end; i++ {
			top := ht.topOf(i)
			if y < top+ht.units[i].h {
				if i > 0 && y < top {
					prevBottom := ht.topOf(i-1) + ht.units[i-1].h
					if y-prevBottom < top-y {
						return i - 1
					}
				}
				return i
			}
		}
		return min(end, n-1)
	}
	// With active room shifts, binary search using unitBottom(i, shifts).
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if ht.unitBottom(mid, shifts) <= y {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo >= n {
		return n - 1
	}
	if lo > 0 && y < ht.unitY(lo, shifts) {
		prevBottom := ht.unitBottom(lo-1, shifts)
		if y-prevBottom < ht.unitY(lo, shifts)-y {
			return lo - 1
		}
	}
	return lo
}

// indexRootChunks maps root.Slot(0)'s B-tree chunks to contiguous unit ranges
// in units so subsequent same-Shape relayouts detect modified units in O(chunks).
func (ht *heightTable) indexRootChunks(snap *doc.Snapshot, units []present.UnitRef) {
	ht.rootChunks = ht.rootChunks[:0]
	if snap == nil || len(units) == 0 {
		return
	}
	root := snap.Root()
	if root == nil || root.NumSlots() != 1 || root.Slot(0).IsInline() {
		return
	}
	rootID := root.ID()
	topAncestor := func(id doc.ID) doc.ID {
		for {
			parent, _, ok := snap.Parent(id)
			if !ok || parent == rootID {
				return id
			}
			id = parent
		}
	}
	ui := 0
	ok := true
	root.Slot(0).EachChunk(func(key any, start int, nodes []*doc.Node) bool {
		if key == nil {
			ok = false
			return false
		}
		unitFrom := ui
		for _, child := range nodes {
			cid := child.ID()
			for ui < len(units) && topAncestor(units[ui].ID) == cid {
				ui++
			}
		}
		ht.rootChunks = append(ht.rootChunks, rootChunkSpan{
			key:      key,
			start:    start,
			count:    len(nodes),
			unitFrom: unitFrom,
			unitTo:   ui,
		})
		return true
	})
	if !ok || ui != len(units) {
		ht.rootChunks = ht.rootChunks[:0]
	}
}

// dirtyFromChunks inspects root.Slot(0)'s B-tree chunks against ht.rootChunks,
// updating keys for changed chunks and appending the unit indices inside those
// chunks whose sketch pointer changed. Returns false if chunk boundaries
// changed unexpectedly (caller falls back to full build).
func (ht *heightTable) dirtyFromChunks(snap *doc.Snapshot, sketches []*present.Presentation, dst []int) ([]int, bool) {
	if snap == nil || len(ht.rootChunks) == 0 {
		return dst, false
	}
	root := snap.Root()
	if root == nil || root.NumSlots() != 1 || root.Slot(0).IsInline() {
		return dst, false
	}
	ci := 0
	matched := true
	root.Slot(0).EachChunk(func(key any, start int, nodes []*doc.Node) bool {
		if ci >= len(ht.rootChunks) {
			matched = false
			return false
		}
		rc := &ht.rootChunks[ci]
		if key == nil || rc.start != start || rc.count != len(nodes) {
			matched = false
			return false
		}
		if key == rc.key {
			ci++
			return true
		}
		rc.key = key
		for i := rc.unitFrom; i < rc.unitTo; i++ {
			if ht.units[i].pres != sketches[i] {
				dst = append(dst, i)
			}
		}
		ci++
		return true
	})
	if !matched || ci != len(ht.rootChunks) {
		return dst, false
	}
	return dst, true
}
