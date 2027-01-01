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
	for c := byte(0x21); c <= 0x2F; c++ {
		mdCharTable[c] |= mdChPunct
	}
	for c := byte(0x3A); c <= 0x40; c++ {
		mdCharTable[c] |= mdChPunct
	}
	for c := byte(0x5B); c <= 0x60; c++ {
		mdCharTable[c] |= mdChPunct
	}
	for c := byte(0x7B); c <= 0x7E; c++ {
		mdCharTable[c] |= mdChPunct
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

// NewMDCodec constructs a CommonMark/GFM codec using profile.SchemaFor(vocab.CapsMarkdown).
func NewMDCodec() *MDCodec {
	return &MDCodec{
		caps:   vocab.CapsMarkdown,
		schema: profile.SchemaFor(vocab.CapsMarkdown),
	}
}

// NewMDCodecWithSchema constructs an MDCodec backed by a caller-supplied schema.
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

// Format returns FormatMarkdown.
func (*MDCodec) Format() FormatID { return FormatMarkdown }

// Capabilities returns the capability set for this codec.
func (c *MDCodec) Capabilities() vocab.CapabilitySet { return c.caps }

// Schema returns the doc.Schema used by this codec.
func (c *MDCodec) Schema() *doc.Schema { return c.schema }

// Parse parses CommonMark/GFM bytes into a validated *doc.Snapshot with
// detached Model C+ provenance.
func (c *MDCodec) Parse(src []byte) (*doc.Snapshot, error) {
	return c.parse(src, false)
}

// Emit writes snap as CommonMark/GFM bytes with Model C+ minimal-diff semantics.
func (c *MDCodec) Emit(w io.Writer, snap *doc.Snapshot) error {
	return c.emit(w, snap)
}

// AsNotation projects a read-only vocab.NotationSpec for Markdown mode.
func (c *MDCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatMarkdown, caps, opts)
}

// ParseMD parses CommonMark/GFM bytes using the default CapsMarkdown codec.
func ParseMD(src []byte) (*doc.Snapshot, error) { return defaultMDCodec.Parse(src) }

// ParseMDWith parses CommonMark/GFM bytes using a caller-supplied schema.
func ParseMDWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == defaultMDCodec.schema {
		return defaultMDCodec.Parse(src)
	}
	return NewMDCodecWithSchema(schema, vocab.CapsMarkdown).Parse(src)
}

// EmitMD writes snap as CommonMark/GFM bytes using the default CapsMarkdown codec.
func EmitMD(w io.Writer, snap *doc.Snapshot) error { return defaultMDCodec.Emit(w, snap) }

// EmitMDBytes returns snap serialized as CommonMark/GFM bytes.
func EmitMDBytes(snap *doc.Snapshot) ([]byte, error) {
	var buf bytes.Buffer
	if err := defaultMDCodec.Emit(&buf, snap); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// --- Phase 1 & 2 Native CommonMark/GFM Parser ---------------------------

type mdLine struct {
	origStart  uint32
	origEnd    uint32
	innerStart uint32
	innerEnd   uint32
}

type mdRefEntry struct {
	origLabel string
	url       string
	title     string
	blockID   doc.ID
}

type mdSpan struct {
	start uint32
	end   uint32
}

// mdDraftNode is a lightweight Phase-1 block node whose inline text is parsed
// in Phase 2 once the full LinkRefTable has been collected.
type mdDraftNode struct {
	id         doc.ID
	kind       doc.Kind
	attrs      doc.Attrs
	literal    string // for Code, Math, OpaqueBlock
	inlineLns  []mdSpan
	singleLine bool // Heading, Figure caption (Lines: false)
	children   []*mdDraftNode
	// List item head lines (hoisted from first Paragraph child in Phase 1/2).
	itemHead []mdSpan
	itemBody []*mdDraftNode
	// Table structure.
	tableCols []profile.Align
	tableRows [][]mdSpan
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
	noSetext     bool // true for clipboard paste mode (ParseMarkdownSlice)
	sliceMode    bool // true when building fresh (id==0) slice nodes without Snapshot/Provenance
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
	pr := doc.Provenance{
		Raw:        p.slice(rawStart, rawEnd),
		OrigPrefix: origPrefix,
		Style:      style,
	}
	if leadEnd > leadStart {
		pr.LeadTrivia = p.slice(leadStart, leadEnd)
	}
	p.prov[id] = pr
}

func (c *MDCodec) parseSliceNodes(src []byte, noSetext bool) ([]*doc.Node, *doc.Interner) {
	marks := doc.NewInterner()
	if len(src) == 0 {
		return nil, marks
	}
	p := &mdParser{
		codec:      c,
		schema:     c.schema,
		marks:      marks,
		src:        src,
		hasDelim:   c.caps.Has(vocab.CapUnderscoreEmphasis),
		hasHTML:    c.caps.Has(vocab.CapOpaqueHTML),
		hasRefLink: c.caps.Has(vocab.CapRefLinks),
		hasSetext:  c.caps.Has(vocab.CapSetextHeading) && !noSetext,
		hasIndCode: c.caps.Has(vocab.CapIndentedCode),
		hasTilde:   c.caps.Has(vocab.CapTildeFence),
		hasFM:      c.caps.Has(vocab.CapFrontmatter),
		hasTypst:   c.caps.Has(vocab.CapMathTypst),
		noSetext:   noSetext,
		sliceMode:  true,
	}
	hasBOM := len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF
	startOff := uint32(0)
	if hasBOM {
		startOff = 3
	}
	n := uint32(len(src))
	lines := make([]mdLine, 0, max(len(src)/48, 8))
	pos := startOff
	for pos < n {
		nl := findNewline(src[pos:])
		le := pos + uint32(nl)
		contentEnd := le
		if contentEnd > pos && src[contentEnd-1] == '\r' {
			contentEnd--
		}
		lines = append(lines, mdLine{
			origStart:  pos,
			origEnd:    contentEnd,
			innerStart: pos,
			innerEnd:   contentEnd,
		})
		if le < n {
			pos = le + 1
		} else {
			pos = n
		}
	}
	var topDrafts []*mdDraftNode
	lineIdx := 0
	if p.hasFM && len(lines) >= 2 {
		if fmEnd, _, ok := matchMDFrontmatter(src, lines); ok {
			bStart := lines[0].origStart
			bEnd := lines[fmEnd].origEnd
			topDrafts = append(topDrafts, &mdDraftNode{
				kind: profile.OpaqueBlock,
				attrs: p.schema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
					doc.Field{Num: profile.FieldFlavor, Value: doc.Text("frontmatter")},
				)),
				literal: sanitizeMDLiteral(src[bStart:bEnd]),
			})
			lineIdx = fmEnd + 1
		}
	}
	bodyDrafts, _ := p.parseBlockSlice(lines[lineIdx:], "", 0, 0)
	topDrafts = append(topDrafts, bodyDrafts...)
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
	hasCRLF := false
	if nl := findNewline(rawCopy); nl < len(rawCopy) && nl > 0 && rawCopy[nl-1] == '\r' {
		hasCRLF = true
	}
	var sf *doc.SourceFile
	if len(rawCopy) > 0 {
		sf = &doc.SourceFile{
			Bytes:   rawCopy,
			Hash:    sha256.Sum256(rawCopy),
			HasCRLF: hasCRLF,
			HasBOM:  hasBOM,
		}
	}

	p := &mdParser{
		codec:      c,
		schema:     c.schema,
		marks:      marks,
		sf:         sf,
		src:        rawCopy,
		prov:       make(map[doc.ID]doc.Provenance, max(len(rawCopy)/64, 8)),
		hasDelim:   c.caps.Has(vocab.CapUnderscoreEmphasis),
		hasHTML:    c.caps.Has(vocab.CapOpaqueHTML),
		hasRefLink: c.caps.Has(vocab.CapRefLinks),
		hasSetext:  c.caps.Has(vocab.CapSetextHeading) && !noSetext,
		hasIndCode: c.caps.Has(vocab.CapIndentedCode),
		hasTilde:   c.caps.Has(vocab.CapTildeFence),
		hasFM:      c.caps.Has(vocab.CapFrontmatter),
		hasTypst:   c.caps.Has(vocab.CapMathTypst),
		noSetext:   noSetext,
	}

	rootID := p.allocID()
	var topDrafts []*mdDraftNode

	if len(rawCopy) > 0 {
		startOff := uint32(0)
		if hasBOM {
			startOff = 3
		}
		n := uint32(len(rawCopy))
		lines := make([]mdLine, 0, max(len(rawCopy)/48, 8))
		pos := startOff
		for pos < n {
			nl := findNewline(rawCopy[pos:])
			le := pos + uint32(nl)
			contentEnd := le
			if contentEnd > pos && rawCopy[contentEnd-1] == '\r' {
				contentEnd--
			}
			lines = append(lines, mdLine{
				origStart:  pos,
				origEnd:    contentEnd,
				innerStart: pos,
				innerEnd:   contentEnd,
			})
			if le < n {
				pos = le + 1
			} else {
				pos = n
			}
		}

		prevEnd := uint32(0)
		lineIdx := 0

		// Byte-0 YAML/TOML frontmatter (§2.2).
		if p.hasFM && len(lines) >= 2 {
			if fmEnd, delim, ok := matchMDFrontmatter(rawCopy, lines); ok {
				bStart := lines[0].origStart
				bEnd := lines[fmEnd].origEnd
				id := p.allocID()
				lit := sanitizeMDLiteral(rawCopy[bStart:bEnd])
				d := &mdDraftNode{
					id:   id,
					kind: profile.OpaqueBlock,
					attrs: p.schema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
						doc.Field{Num: profile.FieldFlavor, Value: doc.Text("frontmatter")},
					)),
					literal: lit,
				}
				p.setProv(id, bStart, bEnd, prevEnd, bStart, "", doc.StyleToken{Delim: delim, FenceLen: 3})
				topDrafts = append(topDrafts, d)
				prevEnd = bEnd
				lineIdx = fmEnd + 1
			}
		}

		bodyDrafts, lastEnd := p.parseBlockSlice(lines[lineIdx:], "", 0, prevEnd)
		topDrafts = append(topDrafts, bodyDrafts...)
		if lastEnd < n {
			p.prov[rootID] = doc.Provenance{TrailTrivia: p.slice(lastEnd, n)}
		}
	}

	// Phase 2: materialize *doc.Node tree (parsing inlines with complete LinkRefTable).
	topNodes := make([]*doc.Node, len(topDrafts))
	for i, d := range topDrafts {
		topNodes[i] = p.materialize(d)
	}
	assignChildOrds(topNodes)

	root := doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(topNodes...))
	snap, err := doc.NewSnapshot(c.schema, marks, root, uint64(p.nextID)+1)
	if err != nil {
		return nil, err
	}
	if sf != nil {
		snap = snap.WithProvenance(sf, p.prov)
	}
	return snap, nil
}

