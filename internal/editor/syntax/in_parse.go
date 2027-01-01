package syntax

import (
	"bytes"
	"crypto/sha256"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

const maxInNestingDepth = 32

const (
	chInInlineTrig uint8 = 1 << iota
	chInTableTrig
	chInEscape
	chInKind
	chInKey
	chInAlnum
)

var inCharTable [256]uint8

func init() {
	for _, c := range []byte{'\\', '`', '$', '*', '+', '[', '/', '#'} {
		inCharTable[c] |= chInInlineTrig
	}
	for _, c := range []byte{'\\', '`', '$', '/', '[', '|'} {
		inCharTable[c] |= chInTableTrig
	}
	for _, c := range []byte{'\\', '*', '+', '`', '$', '[', ']', '(', ')', '/', '^', '#', '=', '-', '|'} {
		inCharTable[c] |= chInEscape
	}
	for c := byte('a'); c <= 'z'; c++ {
		inCharTable[c] |= chInKind | chInKey | chInAlnum
	}
	for c := byte('A'); c <= 'Z'; c++ {
		inCharTable[c] |= chInAlnum
	}
	for c := byte('0'); c <= '9'; c++ {
		inCharTable[c] |= chInKind | chInKey | chInAlnum
	}
	inCharTable['_'] |= chInKind | chInKey
	inCharTable['-'] |= chInKind | chInKey
	inCharTable['.'] |= chInKey
}

// --- O(|meta|) Byte-0 Meta Scanner (§3.1) -------------------------------

// MetaScanner is a reusable zero-allocation scanner for ParseMetaOnly.
type MetaScanner struct {
	hdr MetaHeader
}

// ParseMetaOnly scans ONLY the byte-0 /meta block without reading or
// allocating for the document body. Returns (nil, false) when absent.
func ParseMetaOnly(src []byte) (*MetaHeader, bool) {
	var s MetaScanner
	return s.Scan(src)
}

// Scan parses ONLY the byte-0 /meta block into s's reusable MetaHeader.
func (s *MetaScanner) Scan(src []byte) (*MetaHeader, bool) {
	s.hdr.ID = ""
	s.hdr.Title = ""
	s.hdr.Created = ""
	s.hdr.Updated = ""
	s.hdr.Tags = s.hdr.Tags[:0]
	s.hdr.Extra = s.hdr.Extra[:0]
	s.hdr.RawLines = s.hdr.RawLines[:0]
	s.hdr.EndByte = 0

	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		src = src[3:]
	}
	if len(src) == 0 {
		return nil, false
	}
	// Fast reject when byte 0 is clean ASCII other than '/'.
	c0 := src[0]
	if c0 != '/' && c0 != 0x7F && (c0 >= 0x20 || c0 == '\n' || c0 == '\t') {
		return nil, false
	}

	// Zero-copy fast path for clean LF /meta headers.
	if c0 == '/' {
		nl := findNewline(src)
		line0 := src[:nl]
		if isLineCleanValidUTF8(line0) {
			n, kind, args, ok := matchSlashOpenBytes(line0)
			if !ok || len(args) != 0 || string(kind) != "meta" {
				return nil, false
			}
			effLen := len(src)
			if src[effLen-1] == '\n' {
				effLen--
			}
			pos := nl + 1
			if nl == len(src) || pos > effLen {
				s.hdr.EndByte = effLen
				return &s.hdr, true
			}
			dirty := false
			for pos <= effLen {
				lnl := findNewline(src[pos:effLen])
				lEnd := pos + lnl
				line := src[pos:lEnd]
				if !isLineCleanValidUTF8(line) {
					dirty = true
					break
				}
				if len(line) > 0 && line[0] == '/' && bareSlashLenBytes(line) == n {
					s.hdr.EndByte = lEnd
					return &s.hdr, true
				}
				applyMetaLine(&s.hdr, string(line))
				if lEnd < effLen {
					pos = lEnd + 1
				} else {
					pos = effLen + 1
				}
			}
			if !dirty {
				s.hdr.EndByte = effLen
				return &s.hdr, true
			}
			// Reset and fall through to sanitized path.
			s.hdr.ID, s.hdr.Title, s.hdr.Created, s.hdr.Updated = "", "", "", ""
			s.hdr.Tags = s.hdr.Tags[:0]
			s.hdr.Extra = s.hdr.Extra[:0]
			s.hdr.RawLines = s.hdr.RawLines[:0]
		}
	}

	clean, _, _, _ := sanitizeInBytes(src)
	if len(clean) == 0 {
		return nil, false
	}
	lines := splitInLines(string(clean))
	if len(lines) == 0 {
		return nil, false
	}
	n, kind, args, ok := matchSlashOpen(lines[0].text)
	if !ok || kind != "meta" || args != "" {
		return nil, false
	}
	i := 1
	for i < len(lines) && !isSlashClose(lines[i].text, n) {
		applyMetaLine(&s.hdr, lines[i].text)
		i++
	}
	if i < len(lines) {
		s.hdr.EndByte = lines[i].end
	} else {
		s.hdr.EndByte = lines[len(lines)-1].end
	}
	return &s.hdr, true
}

func applyMetaLine(m *MetaHeader, txt string) {
	if isBlankLine(txt) {
		return
	}
	if k, v, ok := matchHeaderKV(txt); ok {
		switch k {
		case "id":
			m.ID = v
		case "title":
			m.Title = v
		case "created":
			m.Created = v
		case "updated":
			m.Updated = v
		case "tags":
			for _, part := range strings.Split(v, ",") {
				if t := trimASCIISpace(part); t != "" {
					m.Tags = append(m.Tags, t)
				}
			}
		default:
			m.Extra = append(m.Extra, KV{Key: k, Value: v})
		}
		return
	}
	m.RawLines = append(m.RawLines, txt)
}

// --- O(n) Top-Level Block-Only Scanner (§1, §4.6.1) ---------------------

// ParseBlocksOnly scans only byte-0 /meta and top-level block boundaries
// without parsing inline runs.
func ParseBlocksOnly(src []byte) *BlockIndex {
	clean, _, _, _ := sanitizeInBytes(src)
	if len(clean) == 0 {
		return &BlockIndex{}
	}
	lines := splitInLines(string(clean))
	idx := &BlockIndex{}
	i := 0
	if len(lines) > 0 {
		if n, kind, args, ok := matchSlashOpen(lines[0].text); ok && kind == "meta" && args == "" {
			var hdr MetaHeader
			j := 1
			for j < len(lines) && !isSlashClose(lines[j].text, n) {
				applyMetaLine(&hdr, lines[j].text)
				j++
			}
			if j < len(lines) {
				hdr.EndByte = lines[j].end
				j++
			} else {
				hdr.EndByte = lines[len(lines)-1].end
			}
			idx.Meta = &hdr
			i = j
		}
	}
	for i < len(lines) {
		ln := lines[i]
		if isBlankLine(ln.text) {
			i++
			continue
		}
		if n, kind, _, ok := matchSlashOpen(ln.text); ok {
			start := ln.start
			j := i + 1
			for j < len(lines) && !isSlashClose(lines[j].text, n) {
				j++
			}
			end := lines[len(lines)-1].end
			if j < len(lines) {
				end = lines[j].end
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{
				Kind:      slashBlockDocKind(kind),
				Tag:       kind,
				StartByte: start,
				EndByte:   end,
			})
			i = j
			continue
		}
		if strings.HasPrefix(ln.text, "/ ") {
			start := ln.start
			j := i + 1
			for j < len(lines) && strings.HasPrefix(lines[j].text, "/ ") {
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Quote, StartByte: start, EndByte: lines[j-1].end})
			i = j
			continue
		}
		if _, _, ok := matchHeading(ln.text); ok {
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Heading, StartByte: ln.start, EndByte: ln.end})
			i++
			continue
		}
		if ln.text == "---" {
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Divider, StartByte: ln.start, EndByte: ln.end})
			i++
			continue
		}
		if style, _, _, _, ok := matchListMarker(ln.text); ok {
			start := ln.start
			j := i + 1
			for j < len(lines) {
				if isBlankLine(lines[j].text) {
					if j+1 < len(lines) && (strings.HasPrefix(lines[j+1].text, "  ") || sameListStart(lines[j+1].text, style)) {
						j++
						continue
					}
					break
				}
				if strings.HasPrefix(lines[j].text, "  ") {
					j++
					continue
				}
				if st, _, _, explicit, ok := matchListMarker(lines[j].text); ok && st == style && !explicit {
					j++
					continue
				}
				break
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.List, StartByte: start, EndByte: lines[j-1].end})
			i = j
			continue
		}
		start := ln.start
		j := i + 1
		for j < len(lines) && !isBlankLine(lines[j].text) && !isBlockStarter(lines[j].text) {
			j++
		}
		idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Paragraph, StartByte: start, EndByte: lines[j-1].end})
		i = j
	}
	return idx
}

