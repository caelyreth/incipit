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
}

func NewMDCodec() *MDCodec {
	return &MDCodec{caps: vocab.CapsMarkdown, schema: profile.SchemaFor(vocab.CapsMarkdown)}
}

func NewMDCodecWithSchema(schema *doc.Schema, caps vocab.CapabilitySet) *MDCodec {
	c := NewMDCodec()
	if schema != nil {
		c.schema = schema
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

type mdDraftNode struct {
	id         doc.ID
	kind       doc.Kind
	attrs      doc.Attrs
	literal    string
	inlineLns  []mdSpan
	singleLine bool
	children   []*mdDraftNode
	itemHead   []mdSpan
	itemBody   []*mdDraftNode
	tableCols  []profile.Align
	tableRows  [][]mdSpan
}

type mdParser struct {
	codec        *MDCodec
	schema       *doc.Schema
	marks        *doc.Interner
	sf           *doc.SourceFile
	src          []byte
	nextID       doc.ID
	prov         map[doc.ID]doc.Provenance
	refs         map[string]mdRefEntry
	hasDelim     bool
	hasHTML      bool
	hasRefLink   bool
	hasSetext    bool
	hasIndCode   bool
	hasTilde     bool
	hasFM        bool
	hasTypst     bool
	noSetext     bool
	sliceMode    bool
	lastRefLabel string
	codeMS       *doc.MarkSet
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
		p.codeMS = p.marks.Intern([]doc.Mark{{Kind: profile.CodeMark}})
	}
	return p.codeMS
}

func (p *mdParser) slice(start, end uint32) *doc.SourceSlice {
	if p.sf == nil || end < start || int(end) > len(p.sf.Bytes) {
		return nil
	}
	return &doc.SourceSlice{File: p.sf, Start: start, End: end}
}

func (p *mdParser) setProv(id doc.ID, rawStart, rawEnd, leadStart, leadEnd uint32, origPrefix string, style doc.StyleToken) {
	if p.prov == nil {
		return
	}
	pr := doc.Provenance{Raw: p.slice(rawStart, rawEnd), OrigPrefix: origPrefix, Style: style}
	if leadEnd > leadStart {
		pr.LeadTrivia = p.slice(leadStart, leadEnd)
	}
	p.prov[id] = pr
}

func (p *mdParser) canon0(kind doc.Kind) doc.Attrs {
	return p.schema.Canonical(kind, doc.Attrs{})
}

func (p *mdParser) canon1(kind doc.Kind, num uint16, val doc.Value) doc.Attrs {
	return p.schema.Canonical(kind, doc.MakeAttrs(doc.Field{Num: num, Value: val}))
}

func (p *mdParser) canon2(kind doc.Kind, n1 uint16, v1 doc.Value, n2 uint16, v2 doc.Value) doc.Attrs {
	return p.schema.Canonical(kind, doc.MakeAttrs(doc.Field{Num: n1, Value: v1}, doc.Field{Num: n2, Value: v2}))
}

func (p *mdParser) opaqueInline(flavor, raw, slotText string) *doc.Node {
	return doc.NewNodeWithID(p.allocID(), profile.OpaqueInline,
		p.canon2(profile.OpaqueInline, profile.FieldFlavor, doc.Text(flavor), profile.FieldRaw, doc.Text(raw)),
		"", doc.InlineSlot(doc.TextItem(slotText, p.marks.Empty())))
}

func splitMDLines(src []byte, startOff uint32) []mdLine {
	n := uint32(len(src))
	lines := make([]mdLine, 0, max(len(src)/48, 8))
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
	p := &mdParser{
		codec: c, schema: c.schema, marks: marks, sf: sf, src: src,
		hasDelim: c.caps.Has(vocab.CapUnderscoreEmphasis), hasHTML: c.caps.Has(vocab.CapOpaqueHTML),
		hasRefLink: c.caps.Has(vocab.CapRefLinks), hasSetext: c.caps.Has(vocab.CapSetextHeading) && !noSetext,
		hasIndCode: c.caps.Has(vocab.CapIndentedCode), hasTilde: c.caps.Has(vocab.CapTildeFence),
		hasFM: c.caps.Has(vocab.CapFrontmatter), hasTypst: c.caps.Has(vocab.CapMathTypst),
		noSetext: noSetext, sliceMode: sliceMode,
	}
	if !sliceMode {
		p.prov = make(map[doc.ID]doc.Provenance, max(len(src)/64, 8))
	}
	return p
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
	var topDrafts []*mdDraftNode
	prevEnd, lineIdx := uint32(0), 0
	if p.hasFM && len(lines) >= 2 {
		if fmEnd, delim, ok := matchMDFrontmatter(src, lines); ok {
			bStart, bEnd := lines[0].origStart, lines[fmEnd].origEnd
			id := p.allocID()
			topDrafts = append(topDrafts, &mdDraftNode{
				id: id, kind: profile.OpaqueBlock,
				attrs:   p.canon1(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("frontmatter")),
				literal: sanitizeMDLiteral(src[bStart:bEnd]),
			})
			p.setProv(id, bStart, bEnd, prevEnd, bStart, "", doc.StyleToken{Delim: delim, FenceLen: 3})
			prevEnd, lineIdx = bEnd, fmEnd+1
		}
	}
	bodyDrafts, lastEnd := p.parseBlockSlice(lines[lineIdx:], "", 0, prevEnd)
	return append(topDrafts, bodyDrafts...), lastEnd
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
		sf = &doc.SourceFile{Bytes: rawCopy, Hash: sha256.Sum256(rawCopy), HasCRLF: hasCRLF, HasBOM: hasBOM}
	}
	p := c.newParser(rawCopy, sf, marks, noSetext, false)
	rootID := p.allocID()
	topDrafts, lastEnd := p.parseTopDrafts(rawCopy, hasBOM)
	if len(rawCopy) > 0 && lastEnd < uint32(len(rawCopy)) {
		p.prov[rootID] = doc.Provenance{TrailTrivia: p.slice(lastEnd, uint32(len(rawCopy)))}
	}
	topNodes := make([]*doc.Node, len(topDrafts))
	for i, d := range topDrafts {
		topNodes[i] = p.materialize(d)
	}
	assignChildOrds(topNodes)
	snap, err := doc.NewSnapshot(c.schema, marks, doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(topNodes...)), uint64(p.nextID)+1)
	if err != nil {
		return nil, err
	}
	if sf != nil {
		snap = snap.WithProvenance(sf, p.prov)
	}
	return snap, nil
}