func (p *mdParser) materialize(d *mdDraftNode) *doc.Node {
	switch d.kind {
	case profile.Paragraph:
		items := p.parseMDInlineLines(d.inlineLns, false)
		return doc.NewNodeWithID(d.id, profile.Paragraph, d.attrs, "", doc.InlineSlot(items...))

	case profile.Heading:
		items := p.parseMDInlineLines(d.inlineLns, true)
		return doc.NewNodeWithID(d.id, profile.Heading, d.attrs, "", doc.InlineSlot(items...))

	case profile.Figure:
		items := p.parseMDInlineLines(d.inlineLns, true)
		return doc.NewNodeWithID(d.id, profile.Figure, d.attrs, "", doc.InlineSlot(items...))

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
		kids := make([]*doc.Node, len(d.children))
		for i, c := range d.children {
			kids[i] = p.materialize(c)
		}
		assignChildOrds(kids)
		return doc.NewNodeWithID(d.id, d.kind, d.attrs, "", doc.BlockSlot(kids...))

	case profile.Item:
		headItems := p.parseMDInlineLines(d.itemHead, false)
		bodyNodes := make([]*doc.Node, len(d.itemBody))
		for i, c := range d.itemBody {
			bodyNodes[i] = p.materialize(c)
		}
		assignChildOrds(bodyNodes)
		return doc.NewNodeWithID(d.id, profile.Item, d.attrs, "", doc.InlineSlot(headItems...), doc.BlockSlot(bodyNodes...))

	case profile.Table:
		numCols := len(d.tableCols)
		if numCols == 0 {
			numCols = 1
		}
		colRecs := make([]doc.Attrs, numCols)
		for i := range numCols {
			var cf []doc.Field
			if i < len(d.tableCols) && d.tableCols[i] != profile.AlignStart {
				cf = append(cf, doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(d.tableCols[i]))})
			}
			colRecs[i] = doc.MakeAttrs(cf...)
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
		attrs := p.schema.Canonical(profile.Table, doc.MakeAttrs(
			doc.Field{Num: profile.FieldColumns, Value: doc.List(colRecs...)},
			doc.Field{Num: profile.FieldHeader, Value: doc.Bool(true)},
		))
		return doc.NewNodeWithID(d.id, profile.Table, attrs, "", doc.BlockSlot(rows...))
	}
	return doc.NewNodeWithID(d.id, d.kind, d.attrs, "")
}

// sanitizeMDLiteral removes '\r', NUL, and doc.NodeByte (0x1A) and replaces
// invalid UTF-8 sequences with U+FFFD so doc.Validate() always passes.
func sanitizeMDLiteral(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	clean := true
	checkedUTF8 := false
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
		c := b[i]
		if c < 0x80 {
			switch c {
			case '\r':
				if i+1 < len(b) && b[i+1] == '\n' {
					sb.WriteByte('\n')
					i += 2
				} else {
					sb.WriteByte('\n')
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
	l1 := src[lines[1].innerStart:lines[1].innerEnd]
	if isMDBlankBytes(l1) {
		return 0, 0, false
	}
	for i := 1; i < len(lines); i++ {
		li := trimRightMDSpaces(src[lines[i].innerStart:lines[i].innerEnd])
		if delim == '-' && len(li) == 3 && ((li[0] == '-' && li[1] == '-' && li[2] == '-') || (li[0] == '.' && li[1] == '.' && li[2] == '.')) {
			return i, delim, true
		}
		if delim == '+' && len(li) == 3 && li[0] == '+' && li[1] == '+' && li[2] == '+' {
			return i, delim, true
		}
	}
	return 0, 0, false
}

func (p *mdParser) parseBlockSlice(lines []mdLine, origPrefix string, depth int, prevEnd uint32) ([]*mdDraftNode, uint32) {
	var out []*mdDraftNode
	i := 0
	n := len(lines)

	for i < n {
		ln := lines[i]
		text := p.src[ln.innerStart:ln.innerEnd]
		if isMDBlankBytes(text) {
			i++
			continue
		}
		if depth >= maxMDNestingDepth {
			d, next, end := p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd)
			out = append(out, d)
			prevEnd = end
			i = next
			continue
		}

		indent, stripped := countMDIndentCols(text)
		bStart := ln.origStart

		// 1. 4-space indented code block.
		if p.hasIndCode && indent >= 4 {
			d, next, end := p.parseIndentedCode(lines, i, origPrefix, prevEnd)
			out = append(out, d)
			prevEnd = end
			i = next
			continue
		}

		rest := text[stripped:]
		c0 := rest[0]

		// 2. Fenced code block (``` or ~~~).
		if c0 == '`' || (c0 == '~' && p.hasTilde) {
			if delim, fLen, info, ok := matchMDFencedCodeOpen(rest); ok {
				d, next, end := p.parseFencedCode(lines, i, origPrefix, prevEnd, indent, delim, fLen, info)
				out = append(out, d)
				prevEnd = end
				i = next
				continue
			}
		}

		// 3. Math block ($$).
		if c0 == '$' && len(rest) >= 2 && rest[1] == '$' {
			if fLen, dialect, ok := matchMDMathBlockOpen(rest); ok {
				d, next, end := p.parseMathBlock(lines, i, origPrefix, prevEnd, fLen, dialect)
				out = append(out, d)
				prevEnd = end
				i = next
				continue
			}
		}

		// 4. ATX heading.
		if c0 == '#' {
			if level, cOff, cLen, hasClosing, ok := matchATXHeading(rest); ok {
				bEnd := ln.origEnd
				var flags uint8
				if hasClosing {
					flags |= mdFlagClosingHashes
				}
				id := p.allocID()
				var lns []mdSpan
				if cLen > 0 {
					s0 := ln.innerStart + uint32(stripped+cOff)
					lns = []mdSpan{{start: s0, end: s0 + uint32(cLen)}}
				}
				d := &mdDraftNode{
					id:         id,
					kind:       profile.Heading,
					attrs:      p.schema.Canonical(profile.Heading, doc.MakeAttrs(doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(level))})),
					inlineLns:  lns,
					singleLine: true,
				}
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingATX, Delim: '#', Flags: flags})
				out = append(out, d)
				prevEnd = bEnd
				i++
				continue
			}
		}

		// 5. Thematic break.
		if c0 == '-' || c0 == '*' || c0 == '_' {
			if delim, ok := matchThematicBreak(rest); ok {
				bEnd := ln.origEnd
				id := p.allocID()
				d := &mdDraftNode{
					id:    id,
					kind:  profile.Divider,
					attrs: p.schema.Canonical(profile.Divider, doc.Attrs{}),
				}
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: delim})
				out = append(out, d)
				prevEnd = bEnd
				i++
				continue
			}
		}

		// 6. Blockquote.
		if c0 == '>' {
			d, next, end := p.parseBlockQuote(lines, i, origPrefix, depth, prevEnd)
			out = append(out, d)
			prevEnd = end
			i = next
			continue
		}

		// 7. List.
		if c0 == '-' || c0 == '*' || c0 == '+' || (c0 >= '0' && c0 <= '9') {
			if style, startNum, delim, _, ok := matchMDListMarker(rest); ok {
				d, next, end := p.parseMDList(lines, i, origPrefix, depth, prevEnd, style, startNum, delim)
				out = append(out, d)
				prevEnd = end
				i = next
				continue
			}
		}

		// 8. HTML block (CM §4.6 types 1-7).
		if p.hasHTML && c0 == '<' {
			if htmlType := matchHTMLBlockStart(rest, true); htmlType > 0 {
				d, next, end := p.parseHTMLBlock(lines, i, origPrefix, prevEnd, htmlType)
				out = append(out, d)
				prevEnd = end
				i = next
				continue
			}
		}

		// 9. Footnote def ([^label]:) or Link RefDef ([label]: url).
		if c0 == '[' {
			if p.hasRefLink && len(rest) >= 4 && rest[1] == '^' {
				if d, next, end, ok := p.tryParseFootnoteDef(lines, i, origPrefix, prevEnd); ok {
					out = append(out, d)
					prevEnd = end
					i = next
					continue
				}
			}
			if p.hasRefLink {
				if d, next, end, ok := p.tryParseRefDef(lines, i, origPrefix, prevEnd); ok {
					out = append(out, d)
					prevEnd = end
					i = next
					continue
				}
			}
		}

		// 10. GFM table, Setext heading, standalone image, or paragraph.
		d, next, end := p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd)
		out = append(out, d)
		prevEnd = end
		i = next
	}
	return out, prevEnd
}

