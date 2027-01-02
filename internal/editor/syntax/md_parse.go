package syntax

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

const maxMDNestingDepth = 32

// StyleToken flags stored in doc.Provenance.Style.Flags for Markdown nodes.
const (
	mdFlagOuterPipes    uint8 = 1 << 0
	mdFlagClosingHashes uint8 = 1 << 1
	mdFlagUpperTaskX    uint8 = 1 << 2
	mdFlagAngleDest     uint8 = 1 << 3
)

const (
	mdChInlineTrig uint8 = 1 << iota
	mdChTableTrig
	mdChPunct
	mdChSpace
	mdChAlpha
	mdChAlnum
	mdChHTMLName
	mdChTagStop
)

var mdCharTable [256]uint8

func init() {
	for _, c := range []byte{'\\', '`', '*', '_', '~', '[', '!', '<', '$', '&', '\n'} {
		mdCharTable[c] |= mdChInlineTrig
	}
	for _, c := range []byte{'\\', '`', '$', '|'} {
		mdCharTable[c] |= mdChTableTrig
	}
	for _, rng := range [][2]byte{{0x21, 0x2F}, {0x3A, 0x40}, {0x5B, 0x60}, {0x7B, 0x7E}} {
		for c := rng[0]; c <= rng[1]; c++ {
			mdCharTable[c] |= mdChPunct
		}
	}
	for _, c := range []byte{' ', '\t', '\n', '\r', '\v', '\f'} {
		mdCharTable[c] |= mdChSpace
	}
	for _, rng := range [][2]byte{{'a', 'z'}, {'A', 'Z'}} {
		for c := rng[0]; c <= rng[1]; c++ {
			mdCharTable[c] |= mdChAlpha | mdChAlnum | mdChHTMLName
		}
	}
	for c := byte('0'); c <= '9'; c++ {
		mdCharTable[c] |= mdChAlnum | mdChHTMLName
	}
	mdCharTable['-'] |= mdChHTMLName
	for _, c := range []byte{' ', '\t', '\n', '\r', '/', '>'} {
		mdCharTable[c] |= mdChTagStop
	}
}

// --- Phase 1 & 2 Native CommonMark/GFM Parser Core & Pool ---------------

type mdLine struct {
	origStart, origEnd   uint32
	innerStart, innerEnd uint32
}

type mdRefEntry struct {
	origLabel, url, title string
	blockID               doc.ID
}

type mdSpan struct{ start, end uint32 }

type mdTableDraft struct {
	cols []tableColSpec
	rows [][]mdSpan
}

type mdDraftNode struct {
	id         doc.ID
	kind       doc.Kind
	singleLine bool
	attrs      doc.Attrs
	literal    string
	inlineLns  []mdSpan
	children   []*mdDraftNode
	table      *mdTableDraft
}

type mdSlab[T any] struct {
	chunks   [][]T
	chunkIdx int
	pos      int
	initCap  int
	maxCap   int
}

func (s *mdSlab[T]) configure(initCap, maxCap int) {
	s.initCap, s.maxCap, s.chunkIdx, s.pos = min(max(initCap, 16), maxCap), maxCap, 0, 0
}

func (s *mdSlab[T]) allocOne() *T { return &s.allocSlice(1)[0] }

func (s *mdSlab[T]) allocSlice(n int) []T {
	if n == 0 {
		return nil
	}
	for s.chunkIdx < len(s.chunks) {
		cur := s.chunks[s.chunkIdx]
		if s.pos+n <= len(cur) {
			out := cur[s.pos : s.pos+n : s.pos+n]
			s.pos += n
			return out
		}
		if s.chunkIdx+1 >= len(s.chunks) {
			break
		}
		s.chunkIdx, s.pos = s.chunkIdx+1, 0
	}
	nextCap := s.initCap
	if len(s.chunks) > 0 {
		nextCap = min(len(s.chunks[len(s.chunks)-1])*2, s.maxCap)
	}
	if n > nextCap {
		return make([]T, n)
	}
	blk := make([]T, nextCap)
	s.chunks = append(s.chunks, blk)
	s.chunkIdx, s.pos = len(s.chunks)-1, n
	return blk[:n:n]
}