func (p *mdParser) materializeChildren(drafts []*mdDraftNode) []*doc.Node {
	kids := make([]*doc.Node, len(drafts))
	for i, c := range drafts {
		kids[i] = p.materialize(c)
	}
	assignChildOrds(kids)
	return kids
}

func (p *mdParser) materialize(d *mdDraftNode) *doc.Node {
	switch d.kind {
	case profile.Paragraph, profile.Heading, profile.Figure:
		return doc.NewNodeWithID(d.id, d.kind, d.attrs, "", doc.InlineSlot(p.parseMDInlineLines(d.inlineLns, d.singleLine)...))
	case profile.Divider:
		return doc.NewNodeWithID(d.id, profile.Divider, d.attrs, "")
	case profile.Code, profile.Math, profile.OpaqueBlock:
		var slot doc.Slot
		if d.literal != "" {
			slot = doc.InlineSlot(doc.TextItem(d.literal, p.marks.Empty()))
		} else {
			slot = doc.InlineSlot()
		}
		return doc.NewNodeWithID(d.id, d.kind, d.attrs, "", slot)
	case profile.Quote, profile.List:
		return doc.NewNodeWithID(d.id, d.kind, d.attrs, "", doc.BlockSlot(p.materializeChildren(d.children)...))
	case profile.Item:
		return doc.NewNodeWithID(d.id, profile.Item, d.attrs, "",
			doc.InlineSlot(p.parseMDInlineLines(d.itemHead, false)...),
			doc.BlockSlot(p.materializeChildren(d.itemBody)...))
	case profile.Table:
		numCols := max(len(d.tableCols), 1)
		colRecs := make([]doc.Attrs, numCols)
		for i := range numCols {
			if i < len(d.tableCols) && d.tableCols[i] != profile.AlignStart {
				colRecs[i] = doc.MakeAttrs(doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(d.tableCols[i]))})
			}
		}
		rows := make([]*doc.Node, len(d.tableRows))
		for r, rawCells := range d.tableRows {
			cells := make([]*doc.Node, numCols)
			for c := range numCols {
				var items []doc.Item
				if c < len(rawCells) && rawCells[c].end > rawCells[c].start {
					items = p.parseMDInlineLines([]mdSpan{rawCells[c]}, false)
				}
				cells[c] = doc.NewNodeWithID(p.allocID(), profile.Cell, doc.Attrs{}, "", doc.InlineSlot(items...))
			}
			assignChildOrds(cells)
			rows[r] = doc.NewNodeWithID(p.allocID(), profile.Row, doc.Attrs{}, "", doc.BlockSlot(cells...))
		}
		assignChildOrds(rows)
		return doc.NewNodeWithID(d.id, profile.Table, p.canon2(profile.Table,
			profile.FieldColumns, doc.List(colRecs...),
			profile.FieldHeader, doc.Bool(true),
		), "", doc.BlockSlot(rows...))
	}
	return doc.NewNodeWithID(d.id, d.kind, d.attrs, "")
}

func sanitizeMDLiteral(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	clean, checkedUTF8 := true, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c == '\r' || c == 0 || c == doc.NodeByte {
			clean = false
			break
		}
		if c >= 0x80 && !checkedUTF8 {
			checkedUTF8 = true
			if !utf8.Valid(b[i:]) {
				clean = false
				break
			}
		}
	}
	if clean {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); {
		if c := b[i]; c < 0x80 {
			switch c {
			case '\r':
				sb.WriteByte('\n')
				if i+1 < len(b) && b[i+1] == '\n' {
					i += 2
				} else {
					i++
				}
			case 0, doc.NodeByte:
				sb.WriteRune(utf8.RuneError)
				i++
			default:
				sb.WriteByte(c)
				i++
			}
			continue
		}
		r, sz := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && sz == 1 {
			sb.WriteRune(utf8.RuneError)
			i++
		} else {
			sb.Write(b[i : i+sz])
			i += sz
		}
	}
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

