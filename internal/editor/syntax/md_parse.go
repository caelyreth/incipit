package syntax

import (
	"bytes"
	"crypto/sha256"
	"io"
	"strconv"
	"strings"
	"unicode"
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
	for c := byte('a'); c <= 'z'; c++ {
		mdCharTable[c] |= mdChAlpha | mdChAlnum | mdChHTMLName
	}
	for c := byte('A'); c <= 'Z'; c++ {
		mdCharTable[c] |= mdChAlpha | mdChAlnum | mdChHTMLName
	}
	for c := byte('0'); c <= '9'; c++ {
		mdCharTable[c] |= mdChAlnum | mdChHTMLName
	}
	mdCharTable['-'] |= mdChHTMLName
	for _, c := range []byte{' ', '\t', '\n', '\r', '/', '>'} {
		mdCharTable[c] |= mdChTagStop
	}
}

// MDCodec is the direct CommonMark/GFM minimal-diff FileCodec.
type MDCodec struct {
	caps   vocab.CapabilitySet
	schema *doc.Schema
	attrs  mdAttrCache
}

type mdAttrCache struct {
	para         doc.Attrs
	divider      doc.Attrs
	quote        doc.Attrs
	heading      [7]doc.Attrs // levels 1..6
	item         [3]doc.Attrs // NoTask, TaskOpen, TaskDone
	codeEmpty    doc.Attrs
	mathTeX      doc.Attrs
	mathTypst    doc.Attrs
	formulaTeX   doc.Attrs
	listBullet   doc.Attrs
	listOrdered1 doc.Attrs
	colAlign     [3]doc.Attrs // AlignStart, AlignCenter, AlignEnd
	delimUnder   doc.Attrs
}

func makeMDAttrCache(schema *doc.Schema) mdAttrCache {
	c := mdAttrCache{
		para:         schema.Canonical(profile.Paragraph, doc.Attrs{}),
		divider:      schema.Canonical(profile.Divider, doc.Attrs{}),
		quote:        schema.Canonical(profile.Quote, doc.Attrs{}),
		codeEmpty:    schema.Canonical(profile.Code, doc.Attrs{}),
		mathTeX:      schema.Canonical(profile.Math, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(profile.DialectTeX))})),
		mathTypst:    schema.Canonical(profile.Math, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(profile.DialectTypst))})),
		formulaTeX:   schema.Canonical(profile.Formula, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(profile.DialectTeX))})),
		listBullet:   schema.Canonical(profile.List, doc.MakeAttrs(doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(profile.Bullet))}, doc.Field{Num: profile.FieldListStart, Value: doc.Int(1)})),
		listOrdered1: schema.Canonical(profile.List, doc.MakeAttrs(doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(profile.Ordered))}, doc.Field{Num: profile.FieldListStart, Value: doc.Int(1)})),
		delimUnder:   doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')}),
	}
	for lv := 1; lv <= 6; lv++ {
		c.heading[lv] = schema.Canonical(profile.Heading, doc.MakeAttrs(doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(lv))}))
	}
	for t := profile.NoTask; t <= profile.TaskDone; t++ {
		c.item[t] = schema.Canonical(profile.Item, doc.MakeAttrs(doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(t))}))
	}
	c.colAlign[profile.AlignCenter] = doc.MakeAttrs(doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(profile.AlignCenter))})
	c.colAlign[profile.AlignEnd] = doc.MakeAttrs(doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(profile.AlignEnd))})
	return c
}

func NewMDCodec() *MDCodec {
	schema := profile.SchemaFor(vocab.CapsMarkdown)
	return &MDCodec{caps: vocab.CapsMarkdown, schema: schema, attrs: makeMDAttrCache(schema)}
}

func NewMDCodecWithSchema(schema *doc.Schema, caps vocab.CapabilitySet) *MDCodec {
	c := NewMDCodec()
	if schema != nil {
		c.schema = schema
		c.attrs = makeMDAttrCache(schema)
	}
	if caps != 0 {
		c.caps = caps
	}
	return c
}

var defaultMDCodec = NewMDCodec()

func (*MDCodec) Format() FormatID                     { return FormatMarkdown }
func (c *MDCodec) Capabilities() vocab.CapabilitySet  { return c.caps }
func (c *MDCodec) Schema() *doc.Schema                { return c.schema }
func (c *MDCodec) Parse(src []byte) (*doc.Snapshot, error) { return c.parse(src, false) }
func (c *MDCodec) Emit(w io.Writer, snap *doc.Snapshot) error { return c.emit(w, snap) }
func (c *MDCodec) ScanMeta(src []byte) (*MetaHeader, bool) {
	if !c.caps.Has(vocab.CapFrontmatter) {
		return nil, false
	}
	var hdr MetaHeader
	if !scanMDFrontmatterMeta(src, &hdr) {
		return nil, false
	}
	return &hdr, true
}
func (c *MDCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatMarkdown, caps, opts)
}

func ParseMD(src []byte) (*doc.Snapshot, error) { return defaultMDCodec.Parse(src) }
func ParseMDWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == defaultMDCodec.schema {
		return defaultMDCodec.Parse(src)
	}
	return NewMDCodecWithSchema(schema, vocab.CapsMarkdown).Parse(src)
}
func EmitMD(w io.Writer, snap *doc.Snapshot) error   { return defaultMDCodec.Emit(w, snap) }
func EmitMDBytes(snap *doc.Snapshot) ([]byte, error) { return emitBytes(defaultMDCodec.Emit, snap) }

// --- Phase 1 & 2 Native CommonMark/GFM Parser ---------------------------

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
	cur     []T
	nextCap int
	maxCap  int
}

func makeMDSlab[T any](initCap, maxCap int) mdSlab[T] {
	initCap = min(max(initCap, 16), maxCap)
	return mdSlab[T]{nextCap: initCap, maxCap: maxCap}
}

func (s *mdSlab[T]) allocOne() *T {
	if len(s.cur) == 0 {
		s.cur = make([]T, s.nextCap)
		s.nextCap = min(s.nextCap*2, s.maxCap)
	}
	p := &s.cur[0]
	s.cur = s.cur[1:]
	return p
}

func (s *mdSlab[T]) allocSlice(n int) []T {
	if n == 0 {
		return nil
	}
	if n > len(s.cur) {
		if n > s.nextCap {
			return make([]T, n)
		}
		s.cur = make([]T, s.nextCap)
		s.nextCap = min(s.nextCap*2, s.maxCap)
	}
	out := s.cur[:n:n]
	s.cur = s.cur[n:]
	return out
}

func (s *mdSlab[T]) copySlice(src []T) []T {
	if len(src) == 0 {
		return nil
	}
	dst := s.allocSlice(len(src))
	copy(dst, src)
	return dst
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

type mdParser struct {
	codec        *MDCodec
	schema       *doc.Schema
	marks        *doc.Interner
	b            *doc.Builder
	attrs        mdAttrCache
	sf           *doc.SourceFile
	src          []byte
	srcStr       string
	srcClean     bool
	nextID       doc.ID
	refs         map[string]mdRefEntry
	hasDelim     bool
	hasHTML      bool
	hasRefLink   bool
	hasSetext    bool
	hasIndCode   bool
	hasTilde     bool
	hasFM        bool
	hasTypst     bool
	hasGFM       bool
	noSetext     bool
	sliceMode    bool
	lastRefLabel string
	emptyMS      *doc.MarkSet
	codeMS       *doc.MarkSet
	markLUT      [32]*doc.MarkSet
	linkMS       map[mdLinkKey]*doc.MarkSet
	tableAttrs   map[uint64]doc.Attrs

	// Slab arenas for parse-time draft AST structures.
	drafts    mdSlab[mdDraftNode]
	tables    mdSlab[mdTableDraft]
	spans     mdSlab[mdSpan]
	draftPtrs mdSlab[*mdDraftNode]
	tableCols mdSlab[tableColSpec]
	tableRows mdSlab[[]mdSpan]

	// Reusable scratch buffers (safe across recursion).
	lineBuf     []mdLine
	draftPtrBuf []*mdDraftNode
	spanBuf     []mdSpan
	colBuf      []tableColSpec
	rowBuf      [][]mdSpan
	joinedBuf   []byte
	litBuf      []byte
	toksBuf     []mdInlineTok
	subToksBuf  []mdInlineTok
	delimIdx    []int
	markSpans   []mdMarkSpan
	delta       [3][]int
	emDelim     []byte
	strongDelim []byte
	itemBuf     []doc.Item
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

func (p *mdParser) codeMarkSet() *doc.MarkSet {
	if p.codeMS == nil {
		var m [1]doc.Mark
		m[0] = doc.Mark{Kind: profile.CodeMark}
		p.codeMS = p.marks.Intern(m[:])
	}
	return p.codeMS
}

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

func (p *mdParser) makeLinkAttrs(url, title string, style profile.LinkRefStyle, refLabel string) doc.Attrs {
	var fields [4]doc.Field
	n := 0
	if url != "" {
		fields[n] = doc.Field{Num: profile.FieldURL, Value: doc.Text(url)}
		n++
	}
	if title != "" {
		fields[n] = doc.Field{Num: profile.FieldTitle, Value: doc.Text(title)}
		n++
	}
	if style != profile.LinkInline {
		fields[n] = doc.Field{Num: profile.FieldRefStyle, Value: doc.Int(int64(style))}
		n++
	}
	if refLabel != "" {
		fields[n] = doc.Field{Num: profile.FieldRefLabel, Value: doc.Text(refLabel)}
		n++
	}
	if n == 0 {
		return doc.Attrs{}
	}
	return p.b.MakeAttrs(fields[:n]...)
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
	m[0] = doc.Mark{Kind: profile.Link, Attrs: p.makeLinkAttrs(url, title, style, refLabel)}
	ms := p.marks.Intern(m[:])
	p.linkMS[key] = ms
	return ms
}

func (p *mdParser) opaqueInline(flavor, raw, slotText string) *doc.Node {
	return p.b.Node(p.allocID(), profile.OpaqueInline,
		p.canon2(profile.OpaqueInline, profile.FieldFlavor, doc.Text(flavor), profile.FieldRaw, doc.Text(raw)),
		p.b.TextSlot(slotText, p.emptyMS))
}

func splitMDLines(src []byte, startOff uint32) []mdLine {
	n := uint32(len(src))
	lines := make([]mdLine, 0, max(len(src)/20, 16))
	for pos := startOff; pos < n; {
		le := pos + uint32(findNewline(src[pos:]))
		ce := le
		if ce > pos && src[ce-1] == '\r' {
			ce--
		}
		lines = append(lines, mdLine{pos, ce, pos, ce})
		pos = min(le+1, n)
	}
	return lines
}

func (c *MDCodec) newParser(src []byte, sf *doc.SourceFile, marks *doc.Interner, noSetext, sliceMode bool) *mdParser {
	nodeHint := max(len(src)/32, 16)
	return &mdParser{
		codec: c, schema: c.schema, marks: marks,
		b:          doc.NewBuilder(nodeHint),
		attrs:      c.attrs,
		sf:         sf,
		src:        src,
		srcStr:     string(src),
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
		drafts:     makeMDSlab[mdDraftNode](len(src)/128, 4096),
		tables:     makeMDSlab[mdTableDraft](16, 1024),
		spans:      makeMDSlab[mdSpan](len(src)/64, 4096),
		draftPtrs:  makeMDSlab[*mdDraftNode](len(src)/128, 4096),
		tableCols:  makeMDSlab[tableColSpec](64, 1024),
		tableRows:  makeMDSlab[[]mdSpan](64, 1024),
	}
}

func (p *mdParser) parseTopDrafts(src []byte, hasBOM bool) ([]*mdDraftNode, uint32) {
	if len(src) == 0 {
		return nil, 0
	}
	startOff := uint32(0)
	if hasBOM {
		startOff = 3
	}
	lines := splitMDLines(src, startOff)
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
	topDrafts := make([]*mdDraftNode, 0, len(bodyDrafts)+1)
	topDrafts = append(topDrafts, fmDraft)
	topDrafts = append(topDrafts, bodyDrafts...)
	return topDrafts, lastEnd
}

func (c *MDCodec) parseSliceNodes(src []byte, noSetext bool) ([]*doc.Node, *doc.Interner) {
	marks := doc.NewInterner()
	if len(src) == 0 {
		return nil, marks
	}
	hasBOM := len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF
	p := c.newParser(src, nil, marks, noSetext, true)
	topDrafts, _ := p.parseTopDrafts(src, hasBOM)
	topNodes := make([]*doc.Node, len(topDrafts))
	for i, d := range topDrafts {
		topNodes[i] = p.materialize(d)
	}
	return topNodes, marks
}

func (c *MDCodec) parse(src []byte, noSetext bool) (*doc.Snapshot, error) {
	marks := doc.NewInterner()
	rawCopy := bytes.Clone(src)
	hasBOM := len(rawCopy) >= 3 && rawCopy[0] == 0xEF && rawCopy[1] == 0xBB && rawCopy[2] == 0xBF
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
	p := c.newParser(rawCopy, sf, marks, noSetext, false)
	rootID := p.allocID()
	topDrafts, lastEnd := p.parseTopDrafts(rawCopy, hasBOM)
	if len(rawCopy) > 0 && lastEnd < uint32(len(rawCopy)) {
		p.b.AddProv(rootID, doc.Provenance{TrailTrivia: p.slice(lastEnd, uint32(len(rawCopy)))})
	}
	topNodes := make([]*doc.Node, len(topDrafts))
	for i, d := range topDrafts {
		topNodes[i] = p.materialize(d)
	}
	p.b.AssignOrds(topNodes)
	root := p.b.Node(rootID, profile.Page, doc.Attrs{}, p.b.BlockSlot(topNodes))
	return p.b.BuildSnapshot(c.schema, marks, root, uint64(p.nextID)+1, sf, nil)
}

func (p *mdParser) materializeChildrenSlot(drafts []*mdDraftNode) doc.Slot {
	if len(drafts) == 0 {
		return doc.Slot{}
	}
	var buf [16]*doc.Node
	kids := buf[:0]
	if len(drafts) > len(buf) {
		kids = make([]*doc.Node, 0, len(drafts))
	}
	for _, c := range drafts {
		kids = append(kids, p.materialize(c))
	}
	p.b.AssignOrds(kids)
	return p.b.BlockSlot(kids)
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
			colRecs := colRecBuf[:0]
			if numCols > len(colRecBuf) {
				colRecs = make([]doc.Attrs, 0, numCols)
			}
			for i := range numCols {
				var rec doc.Attrs
				if i < len(td.cols) {
					c := td.cols[i]
					if c.width == 0 && !c.fit && int(c.align) < len(p.attrs.colAlign) {
						rec = p.attrs.colAlign[c.align]
					} else {
						var cf [3]doc.Field
						nf := 0
						if c.align != profile.AlignStart {
							cf[nf], nf = doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(c.align))}, nf+1
						}
						if c.width > 0 {
							cf[nf], nf = doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(int64(c.width))}, nf+1
						}
						if c.fit {
							cf[nf], nf = doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)}, nf+1
						}
						if nf > 0 {
							rec = p.b.MakeAttrs(cf[:nf]...)
						}
					}
				}
				colRecs = append(colRecs, rec)
			}
			tableAttrs = p.canon2(profile.Table,
				profile.FieldColumns, doc.List(colRecs...),
				profile.FieldHeader, doc.Bool(true),
			)
		}
		var rowBuf [16]*doc.Node
		rows := rowBuf[:0]
		if len(td.rows) > len(rowBuf) {
			rows = make([]*doc.Node, 0, len(td.rows))
		}
		var cellBuf [16]*doc.Node
		for _, rawCells := range td.rows {
			cells := cellBuf[:0]
			if numCols > len(cellBuf) {
				cells = make([]*doc.Node, 0, numCols)
			}
			for c := range numCols {
				var sl doc.Slot
				if c < len(rawCells) && rawCells[c].end > rawCells[c].start {
					sl = p.parseMDInlineSpanSlot(rawCells[c], false)
				} else {
					sl = p.b.InlineSlot(nil)
				}
				cells = append(cells, p.b.Node(p.allocID(), profile.Cell, doc.Attrs{}, sl))
			}
			p.b.AssignOrds(cells)
			rows = append(rows, p.b.Node(p.allocID(), profile.Row, doc.Attrs{}, p.b.BlockSlot(cells)))
		}
		p.b.AssignOrds(rows)
		return p.b.Node(d.id, profile.Table, tableAttrs, p.b.BlockSlot(rows))
	}
	return p.b.Node(d.id, d.kind, d.attrs)
}