func (s *mdSlab[T]) copySlice(src []T) []T {
	if len(src) == 0 {
		return nil
	}
	dst := s.allocSlice(len(src))
	copy(dst, src)
	return dst
}

func (s *mdSlab[T]) reset(clearElems bool, maxTotal int) {
	if clearElems {
		for i := 0; i <= s.chunkIdx && i < len(s.chunks); i++ {
			used := len(s.chunks[i])
			if i == s.chunkIdx {
				used = s.pos
			}
			clear(s.chunks[i][:used])
		}
	}
	total, keep := 0, 0
	for keep < len(s.chunks) && total+len(s.chunks[keep]) <= maxTotal {
		total, keep = total+len(s.chunks[keep]), keep+1
	}
	if keep < len(s.chunks) {
		clear(s.chunks[keep:])
		s.chunks = s.chunks[:keep]
	}
	s.chunkIdx, s.pos = 0, 0
}

type mdLinkKey struct {
	url, title, refLabel string
	style                profile.LinkRefStyle
}

type mdMarkSpan struct {
	from, to int
	mask     uint8
	delim    byte
}

type mdParserState struct {
	codec                                            *MDCodec
	schema                                           *doc.Schema
	marks                                            *doc.Interner
	b                                                *doc.Builder
	attrs                                            *codecAttrCache
	sf                                               *doc.SourceFile
	src                                              []byte
	srcStr                                           string
	nextID                                           doc.ID
	srcClean, hasDelim, hasHTML, hasRefLink          bool
	hasSetext, hasIndCode, hasTilde, hasFM, hasTypst bool
	hasGFM, noSetext, sliceMode                      bool
	lastRefLabel                                     string
	emptyMS, codeMS                                  *doc.MarkSet
	markLUT                                          [32]*doc.MarkSet
}

type mdParser struct {
	mdParserState

	refs       map[string]mdRefEntry
	linkMS     map[mdLinkKey]*doc.MarkSet
	tableAttrs map[uint64]doc.Attrs

	// Slab arenas for parse-time draft AST structures.
	drafts    mdSlab[mdDraftNode]
	tables    mdSlab[mdTableDraft]
	spans     mdSlab[mdSpan]
	draftPtrs mdSlab[*mdDraftNode]
	tableCols mdSlab[tableColSpec]
	tableRows mdSlab[[]mdSpan]

	// Reusable scratch buffers (safe across recursion).
	topLinesBuf          []mdLine
	lineBuf              []mdLine
	draftPtrBuf          []*mdDraftNode
	spanBuf              []mdSpan
	colBuf               []tableColSpec
	rowBuf               [][]mdSpan
	joinedBuf, litBuf    []byte
	toksBuf, subToksBuf  []mdInlineTok
	delimIdx             []int
	markSpans            []mdMarkSpan
	markDelta            []int
	emDelim, strongDelim []byte
	itemBuf              []doc.Item
}

var mdParserPool = sync.Pool{
	New: func() any { return new(mdParser) },
}

func acquireMDParser(c *MDCodec, src []byte, srcStr string, sf *doc.SourceFile, marks *doc.Interner, noSetext, sliceMode bool) *mdParser {
	p := mdParserPool.Get().(*mdParser)
	if srcStr == "" && len(src) > 0 {
		srcStr = string(src)
	}
	nodeHint := max(len(src)/32, 16)
	p.mdParserState = mdParserState{
		codec:      c,
		schema:     c.schema,
		marks:      marks,
		b:          doc.NewBuilder(nodeHint),
		attrs:      &c.attrs,
		sf:         sf,
		src:        src,
		srcStr:     srcStr,
		srcClean:   isMDLiteralClean(src),
		hasDelim:   c.caps.Has(vocab.CapUnderscoreEmphasis),
		hasHTML:    c.caps.Has(vocab.CapOpaqueHTML),
		hasRefLink: c.caps.Has(vocab.CapRefLinks),
		hasSetext:  c.caps.Has(vocab.CapSetextHeading) && !noSetext,
		hasIndCode: c.caps.Has(vocab.CapIndentedCode),
		hasTilde:   c.caps.Has(vocab.CapTildeFence),
		hasFM:      c.caps.Has(vocab.CapFrontmatter),
		hasTypst:   c.caps.Has(vocab.CapMathTypst),
		hasGFM:     c.caps.Has(vocab.CapGFM),
		noSetext:   noSetext,
		sliceMode:  sliceMode,
		emptyMS:    marks.Empty(),
	}
	p.drafts.configure(len(src)/128, 4096)
	p.tables.configure(16, 1024)
	p.spans.configure(len(src)/64, 4096)
	p.draftPtrs.configure(len(src)/128, 4096)
	p.tableCols.configure(64, 1024)
	p.tableRows.configure(64, 1024)
	return p
}

