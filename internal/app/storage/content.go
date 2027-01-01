package storage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/syntax"
)

// pageContentFormat is the .in plain-text page encoding version stored in
// pages.format.
const pageContentFormat = 2

// ErrFormat reports a page encoded in a format this build does not read;
// it is not opened.
var ErrFormat = errors.New("storage: unknown page format")

// ErrCorrupt reports serialized page content that failed round-trip verification.
var ErrCorrupt = errors.New("storage: corrupt page content")

// contentWrite is a page's serialized .in document bytes and pre-order node IDs.
type contentWrite struct {
	root doc.ID
	seed uint64
	raw  []byte
	ids  []byte
}

func encodeNodeIDs(root *doc.Node) []byte {
	var out []byte
	var walk func(n *doc.Node)
	walk = func(n *doc.Node) {
		out = binary.AppendUvarint(out, uint64(n.ID()))
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				sl.Content().Nodes(func(_ int, child *doc.Node) bool {
					walk(child)
					return true
				})
				continue
			}
			for _, child := range sl.Children() {
				walk(child)
			}
		}
	}
	walk(root)
	return out
}

func decodeNodeIDs(b []byte) []doc.ID {
	var ids []doc.ID
	for len(b) > 0 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return nil
		}
		ids = append(ids, doc.ID(v))
		b = b[n:]
	}
	return ids
}

func reapplyNodeIDs(snap *doc.Snapshot, ids []doc.ID, seed uint64) (*doc.Snapshot, error) {
	if len(ids) == 0 {
		return snap, nil
	}
	count := 0
	var countWalk func(n *doc.Node)
	countWalk = func(n *doc.Node) {
		count++
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				sl.Content().Nodes(func(_ int, child *doc.Node) bool {
					countWalk(child)
					return true
				})
				continue
			}
			for _, child := range sl.Children() {
				countWalk(child)
			}
		}
	}
	countWalk(snap.Root())
	if count != len(ids) {
		return snap, nil
	}
	idx := 0
	var rebuild func(n *doc.Node) *doc.Node
	rebuild = func(n *doc.Node) *doc.Node {
		id := ids[idx]
		idx++
		slots := make([]doc.Slot, n.NumSlots())
		for i, sl := range n.Slots() {
			if sl.IsInline() {
				var items []doc.Item
				sl.Content().Each(func(_ int, it doc.Item) bool {
					if it.Node != nil {
						it.Node = rebuild(it.Node)
					}
					items = append(items, it)
					return true
				})
				slots[i] = doc.InlineSlot(items...)
				continue
			}
			kids := make([]*doc.Node, sl.Len())
			for j, child := range sl.Children() {
				kids[j] = rebuild(child)
			}
			slots[i] = doc.BlockSlot(kids...)
		}
		return doc.NewNodeWithID(id, n.Kind(), n.Attrs(), n.Ord(), slots...)
	}
	rebuilt := rebuild(snap.Root())
	return doc.NewSnapshot(snap.Schema(), snap.Marks(), rebuilt, seed)
}

func verifyContent(_, next *doc.Snapshot, raw []byte) error {
	back, err := syntax.ParseInWith(raw, next.Schema())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	again, err := syntax.EmitInBytes(back)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if !bytes.Equal(again, raw) {
		return fmt.Errorf("%w: round-trip mismatch", ErrCorrupt)
	}
	return nil
}

func writeContent(ctx context.Context, tx *sql.Tx, key PageKey, c *contentWrite) error {
	if _, err := tx.ExecContext(ctx, `UPDATE pages SET format = ?, root = ?, seed = ? WHERE id = ?`,
		pageContentFormat, int64(c.root), int64(c.seed), key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM nodes WHERE page = ?`, key); err != nil {
		return err
	}
	ids := c.ids
	if ids == nil {
		ids = []byte{}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO nodes (page, id, parent, slot, ord, kind, attrs, text, runs) VALUES (?, 0, 0, 0, '', 0, X'', ?, ?)`,
		key, string(c.raw), ids); err != nil {
		return err
	}
	return nil
}

// LoadPage reads a page's content and validates every node. A page never
// given content, or not yet written at all, returns nil: the caller starts
// it empty.
func (s *Store) LoadPage(key PageKey, schema *doc.Schema, _ *doc.Interner) (*doc.Snapshot, error) {
	ctx := context.Background()
	var format, root, seed int64
	err := s.db.QueryRowContext(ctx, `SELECT format, root, seed FROM pages WHERE id = ?`, key).Scan(&format, &root, &seed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if format == 0 {
		return nil, nil
	}
	if format != pageContentFormat {
		return nil, fmt.Errorf("%w: page %d has format %d", ErrFormat, key, format)
	}
	var raw string
	var runs []byte
	err = s.db.QueryRowContext(ctx, `SELECT text, runs FROM nodes WHERE page = ? AND id = 0`, key).Scan(&raw, &runs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snap, err := syntax.ParseInWith([]byte(raw), schema)
	if err != nil {
		return nil, fmt.Errorf("storage: page %d: %w", key, err)
	}
	if ids := decodeNodeIDs(runs); len(ids) > 0 {
		if restored, rerr := reapplyNodeIDs(snap, ids, uint64(seed)); rerr == nil {
			snap = restored
		}
	}
	return snap, nil
}