func (p *mdParser) parseIndentedCode(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32) {
	i := startIdx
	lastNonBlank := startIdx
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isMDBlankBytes(txt) {
			i++
			continue
		}
		if ind, _ := countMDIndentCols(txt); ind < 4 {
			break
		}
		lastNonBlank = i
		i++
	}
	endIdx := lastNonBlank
	bStart := lines[startIdx].origStart
	bEnd := lines[endIdx].origEnd

	var sb strings.Builder
	for k := startIdx; k <= endIdx; k++ {
		if k > startIdx {
			sb.WriteByte('\n')
		}
		txt := p.src[lines[k].innerStart:lines[k].innerEnd]
		off := stripMDIndentCols(txt, 4)
		sb.WriteString(sanitizeMDLiteral(txt[off:]))
	}
	id := p.allocID()
	d := &mdDraftNode{
		id:      id,
		kind:    profile.Code,
		attrs:   p.schema.Canonical(profile.Code, doc.Attrs{}),
		literal: sb.String(),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeIndented, Indent: 4})
	return d, endIdx + 1, bEnd
}

func matchMDFencedCodeOpen(rest []byte) (delim byte, fLen uint8, info string, ok bool) {
	delim = rest[0]
	n := 0
	for n < len(rest) && rest[n] == delim {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	after := rest[n:]
	if delim == '`' && bytes.IndexByte(after, '`') >= 0 {
		return 0, 0, "", false
	}
	lo, hi := trimMDSpacesOffsets(after)
	if hi > lo {
		info = sanitizeMDLiteral(after[lo:hi])
	}
	return delim, uint8(min(n, 255)), info, true
}

func (p *mdParser) parseFencedCode(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, openIndent int, delim byte, fLen uint8, info string) (*mdDraftNode, int, uint32) {
	i := startIdx + 1
	bodyEndIdx := len(lines) - 1
	closeIdx := -1
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == delim {
			r := txt[st:]
			cnt := 0
			for cnt < len(r) && r[cnt] == delim {
				cnt++
			}
			if cnt >= int(fLen) && isMDBlankBytes(r[cnt:]) {
				closeIdx = i
				bodyEndIdx = i - 1
				break
			}
		}
		i++
	}
	endIdx := len(lines) - 1
	if closeIdx >= 0 {
		endIdx = closeIdx
	}
	bStart := lines[startIdx].origStart
	bEnd := lines[endIdx].origEnd

	var sb strings.Builder
	for k := startIdx + 1; k <= bodyEndIdx; k++ {
		if k > startIdx+1 {
			sb.WriteByte('\n')
		}
		txt := p.src[lines[k].innerStart:lines[k].innerEnd]
		off := stripMDIndentCols(txt, openIndent)
		sb.WriteString(sanitizeMDLiteral(txt[off:]))
	}
	id := p.allocID()
	d := &mdDraftNode{
		id:      id,
		kind:    profile.Code,
		attrs:   p.schema.Canonical(profile.Code, doc.MakeAttrs(doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})),
		literal: sb.String(),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: delim, FenceLen: fLen, Indent: uint8(openIndent)})
	return d, endIdx + 1, bEnd
}

func matchMDMathBlockOpen(rest []byte) (fLen uint8, dialect string, ok bool) {
	n := 0
	for n < len(rest) && rest[n] == '$' {
		n++
	}
	if n < 2 {
		return 0, "", false
	}
	after := rest[n:]
	if bytes.IndexByte(after, '$') >= 0 {
		return 0, "", false
	}
	lo, hi := trimMDSpacesOffsets(after)
	if hi > lo {
		for k := lo; k < hi; k++ {
			if mdCharTable[after[k]]&mdChSpace != 0 {
				return 0, "", false
			}
		}
		dialect = strings.ToLower(string(after[lo:hi]))
	}
	return uint8(min(n, 255)), dialect, true
}

func (p *mdParser) parseMathBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, fLen uint8, dialectStr string) (*mdDraftNode, int, uint32) {
	i := startIdx + 1
	closeIdx := -1
	bodyEndIdx := len(lines) - 1
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == '$' {
			r := txt[st:]
			cnt := 0
			for cnt < len(r) && r[cnt] == '$' {
				cnt++
			}
			if cnt >= int(fLen) && isMDBlankBytes(r[cnt:]) {
				closeIdx = i
				bodyEndIdx = i - 1
				break
			}
		}
		i++
	}
	endIdx := len(lines) - 1
	if closeIdx >= 0 {
		endIdx = closeIdx
	}
	bStart := lines[startIdx].origStart
	bEnd := lines[endIdx].origEnd

	var sb strings.Builder
	for k := startIdx + 1; k <= bodyEndIdx; k++ {
		if k > startIdx+1 {
			sb.WriteByte('\n')
		}
		sb.WriteString(sanitizeMDLiteral(p.src[lines[k].innerStart:lines[k].innerEnd]))
	}
	dialect := profile.DialectTeX
	if dialectStr == "typst" && p.hasTypst {
		dialect = profile.DialectTypst
	}
	id := p.allocID()
	d := &mdDraftNode{
		id:      id,
		kind:    profile.Math,
		attrs:   p.schema.Canonical(profile.Math, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))})),
		literal: sb.String(),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: '$', FenceLen: fLen})
	return d, endIdx + 1, bEnd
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
			sub = append(sub, mdLine{
				origStart:  ln.origStart,
				origEnd:    ln.origEnd,
				innerStart: ln.innerStart + uint32(after),
				innerEnd:   ln.innerEnd,
			})
			i++
			continue
		}
		if i > startIdx && !isMDBlankBytes(txt) && !isMDBlockInterrupt(txt, p.hasHTML) {
			prev := sub[len(sub)-1]
			prevTxt := p.src[prev.innerStart:prev.innerEnd]
			if !isMDBlankBytes(prevTxt) && !isQuoteNonLazyPrev(prevTxt) {
				sub = append(sub, mdLine{
					origStart:  ln.origStart,
					origEnd:    ln.origEnd,
					innerStart: ln.innerStart,
					innerEnd:   ln.innerEnd,
				})
				i++
				continue
			}
		}
		break
	}
	bStart := lines[startIdx].origStart
	bEnd := lines[i-1].origEnd

	qID := p.allocID()
	childPrefix := appendMDPrefix(origPrefix, "> ")
	children, _ := p.parseBlockSlice(sub, childPrefix, depth+1, bStart)
	d := &mdDraftNode{
		id:       qID,
		kind:     profile.Quote,
		attrs:    p.schema.Canonical(profile.Quote, doc.Attrs{}),
		children: children,
	}
	p.setProv(qID, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: '>'})
	return d, i, bEnd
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
		if _, _, _, ok := matchMDFencedCodeOpen(r); ok {
			return true
		}
	}
	return false
}