func releaseMDParser(p *mdParser) {
	p.mdParserState = mdParserState{}
	p.refs = resetMap(p.refs, 512)
	p.linkMS = resetMap(p.linkMS, 512)
	p.tableAttrs = resetMap(p.tableAttrs, 512)
	p.drafts.reset(true, 32768)
	p.tables.reset(true, 4096)
	p.spans.reset(false, 65536)
	p.draftPtrs.reset(true, 32768)
	p.tableCols.reset(false, 8192)
	p.tableRows.reset(true, 8192)
	p.topLinesBuf = resetSlice(p.topLinesBuf, 131072)
	p.lineBuf = resetSlice(p.lineBuf, 32768)
	p.draftPtrBuf = clearResetSlice(p.draftPtrBuf, 32768)
	p.spanBuf = resetSlice(p.spanBuf, 4096)
	p.colBuf = resetSlice(p.colBuf, 256)
	p.rowBuf = clearResetSlice(p.rowBuf, 4096)
	p.joinedBuf = resetSlice(p.joinedBuf, 64<<10)
	p.litBuf = resetSlice(p.litBuf, 64<<10)
	p.toksBuf = clearResetSlice(p.toksBuf, 4096)
	p.subToksBuf = clearResetSlice(p.subToksBuf, 4096)
	p.delimIdx = resetSlice(p.delimIdx, 4096)
	p.markSpans = resetSlice(p.markSpans, 1024)
	p.markDelta = resetSlice(p.markDelta, 16384)
	p.emDelim = resetSlice(p.emDelim, 4096)
	p.strongDelim = resetSlice(p.strongDelim, 4096)
	p.itemBuf = clearResetSlice(p.itemBuf, 4096)
	mdParserPool.Put(p)
}

func (p *mdParser) newDraft(d mdDraftNode) *mdDraftNode {
	n := p.drafts.allocOne()
	*n = d
	return n
}

func (p *mdParser) singleSpan(sp mdSpan) []mdSpan {
	s := p.spans.allocSlice(1)
	s[0] = sp
	return s
}

func (p *mdParser) sliceStr(start, end uint32) string {
	if end <= start {
		return ""
	}
	if p.srcClean || isMDLiteralClean(p.src[start:end]) {
		return p.srcStr[start:end]
	}
	return sanitizeMDLiteral(p.src[start:end])
}

func (p *mdParser) allocID() doc.ID {
	if p.sliceMode {
		return 0
	}
	p.nextID++
	return p.nextID
}

func (p *mdParser) codeMarkSet() *doc.MarkSet { return internCodeMark(p.marks, &p.codeMS) }

func (p *mdParser) slice(start, end uint32) doc.SourceSlice {
	if p.sf == nil || end < start || int(end) > len(p.sf.Bytes) {
		return doc.SourceSlice{}
	}
	return doc.SourceSlice{File: p.sf, Start: start, End: end}
}

func (p *mdParser) setProv(id doc.ID, rawStart, rawEnd, leadStart, leadEnd uint32, origPrefix string, style doc.StyleToken) {
	if p.sliceMode {
		return
	}
	pr := doc.Provenance{Raw: p.slice(rawStart, rawEnd), OrigPrefix: origPrefix, Style: style}
	if leadEnd > leadStart {
		pr.LeadTrivia = p.slice(leadStart, leadEnd)
	}
	p.b.AddProv(id, pr)
}

