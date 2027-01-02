package storage

import (
	"maps"
	"slices"
	"time"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

// PageKey is a page's identity in the notebook, kept for the page's life.
type PageKey int64

// Page is one stored page's record.
type Page struct {
	Key    PageKey
	Path   string
	Format syntax.FormatID
	Summary
	Created time.Time
	Updated time.Time
	// Viewed is when the page was last in front of the writer, zero for
	// one not looked at since pages kept it.
	Viewed time.Time
}

// ViewCaret is one end of a saved selection, anchored structurally without
// volatile session doc.IDs.
type ViewCaret struct {
	BlockPath []int  `json:"blockPath,omitempty"`
	Anchor    string `json:"anchor,omitempty"`
	Slot      int    `json:"slot"`
	Offset    int    `json:"offset"`
	Stop      int    `json:"stop"`
}

func (c ViewCaret) equal(other ViewCaret) bool {
	return c.Anchor == other.Anchor && c.Slot == other.Slot &&
		c.Offset == other.Offset && c.Stop == other.Stop &&
		slices.Equal(c.BlockPath, other.BlockPath)
}

func (c ViewCaret) clone() ViewCaret {
	c.BlockPath = slices.Clone(c.BlockPath)
	return c
}

// ViewState is a page's selection as the workspace keeps it.
type ViewState struct {
	Kind       uint8     `json:"kind"`
	Anchor     ViewCaret `json:"anchor"`
	Head       ViewCaret `json:"head"`
	NodePath   []int     `json:"nodePath,omitempty"`
	NodeAnchor string    `json:"nodeAnchor,omitempty"`
}

func (v ViewState) equal(other ViewState) bool {
	return v.Kind == other.Kind &&
		v.Anchor.equal(other.Anchor) &&
		v.Head.equal(other.Head) &&
		v.NodeAnchor == other.NodeAnchor &&
		slices.Equal(v.NodePath, other.NodePath)
}

func (v ViewState) clone() ViewState {
	v.Anchor = v.Anchor.clone()
	v.Head = v.Head.clone()
	v.NodePath = slices.Clone(v.NodePath)
	return v
}

// Layout is how the notebook was left: its open columns in order, each
// with its page and where it stood there, the column in front, and where
// each page was last shown, scrolled and selected.
type Layout struct {
	Columns  []Column              `json:"columns"`
	Front    int                   `json:"front"`
	HasFront bool                  `json:"hasFront"`
	Scroll   map[PageKey]float32   `json:"scroll,omitempty"`
	Views    map[PageKey]ViewState `json:"views,omitempty"`
}

// Column is one open column: its page, and how far it was scrolled and
// what it selected there.
type Column struct {
	Page   PageKey   `json:"page"`
	Scroll float32   `json:"scroll,omitempty"`
	View   ViewState `json:"view"`
}

func (c Column) equal(other Column) bool {
	return c.Page == other.Page && c.Scroll == other.Scroll && c.View.equal(other.View)
}

// Equal reports whether two layouts say the same thing.
func (l Layout) Equal(other Layout) bool {
	return l.Front == other.Front && l.HasFront == other.HasFront &&
		slices.EqualFunc(l.Columns, other.Columns, Column.equal) &&
		maps.Equal(l.Scroll, other.Scroll) &&
		maps.EqualFunc(l.Views, other.Views, ViewState.equal)
}

func (l Layout) clone() Layout {
	if l.Columns != nil {
		cols := make([]Column, len(l.Columns))
		for i, c := range l.Columns {
			c.View = c.View.clone()
			cols[i] = c
		}
		l.Columns = cols
	}
	l.Scroll = maps.Clone(l.Scroll)
	if l.Views != nil {
		views := make(map[PageKey]ViewState, len(l.Views))
		for k, v := range l.Views {
			views[k] = v.clone()
		}
		l.Views = views
	}
	return l
}

// Notebook is everything a launch restores.
type Notebook struct {
	// Pages are the sound pages, oldest/lowest key first.
	Pages  []Page
	Layout Layout
	// HasLayout reports whether a layout was saved at all.
	HasLayout bool
	// Library is how the pages are filed.
	Library library.Records
	// NextKey is the key the next new page takes.
	NextKey PageKey
	// Written is the words written each day, by DayOf.
	Written map[string]int
}

// ExternalChange describes one plain-text file added or modified outside this
// process. Snapshot is populated when SyncExternal already parsed a non-stub
// file so callers do not need to re-read and re-parse it from disk.
type ExternalChange struct {
	Key      PageKey
	RelPath  string
	FullPath string
	Format   syntax.FormatID
	Summary  Summary
	Created  time.Time
	Updated  time.Time
	Hash     [32]byte
	Snapshot *doc.Snapshot
}

// ExternalSync reports genuinely external plain-file additions, modifications,
// and deletions discovered by rescanning disk against .nosync/cache.sqlite
// while suppressing self-writes recorded in EchoTable.
type ExternalSync struct {
	Added    []ExternalChange
	Modified []ExternalChange
	Deleted  []PageKey
	NextKey  PageKey
}

// Empty reports whether no external plain-file changes were observed.
func (e *ExternalSync) Empty() bool {
	return e == nil || (len(e.Added) == 0 && len(e.Modified) == 0 && len(e.Deleted) == 0)
}