func (p *mdParser) parseMDList(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32, style profile.ListStyle, startNum int, delim byte) (*mdDraftNode, int, uint32) {
	bStart := lines[startIdx].origStart
	listID := p.allocID()
	var items []*mdDraftNode
	i := startIdx
	prevItemEnd := bStart
	isLoose := false

	for i < len(lines) {
		sawBlank := false
		j := i
		for j < len(lines) && isMDBlankBytes(p.src[lines[j].innerStart:lines[j].innerEnd]) {
			sawBlank = true
			j++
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

		contentIndent := ind + mLen
		itemStart := lines[i].origStart

		afterMarker := rest[mLen:]
		task := profile.NoTask
		var itemFlags uint8
		taskSkip := 0
		if len(afterMarker) >= 3 && afterMarker[0] == '[' && afterMarker[2] == ']' && (len(afterMarker) == 3 || afterMarker[3] == ' ' || afterMarker[3] == '\t') {
			switch afterMarker[1] {
			case ' ':
				task = profile.TaskOpen
				taskSkip = 3
				if len(afterMarker) > 3 {
					taskSkip = 4
				}
			case 'x':
				task = profile.TaskDone
				taskSkip = 3
				if len(afterMarker) > 3 {
					taskSkip = 4
				}
			case 'X':
				task = profile.TaskDone
				itemFlags |= mdFlagUpperTaskX
				taskSkip = 3
				if len(afterMarker) > 3 {
					taskSkip = 4
				}
			}
		}

		sub := []mdLine{{
			origStart:  lines[i].origStart,
			origEnd:    lines[i].origEnd,
			innerStart: lines[i].innerStart + uint32(st+mLen+taskSkip),
			innerEnd:   lines[i].innerEnd,
		}}
		lastNonBlank := i
		k := i + 1
		itemHasInternalBlank := false
		sawBlankInItem := false
		for k < len(lines) {
			kt := p.src[lines[k].innerStart:lines[k].innerEnd]
			if isMDBlankBytes(kt) {
				sub = append(sub, mdLine{
					origStart:  lines[k].origStart,
					origEnd:    lines[k].origEnd,
					innerStart: lines[k].innerStart,
					innerEnd:   lines[k].innerEnd,
				})
				sawBlankInItem = true
				k++
				continue
			}
			kind, kst := countMDIndentCols(kt)
			if kind >= contentIndent {
				if sawBlankInItem {
					itemHasInternalBlank = true
				}
				cut := stripMDIndentCols(kt, contentIndent)
				sub = append(sub, mdLine{
					origStart:  lines[k].origStart,
					origEnd:    lines[k].origEnd,
					innerStart: lines[k].innerStart + uint32(cut),
					innerEnd:   lines[k].innerEnd,
				})
				lastNonBlank = k
				k++
				continue
			}
			if kind < 4 {
				if st2, _, delim2, _, ok := matchMDListMarker(kt[kst:]); ok && st2 == style && delim2 == delim {
					break
				}
			}
			if !sawBlankInItem && !isMDBlockInterrupt(kt, p.hasHTML) {
				sub = append(sub, mdLine{
					origStart:  lines[k].origStart,
					origEnd:    lines[k].origEnd,
					innerStart: lines[k].innerStart,
					innerEnd:   lines[k].innerEnd,
				})
				lastNonBlank = k
				k++
				continue
			}
			break
		}
		sub = sub[:lastNonBlank-i+1]
		if itemHasInternalBlank {
			isLoose = true
		}

		itemEnd := lines[lastNonBlank].origEnd
		itemID := p.allocID()
		itemPrefix := appendMDPrefix(origPrefix, spacesOf(contentIndent))
		innerBlocks, _ := p.parseBlockSlice(sub, itemPrefix, depth+1, itemStart)

		// Hoist first Paragraph child into profile.Item.Slot(0) (head); rest into Slot(1) (body).
		var headLns []mdSpan
		var body []*mdDraftNode
		if len(innerBlocks) > 0 && innerBlocks[0].kind == profile.Paragraph {
			headLns = innerBlocks[0].inlineLns
			body = innerBlocks[1:]
		} else {
			body = innerBlocks
		}

		item := &mdDraftNode{
			id:       itemID,
			kind:     profile.Item,
			attrs:    p.schema.Canonical(profile.Item, doc.MakeAttrs(doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))})),
			itemHead: headLns,
			itemBody: body,
		}
		p.setProv(itemID, itemStart, itemEnd, prevItemEnd, itemStart, origPrefix, doc.StyleToken{Delim: delim, Indent: uint8(min(contentIndent, 255)), Flags: itemFlags})
		items = append(items, item)
		prevItemEnd = itemEnd
		i = lastNonBlank + 1
	}

	bEnd := prevItemEnd
	variant := variantListTight
	if isLoose {
		variant = variantListLoose
	}
	attrs := p.schema.Canonical(profile.List, doc.MakeAttrs(
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
		doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(startNum))},
	))
	list := &mdDraftNode{
		id:       listID,
		kind:     profile.List,
		attrs:    attrs,
		children: items,
	}
	p.setProv(listID, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variant, Delim: delim})
	return list, i, bEnd
}

func appendMDPrefix(base, add string) string {
	if base == "" {
		return add
	}
	if add == "" {
		return base
	}
	return base + add
}

func (p *mdParser) parseHTMLBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, htmlType int) (*mdDraftNode, int, uint32) {
	i := startIdx
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if htmlType == 6 || htmlType == 7 {
			if i > startIdx && isMDBlankBytes(txt) {
				i--
				break
			}
		} else {
			if isHTMLBlockEnd(txt, htmlType) {
				break
			}
		}
		if i == len(lines)-1 {
			break
		}
		i++
	}
	bStart := lines[startIdx].origStart
	bEnd := lines[i].origEnd
	id := p.allocID()
	d := &mdDraftNode{
		id:      id,
		kind:    profile.OpaqueBlock,
		attrs:   p.schema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(doc.Field{Num: profile.FieldFlavor, Value: doc.Text("html")})),
		literal: sanitizeMDLiteral(p.src[bStart:bEnd]),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return d, i + 1, bEnd
}

func (p *mdParser) tryParseFootnoteDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	txt := p.src[ln.innerStart:ln.innerEnd]
	_, st := countMDIndentCols(txt)
	rest := txt[st:]
	if len(rest) < 5 || rest[0] != '[' || rest[1] != '^' {
		return nil, 0, 0, false
	}
	closeIdx := bytes.IndexByte(rest[2:], ']')
	if closeIdx <= 0 {
		return nil, 0, 0, false
	}
	closeIdx += 2
	if closeIdx+1 >= len(rest) || rest[closeIdx+1] != ':' {
		return nil, 0, 0, false
	}
	label := sanitizeMDLiteral(rest[2:closeIdx])
	bodyStart := closeIdx + 2
	if bodyStart < len(rest) && (rest[bodyStart] == ' ' || rest[bodyStart] == '\t') {
		bodyStart++
	}
	endIdx := startIdx
	for k := startIdx + 1; k < len(lines); k++ {
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		if isMDBlankBytes(kt) {
			break
		}
		if ind, _ := countMDIndentCols(kt); ind < 4 {
			break
		}
		endIdx = k
	}
	bStart := ln.origStart
	bEnd := lines[endIdx].origEnd
	var sb strings.Builder
	sb.WriteString(sanitizeMDLiteral(rest[bodyStart:]))
	for k := startIdx + 1; k <= endIdx; k++ {
		sb.WriteByte('\n')
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		cut := stripMDIndentCols(kt, 4)
		sb.WriteString(sanitizeMDLiteral(kt[cut:]))
	}
	id := p.allocID()
	d := &mdDraftNode{
		id:   id,
		kind: profile.OpaqueBlock,
		attrs: p.schema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
			doc.Field{Num: profile.FieldFlavor, Value: doc.Text("footnote")},
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(label)},
		)),
		literal: sb.String(),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return d, endIdx + 1, bEnd, true
}