func (p *mdParser) canon1(kind doc.Kind, num uint16, val doc.Value) doc.Attrs {
	return p.b.Attrs(p.schema, kind, doc.Field{Num: num, Value: val})
}

func (p *mdParser) canon2(kind doc.Kind, n1 uint16, v1 doc.Value, n2 uint16, v2 doc.Value) doc.Attrs {
	return p.b.Attrs(p.schema, kind, doc.Field{Num: n1, Value: v1}, doc.Field{Num: n2, Value: v2})
}

func (p *mdParser) linkMarkSet(url, title string, style profile.LinkRefStyle, refLabel string) *doc.MarkSet {
	key := mdLinkKey{url: url, title: title, refLabel: refLabel, style: style}
	if ms, ok := p.linkMS[key]; ok {
		return ms
	}
	if p.linkMS == nil {
		p.linkMS = make(map[mdLinkKey]*doc.MarkSet, 8)
	}
	var m [1]doc.Mark
	m[0] = doc.Mark{Kind: profile.Link, Attrs: buildLinkAttrs(p.b, url, title, style, refLabel)}
	ms := p.marks.Intern(m[:])
	p.linkMS[key] = ms
	return ms
}

func (p *mdParser) opaqueInline(flavor, raw, slotText string) *doc.Node {
	return p.b.Node(p.allocID(), profile.OpaqueInline,
		p.canon2(profile.OpaqueInline, profile.FieldFlavor, doc.Text(flavor), profile.FieldRaw, doc.Text(raw)),
		p.b.TextSlot(slotText, p.emptyMS))
}

func splitMDLinesInto(dst []mdLine, src []byte, startOff uint32) []mdLine {
	n := len(src)
	if cap(dst) == 0 {
		dst = make([]mdLine, 0, max(n/20, 16))
	} else {
		dst = dst[:0]
	}
	for pos := int(startOff); pos < n; {
		_, ce, _, next := nextLineBytes(src, pos)
		dst = append(dst, mdLine{uint32(pos), uint32(ce), uint32(pos), uint32(ce)})
		pos = next
	}
	return dst
}

func (p *mdParser) parseTopDrafts(src []byte, hasBOM bool) ([]*mdDraftNode, uint32) {
	if len(src) == 0 {
		return nil, 0
	}
	startOff := uint32(0)
	if hasBOM {
		startOff = 3
	}
	lines := splitMDLinesInto(p.topLinesBuf[:0], src, startOff)
	p.topLinesBuf = lines
	var fmDraft *mdDraftNode
	prevEnd, lineIdx := uint32(0), 0
	if p.hasFM && len(lines) >= 2 {
		if fmEnd, delim, ok := matchMDFrontmatter(src, lines); ok {
			bStart, bEnd := lines[0].origStart, lines[fmEnd].origEnd
			id := p.allocID()
			fmDraft = p.newDraft(mdDraftNode{
				id: id, kind: profile.OpaqueBlock,
				attrs:   p.canon1(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("frontmatter")),
				literal: p.sliceStr(bStart, bEnd),
			})
			p.setProv(id, bStart, bEnd, prevEnd, bStart, "", doc.StyleToken{Delim: delim, FenceLen: 3})
			prevEnd, lineIdx = bEnd, fmEnd+1
		}
	}
	_, bodyDrafts, lastEnd := p.parseBlockSlice(lines[lineIdx:], "", 0, prevEnd, false)
	if fmDraft == nil {
		return bodyDrafts, lastEnd
	}
	topDrafts := p.draftPtrs.allocSlice(len(bodyDrafts) + 1)
	topDrafts[0] = fmDraft
	copy(topDrafts[1:], bodyDrafts)
	return topDrafts, lastEnd
}

func (c *MDCodec) parseSliceNodes(src []byte, srcStr string, noSetext bool) ([]*doc.Node, *doc.Interner) {
	marks := doc.NewInterner()
	if len(src) == 0 {
		return nil, marks
	}
	p := acquireMDParser(c, src, srcStr, nil, marks, noSetext, true)
	defer releaseMDParser(p)
	topDrafts, _ := p.parseTopDrafts(src, hasUTF8BOM(src))
	return p.materializeSlice(topDrafts), marks
}

