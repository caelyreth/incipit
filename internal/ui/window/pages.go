package window

import (
	"log"
	"math/rand/v2"

	"github.com/caelyreth/incipit/internal/app/manifest"
	"github.com/caelyreth/incipit/internal/app/workspace"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policies/figures"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
	"github.com/caelyreth/incipit/internal/ui/page"
	"github.com/caelyreth/incipit/locales"
	sysshell "ekesti.dev/etch/sys/shell"
	sysspelling "ekesti.dev/etch/sys/spelling"
)

// pageRoot is the id of every page's root node; ids are per page.
const pageRoot doc.ID = 1

// pageElement is the editor of the column in front (columnElement).
func (a *AppState) pageElement() *page.Element {
	col, ok := a.Workspace.Front()
	if !ok {
		return nil
	}
	session, _, ok := a.activeSession()
	if !ok {
		return nil
	}
	return a.columnElement(session, col)
}

// frontEditor is the editor of the column in front once it is open, nil
// before: what reads the page in front without opening it.
func (a *AppState) frontEditor() *page.Element {
	col, ok := a.Workspace.Front()
	if !ok {
		return nil
	}
	session, _, ok := a.activeSession()
	if !ok {
		return nil
	}
	return session.columns[col]
}

// columnElement is a page's editor in one column, opened the first time
// the column shows: a view of the page's engine, itself opened the first
// time the page shows, its content loaded from the notebook or an empty
// page.
func (a *AppState) columnElement(session *sheetSession, col workspace.ColumnID) *page.Element {
	if el, ok := session.columns[col]; ok {
		return el
	}
	a.markOpening(session.key)
	if session.engine == nil {
		e, err := a.openEngine(session)
		if err != nil {
			a.fail(locales.CouldntOpenPage(), err)
			return nil
		}
		session.engine = e
	}
	el := a.openEditor(session, col)
	if session.columns == nil {
		session.columns = map[workspace.ColumnID]*page.Element{}
	}
	session.columns[col] = el
	a.refreshEditorChrome()
	return el
}

// capsForFormat maps a plain-text file format to its compile-time capability
// bitmask so .in and .md sheets edit side-by-side on one engine with zero
// format forks.
func capsForFormat(format syntax.FormatID) vocab.CapabilitySet {
	if format == syntax.FormatMarkdown {
		return vocab.CapsMarkdown
	}
	return vocab.CapsIn
}

func (a *AppState) bundleForFormat(format syntax.FormatID) (*manifest.CompiledBundle, error) {
	return manifest.Compile(capsForFormat(format), a.Product.Policy, false)
}

func emptyPageWithSchema(schema *doc.Schema, root doc.ID, seed uint64, marks *doc.Interner) (*doc.Snapshot, error) {
	bare, err := doc.NewSnapshot(schema, marks, doc.NewNodeWithID(root, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), seed)
	if err != nil {
		return nil, err
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: root, Nodes: []*doc.Node{profile.NewParagraph()}}); err != nil {
		return nil, err
	}
	return tx.Commit()
}

// openEngine builds a page's engine around its content, compiled via
// manifest.Compile for the sheet's own format capabilities (CapsIn or CapsMarkdown).
func (a *AppState) openEngine(session *sheetSession) (*engine.Engine, error) {
	bundle, err := a.bundleForFormat(session.effectiveFormat())
	if err != nil {
		return nil, err
	}
	marks := doc.NewInterner()
	var snap *doc.Snapshot
	if session.initial != nil {
		snap = session.initial
		session.initial = nil
	} else if a.notebook != nil {
		loaded, err := a.notebook.store.LoadPage(session.key, bundle.Schema, marks)
		if err != nil {
			return nil, err
		}
		if loaded != nil {
			snap = loaded
			a.notebook.saver.Loaded(session.key, loaded)
			session.handed = loaded
			a.setDiskBase(session.key, loaded)
		}
	}
	if snap == nil {
		empty, err := emptyPageWithSchema(bundle.Schema, pageRoot, rand.Uint64(), marks)
		if err != nil {
			return nil, err
		}
		snap = empty
	}
	// A rule that breaks fails its own transaction, disabling a command or
	// a key, and is logged; the page and the app go on.
	eng := engine.New(snap, bundle.Program, engine.Options{Fault: func(err error) {
		log.Printf("page %d: %v", session.key, err)
	}})
	a.registerEngine(session.key, eng)
	return eng, nil
}