func isMDLiteralClean(b []byte) bool {
	n, i := len(b), 0
	checkedUTF8 := false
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
	for i := 0; i < len(b); {
		if c := b[i]; c < 0x80 {
			switch c {
			case '\r':
				sb.WriteByte('\n')
				if i+1 < len(b) && b[i+1] == '\n' {
					i++
				}
			case 0, doc.NodeByte:
				sb.WriteRune(utf8.RuneError)
			default:
				sb.WriteByte(c)
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && sz == 1 {
			sb.WriteRune(utf8.RuneError)
		} else {
			sb.Write(b[i : i+sz])
		}
		i += sz
	}
}

func sanitizeMDLiteral(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if isMDLiteralClean(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	writeSanitizedMD(&sb, b)
	return sb.String()
}

// --- Phase 1: Block Parsing ---------------------------------------------

func matchMDFrontmatter(src []byte, lines []mdLine) (closeIdx int, delim byte, ok bool) {
	l0 := src[lines[0].innerStart:lines[0].innerEnd]
	if len(l0) == 3 && ((l0[0] == '-' && l0[1] == '-' && l0[2] == '-') || (l0[0] == '+' && l0[1] == '+' && l0[2] == '+')) {
		delim = l0[0]
	} else {
		return 0, 0, false
	}
	if isBlankSeq(src[lines[1].innerStart:lines[1].innerEnd]) {
		return 0, 0, false
	}
	for i := 1; i < len(lines); i++ {
		li := trimRightSpaces(src[lines[i].innerStart:lines[i].innerEnd])
		if len(li) == 3 && ((delim == '-' && ((li[0] == '-' && li[1] == '-' && li[2] == '-') || (li[0] == '.' && li[1] == '.' && li[2] == '.'))) ||
			(delim == '+' && li[0] == '+' && li[1] == '+' && li[2] == '+')) {
			return i, delim, true
		}
	}
	return 0, 0, false
}

// scanMDFrontmatterMeta parses byte-0 YAML (--- ... ---/...) or TOML (+++ ... +++)
// frontmatter into hdr in O(|frontmatter|) time without scanning the document body.
func scanMDFrontmatterMeta(src []byte, hdr *MetaHeader) bool {
	if hdr == nil {
		return false
	}
	resetHdr := func() {
		hdr.ID, hdr.Title, hdr.Created, hdr.Updated, hdr.EndByte = "", "", "", "", 0
		hdr.Tags, hdr.Extra, hdr.RawLines = hdr.Tags[:0], hdr.Extra[:0], hdr.RawLines[:0]
	}
	resetHdr()

	pos := 0
	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		pos = 3
	}
	n := len(src)
	if n-pos < 7 {
		return false
	}

	// Opening delimiter MUST be at byte 0 (after optional BOM): exact "---" or "+++".
	nl0 := findNewline(src[pos:])
	if pos+nl0 >= n {
		return false
	}
	l0 := src[pos : pos+nl0]
	if len(l0) > 0 && l0[len(l0)-1] == '\r' {
		l0 = l0[:len(l0)-1]
	}
	var delim, sepChar byte
	if len(l0) == 3 && l0[0] == '-' && l0[1] == '-' && l0[2] == '-' {
		delim, sepChar = '-', ':'
	} else if len(l0) == 3 && l0[0] == '+' && l0[1] == '+' && l0[2] == '+' {
		delim, sepChar = '+', '='
	} else {
		return false
	}
	pos += nl0 + 1
	if pos >= n {
		return false
	}

	appendTag := func(raw []byte) {
		raw = trimSpaces(raw)
		if len(raw) >= 2 && ((raw[0] == '"' && raw[len(raw)-1] == '"') || (raw[0] == '\'' && raw[len(raw)-1] == '\'')) {
			raw = raw[1 : len(raw)-1]
		}
		raw = trimSpaces(raw)
		if len(raw) > 0 {
			hdr.Tags = append(hdr.Tags, sanitizeMDLiteral(raw))
		}
	}

	inTagsList := false
	lineNum := 0
	var keyBuf [64]byte

	for pos < n {
		lStart := pos
		nl := findNewline(src[pos:])
		lEnd := pos + nl
		ce := lEnd
		if ce > lStart && src[ce-1] == '\r' {
			ce--
		}
		line := src[lStart:ce]
		pos = min(lEnd+1, n)

		// Match matchMDFrontmatter: line 1 immediately after opening delimiter must not be blank.
		if lineNum == 0 && isBlankSeq(line) {
			resetHdr()
			return false
		}
		lineNum++

		trimmedRight := trimRightSpaces(line)
		if len(trimmedRight) == 3 {
			if (delim == '-' && ((trimmedRight[0] == '-' && trimmedRight[1] == '-' && trimmedRight[2] == '-') ||
				(trimmedRight[0] == '.' && trimmedRight[1] == '.' && trimmedRight[2] == '.'))) ||
				(delim == '+' && trimmedRight[0] == '+' && trimmedRight[1] == '+' && trimmedRight[2] == '+') {
				hdr.EndByte = ce
				return true
			}
		}

		if isBlankSeq(line) {
			continue
		}

		if inTagsList && delim == '-' {
			trimmed := trimSpaces(line)
			if len(trimmed) >= 1 && trimmed[0] == '-' && (len(trimmed) == 1 || trimmed[1] == ' ' || trimmed[1] == '\t') {
				appendTag(trimmed[1:])
				continue
			}
			inTagsList = false
		}

		if line[0] != ' ' && line[0] != '\t' && line[0] != '-' {
			if sep := bytes.IndexByte(line, sepChar); sep > 0 {
				rawKey := trimSpaces(line[:sep])
				if len(rawKey) > 0 {
					var keyStr string
					if len(rawKey) <= len(keyBuf) {
						for i, c := range rawKey {
							if c >= 'A' && c <= 'Z' {
								c += 'a' - 'A'
							}
							keyBuf[i] = c
						}
						rawVal := trimSpaces(line[sep+1:])
						valBytes := rawVal
						if len(valBytes) >= 2 && ((valBytes[0] == '"' && valBytes[len(valBytes)-1] == '"') || (valBytes[0] == '\'' && valBytes[len(valBytes)-1] == '\'')) {
							valBytes = valBytes[1 : len(valBytes)-1]
						}
						switch string(keyBuf[:len(rawKey)]) {
						case "id":
							hdr.ID = sanitizeMDLiteral(valBytes)
							continue
						case "title":
							hdr.Title = sanitizeMDLiteral(valBytes)
							continue
						case "created":
							hdr.Created = sanitizeMDLiteral(valBytes)
							continue
						case "updated":
							hdr.Updated = sanitizeMDLiteral(valBytes)
							continue
						case "tags":
							if len(rawVal) == 0 {
								if delim == '-' {
									inTagsList = true
								}
								continue
							}
							inner := rawVal
							if len(inner) >= 2 && inner[0] == '[' && inner[len(inner)-1] == ']' {
								inner = inner[1 : len(inner)-1]
							} else {
								inner = valBytes
							}
							for start, i := 0, 0; i <= len(inner); i++ {
								if i == len(inner) || inner[i] == ',' {
									appendTag(inner[start:i])
									start = i + 1
								}
							}
							continue
						default:
							keyStr = string(keyBuf[:len(rawKey)])
						}
					} else {
						keyStr = strings.ToLower(sanitizeMDLiteral(rawKey))
					}
					rawVal := trimSpaces(line[sep+1:])
					if len(rawVal) >= 2 && ((rawVal[0] == '"' && rawVal[len(rawVal)-1] == '"') || (rawVal[0] == '\'' && rawVal[len(rawVal)-1] == '\'')) {
						rawVal = rawVal[1 : len(rawVal)-1]
					}
					hdr.Extra = append(hdr.Extra, KV{Key: keyStr, Value: sanitizeMDLiteral(rawVal)})
					continue
				}
			}
		}

		hdr.RawLines = append(hdr.RawLines, sanitizeMDLiteral(line))
	}

	resetHdr()
	return false
}

func (p *mdParser) parseBlockSlice(lines []mdLine, origPrefix string, depth int, prevEnd uint32, isListItem bool) ([]mdSpan, []*mdDraftNode, uint32) {
	base := len(p.draftPtrBuf)
	var headLns []mdSpan
	firstBlock := isListItem
	for i, n := 0, len(lines); i < n; {
		ln := lines[i]
		text := p.src[ln.innerStart:ln.innerEnd]
		if isBlankSeq(text) {
			i++
			continue
		}
		omitPara := firstBlock
		firstBlock = false
		var d *mdDraftNode
		var paraSpans []mdSpan
		var next int
		var end uint32
		if depth >= maxMDNestingDepth {
			d, paraSpans, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd, omitPara)
		} else {
			indent, stripped := countMDIndentCols(text)
			bStart, rest := ln.origStart, text[stripped:]
			switch c0 := rest[0]; {
			case p.hasIndCode && indent >= 4:
				d, next, end = p.parseIndentedCode(lines, i, origPrefix, prevEnd)
			case c0 == '`' || (c0 == '~' && p.hasTilde):
				if delim, fLen, infoOff, infoLen, ok := matchMDFencedCodeOpen(rest); ok {
					var info string
					if infoLen > 0 {
						s0 := ln.innerStart + uint32(stripped+infoOff)
						info = p.sliceStr(s0, s0+uint32(infoLen))
					}
					d, next, end = p.parseFencedBlock(lines, i, origPrefix, prevEnd, indent, delim, fLen, info, false)
				}
			case c0 == '$' && len(rest) >= 2 && rest[1] == '$':
				if fLen, dialect, ok := matchMDMathBlockOpen(rest); ok {
					d, next, end = p.parseFencedBlock(lines, i, origPrefix, prevEnd, 0, '$', fLen, dialect, true)
				}
			case c0 == '#':
				if level, cOff, cLen, hasClosing, ok := matchATXHeading(rest); ok {
					var flags uint8
					if hasClosing {
						flags |= mdFlagClosingHashes
					}
					var lns []mdSpan
					if cLen > 0 {
						s0 := ln.innerStart + uint32(stripped+cOff)
						lns = p.singleSpan(mdSpan{s0, s0 + uint32(cLen)})
					}
					id := p.allocID()
					d = p.newDraft(mdDraftNode{
						id: id, kind: profile.Heading, singleLine: true, inlineLns: lns,
						attrs: p.attrs.heading[level],
					})
					p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingATX, Delim: '#', Flags: flags})
					next, end = i+1, ln.origEnd
				}
			case c0 == '-' || c0 == '*' || c0 == '_':
				if delim, ok := matchThematicBreak(rest); ok {
					id := p.allocID()
					d = p.newDraft(mdDraftNode{id: id, kind: profile.Divider, attrs: p.attrs.divider})
					p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: delim})
					next, end = i+1, ln.origEnd
				} else if c0 != '_' {
					if style, startNum, delim, _, ok := matchMDListMarker(rest); ok {
						d, next, end = p.parseMDList(lines, i, origPrefix, depth, prevEnd, style, startNum, delim)
					}
				}
			case c0 == '>':
				d, next, end = p.parseBlockQuote(lines, i, origPrefix, depth, prevEnd)
			case c0 == '+' || (c0 >= '0' && c0 <= '9'):
				if style, startNum, delim, _, ok := matchMDListMarker(rest); ok {
					d, next, end = p.parseMDList(lines, i, origPrefix, depth, prevEnd, style, startNum, delim)
				}
			case p.hasHTML && c0 == '<':
				if htmlType := matchHTMLBlockStart(rest, true); htmlType > 0 {
					d, next, end = p.parseHTMLBlock(lines, i, origPrefix, prevEnd, htmlType)
				}
			case p.hasRefLink && c0 == '[':
				if len(rest) >= 4 && rest[1] == '^' {
					if fd, fn, fe, ok := p.tryParseFootnoteDef(lines, i, origPrefix, prevEnd); ok {
						d, next, end = fd, fn, fe
					}
				}
				if d == nil {
					if rd, rn, re, ok := p.tryParseRefDef(lines, i, origPrefix, prevEnd); ok {
						d, next, end = rd, rn, re
					}
				}
			}
			if d == nil {
				d, paraSpans, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd, omitPara)
			}
		}
		if d == nil {
			headLns = paraSpans
		} else {
			p.draftPtrBuf = append(p.draftPtrBuf, d)
		}
		prevEnd, i = end, next
	}
	res := p.draftPtrs.copySlice(p.draftPtrBuf[base:])
	clear(p.draftPtrBuf[base:])
	p.draftPtrBuf = p.draftPtrBuf[:base]
	return headLns, res, prevEnd
}