func (p *mdParser) tryParseRefDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	txt := p.src[ln.innerStart:ln.innerEnd]
	_, st := countMDIndentCols(txt)
	rest := txt[st:]
	label, url, title, ok := parseRefDefLine(rest)
	if !ok {
		return nil, 0, 0, false
	}
	key := normalizeRefLabel([]byte(label))
	if key == "" {
		return nil, 0, 0, false
	}

	bStart := ln.origStart
	bEnd := ln.origEnd
	id := p.allocID()
	d := &mdDraftNode{
		id:   id,
		kind: profile.OpaqueBlock,
		attrs: p.schema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
			doc.Field{Num: profile.FieldFlavor, Value: doc.Text("refdef")},
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(label)},
		)),
		literal: sanitizeMDLiteral(p.src[bStart:bEnd]),
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})

	if p.refs == nil {
		p.refs = make(map[string]mdRefEntry, 8)
	}
	if _, exists := p.refs[key]; !exists {
		p.refs[key] = mdRefEntry{
			origLabel: label,
			url:       url,
			title:     title,
			blockID:   id,
		}
	}
	return d, startIdx + 1, bEnd, true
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
		uStart := k + 1
		m := uStart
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
		url = sanitizeMDLiteral(rest[uStart:m])
		k = m + 1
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
		spBefore++
		k++
	}
	if k < len(rest) {
		if spBefore == 0 {
			return "", "", "", false
		}
		var closeCh byte
		switch rest[k] {
		case '"':
			closeCh = '"'
		case '\'':
			closeCh = '\''
		case '(':
			closeCh = ')'
		default:
			return "", "", "", false
		}
		tStart := k + 1
		m := tStart
		for m < len(rest) && rest[m] != closeCh {
			if rest[m] == '\\' && m+1 < len(rest) {
				m += 2
				continue
			}
			m++
		}
		if m >= len(rest) || !isMDBlankBytes(rest[m+1:]) {
			return "", "", "", false
		}
		title = sanitizeMDLiteral(rest[tStart:m])
	}
	return label, url, title, true
}