func (c *MDCodec) parse(src []byte, noSetext bool) (*doc.Snapshot, error) {
	marks := doc.NewInterner()
	rawCopy := bytes.Clone(src)
	hasBOM := hasUTF8BOM(rawCopy)
	nl := findNewline(rawCopy)
	hasCRLF := nl < len(rawCopy) && nl > 0 && rawCopy[nl-1] == '\r'
	var sf *doc.SourceFile
	if len(rawCopy) > 0 {
		sf = &doc.SourceFile{
			Bytes:   rawCopy,
			Hash:    sha256.Sum256(rawCopy),
			HasCRLF: hasCRLF,
			HasBOM:  hasBOM,
			Format:  uint8(FormatMarkdown),
		}
	}
	p := acquireMDParser(c, rawCopy, "", sf, marks, noSetext, false)
	defer releaseMDParser(p)
	rootID := p.allocID()
	topDrafts, lastEnd := p.parseTopDrafts(rawCopy, hasBOM)
	if len(rawCopy) > 0 && lastEnd < uint32(len(rawCopy)) {
		p.b.AddProv(rootID, doc.Provenance{TrailTrivia: p.slice(lastEnd, uint32(len(rawCopy)))})
	}
	topNodes := p.materializeSlice(topDrafts)
	root := p.b.Node(rootID, profile.Page, doc.Attrs{}, finishBlockSlot(p.b, topNodes))
	return p.b.BuildSnapshot(c.schema, marks, root, uint64(p.nextID)+1, sf, nil)
}

func (p *mdParser) materializeSlice(drafts []*mdDraftNode) []*doc.Node {
	out := make([]*doc.Node, len(drafts))
	for i, d := range drafts {
		out[i] = p.materialize(d)
	}
	return out
}

func (p *mdParser) materializeChildrenSlot(drafts []*mdDraftNode) doc.Slot {
	if len(drafts) == 0 {
		return doc.Slot{}
	}
	var buf [16]*doc.Node
	kids := nodeSliceCap(buf[:0], len(drafts))
	for _, c := range drafts {
		kids = append(kids, p.materialize(c))
	}
	return finishBlockSlot(p.b, kids)
}

func (p *mdParser) materialize(d *mdDraftNode) *doc.Node {
	switch d.kind {
	case profile.Paragraph, profile.Heading, profile.Figure:
		return p.b.Node(d.id, d.kind, d.attrs, p.parseMDInlineLinesSlot(d.inlineLns, d.singleLine))
	case profile.Divider:
		return p.b.Node(d.id, profile.Divider, d.attrs)
	case profile.Code, profile.Math, profile.OpaqueBlock:
		return p.b.Node(d.id, d.kind, d.attrs, p.b.TextSlot(d.literal, p.emptyMS))
	case profile.Quote, profile.List:
		return p.b.Node(d.id, d.kind, d.attrs, p.materializeChildrenSlot(d.children))
	case profile.Item:
		return p.b.Node(d.id, profile.Item, d.attrs,
			p.parseMDInlineLinesSlot(d.inlineLns, false),
			p.materializeChildrenSlot(d.children))
	case profile.Table:
		td := d.table
		numCols := max(len(td.cols), 1)
		var tableAttrs doc.Attrs
		if numCols <= 16 && len(td.cols) == numCols {
			key := uint64(numCols)
			allSimple := true
			for i, c := range td.cols {
				if c.width != 0 || c.fit || int(c.align) >= len(p.attrs.colAlign) {
					allSimple = false
					break
				}
				key |= uint64(c.align) << (5 + 2*uint(i))
			}
			if allSimple {
				if cached, ok := p.tableAttrs[key]; ok {
					tableAttrs = cached
				} else {
					var colRecBuf [16]doc.Attrs
					colRecs := colRecBuf[:numCols]
					for i, c := range td.cols {
						colRecs[i] = p.attrs.colAlign[c.align]
					}
					tableAttrs = p.canon2(profile.Table,
						profile.FieldColumns, doc.List(colRecs...),
						profile.FieldHeader, doc.Bool(true),
					)
					if p.tableAttrs == nil {
						p.tableAttrs = make(map[uint64]doc.Attrs, 8)
					}
					p.tableAttrs[key] = tableAttrs
				}
			}
		}
		if tableAttrs.Len() == 0 {
			var colRecBuf [16]doc.Attrs
			colRecs := appendTableColRecs(p.b, colRecBuf[:0], td.cols, numCols)
			tableAttrs = p.canon2(profile.Table,
				profile.FieldColumns, doc.List(colRecs...),
				profile.FieldHeader, doc.Bool(true),
			)
		}
		var rowBuf, cellBuf [16]*doc.Node
		rows := nodeSliceCap(rowBuf[:0], len(td.rows))
		for _, rawCells := range td.rows {
			cells := nodeSliceCap(cellBuf[:0], numCols)
			for c := range numCols {
				var sl doc.Slot
				if c < len(rawCells) && rawCells[c].end > rawCells[c].start {
					sl = p.parseMDInlineSpanSlot(rawCells[c], false)
				} else {
					sl = p.b.InlineSlot(nil)
				}
				cells = append(cells, p.b.Node(p.allocID(), profile.Cell, doc.Attrs{}, sl))
			}
			rows = append(rows, p.b.Node(p.allocID(), profile.Row, doc.Attrs{}, finishBlockSlot(p.b, cells)))
		}
		return p.b.Node(d.id, profile.Table, tableAttrs, finishBlockSlot(p.b, rows))
	}
	return p.b.Node(d.id, d.kind, d.attrs)
}