func (p *mdParser) parseIndentedCode(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32) {
	lastNonBlank := startIdx
	for i := startIdx; i < len(lines); i++ {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isBlankSeq(txt) {
			continue
		}
		if ind, _ := countMDIndentCols(txt); ind < 4 {
			break
		}
		lastNonBlank = i
	}
	bStart, bEnd := lines[startIdx].origStart, lines[lastNonBlank].origEnd
	var sb strings.Builder
	for k := startIdx; k <= lastNonBlank; k++ {
		if k > startIdx {
			sb.WriteByte('\n')
		}
		txt := p.src[lines[k].innerStart:lines[k].innerEnd]
		writeSanitizedMD(&sb, txt[stripMDIndentCols(txt, 4):])
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeIndented, Indent: 4})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Code, attrs: p.attrs.codeEmpty, literal: sb.String()}), lastNonBlank + 1, bEnd
}

func matchMDFencedCodeOpen(rest []byte) (delim byte, fLen uint8, infoOff, infoLen int, ok bool) {
	delim = rest[0]
	n := countRun(rest, 0, delim)
	if n < 3 {
		return 0, 0, 0, 0, false
	}
	after := rest[n:]
	if delim == '`' && bytes.IndexByte(after, '`') >= 0 {
		return 0, 0, 0, 0, false
	}
	if lo, hi := trimSpaceBounds(after); hi > lo {
		infoOff, infoLen = n+lo, hi-lo
	}
	return delim, uint8(min(n, 255)), infoOff, infoLen, true
}

func matchMDMathBlockOpen(rest []byte) (fLen uint8, dialect string, ok bool) {
	n := countRun(rest, 0, '$')
	if n < 2 || bytes.IndexByte(rest[n:], '$') >= 0 {
		return 0, "", false
	}
	if lo, hi := trimSpaceBounds(rest[n:]); hi > lo {
		for k := lo; k < hi; k++ {
			if mdCharTable[rest[n+k]]&mdChSpace != 0 {
				return 0, "", false
			}
		}
		dialect = strings.ToLower(string(rest[n+lo : n+hi]))
	}
	return uint8(min(n, 255)), dialect, true
}

func (p *mdParser) parseFencedBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, openIndent int, delim byte, fLen uint8, info string, isMath bool) (*mdDraftNode, int, uint32) {
	bodyEndIdx, endIdx := len(lines)-1, len(lines)-1
	for i := startIdx + 1; i < len(lines); i++ {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == delim {
			r := txt[st:]
			if cnt := countRun(r, 0, delim); cnt >= int(fLen) && isBlankSeq(r[cnt:]) {
				bodyEndIdx, endIdx = i-1, i
				break
			}
		}
	}
	bStart, bEnd := lines[startIdx].origStart, lines[endIdx].origEnd
	var literal string
	if bodyEndIdx >= startIdx+1 {
		contiguous := p.srcClean && (isMath || openIndent == 0)
		if contiguous {
			for k := startIdx + 2; k <= bodyEndIdx; k++ {
				if lines[k].innerStart != lines[k-1].innerEnd+1 || p.src[lines[k-1].innerEnd] != '\n' {
					contiguous = false
					break
				}
			}
		}
		if contiguous {
			literal = p.srcStr[lines[startIdx+1].innerStart:lines[bodyEndIdx].innerEnd]
		} else {
			var sb strings.Builder
			for k := startIdx + 1; k <= bodyEndIdx; k++ {
				if k > startIdx+1 {
					sb.WriteByte('\n')
				}
				txt := p.src[lines[k].innerStart:lines[k].innerEnd]
				if !isMath && openIndent > 0 {
					txt = txt[stripMDIndentCols(txt, openIndent):]
				}
				writeSanitizedMD(&sb, txt)
			}
			literal = sb.String()
		}
	}
	id := p.allocID()
	if isMath {
		attrs := p.attrs.mathTeX
		if info == "typst" && p.hasTypst {
			attrs = p.attrs.mathTypst
		}
		p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: '$', FenceLen: fLen})
		return p.newDraft(mdDraftNode{id: id, kind: profile.Math, attrs: attrs, literal: literal}), endIdx + 1, bEnd
	}
	attrs := p.attrs.codeEmpty
	if info != "" {
		attrs = p.canon1(profile.Code, profile.FieldInfo, doc.Text(info))
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: delim, FenceLen: fLen, Indent: uint8(openIndent)})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Code, attrs: attrs, literal: literal}), endIdx + 1, bEnd
}

func (p *mdParser) parseBlockQuote(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32) (*mdDraftNode, int, uint32) {
	base := len(p.lineBuf)
	i := startIdx
	for i < len(lines) {
		ln := lines[i]
		txt := p.src[ln.innerStart:ln.innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == '>' {
			after := st + 1
			if after < len(txt) && (txt[after] == ' ' || txt[after] == '\t') {
				after++
			}
			p.lineBuf = append(p.lineBuf, mdLine{ln.origStart, ln.origEnd, ln.innerStart + uint32(after), ln.innerEnd})
			i++
			continue
		}
		if i > startIdx && !isBlankSeq(txt) && !isMDBlockInterrupt(txt, p.hasHTML) {
			prev := p.lineBuf[len(p.lineBuf)-1]
			if prevTxt := p.src[prev.innerStart:prev.innerEnd]; !isBlankSeq(prevTxt) && !isQuoteNonLazyPrev(prevTxt) {
				p.lineBuf = append(p.lineBuf, ln)
				i++
				continue
			}
		}
		break
	}
	sub := p.lineBuf[base:]
	bStart, bEnd := lines[startIdx].origStart, lines[i-1].origEnd
	qID := p.allocID()
	_, children, _ := p.parseBlockSlice(sub, origPrefix+"> ", depth+1, bStart, false)
	p.lineBuf = p.lineBuf[:base]
	p.setProv(qID, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: '>'})
	return p.newDraft(mdDraftNode{id: qID, kind: profile.Quote, attrs: p.attrs.quote, children: children}), i, bEnd
}

func isQuoteNonLazyPrev(prevTxt []byte) bool {
	ind, st := countMDIndentCols(prevTxt)
	if ind >= 4 || st >= len(prevTxt) {
		return true
	}
	r := prevTxt[st:]
	if _, _, _, _, ok := matchATXHeading(r); ok {
		return true
	}
	if _, ok := matchThematicBreak(r); ok {
		return true
	}
	if r[0] == '`' || r[0] == '~' {
		_, _, _, _, ok := matchMDFencedCodeOpen(r)
		return ok
	}
	return false
}

func parseMDTask(after []byte) (task profile.Task, upperX bool, skip int) {
	if len(after) < 3 || after[0] != '[' || after[2] != ']' || (len(after) > 3 && after[3] != ' ' && after[3] != '\t') {
		return profile.NoTask, false, 0
	}
	switch after[1] {
	case ' ':
		return profile.TaskOpen, false, min(4, len(after))
	case 'x', 'X':
		return profile.TaskDone, after[1] == 'X', min(4, len(after))
	}
	return profile.NoTask, false, 0
}