func sameListStart(line string, style profile.ListStyle) bool {
	st, _, _, explicit, ok := matchListMarker(line)
	return ok && st == style && !explicit
}

func slashBlockDocKind(kind string) doc.Kind {
	switch kind {
	case "code":
		return profile.Code
	case "math":
		return profile.Math
	case "figure":
		return profile.Figure
	case "table":
		return profile.Table
	case "quote":
		return profile.Quote
	case "comment", "scratch":
		return profile.Comment
	case "divider":
		return profile.Divider
	default:
		return profile.OpaqueBlock
	}
}

// --- Full .in v1 Snapshot + Provenance Parser ---------------------------

type inLineRec struct {
	text  string
	start int // byte offset in clean text
	end   int // byte offset of line end (excluding '\n')
}

type inParser struct {
	codec   *IncCodec
	schema  *doc.Schema
	marks   *doc.Interner
	nextID  doc.ID
	sf      *doc.SourceFile
	bomOff  int
	canRaw  bool // true when clean offsets map 1:1 (plus bomOff) into sf.Bytes
	clean   string
	prov    map[doc.ID]doc.Provenance
	markLUT [8]*doc.MarkSet // fast cache for Em|Strong|Strike bitmask (0..7)
	codeMS  *doc.MarkSet
	hasAnch bool
	hasTyp  bool
}

func (p *inParser) allocID() doc.ID {
	p.nextID++
	return p.nextID
}

func (p *inParser) proseMarkSet(mask uint8) *doc.MarkSet {
	if mask == 0 {
		return p.marks.Empty()
	}
	if ms := p.markLUT[mask]; ms != nil {
		return ms
	}
	var ms []doc.Mark
	if mask&inMaskEm != 0 {
		ms = append(ms, doc.Mark{Kind: profile.Emphasis})
	}
	if mask&inMaskStrong != 0 {
		ms = append(ms, doc.Mark{Kind: profile.Strong})
	}
	if mask&inMaskStrike != 0 {
		ms = append(ms, doc.Mark{Kind: profile.Strike})
	}
	res := p.marks.Intern(ms)
	p.markLUT[mask] = res
	return res
}

func (p *inParser) codeMarkSet() *doc.MarkSet {
	if p.codeMS == nil {
		p.codeMS = p.marks.Intern([]doc.Mark{{Kind: profile.CodeMark}})
	}
	return p.codeMS
}

func (p *inParser) slice(start, end int) *doc.SourceSlice {
	if !p.canRaw || p.sf == nil || start < 0 || end < start || p.bomOff+end > len(p.sf.Bytes) {
		return nil
	}
	return &doc.SourceSlice{
		File:  p.sf,
		Start: uint32(p.bomOff + start),
		End:   uint32(p.bomOff + end),
	}
}

func (p *inParser) recordProv(id doc.ID, rawStart, rawEnd, leadStart, leadEnd int, origPrefix string, style doc.StyleToken) {
	if !p.canRaw {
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

func (p *inParser) makeAttrs(kind doc.Kind, fields ...doc.Field) doc.Attrs {
	return p.schema.Canonical(kind, doc.MakeAttrs(fields...))
}

func (c *IncCodec) parse(src []byte) (*doc.Snapshot, error) {
	clean, hasBOM, hasCRLF, modified := sanitizeInBytes(src)

	marks := doc.NewInterner()
	var sf *doc.SourceFile
	canRaw := !modified && len(src) > 0
	bomOff := 0
	if hasBOM {
		bomOff = 3
	}
	if canRaw {
		rawCopy := bytes.Clone(src)
		sf = &doc.SourceFile{
			Bytes:   rawCopy,
			Hash:    sha256.Sum256(rawCopy),
			HasCRLF: hasCRLF,
			HasBOM:  hasBOM,
		}
	}

	p := &inParser{
		codec:   c,
		schema:  c.schema,
		marks:   marks,
		sf:      sf,
		bomOff:  bomOff,
		canRaw:  canRaw,
		clean:   string(clean),
		hasAnch: c.caps.Has(vocab.CapBlockAnchors),
		hasTyp:  c.caps.Has(vocab.CapMathTypst),
	}
	if canRaw {
		p.prov = make(map[doc.ID]doc.Provenance, max(len(clean)/64, 8))
	}

	rootID := p.allocID()
	var topBlocks []*doc.Node

	if len(p.clean) > 0 {
		lines := splitInLines(p.clean)
		pos := 0
		prevEnd := 0

		// Byte-0 /meta block (§3.1).
		if len(lines) > 0 && c.caps.Has(vocab.CapMeta) {
			if n, kind, args, ok := matchSlashOpen(lines[0].text); ok && kind == "meta" && args == "" {
				metaNode, next, endByte := p.parseMetaNode(lines, 0, n)
				topBlocks = append(topBlocks, metaNode)
				pos = next
				prevEnd = endByte
			}
		}

		bodyBlocks, lastEnd := p.parseBlockSlice(lines, pos, len(lines), 0, 0, prevEnd)
		topBlocks = append(topBlocks, bodyBlocks...)
		if lastEnd > prevEnd {
			prevEnd = lastEnd
		}

		if canRaw && prevEnd < len(p.clean) {
			p.prov[rootID] = doc.Provenance{
				TrailTrivia: p.slice(prevEnd, len(p.clean)),
			}
		}
	}

	assignChildOrds(topBlocks)
	root := doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(topBlocks...))
	snap, err := doc.NewSnapshot(c.schema, marks, root, uint64(p.nextID)+1)
	if err != nil {
		return nil, err
	}
	if canRaw {
		snap = snap.WithProvenance(sf, p.prov)
	}
	return snap, nil
}

func assignChildOrds(nodes []*doc.Node) {
	if len(nodes) == 0 {
		return
	}
	ords := spreadOrds(len(nodes))
	for i, n := range nodes {
		// Re-wrap with ord key via doc.NewNodeWithID preserving ID, kind, attrs, slots.
		nodes[i] = doc.NewNodeWithID(n.ID(), n.Kind(), n.Attrs(), ords[i], n.Slots()...)
	}
}

func splitInLines(s string) []inLineRec {
	if s == "" {
		return nil
	}
	if s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	count := strings.Count(s, "\n") + 1
	out := make([]inLineRec, 0, count)
	start := 0
	for start <= len(s) {
		rel := strings.IndexByte(s[start:], '\n')
		if rel < 0 {
			out = append(out, inLineRec{text: s[start:], start: start, end: len(s)})
			break
		}
		end := start + rel
		out = append(out, inLineRec{text: s[start:end], start: start, end: end})
		start = end + 1
	}
	return out
}

func (p *inParser) parseMetaNode(lines []inLineRec, startIdx, n int) (*doc.Node, int, int) {
	var records []doc.Attrs
	i := startIdx + 1
	for i < len(lines) && !isSlashClose(lines[i].text, n) {
		txt := lines[i].text
		if !isBlankLine(txt) {
			if k, v, ok := matchHeaderKV(txt); ok {
				records = append(records, doc.MakeAttrs(
					doc.Field{Num: profile.FieldMetaKey, Value: doc.Text(k)},
					doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(v)},
				))
			} else {
				// Preserve malformed /meta line with empty key.
				records = append(records, doc.MakeAttrs(
					doc.Field{Num: profile.FieldMetaKey, Value: doc.Text("")},
					doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(txt)},
				))
			}
		}
		i++
	}
	endByte := lines[len(lines)-1].end
	next := i
	if i < len(lines) {
		endByte = lines[i].end
		next = i + 1
	}
	id := p.allocID()
	attrs := p.makeAttrs(profile.Meta, doc.Field{Num: profile.FieldMetaEntries, Value: doc.List(records...)})
	node := doc.NewNodeWithID(id, profile.Meta, attrs, "")
	p.recordProv(id, lines[startIdx].start, endByte, 0, lines[startIdx].start, "", doc.StyleToken{FenceLen: uint8(min(n, 255))})
	return node, next, endByte
}

