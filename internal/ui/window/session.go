package window

import (
	"fmt"
	"time"

	"github.com/caelyreth/incipit/internal/app/storage"
	"github.com/caelyreth/incipit/internal/app/workspace"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/ui/page"
	"github.com/caelyreth/incipit/internal/ui/theme"
)

// sheetSession is one page: its identity in the workspace and in the
// notebook, and what it is called.
type sheetSession struct {
	page workspace.PageID
	// key is the page's identity in the notebook.
	key storage.PageKey
	// format is the page's plain-text file format (FormatIn or FormatMarkdown).
	format syntax.FormatID
	// summary names and describes the page: its first heading, an
	// excerpt and its words.
	summary storage.Summary
	// viewed is when the page was last in front of the writer, and before
	// when it was the time before that, once visited this run (noteViewed).
	viewed, before time.Time
	visited        bool
	// saved marks a page whose record the notebook holds as it is now.
	saved bool
	// engine holds the page's document from when it first shows; columns
	// are its editors, a view of it for each column it is open in; handed
	// is the snapshot last handed to the notebook to save; initial holds a
	// pre-seeded snapshot (e.g. from DuplicateSheet) until openEngine runs.
	engine  *engine.Engine
	columns map[workspace.ColumnID]*page.Element
	handed  *doc.Snapshot
	initial *doc.Snapshot
	// conflicted pauses automatic disk overwrites while an external edit
	// overlaps unsaved local edits; conflictSnap holds the external disk
	// version offered by the Reload action.
	conflicted   bool
	conflictSnap *doc.Snapshot
	// summarized is the snapshot the summary was last read from, and
	// summarizer what it keeps of the page's reading between snapshots.
	summarized *doc.Snapshot
	summarizer storage.Summarizer
	// colors blends this sheet's editor theme as its group's color or the
	// app's scheme changes; target holds the last semantic theme aimed for.
	colors theme.Transition
	target theme.Theme
	tinted bool
}

// text is the page's newest snapshot this run: its engine's, or the one
// last handed to the notebook once the engine went; nil for a page not
// opened since launch, whose text is the store's.
func (s *sheetSession) text() *doc.Snapshot {
	if s.engine != nil {
		return s.engine.Snapshot()
	}
	if s.initial != nil {
		return s.initial
	}
	return s.handed
}

// closeColumn lets go of the page's editor in one column; its engine
// stays, holding what is not saved yet.
func (s *sheetSession) closeColumn(id workspace.ColumnID) {
	if el, ok := s.columns[id]; ok {
		el.Editor.Close()
		delete(s.columns, id)
	}
}

// close lets go of the page's editors and its engine.
func (s *sheetSession) close() {
	for id := range s.columns {
		s.closeColumn(id)
	}
	s.engine = nil
}

// Title is what the page calls itself.
func (s *sheetSession) Title() string { return s.summary.Title }

// effectiveFormat returns the page's plain-text format, defaulting to .in.
func (s *sheetSession) effectiveFormat() syntax.FormatID {
	if s == nil || s.format == 0 {
		return syntax.FormatIn
	}
	return s.format
}

func (s *sheetSession) conflictNoticeID() string {
	return fmt.Sprintf("watch.conflict.%d", s.key)
}