func (p *mdParser) parseMDParagraphOrSpecial(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32) {
	bStart := lines[startIdx].origStart

	// 2-line GFM Pipe Table lookahead.
	if startIdx+1 < len(lines) && p.codec.caps.Has(vocab.CapGFM) {
		hTxt := p.src[lines[startIdx].innerStart:lines[startIdx].innerEnd]
		dTxt := p.src[lines[startIdx+1].innerStart:lines[startIdx+1].innerEnd]
		if bytes.IndexByte(hTxt, '|') >= 0 && bytes.IndexByte(dTxt, '-') >= 0 {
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
		if isMDBlankBytes(txt) {
			break
		}
		if i > startIdx {
			if p.hasSetext {
				ind, st := countMDIndentCols(txt)
				if ind < 4 && st < len(txt) && (txt[st] == '=' || txt[st] == '-') {
					if delim, uLen, ok := matchSetextUnderline(txt[st:]); ok {
						level := int64(1)
						if delim == '-' {
							level = 2
						}
						bEnd := ln.origEnd
						id := p.allocID()
						d := &mdDraftNode{
							id:         id,
							kind:       profile.Heading,
							attrs:      p.schema.Canonical(profile.Heading, doc.MakeAttrs(doc.Field{Num: profile.FieldLevel, Value: doc.Int(level)})),
							inlineLns:  pLines,
							singleLine: true,
						}
						p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingSetext, Delim: delim, FenceLen: uLen})
						return d, i + 1, bEnd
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
		pLines = append(pLines, mdSpan{start: ln.innerStart + uint32(lo), end: ln.innerEnd})
		i++
	}

	bEnd := lines[i-1].origEnd

	// Standalone image paragraph -> profile.Figure.
	if len(pLines) == 1 {
		sp := pLines[0]
		line := p.src[sp.start:sp.end]
		if len(line) >= 5 && line[0] == '!' && line[1] == '[' {
			if altSp, urlStr, _, angleDest, ok := matchMDStandaloneImage(sp.start, line); ok {
				var flags uint8
				if angleDest {
					flags |= mdFlagAngleDest
				}
				id := p.allocID()
				var capLns []mdSpan
				if altSp.end > altSp.start {
					capLns = []mdSpan{altSp}
				}
				d := &mdDraftNode{
					id:         id,
					kind:       profile.Figure,
					attrs:      p.schema.Canonical(profile.Figure, doc.MakeAttrs(doc.Field{Num: profile.FieldMedia, Value: doc.Text(urlStr)})),
					inlineLns:  capLns,
					singleLine: true,
				}
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
				return d, i, bEnd
			}
		}
	}

	id := p.allocID()
	d := &mdDraftNode{
		id:        id,
		kind:      profile.Paragraph,
		attrs:     p.schema.Canonical(profile.Paragraph, doc.Attrs{}),
		inlineLns: pLines,
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return d, i, bEnd
}

func matchMDStandaloneImage(baseOff uint32, line []byte) (alt mdSpan, url, title string, angleDest, ok bool) {
	hi := len(line)
	for hi > 0 && (line[hi-1] == ' ' || line[hi-1] == '\t') {
		hi--
	}
	line = line[:hi]
	if len(line) < 5 || line[0] != '!' || line[1] != '[' {
		return mdSpan{}, "", "", false, false
	}
	depth := 1
	i := 2
	for i < len(line) && depth > 0 {
		if line[i] == '\\' && i+1 < len(line) {
			i += 2
			continue
		}
		if line[i] == '[' {
			depth++
		} else if line[i] == ']' {
			depth--
		}
		i++
	}
	if depth != 0 || i >= len(line) || line[i] != '(' {
		return mdSpan{}, "", "", false, false
	}
	altEnd := i - 1
	uStr, tStr, endPos, angle, matched := parseMDLinkDestAndTitle(line, i+1)
	if !matched || endPos != len(line) {
		return mdSpan{}, "", "", false, false
	}
	return mdSpan{start: baseOff + 2, end: baseOff + uint32(altEnd)}, uStr, tStr, angle, true
}

func (p *mdParser) tryParseGFMTable(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	hLn := lines[startIdx]
	dLn := lines[startIdx+1]
	dTxt := trimMDSpaces(p.src[dLn.innerStart:dLn.innerEnd])

	cols, hasOuterPipes, ok := parseGFMAlignRow(dTxt)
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
		if isMDBlankBytes(txt) || isMDBlockInterrupt(txt, p.hasHTML) {
			break
		}
		if bytes.IndexByte(txt, '|') < 0 {
			break
		}
		rows = append(rows, splitGFMTableRow(p.src, lines[i].innerStart, lines[i].innerEnd))
		i++
	}

	bStart := hLn.origStart
	bEnd := lines[i-1].origEnd
	var flags uint8
	if hasOuterPipes {
		flags |= mdFlagOuterPipes
	}
	id := p.allocID()
	d := &mdDraftNode{
		id:        id,
		kind:      profile.Table,
		tableCols: cols,
		tableRows: rows,
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
	return d, i, bEnd, true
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
	start := 0
	for i := 0; i <= len(row); i++ {
		if i == len(row) || row[i] == '|' {
			cell := trimMDSpaces(row[start:i])
			start = i + 1
			if len(cell) == 0 {
				return nil, false, false
			}
			leftColon := cell[0] == ':'
			rightColon := cell[len(cell)-1] == ':'
			lo, hi := 0, len(cell)
			if leftColon {
				lo++
			}
			if rightColon && hi > lo {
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
			switch {
			case leftColon && rightColon:
				a = profile.AlignCenter
			case rightColon:
				a = profile.AlignEnd
			}
			cols = append(cols, a)
		}
	}
	return cols, hasOuter, true
}

func splitGFMTableRow(src []byte, baseStart, baseEnd uint32) []mdSpan {
	s := src[baseStart:baseEnd]
	lo, hi := trimMDSpacesOffsets(s)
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
	sub := s[lo:hi]
	subBase := baseStart + uint32(lo)
	var cells []mdSpan
	start := 0
	for i := 0; i < len(sub); {
		off := swarNextMDTableTrigger(sub[i:])
		i += off
		if i >= len(sub) {
			break
		}
		switch sub[i] {
		case '\\':
			if i+1 < len(sub) {
				i += 2
			} else {
				i++
			}
		case '`':
			run := countRunBytes(sub, i, '`')
			if end := findClosingBackticksBytes(sub, i+run, run); end >= 0 {
				i = end + run
			} else {
				i += run
			}
		case '$':
			run := countRunBytes(sub, i, '$')
			if run > 1 {
				i += run
				continue
			}
			if end, _, ok := findClosingDollarBytes(sub, i); ok {
				i = end + 1
			} else {
				i++
			}
		case '|':
			cLo, cHi := trimMDSpacesOffsets(sub[start:i])
			cells = append(cells, mdSpan{start: subBase + uint32(start+cLo), end: subBase + uint32(start+cHi)})
			i++
			start = i
		}
	}
	cLo, cHi := trimMDSpacesOffsets(sub[start:])
	cells = append(cells, mdSpan{start: subBase + uint32(start+cLo), end: subBase + uint32(start+cHi)})
	return cells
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
	kind      mdTokKind
	text      string
	node      *doc.Node
	linkURL   string
	linkTitle string
	linkStyle profile.LinkRefStyle
	linkRef   string
	linkKids  []doc.Item
	delim     byte
	origLen   uint16
	count     uint16
	canOpen   bool
	canClose  bool
	active    bool
}

func (p *mdParser) parseMDInlineLines(lines []mdSpan, singleLine bool) []doc.Item {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) == 1 {
		b := p.src[lines[0].start:lines[0].end]
		hi := len(b)
		for hi > 0 && (b[hi-1] == ' ' || b[hi-1] == '\t') {
			hi--
		}
		if hi == 0 {
			return nil
		}
		return p.parseMDInlineBytes(b[:hi], true, singleLine)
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
			hi := len(b)
			for hi > 0 && (b[hi-1] == ' ' || b[hi-1] == '\t') {
				hi--
			}
			b = b[:hi]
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
	// Fast SWAR plain-prose path.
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
	noCloseBracket := false
	noCloseParen := false
	noCloseAngle := false
	noCloseDollar := false

	var toks []mdInlineTok
	hasDelim := false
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
		c := s[i]
		switch c {
		case '\n':
			// Trim trailing spaces before break.
			if lit.Len() > 0 {
				cur := lit.String()
				trimmed := strings.TrimRight(cur, " ")
				if len(trimmed) != len(cur) {
					lit.Reset()
					lit.WriteString(trimmed)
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
				continue
			}
			if i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				lit.WriteByte(s[i+1])
				i += 2
				continue
			}
			lit.WriteByte('\\')
			i++

		case '`':
			run := countRunBytes(s, i, '`')
			if failBT != nil && failBT[run] {
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			end := findClosingBackticksBytes(s, i+run, run)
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
			rawCode := sanitizeMDLiteral(s[i+run : end])
			if strings.ContainsRune(rawCode, '\n') {
				rawCode = strings.ReplaceAll(rawCode, "\n", " ")
			}
			if len(rawCode) >= 2 && rawCode[0] == ' ' && rawCode[len(rawCode)-1] == ' ' && hasNonSpace(rawCode) {
				rawCode = rawCode[1 : len(rawCode)-1]
			}
			if rawCode != "" {
				toks = append(toks, mdInlineTok{kind: mdTokCode, text: rawCode})
			}
			i = end + run

		case '$':
			if noCloseDollar {
				lit.WriteByte('$')
				i++
				continue
			}
			run := countRunBytes(s, i, '$')
			if run > 1 {
				lit.Write(s[i : i+run])
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollarBytes(s, i)
			if !ok {
				if scannedEOL {
					noCloseDollar = true
				}
				lit.WriteByte('$')
				i++
				continue
			}
			flushLit()
			srcTxt := strings.ReplaceAll(sanitizeMDLiteral(s[i+1:end]), "\n", " ")
			id := p.allocID()
			var slot doc.Slot
			if srcTxt != "" {
				slot = doc.InlineSlot(doc.TextItem(srcTxt, p.marks.Empty()))
			} else {
				slot = doc.InlineSlot()
			}
			fn := doc.NewNodeWithID(id, profile.Formula, p.schema.Canonical(profile.Formula, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(profile.DialectTeX))})), "", slot)
			toks = append(toks, mdInlineTok{kind: mdTokNode, node: fn})
			i = end + 1

		case '*', '_', '~':
			run := countRunBytes(s, i, c)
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
			toks = append(toks, mdInlineTok{
				kind:     mdTokDelim,
				text:     string(s[i : i+run]),
				delim:    c,
				origLen:  rl,
				count:    rl,
				canOpen:  canOpen,
				canClose: canClose,
				active:   true,
			})
			i += run

		case '!':
			if i+1 < n && s[i+1] == '[' && !noCloseBracket {
				if _, _, _, _, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, i+1, true, noCloseParen); ok {
					if p.hasHTML {
						flushLit()
						rawImg := strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						id := p.allocID()
						oi := doc.NewNodeWithID(id, profile.OpaqueInline, p.schema.Canonical(profile.OpaqueInline, doc.MakeAttrs(
							doc.Field{Num: profile.FieldFlavor, Value: doc.Text("image")},
							doc.Field{Num: profile.FieldRaw, Value: doc.Text(rawImg)},
						)), "", doc.InlineSlot(doc.TextItem(rawImg, p.marks.Empty())))
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: oi})
						i = end
						continue
					}
				} else {
					if hitBrk {
						noCloseBracket = true
					}
					if hitPar {
						noCloseParen = true
					}
				}
			}
			lit.WriteByte('!')
			i++

		case '[':
			// Footnote ref [^label]
			if p.hasHTML && i+2 < n && s[i+1] == '^' && !noCloseBracket {
				if fnEnd := findFootnoteRefClose(s, i+2); fnEnd > 0 {
					flushLit()
					lbl := strings.ReplaceAll(sanitizeMDLiteral(s[i+2:fnEnd]), "\n", " ")
					rawFn := "[^" + lbl + "]"
					id := p.allocID()
					oi := doc.NewNodeWithID(id, profile.OpaqueInline, p.schema.Canonical(profile.OpaqueInline, doc.MakeAttrs(
						doc.Field{Num: profile.FieldFlavor, Value: doc.Text("footnote")},
						doc.Field{Num: profile.FieldRaw, Value: doc.Text(rawFn)},
					)), "", doc.InlineSlot(doc.TextItem(lbl, p.marks.Empty())))
					toks = append(toks, mdInlineTok{kind: mdTokNode, node: oi})
					i = fnEnd + 1
					continue
				}
			}
			if allowLinks && !noCloseBracket && p.codec.caps.Has(vocab.CapGFM) {
				if labelBytes, urlStr, titleStr, refStyle, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, i, false, noCloseParen); ok {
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
						if refStyle == profile.LinkRefFull || refStyle == profile.LinkRefCollapsed || refStyle == profile.LinkRefShortcut {
							refLabel = p.lastRefLabel
						}
						toks = append(toks, mdInlineTok{
							kind:      mdTokLink,
							linkURL:   urlStr,
							linkTitle: titleStr,
							linkStyle: refStyle,
							linkRef:   refLabel,
							linkKids:  kids,
						})
						i = end
						continue
					}
				} else {
					if hitBrk {
						noCloseBracket = true
					}
					if hitPar {
						noCloseParen = true
					}
				}
			}
			lit.WriteByte('[')
			i++

		case '<':
			if !noCloseAngle {
				if urlStr, end, hitEOL, ok := matchMDAutolink(s, i); ok && allowLinks && p.codec.caps.Has(vocab.CapGFM) {
					flushLit()
					toks = append(toks, mdInlineTok{
						kind:      mdTokLink,
						linkURL:   urlStr,
						linkStyle: profile.LinkAutolink,
						linkKids:  []doc.Item{doc.TextItem(urlStr, p.marks.Empty())},
					})
					i = end
					continue
				} else if hitEOL {
					noCloseAngle = true
				}
				if !noCloseAngle && p.hasHTML {
					if end, hitEOL, ok := matchInlineHTMLTag(s, i); ok {
						flushLit()
						rawTag := strings.ReplaceAll(sanitizeMDLiteral(s[i:end]), "\n", " ")
						id := p.allocID()
						oi := doc.NewNodeWithID(id, profile.OpaqueInline, p.schema.Canonical(profile.OpaqueInline, doc.MakeAttrs(
							doc.Field{Num: profile.FieldFlavor, Value: doc.Text("html")},
							doc.Field{Num: profile.FieldRaw, Value: doc.Text(rawTag)},
						)), "", doc.InlineSlot(doc.TextItem(rawTag, p.marks.Empty())))
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: oi})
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

// lastRefLabel is set by matchMDLinkOrImage to avoid inflating return arity.
// (mdParser is single-goroutine per Parse call.)
func (p *mdParser) matchMDLinkOrImage(s []byte, bracketIdx int, isImage, noParen bool) (label []byte, url, title string, style profile.LinkRefStyle, end int, hitBracketEOL, hitParenEOL, ok bool) {
	n := len(s)
	depth := 1
	i := bracketIdx + 1
	for i < n && depth > 0 {
		switch s[i] {
		case '\\':
			if i+1 < n {
				i += 2
			} else {
				i++
			}
		case '`':
			run := countRunBytes(s, i, '`')
			if ce := findClosingBackticksBytes(s, i+run, run); ce >= 0 {
				i = ce + run
			} else {
				i += run
			}
		case '[':
			depth++
			i++
		case ']':
			depth--
			i++
		default:
			i++
		}
	}
	if depth != 0 {
		return nil, "", "", 0, 0, true, false, false
	}
	closeIdx := i - 1
	label = s[bracketIdx+1 : closeIdx]

	// 1. Inline [label](url "title")
	if !noParen && i < n && s[i] == '(' {
		uStr, tStr, endPos, _, matched := parseMDLinkDestAndTitle(s, i+1)
		if matched {
			return label, uStr, tStr, profile.LinkInline, endPos, false, false, true
		}
		if bytes.IndexByte(s[i+1:], ')') < 0 {
			hitParenEOL = true
		}
	}

	// 2. Reference links ([text][ref], [ref][], [ref]).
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
					rawRef := s[i+1 : rEnd]
					if entry, found := p.refs[normalizeRefLabel(rawRef)]; found {
						p.lastRefLabel = sanitizeMDLiteral(rawRef)
						return label, entry.url, entry.title, profile.LinkRefFull, rEnd + 1, false, hitParenEOL, true
					}
				}
			}
		}
		if i >= n || s[i] != '[' {
			if entry, found := p.refs[normalizeRefLabel(label)]; found {
				p.lastRefLabel = sanitizeMDLiteral(label)
				return label, entry.url, entry.title, profile.LinkRefShortcut, i, false, hitParenEOL, true
			}
		}
	}
	return nil, "", "", 0, 0, false, hitParenEOL, false
}