func (p *inParser) parseBlockSlice(lines []inLineRec, from, to, indentCols, depth, prevEnd int) ([]*doc.Node, int) {
	var blocks []*doc.Node
	i := from
	curPrevEnd := prevEnd
	indentStr := spacesOf(indentCols)

	for i < to {
		if isBlankLine(lines[i].text) {
			i++
			continue
		}
		leadStart := curPrevEnd
		leadEnd := lines[i].start
		line := stripIndent(lines[i].text, indentCols)

		// Depth guard.
		if depth >= maxInNestingDepth {
			node, next, endByte := p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
			blocks = append(blocks, node)
			curPrevEnd = endByte
			i = next
			continue
		}

		// 3. Slash block opener.
		if n, kind, args, ok := matchSlashOpen(line); ok {
			node, next, endByte := p.parseSlashBlock(lines, i, to, indentCols, indentStr, depth, n, kind, args, leadStart, leadEnd)
			blocks = append(blocks, node)
			curPrevEnd = endByte
			i = next
			continue
		}

		// 4. Compact quote "/ ".
		if strings.HasPrefix(line, "/ ") {
			node, next, endByte := p.parseCompactQuote(lines, i, to, indentCols, indentStr, depth, leadStart, leadEnd)
			blocks = append(blocks, node)
			curPrevEnd = endByte
			i = next
			continue
		}

		// 5. Heading "={1,6} ".
		if level, content, ok := matchHeading(line); ok {
			text, anchor := stripTrailingAnchor(content)
			id := p.allocID()
			fields := []doc.Field{{Num: profile.FieldLevel, Value: doc.Int(int64(level))}}
			if p.hasAnch && anchor != "" {
				fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
			}
			items := p.parseInline(text, true)
			node := doc.NewNodeWithID(id, profile.Heading, p.makeAttrs(profile.Heading, fields...), "", doc.InlineSlot(items...))
			p.recordProv(id, lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantHeadingATX, Delim: '='})
			blocks = append(blocks, node)
			curPrevEnd = lines[i].end
			i++
			continue
		}

		// 6. Divider "---".
		if line == "---" {
			id := p.allocID()
			node := doc.NewNodeWithID(id, profile.Divider, p.makeAttrs(profile.Divider), "")
			p.recordProv(id, lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '-'})
			blocks = append(blocks, node)
			curPrevEnd = lines[i].end
			i++
			continue
		}

		// 7-10. List item.
		if style, start, _, _, ok := matchListMarker(line); ok {
			node, next, endByte := p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
			blocks = append(blocks, node)
			curPrevEnd = endByte
			i = next
			continue
		}

		// 11. Paragraph.
		node, next, endByte := p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
		blocks = append(blocks, node)
		curPrevEnd = endByte
		i = next
	}
	return blocks, curPrevEnd
}

func (p *inParser) parseParagraph(lines []inLineRec, startIdx, to, indentCols int, indentStr string, leadStart, leadEnd int) (*doc.Node, int, int) {
	var parts []string
	i := startIdx
	for i < to {
		if isBlankLine(lines[i].text) {
			break
		}
		if indentCols > 0 && countLeadingSpaces(lines[i].text) < indentCols {
			break
		}
		line := stripIndent(lines[i].text, indentCols)
		if i > startIdx && isBlockStarter(line) {
			break
		}
		parts = append(parts, line)
		i++
	}
	last := len(parts) - 1
	var anchor string
	parts[last], anchor = stripTrailingAnchor(parts[last])

	id := p.allocID()
	var fields []doc.Field
	if p.hasAnch && anchor != "" {
		fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	items := p.parseInlineLines(parts)
	endByte := lines[i-1].end
	node := doc.NewNodeWithID(id, profile.Paragraph, p.makeAttrs(profile.Paragraph, fields...), "", doc.InlineSlot(items...))
	p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseCompactQuote(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, leadStart, leadEnd int) (*doc.Node, int, int) {
	var inner []inLineRec
	i := startIdx
	for i < to {
		if isBlankLine(lines[i].text) {
			break
		}
		if indentCols > 0 && countLeadingSpaces(lines[i].text) < indentCols {
			break
		}
		line := stripIndent(lines[i].text, indentCols)
		if !strings.HasPrefix(line, "/ ") {
			break
		}
		inner = append(inner, inLineRec{
			text:  line[2:],
			start: lines[i].start + indentCols + 2,
			end:   lines[i].end,
		})
		i++
	}
	id := p.allocID()
	// Inner lines have their own start/end offsets; disable raw on compact quote children
	// since compact quotes strip "/ " per line (whole quote keeps exact Raw!).
	savedRaw := p.canRaw
	p.canRaw = false
	children, _ := p.parseBlockSlice(inner, 0, len(inner), 0, depth+1, 0)
	p.canRaw = savedRaw

	assignChildOrds(children)
	endByte := lines[i-1].end
	node := doc.NewNodeWithID(id, profile.Quote, p.makeAttrs(profile.Quote), "", doc.BlockSlot(children...))
	p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantQuoteCompact})
	return node, i, endByte
}

func (p *inParser) parseList(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth int, style profile.ListStyle, start, leadStart, leadEnd int) (*doc.Node, int, int) {
	listID := p.allocID()
	var items []*doc.Node
	i := startIdx
	itemPrevEnd := lines[startIdx].start

	for i < to {
		sawBlank := false
		j := i
		for j < to && isBlankLine(lines[j].text) {
			sawBlank = true
			j++
		}
		if j >= to {
			break
		}
		sp := countLeadingSpaces(lines[j].text)
		if sp/2 != indentCols/2 {
			break
		}
		line := stripIndent(lines[j].text, indentCols)
		st, _, task, explicit, ok := matchListMarker(line)
		if !ok || st != style {
			break
		}
		if i > startIdx && sawBlank && explicit {
			break
		}
		i = j
		itemLeadStart := itemPrevEnd
		itemLeadEnd := lines[i].start
		item, next, itemEnd := p.parseListItem(lines, i, to, indentCols, indentStr, depth, task, itemLeadStart, itemLeadEnd)
		items = append(items, item)
		itemPrevEnd = itemEnd
		i = next
	}

	assignChildOrds(items)
	endByte := itemPrevEnd
	attrs := p.makeAttrs(profile.List,
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
		doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
	)
	node := doc.NewNodeWithID(listID, profile.List, attrs, "", doc.BlockSlot(items...))
	p.recordProv(listID, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: uint8(style)})
	return node, i, endByte
}

