package syntax

import (
	"bytes"
	"crypto/sha256"
	"strconv"
	"strings"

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

// --- O(|meta|) Byte-0 Meta Scanner & O(n) Block-Only Scanner ------------

type MetaScanner struct{ hdr MetaHeader }

func ParseMetaOnly(src []byte) (*MetaHeader, bool) {
	var s MetaScanner
	return s.Scan(src)
}

func (s *MetaScanner) reset() {
	s.hdr.ID, s.hdr.Title, s.hdr.Created, s.hdr.Updated, s.hdr.EndByte = "", "", "", "", 0
	s.hdr.Tags, s.hdr.Extra, s.hdr.RawLines = s.hdr.Tags[:0], s.hdr.Extra[:0], s.hdr.RawLines[:0]
}

func (s *MetaScanner) Scan(src []byte) (*MetaHeader, bool) {
	s.reset()
	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		src = src[3:]
	}
	if len(src) == 0 {
		return nil, false
	}
	if c0 := src[0]; c0 != '/' && c0 != 0x7F && (c0 >= 0x20 || c0 == '\n' || c0 == '\t') {
		return nil, false
	}

	// Zero-copy fast path for clean LF /meta headers.
	if src[0] == '/' {
		nl := findNewline(src)
		if line0 := src[:nl]; isLineCleanValidUTF8(line0) {
			n, kind, args, ok := matchSlashOpen(line0)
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
				lEnd := pos + findNewline(src[pos:effLen])
				line := src[pos:lEnd]
				if !isLineCleanValidUTF8(line) {
					dirty = true
					break
				}
				if len(line) > 0 && line[0] == '/' && bareSlashLen(line) == n {
					s.hdr.EndByte = lEnd
					return &s.hdr, true
				}
				applyMetaLine(&s.hdr, string(line))
				pos = lEnd + 1
			}
			if !dirty {
				s.hdr.EndByte = effLen
				return &s.hdr, true
			}
			s.reset()
		}
	}

	clean, _, _, _ := sanitizeInBytes(src)
	lines := splitInLines(string(clean))
	if len(lines) == 0 {
		return nil, false
	}
	n, kind, args, ok := matchSlashOpen(lines[0].text)
	if !ok || kind != "meta" || args != "" {
		return nil, false
	}
	i := scanMetaLines(lines, 1, n, func(txt string) { applyMetaLine(&s.hdr, txt) })
	if i < len(lines) {
		s.hdr.EndByte = lines[i].end
	} else {
		s.hdr.EndByte = lines[len(lines)-1].end
	}
	return &s.hdr, true
}

func scanMetaLines(lines []inLineRec, from, n int, visit func(string)) int {
	i := from
	for i < len(lines) && bareSlashLen(lines[i].text) != n {
		if !isBlankSeq(lines[i].text) {
			visit(lines[i].text)
		}
		i++
	}
	return i
}

func applyMetaLine(m *MetaHeader, txt string) {
	if isBlankSeq(txt) {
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
				if t := trimSpaces(part); t != "" {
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

func ParseBlocksOnly(src []byte) *BlockIndex {
	clean, _, _, _ := sanitizeInBytes(src)
	lines := splitInLines(string(clean))
	idx := &BlockIndex{}
	if len(lines) == 0 {
		return idx
	}
	i := 0
	if n, kind, args, ok := matchSlashOpen(lines[0].text); ok && kind == "meta" && args == "" {
		var hdr MetaHeader
		j := scanMetaLines(lines, 1, n, func(txt string) { applyMetaLine(&hdr, txt) })
		if j < len(lines) {
			hdr.EndByte = lines[j].end
			j++
		} else {
			hdr.EndByte = lines[len(lines)-1].end
		}
		idx.Meta, i = &hdr, j
	}
	for i < len(lines) {
		ln := lines[i]
		if isBlankSeq(ln.text) {
			i++
			continue
		}
		switch {
		case ln.text[0] == '/' && func() bool { _, _, _, ok := matchSlashOpen(ln.text); return ok }():
			n, kind, _, _ := matchSlashOpen(ln.text)
			j := i + 1
			for j < len(lines) && bareSlashLen(lines[j].text) != n {
				j++
			}
			end := lines[len(lines)-1].end
			if j < len(lines) {
				end, j = lines[j].end, j+1
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: slashBlockDocKind(kind), Tag: kind, StartByte: ln.start, EndByte: end})
			i = j
		case strings.HasPrefix(ln.text, "/ "):
			j := i + 1
			for j < len(lines) && strings.HasPrefix(lines[j].text, "/ ") {
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Quote, StartByte: ln.start, EndByte: lines[j-1].end})
			i = j
		case func() bool { _, _, ok := matchHeading(ln.text); return ok }():
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Heading, StartByte: ln.start, EndByte: ln.end})
			i++
		case ln.text == "---":
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Divider, StartByte: ln.start, EndByte: ln.end})
			i++
		default:
			if style, _, _, _, ok := matchListMarker(ln.text); ok {
				j := i + 1
				for j < len(lines) {
					if isBlankSeq(lines[j].text) {
						if j+1 < len(lines) && (strings.HasPrefix(lines[j+1].text, "  ") || sameListStart(lines[j+1].text, style)) {
							j++
							continue
						}
						break
					}
					if strings.HasPrefix(lines[j].text, "  ") || sameListStart(lines[j].text, style) {
						j++
						continue
					}
					break
				}
				idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.List, StartByte: ln.start, EndByte: lines[j-1].end})
				i = j
				continue
			}
			j := i + 1
			for j < len(lines) && !isBlankSeq(lines[j].text) && !isBlockStarter(lines[j].text) {
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Paragraph, StartByte: ln.start, EndByte: lines[j-1].end})
			i = j
		}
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
	text       string
	start, end int
}

