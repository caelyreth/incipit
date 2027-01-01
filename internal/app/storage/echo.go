package storage

import (
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultEchoTTL = 10 * time.Second
	defaultEchoMax = 512
)

type echoKey struct {
	path string
	hash [32]byte
}

// EchoTable tracks recent self-writes keyed by (canonical path, sha256) so
// filesystem watchers can suppress echo reload notifications for files this
// process just wrote atomically. It is safe for concurrent use.
type EchoTable struct {
	mu      sync.Mutex
	entries map[echoKey]time.Time
	ttl     time.Duration
	maxSize int
	now     func() time.Time
}

// NewEchoTable constructs an EchoTable with default TTL and capacity bounds.
func NewEchoTable() *EchoTable {
	return &EchoTable{
		entries: map[echoKey]time.Time{},
		ttl:     defaultEchoTTL,
		maxSize: defaultEchoMax,
		now:     time.Now,
	}
}

func (t *EchoTable) initLocked() {
	if t.entries == nil {
		t.entries = map[echoKey]time.Time{}
	}
	if t.ttl <= 0 {
		t.ttl = defaultEchoTTL
	}
	if t.maxSize <= 0 {
		t.maxSize = defaultEchoMax
	}
	if t.now == nil {
		t.now = time.Now
	}
}

// Record marks (path, hash) as a self-write made by this process.
func (t *EchoTable) Record(path string, hash [32]byte) {
	if t == nil {
		return
	}
	canon := canonicalPath(path)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.initLocked()
	now := t.now()
	t.pruneLocked(now)
	key := echoKey{path: canon, hash: hash}
	t.entries[key] = now.Add(t.ttl)
	for len(t.entries) > t.maxSize {
		t.evictOldestLocked()
	}
}

// Remove deletes (path, hash) from the table (for example, if a staged write
// fails before publication).
func (t *EchoTable) Remove(path string, hash [32]byte) {
	if t == nil {
		return
	}
	canon := canonicalPath(path)
	t.mu.Lock()
	delete(t.entries, echoKey{path: canon, hash: hash})
	t.mu.Unlock()
}

// IsSelfWrite reports whether (path, hash) matches an unexpired self-write
// without consuming the entry (useful when OS watchers coalesce or duplicate
// events for a single atomic rename).
func (t *EchoTable) IsSelfWrite(path string, hash [32]byte) bool {
	if t == nil {
		return false
	}
	canon := canonicalPath(path)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.initLocked()
	key := echoKey{path: canon, hash: hash}
	exp, ok := t.entries[key]
	if !ok {
		return false
	}
	if !t.now().Before(exp) {
		delete(t.entries, key)
		return false
	}
	return true
}

// Consume reports whether (path, hash) matches an unexpired self-write and
// removes the entry on match.
func (t *EchoTable) Consume(path string, hash [32]byte) bool {
	if t == nil {
		return false
	}
	canon := canonicalPath(path)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.initLocked()
	key := echoKey{path: canon, hash: hash}
	exp, ok := t.entries[key]
	if !ok {
		return false
	}
	delete(t.entries, key)
	return t.now().Before(exp)
}

func (t *EchoTable) pruneLocked(now time.Time) {
	for k, exp := range t.entries {
		if !now.Before(exp) {
			delete(t.entries, k)
		}
	}
}

func (t *EchoTable) evictOldestLocked() {
	var oldestKey echoKey
	var oldestExp time.Time
	first := true
	for k, exp := range t.entries {
		if first || exp.Before(oldestExp) {
			oldestKey, oldestExp, first = k, exp, false
		}
	}
	if !first {
		delete(t.entries, oldestKey)
	}
}

// canonicalPath resolves symlinks on path or its existing ancestor directory
// so macOS /var vs /private/var paths match identically.
func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(resolvedDir, base)
	}
	return abs
}