func (p *mdParser) parseBlockSlice(lines []mdLine, origPrefix string, depth int, prevEnd uint32) ([]*mdDraftNode, uint32) {
	var out []*mdDraftNode
	for i, n := 0, len(lines); i < n; {
		ln := lines[i]
		text := p.src[ln.innerStart:ln.innerEnd]
		if isBlankSeq(text) {
			i++
			continue
		}
		var d *mdDraftNode
		var next int
		var end uint32
		if depth >= maxMDNestingDepth {
			d, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd)
		} else {
			indent, stripped := countMDIndentCols(text)
			bStart, rest := ln.origStart, text[stripped:]
			switch c0 := rest[0]; {
			case p.hasIndCode && indent >= 4:
				d, next, end = p.parseIndentedCode(lines, i, origPrefix, prevEnd)
			case c0 == '`' || (c0 == '~' && p.hasTilde):
				if delim, fLen, info, ok := matchMDFencedCodeOpen(rest); ok {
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
						lns = []mdSpan{{s0, s0 + uint32(cLen)}}
					}
					id := p.allocID()
					d = &mdDraftNode{
						id: id, kind: profile.Heading, singleLine: true, inlineLns: lns,
						attrs: p.canon1(profile.Heading, profile.FieldLevel, doc.Int(int64(level))),
					}
					p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingATX, Delim: '#', Flags: flags})
					next, end = i+1, ln.origEnd
				}
			case c0 == '-' || c0 == '*' || c0 == '_':
				if delim, ok := matchThematicBreak(rest); ok {
					id := p.allocID()
					d = &mdDraftNode{id: id, kind: profile.Divider, attrs: p.canon0(profile.Divider)}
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
				d, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd)
			}
		}
		out = append(out, d)
		prevEnd, i = end, next
	}
	return out, prevEnd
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
		sb.WriteString(sanitizeMDLiteral(txt[stripMDIndentCols(txt, 4):]))
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeIndented, Indent: 4})
	return &mdDraftNode{id: id, kind: profile.Code, attrs: p.canon0(profile.Code), literal: sb.String()}, lastNonBlank + 1, bEnd
}

func matchMDFencedCodeOpen(rest []byte) (delim byte, fLen uint8, info string, ok bool) {
	delim = rest[0]
	n := countRun(rest, 0, delim)
	if n < 3 {
		return 0, 0, "", false
	}
	after := rest[n:]
	if delim == '`' && bytes.IndexByte(after, '`') >= 0 {
		return 0, 0, "", false
	}
	if lo, hi := trimSpaceBounds(after); hi > lo {
		info = sanitizeMDLiteral(after[lo:hi])
	}
	return delim, uint8(min(n, 255)), info, true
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
	var sb strings.Builder
	for k := startIdx + 1; k <= bodyEndIdx; k++ {
		if k > startIdx+1 {
			sb.WriteByte('\n')
		}
		txt := p.src[lines[k].innerStart:lines[k].innerEnd]
		if !isMath && openIndent > 0 {
			txt = txt[stripMDIndentCols(txt, openIndent):]
		}
		sb.WriteString(sanitizeMDLiteral(txt))
	}
	id := p.allocID()
	if isMath {
		dialect := profile.DialectTeX
		if info == "typst" && p.hasTypst {
			dialect = profile.DialectTypst
		}
		p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: '$', FenceLen: fLen})
		return &mdDraftNode{id: id, kind: profile.Math, attrs: p.canon1(profile.Math, profile.FieldDialect, doc.Int(int64(dialect))), literal: sb.String()}, endIdx + 1, bEnd
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: delim, FenceLen: fLen, Indent: uint8(openIndent)})
	return &mdDraftNode{id: id, kind: profile.Code, attrs: p.canon1(profile.Code, profile.FieldInfo, doc.Text(info)), literal: sb.String()}, endIdx + 1, bEnd
}

func (p *mdParser) parseBlockQuote(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32) (*mdDraftNode, int, uint32) {
	var sub []mdLine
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
			sub = append(sub, mdLine{ln.origStart, ln.origEnd, ln.innerStart + uint32(after), ln.innerEnd})
			i++
			continue
		}
		if i > startIdx && !isBlankSeq(txt) && !isMDBlockInterrupt(txt, p.hasHTML) {
			prev := sub[len(sub)-1]
			if prevTxt := p.src[prev.innerStart:prev.innerEnd]; !isBlankSeq(prevTxt) && !isQuoteNonLazyPrev(prevTxt) {
				sub = append(sub, ln)
				i++
				continue
			}
		}
		break
	}
	bStart, bEnd := lines[startIdx].origStart, lines[i-1].origEnd
	qID := p.allocID()
	children, _ := p.parseBlockSlice(sub, origPrefix+"> ", depth+1, bStart)
	p.setProv(qID, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: '>'})
	return &mdDraftNode{id: qID, kind: profile.Quote, attrs: p.canon0(profile.Quote), children: children}, i, bEnd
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
		_, _, _, ok := matchMDFencedCodeOpen(r)
		return ok
	}
	return false
}