type inParser struct {
	codec   *IncCodec
	schema  *doc.Schema
	marks   *doc.Interner
	nextID  doc.ID
	sf      *doc.SourceFile
	bomOff  int
	canRaw  bool
	clean   string
	prov    map[doc.ID]doc.Provenance
	markLUT [8]*doc.MarkSet
	codeMS  *doc.MarkSet
	hasAnch bool
	hasTyp  bool
}

func (p *inParser) allocID() doc.ID { p.nextID++; return p.nextID }

func (p *inParser) proseMarkSet(mask uint8) *doc.MarkSet {
	if mask == 0 {
		return p.marks.Empty()
	}
	if ms := p.markLUT[mask]; ms != nil {
		return ms
	}
	var ms [3]doc.Mark
	n := 0
	if mask&inMaskEm != 0 {
		ms[n] = doc.Mark{Kind: profile.Emphasis}
		n++
	}
	if mask&inMaskStrong != 0 {
		ms[n] = doc.Mark{Kind: profile.Strong}
		n++
	}
	if mask&inMaskStrike != 0 {
		ms[n] = doc.Mark{Kind: profile.Strike}
		n++
	}
	res := p.marks.Intern(ms[:n])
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
	return &doc.SourceSlice{File: p.sf, Start: uint32(p.bomOff + start), End: uint32(p.bomOff + end)}
}

func (p *inParser) recordProv(id doc.ID, rawStart, rawEnd, leadStart, leadEnd int, origPrefix string, style doc.StyleToken) {
	if !p.canRaw {
		return
	}
	pr := doc.Provenance{Raw: p.slice(rawStart, rawEnd), OrigPrefix: origPrefix, Style: style}
	if leadEnd > leadStart {
		pr.LeadTrivia = p.slice(leadStart, leadEnd)
	}
	p.prov[id] = pr
}

func (p *inParser) makeAttrs(kind doc.Kind, fields ...doc.Field) doc.Attrs {
	return p.schema.Canonical(kind, doc.MakeAttrs(fields...))
}

func (p *inParser) newNode(kind doc.Kind, fields []doc.Field, slots ...doc.Slot) *doc.Node {
	return doc.NewNodeWithID(p.allocID(), kind, p.makeAttrs(kind, fields...), "", slots...)
}

func (p *inParser) withAnchor(fields []doc.Field, anchor string) []doc.Field {
	if p.hasAnch && anchor != "" {
		return append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	return fields
}

func (p *inParser) literalSlot(body string) doc.Slot {
	if body == "" {
		return doc.InlineSlot()
	}
	return doc.InlineSlot(doc.TextItem(body, p.marks.Empty()))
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
		sf = &doc.SourceFile{Bytes: rawCopy, Hash: sha256.Sum256(rawCopy), HasCRLF: hasCRLF, HasBOM: hasBOM}
	}
	p := &inParser{
		codec: c, schema: c.schema, marks: marks, sf: sf, bomOff: bomOff, canRaw: canRaw,
		clean: string(clean), hasAnch: c.caps.Has(vocab.CapBlockAnchors), hasTyp: c.caps.Has(vocab.CapMathTypst),
	}
	if canRaw {
		p.prov = make(map[doc.ID]doc.Provenance, max(len(clean)/64, 8))
	}
	rootID := p.allocID()
	var topBlocks []*doc.Node
	if len(p.clean) > 0 {
		lines := splitInLines(p.clean)
		pos, prevEnd := 0, 0
		if len(lines) > 0 && c.caps.Has(vocab.CapMeta) {
			if n, kind, args, ok := matchSlashOpen(lines[0].text); ok && kind == "meta" && args == "" {
				var metaNode *doc.Node
				metaNode, pos, prevEnd = p.parseMetaNode(lines, 0, n)
				topBlocks = append(topBlocks, metaNode)
			}
		}
		bodyBlocks, lastEnd := p.parseBlockSlice(lines, pos, len(lines), 0, 0, prevEnd)
		topBlocks = append(topBlocks, bodyBlocks...)
		prevEnd = max(prevEnd, lastEnd)
		if canRaw && prevEnd < len(p.clean) {
			p.prov[rootID] = doc.Provenance{TrailTrivia: p.slice(prevEnd, len(p.clean))}
		}
	}
	assignChildOrds(topBlocks)
	snap, err := doc.NewSnapshot(c.schema, marks, doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(topBlocks...)), uint64(p.nextID)+1)
	if err != nil {
		return nil, err
	}
	if canRaw {
		snap = snap.WithProvenance(sf, p.prov)
	}
	return snap, nil
}

