package policy

import (
	"fmt"
	"math/bits"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// FactContextKey is a compact, comparable 128-bit digest of everything
// outside a block's own inline content that its analyzers depend on.
type FactContextKey struct {
	lo, hi uint64
}

type hash128 = FactContextKey

const (
	fnvOffset1 uint64 = 14695981039346656037
	fnvPrime1  uint64 = 1099511628211
	fnvOffset2 uint64 = 0x9e3779b97f4a7c15
	fnvPrime2  uint64 = 0xbf58476d1ce4e5b9
)

// hasher128 computes two independent 64-bit FNV-style hashes with zero
// heap allocations for cache keying.
type hasher128 struct {
	lo, hi uint64
}

func newHasher128() hasher128 {
	return hasher128{lo: fnvOffset1, hi: fnvOffset2}
}

func (h *hasher128) sum() hash128 {
	return hash128{lo: h.lo, hi: h.hi}
}

func (h *hasher128) writeByte(b byte) {
	h.lo = (h.lo ^ uint64(b)) * fnvPrime1
	h.hi = bits.RotateLeft64(h.hi^uint64(b), 13) * fnvPrime2
}

func (h *hasher128) writeUint64(v uint64) {
	h.lo = (h.lo ^ v) * fnvPrime1
	h.hi = bits.RotateLeft64(h.hi^v, 17) * fnvPrime2
}

func (h *hasher128) writeInt(v int) {
	h.writeUint64(uint64(v))
}

func (h *hasher128) writeString(s string) {
	h.writeUint64(uint64(len(s)))
	for i := 0; i < len(s); i++ {
		c := uint64(s[i])
		h.lo = (h.lo ^ c) * fnvPrime1
		h.hi = (h.hi ^ (c + uint64(i)*31)) * fnvPrime2
	}
}

func (h *hasher128) writeHash(v hash128) {
	h.writeUint64(v.lo)
	h.writeUint64(v.hi)
}

func (h *hasher128) Write(p []byte) (int, error) {
	h.writeUint64(uint64(len(p)))
	for i, b := range p {
		c := uint64(b)
		h.lo = (h.lo ^ c) * fnvPrime1
		h.hi = (h.hi ^ (c + uint64(i)*31)) * fnvPrime2
	}
	return len(p), nil
}

func (h *hasher128) writeValue(v doc.Value) {
	h.writeByte(byte(v.Kind()))
	switch v.Kind() {
	case doc.ValueInt:
		h.writeUint64(uint64(v.Int()))
	case doc.ValueBool:
		if v.Bool() {
			h.writeByte(1)
		} else {
			h.writeByte(0)
		}
	case doc.ValueText:
		h.writeString(v.Text())
	case doc.ValueList:
		recs := v.Records()
		h.writeInt(len(recs))
		for _, rec := range recs {
			h.writeAttrs(rec)
		}
	case doc.ValueRaw:
		wire, raw := v.RawWire()
		h.writeByte(wire)
		h.writeString(raw)
	}
}

func (h *hasher128) writeAttrs(a doc.Attrs) {
	fields := a.Fields()
	h.writeInt(len(fields))
	for _, f := range fields {
		h.writeUint64(uint64(f.Num))
		h.writeValue(f.Value)
	}
}

func (h *hasher128) writeMarkSet(ms *doc.MarkSet) {
	if ms == nil {
		h.writeInt(0)
		return
	}
	marks := ms.Marks()
	h.writeInt(len(marks))
	for _, m := range marks {
		h.writeUint64(uint64(m.Kind))
		h.writeAttrs(m.Attrs)
	}
}

func sameMarkSet(a, b *doc.MarkSet) bool {
	if a == b {
		return true
	}
	var am, bm []doc.Mark
	if a != nil {
		am = a.Marks()
	}
	if b != nil {
		bm = b.Marks()
	}
	if len(am) != len(bm) {
		return false
	}
	for i := range am {
		if am[i].Kind != bm[i].Kind || !am[i].Attrs.Equal(bm[i].Attrs) {
			return false
		}
	}
	return true
}

func (h *hasher128) writeStyleToken(st doc.StyleToken) {
	h.writeUint64(uint64(st.Variant) | uint64(st.Delim)<<8 | uint64(st.FenceLen)<<16 | uint64(st.Indent)<<24 | uint64(st.Flags)<<32)
}

// writeNodeContent hashes a node's structural content (kind, attrs, and all
// slot contents recursively) without pointer identity so structurally equal
// inline objects share cached line analyses.
func (h *hasher128) writeNodeContent(n *doc.Node) {
	if n == nil {
		h.writeByte(0)
		return
	}
	h.writeByte(1)
	h.writeUint64(uint64(n.Kind()))
	h.writeAttrs(n.Attrs())
	slots := n.Slots()
	h.writeInt(len(slots))
	for i := range slots {
		sl := &slots[i]
		if sl.IsInline() {
			h.writeByte('i')
			in := sl.Content()
			h.writeInlineRange(in, 0, in.Len())
		} else {
			h.writeByte('b')
			children := sl.Children()
			h.writeInt(len(children))
			for _, child := range children {
				h.writeNodeContent(child)
			}
		}
	}
}

// writeInlineRange hashes in[from:to) by logical mark runs and structural
// inline node content (never node pointer identity or unnormalized run splits),
// so a pre-Commit *doc.Tx and post-Commit *doc.Snapshot produce identical keys.
func (h *hasher128) writeInlineRange(in *doc.Inline, from, to int) {
	if in == nil || from >= to {
		h.writeByte(0)
		return
	}
	h.writeInt(to - from)
	inText := false
	var curMarks *doc.MarkSet
	in.Each(func(at int, it doc.Item) bool {
		lo, hi := max(at, from), min(at+it.Len(), to)
		if lo >= hi {
			return at < to
		}
		if it.Node != nil {
			inText = false
			h.writeUint64(0x200000002)
			h.writeNodeContent(it.Node)
			return true
		}
		if !inText || !sameMarkSet(curMarks, it.Marks) {
			inText = true
			curMarks = it.Marks
			h.writeUint64(0x100000001)
			h.writeMarkSet(it.Marks)
		}
		s := it.Text[lo-at : hi-at]
		for i := 0; i < len(s); i++ {
			h.writeByte(s[i])
		}
		return true
	})
}

type hash128er interface {
	Hash128() (uint64, uint64)
}

func (h *hasher128) writeAny(v any) {
	if v == nil {
		h.writeByte(0)
		return
	}
	switch x := v.(type) {
	case hash128er:
		h.writeByte(1)
		lo, hi := x.Hash128()
		h.writeUint64(lo)
		h.writeUint64(hi)
	case string:
		h.writeByte(2)
		h.writeString(x)
	case vocab.Spelling:
		h.writeByte(3)
		h.writeString(string(x))
	case int:
		h.writeByte(4)
		h.writeInt(x)
	case int64:
		h.writeByte(5)
		h.writeUint64(uint64(x))
	case uint64:
		h.writeByte(6)
		h.writeUint64(x)
	case bool:
		h.writeByte(7)
		if x {
			h.writeByte(1)
		} else {
			h.writeByte(0)
		}
	default:
		h.writeByte(8)
		fmt.Fprintf(h, "%T:%#v", v, v)
	}
}
