package storage

import (
	"bytes"
	"crypto/sha256"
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

const (
	metaScanPrefixBytes = 512
	metaScanMaxBytes    = 4096
)

// Plain-text document formats supported as notebook file truth.
const (
	FormatIn       = syntax.FormatIn
	FormatMarkdown = syntax.FormatMarkdown
)

// DetectFormat identifies the document format from a file path's extension.
func DetectFormat(path string) (syntax.FormatID, bool) {
	return syntax.FormatForExt(filepath.Ext(path))
}

// FileExt returns the canonical file extension (including leading dot) for format.
func FileExt(format syntax.FormatID) string {
	if ext := format.Ext(); ext != "" {
		return ext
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
	raw, info, err := readFileWithStat(path)
	if err != nil {
		return nil, err
	}
	snap, err := parsePlainBytes(raw, format, caps)
	if err != nil {
		return nil, fmt.Errorf("storage: load %s: %w", filepath.Base(path), err)
	}
	var hash [32]byte
	if sf := snap.SourceFile(); sf != nil && sf.Hash != ([32]byte{}) && bytes.Equal(sf.Bytes, raw) {
		hash = sf.Hash
	} else {
		hash = sha256.Sum256(raw)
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

// readFileWithStat opens path once, stats the open descriptor, and reads the
// full file into a buffer sized from info.Size(), avoiding a second path-lookup
// os.Stat syscall.
func readFileWithStat(path string) ([]byte, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	size := int(info.Size())
	if int64(size) != info.Size() || size < 0 {
		size = 0
	}
	size++ // one extra byte so the final read observes io.EOF without growing
	if size < 512 {
		size = 512
	}
	data := make([]byte, 0, size)
	for {
		n, rerr := f.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				rerr = nil
			}
			return data, info, rerr
		}
		if len(data) >= cap(data) {
			d := append(data[:cap(data)], 0)
			data = d[:len(data)]
		}
	}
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
	fid       fileID
}

// SaveFile serializes snap in format, writes it atomically to path via
// temp+fsync+rename+dirsync, records (path, sha256) in echo for watcher
// suppression, and returns a post-save compacted *doc.Snapshot whose detached
// provenance points at the newly saved bytes with zero *doc.Node churn.
func SaveFile(path string, format syntax.FormatID, snap *doc.Snapshot, echo *EchoTable) (*SavedFile, error) {
	saved, err := savePreparedFile(path, format, snap, nil, false, nil, echo)
	if err != nil {
		return nil, err
	}
	// Copy Bytes when SaveFile borrowed an immutable UntouchedSource backing
	// slice so callers cannot mutate snap.SourceFile().Bytes through SavedFile.
	if sf := snap.SourceFile(); sf != nil && len(saved.Bytes) > 0 && &saved.Bytes[0] == &sf.Bytes[0] {
		saved.Bytes = bytes.Clone(saved.Bytes)
	}
	return saved, nil
}

// savePreparedFile writes a plain-text page atomically, reusing pre-emitted
// bytes (when hasPrepared is true) and/or a verified reparsed snapshot (when
// non-nil) to eliminate duplicate emits, hashes, and parses during autosave.
func savePreparedFile(path string, format syntax.FormatID, snap *doc.Snapshot, prepared []byte, hasPrepared bool, reparsed *doc.Snapshot, echo *EchoTable) (*SavedFile, error) {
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
	out := prepared
	if !hasPrepared {
		if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(format) {
			out = sf.Bytes
		} else {
			var err error
			out, err = emitPlainBytes(snap, format)
			if err != nil {
				return nil, fmt.Errorf("storage: emit %s: %w", filepath.Base(path), err)
			}
		}
	}

	var hash [32]byte
	if reparsed != nil && reparsed.SourceFile() != nil && reparsed.SourceFile().Format == uint8(format) && reparsed.SourceFile().Hash != ([32]byte{}) && bytes.Equal(reparsed.SourceFile().Bytes, out) {
		hash = reparsed.SourceFile().Hash
	} else if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(format) && sf.Hash != ([32]byte{}) && bytes.Equal(sf.Bytes, out) {
		hash = sf.Hash
	} else {
		hash = sha256.Sum256(out)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// Record before publication so an eager filesystem watcher cannot race
	// ahead of the echo table; remove on failure and refresh after rename.
	if echo != nil {
		echo.Record(path, hash)
	}
	err := writePreparedFile(path, func(w io.Writer) error {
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
	var fid fileID
	if info, serr := os.Stat(path); serr == nil {
		size = info.Size()
		mtimeNS = info.ModTime().UnixNano()
		fid = fileIDFromInfo(path, info)
	}
	if !fid.valid() {
		fid = fileIDForPath(path)
	}
	compacted := compactProvenanceWith(snap, out, hash, format, reparsed)
	return &SavedFile{
		Path:      path,
		Format:    format,
		Bytes:     out,
		Hash:      hash,
		Size:      size,
		MtimeNS:   mtimeNS,
		Compacted: compacted,
		fid:       fid,
	}, nil
}

func parsePlainBytes(raw []byte, format syntax.FormatID, caps vocab.CapabilitySet) (*doc.Snapshot, error) {
	codec := syntax.CodecWith(format, nil, caps)
	if codec == nil {
		codec = syntax.CodecWith(FormatIn, nil, caps)
	}
	return codec.Parse(raw)
}

func emitPlainBytes(snap *doc.Snapshot, format syntax.FormatID) ([]byte, error) {
	codec := syntax.CodecFor(format)
	if codec == nil {
		codec = syntax.CodecFor(FormatIn)
	}
	return codec.EmitBytes(snap)
}

// compactProvenance reattaches fresh SourceFile + detached Provenance from
// the just-written bytes onto snap's existing node IDs via WithProvenance,
// releasing any older SourceFile buffers while preserving 100% of *doc.Node
// pointers and keeping Store/Presenter caches warm.
func compactProvenance(snap *doc.Snapshot, written []byte, hash [32]byte, format syntax.FormatID) *doc.Snapshot {
	return compactProvenanceWith(snap, written, hash, format, nil)
}

func compactProvenanceWith(snap *doc.Snapshot, written []byte, hash [32]byte, format syntax.FormatID, reparsed *doc.Snapshot) *doc.Snapshot {
	if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(format) && sf.Hash == hash && bytes.Equal(sf.Bytes, written) {
		return snap
	}
	if len(written) == 0 {
		return snap
	}
	if reparsed == nil || reparsed.SourceFile() == nil || reparsed.SourceFile().Format != uint8(format) || !bytes.Equal(reparsed.SourceFile().Bytes, written) {
		var err error
		reparsed, err = parsePlainBytes(written, format, 0)
		if err != nil || reparsed == nil || reparsed.SourceFile() == nil {
			return snap
		}
	}
	sf := *reparsed.SourceFile()
	sf.Hash = hash
	newFile := &sf
	entries := make(map[doc.ID]doc.Provenance, 16)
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
	if p.Raw.File != nil {
		p.Raw.File = f
	}
	if p.LeadTrivia.File != nil {
		p.LeadTrivia.File = f
	}
	if p.TrailTrivia.File != nil {
		p.TrailTrivia.File = f
	}
	return p
}

func trimUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func hasMetaHeaderPrefix(format syntax.FormatID, trimmed []byte) bool {
	switch format {
	case FormatIn:
		i := 0
		for i < len(trimmed) && trimmed[i] == '/' {
			i++
		}
		if i == 0 || !bytes.HasPrefix(trimmed[i:], []byte("meta")) {
			return false
		}
		rest := trimmed[i+len("meta"):]
		return len(rest) == 0 || rest[0] == '\n' || rest[0] == '\r' || rest[0] == ' ' || rest[0] == '\t'
	case FormatMarkdown:
		return bytes.HasPrefix(trimmed, []byte("---\n")) ||
			bytes.HasPrefix(trimmed, []byte("---\r\n")) ||
			bytes.HasPrefix(trimmed, []byte("+++\n")) ||
			bytes.HasPrefix(trimmed, []byte("+++\r\n"))
	default:
		return false
	}
}

// ScanMetaOnly reads at most the first ~512 bytes of a .in or .md file and
// scans its byte-0 metadata header (.in /meta or .md YAML/TOML frontmatter)
// without reading or parsing the body. If a metadata header starts at byte 0
// and extends past 512 bytes, it reads up to 4 KiB to complete the header.
func ScanMetaOnly(path string) (*syntax.MetaHeader, bool, error) {
	format, ok := DetectFormat(path)
	if !ok {
		return nil, false, nil
	}
	codec := syntax.CodecFor(format)
	if codec == nil {
		return nil, false, nil
	}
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
	trimmed := trimUTF8BOM(head)
	if hdr, ok := codec.ScanMeta(head); ok {
		// FormatIn treats an unclosed /meta at EOF as closed; if the header
		// reached the end of the 512 B prefix, expand to 4 KiB so long /meta
		// headers are not truncated.
		if n < len(buf) || format != FormatIn || hdr.EndByte+bytes.Count(trimmed, []byte{'\r'}) < len(trimmed)-1 {
			return hdr, true, nil
		}
	}
	if n == len(buf) && hasMetaHeaderPrefix(format, trimmed) {
		more := make([]byte, metaScanMaxBytes)
		copy(more, head)
		n2, rerr := io.ReadFull(f, more[n:])
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return nil, false, rerr
		}
		if hdr, ok := codec.ScanMeta(more[:n+n2]); ok {
			return hdr, true, nil
		}
	}
	return nil, false, nil
}

// verifyContent checks that serialized plain-text bytes round-trip cleanly.
func verifyContent(format syntax.FormatID, prev, next *doc.Snapshot, raw []byte) error {
	_, err := verifyAndParseContent(format, prev, next, raw)
	return err
}

// verifyAndParseContent parses serialized plain-text bytes in format, confirms
// round-trip fidelity, and returns the parsed snapshot so autosave compaction
// can reuse it without parsing a second time.
func verifyAndParseContent(format syntax.FormatID, _, next *doc.Snapshot, raw []byte) (*doc.Snapshot, error) {
	var schema *doc.Schema
	if next != nil {
		schema = next.Schema()
	}
	codec := syntax.CodecFor(format)
	if codec == nil {
		codec = syntax.CodecFor(FormatIn)
	}
	back, err := codec.ParseWith(raw, schema)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if sf, ok := back.UntouchedSource(); ok && sf.Format == uint8(format) && bytes.Equal(sf.Bytes, raw) {
		return back, nil
	}
	again, err := codec.EmitBytes(back)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if !bytes.Equal(again, raw) {
		return nil, fmt.Errorf("%w: round-trip mismatch", ErrCorrupt)
	}
	return back, nil
}

// CachedTask is one task item extracted from a sheet and keyed by its
// deterministic structural anchor ("#<id>" if FieldAnchor is set, else its
// slot/child block path such as "0.1.0"), independent of volatile node IDs.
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
				anchor := ""
				if v, ok := n.Attrs().Get(profile.FieldAnchor); ok && v.Text() != "" {
					anchor = "#" + v.Text()
				} else {
					var b strings.Builder
					for i, idx := range path {
						if i > 0 {
							b.WriteByte('.')
						}
						b.WriteString(strconv.Itoa(idx))
					}
					anchor = b.String()
				}
				text := ""
				if n.NumSlots() > 0 && n.Slot(0).IsInline() {
					text = strings.Join(strings.Fields(n.Slot(0).Content().Text()), " ")
				}
				out = append(out, CachedTask{
					Anchor: anchor,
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
