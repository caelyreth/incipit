package doc

import "testing"

func TestNodesEqual(t *testing.T) {
	t.Parallel()
	m1 := NewInterner()
	m2 := NewInterner()
	const mLink MarkKind = 99
	bold1 := m1.Intern([]Mark{{Kind: mStrong}})
	bold2 := m2.Intern([]Mark{{Kind: mStrong}})
	link1 := m1.Intern([]Mark{{Kind: mLink, Attrs: MakeAttrs(Field{Num: 1, Value: Text("https://a")})}})
	link2 := m2.Intern([]Mark{{Kind: mLink, Attrs: MakeAttrs(Field{Num: 1, Value: Text("https://a")})}})
	linkDiff := m2.Intern([]Mark{{Kind: mLink, Attrs: MakeAttrs(Field{Num: 1, Value: Text("https://b")})}})

	if !NodesEqual(nil, nil) {
		t.Fatal("nil == nil should be true")
	}
	p1 := NewNodeWithID(10, kPara, MakeAttrs(Field{Num: 1, Value: Int(2)}), "a",
		InlineSlot(
			TextItem("hi ", bold1),
			NodeItem(NewNodeWithID(11, kFormula, Attrs{}, "", InlineSlot(TextItem("x", m1.Empty())))),
			TextItem("end", link1),
		))
	if NodesEqual(p1, nil) || NodesEqual(nil, p1) {
		t.Fatal("node vs nil should be false")
	}
	// Different IDs, order keys, and interners, but structurally identical.
	p2 := NewNodeWithID(99, kPara, MakeAttrs(Field{Num: 1, Value: Int(2)}), "z",
		InlineSlot(
			TextItem("hi ", bold2),
			NodeItem(NewNodeWithID(88, kFormula, Attrs{}, "", InlineSlot(TextItem("x", nil)))),
			TextItem("end", link2),
		))
	if !NodesEqual(p1, p2) {
		t.Fatal("structurally identical nodes across interners should be equal")
	}

	// Mark attr mismatch.
	pDiffLink := NewNodeWithID(99, kPara, MakeAttrs(Field{Num: 1, Value: Int(2)}), "z",
		InlineSlot(
			TextItem("hi ", bold2),
			NodeItem(NewNodeWithID(88, kFormula, Attrs{}, "", InlineSlot(TextItem("x", m2.Empty())))),
			TextItem("end", linkDiff),
		))
	if NodesEqual(p1, pDiffLink) {
		t.Fatal("different link attrs should not be equal")
	}

	// Inline node content mismatch.
	pDiffInlineNode := NewNodeWithID(99, kPara, MakeAttrs(Field{Num: 1, Value: Int(2)}), "z",
		InlineSlot(
			TextItem("hi ", bold2),
			NodeItem(NewNodeWithID(88, kFormula, Attrs{}, "", InlineSlot(TextItem("y", m2.Empty())))),
			TextItem("end", link2),
		))
	if NodesEqual(p1, pDiffInlineNode) {
		t.Fatal("different inline node content should not be equal")
	}

	// Text run boundary mismatch (same flat text, different marks split).
	pRunA := NewNode(kPara, Attrs{}, InlineSlot(TextItem("ab", bold1), TextItem("c", m1.Empty())))
	pRunB := NewNode(kPara, Attrs{}, InlineSlot(TextItem("a", bold2), TextItem("bc", m2.Empty())))
	if NodesEqual(pRunA, pRunB) {
		t.Fatal("different run boundaries should not be equal")
	}

	// Recursive block children (including chunked slots > chunkAt).
	kidsA := make([]*Node, chunkAt+5)
	kidsB := make([]*Node, chunkAt+5)
	for i := range kidsA {
		kidsA[i] = NewNodeWithID(ID(i+1), kPara, Attrs{}, "", InlineSlot(TextItem("row", m1.Empty())))
		kidsB[i] = NewNodeWithID(ID(i+1000), kPara, Attrs{}, "", InlineSlot(TextItem("row", m2.Empty())))
	}
	boxA := NewNode(kQuote, Attrs{}, BlockSlot(kidsA...))
	boxB := NewNode(kQuote, Attrs{}, BlockSlot(kidsB...))
	if !NodesEqual(boxA, boxB) {
		t.Fatal("identical chunked boxes should be equal")
	}
	kidsB[chunkAt+2] = NewNodeWithID(9999, kPara, Attrs{}, "", InlineSlot(TextItem("changed", m2.Empty())))
	boxC := NewNode(kQuote, Attrs{}, BlockSlot(kidsB...))
	if NodesEqual(boxA, boxC) {
		t.Fatal("chunked boxes differing in one child should not be equal")
	}
}