func (p *mdParser) parseMDList(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32, style profile.ListStyle, startNum int, delim byte) (*mdDraftNode, int, uint32) {
	bStart, listID := lines[startIdx].origStart, p.allocID()
	itemBase := len(p.draftPtrBuf)
	i, prevItemEnd, isLoose := startIdx, bStart, false

	for i < len(lines) {
		sawBlank, j := false, i
		for j < len(lines) && isBlankSeq(p.src[lines[j].innerStart:lines[j].innerEnd]) {
			sawBlank, j = true, j+1
		}
		if j >= len(lines) {
			break
		}
		txt := p.src[lines[j].innerStart:lines[j].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind >= 4 {
			break
		}
		rest := txt[st:]
		if _, isTB := matchThematicBreak(rest); isTB {
			break
		}
		st2, _, delim2, mLen, ok := matchMDListMarker(rest)
		if !ok || st2 != style || delim2 != delim {
			break
		}
		if i > startIdx && sawBlank {
			isLoose = true
		}
		i = j
		contentIndent, itemStart := ind+mLen, lines[i].origStart
		task, upperX, taskSkip := parseMDTask(rest[mLen:])
		var itemFlags uint8
		if upperX {
			itemFlags |= mdFlagUpperTaskX
		}

		base := len(p.lineBuf)
		p.lineBuf = append(p.lineBuf, mdLine{lines[i].origStart, lines[i].origEnd, lines[i].innerStart + uint32(st+mLen+taskSkip), lines[i].innerEnd})
		lastNonBlank, itemHasInternalBlank, sawBlankInItem := i, false, false
		for k := i + 1; k < len(lines); k++ {
			kt := p.src[lines[k].innerStart:lines[k].innerEnd]
			if isBlankSeq(kt) {
				p.lineBuf = append(p.lineBuf, lines[k])
				sawBlankInItem = true
				continue
			}
			kind, kst := countMDIndentCols(kt)
			if kind >= contentIndent {
				itemHasInternalBlank = itemHasInternalBlank || sawBlankInItem
				cut := stripMDIndentCols(kt, contentIndent)
				p.lineBuf = append(p.lineBuf, mdLine{lines[k].origStart, lines[k].origEnd, lines[k].innerStart + uint32(cut), lines[k].innerEnd})
				lastNonBlank = k
				continue
			}
			if kind < 4 {
				if st2, _, delim2, _, ok := matchMDListMarker(kt[kst:]); ok && st2 == style && delim2 == delim {
					break
				}
			}
			if !sawBlankInItem && !isMDBlockInterrupt(kt, p.hasHTML) {
				p.lineBuf = append(p.lineBuf, lines[k])
				lastNonBlank = k
				continue
			}
			break
		}
		p.lineBuf = p.lineBuf[:base+lastNonBlank-i+1]
		sub := p.lineBuf[base:]
		isLoose = isLoose || itemHasInternalBlank

		itemEnd, itemID := lines[lastNonBlank].origEnd, p.allocID()
		var headLns []mdSpan
		var body []*mdDraftNode
		if lastNonBlank == i {
			ln0 := lines[i]
			firstStart := ln0.innerStart + uint32(st+mLen+taskSkip)
			firstTxt := p.src[firstStart:ln0.innerEnd]
			if !isBlankSeq(firstTxt) {
				fInd, fSt := countMDIndentCols(firstTxt)
				c0 := firstTxt[fSt]
				if !(p.hasIndCode && fInd >= 4) && !isMDListItemBlockStarterByte(c0) {
					headLns = p.singleSpan(mdSpan{firstStart + uint32(fSt), ln0.innerEnd})
				} else {
					var childPrefix string
					if origPrefix == "" {
						childPrefix = spacesOf(contentIndent)
					} else if strings.IndexByte(origPrefix, '>') < 0 {
						childPrefix = spacesOf(len(origPrefix) + contentIndent)
					} else {
						childPrefix = origPrefix + spacesOf(contentIndent)
					}
					headLns, body, _ = p.parseBlockSlice(sub, childPrefix, depth+1, itemStart, true)
				}
			}
		} else {
			var childPrefix string
			if origPrefix == "" {
				childPrefix = spacesOf(contentIndent)
			} else if strings.IndexByte(origPrefix, '>') < 0 {
				childPrefix = spacesOf(len(origPrefix) + contentIndent)
			} else {
				childPrefix = origPrefix + spacesOf(contentIndent)
			}
			headLns, body, _ = p.parseBlockSlice(sub, childPrefix, depth+1, itemStart, true)
		}
		p.lineBuf = p.lineBuf[:base]
		p.draftPtrBuf = append(p.draftPtrBuf, p.newDraft(mdDraftNode{
			id: itemID, kind: profile.Item, inlineLns: headLns, children: body,
			attrs: p.attrs.item[task],
		}))
		p.setProv(itemID, itemStart, itemEnd, prevItemEnd, itemStart, origPrefix, doc.StyleToken{Delim: delim, Indent: uint8(min(contentIndent, 255)), Flags: itemFlags})
		prevItemEnd, i = itemEnd, lastNonBlank+1
	}

	variant := variantListTight
	if isLoose {
		variant = variantListLoose
	}
	p.setProv(listID, bStart, prevItemEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variant, Delim: delim})
	var listAttrs doc.Attrs
	switch {
	case style == profile.Bullet && startNum == 1:
		listAttrs = p.attrs.listBullet
	case style == profile.Ordered && startNum == 1:
		listAttrs = p.attrs.listOrdered1
	default:
		listAttrs = p.canon2(profile.List,
			profile.FieldListStyle, doc.Int(int64(style)),
			profile.FieldListStart, doc.Int(int64(startNum)),
		)
	}
	items := p.draftPtrs.copySlice(p.draftPtrBuf[itemBase:])
	clear(p.draftPtrBuf[itemBase:])
	p.draftPtrBuf = p.draftPtrBuf[:itemBase]
	return p.newDraft(mdDraftNode{
		id: listID, kind: profile.List, children: items, attrs: listAttrs,
	}), i, prevItemEnd
}

func (p *mdParser) parseHTMLBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, htmlType int) (*mdDraftNode, int, uint32) {
	i := startIdx
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if htmlType == 6 || htmlType == 7 {
			if i > startIdx && isBlankSeq(txt) {
				i--
				break
			}
		} else if isHTMLBlockEnd(txt, htmlType) {
			break
		}
		if i == len(lines)-1 {
			break
		}
		i++
	}
	bStart, bEnd, id := lines[startIdx].origStart, lines[i].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: p.sliceStr(bStart, bEnd),
		attrs: p.canon1(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("html")),
	}), i + 1, bEnd
}

func (p *mdParser) tryParseFootnoteDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	_, st := countMDIndentCols(p.src[ln.innerStart:ln.innerEnd])
	rest := p.src[ln.innerStart+uint32(st) : ln.innerEnd]
	if len(rest) < 5 || rest[0] != '[' || rest[1] != '^' {
		return nil, 0, 0, false
	}
	closeIdx := bytes.IndexByte(rest[2:], ']')
	if closeIdx <= 0 || closeIdx+3 >= len(rest) || rest[closeIdx+3] != ':' {
		return nil, 0, 0, false
	}
	closeIdx += 2
	label := sanitizeMDLiteral(rest[2:closeIdx])
	bodyStart := closeIdx + 2
	if bodyStart < len(rest) && (rest[bodyStart] == ' ' || rest[bodyStart] == '\t') {
		bodyStart++
	}
	endIdx := startIdx
	for k := startIdx + 1; k < len(lines); k++ {
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		if isBlankSeq(kt) {
			break
		}
		if ind, _ := countMDIndentCols(kt); ind < 4 {
			break
		}
		endIdx = k
	}
	var sb strings.Builder
	writeSanitizedMD(&sb, rest[bodyStart:])
	for k := startIdx + 1; k <= endIdx; k++ {
		sb.WriteByte('\n')
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		writeSanitizedMD(&sb, kt[stripMDIndentCols(kt, 4):])
	}
	bStart, bEnd, id := ln.origStart, lines[endIdx].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: sb.String(),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("footnote"), profile.FieldInfo, doc.Text(label)),
	}), endIdx + 1, bEnd, true
}

func (p *mdParser) tryParseRefDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	_, st := countMDIndentCols(p.src[ln.innerStart:ln.innerEnd])
	label, url, title, ok := parseRefDefLine(p.src[ln.innerStart+uint32(st) : ln.innerEnd])
	if !ok {
		return nil, 0, 0, false
	}
	key := normalizeRefLabel([]byte(label))
	if key == "" {
		return nil, 0, 0, false
	}
	bStart, bEnd, id := ln.origStart, ln.origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	if p.refs == nil {
		p.refs = make(map[string]mdRefEntry, 8)
	}
	if _, exists := p.refs[key]; !exists {
		p.refs[key] = mdRefEntry{origLabel: label, url: url, title: title, blockID: id}
	}
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: p.sliceStr(bStart, bEnd),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("refdef"), profile.FieldInfo, doc.Text(label)),
	}), startIdx + 1, bEnd, true
}

func scanMDQuotedTitle(s []byte, start int) (raw []byte, end int, ok bool) {
	if start >= len(s) {
		return nil, 0, false
	}
	var closeCh byte
	switch s[start] {
	case '"', '\'':
		closeCh = s[start]
	case '(':
		closeCh = ')'
	default:
		return nil, 0, false
	}
	j := start + 1
	for j < len(s) && s[j] != closeCh {
		if s[j] == '\\' && j+1 < len(s) {
			j += 2
			continue
		}
		j++
	}
	if j >= len(s) {
		return nil, 0, false
	}
	return s[start+1 : j], j + 1, true
}

func scanMDLinkDest(s []byte, start int, allowParens bool) (raw []byte, end int, angle, ok bool) {
	n := len(s)
	if start >= n {
		return nil, 0, false, false
	}
	if s[start] == '<' {
		j := start + 1
		for j < n && s[j] != '>' && s[j] != '\n' {
			if s[j] == '\\' && j+1 < n {
				j += 2
				continue
			}
			j++
		}
		if j >= n || s[j] != '>' {
			return nil, 0, false, false
		}
		return s[start+1 : j], j + 1, true, true
	}
	i, pDepth := start, 0
	for i < n && mdCharTable[s[i]]&mdChSpace == 0 {
		if allowParens {
			if s[i] == '\\' && i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				i += 2
				continue
			}
			if s[i] == '(' {
				pDepth++
			} else if s[i] == ')' {
				if pDepth == 0 {
					break
				}
				pDepth--
			}
		}
		i++
	}
	if pDepth != 0 || (!allowParens && i == start) {
		return nil, 0, false, false
	}
	return s[start:i], i, false, true
}

func parseRefDefLine(rest []byte) (label, url, title string, ok bool) {
	if len(rest) < 4 || rest[0] != '[' {
		return "", "", "", false
	}
	j := 1
	for j < len(rest) && rest[j] != ']' {
		if rest[j] == '\\' && j+1 < len(rest) {
			j += 2
			continue
		}
		if rest[j] == '[' {
			return "", "", "", false
		}
		j++
	}
	if j <= 1 || j+1 >= len(rest) || rest[j] != ']' || rest[j+1] != ':' {
		return "", "", "", false
	}
	label = sanitizeMDLiteral(rest[1:j])
	k := j + 2
	for k < len(rest) && (rest[k] == ' ' || rest[k] == '\t') {
		k++
	}
	rawURL, k, _, uok := scanMDLinkDest(rest, k, false)
	if !uok {
		return "", "", "", false
	}
	url = sanitizeMDLiteral(rawURL)
	spBefore := 0
	for k < len(rest) && (rest[k] == ' ' || rest[k] == '\t') {
		spBefore, k = spBefore+1, k+1
	}
	if k < len(rest) {
		if spBefore == 0 {
			return "", "", "", false
		}
		tRaw, tEnd, tok := scanMDQuotedTitle(rest, k)
		if !tok || !isBlankSeq(rest[tEnd:]) {
			return "", "", "", false
		}
		title = sanitizeMDLiteral(tRaw)
	}
	return label, url, title, true
}

func isMDListItemBlockStarterByte(c byte) bool {
	switch c {
	case '`', '~', '$', '#', '-', '*', '_', '>', '+', '<', '[', '!':
		return true
	}
	return c >= '0' && c <= '9'
}