func splitInLines(s string) []inLineRec {
	if s == "" {
		return nil
	}
	if s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	out := make([]inLineRec, 0, strings.Count(s, "\n")+1)
	for start := 0; start <= len(s); {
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
	i := scanMetaLines(lines, startIdx+1, n, func(txt string) {
		k, v, ok := matchHeaderKV(txt)
		if !ok {
			k, v = "", txt
		}
		records = append(records, doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text(k)},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(v)},
		))
	})
	endByte, next := lines[len(lines)-1].end, i
	if i < len(lines) {
		endByte, next = lines[i].end, i+1
	}
	node := p.newNode(profile.Meta, []doc.Field{{Num: profile.FieldMetaEntries, Value: doc.List(records...)}})
	p.recordProv(node.ID(), lines[startIdx].start, endByte, 0, lines[startIdx].start, "", doc.StyleToken{FenceLen: uint8(min(n, 255))})
	return node, next, endByte
}

func (p *inParser) parseBlockSlice(lines []inLineRec, from, to, indentCols, depth, prevEnd int) ([]*doc.Node, int) {
	var blocks []*doc.Node
	curPrevEnd, indentStr := prevEnd, spacesOf(indentCols)
	for i := from; i < to; {
		if isBlankSeq(lines[i].text) {
			i++
			continue
		}
		leadStart, leadEnd := curPrevEnd, lines[i].start
		line := stripIndent(lines[i].text, indentCols)
		var node *doc.Node
		var next, endByte int
		switch {
		case depth >= maxInNestingDepth:
			node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
		case line != "" && line[0] == '/' && func() bool { _, _, _, ok := matchSlashOpen(line); return ok }():
			n, kind, args, _ := matchSlashOpen(line)
			node, next, endByte = p.parseSlashBlock(lines, i, to, indentCols, indentStr, depth, n, kind, args, leadStart, leadEnd)
		case strings.HasPrefix(line, "/ "):
			node, next, endByte = p.parseCompactQuote(lines, i, to, indentCols, indentStr, depth, leadStart, leadEnd)
		case func() bool { _, _, ok := matchHeading(line); return ok }():
			level, content, _ := matchHeading(line)
			text, anchor := stripTrailingAnchor(content)
			fields := p.withAnchor([]doc.Field{{Num: profile.FieldLevel, Value: doc.Int(int64(level))}}, anchor)
			node = p.newNode(profile.Heading, fields, doc.InlineSlot(p.parseInline(text, true)...))
			p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantHeadingATX, Delim: '='})
			next, endByte = i+1, lines[i].end
		case line == "---":
			node = p.newNode(profile.Divider, nil)
			p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '-'})
			next, endByte = i+1, lines[i].end
		default:
			if style, start, _, _, ok := matchListMarker(line); ok {
				node, next, endByte = p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
			} else {
				node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
			}
		}
		blocks = append(blocks, node)
		curPrevEnd, i = endByte, next
	}
	return blocks, curPrevEnd
}

func (p *inParser) parseParagraph(lines []inLineRec, startIdx, to, indentCols int, indentStr string, leadStart, leadEnd int) (*doc.Node, int, int) {
	var parts []string
	i := startIdx
	for i < to && !isBlankSeq(lines[i].text) && (indentCols == 0 || countLeadingSpaces(lines[i].text) >= indentCols) {
		line := stripIndent(lines[i].text, indentCols)
		if i > startIdx && isBlockStarter(line) {
			break
		}
		parts = append(parts, line)
		i++
	}
	var anchor string
	parts[len(parts)-1], anchor = stripTrailingAnchor(parts[len(parts)-1])
	endByte := lines[i-1].end
	node := p.newNode(profile.Paragraph, p.withAnchor(nil, anchor), doc.InlineSlot(p.parseInlineLines(parts)...))
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseCompactQuote(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, leadStart, leadEnd int) (*doc.Node, int, int) {
	var inner []inLineRec
	i := startIdx
	for i < to && !isBlankSeq(lines[i].text) && (indentCols == 0 || countLeadingSpaces(lines[i].text) >= indentCols) {
		line := stripIndent(lines[i].text, indentCols)
		if !strings.HasPrefix(line, "/ ") {
			break
		}
		inner = append(inner, inLineRec{text: line[2:], start: lines[i].start + indentCols + 2, end: lines[i].end})
		i++
	}
	savedRaw := p.canRaw
	p.canRaw = false
	children, _ := p.parseBlockSlice(inner, 0, len(inner), 0, depth+1, 0)
	p.canRaw = savedRaw
	assignChildOrds(children)
	endByte := lines[i-1].end
	node := p.newNode(profile.Quote, nil, doc.BlockSlot(children...))
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantQuoteCompact})
	return node, i, endByte
}

func (p *inParser) parseList(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth int, style profile.ListStyle, start, leadStart, leadEnd int) (*doc.Node, int, int) {
	listID := p.allocID()
	var items []*doc.Node
	i, itemPrevEnd := startIdx, lines[startIdx].start
	for i < to {
		sawBlank, j := false, i
		for j < to && isBlankSeq(lines[j].text) {
			sawBlank, j = true, j+1
		}
		if j >= to || countLeadingSpaces(lines[j].text)/2 != indentCols/2 {
			break
		}
		st, _, task, explicit, ok := matchListMarker(stripIndent(lines[j].text, indentCols))
		if !ok || st != style || (i > startIdx && sawBlank && explicit) {
			break
		}
		var item *doc.Node
		var itemEnd int
		item, i, itemEnd = p.parseListItem(lines, j, to, indentCols, indentStr, depth, task, itemPrevEnd, lines[j].start)
		items = append(items, item)
		itemPrevEnd = itemEnd
	}
	assignChildOrds(items)
	node := doc.NewNodeWithID(listID, profile.List, p.makeAttrs(profile.List,
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
		doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
	), "", doc.BlockSlot(items...))
	p.recordProv(listID, lines[startIdx].start, itemPrevEnd, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: uint8(style)})
	return node, i, itemPrevEnd
}

