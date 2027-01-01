package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

var (
	// ErrFormat reports a file encoded in a format this build does not read.
	ErrFormat = errors.New("storage: unknown page format")
	// ErrCorrupt reports serialized page content that failed round-trip verification.
	ErrCorrupt = errors.New("storage: corrupt page content")
)

const metaScanPrefixBytes = 512

// Plain-text document formats supported as notebook file truth.
const (
	FormatIn       = syntax.FormatIn
	FormatMarkdown = syntax.FormatMarkdown
)

// DetectFormat identifies the document format from a file path's extension.
func DetectFormat(path string) (syntax.FormatID, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".in":
		return FormatIn, true
	case ".md", ".markdown", ".mdown", ".mkd":
		return FormatMarkdown, true
	default:
		return 0, false
	}
}

// FileExt returns the canonical file extension (including leading dot) for format.
func FileExt(format syntax.FormatID) string {
	if format == FormatMarkdown {
		return ".md"
	}
	return ".in"
}

// LoadedFile is a plain-text document loaded from disk with its detached
// provenance and file metadata.
type LoadedFile struct {
	Path     string
	Format   syntax.FormatID
	Snapshot *doc.Snapshot
	Hash     [32]byte
	Size     int64
	MtimeNS  int64
}

// LoadFile reads a plain .in or .md file from path and parses it into a
// validated *doc.Snapshot with detached Model C+ provenance. When caps is 0,
// the format's default capability set (CapsIn or CapsMarkdown) is used.
func LoadFile(path string, caps vocab.CapabilitySet) (*LoadedFile, error) {
	format, ok := DetectFormat(path)
	if !ok {
		if caps == vocab.CapsMarkdown {
			format = FormatMarkdown
		} else {
			format = FormatIn
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	snap, err := parsePlainBytes(raw, format, caps)
	if err != nil {
		return nil, fmt.Errorf("storage: load %s: %w", filepath.Base(path), err)
	}
	return &LoadedFile{
		Path:     path,
		Format:   format,
		Snapshot: snap,
		Hash:     hash,
		Size:     info.Size(),
		MtimeNS:  info.ModTime().UnixNano(),
	}, nil
}

// SavedFile is the outcome of an atomic plain-file save, including the
// post-save compacted snapshot sharing all *doc.Node pointers with the input.
type SavedFile struct {
	Path      string
	Format    syntax.FormatID
	Bytes     []byte
	Hash      [32]byte
	Size      int64
	MtimeNS   int64
	Compacted *doc.Snapshot
}

// SaveFile serializes snap in format, writes it atomically to path via
// temp+fsync+rename+dirsync, records (path, sha256) in echo for watcher
// suppression, and returns a post-save compacted *doc.Snapshot whose detached
// provenance points at the newly saved bytes with zero *doc.Node churn.
func SaveFile(path string, format syntax.FormatID, snap *doc.Snapshot, echo *EchoTable) (*SavedFile, error) {
	if snap == nil {
		return nil, fmt.Errorf("storage: save %s: nil snapshot", filepath.Base(path))
	}
	if format == 0 {
		if detected, ok := DetectFormat(path); ok {
			format = detected
		} else {
			format = FormatIn
		}
	}
	out, err := emitPlainBytes(snap, format)
	if err != nil {
		return nil, fmt.Errorf("storage: emit %s: %w", filepath.Base(path), err)
	}
	hash := sha256.Sum256(out)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// Record before publication so an eager filesystem watcher cannot race
	// ahead of the echo table; remove on failure and refresh after rename.
	if echo != nil {
		echo.Record(path, hash)
	}
	err = writePreparedFile(path, func(w io.Writer) error {
		if len(out) == 0 {
			return nil
		}
		_, werr := w.Write(out)
		return werr
	}, nil)
	if err != nil {
		if echo != nil {
			echo.Remove(path, hash)
		}
		return nil, err
	}
	if echo != nil {
		echo.Record(path, hash)
	}
	var size int64 = int64(len(out))
	var mtimeNS int64
	if info, serr := os.Stat(path); serr == nil {
		size = info.Size()
		mtimeNS = info.ModTime().UnixNano()
	}
	compacted := compactProvenance(snap, out, hash, format)
	return &SavedFile{
		Path:      path,
		Format:    format,
		Bytes:     out,
		Hash:      hash,
		Size:      size,
		MtimeNS:   mtimeNS,
		Compacted: compacted,
	}, nil
}

func parsePlainBytes(raw []byte, format syntax.FormatID, caps vocab.CapabilitySet) (*doc.Snapshot, error) {
	switch format {
	case FormatMarkdown:
		if caps == 0 || caps == vocab.CapsMarkdown {
			return syntax.ParseMD(raw)
		}
		return syntax.NewMDCodecWithSchema(profile.SchemaFor(caps), caps).Parse(raw)
	default:
		if caps == 0 || caps == vocab.CapsIn {
			return syntax.ParseIn(raw)
		}
		return syntax.NewIncCodecWithSchema(profile.SchemaFor(caps), caps).Parse(raw)
	}
}

func emitPlainBytes(snap *doc.Snapshot, format syntax.FormatID) ([]byte, error) {
	switch format {
	case FormatMarkdown:
		return syntax.EmitMDBytes(snap)
	default:
		return syntax.EmitInBytes(snap)
	}
}

// compactProvenance reattaches fresh SourceFile + detached Provenance from
// the just-written bytes onto snap's existing node IDs via WithProvenance,
// releasing any older SourceFile buffers while preserving 100% of *doc.Node
// pointers and keeping Store/Presenter caches warm.
func compactProvenance(snap *doc.Snapshot, written []byte, hash [32]byte, format syntax.FormatID) *doc.Snapshot {
	reparsed, err := parsePlainBytes(written, format, 0)
	if err != nil || reparsed == nil || reparsed.SourceFile() == nil {
		return snap
	}
	sf := *reparsed.SourceFile()
	sf.Hash = hash
	newFile := &sf
	entries := map[doc.ID]doc.Provenance{}
	alignProvenance(snap.Root(), reparsed.Root(), reparsed, newFile, entries)
	return snap.WithProvenance(newFile, entries)
}

func alignProvenance(dst, src *doc.Node, reparsed *doc.Snapshot, newFile *doc.SourceFile, entries map[doc.ID]doc.Provenance) {
	if dst == nil || src == nil || dst.Kind() != src.Kind() {
		return
	}
	if prov, ok := reparsed.Provenance(src.ID()); ok {
		entries[dst.ID()] = rebindSourceFile(prov, newFile)
	}
	if dst.NumSlots() != src.NumSlots() {
		return
	}
	for si := 0; si < dst.NumSlots(); si++ {
		ds, ss := dst.Slot(si), src.Slot(si)
		if ds.IsInline() != ss.IsInline() {
			continue
		}
		if ds.IsInline() {
			var dNodes, sNodes []*doc.Node
			ds.Content().Each(func(_ int, it doc.Item) bool {
				if it.Node != nil {
					dNodes = append(dNodes, it.Node)
				}
				return true
			})
			ss.Content().Each(func(_ int, it doc.Item) bool {
				if it.Node != nil {
					sNodes = append(sNodes, it.Node)
				}
				return true
			})
			if len(dNodes) == len(sNodes) {
				for i := range dNodes {
					alignProvenance(dNodes[i], sNodes[i], reparsed, newFile, entries)
				}
			}
			continue
		}
		dk, sk := ds.Children(), ss.Children()
		if len(dk) != len(sk) {
			continue
		}
		for i := range dk {
			alignProvenance(dk[i], sk[i], reparsed, newFile, entries)
		}
	}
}

func rebindSourceFile(p doc.Provenance, f *doc.SourceFile) doc.Provenance {
	if p.Raw != nil {
		c := *p.Raw
		c.File = f
		p.Raw = &c
	}
	if p.LeadTrivia != nil {
		c := *p.LeadTrivia
		c.File = f
		p.LeadTrivia = &c
	}
	if p.TrailTrivia != nil {
		c := *p.TrailTrivia
		c.File = f
		p.TrailTrivia = &c
	}
	return p
}

// ScanMetaOnly reads at most the first ~512 bytes of a .in file and scans its
// byte-0 /meta block without reading or parsing the body. If /meta is present
// and extends past 512 bytes, it reads up to 4 KiB to complete the header.
func ScanMetaOnly(path string) (*syntax.MetaHeader, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	var buf [metaScanPrefixBytes]byte
	n, err := io.ReadFull(f, buf[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false, err
	}
	head := buf[:n]
	if hdr, ok := syntax.ParseMetaOnly(head); ok {
		return hdr, true, nil
	}
	// If the file starts with "/meta" (or BOM + "/meta") and reached 512 bytes
	// without closing, read a larger header prefix (up to 4 KiB).
	trimmed := head
	if len(trimmed) >= 3 && trimmed[0] == 0xEF && trimmed[1] == 0xBB && trimmed[2] == 0xBF {
		trimmed = trimmed[3:]
	}
	if n == len(buf) && bytes.HasPrefix(trimmed, []byte("/meta")) {
		more := make([]byte, 4096)
		copy(more, head)
		n2, rerr := io.ReadFull(f, more[n:])
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return nil, false, rerr
		}
		if hdr, ok := syntax.ParseMetaOnly(more[:n+n2]); ok {
			return hdr, true, nil
		}
	}
	return nil, false, nil
}

// verifyContent checks that serialized plain-text bytes round-trip cleanly.
func verifyContent(format syntax.FormatID, _, next *doc.Snapshot, raw []byte) error {
	var schema *doc.Schema
	if next != nil {
		schema = next.Schema()
	}
	var back *doc.Snapshot
	var err error
	if format == FormatMarkdown {
		back, err = syntax.ParseMDWith(raw, schema)
	} else {
		back, err = syntax.ParseInWith(raw, schema)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	again, err := emitPlainBytes(back, format)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if !bytes.Equal(again, raw) {
		return fmt.Errorf("%w: round-trip mismatch", ErrCorrupt)
	}
	return nil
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

// reapplyNodeIDs maps a freshly parsed snapshot onto cached pre-order node IDs
// (local UI selection hint in .nosync/cache.sqlite), preserving detached
// provenance on the remapped IDs.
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
	provEntries := map[doc.ID]doc.Provenance{}
	var rebuild func(n *doc.Node) *doc.Node
	rebuild = func(n *doc.Node) *doc.Node {
		id := ids[idx]
		idx++
		if p, ok := snap.Provenance(n.ID()); ok {
			provEntries[id] = p
		}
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
	if seed == 0 {
		seed = snap.Seed()
	}
	next, err := doc.NewSnapshot(snap.Schema(), snap.Marks(), rebuilt, seed)
	if err != nil {
		return nil, err
	}
	if sf := snap.SourceFile(); sf != nil {
		next = next.WithProvenance(sf, provEntries)
	}
	return next, nil
}

// CachedTask is one task item extracted from a sheet and keyed by its
// deterministic structural block path (e.g. "0.1.0"), independent of node IDs.
type CachedTask struct {
	Anchor string
	Text   string
	Done   bool
}

func collectTasks(root *doc.Node) []CachedTask {
	var out []CachedTask
	var path []int
	var walk func(n *doc.Node)
	walk = func(n *doc.Node) {
		if n.Kind() == profile.Item {
			if state := profile.TaskOf(n); state != profile.NoTask {
				var b strings.Builder
				for i, idx := range path {
					if i > 0 {
						b.WriteByte('.')
					}
					b.WriteString(strconv.Itoa(idx))
				}
				text := ""
				if n.NumSlots() > 0 && n.Slot(0).IsInline() {
					text = strings.Join(strings.Fields(n.Slot(0).Content().Text()), " ")
				}
				out = append(out, CachedTask{
					Anchor: b.String(),
					Text:   text,
					Done:   state == profile.TaskDone,
				})
			}
		}
		for si, sl := range n.Slots() {
			if sl.IsInline() {
				continue
			}
			for ci, c := range sl.Children() {
				path = append(path, si, ci)
				walk(c)
				path = path[:len(path)-2]
			}
		}
	}
	walk(root)
	return out
}

func collectMediaRefs(root *doc.Node) []string {
	var refs []string
	var walk func(n *doc.Node)
	walk = func(n *doc.Node) {
		if n.Kind() == profile.Figure {
			if m := profile.ShapeOf(n).Media; m != "" {
				refs = append(refs, m)
			}
		}
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				continue
			}
			for _, c := range sl.Children() {
				walk(c)
			}
		}
	}
	walk(root)
	slices.Sort(refs)
	return refs
}