func (p *mdParser) parseMDList(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32, style profile.ListStyle, startNum int, delim byte) (*mdDraftNode, int, uint32) {
	bStart, listID := lines[startIdx].origStart, p.allocID()
	var items []*mdDraftNode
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
		afterMarker := rest[mLen:]
		task, itemFlags, taskSkip := profile.NoTask, uint8(0), 0
		if len(afterMarker) >= 3 && afterMarker[0] == '[' && afterMarker[2] == ']' && (len(afterMarker) == 3 || afterMarker[3] == ' ' || afterMarker[3] == '\t') {
			if afterMarker[1] == ' ' || afterMarker[1] == 'x' || afterMarker[1] == 'X' {
				if afterMarker[1] == ' ' {
					task = profile.TaskOpen
				} else {
					task = profile.TaskDone
					if afterMarker[1] == 'X' {
						itemFlags |= mdFlagUpperTaskX
					}
				}
				taskSkip = min(4, len(afterMarker))
			}
		}

		sub := []mdLine{{lines[i].origStart, lines[i].origEnd, lines[i].innerStart + uint32(st+mLen+taskSkip), lines[i].innerEnd}}
		lastNonBlank, itemHasInternalBlank, sawBlankInItem := i, false, false
		for k := i + 1; k < len(lines); k++ {
			kt := p.src[lines[k].innerStart:lines[k].innerEnd]
			if isBlankSeq(kt) {
				sub = append(sub, lines[k])
				sawBlankInItem = true
				continue
			}
			kind, kst := countMDIndentCols(kt)
			if kind >= contentIndent {
				itemHasInternalBlank = itemHasInternalBlank || sawBlankInItem
				cut := stripMDIndentCols(kt, contentIndent)
				sub = append(sub, mdLine{lines[k].origStart, lines[k].origEnd, lines[k].innerStart + uint32(cut), lines[k].innerEnd})
				lastNonBlank = k
				continue
			}
			if kind < 4 {
				if st2, _, delim2, _, ok := matchMDListMarker(kt[kst:]); ok && st2 == style && delim2 == delim {
					break
				}
			}
			if !sawBlankInItem && !isMDBlockInterrupt(kt, p.hasHTML) {
				sub = append(sub, lines[k])
				lastNonBlank = k
				continue
			}
			break
		}
		sub = sub[:lastNonBlank-i+1]
		isLoose = isLoose || itemHasInternalBlank

		itemEnd, itemID := lines[lastNonBlank].origEnd, p.allocID()
		innerBlocks, _ := p.parseBlockSlice(sub, origPrefix+spacesOf(contentIndent), depth+1, itemStart)
		var headLns []mdSpan
		body := innerBlocks
		if len(innerBlocks) > 0 && innerBlocks[0].kind == profile.Paragraph {
			headLns, body = innerBlocks[0].inlineLns, innerBlocks[1:]
		}
		items = append(items, &mdDraftNode{
			id: itemID, kind: profile.Item, itemHead: headLns, itemBody: body,
			attrs: p.canon1(profile.Item, profile.FieldTask, doc.Int(int64(task))),
		})
		p.setProv(itemID, itemStart, itemEnd, prevItemEnd, itemStart, origPrefix, doc.StyleToken{Delim: delim, Indent: uint8(min(contentIndent, 255)), Flags: itemFlags})
		prevItemEnd, i = itemEnd, lastNonBlank+1
	}

	variant := variantListTight
	if isLoose {
		variant = variantListLoose
	}
	p.setProv(listID, bStart, prevItemEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variant, Delim: delim})
	return &mdDraftNode{
		id: listID, kind: profile.List, children: items,
		attrs: p.canon2(profile.List,
			profile.FieldListStyle, doc.Int(int64(style)),
			profile.FieldListStart, doc.Int(int64(startNum)),
		),
	}, i, prevItemEnd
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
	return &mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: sanitizeMDLiteral(p.src[bStart:bEnd]),
		attrs: p.canon1(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("html")),
	}, i + 1, bEnd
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
	sb.WriteString(sanitizeMDLiteral(rest[bodyStart:]))
	for k := startIdx + 1; k <= endIdx; k++ {
		sb.WriteByte('\n')
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		sb.WriteString(sanitizeMDLiteral(kt[stripMDIndentCols(kt, 4):]))
	}
	bStart, bEnd, id := ln.origStart, lines[endIdx].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return &mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: sb.String(),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("footnote"), profile.FieldInfo, doc.Text(label)),
	}, endIdx + 1, bEnd, true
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
	return &mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: sanitizeMDLiteral(p.src[bStart:bEnd]),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("refdef"), profile.FieldInfo, doc.Text(label)),
	}, startIdx + 1, bEnd, true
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
	if k >= len(rest) {
		return "", "", "", false
	}
	if rest[k] == '<' {
		m := k + 1
		for m < len(rest) && rest[m] != '>' {
			if rest[m] == '\\' && m+1 < len(rest) {
				m += 2
				continue
			}
			m++
		}
		if m >= len(rest) {
			return "", "", "", false
		}
		url, k = sanitizeMDLiteral(rest[k+1:m]), m+1
	} else {
		uStart := k
		for k < len(rest) && mdCharTable[rest[k]]&mdChSpace == 0 {
			k++
		}
		if k == uStart {
			return "", "", "", false
		}
		url = sanitizeMDLiteral(rest[uStart:k])
	}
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