func (p *inParser) parseListItem(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth int, task profile.Task, leadStart, leadEnd int) (*doc.Node, int, int) {
	firstLine := stripIndent(lines[startIdx].text, indentCols)
	headLines := []string{firstLine[listMarkerLen(firstLine):]}
	childIndent, i := indentCols+2, startIdx+1
	for i < to && !isBlankSeq(lines[i].text) && countLeadingSpaces(lines[i].text) >= childIndent {
		sub := stripIndent(lines[i].text, childIndent)
		if isBlockStarter(sub) {
			break
		}
		headLines = append(headLines, sub)
		i++
	}
	childStart, lastNonBlank := i, i-1
	for i < to {
		if isBlankSeq(lines[i].text) {
			i++
			continue
		}
		if countLeadingSpaces(lines[i].text) < childIndent {
			break
		}
		if n, _, _, ok := matchSlashOpen(stripIndent(lines[i].text, childIndent)); ok {
			i++
			for i < to {
				if countLeadingSpaces(lines[i].text) >= childIndent && bareSlashLen(stripIndent(lines[i].text, childIndent)) == n {
					lastNonBlank, i = i, i+1
					break
				}
				if !isBlankSeq(lines[i].text) {
					lastNonBlank = i
				}
				i++
			}
			continue
		}
		lastNonBlank, i = i, i+1
	}
	var children []*doc.Node
	if lastNonBlank >= childStart {
		children, _ = p.parseBlockSlice(lines, childStart, lastNonBlank+1, childIndent, depth+1, lines[childStart-1].end)
		i = lastNonBlank + 1
	} else {
		i = childStart
	}
	var anchor string
	headLines[len(headLines)-1], anchor = stripTrailingAnchor(headLines[len(headLines)-1])
	assignChildOrds(children)
	endByte := lines[startIdx].end
	if i > startIdx {
		endByte = lines[i-1].end
	}
	fields := p.withAnchor([]doc.Field{{Num: profile.FieldTask, Value: doc.Int(int64(task))}}, anchor)
	node := p.newNode(profile.Item, fields, doc.InlineSlot(p.parseInlineLines(headLines)...), doc.BlockSlot(children...))
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseSlashBlock(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, n int, kind, args string, leadStart, leadEnd int) (*doc.Node, int, int) {
	i := startIdx + 1
	for i < to {
		if countLeadingSpaces(lines[i].text) >= indentCols && bareSlashLen(stripIndent(lines[i].text, indentCols)) == n {
			break
		}
		i++
	}
	bodyFrom, bodyTo := startIdx+1, i
	endByte, next := lines[startIdx].end, i
	if i < to {
		endByte, next = lines[i].end, i+1
	} else if bodyTo > bodyFrom {
		endByte = lines[bodyTo-1].end
	}

	style := doc.StyleToken{Delim: '/', FenceLen: uint8(min(n, 255))}
	var node *doc.Node
	switch kind {
	case "code":
		info, anchor := stripTrailingAnchor(args)
		fields := p.withAnchor([]doc.Field{{Num: profile.FieldInfo, Value: doc.Text(unescapeLiteralArgs(trimSpaces(info)))}}, anchor)
		node = p.newNode(profile.Code, fields, p.literalSlot(joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)))
		style.Variant = variantCodeFenced
	case "math":
		info, anchor := stripTrailingAnchor(args)
		dialect := profile.DialectTeX
		if strings.ToLower(unescapeLiteralArgs(trimSpaces(info))) == "typst" && p.hasTyp {
			dialect = profile.DialectTypst
		}
		fields := p.withAnchor([]doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))}}, anchor)
		node = p.newNode(profile.Math, fields, p.literalSlot(joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)))
	case "raw":
		info, anchor := stripTrailingAnchor(args)
		fields := p.withAnchor([]doc.Field{
			{Num: profile.FieldFlavor, Value: doc.Text("raw")},
			{Num: profile.FieldInfo, Value: doc.Text(unescapeLiteralArgs(trimSpaces(info)))},
		}, anchor)
		node = p.newNode(profile.OpaqueBlock, fields, p.literalSlot(joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)))
	case "ref":
		node = p.newNode(profile.OpaqueBlock, []doc.Field{{Num: profile.FieldFlavor, Value: doc.Text("ref")}}, p.literalSlot(joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)))
	default:
		if rule := p.codec.blocks[kind]; rule != nil && rule.Parse != nil {
			headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
			if custom, err := rule.Parse(args, headers, joinStrippedLines(lines[remFrom:bodyTo], indentCols), p.schema, p.marks, p.allocID); err == nil && custom != nil {
				node = custom
			}
		}
		if node == nil {
			switch kind {
			case "divider":
				headers, _ := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
				node = p.newNode(profile.Divider, p.headerAnchorField(nil, headers))
			case "figure":
				headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
				node = p.parseFigureNode(args, headers, lines[remFrom:bodyTo], indentCols)
			case "table":
				headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
				node = p.parseTableNode(headers, lines[remFrom:bodyTo], indentCols)
			case "quote":
				headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
				node = p.parseContainerSlash(profile.Quote, p.headerAnchorField(nil, headers), lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
				style.Variant = variantQuoteSlash
			case "comment", "scratch":
				if p.codec.caps.Has(vocab.CapWritingOnly) {
					headers, remFrom := parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
					fields := p.headerAnchorField([]doc.Field{{Num: profile.FieldFlavor, Value: doc.Text(kind)}}, headers)
					for _, kv := range headers {
						if kv.Key == "author" {
							fields = append(fields, doc.Field{Num: profile.FieldAuthor, Value: doc.Text(kv.Value)})
						}
					}
					node = p.parseContainerSlash(profile.Comment, fields, lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
				}
			}
		}
		if node == nil {
			node = p.newNode(profile.OpaqueBlock, []doc.Field{
				{Num: profile.FieldFlavor, Value: doc.Text(kind)},
				{Num: profile.FieldInfo, Value: doc.Text(args)},
			}, p.literalSlot(joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)))
		}
	}
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, style)
	return node, next, endByte
}