func (p *mdParser) parseMDParagraphOrSpecial(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, omitParaDraft bool) (*mdDraftNode, []mdSpan, int, uint32) {
	bStart := lines[startIdx].origStart
	if startIdx+1 < len(lines) && p.hasGFM {
		if bytes.IndexByte(p.src[lines[startIdx].innerStart:lines[startIdx].innerEnd], '|') >= 0 &&
			bytes.IndexByte(p.src[lines[startIdx+1].innerStart:lines[startIdx+1].innerEnd], '-') >= 0 {
			if d, next, end, ok := p.tryParseGFMTable(lines, startIdx, origPrefix, prevEnd); ok {
				return d, nil, next, end
			}
		}
	}
	pLines := p.spanBuf[:0]
	i := startIdx
	for i < len(lines) {
		ln := lines[i]
		txt := p.src[ln.innerStart:ln.innerEnd]
		if isBlankSeq(txt) {
			break
		}
		if i > startIdx {
			if p.hasSetext {
				if ind, st := countMDIndentCols(txt); ind < 4 && st < len(txt) && (txt[st] == '=' || txt[st] == '-') {
					if delim, uLen, ok := matchSetextUnderline(txt[st:]); ok {
						level := 1
						if delim == '-' {
							level = 2
						}
						id := p.allocID()
						p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingSetext, Delim: delim, FenceLen: uLen})
						copied := p.spans.copySlice(pLines)
						p.spanBuf = pLines[:0]
						return p.newDraft(mdDraftNode{
							id: id, kind: profile.Heading, inlineLns: copied, singleLine: true,
							attrs: p.attrs.heading[level],
						}), nil, i + 1, ln.origEnd
					}
				}
			}
			if isMDBlockInterrupt(txt, p.hasHTML) {
				break
			}
		}
		lo := 0
		for lo < len(txt) && (txt[lo] == ' ' || txt[lo] == '\t') {
			lo++
		}
		pLines = append(pLines, mdSpan{ln.innerStart + uint32(lo), ln.innerEnd})
		i++
	}
	bEnd := lines[i-1].origEnd
	if len(pLines) == 1 {
		sp := pLines[0]
		if line := p.src[sp.start:sp.end]; len(line) >= 5 && line[0] == '!' && line[1] == '[' {
			if altSp, urlStr, _, angleDest, ok := matchMDStandaloneImage(sp.start, line); ok {
				var flags uint8
				if angleDest {
					flags |= mdFlagAngleDest
				}
				var capLns []mdSpan
				if altSp.end > altSp.start {
					capLns = p.singleSpan(altSp)
				}
				id := p.allocID()
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
				p.spanBuf = pLines[:0]
				return p.newDraft(mdDraftNode{
					id: id, kind: profile.Figure, inlineLns: capLns, singleLine: true,
					attrs: p.canon1(profile.Figure, profile.FieldMedia, doc.Text(urlStr)),
				}), nil, i, bEnd
			}
		}
	}
	copied := p.spans.copySlice(pLines)
	p.spanBuf = pLines[:0]
	if omitParaDraft {
		return nil, copied, i, bEnd
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Paragraph, attrs: p.attrs.para, inlineLns: copied}), nil, i, bEnd
}

func matchMDStandaloneImage(baseOff uint32, line []byte) (alt mdSpan, url, title string, angleDest, ok bool) {
	line = trimRightSpaces(line)
	if len(line) < 5 || line[0] != '!' || line[1] != '[' {
		return mdSpan{}, "", "", false, false
	}
	i := scanBracketSpan(line, 1, false)
	if i < 0 || i >= len(line) || line[i] != '(' {
		return mdSpan{}, "", "", false, false
	}
	uStr, tStr, endPos, angle, matched := parseMDLinkDestAndTitle(line, "", i+1)
	if !matched || endPos != len(line) {
		return mdSpan{}, "", "", false, false
	}
	return mdSpan{baseOff + 2, baseOff + uint32(i-1)}, uStr, tStr, angle, true
}

func (p *mdParser) tryParseGFMTable(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	hLn, dLn := lines[startIdx], lines[startIdx+1]
	cols, hasOuterPipes, ok := parseGFMAlignRow(trimSpaces(p.src[dLn.innerStart:dLn.innerEnd]), p.colBuf[:0])
	if !ok || len(cols) == 0 {
		return nil, 0, 0, false
	}
	p.colBuf = cols
	headerCells := p.splitGFMTableRow(hLn.innerStart, hLn.innerEnd)
	if len(headerCells) != len(cols) {
		return nil, 0, 0, false
	}
	copiedCols := p.tableCols.copySlice(cols)
	rows := append(p.rowBuf[:0], headerCells)
	i := startIdx + 2
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isBlankSeq(txt) || isMDBlockInterrupt(txt, p.hasHTML) || bytes.IndexByte(txt, '|') < 0 {
			break
		}
		rows = append(rows, p.splitGFMTableRow(lines[i].innerStart, lines[i].innerEnd))
		i++
	}
	copiedRows := p.tableRows.copySlice(rows)
	clear(rows)
	p.rowBuf = rows[:0]
	var flags uint8
	if hasOuterPipes {
		flags |= mdFlagOuterPipes
	}
	bStart, bEnd, id := hLn.origStart, lines[i-1].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
	td := p.tables.allocOne()
	*td = mdTableDraft{cols: copiedCols, rows: copiedRows}
	return p.newDraft(mdDraftNode{id: id, kind: profile.Table, table: td}), i, bEnd, true
}

func parseGFMAlignRow(row []byte, cols []tableColSpec) ([]tableColSpec, bool, bool) {
	if len(row) == 0 {
		return nil, false, false
	}
	hasOuter := row[0] == '|'
	if hasOuter {
		row = row[1:]
	}
	if len(row) > 0 && row[len(row)-1] == '|' {
		row = row[:len(row)-1]
	}
	if len(row) == 0 {
		return nil, false, false
	}
	for start, i := 0, 0; i <= len(row); i++ {
		if i < len(row) && row[i] != '|' {
			continue
		}
		cell := trimSpaces(row[start:i])
		start = i + 1
		if len(cell) == 0 {
			return nil, false, false
		}
		left, right := cell[0] == ':', cell[len(cell)-1] == ':'
		lo, hi := 0, len(cell)
		if left {
			lo++
		}
		if right && hi > lo {
			hi--
		}
		if hi <= lo {
			return nil, false, false
		}
		for k := lo; k < hi; k++ {
			if cell[k] != '-' {
				return nil, false, false
			}
		}
		a := profile.AlignStart
		if left && right {
			a = profile.AlignCenter
		} else if right {
			a = profile.AlignEnd
		}
		cols = append(cols, tableColSpec{align: a})
	}
	return cols, hasOuter, true
}

func (p *mdParser) splitGFMTableRow(baseStart, baseEnd uint32) []mdSpan {
	s := p.src[baseStart:baseEnd]
	lo, hi := trimSpaceBounds(s)
	if lo < hi && s[lo] == '|' {
		lo++
	}
	if hi > lo && s[hi-1] == '|' {
		bs := 0
		for k := hi - 2; k >= lo && s[k] == '\\'; k-- {
			bs++
		}
		if bs%2 == 0 {
			hi--
		}
	}
	sub, subBase := s[lo:hi], baseStart+uint32(lo)
	cells := p.spanBuf[:0]
	start := 0
	for i := 0; i < len(sub); {
		i += swarNextMDTableTrigger(sub[i:])
		if i >= len(sub) {
			break
		}
		if next, handled := skipTableProtected(sub, i); handled {
			i = next
			continue
		}
		if sub[i] == '|' {
			cLo, cHi := trimSpaceBounds(sub[start:i])
			cells = append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
			i++
			start = i
		}
	}
	cLo, cHi := trimSpaceBounds(sub[start:])
	cells = append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
	copied := p.spans.copySlice(cells)
	p.spanBuf = cells[:0]
	return copied
}

// --- Phase 2: O(n) CommonMark/GFM Inline Parser -------------------------

type mdTokKind uint8

const (
	mdTokText mdTokKind = iota
	mdTokCode
	mdTokLink
	mdTokNode
	mdTokDelim
)

type mdInlineTok struct {
	kind                        mdTokKind
	text, linkURL, linkTitle    string
	linkRef                     string
	linkStyle                   profile.LinkRefStyle
	node                        *doc.Node
	linkKids                    []doc.Item
	delim                       byte
	origLen, count              uint16
	canOpen, canClose, active   bool
}

func (p *mdParser) parseMDInlineSpanSlot(sp mdSpan, singleLine bool) doc.Slot {
	b := trimRightSpaces(p.src[sp.start:sp.end])
	if len(b) == 0 {
		return p.b.InlineSlot(nil)
	}
	var baseStr string
	if p.srcClean || isMDLiteralClean(b) {
		baseStr = p.srcStr[sp.start : sp.start+uint32(len(b))]
	}
	return p.parseMDInlineBytesSlot(b, baseStr, singleLine)
}

func (p *mdParser) parseMDInlineLinesSlot(lines []mdSpan, singleLine bool) doc.Slot {
	if len(lines) == 0 {
		return p.b.InlineSlot(nil)
	}
	if len(lines) == 1 {
		return p.parseMDInlineSpanSlot(lines[0], singleLine)
	}
	if !singleLine && p.srcClean {
		contiguous := true
		for i := 1; i < len(lines); i++ {
			if lines[i].start != lines[i-1].end+1 || p.src[lines[i-1].end] != '\n' {
				contiguous = false
				break
			}
		}
		if contiguous {
			start := lines[0].start
			b := trimRightSpaces(p.src[start:lines[len(lines)-1].end])
			if len(b) == 0 {
				return p.b.InlineSlot(nil)
			}
			return p.parseMDInlineBytesSlot(b, p.srcStr[start:start+uint32(len(b))], false)
		}
	}
	joined := p.joinedBuf[:0]
	for i, sp := range lines {
		b := p.src[sp.start:sp.end]
		if i > 0 {
			if singleLine {
				joined = append(joined, ' ')
			} else {
				joined = append(joined, '\n')
			}
		}
		if i == len(lines)-1 {
			b = trimRightSpaces(b)
		}
		joined = append(joined, b...)
	}
	p.joinedBuf = joined
	return p.parseMDInlineBytesSlot(joined, "", singleLine)
}