func isMDLiteralClean(b []byte) bool {
	n, i, checkedUTF8 := len(b), 0, false
	for i+8 <= n {
		w := loadLE64(b[i:])
		if hasZeroByte(w)|hasZeroByte(w^('\r'*ones64))|hasZeroByte(w^(doc.NodeByte*ones64)) != 0 {
			return false
		}
		if w&highs64 != 0 && !checkedUTF8 {
			checkedUTF8 = true
			if !utf8.Valid(b[i:]) {
				return false
			}
		}
		i += 8
	}
	for ; i < n; i++ {
		if c := b[i]; c == '\r' || c == 0 || c == doc.NodeByte {
			return false
		} else if c >= 0x80 && !checkedUTF8 {
			checkedUTF8 = true
			if !utf8.Valid(b[i:]) {
				return false
			}
		}
	}
	return true
}

func appendSanitizedMDBytes(dst, b []byte) []byte {
	if len(b) == 0 {
		return dst
	}
	if isMDLiteralClean(b) {
		return append(dst, b...)
	}
	for i := 0; i < len(b); {
		if c := b[i]; c < 0x80 {
			switch c {
			case '\r':
				dst = append(dst, '\n')
				if i+1 < len(b) && b[i+1] == '\n' {
					i++
				}
			case 0, doc.NodeByte:
				dst = utf8.AppendRune(dst, utf8.RuneError)
			default:
				dst = append(dst, c)
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && sz == 1 {
			dst = utf8.AppendRune(dst, utf8.RuneError)
		} else {
			dst = append(dst, b[i:i+sz]...)
		}
		i += sz
	}
	return dst
}

func writeSanitizedMD(sb *strings.Builder, b []byte) {
	if len(b) == 0 {
		return
	}
	if isMDLiteralClean(b) {
		sb.Write(b)
		return
	}
	var tmp [256]byte
	sb.Write(appendSanitizedMDBytes(tmp[:0], b))
}

func sanitizeMDLiteral(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if isMDLiteralClean(b) {
		return string(b)
	}
	var tmp [256]byte
	return string(appendSanitizedMDBytes(tmp[:0], b))
}

func sanitizeMDLiteralSeq[S byteSeq](s S) string {
	if len(s) == 0 {
		return ""
	}
	if bs, ok := any(s).([]byte); ok {
		return sanitizeMDLiteral(bs)
	}
	str := string(s)
	for i := 0; i < len(str); i++ {
		if c := str[i]; c == '\r' || c == 0 || c == doc.NodeByte || (c >= 0x80 && !utf8.ValidString(str[i:])) {
			var tmp [256]byte
			return string(appendSanitizedMDBytes(tmp[:0], []byte(str)))
		}
	}
	return str
}