func (p *inParser) headerAnchorField(fields []doc.Field, headers []KV) []doc.Field {
	for _, kv := range headers {
		if kv.Key == "id" && isValidAnchor(kv.Value) && p.hasAnch {
			fields = append(fields, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(kv.Value)})
		}
	}
	return fields
}

func (p *inParser) parseContainerSlash(kind doc.Kind, fields []doc.Field, lines []inLineRec, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth int) *doc.Node {
	prevChildEnd := lines[startIdx].end
	if remFrom > bodyFrom {
		prevChildEnd = lines[remFrom-1].end
	}
	children, _ := p.parseBlockSlice(lines, remFrom, bodyTo, indentCols, depth+1, prevChildEnd)
	assignChildOrds(children)
	return p.newNode(kind, fields, doc.BlockSlot(children...))
}

func parseSlashHeaders(lines []inLineRec, from, to, indentCols int) ([]KV, int) {
	var headers []KV
	i := from
	for i < to {
		k, v, ok := matchHeaderKV(stripIndent(lines[i].text, indentCols))
		if !ok {
			break
		}
		headers = append(headers, KV{Key: k, Value: v})
		i++
	}
	if i < to && isBlankSeq(lines[i].text) {
		i++
	}
	return headers, i
}

func (p *inParser) parseFigureNode(args string, headers []KV, rem []inLineRec, indentCols int) *doc.Node {
	media, align, span, width, height, anchor := trimSpaces(args), profile.AlignCenter, 0, 0, 0, ""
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
			if v, err := strconv.Atoi(trimSpaces(kv.Value)); err == nil && v >= 0 && v <= profile.SpanFull {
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
		if t := stripIndent(ln.text, indentCols); !isBlankSeq(t) {
			caption = p.parseInline(t, true)
			break
		}
	}
	fields := p.withAnchor([]doc.Field{
		{Num: profile.FieldMedia, Value: doc.Text(media)},
		{Num: profile.FieldAlign, Value: doc.Int(int64(align))},
		{Num: profile.FieldSpan, Value: doc.Int(int64(span))},
		{Num: profile.FieldWidth, Value: doc.Int(int64(width))},
		{Num: profile.FieldHeight, Value: doc.Int(int64(height))},
	}, anchor)
	return p.newNode(profile.Figure, fields, doc.InlineSlot(caption...))
}

type tableColSpec struct {
	align profile.Align
	width int
	fit   bool
}

