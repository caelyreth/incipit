package doc

// NodesEqual reports whether a and b are structurally equal: same kind,
// attributes, slots, inline text/marks/nodes, and recursive block children,
// ignoring session node IDs and fractional order keys.
func NodesEqual(a, b *Node) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.kind != b.kind || !a.attrs.Equal(b.attrs) || len(a.slots) != len(b.slots) {
		return false
	}
	for i := range a.slots {
		sa, sb := a.slots[i], b.slots[i]
		if sa.inline != sb.inline || sa.Len() != sb.Len() {
			return false
		}
		if sa.inline {
			if !inlinesEqual(sa.Content(), sb.Content()) {
				return false
			}
			continue
		}
		if sa.big == nil && sb.big == nil {
			for j := range sa.children {
				if !NodesEqual(sa.children[j], sb.children[j]) {
					return false
				}
			}
			continue
		}
		if sa.big != nil && sa.big == sb.big {
			continue
		}
		for j := range sa.Len() {
			if !NodesEqual(sa.Child(j), sb.Child(j)) {
				return false
			}
		}
	}
	return true
}

func inlinesEqual(a, b *Inline) bool {
	if a == b {
		return true
	}
	if a.text != b.text || len(a.runs) != len(b.runs) {
		return false
	}
	for i := range a.runs {
		ra, rb := a.runs[i], b.runs[i]
		if (ra.node != nil) != (rb.node != nil) {
			return false
		}
		if ra.node != nil {
			if !NodesEqual(ra.node, rb.node) {
				return false
			}
			continue
		}
		if ra.n != rb.n || !markSetsEqual(ra.marks, rb.marks) {
			return false
		}
	}
	return true
}

func markSetsEqual(a, b *MarkSet) bool {
	if a == b {
		return true
	}
	ma, mb := a.Marks(), b.Marks()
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

// MergeBlocks3Way merges local and remote block slices against their common
// ancestor base at block granularity. It returns (merged, true) when edits to
// base blocks are disjoint (or identical) and at most one side appended
// trailing blocks. Any deletion, conflicting edit on the same base block, or
// dual-sided append returns (nil, false).
func MergeBlocks3Way(base, local, remote []*Node) ([]*Node, bool) {
	var tail []*Node
	switch {
	case len(local) == len(base) && len(remote) == len(base):
	case len(local) == len(base) && len(remote) > len(base):
		tail = remote[len(base):]
	case len(remote) == len(base) && len(local) > len(base):
		tail = local[len(base):]
	default:
		return nil, false
	}
	merged := make([]*Node, len(base)+len(tail))
	for i := range base {
		lChanged := !NodesEqual(base[i], local[i])
		rChanged := !NodesEqual(base[i], remote[i])
		switch {
		case lChanged && rChanged:
			if !NodesEqual(local[i], remote[i]) {
				return nil, false
			}
			merged[i] = local[i]
		case rChanged:
			merged[i] = remote[i]
		default:
			merged[i] = local[i]
		}
	}
	copy(merged[len(base):], tail)
	return merged, true
}