func (p *inParser) parseListItem(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth int, task profile.Task, leadStart, leadEnd int) (*doc.Node, int, int) {
	firstLine := stripIndent(lines[startIdx].text, indentCols)
	mlen := listMarkerLen(firstLine)
	headLines := []string{firstLine[mlen:]}
	childIndent := indentCols + 2
	i := startIdx + 1

	for i < to {
		if isBlankLine(lines[i].text) {
			break
		}
		if countLeadingSpaces(lines[i].text) < childIndent {
			break
		}
		sub := stripIndent(lines[i].text, childIndent)
		if isBlockStarter(sub) {
			break
		}
		headLines = append(headLines, sub)
		i++
	}

	childStart := i
	lastNonBlank := i - 1
	for i < to {
		if isBlankLine(lines[i].text) {
			i++
			continue
		}
		sp := countLeadingSpaces(lines[i].text)
		if sp < childIndent {
			break
		}
		sub := stripIndent(lines[i].text, childIndent)
		if n, _, _, ok := matchSlashOpen(sub); ok {
			i++
			for i < to {
				if countLeadingSpaces(lines[i].text) >= childIndent && isSlashClose(stripIndent(lines[i].text, childIndent), n) {
					lastNonBlank = i
					i++
					break
				}
				if !isBlankLine(lines[i].text) {
					lastNonBlank = i
				}
				i++
			}
			continue
		}
		lastNonBlank = i
		i++
	}

	itemID := p.allocID()
	var children []*doc.Node
	if lastNonBlank >= childStart {
		children, _ = p.parseBlockSlice(lines, childStart, lastNonBlank+1, childIndent, depth+1, lines[childStart-1].end)
		i = lastNonBlank + 1
	} else {
		i = childStart
	}

	last := len(headLines) - 1
	var anchor string
	headLines[last], anchor = stripTrailingAnchor(headLines[last])

	headItems := p.parseInlineLines(headLines)
	assignChildOrds(children)

	fields := []doc.Field{{Num: profile.FieldTask, Value: doc.Int(int64(task))}}
	if p.hasAnch && anchor != "" {
		fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	endByte := lines[startIdx].end
	if i > startIdx {
		endByte = lines[i-1].end
	}
	node := doc.NewNodeWithID(itemID, profile.Item, p.makeAttrs(profile.Item, fields...), "",
		doc.InlineSlot(headItems...), doc.BlockSlot(children...))
	p.recordProv(itemID, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseSlashBlock(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, n int, kind, args string, leadStart, leadEnd int) (*doc.Node, int, int) {
	i := startIdx + 1
	for i < to {
		if countLeadingSpaces(lines[i].text) >= indentCols && isSlashClose(stripIndent(lines[i].text, indentCols), n) {
			break
		}
		i++
	}
	bodyFrom, bodyTo := startIdx+1, i
	endByte := lines[to-1].end
	next := i
	if i < to {
		endByte = lines[i].end
		next = i + 1
	} else if bodyTo > bodyFrom {
		endByte = lines[bodyTo-1].end
	} else {
		endByte = lines[startIdx].end
	}

	// Literal blocks (§4.7.1): /code, /math, /raw.
	switch kind {
	case "code":
		info, anchor := stripTrailingAnchor(args)
		info = unescapeLiteralArgs(trimASCIISpace(info))
		body := joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		id := p.allocID()
		fields := []doc.Field{{Num: profile.FieldInfo, Value: doc.Text(info)}}
		if p.hasAnch && anchor != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
		}
		node := doc.NewNodeWithID(id, profile.Code, p.makeAttrs(profile.Code, fields...), "", p.literalSlot(body))
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantCodeFenced, Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "math":
		info, anchor := stripTrailingAnchor(args)
		info = strings.ToLower(unescapeLiteralArgs(trimASCIISpace(info)))
		dialect := profile.DialectTeX
		if info == "typst" && p.hasTyp {
			dialect = profile.DialectTypst
		}
		body := joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		id := p.allocID()
		fields := []doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))}}
		if p.hasAnch && anchor != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
		}
		node := doc.NewNodeWithID(id, profile.Math, p.makeAttrs(profile.Math, fields...), "", p.literalSlot(body))
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "raw":
		info, anchor := stripTrailingAnchor(args)
		info = unescapeLiteralArgs(trimASCIISpace(info))
		body := joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		id := p.allocID()
		fields := []doc.Field{
			{Num: profile.FieldFlavor, Value: doc.Text("raw")},
			{Num: profile.FieldInfo, Value: doc.Text(info)},
		}
		if p.hasAnch && anchor != "" {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
		}
		node := doc.NewNodeWithID(id, profile.OpaqueBlock, p.makeAttrs(profile.OpaqueBlock, fields...), "", p.literalSlot(body))
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "ref":
		body := joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		id := p.allocID()
		fields := []doc.Field{{Num: profile.FieldFlavor, Value: doc.Text("ref")}}
		node := doc.NewNodeWithID(id, profile.OpaqueBlock, p.makeAttrs(profile.OpaqueBlock, fields...), "", p.literalSlot(body))
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte
	}

	// Custom registered SlashBlockRule (extensible Feature hook).
	if rule := p.codec.blocks[kind]; rule != nil && rule.Parse != nil {
		headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		body := joinStrippedLines(lines[remFrom:bodyTo], indentCols)
		if node, err := rule.Parse(args, headers, body, p.schema, p.marks, p.allocID); err == nil && node != nil {
			p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
			return node, next, endByte
		}
	}

	// Built-in structured/container blocks vs unknown OpaqueBlock.
	switch kind {
	case "divider":
		headers, _ := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		id := p.allocID()
		var fields []doc.Field
		for _, kv := range headers {
			if kv.Key == "id" && isValidAnchor(kv.Value) && p.hasAnch {
				fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(kv.Value)})
			}
		}
		node := doc.NewNodeWithID(id, profile.Divider, p.makeAttrs(profile.Divider, fields...), "")
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "figure":
		headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		node := p.parseFigureNode(args, headers, lines[remFrom:bodyTo], indentCols)
		p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "table":
		headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		node := p.parseTableNode(headers, lines[remFrom:bodyTo], indentCols)
		p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "quote":
		headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		id := p.allocID()
		var fields []doc.Field
		for _, kv := range headers {
			if kv.Key == "id" && isValidAnchor(kv.Value) && p.hasAnch {
				fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(kv.Value)})
			}
		}
		prevChildEnd := lines[startIdx].end
		if remFrom > bodyFrom {
			prevChildEnd = lines[remFrom-1].end
		}
		children, _ := p.parseBlockSlice(lines, remFrom, bodyTo, indentCols, depth+1, prevChildEnd)
		assignChildOrds(children)
		node := doc.NewNodeWithID(id, profile.Quote, p.makeAttrs(profile.Quote, fields...), "", doc.BlockSlot(children...))
		p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantQuoteSlash, Delim: '/', FenceLen: uint8(min(n, 255))})
		return node, next, endByte

	case "comment", "scratch":
		if p.codec.caps.Has(vocab.CapWritingOnly) {
			headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
			id := p.allocID()
			fields := []doc.Field{{Num: profile.FieldFlavor, Value: doc.Text(kind)}}
			for _, kv := range headers {
				switch kv.Key {
				case "id":
					if isValidAnchor(kv.Value) && p.hasAnch {
						fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(kv.Value)})
					}
				case "author":
					fields = append(fields, doc.Field{Num: profile.FieldAuthor, Value: doc.Text(kv.Value)})
				}
			}
			prevChildEnd := lines[startIdx].end
			if remFrom > bodyFrom {
				prevChildEnd = lines[remFrom-1].end
			}
			children, _ := p.parseBlockSlice(lines, remFrom, bodyTo, indentCols, depth+1, prevChildEnd)
			assignChildOrds(children)
			node := doc.NewNodeWithID(id, profile.Comment, p.makeAttrs(profile.Comment, fields...), "", doc.BlockSlot(children...))
			p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
			return node, next, endByte
		}
	}

	// Unknown / forward-compatible OpaqueBlock (§4.6.1).
	body := joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
	id := p.allocID()
	fields := []doc.Field{
		{Num: profile.FieldFlavor, Value: doc.Text(kind)},
		{Num: profile.FieldInfo, Value: doc.Text(args)},
	}
	node := doc.NewNodeWithID(id, profile.OpaqueBlock, p.makeAttrs(profile.OpaqueBlock, fields...), "", p.literalSlot(body))
	p.recordProv(id, lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))})
	return node, next, endByte
}

func parseSlashHeaders(lines []inLineRec, from, to, indentCols int) ([]KV, int) {
	var headers []KV
	i := from
	for i < to {
		t := stripIndent(lines[i].text, indentCols)
		k, v, ok := matchHeaderKV(t)
		if !ok {
			break
		}
		headers = append(headers, KV{Key: k, Value: v})
		i++
	}
	if i < to && isBlankLine(lines[i].text) {
		i++
	}
	return headers, i
}

func (p *inParser) literalSlot(body string) doc.Slot {
	if body == "" {
		return doc.InlineSlot()
	}
	return doc.InlineSlot(doc.TextItem(body, p.marks.Empty()))
}

