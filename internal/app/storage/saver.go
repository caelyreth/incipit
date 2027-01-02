package storage

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/caelyreth/incipit/internal/app/library"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

const (
	// settleDelay is how long the notebook waits after the last change, so
	// one burst of typing is one write.
	settleDelay = 250 * time.Millisecond
	// longestDelay bounds how long a change waits while typing goes on:
	// the most a crash could take back.
	longestDelay = time.Second
	// retryDelay paces the attempts after a failed write; nothing pending
	// is dropped meanwhile.
	retryDelay = 2 * time.Second
)

// ErrHeld reports a page's content not written because what would be on
// disk does not load back as the page in memory: its disk keeps the last
// good save.
var ErrHeld = errors.New("storage: a page was held back unsaved")

// Saver writes the notebook as it changes, off the caller's thread. Callers
// hand it values it owns from then on; memory remains the truth, and what is
// pending stays pending until it is on disk.
type Saver struct {
	store *Store

	mu      sync.Mutex
	pending map[PageKey]Summary
	// content is each page's newest snapshot to save; formats holds optional
	// explicit format overrides; saved is the last snapshot on disk.
	content  map[PageKey]*doc.Snapshot
	formats  map[PageKey]syntax.FormatID
	saved    map[PageKey]*doc.Snapshot
	deleted  map[PageKey]bool
	library  *library.Records
	layout   *Layout
	settings []byte
	// written is the words written on each day changed since the last write.
	written map[string]int
	// viewed is when the pages looked at since the last write were.
	viewed  map[PageKey]time.Time
	first   time.Time
	last    time.Time
	flushes []chan error
	err     error
	// backupErr is the last backup's failure: the notebook itself is saved,
	// only its copy is behind.
	backupErr error
	// watch is told after each attempt to write.
	watch func()
	// onCompacted is called with post-save compacted snapshots (zero *doc.Node
	// churn via WithProvenance) so open engines can swap provenance cleanly.
	onCompacted func(PageKey, *doc.Snapshot)
	closing     bool
	wake        chan struct{}
	done        chan struct{}

	// wrote is whether anything was written since the last backup.
	wrote      bool
	lastBackup time.Time
	now        func() time.Time
	// verify overrides round-trip verification before writing to disk when non-nil (tests).
	verify func(prev, next *doc.Snapshot, raw []byte) error
}

// Autosave starts saving the notebook.
func (s *Store) Autosave() *Saver {
	saver := &Saver{
		store:      s,
		pending:    map[PageKey]Summary{},
		content:    map[PageKey]*doc.Snapshot{},
		formats:    map[PageKey]syntax.FormatID{},
		saved:      map[PageKey]*doc.Snapshot{},
		deleted:    map[PageKey]bool{},
		viewed:     map[PageKey]time.Time{},
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
		lastBackup: time.Now(),
		now:        time.Now,
	}
	go saver.run()
	return saver
}

// OnCompacted registers fn to be called (on the saver's goroutine) after each
// successful plain-file save with the post-save compacted snapshot sharing all
// *doc.Node pointers with the saved snapshot.
func (v *Saver) OnCompacted(fn func(key PageKey, compacted *doc.Snapshot)) {
	v.mu.Lock()
	v.onCompacted = fn
	v.mu.Unlock()
}

// Page asks for a page's record to be saved with its summary. A later call
// before the write replaces it.
func (v *Saver) Page(key PageKey, summary Summary) {
	v.mu.Lock()
	v.pending[key] = summary
	v.touch()
	v.mu.Unlock()
}

// CancelContent drops any queued-but-unwritten content or summary write for
// key. Used when an external disk conflict pauses autosave so a previously
// debounced local edit cannot overwrite the external file on disk.
func (v *Saver) CancelContent(key PageKey) {
	if v == nil {
		return
	}
	v.mu.Lock()
	delete(v.content, key)
	delete(v.pending, key)
	delete(v.formats, key)
	v.mu.Unlock()
}

// Content asks for a page's content to be saved with its summary. The
// snapshot is immutable; encoding it runs on the saver's goroutine.
func (v *Saver) Content(key PageKey, summary Summary, snap *doc.Snapshot) {
	v.mu.Lock()
	v.pending[key] = summary
	v.content[key] = snap
	v.touch()
	v.mu.Unlock()
}

// ContentWithFormat asks for a page's content to be saved in an explicit
// plain-text format (FormatIn or FormatMarkdown).
func (v *Saver) ContentWithFormat(key PageKey, format syntax.FormatID, summary Summary, snap *doc.Snapshot) {
	v.mu.Lock()
	v.pending[key] = summary
	v.content[key] = snap
	v.formats[key] = format
	v.touch()
	v.mu.Unlock()
}

// Loaded tells the saver what is on disk for a page.
func (v *Saver) Loaded(key PageKey, snap *doc.Snapshot) {
	v.mu.Lock()
	v.saved[key] = snap
	v.mu.Unlock()
}

