package vocab

import "github.com/caelyreth/incipit/internal/editor/doc"

// LineSlice is an annotation-independent, pre-extracted view of one line (or
// chunk) of an inline slot: Raw holds the slot-aligned byte slice (inline
// object nodes represented by doc.NodeByte), and ProseMask is a packed bitset
// where bit i (ProseMask[i>>6] & (1 << (i&63)) != 0) is 1 iff byte i is normal
// editable prose (neither inside a literal slot, nor under a literal mark such
// as CodeMark, nor an inline object node).
type LineSlice struct {
	Raw       string
	ProseMask []uint64
}

// IsProse reports whether byte offset i (relative to Raw) is editable prose.
func (ls LineSlice) IsProse(i int) bool {
	if i < 0 || i >= len(ls.Raw) {
		return false
	}
	w := i >> 6
	if w >= len(ls.ProseMask) {
		return false
	}
	return ls.ProseMask[w]&(uint64(1)<<uint(i&63)) != 0
}

// BuildLineSlice extracts a LineSlice for in[from:to) under schema s.
// When literalSlot is true, ProseMask is nil (every byte is non-prose).
func BuildLineSlice(s *doc.Schema, in *doc.Inline, from, to int, literalSlot bool) LineSlice {
	if in == nil || from >= to {
		return LineSlice{}
	}
	raw := in.FlatRange(from, to)
	if literalSlot || len(raw) == 0 {
		return LineSlice{Raw: raw}
	}
	mask := make([]uint64, (len(raw)+63)>>6)
	in.Each(func(at int, it doc.Item) bool {
		lo, hi := max(at, from), min(at+it.Len(), to)
		if lo >= hi {
			return at < to
		}
		if it.Node != nil || (s != nil && s.Literal(it.Marks)) {
			return true
		}
		setBitRange(mask, lo-from, hi-from)
		return true
	})
	return LineSlice{Raw: raw, ProseMask: mask}
}

// setBitRange sets bits [start, end) in the 64-bit word slice mask.
func setBitRange(mask []uint64, start, end int) {
	if start >= end {
		return
	}
	w0, b0 := start>>6, uint(start&63)
	w1, b1 := (end-1)>>6, uint((end-1)&63)
	if w0 == w1 {
		width := b1 - b0 + 1
		var bits uint64
		if width == 64 {
			bits = ^uint64(0)
		} else {
			bits = ((uint64(1) << width) - 1) << b0
		}
		mask[w0] |= bits
		return
	}
	mask[w0] |= ^uint64(0) << b0
	for w := w0 + 1; w < w1; w++ {
		mask[w] = ^uint64(0)
	}
	mask[w1] |= ^uint64(0) >> (63 - b1)
}