func (p *inParser) parseFigureNode(args string, headers []KV, rem []inLineRec, indentCols int) *doc.Node {
	media := trimASCIISpace(args)
	align := profile.AlignCenter
	span, width, height := 0, 0, 0
	anchor := ""
	for _, kv := range headers {
		switch kv.Key {
		case "id":
			if isValidAnchor(kv.Value) {
				anchor = kv.Value
			}
		case "align":
			if a, ok := parseAlignVal(kv.Value); ok {
				align = a
			}
		case "span":
			if v, err := strconv.Atoi(trimASCIISpace(kv.Value)); err == nil && v >= 0 && v <= profile.SpanFull {
				span = v
			}
		case "size":
			if w, h, ok := parseSizeVal(kv.Value); ok {
				width, height = w, h
			}
		}
	}
	var caption []doc.Item
	for _, ln := range rem {
		t := stripIndent(ln.text, indentCols)
		if !isBlankLine(t) {
			caption = p.parseInline(t, true)
			break
		}
	}
	fields := []doc.Field{
		{Num: profile.FieldMedia, Value: doc.Text(media)},
		{Num: profile.FieldAlign, Value: doc.Int(int64(align))},
		{Num: profile.FieldSpan, Value: doc.Int(int64(span))},
		{Num: profile.FieldWidth, Value: doc.Int(int64(width))},
		{Num: profile.FieldHeight, Value: doc.Int(int64(height))},
	}
	if p.hasAnch && anchor != "" {
		fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	id := p.allocID()
	return doc.NewNodeWithID(id, profile.Figure, p.makeAttrs(profile.Figure, fields...), "", doc.InlineSlot(caption...))
}

type tableColSpec struct {
	align profile.Align
	width int
	fit   bool
}

func (p *inParser) parseTableNode(headers []KV, rem []inLineRec, indentCols int) *doc.Node {
	hasHeader := true
	anchor := ""
	var cols []tableColSpec
	for _, kv := range headers {
		switch kv.Key {
		case "id":
			if isValidAnchor(kv.Value) {
				anchor = kv.Value
			}
		case "header":
			switch trimASCIISpace(kv.Value) {
			case "false":
				hasHeader = false
			case "true":
				hasHeader = true
			}
		case "columns":
			cols = parseColumnSpecs(kv.Value)
		}
	}

	var rawRows [][]string
	for _, ln := range rem {
		t := stripIndent(ln.text, indentCols)
		if isBlankLine(t) {
			continue
		}
		if strings.HasPrefix(t, "|+") && (len(t) == 2 || t[2] == ' ' || t[2] == '|') {
			cells := splitTableCells(t[2:])
			if len(rawRows) == 0 {
				rawRows = append(rawRows, cells)
				continue
			}
			prev := rawRows[len(rawRows)-1]
			if len(cells) > len(prev) {
				grown := make([]string, len(cells))
				copy(grown, prev)
				prev = grown
				rawRows[len(rawRows)-1] = prev
			}
			for j, c := range cells {
				if c == "" {
					continue
				}
				if c == `\` {
					prev[j] += "\n"
				} else {
					prev[j] += "\n" + c
				}
			}
			continue
		}
		if strings.HasPrefix(t, "|") {
			rawRows = append(rawRows, splitTableCells(t[1:]))
		} else {
			rawRows = append(rawRows, []string{t})
		}
	}

	colCount := len(cols)
	for _, r := range rawRows {
		if len(r) > colCount {
			colCount = len(r)
		}
	}
	if colCount == 0 {
		colCount = 1 // profile checkTable requires >= 1 column
	}
	if len(cols) < colCount {
		grown := make([]tableColSpec, colCount)
		copy(grown, cols)
		cols = grown
	}

	colRecords := make([]doc.Attrs, colCount)
	for i, c := range cols {
		var cf []doc.Field
		if c.align != profile.AlignStart {
			cf = append(cf, doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(c.align))})
		}
		if c.width > 0 {
			cf = append(cf, doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(int64(c.width))})
		}
		if c.fit {
			cf = append(cf, doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)})
		}
		colRecords[i] = doc.MakeAttrs(cf...)
	}

	rowNodes := make([]*doc.Node, len(rawRows))
	for i, r := range rawRows {
		cellNodes := make([]*doc.Node, colCount)
		for j := 0; j < colCount; j++ {
			var items []doc.Item
			if j < len(r) && r[j] != "" {
				items = p.parseInlineLines(strings.Split(r[j], "\n"))
			}
			cid := p.allocID()
			cellNodes[j] = doc.NewNodeWithID(cid, profile.Cell, doc.Attrs{}, "", doc.InlineSlot(items...))
		}
		assignChildOrds(cellNodes)
		rid := p.allocID()
		rowNodes[i] = doc.NewNodeWithID(rid, profile.Row, doc.Attrs{}, "", doc.BlockSlot(cellNodes...))
	}
	assignChildOrds(rowNodes)

	fields := []doc.Field{
		{Num: profile.FieldColumns, Value: doc.List(colRecords...)},
		{Num: profile.FieldHeader, Value: doc.Bool(hasHeader)},
	}
	if p.hasAnch && anchor != "" {
		fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	tid := p.allocID()
	return doc.NewNodeWithID(tid, profile.Table, p.makeAttrs(profile.Table, fields...), "", doc.BlockSlot(rowNodes...))
}

func parseAlignVal(s string) (profile.Align, bool) {
	switch trimASCIISpace(s) {
	case "start":
		return profile.AlignStart, true
	case "center":
		return profile.AlignCenter, true
	case "end":
		return profile.AlignEnd, true
	default:
		return profile.AlignStart, false
	}
}

func parseSizeVal(s string) (int, int, bool) {
	s = trimASCIISpace(s)
	x := strings.IndexByte(s, 'x')
	if x <= 0 || x >= len(s)-1 {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(s[:x])
	h, err2 := strconv.Atoi(s[x+1:])
	if err1 != nil || err2 != nil || w < 0 || h < 0 || w > 1<<16 || h > 1<<16 {
		return 0, 0, false
	}
	return w, h, true
}

func parseColumnSpecs(s string) []tableColSpec {
	var out []tableColSpec
	for _, part := range strings.Split(s, ",") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		var col tableColSpec
		idx := 0
		if a, ok := parseAlignVal(fields[0]); ok {
			col.align = a
			idx++
		}
		for ; idx < len(fields); idx++ {
			if fields[idx] == "fit" {
				col.fit = true
			} else if w, err := strconv.Atoi(fields[idx]); err == nil && w >= 1 && w <= 65535 {
				col.width = w
			}
		}
		out = append(out, col)
	}
	return out
}

func splitTableCells(s string) []string {
	var cells []string
	start := 0
	for i := 0; i < len(s); {
		off := swarNextInTableTriggerStr(s[i:])
		i += off
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i += 2
			} else {
				i++
			}
		case '`':
			run := countRun(s, i, '`')
			if end := findClosingBackticks(s, i+run, run); end >= 0 {
				i = end + run
			} else {
				i += run
			}
		case '$':
			run := countRun(s, i, '$')
			if run > 1 {
				i += run
				continue
			}
			if end, _, ok := findClosingDollar(s, i); ok {
				i = end + 1
			} else {
				i++
			}
		case '/':
			if _, _, _, end, _, _, ok := scanInlineExt(s, i, false); ok {
				i = end
			} else {
				i++
			}
		case '[':
			if _, _, end, _, _, ok := matchInLink(s, i); ok {
				i = end
			} else {
				i++
			}
		case '|':
			cells = append(cells, trimTableCell(s[start:i]))
			i++
			start = i
		default:
			i++
		}
	}
	if tail := trimTableCell(s[start:]); tail != "" {
		cells = append(cells, tail)
	}
	return cells
}

func trimTableCell(s string) string {
	if s == "" || s == " " {
		return ""
	}
	if s[0] == ' ' {
		s = s[1:]
	}
	if len(s) > 0 && s[len(s)-1] == ' ' {
		s = s[:len(s)-1]
	}
	return s
}

// --- Single-Pass O(n) Inline Parser (§5) --------------------------------

const (
	inMaskEm     uint8 = 1 << 0
	inMaskStrong uint8 = 1 << 1
	inMaskStrike uint8 = 1 << 2
)

type inTokKind uint8

const (
	inTokText inTokKind = iota
	inTokCode
	inTokLink
	inTokNode
	inTokDelim
)

type inDelimKind uint8

const (
	inDelimStar1 inDelimKind = iota + 1
	inDelimStar2
	inDelimStar3
	inDelimPlus2
)

type inTok struct {
	kind     inTokKind
	text     string
	node     *doc.Node
	linkDest string
	linkKids []doc.Item
	delim    inDelimKind
	canOpen  bool
	canClose bool
}

func (p *inParser) parseInlineLines(lines []string) []doc.Item {
	if len(lines) == 0 {
		return nil
	}
	if len(lines) == 1 {
		return p.parseInline(lines[0], true)
	}
	var out []doc.Item
	empty := p.marks.Empty()
	for i, ln := range lines {
		if i > 0 {
			out = append(out, doc.TextItem("\n", empty))
		}
		if ln != "" {
			out = append(out, p.parseInline(ln, true)...)
		}
	}
	return coalesceDocItems(out)
}

func (p *inParser) parseInline(line string, allowLinks bool) []doc.Item {
	if line == "" {
		return nil
	}
	// Anti-quadratic failure bounds (§5.8).
	var failBacktick map[int]bool
	noDollar := false
	noBracket := false
	noCloseParen := false
	noExt := false
	noExtParen := false

	var toks []inTok
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			toks = append(toks, inTok{kind: inTokText, text: lit.String()})
			lit.Reset()
		}
	}

	n := len(line)
	for i := 0; i < n; {
		off := swarNextInInlineTriggerStr(line[i:])
		if off > 0 {
			lit.WriteString(line[i : i+off])
			i += off
			if i >= n {
				break
			}
		}
		c := line[i]
		switch c {
		case '\\':
			if i+1 < n && isInEscapeByte(line[i+1]) {
				lit.WriteByte(line[i+1])
				i += 2
			} else {
				lit.WriteByte('\\')
				i++
			}

		case '`':
			run := countRun(line, i, '`')
			if failBacktick != nil && failBacktick[run] {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			end := findClosingBackticks(line, i+run, run)
			if end < 0 {
				if failBacktick == nil {
					failBacktick = map[int]bool{}
				}
				failBacktick[run] = true
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			flushLit()
			code := line[i+run : end]
			if len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && hasNonSpace(code) {
				code = code[1 : len(code)-1]
			}
			if code != "" {
				toks = append(toks, inTok{kind: inTokCode, text: code})
			}
			i = end + run

		case '$':
			if noDollar {
				lit.WriteByte('$')
				i++
				continue
			}
			run := countRun(line, i, '$')
			if run > 1 {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(line, i)
			if !ok {
				if scannedEOL {
					noDollar = true
				}
				lit.WriteByte('$')
				i++
				continue
			}
			flushLit()
			fNode := p.newFormulaNode(profile.DialectTeX, line[i+1:end])
			toks = append(toks, inTok{kind: inTokNode, node: fNode})
			i = end + 1

		case '*':
			run := countRun(line, i, '*')
			if run > 3 {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			canOpen := i+run < n && !startsWithSpace(line[i+run:])
			canClose := i > 0 && !endsWithSpace(line[:i])
			if !canOpen && !canClose {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			flushLit()
			dk := inDelimStar1
			if run == 2 {
				dk = inDelimStar2
			} else if run == 3 {
				dk = inDelimStar3
			}
			toks = append(toks, inTok{kind: inTokDelim, delim: dk, text: line[i : i+run], canOpen: canOpen, canClose: canClose})
			i += run

		case '+':
			run := countRun(line, i, '+')
			if run != 2 {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			if i > 0 && i+2 < n && isASCIIAlnum(line[i-1]) && isASCIIAlnum(line[i+2]) {
				lit.WriteString("++")
				i += 2
				continue
			}
			canOpen := i+2 < n && !startsWithSpace(line[i+2:])
			canClose := i > 0 && !endsWithSpace(line[:i])
			if !canOpen && !canClose {
				lit.WriteString("++")
				i += 2
				continue
			}
			flushLit()
			toks = append(toks, inTok{kind: inTokDelim, delim: inDelimPlus2, text: "++", canOpen: canOpen, canClose: canClose})
			i += 2

		case '[':
			if !allowLinks || noBracket || noCloseParen || !p.codec.caps.Has(vocab.CapGFM) {
				lit.WriteByte('[')
				i++
				continue
			}
			label, dest, end, foundClose, hitParenEOL, ok := matchInLink(line, i)
			if !ok {
				if !foundClose {
					noBracket = true
				}
				if hitParenEOL {
					noCloseParen = true
				}
				lit.WriteByte('[')
				i++
				continue
			}
			kids := p.parseInline(label, false)
			// Only emit a Link mark when the label contains at least one text run.
			// Empty link [](dest) has no text carrier in doc.MarkSet; preserve literally if empty.
			hasText := false
			for _, k := range kids {
				if k.Node == nil && k.Text != "" {
					hasText = true
					break
				}
			}
			if !hasText {
				lit.WriteString(line[i:end])
				i = end
				continue
			}
			flushLit()
			toks = append(toks, inTok{kind: inTokLink, linkDest: dest, linkKids: kids})
			i = end

		case '/':
			if noExt {
				lit.WriteByte('/')
				i++
				continue
			}
			extKind, rawText, args, end, hitEOL, hitParenEOL, ok := scanInlineExt(line, i, noExtParen)
			if hitParenEOL {
				noExtParen = true
			}
			if !ok {
				if hitEOL {
					noExt = true
				}
				lit.WriteByte('/')
				i++
				continue
			}
			node, built := p.buildInlineExtNode(extKind, rawText, args)
			if !built {
				lit.WriteString(line[i:end])
				i = end
				continue
			}
			flushLit()
			toks = append(toks, inTok{kind: inTokNode, node: node})
			i = end

		case '#':
			// Tags are text-derived lexical tokens (§5.7); keep verbatim in text.
			lit.WriteByte('#')
			i++

		default:
			lit.WriteByte(c)
			i++
		}
	}
	flushLit()
	return p.resolveInMarks(toks)
}

func (p *inParser) newFormulaNode(dialect profile.MathDialect, src string) *doc.Node {
	if dialect == profile.DialectTypst && !p.hasTyp {
		dialect = profile.DialectTeX
	}
	id := p.allocID()
	attrs := p.makeAttrs(profile.Formula, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))})
	return doc.NewNodeWithID(id, profile.Formula, attrs, "", p.literalSlot(src))
}

func (p *inParser) buildInlineExtNode(kind, rawText, args string) (*doc.Node, bool) {
	if kind == "math" {
		dialect := profile.DialectTeX
		if strings.ToLower(trimASCIISpace(args)) == "typst" && p.hasTyp {
			dialect = profile.DialectTypst
		}
		return p.newFormulaNode(dialect, rawText), true
	}
	if rule := p.codec.inlines[kind]; rule != nil && rule.Parse != nil {
		var rich []doc.Item
		text := rawText
		if rule.Rich {
			rich = p.parseInline(rawText, false)
		} else {
			text = unescapeBrackets(rawText)
		}
		if node, ok := rule.Parse(text, args, rich, p.schema, p.marks, p.allocID); ok && node != nil {
			return node, true
		}
	}
	if !p.codec.caps.Has(vocab.CapInlineExt) {
		return nil, false
	}
	var slotItems []doc.Item
	if isKnownRichExt(kind) {
		slotItems = p.parseInline(rawText, false)
	} else {
		unesc := unescapeBrackets(rawText)
		if unesc != "" {
			slotItems = []doc.Item{doc.TextItem(unesc, p.marks.Empty())}
		}
	}
	id := p.allocID()
	attrs := p.makeAttrs(profile.ExtInline,
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)},
		doc.Field{Num: profile.FieldArgs, Value: doc.Text(args)},
	)
	return doc.NewNodeWithID(id, profile.ExtInline, attrs, "", doc.InlineSlot(slotItems...)), true
}

func (p *inParser) resolveInMarks(toks []inTok) []doc.Item {
	if len(toks) == 0 {
		return nil
	}
	type markSpan struct {
		from, to int
		mask     uint8
	}
	var spans []markSpan
	used := make([]bool, len(toks))
	leftover := make([]string, len(toks))

	openEm, openStrong, openStrike := -1, -1, -1
	closeSlot := func(slot *int, mask uint8, closeIdx int) bool {
		if *slot < 0 || *slot+1 >= closeIdx {
			return false
		}
		spans = append(spans, markSpan{from: *slot + 1, to: closeIdx, mask: mask})
		used[*slot] = true
		used[closeIdx] = true
		*slot = -1
		return true
	}

	for i, tk := range toks {
		if tk.kind != inTokDelim {
			continue
		}
		switch tk.delim {
		case inDelimStar1:
			if tk.canClose && closeSlot(&openEm, inMaskEm, i) {
				continue
			}
			if tk.canOpen && openEm < 0 {
				openEm = i
			}
		case inDelimStar2:
			if tk.canClose && closeSlot(&openStrong, inMaskStrong, i) {
				continue
			}
			if tk.canOpen && openStrong < 0 {
				openStrong = i
			}
		case inDelimStar3:
			if tk.canClose {
				canEm := openEm >= 0 && openEm+1 < i
				canStrong := openStrong >= 0 && openStrong+1 < i
				switch {
				case canEm && canStrong:
					closeSlot(&openEm, inMaskEm, i)
					closeSlot(&openStrong, inMaskStrong, i)
					continue
				case canStrong:
					closeSlot(&openStrong, inMaskStrong, i)
					if tk.canOpen && openEm < 0 {
						openEm = i
					} else {
						leftover[i] = "*"
					}
					continue
				case canEm:
					closeSlot(&openEm, inMaskEm, i)
					if tk.canOpen && openStrong < 0 {
						openStrong = i
					} else {
						leftover[i] = "**"
					}
					continue
				}
			}
			if tk.canOpen {
				if openStrong < 0 && openEm < 0 {
					openStrong = i
					openEm = i
				} else if openStrong < 0 {
					openStrong = i
					leftover[i] = "*"
				} else if openEm < 0 {
					openEm = i
					leftover[i] = "**"
				}
			}
		case inDelimPlus2:
			if tk.canClose && closeSlot(&openStrike, inMaskStrike, i) {
				continue
			}
			if tk.canOpen && openStrike < 0 {
				openStrike = i
			}
		}
	}
	if openEm >= 0 && used[openEm] {
		leftover[openEm] = "*"
	}
	if openStrong >= 0 && used[openStrong] {
		leftover[openStrong] = "**"
	}

	var delta [3][]int
	if len(spans) > 0 {
		for k := 0; k < 3; k++ {
			delta[k] = make([]int, len(toks)+1)
		}
		for _, sp := range spans {
			switch sp.mask {
			case inMaskEm:
				delta[0][sp.from]++
				delta[0][sp.to]--
			case inMaskStrong:
				delta[1][sp.from]++
				delta[1][sp.to]--
			case inMaskStrike:
				delta[2][sp.from]++
				delta[2][sp.to]--
			}
		}
	}

	var counts [3]int
	out := make([]doc.Item, 0, len(toks))
	for i, tk := range toks {
		var active uint8
		if len(spans) > 0 {
			for k := 0; k < 3; k++ {
				counts[k] += delta[k][i]
			}
			if counts[0] > 0 {
				active |= inMaskEm
			}
			if counts[1] > 0 {
				active |= inMaskStrong
			}
			if counts[2] > 0 {
				active |= inMaskStrike
			}
		}
		switch tk.kind {
		case inTokDelim:
			if !used[i] {
				out = append(out, doc.TextItem(tk.text, p.proseMarkSet(active)))
			} else if leftover[i] != "" {
				out = append(out, doc.TextItem(leftover[i], p.proseMarkSet(active)))
			}
		case inTokText:
			out = append(out, doc.TextItem(tk.text, p.proseMarkSet(active)))
		case inTokCode:
			out = append(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case inTokNode:
			out = append(out, doc.NodeItem(tk.node))
		case inTokLink:
			linkMark := doc.Mark{
				Kind:  profile.Link,
				Attrs: makeLinkAttrs(tk.linkDest, "", profile.LinkInline, ""),
			}
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				ms := kid.Marks
				if ms == nil {
					ms = p.marks.Empty()
				}
				// Apply active enclosing prose marks unless kid is CodeMark (which excludes prose marks).
				if active != 0 && !ms.Has(profile.CodeMark) {
					if active&inMaskEm != 0 {
						ms = ms.With(doc.Mark{Kind: profile.Emphasis})
					}
					if active&inMaskStrong != 0 {
						ms = ms.With(doc.Mark{Kind: profile.Strong})
					}
					if active&inMaskStrike != 0 {
						ms = ms.With(doc.Mark{Kind: profile.Strike})
					}
				}
				ms = ms.With(linkMark)
				out = append(out, doc.TextItem(kid.Text, ms))
			}
		}
	}
	return coalesceDocItems(out)
}

func coalesceDocItems(items []doc.Item) []doc.Item {
	if len(items) == 0 {
		return nil
	}
	out := make([]doc.Item, 0, len(items))
	for _, it := range items {
		if it.Node == nil && it.Text == "" {
			continue
		}
		if n := len(out); n > 0 && it.Node == nil && out[n-1].Node == nil && out[n-1].Marks == it.Marks {
			out[n-1].Text += it.Text
			continue
		}
		out = append(out, it)
	}
	return out
}

// --- Lexical Helpers (§2.2, §4.1, §4.8, §5) -----------------------------

func isKindChar(c byte) bool   { return inCharTable[c]&chInKind != 0 }
func isKeyChar(c byte) bool    { return inCharTable[c]&chInKey != 0 }
func isLowerAlpha(c byte) bool { return c >= 'a' && c <= 'z' }
func isASCIIAlnum(c byte) bool { return inCharTable[c]&chInAlnum != 0 }
func isInEscapeByte(c byte) bool {
	return inCharTable[c]&chInEscape != 0
}

func isBlankLine(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func trimASCIISpace(s string) string {
	lo, hi := 0, len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[lo:hi]
}

func spacesOf(n int) string {
	const pad64 = "                                                                "
	if n <= 0 {
		return ""
	}
	if n <= len(pad64) {
		return pad64[:n]
	}
	return strings.Repeat(" ", n)
}

func stripIndent(s string, cols int) string {
	n := 0
	for n < cols && n < len(s) && s[n] == ' ' {
		n++
	}
	return s[n:]
}

func countLeadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func joinStrippedLines(lines []inLineRec, indentCols int) string {
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return stripIndent(lines[0].text, indentCols)
	}
	var b strings.Builder
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(stripIndent(ln.text, indentCols))
	}
	return b.String()
}