func TestMergeBlocks3Way(t *testing.T) {
	t.Parallel()
	m := NewInterner()
	mk := func(id ID, s string) *Node {
		return NewNodeWithID(id, kPara, Attrs{}, "", InlineSlot(TextItem(s, m.Empty())))
	}

	b0, b1, b2 := mk(1, "zero"), mk(2, "one"), mk(3, "two")
	base := []*Node{b0, b1, b2}

	t.Run("disjoint same length", func(t *testing.T) {
		local := []*Node{mk(10, "zero-local"), mk(11, "one"), mk(12, "two")}
		remote := []*Node{mk(20, "zero"), mk(21, "one"), mk(22, "two-remote")}
		got, ok := MergeBlocks3Way(base, local, remote)
		if !ok || len(got) != 3 {
			t.Fatalf("expected merge success, got len=%d ok=%v", len(got), ok)
		}
		if got[0].Text() != "zero-local" || got[1].Text() != "one" || got[2].Text() != "two-remote" {
			t.Fatalf("unexpected texts: %q %q %q", got[0].Text(), got[1].Text(), got[2].Text())
		}
	})

	t.Run("identical edit on same block", func(t *testing.T) {
		local := []*Node{mk(10, "same"), mk(11, "one"), mk(12, "two")}
		remote := []*Node{mk(20, "same"), mk(21, "one"), mk(22, "two")}
		got, ok := MergeBlocks3Way(base, local, remote)
		if !ok || len(got) != 3 || got[0].Text() != "same" {
			t.Fatalf("expected identical-edit merge success, got %v %v", got, ok)
		}
	})

	t.Run("conflict on same block", func(t *testing.T) {
		local := []*Node{mk(10, "local"), mk(11, "one"), mk(12, "two")}
		remote := []*Node{mk(20, "remote"), mk(21, "one"), mk(22, "two")}
		if got, ok := MergeBlocks3Way(base, local, remote); ok || got != nil {
			t.Fatalf("expected conflict failure, got %v %v", got, ok)
		}
	})

	t.Run("remote append with disjoint prefix edits", func(t *testing.T) {
		local := []*Node{mk(10, "zero-local"), mk(11, "one"), mk(12, "two")}
		remote := []*Node{mk(20, "zero"), mk(21, "one-remote"), mk(22, "two"), mk(23, "three")}
		got, ok := MergeBlocks3Way(base, local, remote)
		if !ok || len(got) != 4 {
			t.Fatalf("expected remote-append merge, got len=%d ok=%v", len(got), ok)
		}
		if got[0].Text() != "zero-local" || got[1].Text() != "one-remote" || got[3].Text() != "three" {
			t.Fatalf("unexpected merged texts: %q %q %q %q", got[0].Text(), got[1].Text(), got[2].Text(), got[3].Text())
		}
	})

	t.Run("remote append with conflicting prefix edit", func(t *testing.T) {
		local := []*Node{mk(10, "zero-local"), mk(11, "one"), mk(12, "two")}
		remote := []*Node{mk(20, "zero-remote"), mk(21, "one"), mk(22, "two"), mk(23, "three")}
		if got, ok := MergeBlocks3Way(base, local, remote); ok || got != nil {
			t.Fatalf("expected conflict on prefix, got %v %v", got, ok)
		}
	})

	t.Run("local append with remote prefix edit", func(t *testing.T) {
		local := []*Node{mk(10, "zero"), mk(11, "one"), mk(12, "two"), mk(13, "three-local")}
		remote := []*Node{mk(20, "zero"), mk(21, "one-remote"), mk(22, "two")}
		got, ok := MergeBlocks3Way(base, local, remote)
		if !ok || len(got) != 4 {
			t.Fatalf("expected local-append merge, got len=%d ok=%v", len(got), ok)
		}
		if got[1].Text() != "one-remote" || got[3].Text() != "three-local" {
			t.Fatalf("unexpected merged texts: %q %q", got[1].Text(), got[3].Text())
		}
	})

	t.Run("both append fails", func(t *testing.T) {
		local := []*Node{b0, b1, b2, mk(13, "a")}
		remote := []*Node{b0, b1, b2, mk(23, "b")}
		if got, ok := MergeBlocks3Way(base, local, remote); ok || got != nil {
			t.Fatalf("expected dual-append failure, got %v %v", got, ok)
		}
	})

	t.Run("deletion fails", func(t *testing.T) {
		local := []*Node{b0, b1}
		remote := []*Node{b0, b1, b2}
		if got, ok := MergeBlocks3Way(base, local, remote); ok || got != nil {
			t.Fatalf("expected deletion failure, got %v %v", got, ok)
		}
	})
}