// Upgraded tells the saver that key was upgraded synchronously on disk (e.g.
// md -> in), clearing any stale queued content/format for key and recording
// the new compacted snapshot as saved.
func (v *Saver) Upgraded(key PageKey, compacted *doc.Snapshot) {
	v.mu.Lock()
	delete(v.pending, key)
	delete(v.content, key)
	delete(v.formats, key)
	if compacted != nil {
		v.saved[key] = compacted
	}
	v.mu.Unlock()
}

// Delete asks for a page to be removed from disk for good. A change of it
// still pending goes with it.
func (v *Saver) Delete(key PageKey) {
	v.mu.Lock()
	delete(v.pending, key)
	delete(v.content, key)
	delete(v.formats, key)
	delete(v.viewed, key)
	v.deleted[key] = true
	v.touch()
	v.mu.Unlock()
}

// Library asks for the library's filing to be saved. The saver copies the
// records before returning, so the caller may reuse them immediately.
func (v *Saver) Library(records library.Records) {
	records.Groups = slices.Clone(records.Groups)
	records.Sheets = slices.Clone(records.Sheets)
	v.mu.Lock()
	v.library = &records
	v.touch()
	v.mu.Unlock()
}

// Layout asks for the notebook's layout to be saved. The saver copies it
// before returning.
func (v *Saver) Layout(layout Layout) {
	layout = layout.clone()
	v.mu.Lock()
	v.layout = &layout
	v.touch()
	v.mu.Unlock()
}

// Settings asks for the app's settings record to be saved. The saver
// copies it before returning.
func (v *Saver) Settings(data []byte) {
	data = slices.Clone(data)
	v.mu.Lock()
	v.settings = data
	v.touch()
	v.mu.Unlock()
}

// Written asks for the words written on day (DayOf) to be kept as words.
// A later call for the day before the write replaces it.
func (v *Saver) Written(day string, words int) {
	v.mu.Lock()
	if v.written == nil {
		v.written = map[string]int{}
	}
	v.written[day] = words
	v.touch()
	v.mu.Unlock()
}

// Viewed asks for at to be kept as when a page was last viewed, which
// changes nothing else of it. A later call before the write replaces it.
func (v *Saver) Viewed(key PageKey, at time.Time) {
	v.mu.Lock()
	v.viewed[key] = at
	v.touch()
	v.mu.Unlock()
}

func (v *Saver) touch() {
	now := v.now()
	if v.first.IsZero() {
		v.first = now
	}
	v.last = now
	v.signal()
}

func (v *Saver) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// Flush writes everything pending now and reports how that went.
func (v *Saver) Flush() error {
	answer := make(chan error, 1)
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return ErrClosed
	}
	v.flushes = append(v.flushes, answer)
	v.signal()
	v.mu.Unlock()
	return <-answer
}

// Err is the last write's failure, or nil once a write succeeds again.
func (v *Saver) Err() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.err
}

// BackupErr is the last backup's failure, or nil once one succeeds again.
func (v *Saver) BackupErr() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.backupErr
}

// Watch has fn called, from the saver's goroutine, after each attempt to
// write and back up, for Err and BackupErr to be read anew.
func (v *Saver) Watch(fn func()) {
	v.mu.Lock()
	v.watch = fn
	v.mu.Unlock()
}

// Close writes everything pending, takes a backup when the notebook
// changed, and stops. It reports a write that could not be made.
func (v *Saver) Close() error {
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		<-v.done
		return v.Err()
	}
	v.closing = true
	v.signal()
	v.mu.Unlock()
	<-v.done
	return v.Err()
}

func (v *Saver) run() {
	defer close(v.done)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		v.mu.Lock()
		urgent := v.closing || len(v.flushes) > 0
		dirty := len(v.pending) > 0 || len(v.deleted) > 0 || v.library != nil || v.layout != nil || v.settings != nil || v.written != nil || len(v.viewed) > 0
		var wait time.Duration
		if dirty && !urgent {
			now := v.now()
			wait = min(v.last.Add(settleDelay).Sub(now), v.first.Add(longestDelay).Sub(now))
			if v.err != nil {
				wait = max(wait, retryDelay-now.Sub(v.last))
			}
		}
		closing := v.closing
		v.mu.Unlock()

		switch {
		case urgent || dirty && wait <= 0:
			err := v.writePending()
			if err == nil {
				v.backup(closing)
			}
			v.answer(err)
			v.mu.Lock()
			watch := v.watch
			v.mu.Unlock()
			if watch != nil && !closing {
				watch()
			}
			if closing {
				return
			}
			if err != nil {
				timer.Reset(retryDelay)
				select {
				case <-timer.C:
				case <-v.wake:
					timer.Stop()
				}
			}
		case dirty:
			timer.Reset(wait)
			select {
			case <-timer.C:
			case <-v.wake:
				timer.Stop()
			}
		default:
			<-v.wake
		}
	}
}