func bareSlashLen(line string) int {
	trimmed := strings.TrimRight(line, " \t")
	if trimmed == "" {
		return 0
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '/' {
			return 0
		}
	}
	return len(trimmed)
}

func bareSlashLenBytes(line []byte) int {
	hi := len(line)
	for hi > 0 && (line[hi-1] == ' ' || line[hi-1] == '\t') {
		hi--
	}
	if hi == 0 {
		return 0
	}
	for i := 0; i < hi; i++ {
		if line[i] != '/' {
			return 0
		}
	}
	return hi
}

func isSlashClose(line string, n int) bool { return bareSlashLen(line) == n }

func matchSlashOpen(line string) (n int, kind, args string, ok bool) {
	if len(line) < 2 || line[0] != '/' {
		return 0, "", "", false
	}
	for n < len(line) && line[n] == '/' {
		n++
	}
	if n >= len(line) || !isLowerAlpha(line[n]) {
		return 0, "", "", false
	}
	kStart := n
	j := n + 1
	for j < len(line) && isKindChar(line[j]) {
		j++
	}
	if kLen := j - kStart; kLen < 1 || kLen > 32 {
		return 0, "", "", false
	}
	if j == len(line) {
		return n, line[kStart:j], "", true
	}
	if line[j] == ' ' {
		return n, line[kStart:j], line[j+1:], true
	}
	return 0, "", "", false
}

