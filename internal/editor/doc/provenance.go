package doc

// SourceFile holds the immutable backing bytes of an opened plain file.
// Format is an opaque codec-defined tag (e.g., syntax.FormatID) used to guard
// untouched-source fast-path emission across formats.
type SourceFile struct {
	Bytes   []byte
	Hash    [32]byte
	Format  uint8
	HasCRLF bool
	HasBOM  bool
}

// SourceSlice is a zero-copy byte range inside a SourceFile.
type SourceSlice struct {
	File  *SourceFile
	Start uint32
	End   uint32
}

// Valid reports whether s names a valid byte range inside a SourceFile.
func (s SourceSlice) Valid() bool {
	return s.File != nil && s.Start <= s.End && int(s.End) <= len(s.File.Bytes)
}

// Len is the byte length of s, or 0 when invalid.
func (s SourceSlice) Len() int {
	if !s.Valid() {
		return 0
	}
	return int(s.End - s.Start)
}

// Bytes returns the underlying slice of bytes, or nil when invalid.
func (s SourceSlice) Bytes() []byte {
	if !s.Valid() {
		return nil
	}
	return s.File.Bytes[s.Start:s.End]
}

// StyleToken preserves concrete syntax choices for a node even after its
// Raw slice is cleared by an edit.
type StyleToken struct {
	Variant  uint8
	Delim    byte
	FenceLen uint8
	Indent   uint8
	Flags    uint8
}

// Provenance is a node's source backing and syntax style, stored detached
// from *Node pointers so autosave compaction never invalidates node caches.
// A zero SourceSlice (File == nil) means the slice is absent.
type Provenance struct {
	Raw         SourceSlice
	LeadTrivia  SourceSlice
	TrailTrivia SourceSlice
	OrigPrefix  string
	Style       StyleToken
}

// provChange records a provenance entry's prior state for undo restoration.
type provChange struct {
	id   ID
	had  bool
	prev Provenance
}

// Provenance returns the provenance recorded for node id, if any.
func (s *Snapshot) Provenance(id ID) (Provenance, bool) {
	return s.prov.get(id)
}

// SourceFile returns the backing file attached to s, if any.
func (s *Snapshot) SourceFile() *SourceFile { return s.file }

// UntouchedSource returns the snapshot's backing SourceFile and true when the
// document is completely unmodified since that SourceFile was attached (via
// WithProvenance or Builder.BuildSnapshot). Any transaction mutation clears
// this flag; an exact non-rebased undo back to the untouched state restores it.
func (s *Snapshot) UntouchedSource() (*SourceFile, bool) {
	if s == nil || !s.intact || s.file == nil {
		return nil, false
	}
	return s.file, true
}

// WithProvenance returns a new Snapshot sharing the exact same *Node tree,
// index, and Shape as s, with its detached provenance replaced by file and
// entries. Untouched node pointers stay identical, so caches remain warm.
// When file is non-nil, the returned snapshot is marked as untouched relative
// to file (UntouchedSource returns (file, true)); when file is nil, it is not.
func (s *Snapshot) WithProvenance(file *SourceFile, entries map[ID]Provenance) *Snapshot {
	var pt *trie[Provenance]
	if len(entries) > 8 {
		kvs := make([]trieKV[Provenance], 0, len(entries))
		for id, p := range entries {
			kvs = append(kvs, trieKV[Provenance]{key: id, value: p})
		}
		pt, _, _ = buildTrie(kvs, false)
	} else {
		for id, p := range entries {
			pt = pt.setMut(id, p)
		}
	}
	c := *s
	c.file = file
	c.prov = pt
	c.intact = file != nil
	return &c
}

// Provenance returns the provenance recorded for node id in tx, if any.
func (tx *Tx) Provenance(id ID) (Provenance, bool) {
	return tx.prov.get(id)
}

// SourceFile returns the backing file attached to tx, if any.
func (tx *Tx) SourceFile() *SourceFile { return tx.file }