func (p *mdParser) parseMDParagraphOrSpecial(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32) {
	bStart := lines[startIdx].origStart
	if startIdx+1 < len(lines) && p.codec.caps.Has(vocab.CapGFM) {
		if bytes.IndexByte(p.src[lines[startIdx].innerStart:lines[startIdx].innerEnd], '|') >= 0 &&
			bytes.IndexByte(p.src[lines[startIdx+1].innerStart:lines[startIdx+1].innerEnd], '-') >= 0 {
			if d, next, end, ok := p.tryParseGFMTable(lines, startIdx, origPrefix, prevEnd); ok {
				return d, next, end
			}
		}
	}
	var pLines []mdSpan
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
						level := int64(1)
						if delim == '-' {
							level = 2
						}
						id := p.allocID()
						p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingSetext, Delim: delim, FenceLen: uLen})
						return &mdDraftNode{
							id: id, kind: profile.Heading, inlineLns: pLines, singleLine: true,
							attrs: p.canon1(profile.Heading, profile.FieldLevel, doc.Int(level)),
						}, i + 1, ln.origEnd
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
					capLns = []mdSpan{altSp}
				}
				id := p.allocID()
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
				return &mdDraftNode{
					id: id, kind: profile.Figure, inlineLns: capLns, singleLine: true,
					attrs: p.canon1(profile.Figure, profile.FieldMedia, doc.Text(urlStr)),
				}, i, bEnd
			}
		}
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return &mdDraftNode{id: id, kind: profile.Paragraph, attrs: p.canon0(profile.Paragraph), inlineLns: pLines}, i, bEnd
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
	uStr, tStr, endPos, angle, matched := parseMDLinkDestAndTitle(line, i+1)
	if !matched || endPos != len(line) {
		return mdSpan{}, "", "", false, false
	}
	return mdSpan{baseOff + 2, baseOff + uint32(i-1)}, uStr, tStr, angle, true
}

func (p *mdParser) tryParseGFMTable(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	hLn, dLn := lines[startIdx], lines[startIdx+1]
	cols, hasOuterPipes, ok := parseGFMAlignRow(trimSpaces(p.src[dLn.innerStart:dLn.innerEnd]))
	if !ok || len(cols) == 0 {
		return nil, 0, 0, false
	}
	headerCells := splitGFMTableRow(p.src, hLn.innerStart, hLn.innerEnd)
	if len(headerCells) != len(cols) {
		return nil, 0, 0, false
	}
	rows := [][]mdSpan{headerCells}
	i := startIdx + 2
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isBlankSeq(txt) || isMDBlockInterrupt(txt, p.hasHTML) || bytes.IndexByte(txt, '|') < 0 {
			break
		}
		rows = append(rows, splitGFMTableRow(p.src, lines[i].innerStart, lines[i].innerEnd))
		i++
	}
	var flags uint8
	if hasOuterPipes {
		flags |= mdFlagOuterPipes
	}
	bStart, bEnd, id := hLn.origStart, lines[i-1].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
	return &mdDraftNode{id: id, kind: profile.Table, tableCols: cols, tableRows: rows}, i, bEnd, true
}

func parseGFMAlignRow(row []byte) ([]profile.Align, bool, bool) {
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
	var cols []profile.Align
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
		cols = append(cols, a)
	}
	return cols, hasOuter, true
}

func splitGFMTableRow(src []byte, baseStart, baseEnd uint32) []mdSpan {
	s := src[baseStart:baseEnd]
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
	var cells []mdSpan
	start := 0
	for i := 0; i < len(sub); {
		i += swarNextMDTableTrigger(sub[i:])
		if i >= len(sub) {
			break
		}
		switch sub[i] {
		case '\\':
			i = min(i+2, len(sub))
		case '`':
			run := countRun(sub, i, '`')
			if end := findClosingBackticks(sub, i+run, run); end >= 0 {
				i = end + run
			} else {
				i += run
			}
		case '$':
			if run := countRun(sub, i, '$'); run > 1 {
				i += run
			} else if end, _, ok := findClosingDollar(sub, i); ok {
				i = end + 1
			} else {
				i++
			}
		case '|':
			cLo, cHi := trimSpaceBounds(sub[start:i])
			cells = append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
			i++
			start = i
		}
	}
	cLo, cHi := trimSpaceBounds(sub[start:])
	return append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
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

func (p *mdParser) parseMDInlineLines(lines []mdSpan, singleLine bool) []doc.Item {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) == 1 {
		b := trimRightSpaces(p.src[lines[0].start:lines[0].end])
		if len(b) == 0 {
			return nil
		}
		return p.parseMDInlineBytes(b, true, singleLine)
	}
	var joined []byte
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
	return p.parseMDInlineBytes(joined, true, singleLine)
}