func (p *inParser) parseTableNode(headers []KV, rem []inLineRec, indentCols int) *doc.Node {
	hasHeader, anchor := true, ""
	var cols []tableColSpec
	for _, kv := range headers {
		switch kv.Key {
		case "id":
			if isValidAnchor(kv.Value) {
				anchor = kv.Value
			}
		case "header":
			if v := trimSpaces(kv.Value); v == "false" {
				hasHeader = false
			} else if v == "true" {
				hasHeader = true
			}
		case "columns":
			cols = parseColumnSpecs(kv.Value)
		}
	}
	var rawRows [][]string
	for _, ln := range rem {
		t := stripIndent(ln.text, indentCols)
		if isBlankSeq(t) {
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
				prev = append(prev, make([]string, len(cells)-len(prev))...)
				rawRows[len(rawRows)-1] = prev
			}
			for j, c := range cells {
				if c == `\` {
					prev[j] += "\n"
				} else if c != "" {
					prev[j] += "\n" + c
				}
			}
		} else if strings.HasPrefix(t, "|") {
			rawRows = append(rawRows, splitTableCells(t[1:]))
		} else {
			rawRows = append(rawRows, []string{t})
		}
	}
	colCount := len(cols)
	for _, r := range rawRows {
		colCount = max(colCount, len(r))
	}
	colCount = max(colCount, 1)
	if len(cols) < colCount {
		cols = append(cols, make([]tableColSpec, colCount-len(cols))...)
	}
	colRecords := make([]doc.Attrs, colCount)
	for i, c := range cols {
		var cf [3]doc.Field
		n := 0
		if c.align != profile.AlignStart {
			cf[n] = doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(c.align))}
			n++
		}
		if c.width > 0 {
			cf[n] = doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(int64(c.width))}
			n++
		}
		if c.fit {
			cf[n] = doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)}
			n++
		}
		colRecords[i] = doc.MakeAttrs(cf[:n]...)
	}
	rowNodes := make([]*doc.Node, len(rawRows))
	for i, r := range rawRows {
		cellNodes := make([]*doc.Node, colCount)
		for j := range colCount {
			var items []doc.Item
			if j < len(r) && r[j] != "" {
				items = p.parseInlineLines(strings.Split(r[j], "\n"))
			}
			cellNodes[j] = doc.NewNodeWithID(p.allocID(), profile.Cell, doc.Attrs{}, "", doc.InlineSlot(items...))
		}
		assignChildOrds(cellNodes)
		rowNodes[i] = doc.NewNodeWithID(p.allocID(), profile.Row, doc.Attrs{}, "", doc.BlockSlot(cellNodes...))
	}
	assignChildOrds(rowNodes)
	fields := p.withAnchor([]doc.Field{
		{Num: profile.FieldColumns, Value: doc.List(colRecords...)},
		{Num: profile.FieldHeader, Value: doc.Bool(hasHeader)},
	}, anchor)
	return p.newNode(profile.Table, fields, doc.BlockSlot(rowNodes...))
}

func parseAlignVal(s string) (profile.Align, bool) {
	switch trimSpaces(s) {
	case "start":
		return profile.AlignStart, true
	case "center":
		return profile.AlignCenter, true
	case "end":
		return profile.AlignEnd, true
	}
	return profile.AlignStart, false
}

func parseSizeVal(s string) (int, int, bool) {
	s = trimSpaces(s)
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
			col.align, idx = a, 1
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
		i += swarNextInTableTriggerStr(s[i:])
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '\\':
			i = min(i+2, len(s))
		case '`':
			run := countRun(s, i, '`')
			if end := findClosingBackticks(s, i+run, run); end >= 0 {
				i = end + run
			} else {
				i += run
			}
		case '$':
			if run := countRun(s, i, '$'); run > 1 {
				i += run
			} else if end, _, ok := findClosingDollar(s, i); ok {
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
	kind              inTokKind
	text, linkDest    string
	node              *doc.Node
	linkKids          []doc.Item
	delim             inDelimKind
	canOpen, canClose bool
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
	var failBacktick map[int]bool
	var noDollar, noBracket, noCloseParen, noExt, noExtParen bool
	var toks []inTok
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			toks = append(toks, inTok{kind: inTokText, text: lit.String()})
			lit.Reset()
		}
	}

	for i, n := 0, len(line); i < n; {
		if off := swarNextInInlineTriggerStr(line[i:]); off > 0 {
			lit.WriteString(line[i : i+off])
			i += off
			if i >= n {
				break
			}
		}
		switch c := line[i]; c {
		case '\\':
			if i+1 < n && inCharTable[line[i+1]]&chInEscape != 0 {
				lit.WriteByte(line[i+1])
				i += 2
			} else {
				lit.WriteByte('\\')
				i++
			}
		case '`':
			run := countRun(line, i, '`')
			end := -1
			if failBacktick == nil || !failBacktick[run] {
				end = findClosingBackticks(line, i+run, run)
			}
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
			run := countRun(line, i, '$')
			if noDollar || run > 1 {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(line, i)
			if !ok {
				noDollar = noDollar || scannedEOL
				lit.WriteByte('$')
				i++
				continue
			}
			flushLit()
			toks = append(toks, inTok{kind: inTokNode, node: p.newFormulaNode(profile.DialectTeX, line[i+1:end])})
			i = end + 1
		case '*':
			run := countRun(line, i, '*')
			canOpen, canClose := i+run < n && !startsWithSpaceSeq(line[i+run:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run > 3 || (!canOpen && !canClose) {
				lit.WriteString(line[i : i+run])
				i += run
				continue
			}
			flushLit()
			toks = append(toks, inTok{kind: inTokDelim, delim: inDelimKind(run), text: line[i : i+run], canOpen: canOpen, canClose: canClose})
			i += run
		case '+':
			run := countRun(line, i, '+')
			blocked := i > 0 && i+2 < n && inCharTable[line[i-1]]&chInAlnum != 0 && inCharTable[line[i+2]]&chInAlnum != 0
			canOpen, canClose := i+2 < n && !startsWithSpaceSeq(line[i+2:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run != 2 || blocked || (!canOpen && !canClose) {
				lit.WriteString(line[i : i+run])
				i += run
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
				noBracket = noBracket || !foundClose
				noCloseParen = noCloseParen || hitParenEOL
				lit.WriteByte('[')
				i++
				continue
			}
			kids := p.parseInline(label, false)
			hasText := false
			for _, k := range kids {
				if k.Node == nil && k.Text != "" {
					hasText = true
					break
				}
			}
			if !hasText {
				lit.WriteString(line[i:end])
			} else {
				flushLit()
				toks = append(toks, inTok{kind: inTokLink, linkDest: dest, linkKids: kids})
			}
			i = end
		case '/':
			if noExt {
				lit.WriteByte('/')
				i++
				continue
			}
			extKind, rawText, args, end, hitEOL, hitParenEOL, ok := scanInlineExt(line, i, noExtParen)
			noExtParen = noExtParen || hitParenEOL
			if !ok {
				noExt = noExt || hitEOL
				lit.WriteByte('/')
				i++
				continue
			}
			if node, built := p.buildInlineExtNode(extKind, rawText, args); built {
				flushLit()
				toks = append(toks, inTok{kind: inTokNode, node: node})
			} else {
				lit.WriteString(line[i:end])
			}
			i = end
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
	return p.newNode(profile.Formula, []doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))}}, p.literalSlot(src))
}

func (p *inParser) buildInlineExtNode(kind, rawText, args string) (*doc.Node, bool) {
	if kind == "math" {
		dialect := profile.DialectTeX
		if strings.ToLower(trimSpaces(args)) == "typst" && p.hasTyp {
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
			text = unescapePair(rawText, '[', ']')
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
	} else if unesc := unescapePair(rawText, '[', ']'); unesc != "" {
		slotItems = []doc.Item{doc.TextItem(unesc, p.marks.Empty())}
	}
	return p.newNode(profile.ExtInline, []doc.Field{
		{Num: profile.FieldFlavor, Value: doc.Text(kind)},
		{Num: profile.FieldArgs, Value: doc.Text(args)},
	}, doc.InlineSlot(slotItems...)), true
}

func (p *inParser) resolveInMarks(toks []inTok) []doc.Item {
	if len(toks) == 0 {
		return nil
	}
	type markSpan struct {
		from, to int
		bit      int
	}
	var spans []markSpan
	used := make([]bool, len(toks))
	leftover := make([]string, len(toks))
	open := [3]int{-1, -1, -1} // 0=em, 1=strong, 2=strike

	closeSlot := func(bit, closeIdx int) bool {
		if open[bit] < 0 || open[bit]+1 >= closeIdx {
			return false
		}
		spans = append(spans, markSpan{open[bit] + 1, closeIdx, bit})
		used[open[bit]], used[closeIdx], open[bit] = true, true, -1
		return true
	}

	for i, tk := range toks {
		if tk.kind != inTokDelim {
			continue
		}
		switch tk.delim {
		case inDelimStar1, inDelimStar2, inDelimPlus2:
			bit := 0
			if tk.delim == inDelimStar2 {
				bit = 1
			} else if tk.delim == inDelimPlus2 {
				bit = 2
			}
			if tk.canClose && closeSlot(bit, i) {
				continue
			}
			if tk.canOpen && open[bit] < 0 {
				open[bit] = i
			}
		case inDelimStar3:
			if tk.canClose {
				canEm, canStrong := open[0] >= 0 && open[0]+1 < i, open[1] >= 0 && open[1]+1 < i
				switch {
				case canEm && canStrong:
					closeSlot(0, i)
					closeSlot(1, i)
					continue
				case canStrong:
					closeSlot(1, i)
					if tk.canOpen && open[0] < 0 {
						open[0] = i
					} else {
						leftover[i] = "*"
					}
					continue
				case canEm:
					closeSlot(0, i)
					if tk.canOpen && open[1] < 0 {
						open[1] = i
					} else {
						leftover[i] = "**"
					}
					continue
				}
			}
			if tk.canOpen {
				if open[1] < 0 && open[0] < 0 {
					open[1], open[0] = i, i
				} else if open[1] < 0 {
					open[1], leftover[i] = i, "*"
				} else if open[0] < 0 {
					open[0], leftover[i] = i, "**"
				}
			}
		}
	}
	if open[0] >= 0 && used[open[0]] {
		leftover[open[0]] = "*"
	}
	if open[1] >= 0 && used[open[1]] {
		leftover[open[1]] = "**"
	}

	var delta [3][]int
	if len(spans) > 0 {
		for k := range 3 {
			delta[k] = make([]int, len(toks)+1)
		}
		for _, sp := range spans {
			delta[sp.bit][sp.from]++
			delta[sp.bit][sp.to]--
		}
	}
	var counts [3]int
	out := make([]doc.Item, 0, len(toks))
	for i, tk := range toks {
		var active uint8
		if len(spans) > 0 {
			for k := range 3 {
				counts[k] += delta[k][i]
				if counts[k] > 0 {
					active |= 1 << k
				}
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
			linkMark := doc.Mark{Kind: profile.Link, Attrs: makeLinkAttrs(tk.linkDest, "", profile.LinkInline, "")}
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				ms := kid.Marks
				if ms == nil {
					ms = p.marks.Empty()
				}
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
				out = append(out, doc.TextItem(kid.Text, ms.With(linkMark)))
			}
		}
	}
	return coalesceDocItems(out)
}

// --- Lexical Helpers (§2.2, §4.1, §4.8, §5) -----------------------------

func isKeyChar(c byte) bool          { return inCharTable[c]&chInKey != 0 }
func isLowerAlpha(c byte) bool       { return c >= 'a' && c <= 'z' }
func trimASCIISpace(s string) string { return trimSpaces(s) }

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
	rest := line[j:]
	if strings.HasPrefix(rest, " = ") {
		return line[1:j], rest[3:], true
	}
	if rest == " =" {
		return line[1:j], "", true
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

func matchTaskSuffix(line string, idx int) (profile.Task, bool) {
	if idx >= len(line) {
		return 0, false
	}
	if line[idx] == ' ' {
		return profile.NoTask, true
	}
	if idx+1 < len(line) && line[idx+1] == ' ' {
		if line[idx] == '-' {
			return profile.TaskOpen, true
		}
		if line[idx] == '+' {
			return profile.TaskDone, true
		}
	}
	return 0, false
}

func matchListMarker(line string) (style profile.ListStyle, start int, task profile.Task, explicitStart bool, ok bool) {
	if len(line) < 2 {
		return 0, 0, 0, false, false
	}
	switch line[0] {
	case '-':
		if t, ok := matchTaskSuffix(line, 1); ok {
			return profile.Bullet, 1, t, false, true
		}
	case '+':
		if t, ok := matchTaskSuffix(line, 1); ok {
			return profile.Ordered, 1, t, false, true
		}
		j := 1
		for j < len(line) && j <= 10 && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		if digits := j - 1; digits >= 1 && digits <= 9 {
			if val, err := strconv.Atoi(line[1:j]); err == nil {
				if t, ok := matchTaskSuffix(line, j); ok {
					return profile.Ordered, val, t, true, true
				}
			}
		}
	}
	return 0, 0, 0, false, false
}

func listMarkerLen(line string) int {
	j := 1
	if line[0] == '+' {
		for j < len(line) && line[j] >= '0' && line[j] <= '9' {
			j++
		}
	}
	if j < len(line) && (line[j] == '-' || line[j] == '+') {
		j++
	}
	return j + 1
}

func isBlockStarter(line string) bool {
	if strings.HasPrefix(line, "/ ") || line == "---" {
		return true
	}
	if _, _, _, ok := matchSlashOpen(line); ok {
		return true
	}
	if _, _, ok := matchHeading(line); ok {
		return true
	}
	_, _, _, _, ok := matchListMarker(line)
	return ok
}

func unescapePair(s string, a, b byte) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == a || s[i+1] == b || s[i+1] == '\\') {
			out.WriteByte(s[i+1])
			i += 2
		} else {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

func unescapeLiteralArgs(s string) string { return unescapePair(s, '^', '^') }

func isValidAnchor(s string) bool {
	if len(s) < 2 || len(s) > 32 || !isLowerAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if inCharTable[s[i]]&chInKind == 0 {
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
	if idx := strings.LastIndexByte(line, '^'); idx > 0 && line[idx-1] == ' ' && isValidAnchor(line[idx+1:]) {
		return line[:idx-1], line[idx+1:]
	}
	return line, ""
}

func hasNonSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			return true
		}
	}
	return false
}

// scanBalancedParens scans a balanced (...) group starting at s[start] (after '(').
func scanBalancedParens(s string, start int, forbidSpace bool) (val string, end int, hitSpace, ok bool) {
	depth, j := 1, start
	var b strings.Builder
	for j < len(s) && depth > 0 {
		c := s[j]
		if forbidSpace && (c == ' ' || c == '\t') {
			return "", 0, true, false
		}
		if c == '\\' && j+1 < len(s) && (s[j+1] == '(' || s[j+1] == ')' || s[j+1] == '\\') {
			b.WriteByte(s[j+1])
			j += 2
			continue
		}
		if c == '(' {
			depth++
			b.WriteByte('(')
		} else if c == ')' {
			depth--
			if depth > 0 {
				b.WriteByte(')')
			}
		} else {
			b.WriteByte(c)
		}
		j++
	}
	if depth != 0 {
		return "", 0, false, false
	}
	return b.String(), j, false, true
}

func matchInLink(s string, start int) (label, dest string, end int, foundClose, hitParenEOL, ok bool) {
	depth, i := 1, start+1
	for i < len(s) && depth > 0 {
		switch s[i] {
		case '\\':
			i = min(i+2, len(s))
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
	if i >= len(s) || s[i] != '(' {
		return "", "", 0, true, false, false
	}
	label = s[start+1 : i-1]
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
		if j >= len(s) || j+1 >= len(s) || s[j+1] != ')' {
			return "", "", 0, true, j+1 >= len(s), false
		}
		return label, db.String(), j + 2, true, false, true
	}
	dest, end, hitSpace, ok := scanBalancedParens(s, i, true)
	if !ok {
		return "", "", 0, true, !hitSpace, false
	}
	return label, dest, end, true, false, true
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
	for j < len(s) && inCharTable[s[j]]&chInKind != 0 {
		j++
	}
	if j-(start+1) > 32 || j >= len(s) || s[j] != '[' {
		return "", "", "", 0, false, false, false
	}
	kind = s[start+1 : j]
	bDepth, k := 1, j+1
	var tb strings.Builder
	for k < len(s) && bDepth > 0 {
		c := s[k]
		if c == '\\' && k+1 < len(s) && (s[k+1] == ']' || s[k+1] == '[' || s[k+1] == '\\') {
			if kind != "math" {
				tb.WriteByte('\\')
			}
			tb.WriteByte(s[k+1])
			k += 2
			continue
		}
		if kind != "math" && c == '`' {
			run := countRun(s, k, '`')
			if ce := findClosingBackticks(s, k+run, run); ce >= 0 {
				tb.WriteString(s[k : ce+run])
				k = ce + run
			} else {
				tb.WriteString(s[k : k+run])
				k += run
			}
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
	if !noParen && k < len(s) && s[k] == '(' {
		if a, m, _, ok := scanBalancedParens(s, k+1, false); ok {
			args, k = a, m
		} else {
			hitParenEOL = true
		}
	}
	return kind, tb.String(), args, k, false, hitParenEOL, true
}