func (p *mdParser) parseMDInlineBytesSlot(s []byte, baseStr string, singleLine bool) doc.Slot {
	n := len(s)
	if n == 0 {
		return p.b.InlineSlot(nil)
	}
	if swarNextMDInlineTrigger(s) == n {
		var txt string
		if baseStr != "" {
			txt = baseStr
		} else {
			txt = sanitizeMDLiteral(s)
		}
		if singleLine && strings.IndexByte(txt, '\n') >= 0 {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		return p.b.TextSlot(txt, p.emptyMS)
	}
	return p.b.InlineSlot(p.parseMDInlineBytes(s, baseStr, true, singleLine, true))
}

func mdDelimText(delim byte, run int, baseStr string, i int, s []byte) string {
	switch delim {
	case '*':
		switch run {
		case 1:
			return "*"
		case 2:
			return "**"
		case 3:
			return "***"
		}
	case '_':
		switch run {
		case 1:
			return "_"
		case 2:
			return "__"
		case 3:
			return "___"
		}
	case '~':
		switch run {
		case 1:
			return "~"
		case 2:
			return "~~"
		}
	}
	if baseStr != "" {
		return baseStr[i : i+run]
	}
	return string(s[i : i+run])
}

func (p *mdParser) parseMDInlineBytes(s []byte, baseStr string, allowLinks, singleLine, reuseOut bool) []doc.Item {
	n := len(s)
	if n == 0 {
		return nil
	}
	if swarNextMDInlineTrigger(s) == n {
		var txt string
		if baseStr != "" {
			txt = baseStr
		} else {
			txt = sanitizeMDLiteral(s)
		}
		if singleLine && strings.IndexByte(txt, '\n') >= 0 {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		if txt == "" {
			return nil
		}
		if reuseOut {
			p.itemBuf = append(p.itemBuf[:0], doc.TextItem(txt, p.emptyMS))
			return p.itemBuf
		}
		return []doc.Item{doc.TextItem(txt, p.emptyMS)}
	}

	var failBT map[int]bool
	var noCloseBracket, noCloseParen, noCloseAngle, noCloseDollar, hasDelim bool
	var toks []mdInlineTok
	if allowLinks {
		toks = p.toksBuf[:0]
	} else {
		toks = p.subToksBuf[:0]
	}

	litBase := len(p.litBuf)
	litStart, litEnd := -1, -1
	spillLit := func() {
		if litStart >= 0 {
			p.litBuf = append(p.litBuf, s[litStart:litEnd]...)
			litStart, litEnd = -1, -1
		}
	}
	appendRawLit := func(from, to int) {
		if from >= to {
			return
		}
		if baseStr != "" && len(p.litBuf) == litBase {
			if litStart < 0 {
				litStart, litEnd = from, to
				return
			}
			if litEnd == from {
				litEnd = to
				return
			}
			spillLit()
			p.litBuf = append(p.litBuf, s[from:to]...)
			return
		}
		if baseStr != "" {
			p.litBuf = append(p.litBuf, s[from:to]...)
		} else {
			p.litBuf = appendSanitizedMDBytes(p.litBuf, s[from:to])
		}
	}
	flushLit := func() {
		if litStart >= 0 {
			txt := baseStr[litStart:litEnd]
			if singleLine && strings.IndexByte(txt, '\n') >= 0 {
				txt = strings.ReplaceAll(txt, "\n", " ")
			}
			if txt != "" {
				toks = append(toks, mdInlineTok{kind: mdTokText, text: txt})
			}
			litStart, litEnd = -1, -1
			return
		}
		if len(p.litBuf) > litBase {
			txt := string(p.litBuf[litBase:])
			if singleLine && strings.IndexByte(txt, '\n') >= 0 {
				txt = strings.ReplaceAll(txt, "\n", " ")
			}
			if txt != "" {
				toks = append(toks, mdInlineTok{kind: mdTokText, text: txt})
			}
			p.litBuf = p.litBuf[:litBase]
		}
	}

	nlByte := byte('\n')
	if singleLine {
		nlByte = ' '
	}
	for i := 0; i < n; {
		switch c := s[i]; c {
		case '\n':
			if litStart >= 0 {
				origEnd := litEnd
				for litEnd > litStart && s[litEnd-1] == ' ' {
					litEnd--
				}
				if !singleLine && litEnd == origEnd && litEnd == i && baseStr != "" {
					litEnd = i + 1
					i++
					continue
				}
				if litEnd == litStart {
					litStart, litEnd = -1, -1
				} else {
					spillLit()
				}
			} else {
				for len(p.litBuf) > litBase && p.litBuf[len(p.litBuf)-1] == ' ' {
					p.litBuf = p.litBuf[:len(p.litBuf)-1]
				}
			}
			p.litBuf = append(p.litBuf, nlByte)
			i++
		case '\\':
			if i+1 < n && s[i+1] == '\n' {
				spillLit()
				p.litBuf = append(p.litBuf, nlByte)
				i += 2
			} else if i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				if baseStr != "" && len(p.litBuf) == litBase {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokText, text: baseStr[i+1 : i+2]})
				} else {
					spillLit()
					p.litBuf = append(p.litBuf, s[i+1])
				}
				i += 2
			} else {
				appendRawLit(i, i+1)
				i++
			}
		case '`':
			run := countRun(s, i, '`')
			end := -1
			if failBT == nil || !failBT[run] {
				end = findClosingBackticks(s, i+run, run)
			}
			if end < 0 {
				if failBT == nil {
					failBT = map[int]bool{}
				}
				failBT[run] = true
				appendRawLit(i, i+run)
				i += run
				continue
			}
			flushLit()
			raw := s[i+run : end]
			var rawCode string
			if baseStr != "" && bytes.IndexByte(raw, '\n') < 0 {
				rawCode = stripCodeSpanPad(baseStr[i+run : end])
			} else {
				rawCode = stripCodeSpanPad(strings.ReplaceAll(sanitizeMDLiteral(raw), "\n", " "))
			}
			if rawCode != "" {
				toks = append(toks, mdInlineTok{kind: mdTokCode, text: rawCode})
			}
			i = end + run
		case '$':
			run := countRun(s, i, '$')
			if noCloseDollar || run > 1 {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(s, i)
			if !ok {
				noCloseDollar = noCloseDollar || scannedEOL
				appendRawLit(i, i+1)
				i++
				continue
			}
			flushLit()
			raw := s[i+1 : end]
			var srcTxt string
			if baseStr != "" && bytes.IndexByte(raw, '\n') < 0 {
				srcTxt = baseStr[i+1 : end]
			} else {
				srcTxt = strings.ReplaceAll(sanitizeMDLiteral(raw), "\n", " ")
			}
			fn := p.b.Node(p.allocID(), profile.Formula, p.attrs.formulaTeX, p.b.TextSlot(srcTxt, p.emptyMS))
			toks = append(toks, mdInlineTok{kind: mdTokNode, node: fn})
			i = end + 1
		case '*', '_', '~':
			run := countRun(s, i, c)
			if (c == '~' && run > 2) || (c == '_' && !p.hasDelim) {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			canOpen, canClose := computeMDFlanking(s, i, run, c)
			if !canOpen && !canClose {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			rl := uint16(min(run, 65535))
			toks = append(toks, mdInlineTok{
				kind: mdTokDelim, text: mdDelimText(c, run, baseStr, i, s),
				delim: c, origLen: rl, count: rl, canOpen: canOpen, canClose: canClose, active: true,
			})
			i += run
		case '!':
			if i+1 < n && s[i+1] == '[' && !noCloseBracket {
				if _, _, _, _, _, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, baseStr, i+1, noCloseParen); ok {
					if p.hasHTML {
						flushLit()
						var rawImg string
						if baseStr != "" && bytes.IndexByte(s[i:end], '\n') < 0 {
							rawImg = baseStr[i:end]
						} else {
							rawImg = strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						}
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("image", rawImg, rawImg)})
						i = end
						continue
					}
				} else {
					noCloseBracket, noCloseParen = noCloseBracket || hitBrk, noCloseParen || hitPar
				}
			}
			appendRawLit(i, i+1)
			i++
		case '[':
			if p.hasHTML && i+2 < n && s[i+1] == '^' && !noCloseBracket {
				if fnEnd := findFootnoteRefClose(s, i+2); fnEnd > 0 {
					flushLit()
					lbl := strings.ReplaceAll(sanitizeMDLiteral(s[i+2:fnEnd]), "\n", " ")
					toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("footnote", "[^"+lbl+"]", lbl)})
					i = fnEnd + 1
					continue
				}
			}
			if allowLinks && !noCloseBracket && p.hasGFM {
				if labelBytes, labelBase, urlStr, titleStr, refStyle, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, baseStr, i, noCloseParen); ok {
					if len(labelBytes) > 0 && swarNextMDInlineTrigger(labelBytes) == len(labelBytes) {
						var txt string
						if labelBase != "" {
							txt = labelBase
						} else {
							txt = sanitizeMDLiteral(labelBytes)
						}
						if singleLine && strings.IndexByte(txt, '\n') >= 0 {
							txt = strings.ReplaceAll(txt, "\n", " ")
						}
						if txt != "" {
							flushLit()
							refLabel := ""
							if refStyle != profile.LinkInline && refStyle != profile.LinkAutolink {
								refLabel = p.lastRefLabel
							}
							toks = append(toks, mdInlineTok{kind: mdTokLink, text: txt, linkURL: urlStr, linkTitle: titleStr, linkStyle: refStyle, linkRef: refLabel})
							i = end
							continue
						}
					} else if kids := p.parseMDInlineBytes(labelBytes, labelBase, false, singleLine, false); hasTextItem(kids) {
						flushLit()
						refLabel := ""
						if refStyle != profile.LinkInline && refStyle != profile.LinkAutolink {
							refLabel = p.lastRefLabel
						}
						toks = append(toks, mdInlineTok{kind: mdTokLink, linkURL: urlStr, linkTitle: titleStr, linkStyle: refStyle, linkRef: refLabel, linkKids: kids})
						i = end
						continue
					}
				} else {
					noCloseBracket, noCloseParen = noCloseBracket || hitBrk, noCloseParen || hitPar
				}
			}
			appendRawLit(i, i+1)
			i++
		case '<':
			if !noCloseAngle {
				if urlStr, end, hitEOL, ok := matchMDAutolink(s, i); ok && allowLinks && p.hasGFM {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokLink, text: urlStr, linkURL: urlStr, linkStyle: profile.LinkAutolink})
					i = end
					continue
				} else if hitEOL {
					noCloseAngle = true
				}
				if !noCloseAngle && p.hasHTML {
					if end, hitEOL, ok := matchInlineHTMLTag(s, i); ok {
						flushLit()
						var rawTag string
						if baseStr != "" && bytes.IndexByte(s[i:end], '\n') < 0 {
							rawTag = baseStr[i:end]
						} else {
							rawTag = strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						}
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("html", rawTag, rawTag)})
						i = end
						continue
					} else if hitEOL {
						noCloseAngle = true
					}
				}
			}
			appendRawLit(i, i+1)
			i++
		case '&':
			if decStr, decBytes, end, ok := decodeHTMLEntity(s, i); ok {
				if decStr != "" && baseStr != "" && len(p.litBuf) == litBase {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokText, text: decStr})
				} else {
					spillLit()
					if decStr != "" {
						p.litBuf = append(p.litBuf, decStr...)
					} else {
						p.litBuf = append(p.litBuf, decBytes...)
					}
				}
				i = end
				continue
			}
			appendRawLit(i, i+1)
			i++
		default:
			j := i + 1 + swarNextMDInlineTrigger(s[i+1:])
			appendRawLit(i, j)
			i = j
		}
	}
	flushLit()
	p.litBuf = p.litBuf[:litBase]
	out := p.resolveMDMarks(toks, hasDelim, reuseOut)
	clear(toks)
	if allowLinks {
		p.toksBuf = toks[:0]
	} else {
		p.subToksBuf = toks[:0]
	}
	return out
}

func (p *mdParser) matchMDLinkOrImage(s []byte, baseStr string, bracketIdx int, noParen bool) (label []byte, labelBase, url, title string, style profile.LinkRefStyle, end int, hitBracketEOL, hitParenEOL, ok bool) {
	n, i := len(s), scanBracketSpan(s, bracketIdx, true)
	if i < 0 {
		return nil, "", "", "", 0, 0, true, false, false
	}
	label = s[bracketIdx+1 : i-1]
	if baseStr != "" {
		labelBase = baseStr[bracketIdx+1 : i-1]
	}
	if !noParen && i < n && s[i] == '(' {
		if uStr, tStr, endPos, _, matched := parseMDLinkDestAndTitle(s, baseStr, i+1); matched {
			return label, labelBase, uStr, tStr, profile.LinkInline, endPos, false, false, true
		}
		if bytes.IndexByte(s[i+1:], ')') < 0 {
			hitParenEOL = true
		}
	}
	if p.hasRefLink && len(p.refs) > 0 {
		if i < n && s[i] == '[' {
			if i+1 < n && s[i+1] == ']' {
				if entry, found := p.refs[normalizeRefLabel(label)]; found {
					if labelBase != "" {
						p.lastRefLabel = labelBase
					} else {
						p.lastRefLabel = sanitizeMDLiteral(label)
					}
					return label, labelBase, entry.url, entry.title, profile.LinkRefCollapsed, i + 2, false, hitParenEOL, true
				}
			} else {
				rEnd := i + 1
				for rEnd < n && s[rEnd] != ']' && s[rEnd] != '[' {
					if s[rEnd] == '\\' && rEnd+1 < n {
						rEnd += 2
						continue
					}
					rEnd++
				}
				if rEnd < n && s[rEnd] == ']' && rEnd > i+1 {
					if rawRef := s[i+1 : rEnd]; len(rawRef) > 0 {
						if entry, found := p.refs[normalizeRefLabel(rawRef)]; found {
							if baseStr != "" {
								p.lastRefLabel = baseStr[i+1 : rEnd]
							} else {
								p.lastRefLabel = sanitizeMDLiteral(rawRef)
							}
							return label, labelBase, entry.url, entry.title, profile.LinkRefFull, rEnd + 1, false, hitParenEOL, true
						}
					}
				}
			}
		} else if entry, found := p.refs[normalizeRefLabel(label)]; found {
			if labelBase != "" {
				p.lastRefLabel = labelBase
			} else {
				p.lastRefLabel = sanitizeMDLiteral(label)
			}
			return label, labelBase, entry.url, entry.title, profile.LinkRefShortcut, i, false, hitParenEOL, true
		}
	}
	return nil, "", "", "", 0, 0, false, hitParenEOL, false
}