func (p *mdParser) parseMDInlineBytes(s []byte, allowLinks, singleLine bool) []doc.Item {
	n := len(s)
	if n == 0 {
		return nil
	}
	if swarNextMDInlineTrigger(s) == n {
		txt := sanitizeMDLiteral(s)
		if singleLine {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		if txt == "" {
			return nil
		}
		return []doc.Item{doc.TextItem(txt, p.marks.Empty())}
	}

	var failBT map[int]bool
	var noCloseBracket, noCloseParen, noCloseAngle, noCloseDollar, hasDelim bool
	var toks []mdInlineTok
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			txt := lit.String()
			if singleLine {
				txt = strings.ReplaceAll(txt, "\n", " ")
			}
			if txt != "" {
				toks = append(toks, mdInlineTok{kind: mdTokText, text: txt})
			}
			lit.Reset()
		}
	}

	for i := 0; i < n; {
		switch c := s[i]; c {
		case '\n':
			if lit.Len() > 0 {
				if cur := lit.String(); cur[len(cur)-1] == ' ' {
					lit.Reset()
					lit.WriteString(strings.TrimRight(cur, " "))
				}
			}
			if singleLine {
				lit.WriteByte(' ')
			} else {
				lit.WriteByte('\n')
			}
			i++
		case '\\':
			if i+1 < n && s[i+1] == '\n' {
				if singleLine {
					lit.WriteByte(' ')
				} else {
					lit.WriteByte('\n')
				}
				i += 2
			} else if i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				lit.WriteByte(s[i+1])
				i += 2
			} else {
				lit.WriteByte('\\')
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
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			flushLit()
			rawCode := strings.ReplaceAll(sanitizeMDLiteral(s[i+run:end]), "\n", " ")
			if len(rawCode) >= 2 && rawCode[0] == ' ' && rawCode[len(rawCode)-1] == ' ' && hasNonSpace(rawCode) {
				rawCode = rawCode[1 : len(rawCode)-1]
			}
			if rawCode != "" {
				toks = append(toks, mdInlineTok{kind: mdTokCode, text: rawCode})
			}
			i = end + run
		case '$':
			run := countRun(s, i, '$')
			if noCloseDollar || run > 1 {
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(s, i)
			if !ok {
				noCloseDollar = noCloseDollar || scannedEOL
				lit.WriteByte('$')
				i++
				continue
			}
			flushLit()
			srcTxt := strings.ReplaceAll(sanitizeMDLiteral(s[i+1:end]), "\n", " ")
			var slot doc.Slot
			if srcTxt != "" {
				slot = doc.InlineSlot(doc.TextItem(srcTxt, p.marks.Empty()))
			} else {
				slot = doc.InlineSlot()
			}
			fn := doc.NewNodeWithID(p.allocID(), profile.Formula,
				p.canon1(profile.Formula, profile.FieldDialect, doc.Int(int64(profile.DialectTeX))), "", slot)
			toks = append(toks, mdInlineTok{kind: mdTokNode, node: fn})
			i = end + 1
		case '*', '_', '~':
			run := countRun(s, i, c)
			if (c == '~' && run > 2) || (c == '_' && !p.hasDelim) {
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			canOpen, canClose := computeMDFlanking(s, i, run, c)
			if !canOpen && !canClose {
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			rl := uint16(min(run, 65535))
			toks = append(toks, mdInlineTok{kind: mdTokDelim, text: string(s[i : i+run]), delim: c, origLen: rl, count: rl, canOpen: canOpen, canClose: canClose, active: true})
			i += run
		case '!':
			if i+1 < n && s[i+1] == '[' && !noCloseBracket {
				if _, _, _, _, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, i+1, noCloseParen); ok {
					if p.hasHTML {
						flushLit()
						rawImg := strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("image", rawImg, rawImg)})
						i = end
						continue
					}
				} else {
					noCloseBracket, noCloseParen = noCloseBracket || hitBrk, noCloseParen || hitPar
				}
			}
			lit.WriteByte('!')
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
			if allowLinks && !noCloseBracket && p.codec.caps.Has(vocab.CapGFM) {
				if labelBytes, urlStr, titleStr, refStyle, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, i, noCloseParen); ok {
					kids := p.parseMDInlineBytes(labelBytes, false, singleLine)
					hasText := false
					for _, k := range kids {
						if k.Node == nil && k.Text != "" {
							hasText = true
							break
						}
					}
					if hasText {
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
			lit.WriteByte('[')
			i++
		case '<':
			if !noCloseAngle {
				if urlStr, end, hitEOL, ok := matchMDAutolink(s, i); ok && allowLinks && p.codec.caps.Has(vocab.CapGFM) {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokLink, linkURL: urlStr, linkStyle: profile.LinkAutolink, linkKids: []doc.Item{doc.TextItem(urlStr, p.marks.Empty())}})
					i = end
					continue
				} else if hitEOL {
					noCloseAngle = true
				}
				if !noCloseAngle && p.hasHTML {
					if end, hitEOL, ok := matchInlineHTMLTag(s, i); ok {
						flushLit()
						rawTag := strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("html", rawTag, rawTag)})
						i = end
						continue
					} else if hitEOL {
						noCloseAngle = true
					}
				}
			}
			lit.WriteByte('<')
			i++
		case '&':
			if dec, end, ok := decodeHTMLEntity(s, i); ok {
				lit.Write(dec)
				i = end
				continue
			}
			lit.WriteByte('&')
			i++
		default:
			j := i + 1 + swarNextMDInlineTrigger(s[i+1:])
			lit.WriteString(sanitizeMDLiteral(s[i:j]))
			i = j
		}
	}
	flushLit()
	return p.resolveMDMarks(toks, hasDelim)
}