// openEditor opens a view of a page's engine for one column, at the
// column's place.
func (a *AppState) openEditor(session *sheetSession, col workspace.ColumnID) *page.Element {
	a.nextView++
	ed := page.NewEditor(session.engine, a.nextView)
	ed.Effect = func(fx policy.Effect) {
		switch {
		case policy.EffectBeep.Is(fx):
			sysshell.Beep()
		default:
			if ask, ok := figures.EffectMedia.Read(fx); ok {
				a.pictureAsked(ed, ask)
			} else if ask, ok := spelling.EffectLearnWord.Read(fx); ok {
				sysspelling.LearnWord(ask.Word)
			}
		}
	}
	ed.Keep = a.keep
	ed.Changed = func(*doc.Snapshot) {
		a.onEditorChanged()
	}
	ed.Tags = func(writing string) []string { return a.notebookTags(session, writing) }
	ed.Guesses = spellingGuesses
	ed.Predict = spellingPredict
	ed.OnClipboardError = func(err error) {
		a.fail(locales.CouldntRunCommand(), err)
	}
	ed.OpenURL = func(u string) {
		if err := sysshell.OpenExternal(u); err != nil {
			a.fail(locales.CouldntOpenLink(), err)
		}
	}
	el := page.NewElement(ed)
	el.Pictures = a.pictures()
	el.OnScroll = func() bool {
		if a.frontEditor() != el || len(a.Shell.Outline) < 2 {
			return false
		}
		if a.activeOutline(el) != a.Shell.OutlineCurrent {
			a.bump()
			return true
		}
		return false
	}
	if place, ok := a.Workspace.Place(col); ok {
		el.RestoreScroll(place.Scroll.Y)
		restoreView(place.View, el)
	}
	ed.CancelReveal()
	return el
}

// closeColumns lets go of the editors of columns no longer open.
func (a *AppState) closeColumns() {
	for _, session := range a.sessions {
		for col := range session.columns {
			if page, ok := a.Workspace.ColumnPage(col); !ok || page != session.page {
				session.closeColumn(col)
			}
		}
	}
}

// applyPolicy recompiles each open page's program against its format
// capabilities (CapsIn or CapsMarkdown) and the current policy values.
func (a *AppState) applyPolicy() {
	for _, session := range a.sessions {
		if session.engine != nil {
			bundle, err := a.bundleForFormat(session.effectiveFormat())
			if err != nil {
				log.Printf("page %d policy compile: %v", session.key, err)
				continue
			}
			session.engine.SetProgram(bundle.Program)
		}
	}
	if a.mainWindow != nil && !a.mainWindow.IsDestroyed() {
		a.mainWindow.Invalidate()
	}
	a.chrome = chromeKey{}
}

// upgradeSubject returns the .md sheet targeted by UpgradeToIn (the active
// sheet on the Desk, or the selected sheet in the Field).
func (a *AppState) upgradeSubject() (*sheetSession, bool) {
	if a == nil || a.notebook == nil || a.notebook.closed {
		return nil, false
	}
	var session *sheetSession
	if a.Shell != nil && a.Shell.OnDesk() {
		s, _, ok := a.activeSession()
		if !ok {
			return nil, false
		}
		session = s
	} else if a.Shell != nil {
		id, ok := a.Shell.ExportSubject()
		if !ok {
			return nil, false
		}
		const prefix = "sheet:"
		if len(id) <= len(prefix) || id[:len(prefix)] != prefix {
			return nil, false
		}
		s, ok := a.sessionOf(id[len(prefix):])
		if !ok {
			return nil, false
		}
		session = s
	}
	if session == nil || session.effectiveFormat() != syntax.FormatMarkdown {
		return nil, false
	}
	return session, true
}

func (a *AppState) upgradeActiveSheet() {
	session, ok := a.upgradeSubject()
	if !ok {
		return
	}
	a.UpgradeSheet(sheetName(session.page))
}

// UpgradeSheet performs a one-way md -> in upgrade on the named Markdown sheet,
// writing <stem>.in atomically, removing the superseded .md file, and rebinding
// any open engine/columns to the compiled CapsIn bundle live in-place.
func (a *AppState) UpgradeSheet(name string) bool {
	if a == nil || a.notebook == nil || a.notebook.closed {
		return false
	}
	session, ok := a.sessionOf(name)
	if !ok || session.effectiveFormat() != syntax.FormatMarkdown {
		return false
	}
	if err := a.FlushPending(); err != nil {
		a.fail(locales.CouldntUpgradeSheet(), err)
		return false
	}
	inSnap, _, err := a.notebook.store.UpgradeMarkdownToIn(session.key, session.text())
	if err != nil {
		a.fail(locales.CouldntUpgradeSheet(), err)
		return false
	}
	bundle, err := a.bundleForFormat(syntax.FormatIn)
	if err != nil {
		a.fail(locales.CouldntUpgradeSheet(), err)
		return false
	}
	a.notebook.saver.Upgraded(session.key, inSnap)
	session.format = syntax.FormatIn
	session.handed = inSnap
	session.summarized = inSnap
	session.summary = session.summarizer.Summarize(inSnap.Root())
	if session.engine != nil {
		session.engine.ReplaceDocument(inSnap, bundle.Program)
	}
	a.sessionsRev++
	a.chrome = chromeKey{}
	a.reindex()
	a.refreshEditorChrome()
	a.refreshShell()
	a.syncMenu()
	a.bump()
	if a.Notices != nil {
		a.Notices.Post(Notice{
			ID:    "sheet.upgrade",
			Kind:  NoticeSuccess,
			Title: locales.UpgradedToIncipit(),
		})
	}
	return true
}