func appendDocItem(out []doc.Item, it doc.Item) []doc.Item {
	if it.Node == nil && it.Text == "" {
		return out
	}
	return append(out, it)
}

func (p *mdParser) resolveMDMarks(toks []mdInlineTok, hasDelim, reuseOut bool) []doc.Item {
	nt := len(toks)
	if nt == 0 {
		return nil
	}
	spans := p.markSpans[:0]
	if hasDelim {
		delimIdx := p.delimIdx[:0]
		for i := range toks {
			if toks[i].kind == mdTokDelim {
				delimIdx = append(delimIdx, i)
			}
		}
		var openersBottom [3][3][2]int
		for a := range 3 {
			for b := range 3 {
				openersBottom[a][b] = [2]int{-1, -1}
			}
		}
		for ci := range delimIdx {
			cTokIdx := delimIdx[ci]
			closer := &toks[cTokIdx]
			if !closer.active || !closer.canClose || closer.count == 0 {
				continue
			}
			dType := 0
			if closer.delim == '_' {
				dType = 1
			} else if closer.delim == '~' {
				dType = 2
			}
			co, lenMod := 0, int(closer.origLen%3)
			if closer.canOpen {
				co = 1
			}
			for closer.count > 0 {
				bottom, found := openersBottom[dType][lenMod][co], -1
				for oi := ci - 1; oi > bottom; oi-- {
					opener := &toks[delimIdx[oi]]
					if !opener.active || !opener.canOpen || opener.count == 0 || opener.delim != closer.delim {
						continue
					}
					if dType == 2 {
						if opener.origLen != closer.origLen {
							continue
						}
					} else if (opener.canClose || closer.canOpen) && closer.origLen%3 != 0 && (opener.origLen+closer.origLen)%3 == 0 {
						continue
					}
					found = oi
					break
				}
				if found < 0 {
					openersBottom[dType][lenMod][co] = ci - 1
					if !closer.canOpen {
						closer.active = false
					}
					break
				}
				oTokIdx := delimIdx[found]
				opener := &toks[oTokIdx]
				use, mk := uint16(1), inMaskEm
				if dType == 2 {
					use, mk = opener.count, inMaskStrike
				} else if opener.count >= 2 && closer.count >= 2 {
					use, mk = 2, inMaskStrong
				}
				opener.count -= use
				closer.count -= use
				spans = append(spans, mdMarkSpan{oTokIdx + 1, cTokIdx, mk, closer.delim})
				for mid := found + 1; mid < ci; mid++ {
					toks[delimIdx[mid]].active = false
				}
				if opener.count == 0 {
					opener.active = false
				}
			}
		}
		p.delimIdx = delimIdx[:0]
	}
	p.markSpans = spans[:0]

	need := nt + 1
	var d0, d1, d2 []int
	var emDelim, strongDelim []byte
	if len(spans) > 0 {
		for k := range 3 {
			if cap(p.delta[k]) < need {
				p.delta[k] = make([]int, need)
			} else {
				p.delta[k] = p.delta[k][:need]
				clear(p.delta[k])
			}
		}
		if cap(p.emDelim) < need {
			p.emDelim = make([]byte, need)
		} else {
			p.emDelim = p.emDelim[:need]
			clear(p.emDelim)
		}
		if cap(p.strongDelim) < need {
			p.strongDelim = make([]byte, need)
		} else {
			p.strongDelim = p.strongDelim[:need]
			clear(p.strongDelim)
		}
		d0, d1, d2 = p.delta[0], p.delta[1], p.delta[2]
		emDelim, strongDelim = p.emDelim, p.strongDelim
		for _, sp := range spans {
			switch sp.mask {
			case inMaskEm:
				d0[sp.from]++
				d0[sp.to]--
				emDelim[sp.from] = sp.delim
			case inMaskStrong:
				d1[sp.from]++
				d1[sp.to]--
				strongDelim[sp.from] = sp.delim
			case inMaskStrike:
				d2[sp.from]++
				d2[sp.to]--
			}
		}
	}

	var c0, c1, c2 int
	var curEmD, curStrongD byte
	empty := p.emptyMS
	var out []doc.Item
	if reuseOut {
		out = p.itemBuf[:0]
	} else {
		out = make([]doc.Item, 0, nt)
	}
	for i := range toks {
		ms := empty
		if len(spans) > 0 {
			c0, c1, c2 = c0+d0[i], c1+d1[i], c2+d2[i]
			if emDelim[i] != 0 {
				curEmD = emDelim[i]
			}
			if strongDelim[i] != 0 {
				curStrongD = strongDelim[i]
			}
			ms = p.mdProseMarkSet(c0 > 0, curEmD, c1 > 0, curStrongD, c2 > 0)
		}
		tk := &toks[i]
		switch tk.kind {
		case mdTokDelim:
			if tk.count > 0 {
				out = appendDocItem(out, doc.TextItem(tk.text[:tk.count], ms))
			}
		case mdTokText:
			out = appendDocItem(out, doc.TextItem(tk.text, ms))
		case mdTokCode:
			out = appendDocItem(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case mdTokNode:
			out = appendDocItem(out, doc.NodeItem(tk.node))
		case mdTokLink:
			if tk.linkKids == nil {
				if ms == empty {
					out = appendDocItem(out, doc.TextItem(tk.text, p.linkMarkSet(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)))
				} else {
					linkMark := doc.Mark{Kind: profile.Link, Attrs: p.makeLinkAttrs(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)}
					out = appendDocItem(out, doc.TextItem(tk.text, ms.With(linkMark)))
				}
				continue
			}
			if ms == empty && len(tk.linkKids) == 1 && tk.linkKids[0].Node == nil && (tk.linkKids[0].Marks == nil || tk.linkKids[0].Marks == empty) {
				out = appendDocItem(out, doc.TextItem(tk.linkKids[0].Text, p.linkMarkSet(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)))
				continue
			}
			linkMark := doc.Mark{Kind: profile.Link, Attrs: p.makeLinkAttrs(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)}
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = appendDocItem(out, kid)
					continue
				}
				kms := kid.Marks
				if kms == nil {
					kms = empty
				}
				if ms != empty && !kms.Has(profile.CodeMark) {
					for _, m := range ms.Marks() {
						kms = kms.With(m)
					}
				}
				if kms == empty {
					out = appendDocItem(out, doc.TextItem(kid.Text, p.linkMarkSet(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)))
				} else {
					out = appendDocItem(out, doc.TextItem(kid.Text, kms.With(linkMark)))
				}
			}
		}
	}
	if reuseOut {
		p.itemBuf = out
	}
	return out
}

func (p *mdParser) mdProseMarkSet(hasEm bool, emD byte, hasStrong bool, strongD byte, hasStrike bool) *doc.MarkSet {
	var key uint8
	if hasEm {
		key |= 1
		if p.hasDelim && emD == '_' {
			key |= 8
		}
	}
	if hasStrong {
		key |= 2
		if p.hasDelim && strongD == '_' {
			key |= 16
		}
	}
	if hasStrike {
		key |= 4
	}
	if key == 0 {
		return p.emptyMS
	}
	if cached := p.markLUT[key]; cached != nil {
		return cached
	}
	var ms [3]doc.Mark
	n := 0
	if hasEm {
		var a doc.Attrs
		if key&8 != 0 {
			a = p.attrs.delimUnder
		}
		ms[n], n = doc.Mark{Kind: profile.Emphasis, Attrs: a}, n+1
	}
	if hasStrong {
		var a doc.Attrs
		if key&16 != 0 {
			a = p.attrs.delimUnder
		}
		ms[n], n = doc.Mark{Kind: profile.Strong, Attrs: a}, n+1
	}
	if hasStrike {
		ms[n], n = doc.Mark{Kind: profile.Strike}, n+1
	}
	res := p.marks.Intern(ms[:n])
	p.markLUT[key] = res
	return res
}

// --- CommonMark/GFM Lexical Helpers -------------------------------------

func normalizeRefLabel(b []byte) string {
	var out strings.Builder
	inWS := true
	for _, c := range b {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if !inWS {
				out.WriteByte(' ')
				inWS = true
			}
			continue
		}
		inWS = false
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out.WriteByte(c)
	}
	return strings.TrimRight(out.String(), " ")
}

func flankRunes(before, after rune, delim byte) (canOpen, canClose bool) {
	bSpace, aSpace := isMDSpaceRune(before), isMDSpaceRune(after)
	bPunct, aPunct := isMDPunctRune(before), isMDPunctRune(after)
	left := !aSpace && (!aPunct || bSpace || bPunct)
	right := !bSpace && (!bPunct || aSpace || aPunct)
	if delim == '_' {
		return left && (!right || bPunct), right && (!left || aPunct)
	}
	return left, right
}

func computeMDFlanking(s []byte, i, run int, delim byte) (canOpen, canClose bool) {
	before, after := rune(' '), rune(' ')
	if i > 0 {
		if s[i-1] < 0x80 {
			before = rune(s[i-1])
		} else {
			before, _ = utf8.DecodeLastRune(s[:i])
		}
	}
	if i+run < len(s) {
		if s[i+run] < 0x80 {
			after = rune(s[i+run])
		} else {
			after, _ = utf8.DecodeRune(s[i+run:])
		}
	}
	canOpen, canClose = flankRunes(before, after, delim)
	if delim == '~' && run > 2 {
		return false, false
	}
	return canOpen, canClose
}

func isMDSpaceRune(r rune) bool {
	if r < 0x80 {
		return mdCharTable[byte(r)]&mdChSpace != 0
	}
	return unicode.IsSpace(r)
}