func (p *mdParser) matchMDLinkOrImage(s []byte, bracketIdx int, noParen bool) (label []byte, url, title string, style profile.LinkRefStyle, end int, hitBracketEOL, hitParenEOL, ok bool) {
	n, i := len(s), scanBracketSpan(s, bracketIdx, true)
	if i < 0 {
		return nil, "", "", 0, 0, true, false, false
	}
	label = s[bracketIdx+1 : i-1]
	if !noParen && i < n && s[i] == '(' {
		if uStr, tStr, endPos, _, matched := parseMDLinkDestAndTitle(s, i+1); matched {
			return label, uStr, tStr, profile.LinkInline, endPos, false, false, true
		}
		if bytes.IndexByte(s[i+1:], ')') < 0 {
			hitParenEOL = true
		}
	}
	if p.hasRefLink && len(p.refs) > 0 {
		if i < n && s[i] == '[' {
			if i+1 < n && s[i+1] == ']' {
				if entry, found := p.refs[normalizeRefLabel(label)]; found {
					p.lastRefLabel = sanitizeMDLiteral(label)
					return label, entry.url, entry.title, profile.LinkRefCollapsed, i + 2, false, hitParenEOL, true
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
							p.lastRefLabel = sanitizeMDLiteral(rawRef)
							return label, entry.url, entry.title, profile.LinkRefFull, rEnd + 1, false, hitParenEOL, true
						}
					}
				}
			}
		} else if entry, found := p.refs[normalizeRefLabel(label)]; found {
			p.lastRefLabel = sanitizeMDLiteral(label)
			return label, entry.url, entry.title, profile.LinkRefShortcut, i, false, hitParenEOL, true
		}
	}
	return nil, "", "", 0, 0, false, hitParenEOL, false
}

func (p *mdParser) resolveMDMarks(toks []mdInlineTok, hasDelim bool) []doc.Item {
	nt := len(toks)
	if nt == 0 {
		return nil
	}
	type mSpan struct {
		from, to int
		mask     uint8
		delim    byte
	}
	var spans []mSpan
	if hasDelim {
		var delimIdx []int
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
				spans = append(spans, mSpan{oTokIdx + 1, cTokIdx, mk, closer.delim})
				for mid := found + 1; mid < ci; mid++ {
					toks[delimIdx[mid]].active = false
				}
				if opener.count == 0 {
					opener.active = false
				}
			}
		}
	}

	var delta [3][]int
	var emDelim, strongDelim []byte
	if len(spans) > 0 {
		for k := range 3 {
			delta[k] = make([]int, nt+1)
		}
		emDelim, strongDelim = make([]byte, nt+1), make([]byte, nt+1)
		for _, sp := range spans {
			switch sp.mask {
			case inMaskEm:
				delta[0][sp.from]++
				delta[0][sp.to]--
				emDelim[sp.from] = sp.delim
			case inMaskStrong:
				delta[1][sp.from]++
				delta[1][sp.to]--
				strongDelim[sp.from] = sp.delim
			case inMaskStrike:
				delta[2][sp.from]++
				delta[2][sp.to]--
			}
		}
	}

	var c0, c1, c2 int
	var curEmD, curStrongD byte
	empty := p.marks.Empty()
	out := make([]doc.Item, 0, nt)
	for i := range toks {
		ms := empty
		if len(spans) > 0 {
			c0, c1, c2 = c0+delta[0][i], c1+delta[1][i], c2+delta[2][i]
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
				out = append(out, doc.TextItem(tk.text[:tk.count], ms))
			}
		case mdTokText:
			out = append(out, doc.TextItem(tk.text, ms))
		case mdTokCode:
			out = append(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case mdTokNode:
			out = append(out, doc.NodeItem(tk.node))
		case mdTokLink:
			linkMark := doc.Mark{Kind: profile.Link, Attrs: makeLinkAttrs(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)}
			out = appendLinkKids(out, tk.linkKids, ms, empty, linkMark)
		}
	}
	return coalesceDocItems(out)
}