// Add lastRefLabel field cleanly on mdParser (placed below via separate struct field? Wait — let's put it directly on mdParser!).
func (p *mdParser) resolveMDMarks(toks []mdInlineTok, hasDelim bool) []doc.Item {
	nt := len(toks)
	if nt == 0 {
		return nil
	}
	if !hasDelim {
		return p.emitMDTokensPlain(toks)
	}

	var delimIdx []int
	for i := range toks {
		if toks[i].kind == mdTokDelim {
			delimIdx = append(delimIdx, i)
		}
	}
	type mSpan struct {
		from, to int
		mask     uint8
		delim    byte
	}
	var spans []mSpan
	var openersBottom [3][3][2]int
	for a := range 3 {
		for b := range 3 {
			openersBottom[a][b][0] = -1
			openersBottom[a][b][1] = -1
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
		co := 0
		if closer.canOpen {
			co = 1
		}
		lenMod := int(closer.origLen % 3)

		for closer.count > 0 {
			bottom := openersBottom[dType][lenMod][co]
			found := -1
			for oi := ci - 1; oi > bottom; oi-- {
				opener := &toks[delimIdx[oi]]
				if !opener.active || !opener.canOpen || opener.count == 0 || opener.delim != closer.delim {
					continue
				}
				if dType == 2 {
					if opener.origLen != closer.origLen {
						continue
					}
				} else {
					if (opener.canClose || closer.canOpen) && closer.origLen%3 != 0 && (opener.origLen+closer.origLen)%3 == 0 {
						continue
					}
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
			var use uint16
			var mk uint8
			if dType == 2 {
				use = opener.count
				mk = inMaskStrike
			} else if opener.count >= 2 && closer.count >= 2 {
				use = 2
				mk = inMaskStrong
			} else {
				use = 1
				mk = inMaskEm
			}
			opener.count -= use
			closer.count -= use
			spans = append(spans, mSpan{from: oTokIdx + 1, to: cTokIdx, mask: mk, delim: closer.delim})
			for mid := found + 1; mid < ci; mid++ {
				toks[delimIdx[mid]].active = false
			}
			if opener.count == 0 {
				opener.active = false
			}
		}
	}

	if len(spans) == 0 {
		return p.emitMDTokensPlain(toks)
	}

	var delta [3][]int
	for k := range 3 {
		delta[k] = make([]int, nt+1)
	}
	emDelim := make([]byte, nt+1)
	strongDelim := make([]byte, nt+1)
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

	var c0, c1, c2 int
	var curEmD, curStrongD byte
	out := make([]doc.Item, 0, nt)
	for i := range toks {
		c0 += delta[0][i]
		c1 += delta[1][i]
		c2 += delta[2][i]
		if emDelim[i] != 0 {
			curEmD = emDelim[i]
		}
		if strongDelim[i] != 0 {
			curStrongD = strongDelim[i]
		}
		ms := p.mdProseMarkSet(c0 > 0, curEmD, c1 > 0, curStrongD, c2 > 0)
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
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				kms := kid.Marks
				if kms == nil {
					kms = p.marks.Empty()
				}
				if !kms.Has(profile.CodeMark) {
					for _, m := range ms.Marks() {
						kms = kms.With(m)
					}
				}
				kms = kms.With(linkMark)
				out = append(out, doc.TextItem(kid.Text, kms))
			}
		}
	}
	return coalesceDocItems(out)
}

func (p *mdParser) emitMDTokensPlain(toks []mdInlineTok) []doc.Item {
	out := make([]doc.Item, 0, len(toks))
	empty := p.marks.Empty()
	for i := range toks {
		tk := &toks[i]
		switch tk.kind {
		case mdTokDelim:
			if tk.count > 0 {
				out = append(out, doc.TextItem(tk.text[:tk.count], empty))
			}
		case mdTokText:
			out = append(out, doc.TextItem(tk.text, empty))
		case mdTokCode:
			out = append(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case mdTokNode:
			out = append(out, doc.NodeItem(tk.node))
		case mdTokLink:
			linkMark := doc.Mark{Kind: profile.Link, Attrs: makeLinkAttrs(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)}
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				kms := kid.Marks
				if kms == nil {
					kms = empty
				}
				kms = kms.With(linkMark)
				out = append(out, doc.TextItem(kid.Text, kms))
			}
		}
	}
	return coalesceDocItems(out)
}

func (p *mdParser) mdProseMarkSet(hasEm bool, emD byte, hasStrong bool, strongD byte, hasStrike bool) *doc.MarkSet {
	if !hasEm && !hasStrong && !hasStrike {
		return p.marks.Empty()
	}
	var ms []doc.Mark
	if hasEm {
		var a doc.Attrs
		if p.hasDelim && emD == '_' {
			a = doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})
		}
		ms = append(ms, doc.Mark{Kind: profile.Emphasis, Attrs: a})
	}
	if hasStrong {
		var a doc.Attrs
		if p.hasDelim && strongD == '_' {
			a = doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')})
		}
		ms = append(ms, doc.Mark{Kind: profile.Strong, Attrs: a})
	}
	if hasStrike {
		ms = append(ms, doc.Mark{Kind: profile.Strike})
	}
	return p.marks.Intern(ms)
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
	s := out.String()
	return strings.TrimRight(s, " ")
}

func computeMDFlanking(s []byte, i, run int, delim byte) (canOpen, canClose bool) {
	before := rune(' ')
	if i > 0 {
		if s[i-1] < 0x80 {
			before = rune(s[i-1])
		} else {
			before, _ = utf8.DecodeLastRune(s[:i])
		}
	}
	after := rune(' ')
	if i+run < len(s) {
		if s[i+run] < 0x80 {
			after = rune(s[i+run])
		} else {
			after, _ = utf8.DecodeRune(s[i+run:])
		}
	}
	bSpace := isMDSpaceRune(before)
	aSpace := isMDSpaceRune(after)
	bPunct := isMDPunctRune(before)
	aPunct := isMDPunctRune(after)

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
	n := len(s)
	i := start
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
		uStart := i + 1
		j := uStart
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
		url = unescapeMDPunct(s[uStart:j])
		i = j + 1
	} else {
		uStart := i
		pDepth := 0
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
		ws++
		i++
	}
	if i < n && s[i] == ')' {
		return url, "", i + 1, angleDest, true
	}
	if ws == 0 || i >= n {
		return "", "", 0, false, false
	}
	var closeCh byte
	switch s[i] {
	case '"':
		closeCh = '"'
	case '\'':
		closeCh = '\''
	case '(':
		closeCh = ')'
	default:
		return "", "", 0, false, false
	}
	tStart := i + 1
	j := tStart
	for j < n && s[j] != closeCh {
		if s[j] == '\\' && j+1 < n {
			j += 2
			continue
		}
		j++
	}
	if j >= n {
		return "", "", 0, false, false
	}
	title = unescapeMDPunct(s[tStart:j])
	i = j + 1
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
	if mdCharTable[inner[0]]&mdChAlpha != 0 {
		colon := bytes.IndexByte(inner, ':')
		if colon >= 2 && colon <= 32 {
			valid := true
			for k := 1; k < colon; k++ {
				c := inner[k]
				if mdCharTable[c]&mdChAlnum == 0 && c != '+' && c != '.' && c != '-' {
					valid = false
					break
				}
			}
			if valid {
				for k := colon + 1; k < len(inner); k++ {
					if inner[k] <= 0x20 || inner[k] == '<' {
						valid = false
						break
					}
				}
				if valid {
					return sanitizeMDLiteral(inner), start + 2 + gt, false, true
				}
			}
		}
	}
	if at := bytes.IndexByte(inner, '@'); at > 0 && at < len(inner)-1 {
		valid := true
		for _, c := range inner {
			if c <= 0x20 || c == '<' {
				valid = false
				break
			}
		}
		if valid && bytes.IndexByte(inner[at+1:], '.') > 0 {
			return sanitizeMDLiteral(inner), start + 2 + gt, false, true
		}
	}
	return "", 0, false, false
}