func isMDPunctRune(r rune) bool {
	if r < 0x80 {
		return mdCharTable[byte(r)]&mdChPunct != 0
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func parseMDLinkDestAndTitle(s []byte, baseStr string, start int) (url, title string, end int, angleDest, ok bool) {
	n, i := len(s), start
	for i < n && mdCharTable[s[i]]&mdChSpace != 0 {
		i++
	}
	if i >= n {
		return "", "", 0, false, false
	}
	if s[i] == ')' {
		return "", "", i + 1, false, true
	}
	uStart := i
	rawURL, next, angle, uok := scanMDLinkDest(s, i, true)
	if !uok {
		return "", "", 0, false, false
	}
	if baseStr != "" && bytes.IndexByte(rawURL, '\\') < 0 {
		if angle {
			url = baseStr[uStart+1 : next-1]
		} else {
			url = baseStr[uStart:next]
		}
	} else {
		url = unescapeMDPunct(rawURL)
	}
	i, angleDest = next, angle
	ws := 0
	for i < n && mdCharTable[s[i]]&mdChSpace != 0 {
		ws, i = ws+1, i+1
	}
	if i < n && s[i] == ')' {
		return url, "", i + 1, angleDest, true
	}
	if ws == 0 || i >= n {
		return "", "", 0, false, false
	}
	tStart := i
	tRaw, tEnd, tok := scanMDQuotedTitle(s, i)
	if !tok {
		return "", "", 0, false, false
	}
	if baseStr != "" && bytes.IndexByte(tRaw, '\\') < 0 {
		title = baseStr[tStart+1 : tEnd-1]
	} else {
		title = unescapeMDPunct(tRaw)
	}
	i = tEnd
	for i < n && mdCharTable[s[i]]&mdChSpace != 0 {
		i++
	}
	if i >= n || s[i] != ')' {
		return "", "", 0, false, false
	}
	return url, title, i + 1, angleDest, true
}

func unescapeMDPunct(b []byte) string {
	s := sanitizeMDLiteral(b)
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && mdCharTable[s[i+1]]&mdChPunct != 0 {
			sb.WriteByte(s[i+1])
			i += 2
		} else {
			sb.WriteByte(s[i])
			i++
		}
	}
	return sb.String()
}

func findFootnoteRefClose(s []byte, from int) int {
	i := from
	for i < len(s) && s[i] != ']' {
		if mdCharTable[s[i]]&mdChSpace != 0 || s[i] == '[' {
			return -1
		}
		i++
	}
	if i > from && i < len(s) && s[i] == ']' {
		return i
	}
	return -1
}

func matchMDAutolink(s []byte, start int) (url string, end int, hitEOL, ok bool) {
	gt := bytes.IndexByte(s[start+1:], '>')
	if gt < 0 {
		return "", 0, true, false
	}
	inner := s[start+1 : start+1+gt]
	if len(inner) < 3 {
		return "", 0, false, false
	}
	noCtrl := func(b []byte) bool {
		for _, c := range b {
			if c <= 0x20 || c == '<' {
				return false
			}
		}
		return true
	}
	if mdCharTable[inner[0]]&mdChAlpha != 0 {
		if colon := bytes.IndexByte(inner, ':'); colon >= 2 && colon <= 32 && noCtrl(inner[colon+1:]) {
			valid := true
			for k := 1; k < colon; k++ {
				if c := inner[k]; mdCharTable[c]&mdChAlnum == 0 && c != '+' && c != '.' && c != '-' {
					valid = false
					break
				}
			}
			if valid {
				return sanitizeMDLiteral(inner), start + 2 + gt, false, true
			}
		}
	}
	if at := bytes.IndexByte(inner, '@'); at > 0 && at < len(inner)-1 && noCtrl(inner) && bytes.IndexByte(inner[at+1:], '.') > 0 {
		return sanitizeMDLiteral(inner), start + 2 + gt, false, true
	}
	return "", 0, false, false
}

func matchInlineHTMLTag(s []byte, start int) (end int, hitEOL, ok bool) {
	n := len(s)
	if start+2 >= n {
		return 0, false, false
	}
	if start+4 <= n && s[start+1] == '!' && s[start+2] == '-' && s[start+3] == '-' {
		if idx := bytes.Index(s[start+4:], []byte("-->")); idx >= 0 {
			return start + 7 + idx, false, true
		}
		return 0, true, false
	}
	if s[start+1] == '/' {
		if start+3 >= n || mdCharTable[s[start+2]]&mdChAlpha == 0 {
			return 0, false, false
		}
		j := start + 3
		for j < n && mdCharTable[s[j]]&mdChHTMLName != 0 {
			j++
		}
		for j < n && mdCharTable[s[j]]&mdChSpace != 0 {
			j++
		}
		if j < n && s[j] == '>' {
			return j + 1, false, true
		}
		return 0, j >= n, false
	}
	if mdCharTable[s[start+1]]&mdChAlpha == 0 {
		return 0, false, false
	}
	j := start + 2
	for j < n && mdCharTable[s[j]]&mdChHTMLName != 0 {
		j++
	}
	if j >= n || mdCharTable[s[j]]&mdChTagStop == 0 {
		return 0, false, false
	}
	for inQuote := byte(0); j < n; j++ {
		c := s[j]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
		} else if c == '<' {
			return 0, false, false
		} else if c == '>' {
			return j + 1, false, true
		}
	}
	return 0, true, false
}

func decodeHTMLEntity(s []byte, start int) (str string, raw []byte, end int, ok bool) {
	semi, lim := -1, min(start+16, len(s))
	for j := start + 1; j < lim; j++ {
		if s[j] == ';' {
			semi = j
			break
		}
		if s[j] == '&' || mdCharTable[s[j]]&mdChSpace != 0 {
			return "", nil, 0, false
		}
	}
	if semi <= start+1 {
		return "", nil, 0, false
	}
	inner := s[start+1 : semi]
	if inner[0] == '#' {
		base, digits := 10, inner[1:]
		if len(inner) >= 2 && (inner[1] == 'x' || inner[1] == 'X') {
			base, digits = 16, inner[2:]
		}
		val, err := strconv.ParseUint(string(digits), base, 32)
		if err != nil {
			return "", nil, 0, false
		}
		r := rune(val)
		if r == 0 || !utf8.ValidRune(r) {
			r = utf8.RuneError
		}
		var buf [4]byte
		return "", buf[:utf8.EncodeRune(buf[:], r)], semi + 1, true
	}
	switch string(inner) {
	case "amp":
		return "&", nil, semi + 1, true
	case "lt":
		return "<", nil, semi + 1, true
	case "gt":
		return ">", nil, semi + 1, true
	case "quot":
		return "\"", nil, semi + 1, true
	case "apos":
		return "'", nil, semi + 1, true
	case "nbsp":
		return "\u00a0", nil, semi + 1, true
	}
	return "", nil, 0, false
}

func scanMDIndent(b []byte, maxCols int) (cols, off int) {
	for off < len(b) && (maxCols < 0 || cols < maxCols) {
		if b[off] == ' ' {
			cols, off = cols+1, off+1
		} else if b[off] == '\t' {
			cols, off = cols+4-(cols%4), off+1
		} else {
			break
		}
	}
	return cols, off
}

func countMDIndentCols(b []byte) (int, int) { return scanMDIndent(b, -1) }
func stripMDIndentCols(b []byte, maxCols int) int {
	_, off := scanMDIndent(b, maxCols)
	return off
}

func matchATXHeading(rest []byte) (level, contentOff, contentLen int, hasClosing, ok bool) {
	level = min(countRun(rest, 0, '#'), 7)
	if level < 1 || level > 6 || (level < len(rest) && rest[level] != ' ' && rest[level] != '\t') {
		return 0, 0, 0, false, false
	}
	lo, hi := trimSpaceBounds(rest[level:])
	lo, hi = lo+level, hi+level
	hEnd := hi
	for hEnd > lo && rest[hEnd-1] == '#' {
		hEnd--
	}
	if hEnd < hi && (hEnd == lo || rest[hEnd-1] == ' ' || rest[hEnd-1] == '\t') {
		hasClosing = true
		hi = hEnd
		for hi > lo && (rest[hi-1] == ' ' || rest[hi-1] == '\t') {
			hi--
		}
	}
	return level, lo, hi - lo, hasClosing, true
}

func matchSetextUnderline(rest []byte) (delim byte, fLen uint8, ok bool) {
	delim = rest[0]
	n := countRun(rest, 0, delim)
	if n == 0 || !isBlankSeq(rest[n:]) {
		return 0, 0, false
	}
	return delim, uint8(min(n, 255)), true
}

func matchThematicBreak(rest []byte) (byte, bool) {
	ch := rest[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return 0, false
	}
	cnt := 0
	for _, b := range rest {
		if b == ch {
			cnt++
		} else if b != ' ' && b != '\t' {
			return 0, false
		}
	}
	return ch, cnt >= 3
}

func matchMDListMarker(rest []byte) (style profile.ListStyle, startNum int, delim byte, markerLen int, ok bool) {
	if len(rest) == 0 {
		return 0, 0, 0, 0, false
	}
	c0 := rest[0]
	if c0 == '-' || c0 == '*' || c0 == '+' {
		if len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t' {
			return profile.Bullet, 1, c0, min(2, len(rest)), true
		}
		return 0, 0, 0, 0, false
	}
	if c0 >= '0' && c0 <= '9' {
		j, val := 0, 0
		for j < len(rest) && j < 9 && rest[j] >= '0' && rest[j] <= '9' {
			val, j = val*10+int(rest[j]-'0'), j+1
		}
		if j > 0 && j < len(rest) && (rest[j] == '.' || rest[j] == ')') &&
			(j+1 == len(rest) || rest[j+1] == ' ' || rest[j+1] == '\t') {
			return profile.Ordered, val, rest[j], min(j+2, len(rest)), true
		}
	}
	return 0, 0, 0, 0, false
}

func isMDBlockInterrupt(txt []byte, hasHTML bool) bool {
	ind, st := countMDIndentCols(txt)
	return ind < 4 && st < len(txt) && isMDBlockLine(txt[st:], false, hasHTML, false)
}

func isMDBlockLine(rest []byte, allowAnyOrdered, hasHTML, allowType7 bool) bool {
	switch rest[0] {
	case '#':
		_, _, _, _, ok := matchATXHeading(rest)
		return ok
	case '>':
		return true
	case '`', '~':
		_, _, _, _, ok := matchMDFencedCodeOpen(rest)
		return ok
	case '$':
		_, _, ok := matchMDMathBlockOpen(rest)
		return ok
	case '-', '*', '_':
		if _, ok := matchThematicBreak(rest); ok {
			return true
		}
		if rest[0] != '_' {
			_, _, _, _, ok := matchMDListMarker(rest)
			return ok
		}
	case '+':
		_, _, _, _, ok := matchMDListMarker(rest)
		return ok
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		_, startNum, _, _, ok := matchMDListMarker(rest)
		return ok && (allowAnyOrdered || startNum == 1)
	case '<':
		return hasHTML && matchHTMLBlockStart(rest, allowType7) > 0
	}
	return false
}

func matchHTMLBlockStart(rest []byte, allowType7 bool) int {
	if len(rest) < 3 || rest[0] != '<' {
		return 0
	}
	if len(rest) >= 4 && rest[1] == '!' && rest[2] == '-' && rest[3] == '-' {
		return 2
	}
	if rest[1] == '?' {
		return 3
	}
	if len(rest) >= 9 && bytes.Equal(rest[:9], []byte("<![CDATA[")) {
		return 5
	}
	if rest[1] == '!' && mdCharTable[rest[2]]&mdChAlpha != 0 {
		return 4
	}
	isClose, nameStart := rest[1] == '/', 1
	if isClose {
		nameStart = 2
	}
	if nameStart >= len(rest) || mdCharTable[rest[nameStart]]&mdChAlpha == 0 {
		return 0
	}
	j := nameStart
	for j < len(rest) && mdCharTable[rest[j]]&mdChHTMLName != 0 {
		j++
	}
	if tagLen := j - nameStart; tagLen <= 12 {
		var lower [12]byte
		for k := range tagLen {
			c := rest[nameStart+k]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			lower[k] = c
		}
		tag := string(lower[:tagLen])
		atEnd := j == len(rest) || rest[j] == ' ' || rest[j] == '\t' || rest[j] == '>'
		if !isClose && atEnd && (tag == "pre" || tag == "script" || tag == "style" || tag == "textarea") {
			return 1
		}
		if (atEnd || (j+1 < len(rest) && rest[j] == '/' && rest[j+1] == '>')) && isHTMLType6Tag(tag) {
			return 6
		}
	}
	if allowType7 {
		if end, _, ok := matchInlineHTMLTag(rest, 0); ok && isBlankSeq(rest[end:]) {
			return 7
		}
	}
	return 0
}

func isHTMLType6Tag(tag string) bool {
	switch tag {
	case "address", "article", "aside", "base", "basefont", "blockquote", "body",
		"caption", "center", "col", "colgroup", "dd", "details", "dialog", "dir",
		"div", "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form",
		"frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head", "header",
		"hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem",
		"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search",
		"section", "summary", "table", "tbody", "td", "tfoot", "th", "thead",
		"title", "tr", "track", "ul":
		return true
	}
	return false
}

func isHTMLBlockEnd(txt []byte, htmlType int) bool {
	switch htmlType {
	case 1:
		return containsFoldBytes(txt, "</pre>") || containsFoldBytes(txt, "</script>") || containsFoldBytes(txt, "</style>") || containsFoldBytes(txt, "</textarea>")
	case 2:
		return bytes.Contains(txt, []byte("-->"))
	case 3:
		return bytes.Contains(txt, []byte("?>"))
	case 4:
		return bytes.IndexByte(txt, '>') >= 0
	case 5:
		return bytes.Contains(txt, []byte("]]>"))
	}
	return false
}

func containsFoldBytes(haystack []byte, lowerNeedle string) bool {
	nl := len(lowerNeedle)
	for i := 0; i <= len(haystack)-nl; i++ {
		match := true
		for j := range nl {
			c := haystack[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