func (p *mdParser) mdProseMarkSet(hasEm bool, emD byte, hasStrong bool, strongD byte, hasStrike bool) *doc.MarkSet {
	if !hasEm && !hasStrong && !hasStrike {
		return p.marks.Empty()
	}
	var ms [3]doc.Mark
	n := 0
	if hasEm {
		var a doc.Attrs
		if p.hasDelim && emD == '_' {
			a = doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})
		}
		ms[n] = doc.Mark{Kind: profile.Emphasis, Attrs: a}
		n++
	}
	if hasStrong {
		var a doc.Attrs
		if p.hasDelim && strongD == '_' {
			a = doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})
		}
		ms[n] = doc.Mark{Kind: profile.Strong, Attrs: a}
		n++
	}
	if hasStrike {
		ms[n] = doc.Mark{Kind: profile.Strike}
		n++
	}
	return p.marks.Intern(ms[:n])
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
	bSpace, aSpace := isMDSpaceRune(before), isMDSpaceRune(after)
	bPunct, aPunct := isMDPunctRune(before), isMDPunctRune(after)
	left := !aSpace && (!aPunct || bSpace || bPunct)
	right := !bSpace && (!bPunct || aSpace || aPunct)
	switch delim {
	case '*':
		return left, right
	case '_':
		return left && (!right || bPunct), right && (!left || aPunct)
	case '~':
		return left && run <= 2, right && run <= 2
	}
	return false, false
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

func parseMDLinkDestAndTitle(s []byte, start int) (url, title string, end int, angleDest, ok bool) {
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
	if s[i] == '<' {
		angleDest = true
		j := i + 1
		for j < n && s[j] != '>' && s[j] != '\n' {
			if s[j] == '\\' && j+1 < n {
				j += 2
				continue
			}
			j++
		}
		if j >= n || s[j] != '>' {
			return "", "", 0, false, false
		}
		url, i = unescapeMDPunct(s[i+1:j]), j+1
	} else {
		uStart, pDepth := i, 0
		for i < n {
			c := s[i]
			if mdCharTable[c]&mdChSpace != 0 {
				break
			}
			if c == '\\' && i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				i += 2
				continue
			}
			if c == '(' {
				pDepth++
			} else if c == ')' {
				if pDepth == 0 {
					break
				}
				pDepth--
			}
			i++
		}
		if pDepth != 0 {
			return "", "", 0, false, false
		}
		url = unescapeMDPunct(s[uStart:i])
	}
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
	tRaw, tEnd, tok := scanMDQuotedTitle(s, i)
	if !tok {
		return "", "", 0, false, false
	}
	title, i = unescapeMDPunct(tRaw), tEnd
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

var namedEntities = map[string][]byte{
	"amp": []byte("&"), "lt": []byte("<"), "gt": []byte(">"),
	"quot": []byte("\""), "apos": []byte("'"), "nbsp": []byte("\u00a0"),
}

func decodeHTMLEntity(s []byte, start int) ([]byte, int, bool) {
	semi, lim := -1, min(start+16, len(s))
	for j := start + 1; j < lim; j++ {
		if s[j] == ';' {
			semi = j
			break
		}
		if s[j] == '&' || mdCharTable[s[j]]&mdChSpace != 0 {
			return nil, 0, false
		}
	}
	if semi <= start+1 {
		return nil, 0, false
	}
	inner := s[start+1 : semi]
	if inner[0] == '#' {
		base, digits := 10, inner[1:]
		if len(inner) >= 2 && (inner[1] == 'x' || inner[1] == 'X') {
			base, digits = 16, inner[2:]
		}
		val, err := strconv.ParseUint(string(digits), base, 32)
		if err != nil {
			return nil, 0, false
		}
		r := rune(val)
		if r == 0 || !utf8.ValidRune(r) {
			r = utf8.RuneError
		}
		var buf [4]byte
		return buf[:utf8.EncodeRune(buf[:], r)], semi + 1, true
	}
	if dec, ok := namedEntities[string(inner)]; ok {
		return dec, semi + 1, true
	}
	return nil, 0, false
}

func countMDIndentCols(b []byte) (cols, byteOff int) {
	for byteOff < len(b) {
		if b[byteOff] == ' ' {
			cols, byteOff = cols+1, byteOff+1
		} else if b[byteOff] == '\t' {
			cols, byteOff = cols+4-(cols%4), byteOff+1
		} else {
			break
		}
	}
	return cols, byteOff
}

func stripMDIndentCols(b []byte, maxCols int) int {
	cols, i := 0, 0
	for i < len(b) && cols < maxCols {
		if b[i] == ' ' {
			cols, i = cols+1, i+1
		} else if b[i] == '\t' {
			cols, i = cols+4-(cols%4), i+1
		} else {
			break
		}
	}
	return i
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
	if ind >= 4 || st >= len(txt) {
		return false
	}
	rest := txt[st:]
	switch rest[0] {
	case '#':
		_, _, _, _, ok := matchATXHeading(rest)
		return ok
	case '>':
		return true
	case '`', '~':
		_, _, _, ok := matchMDFencedCodeOpen(rest)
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
		return ok && startNum == 1
	case '<':
		return hasHTML && matchHTMLBlockStart(rest, false) > 0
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
