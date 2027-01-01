package doc

import "math/bits"

// entry is what the index knows of a node: its current version and where
// it stands.
type entry struct {
	node   *Node
	parent ID
	slot   int
	// root marks the page's root, which has no parent.
	root bool
}

// trie is a persistent hash array mapped trie from node id to V. Ids are
// random, so their bits are the hash. Every change copies one path.
type trie[V any] struct {
	bitmap uint32
	slots  []trieSlot[V]
	size   int
}

type trieSlot[V any] struct {
	sub   *trie[V]
	key   ID
	value V
	leaf  bool
}

const trieBits = 5

func (t *trie[V]) Len() int {
	if t == nil {
		return 0
	}
	return t.size
}

func (t *trie[V]) get(key ID) (V, bool) {
	var zero V
	for shift := uint(0); t != nil; shift += trieBits {
		bit := uint32(1) << ((uint64(key) >> shift) & 31)
		if t.bitmap&bit == 0 {
			return zero, false
		}
		s := t.slots[bits.OnesCount32(t.bitmap&(bit-1))]
		if s.leaf {
			if s.key == key {
				return s.value, true
			}
			return zero, false
		}
		t = s.sub
		if shift > 64 {
			break
		}
	}
	return zero, false
}

func (t *trie[V]) set(key ID, value V) *trie[V] {
	out, _ := t.setAt(key, value, 0)
	return out
}

// setMut inserts key into a freshly built, unshared trie in place, avoiding
// path-copying allocations during bulk construction (NewSnapshot, WithProvenance).
// Callers MUST NOT invoke setMut on any trie reachable from a published Snapshot.
func (t *trie[V]) setMut(key ID, value V) *trie[V] {
	out, _ := t.setAtMut(key, value, 0)
	return out
}

func (t *trie[V]) setAtMut(key ID, value V, shift uint) (*trie[V], bool) {
	if t == nil {
		t = &trie[V]{}
	}
	bit := uint32(1) << ((uint64(key) >> shift) & 31)
	i := bits.OnesCount32(t.bitmap & (bit - 1))
	if t.bitmap&bit == 0 {
		t.bitmap |= bit
		t.slots = append(t.slots, trieSlot[V]{})
		copy(t.slots[i+1:], t.slots[i:])
		t.slots[i] = trieSlot[V]{key: key, value: value, leaf: true}
		t.size++
		return t, true
	}
	s := &t.slots[i]
	switch {
	case s.leaf && s.key == key:
		s.value = value
		return t, false
	case s.leaf:
		sub, _ := (&trie[V]{}).setAtMut(s.key, s.value, shift+trieBits)
		sub, _ = sub.setAtMut(key, value, shift+trieBits)
		*s = trieSlot[V]{sub: sub}
		t.size++
		return t, true
	default:
		sub, added := s.sub.setAtMut(key, value, shift+trieBits)
		s.sub = sub
		if added {
			t.size++
		}
		return t, added
	}
}

func (t *trie[V]) setAt(key ID, value V, shift uint) (*trie[V], bool) {
	if t == nil {
		t = &trie[V]{}
	}
	bit := uint32(1) << ((uint64(key) >> shift) & 31)
	i := bits.OnesCount32(t.bitmap & (bit - 1))
	c := &trie[V]{bitmap: t.bitmap, size: t.size}
	if t.bitmap&bit == 0 {
		c.bitmap |= bit
		c.slots = make([]trieSlot[V], 0, len(t.slots)+1)
		c.slots = append(c.slots, t.slots[:i]...)
		c.slots = append(c.slots, trieSlot[V]{key: key, value: value, leaf: true})
		c.slots = append(c.slots, t.slots[i:]...)
		c.size++
		return c, true
	}
	c.slots = append([]trieSlot[V](nil), t.slots...)
	s := t.slots[i]
	switch {
	case s.leaf && s.key == key:
		c.slots[i].value = value
		return c, false
	case s.leaf:
		sub, _ := (&trie[V]{}).setAt(s.key, s.value, shift+trieBits)
		sub, _ = sub.setAt(key, value, shift+trieBits)
		c.slots[i] = trieSlot[V]{sub: sub}
		c.size++
		return c, true
	default:
		sub, added := s.sub.setAt(key, value, shift+trieBits)
		c.slots[i] = trieSlot[V]{sub: sub}
		if added {
			c.size++
		}
		return c, added
	}
}

func (t *trie[V]) delete(key ID) *trie[V] {
	out, _ := t.deleteAt(key, 0)
	return out
}

func (t *trie[V]) deleteAt(key ID, shift uint) (*trie[V], bool) {
	if t == nil {
		return nil, false
	}
	bit := uint32(1) << ((uint64(key) >> shift) & 31)
	if t.bitmap&bit == 0 {
		return t, false
	}
	i := bits.OnesCount32(t.bitmap & (bit - 1))
	s := t.slots[i]
	if s.leaf {
		if s.key != key {
			return t, false
		}
		c := &trie[V]{bitmap: t.bitmap &^ bit, size: t.size - 1}
		if c.size == 0 {
			return nil, true
		}
		c.slots = make([]trieSlot[V], 0, len(t.slots)-1)
		c.slots = append(c.slots, t.slots[:i]...)
		c.slots = append(c.slots, t.slots[i+1:]...)
		return c, true
	}
	sub, removed := s.sub.deleteAt(key, shift+trieBits)
	if !removed {
		return t, false
	}
	c := &trie[V]{bitmap: t.bitmap, size: t.size - 1, slots: append([]trieSlot[V](nil), t.slots...)}
	switch {
	case sub == nil || sub.size == 0:
		c.bitmap &^= bit
		if c.size == 0 {
			return nil, true
		}
		c.slots = append(c.slots[:i], c.slots[i+1:]...)
	case sub.size == 1 && len(sub.slots) == 1 && sub.slots[0].leaf:
		c.slots[i] = sub.slots[0]
	default:
		c.slots[i] = trieSlot[V]{sub: sub}
	}
	return c, true
}