func matchSlashOpenBytes(line []byte) (n int, kind, args []byte, ok bool) {
	if len(line) < 2 || line[0] != '/' {
		return 0, nil, nil, false
	}
	for n < len(line) && line[n] == '/' {
		n++
	}
	if n >= len(line) || !isLowerAlpha(line[n]) {
		return 0, nil, nil, false
	}
	kStart := n
	j := n + 1
	for j < len(line) && isKindChar(line[j]) {
		j++
	}
	if kLen := j - kStart; kLen < 1 || kLen > 32 {
		return 0, nil, nil, false
	}
	if j == len(line) {
		return n, line[kStart:j], nil, true
	}
	if line[j] == ' ' {
		return n, line[kStart:j], line[j+1:], true
	}
	return 0, nil, nil, false
}

func matchHeaderKV(line string) (key, val string, ok bool) {
	if len(line) < 4 || line[0] != '/' || !isLowerAlpha(line[1]) {
		return "", "", false
	}
	j := 2
	for j < len(line) && isKeyChar(line[j]) {
		j++
	}
	if j-1 > 64 {
		return "", "", false
	}
	key = line[1:j]
	rest := line[j:]
	if strings.HasPrefix(rest, " = ") {
		return key, rest[3:], true
	}
	if rest == " =" {
		return key, "", true
	}
	return "", "", false
}

func matchHeading(line string) (level int, content string, ok bool) {
	if len(line) < 2 || line[0] != '=' {
		return 0, "", false
	}
	for level < len(line) && level < 7 && line[level] == '=' {
		level++
	}
	if level < 1 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	return level, line[level+1:], true
}

func matchListMarker(line string) (style profile.ListStyle, start int, task profile.Task, explicitStart bool, ok bool) {
	if len(line) < 2 {
		return 0, 0, 0, false, false
	}
	switch line[0] {
	case '-':
		if line[1] == ' ' {
			return profile.Bullet, 1, profile.NoTask, false, true
		}
		if len(line) >= 3 && line[2] == ' ' {
			if line[1] == '-' {
				return profile.Bullet, 1, profile.TaskOpen, false, true
			}
			if line[1] == '+' {
				return profile.Bullet, 1, profile.TaskDone, false, true
			}
		}
		return 0, 0, 0, false, false
	case '+':
		if line[1] == ' ' {
			return profile.Ordered, 1, profile.NoTask, false, true
		}
		if len(line) >= 3 && line[2] == ' ' {
			if line[1] == '-' {
				return profile.Ordered, 1, profile.TaskOpen, false, true
			}
			if line[1] == '+' {
				return profile.Ordered, 1, profile.TaskDone, false, true
			}
		}
		j := 1
		for j < len(line) && j <= 10 && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		digits := j - 1
		if digits < 1 || digits > 9 || j >= len(line) {
			return 0, 0, 0, false, false
		}
		val, err := strconv.Atoi(line[1:j])
		if err != nil {
			return 0, 0, 0, false, false
		}
		if line[j] == ' ' {
			return profile.Ordered, val, profile.NoTask, true, true
		}
		if j+1 < len(line) && line[j+1] == ' ' {
			if line[j] == '-' {
				return profile.Ordered, val, profile.TaskOpen, true, true
			}
			if line[j] == '+' {
				return profile.Ordered, val, profile.TaskDone, true, true
			}
		}
		return 0, 0, 0, false, false
	}
	return 0, 0, 0, false, false
}

