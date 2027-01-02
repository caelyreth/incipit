package workspace

import "slices"

// SelectionKind is what a page's saved selection selects.
type SelectionKind uint8

const (
	SelectText SelectionKind = iota
	SelectNode
)

// Caret is one end of a saved selection, identified structurally without
// volatile session doc.IDs. BlockPath starts with 0 (the document root)
// followed by alternating (slot, childIndexOrInlineOffset) steps; Anchor is
// an optional stable block anchor (#id) that takes precedence when present.
type Caret struct {
	BlockPath []int  `json:"blockPath,omitempty"`
	Anchor    string `json:"anchor,omitempty"`
	Slot      int    `json:"slot"`
	Offset    int    `json:"offset"`
	Stop      int    `json:"stop"`
}

// Valid reports whether the caret names a structural node location.
func (c Caret) Valid() bool {
	return len(c.BlockPath) > 0 || c.Anchor != ""
}

// Equal reports whether two carets name the same location.
func (c Caret) Equal(other Caret) bool {
	return c.Anchor == other.Anchor && c.Slot == other.Slot &&
		c.Offset == other.Offset && c.Stop == other.Stop &&
		slices.Equal(c.BlockPath, other.BlockPath)
}

// Clone returns a copy of c with an independent BlockPath slice.
func (c Caret) Clone() Caret {
	c.BlockPath = slices.Clone(c.BlockPath)
	return c
}

// ViewState is a page's selection as the workspace keeps it between
// mounts and launches. A whole-object selection uses NodePath/NodeAnchor;
// a text selection uses Anchor and Head, preserving direction.
type ViewState struct {
	Kind       SelectionKind `json:"kind"`
	Anchor     Caret         `json:"anchor"`
	Head       Caret         `json:"head"`
	NodePath   []int         `json:"nodePath,omitempty"`
	NodeAnchor string        `json:"nodeAnchor,omitempty"`
}

// Valid reports whether the state names content that can be restored.
func (v ViewState) Valid() bool {
	switch v.Kind {
	case SelectText:
		return v.Anchor.Valid() && v.Head.Valid()
	case SelectNode:
		return len(v.NodePath) > 0 || v.NodeAnchor != ""
	default:
		return false
	}
}

// Equal reports whether two view states are identical.
func (v ViewState) Equal(other ViewState) bool {
	return v.Kind == other.Kind &&
		v.Anchor.Equal(other.Anchor) &&
		v.Head.Equal(other.Head) &&
		v.NodeAnchor == other.NodeAnchor &&
		slices.Equal(v.NodePath, other.NodePath)
}

// Clone returns a copy of v with independent path slices.
func (v ViewState) Clone() ViewState {
	v.Anchor = v.Anchor.Clone()
	v.Head = v.Head.Clone()
	v.NodePath = slices.Clone(v.NodePath)
	return v
}