func matchInlineHTMLTag(s []byte, start int) (end int, hitEOL, ok bool) {
	n := len(s)
	if start+2 >= n {
		return 0, false, false
	}
	if start+4 <= n && s[start+1] == '!' && s[start+2] == '-' && s[start+3] == '-' {
		idx := bytes.Index(s[start+4:], []byte("-->"))
		if idx < 0 {
			return 0, true, false
		}
		return start + 4 + idx + 3, false, true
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
	inQuote := byte(0)
	for j < n {
		c := s[j]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			j++
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			j++
			continue
		}
		if c == '<' {
			return 0, false, false
		}
		if c == '>' {
			return j + 1, false, true
		}
		j++
	}
	return 0, true, false
}

var (
	entityAmp  = []byte("&")
	entityLt   = []byte("<")
	entityGt   = []byte(">")
	entityQuot = []byte("\"")
	entityApos = []byte("'")
	entityNbsp = []byte("\u00a0")
)

func decodeHTMLEntity(s []byte, start int) ([]byte, int, bool) {
	semi := -1
	lim := min(start+16, len(s))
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
		var val uint64
		var err error
		if len(inner) >= 2 && (inner[1] == 'x' || inner[1] == 'X') {
			val, err = strconv.ParseUint(string(inner[2:]), 16, 32)
		} else {
			val, err = strconv.ParseUint(string(inner[1:]), 10, 32)
		}
		if err != nil {
			return nil, 0, false
		}
		r := rune(val)
		if r == 0 || !utf8.ValidRune(r) {
			r = utf8.RuneError
		}
		var buf [4]byte
		sz := utf8.EncodeRune(buf[:], r)
		return buf[:sz], semi + 1, true
	}
	switch string(inner) {
	case "amp":
		return entityAmp, semi + 1, true
	case "lt":
		return entityLt, semi + 1, true
	case "gt":
		return entityGt, semi + 1, true
	case "quot":
		return entityQuot, semi + 1, true
	case "apos":
		return entityApos, semi + 1, true
	case "nbsp":
		return entityNbsp, semi + 1, true
	}
	return nil, 0, false
}

func countMDIndentCols(b []byte) (cols, byteOff int) {
	for byteOff < len(b) {
		if b[byteOff] == ' ' {
			cols++
			byteOff++
		} else if b[byteOff] == '\t' {
			cols += 4 - (cols % 4)
			byteOff++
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
			cols++
			i++
		} else if b[i] == '\t' {
			cols += 4 - (cols % 4)
			i++
		} else {
			break
		}
	}
	return i
}

func isMDBlankBytes(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] != ' ' && b[i] != '\t' {
			return false
		}
	}
	return true
}

func trimMDSpacesOffsets(b []byte) (int, int) {
	lo, hi := 0, len(b)
	for lo < hi && (b[lo] == ' ' || b[lo] == '\t') {
		lo++
	}
	for hi > lo && (b[hi-1] == ' ' || b[hi-1] == '\t') {
		hi--
	}
	return lo, hi
}

func trimMDSpaces(b []byte) []byte {
	lo, hi := trimMDSpacesOffsets(b)
	return b[lo:hi]
}

func trimRightMDSpaces(b []byte) []byte {
	hi := len(b)
	for hi > 0 && (b[hi-1] == ' ' || b[hi-1] == '\t') {
		hi--
	}
	return b[:hi]
}

func matchATXHeading(rest []byte) (level, contentOff, contentLen int, hasClosing, ok bool) {
	for level < len(rest) && level < 7 && rest[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, 0, 0, false, false
	}
	if level < len(rest) && rest[level] != ' ' && rest[level] != '\t' {
		return 0, 0, 0, false, false
	}
	lo := level
	for lo < len(rest) && (rest[lo] == ' ' || rest[lo] == '\t') {
		lo++
	}
	hi := len(rest)
	for hi > lo && (rest[hi-1] == ' ' || rest[hi-1] == '\t') {
		hi--
	}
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
	n := 0
	for n < len(rest) && rest[n] == delim {
		n++
	}
	if n == 0 || !isMDBlankBytes(rest[n:]) {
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
	for i := 0; i < len(rest); i++ {
		if rest[i] == ch {
			cnt++
		} else if rest[i] != ' ' && rest[i] != '\t' {
			return 0, false
		}
	}
	if cnt < 3 {
		return 0, false
	}
	return ch, true
}

func matchMDListMarker(rest []byte) (style profile.ListStyle, startNum int, delim byte, markerLen int, ok bool) {
	if len(rest) == 0 {
		return 0, 0, 0, 0, false
	}
	c0 := rest[0]
	if c0 == '-' || c0 == '*' || c0 == '+' {
		if len(rest) == 1 {
			return profile.Bullet, 1, c0, 1, true
		}
		if rest[1] == ' ' || rest[1] == '\t' {
			return profile.Bullet, 1, c0, 2, true
		}
		return 0, 0, 0, 0, false
	}
	if c0 >= '0' && c0 <= '9' {
		j := 0
		val := 0
		for j < len(rest) && j < 9 && rest[j] >= '0' && rest[j] <= '9' {
			val = val*10 + int(rest[j]-'0')
			j++
		}
		if j == 0 || j >= len(rest) || (rest[j] != '.' && rest[j] != ')') {
			return 0, 0, 0, 0, false
		}
		d := rest[j]
		if j+1 == len(rest) {
			return profile.Ordered, val, d, j + 1, true
		}
		if rest[j+1] == ' ' || rest[j+1] == '\t' {
			return profile.Ordered, val, d, j + 2, true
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
	isClose := rest[1] == '/'
	nameStart := 1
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
	tagLen := j - nameStart
	if tagLen <= 12 {
		var lower [12]byte
		for k := range tagLen {
			c := rest[nameStart+k]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			lower[k] = c
		}
		tag := string(lower[:tagLen])
		if !isClose && (tag == "pre" || tag == "script" || tag == "style" || tag == "textarea") {
			if j == len(rest) || rest[j] == ' ' || rest[j] == '\t' || rest[j] == '>' {
				return 1
			}
		}
		if isHTMLType6Tag(tag) {
			if j == len(rest) || rest[j] == ' ' || rest[j] == '\t' || rest[j] == '>' || (j+1 < len(rest) && rest[j] == '/' && rest[j+1] == '>') {
				return 6
			}
		}
	}
	// Type 7: complete open or close tag on a line by itself (unbounded custom tag length).
	if allowType7 {
		if end, _, ok := matchInlineHTMLTag(rest, 0); ok && isMDBlankBytes(rest[end:]) {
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
	if len(haystack) < nl {
		return false
	}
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

func countRunBytes(b []byte, i int, ch byte) int {
	j := i
	for j < len(b) && b[j] == ch {
		j++
	}
	return j - i
}

func findClosingBackticksBytes(b []byte, from, run int) int {
	for i := from; i < len(b); {
		idx := bytes.IndexByte(b[i:], '`')
		if idx < 0 {
			return -1
		}
		i += idx
		r := countRunBytes(b, i, '`')
		if r == run {
			return i
		}
		i += r
	}
	return -1
}

func findClosingDollarBytes(b []byte, openIdx int) (end int, scannedEOL, ok bool) {
	n := len(b)
	if openIdx+1 >= n || b[openIdx+1] == '$' || mdCharTable[b[openIdx+1]]&mdChSpace != 0 {
		return -1, false, false
	}
	for i := openIdx + 1; i < n; i++ {
		if b[i] == '\\' {
			i++
			continue
		}
		if b[i] == '$' {
			if i+1 < n && b[i+1] == '$' {
				for i+1 < n && b[i+1] == '$' {
					i++
				}
				continue
			}
			if i == openIdx+1 || mdCharTable[b[i-1]]&mdChSpace != 0 {
				continue
			}
			if i+1 < n && b[i+1] >= '0' && b[i+1] <= '9' {
				continue
			}
			return i, false, true
		}
	}
	return -1, true, false
}