func listMarkerLen(line string) int {
	if line[0] == '-' {
		if line[1] == ' ' {
			return 2
		}
		return 3
	}
	j := 1
	for j < len(line) && line[j] >= '0' && line[j] <= '9' {
		j++
	}
	if j < len(line) && (line[j] == '-' || line[j] == '+') {
		j++
	}
	return j + 1
}

func isBlockStarter(line string) bool {
	if _, _, _, ok := matchSlashOpen(line); ok {
		return true
	}
	if strings.HasPrefix(line, "/ ") {
		return true
	}
	if _, _, ok := matchHeading(line); ok {
		return true
	}
	if line == "---" {
		return true
	}
	if _, _, _, _, ok := matchListMarker(line); ok {
		return true
	}
	return false
}

func unescapeLiteralArgs(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '^' || s[i+1] == '\\') {
			b.WriteByte(s[i+1])
			i += 2
		} else {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

func isValidAnchor(s string) bool {
	if len(s) < 2 || len(s) > 32 || !isLowerAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isKindChar(s[i]) {
			return false
		}
	}
	return true
}

func stripTrailingAnchor(line string) (text, anchor string) {
	if len(line) < 3 {
		return line, ""
	}
	if line[0] == '^' && isValidAnchor(line[1:]) {
		return "", line[1:]
	}
	idx := strings.LastIndexByte(line, '^')
	if idx <= 0 || line[idx-1] != ' ' {
		return line, ""
	}
	cand := line[idx+1:]
	if !isValidAnchor(cand) {
		return line, ""
	}
	return line[:idx-1], cand
}

func countRun(s string, i int, ch byte) int {
	j := i
	for j < len(s) && s[j] == ch {
		j++
	}
	return j - i
}

func hasNonSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			return true
		}
	}
	return false
}

func startsWithSpace(s string) bool {
	if s == "" {
		return true
	}
	if s[0] < 0x80 {
		return s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r' || s[0] == '\v' || s[0] == '\f'
	}
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

func endsWithSpace(s string) bool {
	if s == "" {
		return true
	}
	if last := s[len(s)-1]; last < 0x80 {
		return last == ' ' || last == '\t' || last == '\n' || last == '\r' || last == '\v' || last == '\f'
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(r)
}

func findClosingBackticks(s string, from, run int) int {
	for i := from; i < len(s); {
		rel := strings.IndexByte(s[i:], '`')
		if rel < 0 {
			return -1
		}
		i += rel
		r := countRun(s, i, '`')
		if r == run {
			return i
		}
		i += r
	}
	return -1
}

func findClosingDollar(s string, openIdx int) (end int, scannedEOL bool, ok bool) {
	if openIdx+1 >= len(s) || s[openIdx+1] == '$' || startsWithSpace(s[openIdx+1:]) {
		return -1, false, false
	}
	for i := openIdx + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '$' {
			if i+1 < len(s) && s[i+1] == '$' {
				for i+1 < len(s) && s[i+1] == '$' {
					i++
				}
				continue
			}
			if i == openIdx+1 || endsWithSpace(s[:i]) {
				continue
			}
			if i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
				continue
			}
			return i, false, true
		}
	}
	return -1, true, false
}

func matchInLink(s string, start int) (label, dest string, end int, foundClose, hitParenEOL, ok bool) {
	depth := 1
	i := start + 1
	for i < len(s) && depth > 0 {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i += 2
			} else {
				i++
			}
		case '`':
			run := countRun(s, i, '`')
			if ce := findClosingBackticks(s, i+run, run); ce >= 0 {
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
		return "", "", 0, false, false, false
	}
	closeBracket := i - 1
	if i >= len(s) || s[i] != '(' {
		return "", "", 0, true, false, false
	}
	label = s[start+1 : closeBracket]
	i++
	if i < len(s) && s[i] == '<' {
		j := i + 1
		var db strings.Builder
		for j < len(s) && s[j] != '>' {
			if s[j] == '\\' && j+1 < len(s) && (s[j+1] == '>' || s[j+1] == '<' || s[j+1] == '\\') {
				db.WriteByte(s[j+1])
				j += 2
				continue
			}
			db.WriteByte(s[j])
			j++
		}
		if j >= len(s) {
			return "", "", 0, true, true, false
		}
		if j+1 >= len(s) || s[j+1] != ')' {
			return "", "", 0, true, j+1 >= len(s), false
		}
		return label, db.String(), j + 2, true, false, true
	}
	pDepth := 1
	var db strings.Builder
	j := i
	for j < len(s) && pDepth > 0 {
		c := s[j]
		if c == ' ' || c == '\t' {
			return "", "", 0, true, false, false
		}
		if c == '\\' && j+1 < len(s) && (s[j+1] == '(' || s[j+1] == ')' || s[j+1] == '\\') {
			db.WriteByte(s[j+1])
			j += 2
			continue
		}
		if c == '(' {
			pDepth++
			db.WriteByte('(')
		} else if c == ')' {
			pDepth--
			if pDepth > 0 {
				db.WriteByte(')')
			}
		} else {
			db.WriteByte(c)
		}
		j++
	}
	if pDepth != 0 {
		return "", "", 0, true, true, false
	}
	return label, db.String(), j, true, false, true
}

func isKnownRichExt(kind string) bool {
	switch kind {
	case "ref", "ruby", "hl", "note", "fn":
		return true
	}
	return false
}

func scanInlineExt(s string, start int, noParen bool) (kind, rawText, args string, end int, hitEOL, hitParenEOL, ok bool) {
	if start+2 >= len(s) || !isLowerAlpha(s[start+1]) {
		return "", "", "", 0, false, false, false
	}
	j := start + 2
	for j < len(s) && isKindChar(s[j]) {
		j++
	}
	if j-(start+1) > 32 || j >= len(s) || s[j] != '[' {
		return "", "", "", 0, false, false, false
	}
	kind = s[start+1 : j]
	bDepth := 1
	k := j + 1
	var tb strings.Builder
	for k < len(s) && bDepth > 0 {
		c := s[k]
		if c == '\\' && k+1 < len(s) && (s[k+1] == ']' || s[k+1] == '[' || s[k+1] == '\\') {
			if kind == "math" {
				tb.WriteByte(s[k+1])
			} else {
				tb.WriteByte('\\')
				tb.WriteByte(s[k+1])
			}
			k += 2
			continue
		}
		// Skip inline code spans inside rich/unknown extensions (§5.6).
		if kind != "math" && c == '`' {
			run := countRun(s, k, '`')
			if ce := findClosingBackticks(s, k+run, run); ce >= 0 {
				tb.WriteString(s[k : ce+run])
				k = ce + run
				continue
			}
			tb.WriteString(s[k : k+run])
			k += run
			continue
		}
		if c == '[' {
			bDepth++
			tb.WriteByte('[')
		} else if c == ']' {
			bDepth--
			if bDepth > 0 {
				tb.WriteByte(']')
			}
		} else {
			tb.WriteByte(c)
		}
		k++
	}
	if bDepth != 0 {
		return "", "", "", 0, true, false, false
	}
	rawText = tb.String()
	if !noParen && k < len(s) && s[k] == '(' {
		pDepth := 1
		m := k + 1
		var ab strings.Builder
		for m < len(s) && pDepth > 0 {
			c := s[m]
			if c == '\\' && m+1 < len(s) && (s[m+1] == ')' || s[m+1] == '(' || s[m+1] == '\\') {
				ab.WriteByte(s[m+1])
				m += 2
				continue
			}
			if c == '(' {
				pDepth++
				ab.WriteByte('(')
			} else if c == ')' {
				pDepth--
				if pDepth > 0 {
					ab.WriteByte(')')
				}
			} else {
				ab.WriteByte(c)
			}
			m++
		}
		if pDepth == 0 {
			args = ab.String()
			k = m
		} else {
			hitParenEOL = true
		}
	}
	return kind, rawText, args, k, false, hitParenEOL, true
}

func unescapeBrackets(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == ']' || s[i+1] == '[' || s[i+1] == '\\') {
			b.WriteByte(s[i+1])
			i += 2
		} else {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