// SetSourceFile sets the backing file attached to tx. Changing the backing
// file clears the untouched-source flag.
func (tx *Tx) SetSourceFile(file *SourceFile) {
	if tx.file != file {
		tx.intact = false
	}
	tx.file = file
}

// SetProvenance stores or replaces the provenance entry for node id in tx.
func (tx *Tx) SetProvenance(id ID, p Provenance) {
	tx.prov = tx.prov.set(id, p)
	tx.intact = false
	tx.provDirty = true
}

// ClearRaw clears Provenance.Raw for node id (preserving Style, trivia, and
// OrigPrefix) when provenance is attached. No-op when tx has no provenance.
func (tx *Tx) ClearRaw(id ID) {
	if tx.prov == nil {
		return
	}
	if p, ok := tx.prov.get(id); ok && p.Raw.File != nil {
		p.Raw = SourceSlice{}
		tx.prov = tx.prov.set(id, p)
		tx.intact = false
		tx.provDirty = true
	}
}

// dirtyProvenance clears Raw on nodes and ancestors mutated by step, deletes
// provenance for removed nodes, and records prior entries on step for undo.
func (tx *Tx) dirtyProvenance(step *Step) {
	var changes []provChange
	switch op := step.op.(type) {
	case EditText:
		if m, ok := step.mapping.(editTextMap); ok {
			for id := range m.gone {
				tx.deleteProv(id, &changes)
			}
		}
		tx.clearRawAncestors(op.At.Node, &changes)
	case MarkText:
		tx.clearRawAncestors(op.At.Node, &changes)
	case Transfer:
		tx.clearRawAncestors(op.From.Node, &changes)
		tx.clearRawAncestors(op.To.Node, &changes)
	case SetNode:
		tx.clearRawAncestors(op.ID, &changes)
	case Insert:
		tx.clearRawAncestors(op.Parent, &changes)
	case Remove:
		if m, ok := step.mapping.(removeMap); ok {
			for id := range m.gone {
				tx.deleteProv(id, &changes)
			}
		}
		for _, ref := range step.slots {
			tx.clearRawAncestors(ref.Node, &changes)
		}
	case Move:
		// Preserve the moved node's own Raw & OrigPrefix for mechanical
		// container prefix rewriting; dirty only old and new parents.
		for _, ref := range step.slots {
			tx.clearRawAncestors(ref.Node, &changes)
		}
	}
	if len(changes) > 0 {
		step.provUndo = changes
		step.provFile = tx.file
	}
}

func (tx *Tx) clearRawAncestors(id ID, changes *[]provChange) {
	for cur := id; cur != 0; {
		if p, ok := tx.prov.get(cur); ok && p.Raw.File != nil {
			*changes = append(*changes, provChange{id: cur, had: true, prev: p})
			p.Raw = SourceSlice{}
			tx.prov = tx.prov.set(cur, p)
		}
		parent, _, ok := tx.Parent(cur)
		if !ok {
			return
		}
		cur = parent
	}
}

func (tx *Tx) deleteProv(id ID, changes *[]provChange) {
	if p, ok := tx.prov.get(id); ok {
		*changes = append(*changes, provChange{id: id, had: true, prev: p})
		tx.prov = tx.prov.delete(id)
	}
}

// applyProvChanges restores prior provenance entries recorded in changes and
// returns the inverse delta for any entries whose value actually changed.
func (tx *Tx) applyProvChanges(changes []provChange) []provChange {
	var inv []provChange
	for i := len(changes) - 1; i >= 0; i-- {
		ch := changes[i]
		cur, had := tx.prov.get(ch.id)
		if had == ch.had && (!had || cur == ch.prev) {
			continue
		}
		inv = append(inv, provChange{id: ch.id, had: had, prev: cur})
		if ch.had {
			tx.prov = tx.prov.set(ch.id, ch.prev)
		} else {
			tx.prov = tx.prov.delete(ch.id)
		}
	}
	return inv
}