func (v *Saver) writePending() error {
	v.mu.Lock()
	pending, deleted, records, layout, settings, written := v.pending, v.deleted, v.library, v.layout, v.settings, v.written
	content, formats, viewed := v.content, v.formats, v.viewed
	saved := maps.Clone(v.saved)
	onCompacted := v.onCompacted
	v.pending, v.deleted, v.library, v.layout, v.settings, v.written = map[PageKey]Summary{}, map[PageKey]bool{}, nil, nil, nil, nil
	v.content, v.formats, v.viewed = map[PageKey]*doc.Snapshot{}, map[PageKey]syntax.FormatID{}, map[PageKey]time.Time{}
	v.first = time.Time{}
	v.mu.Unlock()
	if len(pending) == 0 && len(deleted) == 0 && records == nil && layout == nil && settings == nil && written == nil && len(viewed) == 0 {
		return nil
	}
	work := change{library: records, layout: layout, settings: settings, written: written, viewed: viewed}
	held := map[PageKey]error{}
	for key, summary := range pending {
		w := pageWrite{key: key, summary: summary, format: formats[key]}
		if snap, ok := content[key]; ok {
			format := w.format
			if format == 0 {
				if _, existingFmt, found := v.store.PagePath(key); found && existingFmt != 0 {
					format = existingFmt
				} else {
					format = FormatIn
				}
			}
			w.format = format
			var raw []byte
			var err error
			untouched := false
			if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(format) {
				raw = sf.Bytes
				untouched = sf.Hash != ([32]byte{})
			} else {
				raw, err = emitPlainBytes(snap, format)
				if err != nil {
					held[key] = fmt.Errorf("%w: page %d: %w", ErrHeld, key, err)
					continue
				}
			}
			var reparsed *doc.Snapshot
			var verifyErr error
			if v.verify != nil && format == FormatIn {
				verifyErr = v.verify(saved[key], snap, raw)
			} else if !untouched {
				reparsed, verifyErr = verifyAndParseContent(format, saved[key], snap, raw)
			}
			if verifyErr != nil {
				held[key] = fmt.Errorf("%w: page %d: %w", ErrHeld, key, verifyErr)
				continue
			}
			w.snap = snap
			w.raw = raw
			w.hasRaw = true
			w.reparsed = reparsed
		}
		work.pages = append(work.pages, w)
	}
	for key := range deleted {
		work.deleted = append(work.deleted, key)
	}
	compacted, err := v.store.write(context.Background(), work, v.now())
	v.mu.Lock()
	if err != nil {
		for key, summary := range pending {
			if _, newer := v.pending[key]; !newer && !v.deleted[key] {
				v.pending[key] = summary
			}
			if _, newer := v.content[key]; !newer && !v.deleted[key] {
				if snap, ok := content[key]; ok {
					v.content[key] = snap
				}
				if f, ok := formats[key]; ok {
					v.formats[key] = f
				}
			}
		}
		for key := range deleted {
			v.deleted[key] = true
		}
		if v.library == nil {
			v.library = records
		}
		if v.layout == nil {
			v.layout = layout
		}
		if v.settings == nil {
			v.settings = settings
		}
		for day, words := range written {
			if _, newer := v.written[day]; !newer {
				if v.written == nil {
					v.written = map[string]int{}
				}
				v.written[day] = words
			}
		}
		for key, at := range viewed {
			if _, newer := v.viewed[key]; !newer && !v.deleted[key] {
				v.viewed[key] = at
			}
		}
		if v.first.IsZero() {
			v.first = v.now()
		}
		v.last = v.now()
		v.err = err
		v.mu.Unlock()
		return err
	}
	for key, snap := range content {
		if held[key] == nil {
			if comp := compacted[key]; comp != nil {
				v.saved[key] = comp
			} else {
				v.saved[key] = snap
			}
		}
	}
	for key := range deleted {
		delete(v.saved, key)
	}
	v.wrote = true
	v.err = nil
	if len(held) > 0 {
		var errs []error
		for key, herr := range held {
			if _, newer := v.pending[key]; !newer && !v.deleted[key] {
				v.pending[key] = pending[key]
			}
			if _, newer := v.content[key]; !newer && !v.deleted[key] {
				v.content[key] = content[key]
			}
			errs = append(errs, herr)
		}
		if v.first.IsZero() {
			v.first = v.now()
		}
		v.last = v.now()
		v.err = errors.Join(errs...)
	}
	retErr := v.err
	v.mu.Unlock()

	if onCompacted != nil {
		for key, comp := range compacted {
			if comp != nil {
				onCompacted(key, comp)
			}
		}
	}
	return retErr
}

func (v *Saver) backup(closing bool) {
	now := v.now()
	if !v.wrote || !closing && now.Sub(v.lastBackup) < backupInterval {
		return
	}
	err := v.store.backup(context.Background(), now)
	v.mu.Lock()
	v.backupErr = err
	v.mu.Unlock()
	if err == nil {
		v.wrote = false
		v.lastBackup = now
	}
}

func (v *Saver) answer(err error) {
	v.mu.Lock()
	flushes := v.flushes
	v.flushes = nil
	v.mu.Unlock()
	for _, answer := range flushes {
		answer <- err
	}
}
