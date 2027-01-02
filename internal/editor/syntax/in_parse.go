package syntax

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"
	"sync"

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
	inCharTable['_'], inCharTable['-'], inCharTable['.'] = chInKind|chInKey, chInKind|chInKey|chInEscape, chInKey
}

// --- Full .in v1 Snapshot + Provenance Parser ---------------------------

type inLineRec struct {
	start, end int
}

type inMarkSpan struct {
	from, to int
	bit      int
}

type inLinkCacheKey struct {
	base *doc.MarkSet
	dest string
}

type inParserState struct {
	codec                                   *IncCodec
	schema                                  *doc.Schema
	attrs                                   *codecAttrCache
	marks                                   *doc.Interner
	emptyMS, codeMS                         *doc.MarkSet
	b                                       *doc.Builder
	nextID                                  doc.ID
	sf                                      *doc.SourceFile
	bomOff                                  int
	canRaw, inQuote                         bool
	hasAnch, hasTyp, hasGFM, hasExt, hasWrt bool
	clean                                   string
	markLUT                                 [8]*doc.MarkSet
	lastCodeInfo                            string
	lastCodeAttr                            doc.Attrs
	hasLastCode                             bool
	lastTableColsRaw                        string
	lastTableColCount                       int
	lastTableHasHeader, hasLastTable        bool
	lastTableAttr                           doc.Attrs
}

type inParser struct {
	inParserState

	// Small bounded cache for link MarkSets to avoid repeated Intern calls on shared URLs.
	linkMSCache map[inLinkCacheKey]*doc.MarkSet

	// Reusable scratch buffers (safe across recursion via watermarks or leaf-only use).
	linesBuf                []inLineRec
	nodeBuf                 []*doc.Node
	lineParts, contCellsBuf []string
	headersBuf              []KV
	colSpecsBuf             []tableColSpec
	colRecsBuf              []doc.Attrs
	tableRowPool            [][]string
	outItems, extItemBuf    []doc.Item
	linkKidsBuf             []doc.Item
	tokBuf                  []inTok
	markSpans               []inMarkSpan
	markUsed                []bool
	markLeftover            []string
	markDelta               []int
}

var inParserPool = sync.Pool{
	New: func() any { return new(inParser) },
}

func releaseInParser(p *inParser) {
	p.inParserState = inParserState{}
	p.linkMSCache = resetMap(p.linkMSCache, 256)
	p.linesBuf = resetSlice(p.linesBuf, 131072)
	p.nodeBuf = clearResetSlice(p.nodeBuf, 32768)
	p.lineParts = clearResetSlice(p.lineParts, 1024)
	p.headersBuf = clearResetSlice(p.headersBuf, 256)
	p.colSpecsBuf = resetSlice(p.colSpecsBuf, 256)
	p.colRecsBuf = clearResetSlice(p.colRecsBuf, 256)
	if len(p.tableRowPool) > 128 {
		p.tableRowPool = nil
	} else {
		for i, row := range p.tableRowPool {
			p.tableRowPool[i] = clearResetSlice(row, 64)
		}
	}
	p.contCellsBuf = clearResetSlice(p.contCellsBuf, 64)
	p.outItems = clearResetSlice(p.outItems, 4096)
	p.extItemBuf = clearResetSlice(p.extItemBuf, 1024)
	p.tokBuf = clearResetSlice(p.tokBuf, 4096)
	p.linkKidsBuf = clearResetSlice(p.linkKidsBuf, 1024)
	p.markSpans = resetSlice(p.markSpans, 1024)
	p.markUsed = resetSlice(p.markUsed, 4096)
	p.markLeftover = clearResetSlice(p.markLeftover, 4096)
	p.markDelta = resetSlice(p.markDelta, 16384)
	inParserPool.Put(p)
}

func (p *inParser) allocID() doc.ID { p.nextID++; return p.nextID }

func (p *inParser) proseMarkSet(mask uint8) *doc.MarkSet {
	if mask == 0 {
		return p.emptyMS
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

func (p *inParser) codeMarkSet() *doc.MarkSet { return internCodeMark(p.marks, &p.codeMS) }

func (p *inParser) linkMarkSet(base *doc.MarkSet, dest string) *doc.MarkSet {
	key := inLinkCacheKey{base: base, dest: dest}
	if ms, ok := p.linkMSCache[key]; ok {
		return ms
	}
	var attrs doc.Attrs
	if dest != "" {
		attrs = p.b.MakeAttrs(doc.Field{Num: profile.FieldURL, Value: doc.Text(dest)})
	}
	ms := base.With(doc.Mark{Kind: profile.Link, Attrs: attrs})
	if len(p.linkMSCache) < 256 {
		if p.linkMSCache == nil {
			p.linkMSCache = make(map[inLinkCacheKey]*doc.MarkSet, 16)
		}
		p.linkMSCache[key] = ms
	}
	return ms
}

func (p *inParser) slice(start, end int) doc.SourceSlice {
	if !p.canRaw || p.sf == nil || start < 0 || end < start || p.bomOff+end > len(p.sf.Bytes) {
		return doc.SourceSlice{}
	}
	return doc.SourceSlice{File: p.sf, Start: uint32(p.bomOff + start), End: uint32(p.bomOff + end)}
}

func (p *inParser) recordProv(id doc.ID, rawStart, rawEnd, leadStart, leadEnd int, origPrefix string, style doc.StyleToken) {
	if !p.canRaw {
		return
	}
	pr := doc.Provenance{Raw: p.slice(rawStart, rawEnd), OrigPrefix: origPrefix, Style: style}
	if leadEnd > leadStart {
		pr.LeadTrivia = p.slice(leadStart, leadEnd)
	}
	p.b.AddProv(id, pr)
}

func (p *inParser) anchorAttr(kind doc.Kind, anchor string) doc.Attrs {
	if !p.hasAnch || anchor == "" {
		return doc.Attrs{}
	}
	return p.b.Attrs(p.schema, kind, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
}

func (p *inParser) attrWithAnchor(kind doc.Kind, f doc.Field, anchor string, fallback doc.Attrs) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, kind, f, doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)})
	}
	return fallback
}

func (p *inParser) headingAttr(level int, anchor string) doc.Attrs {
	return p.attrWithAnchor(profile.Heading, doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(level))}, anchor, p.attrs.headingAttr(p.b, p.schema, level))
}

func (p *inParser) itemAttr(task profile.Task, anchor string) doc.Attrs {
	return p.attrWithAnchor(profile.Item, doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))}, anchor, p.attrs.itemAttr(p.b, p.schema, task))
}

func (p *inParser) mathAttr(dialect profile.MathDialect, anchor string) doc.Attrs {
	return p.attrWithAnchor(profile.Math, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))}, anchor, p.attrs.mathAttr(p.b, p.schema, dialect))
}

func (p *inParser) codeAttr(info, anchor string) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, profile.Code,
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)},
			doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)},
		)
	}
	if info == "" {
		return p.attrs.codeEmpty
	}
	if p.hasLastCode && p.lastCodeInfo == info {
		return p.lastCodeAttr
	}
	a := p.b.Attrs(p.schema, profile.Code, doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})
	p.lastCodeInfo, p.lastCodeAttr, p.hasLastCode = info, a, true
	return a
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
			Format:  uint8(FormatIn),
			HasCRLF: hasCRLF,
			HasBOM:  hasBOM,
		}
	}
	cleanStr := string(clean)
	p := inParserPool.Get().(*inParser)
	defer releaseInParser(p)

	var lines []inLineRec
	if len(cleanStr) > 0 {
		lines = splitInLinesInto(p.linesBuf[:0], cleanStr)
		p.linesBuf = lines
	}
	b := doc.NewBuilder(max(len(clean)/64, len(lines)/2+1))
	p.inParserState = inParserState{
		codec: c, schema: c.schema, attrs: &c.attrs, marks: marks, emptyMS: marks.Empty(),
		b: b, sf: sf, bomOff: bomOff, canRaw: canRaw, clean: cleanStr,
		hasAnch: c.caps.Has(vocab.CapBlockAnchors), hasTyp: c.caps.Has(vocab.CapMathTypst),
		hasGFM: c.caps.Has(vocab.CapGFM), hasExt: c.caps.Has(vocab.CapInlineExt), hasWrt: c.caps.Has(vocab.CapWritingOnly),
	}

	rootID := p.allocID()
	var topSlot doc.Slot
	if len(lines) > 0 {
		pos, prevEnd := 0, 0
		var metaNode *doc.Node
		if c.caps.Has(vocab.CapMeta) {
			if n, kind, args, ok := matchSlashOpen(p.lineText(lines[0])); ok && kind == "meta" && args == "" {
				metaNode, pos, prevEnd = p.parseMetaNode(lines, 0, n)
			}
		}
		var lastEnd int
		topSlot, lastEnd = p.parseBlockSlot(lines, pos, len(lines), 0, 0, prevEnd, metaNode)
		prevEnd = max(prevEnd, lastEnd)
		if canRaw && prevEnd < len(p.clean) {
			b.AddProv(rootID, doc.Provenance{TrailTrivia: p.slice(prevEnd, len(p.clean))})
		}
	}
	root := b.Node(rootID, profile.Page, doc.Attrs{}, topSlot)
	return b.BuildSnapshot(c.schema, marks, root, uint64(p.nextID)+1, sf, nil)
}

func (p *inParser) lineText(r inLineRec) string {
	return p.clean[r.start:r.end]
}

func (p *inParser) joinStrippedLines(lines []inLineRec, indentCols int) string {
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return stripIndent(p.lineText(lines[0]), indentCols)
	}
	if indentCols == 0 && !p.inQuote {
		return p.clean[lines[0].start:lines[len(lines)-1].end]
	}
	total := len(lines) - 1
	for _, ln := range lines {
		total += len(stripIndent(p.lineText(ln), indentCols))
	}
	var b strings.Builder
	b.Grow(total)
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(stripIndent(p.lineText(ln), indentCols))
	}
	return b.String()
}

func (p *inParser) parseMetaNode(lines []inLineRec, startIdx, n int) (*doc.Node, int, int) {
	var records []doc.Attrs
	i := scanMetaLines(p.clean, lines, startIdx+1, n, func(txt string) {
		k, v, ok := matchHeaderKV(txt)
		if !ok {
			k, v = "", txt
		}
		records = append(records, p.b.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text(k)},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(v)},
		))
	})
	endByte, next := lines[len(lines)-1].end, i
	if i < len(lines) {
		endByte, next = lines[i].end, i+1
	}
	attrs := p.b.Attrs(p.schema, profile.Meta, doc.Field{Num: profile.FieldMetaEntries, Value: doc.List(records...)})
	node := p.b.Node(p.allocID(), profile.Meta, attrs)
	p.recordProv(node.ID(), lines[startIdx].start, endByte, 0, lines[startIdx].start, "", doc.StyleToken{FenceLen: uint8(min(n, 255))})
	return node, next, endByte
}

func (p *inParser) finishNodeSlot(base int) doc.Slot {
	slot := finishBlockSlot(p.b, p.nodeBuf[base:])
	p.nodeBuf = p.nodeBuf[:base]
	return slot
}

func (p *inParser) parseBlockSlot(lines []inLineRec, from, to, indentCols, depth, prevEnd int, leading *doc.Node) (doc.Slot, int) {
	base := len(p.nodeBuf)
	if leading != nil {
		p.nodeBuf = append(p.nodeBuf, leading)
	}
	curPrevEnd, indentStr := prevEnd, spacesOf(indentCols)
	for i := from; i < to; {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) {
			i++
			continue
		}
		leadStart, leadEnd := curPrevEnd, lines[i].start
		line := stripIndent(rawLine, indentCols)
		var node *doc.Node
		var next, endByte int
		if depth < maxInNestingDepth && len(line) > 0 {
			switch line[0] {
			case '/':
				if n, kind, args, ok := matchSlashOpen(line); ok {
					node, next, endByte = p.parseSlashBlock(lines, i, to, indentCols, indentStr, depth, n, kind, args, leadStart, leadEnd)
				} else if len(line) >= 2 && line[1] == ' ' {
					node, next, endByte = p.parseCompactQuote(lines, i, to, indentCols, indentStr, depth, leadStart, leadEnd)
				}
			case '=':
				if level, content, ok := matchHeading(line); ok {
					text, anchor := stripTrailingAnchor(content)
					node = p.b.Node(p.allocID(), profile.Heading, p.headingAttr(level, anchor), p.parseInlineSlot(text))
					p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantHeadingATX, Delim: '='})
					next, endByte = i+1, lines[i].end
				}
			case '-':
				if line == "---" {
					node = p.b.Node(p.allocID(), profile.Divider, p.attrs.divider)
					p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '-'})
					next, endByte = i+1, lines[i].end
				} else if style, start, _, _, _, ok := matchListMarker(line); ok {
					node, next, endByte = p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
				}
			case '+':
				if style, start, _, _, _, ok := matchListMarker(line); ok {
					node, next, endByte = p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
				}
			}
		}
		if node == nil {
			node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
		}
		p.nodeBuf = append(p.nodeBuf, node)
		curPrevEnd, i = endByte, next
	}
	return p.finishNodeSlot(base), curPrevEnd
}

func (p *inParser) parseParagraph(lines []inLineRec, startIdx, to, indentCols int, indentStr string, leadStart, leadEnd int) (*doc.Node, int, int) {
	parts := p.lineParts[:0]
	i := startIdx
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) || (indentCols != 0 && countRun(rawLine, 0, ' ') < indentCols) {
			break
		}
		line := stripIndent(rawLine, indentCols)
		if i > startIdx && isBlockStarter(line) {
			break
		}
		parts = append(parts, line)
		i++
	}
	p.lineParts = parts
	var anchor string
	parts[len(parts)-1], anchor = stripTrailingAnchor(parts[len(parts)-1])
	endByte := lines[i-1].end
	node := p.b.Node(p.allocID(), profile.Paragraph, p.anchorAttr(profile.Paragraph, anchor), p.parseInlineLinesSlot(parts))
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseCompactQuote(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, leadStart, leadEnd int) (*doc.Node, int, int) {
	var inner []inLineRec
	i := startIdx
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) || (indentCols != 0 && countRun(rawLine, 0, ' ') < indentCols) {
			break
		}
		line := stripIndent(rawLine, indentCols)
		if !strings.HasPrefix(line, "/ ") {
			break
		}
		inner = append(inner, inLineRec{start: lines[i].start + indentCols + 2, end: lines[i].end})
		i++
	}
	savedRaw, savedQuote := p.canRaw, p.inQuote
	p.canRaw, p.inQuote = false, true
	childSlot, _ := p.parseBlockSlot(inner, 0, len(inner), 0, depth+1, 0, nil)
	p.canRaw, p.inQuote = savedRaw, savedQuote
	endByte := lines[i-1].end
	node := p.b.Node(p.allocID(), profile.Quote, p.attrs.quote, childSlot)
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantQuoteCompact})
	return node, i, endByte
}

func (p *inParser) parseList(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth int, style profile.ListStyle, start, leadStart, leadEnd int) (*doc.Node, int, int) {
	listID := p.allocID()
	base := len(p.nodeBuf)
	i, itemPrevEnd := startIdx, lines[startIdx].start
	for i < to {
		sawBlank, j := false, i
		for j < to && isBlankSeq(p.lineText(lines[j])) {
			sawBlank, j = true, j+1
		}
		if j >= to {
			break
		}
		rawLine := p.lineText(lines[j])
		if countRun(rawLine, 0, ' ')/2 != indentCols/2 {
			break
		}
		stripped := stripIndent(rawLine, indentCols)
		st, _, task, explicit, mLen, ok := matchListMarker(stripped)
		if !ok || st != style || (i > startIdx && sawBlank && explicit) {
			break
		}
		var item *doc.Node
		var itemEnd int
		item, i, itemEnd = p.parseListItem(lines, j, to, indentCols, indentStr, stripped[mLen:], depth, task, itemPrevEnd, lines[j].start)
		p.nodeBuf = append(p.nodeBuf, item)
		itemPrevEnd = itemEnd
	}
	node := p.b.Node(listID, profile.List, p.attrs.listAttr(p.b, p.schema, style, start), p.finishNodeSlot(base))
	p.recordProv(listID, lines[startIdx].start, itemPrevEnd, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: uint8(style)})
	return node, i, itemPrevEnd
}

func (p *inParser) parseListItem(lines []inLineRec, startIdx, to, indentCols int, indentStr, firstContent string, depth int, task profile.Task, leadStart, leadEnd int) (*doc.Node, int, int) {
	parts := append(p.lineParts[:0], firstContent)
	childIndent, i := indentCols+2, startIdx+1
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) || countRun(rawLine, 0, ' ') < childIndent {
			break
		}
		sub := stripIndent(rawLine, childIndent)
		if isBlockStarter(sub) {
			break
		}
		parts = append(parts, sub)
		i++
	}
	p.lineParts = parts
	var anchor string
	parts[len(parts)-1], anchor = stripTrailingAnchor(parts[len(parts)-1])
	headSlot := p.parseInlineLinesSlot(parts)

	childStart, lastNonBlank := i, i-1
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) {
			i++
			continue
		}
		if countRun(rawLine, 0, ' ') < childIndent {
			break
		}
		if n, _, _, ok := matchSlashOpen(stripIndent(rawLine, childIndent)); ok {
			i++
			for i < to {
				innerRaw := p.lineText(lines[i])
				if countRun(innerRaw, 0, ' ') >= childIndent && bareSlashLen(stripIndent(innerRaw, childIndent)) == n {
					lastNonBlank, i = i, i+1
					break
				}
				if !isBlankSeq(innerRaw) {
					lastNonBlank = i
				}
				i++
			}
			continue
		}
		lastNonBlank, i = i, i+1
	}
	var childSlot doc.Slot
	if lastNonBlank >= childStart {
		childSlot, _ = p.parseBlockSlot(lines, childStart, lastNonBlank+1, childIndent, depth+1, lines[childStart-1].end, nil)
		i = lastNonBlank + 1
	} else {
		i = childStart
	}
	endByte := lines[startIdx].end
	if i > startIdx {
		endByte = lines[i-1].end
	}
	node := p.b.Node(p.allocID(), profile.Item, p.itemAttr(task, anchor), headSlot, childSlot)
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, doc.StyleToken{})
	return node, i, endByte
}

func (p *inParser) parseSlashBlock(lines []inLineRec, startIdx, to, indentCols int, indentStr string, depth, n int, kind, args string, leadStart, leadEnd int) (*doc.Node, int, int) {
	i := startIdx + 1
	for i < to {
		rawLine := p.lineText(lines[i])
		if countRun(rawLine, 0, ' ') >= indentCols && bareSlashLen(stripIndent(rawLine, indentCols)) == n {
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
	case "code", "math", "raw", "ref":
		body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		if kind == "ref" {
			node = p.b.Node(p.allocID(), profile.OpaqueBlock, p.attrs.opaqueRef, p.b.TextSlot(body, p.emptyMS))
			break
		}
		info, anchor := stripTrailingAnchor(args)
		info = unescapePair(trimSpaces(info), '^', '^')
		switch kind {
		case "code":
			node = p.b.Node(p.allocID(), profile.Code, p.codeAttr(info, anchor), p.b.TextSlot(body, p.emptyMS))
			style.Variant = variantCodeFenced
		case "math":
			dialect := profile.DialectTeX
			if p.hasTyp && strings.EqualFold(info, "typst") {
				dialect = profile.DialectTypst
			}
			node = p.b.Node(p.allocID(), profile.Math, p.mathAttr(dialect, anchor), p.b.TextSlot(body, p.emptyMS))
		case "raw":
			var fields [3]doc.Field
			fields[0] = doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")}
			fields[1] = doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)}
			nf := 2
			if p.hasAnch && anchor != "" {
				fields[2], nf = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}, 3
			}
			node = p.b.Node(p.allocID(), profile.OpaqueBlock, p.b.Attrs(p.schema, profile.OpaqueBlock, fields[:nf]...), p.b.TextSlot(body, p.emptyMS))
		}
	default:
		headers, remFrom := p.parseSlashHeaders(lines, bodyFrom, bodyTo, indentCols)
		if rule := p.codec.blocks[kind]; rule != nil && rule.Parse != nil {
			var ruleHdrs []KV
			if len(headers) > 0 {
				ruleHdrs = slices.Clone(headers)
			}
			if custom, err := rule.Parse(args, ruleHdrs, p.joinStrippedLines(lines[remFrom:bodyTo], indentCols), p.schema, p.marks, p.allocID); err == nil && custom != nil {
				node = custom
			}
		}
		if node == nil {
			switch kind {
			case "divider":
				node = p.b.Node(p.allocID(), profile.Divider, p.headerAnchorAttr(profile.Divider, headers))
			case "figure":
				node = p.parseFigureNode(args, headers, lines[remFrom:bodyTo], indentCols)
			case "table":
				node = p.parseTableNode(headers, lines[remFrom:bodyTo], indentCols)
			case "quote":
				node = p.parseContainerSlash(profile.Quote, p.headerAnchorAttr(profile.Quote, headers), lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
				style.Variant = variantQuoteSlash
			case "comment", "scratch":
				if p.hasWrt {
					var fields [3]doc.Field
					fields[0] = doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)}
					nf := 1
					var author, anchor string
					for _, kv := range headers {
						if kv.Key == "author" {
							author = kv.Value
						} else if kv.Key == "id" && isValidAnchor(kv.Value) && p.hasAnch {
							anchor = kv.Value
						}
					}
					if author != "" {
						fields[nf], nf = doc.Field{Num: profile.FieldAuthor, Value: doc.Text(author)}, nf+1
					}
					if anchor != "" {
						fields[nf], nf = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}, nf+1
					}
					node = p.parseContainerSlash(profile.Comment, p.b.Attrs(p.schema, profile.Comment, fields[:nf]...), lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
				}
			}
		}
		if node == nil {
			attrs := p.b.Attrs(p.schema, profile.OpaqueBlock,
				doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)},
				doc.Field{Num: profile.FieldInfo, Value: doc.Text(args)},
			)
			node = p.b.Node(p.allocID(), profile.OpaqueBlock, attrs, p.b.TextSlot(p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols), p.emptyMS))
		}
	}
	p.recordProv(node.ID(), lines[startIdx].start, endByte, leadStart, leadEnd, indentStr, style)
	return node, next, endByte
}

func (p *inParser) headerAnchorAttr(kind doc.Kind, headers []KV) doc.Attrs {
	if !p.hasAnch {
		return doc.Attrs{}
	}
	anchor := ""
	for _, kv := range headers {
		if kv.Key == "id" && isValidAnchor(kv.Value) {
			anchor = kv.Value
		}
	}
	return p.anchorAttr(kind, anchor)
}

func (p *inParser) parseContainerSlash(kind doc.Kind, attrs doc.Attrs, lines []inLineRec, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth int) *doc.Node {
	prevChildEnd := lines[startIdx].end
	if remFrom > bodyFrom {
		prevChildEnd = lines[remFrom-1].end
	}
	childSlot, _ := p.parseBlockSlot(lines, remFrom, bodyTo, indentCols, depth+1, prevChildEnd, nil)
	return p.b.Node(p.allocID(), kind, attrs, childSlot)
}

func (p *inParser) parseSlashHeaders(lines []inLineRec, from, to, indentCols int) ([]KV, int) {
	headers := p.headersBuf[:0]
	i := from
	for i < to {
		k, v, ok := matchHeaderKV(stripIndent(p.lineText(lines[i]), indentCols))
		if !ok {
			break
		}
		headers = append(headers, KV{Key: k, Value: v})
		i++
	}
	if i < to && isBlankSeq(p.lineText(lines[i])) {
		i++
	}
	p.headersBuf = headers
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
	captionSlot := p.b.TextSlot("", nil)
	for _, ln := range rem {
		if t := stripIndent(p.lineText(ln), indentCols); !isBlankSeq(t) {
			captionSlot = p.parseInlineSlot(t)
			break
		}
	}
	var fields [6]doc.Field
	fields[0] = doc.Field{Num: profile.FieldMedia, Value: doc.Text(media)}
	nf := 1
	if align != profile.AlignCenter {
		fields[nf], nf = doc.Field{Num: profile.FieldAlign, Value: doc.Int(int64(align))}, nf+1
	}
	if span != 0 {
		fields[nf], nf = doc.Field{Num: profile.FieldSpan, Value: doc.Int(int64(span))}, nf+1
	}
	if width != 0 {
		fields[nf], nf = doc.Field{Num: profile.FieldWidth, Value: doc.Int(int64(width))}, nf+1
	}
	if height != 0 {
		fields[nf], nf = doc.Field{Num: profile.FieldHeight, Value: doc.Int(int64(height))}, nf+1
	}
	if p.hasAnch && anchor != "" {
		fields[nf], nf = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}, nf+1
	}
	return p.b.Node(p.allocID(), profile.Figure, p.b.Attrs(p.schema, profile.Figure, fields[:nf]...), captionSlot)
}

func (p *inParser) parseTableNode(headers []KV, rem []inLineRec, indentCols int) *doc.Node {
	hasHeader, anchor, colsRaw := true, "", ""
	var cols []tableColSpec
	for _, kv := range headers {
		switch kv.Key {
		case "id":
			if isValidAnchor(kv.Value) {
				anchor = kv.Value
			}
		case "header":
			if v := trimSpaces(kv.Value); v == "false" || v == "true" {
				hasHeader = v == "true"
			}
		case "columns":
			colsRaw = kv.Value
			cols = parseColumnSpecsInto(kv.Value, p.colSpecsBuf[:0])
			p.colSpecsBuf = cols
		}
	}
	nRows := 0
	nextRowSlot := func() *[]string {
		if nRows == len(p.tableRowPool) {
			p.tableRowPool = append(p.tableRowPool, nil)
		}
		nRows++
		return &p.tableRowPool[nRows-1]
	}
	for _, ln := range rem {
		t := stripIndent(p.lineText(ln), indentCols)
		if isBlankSeq(t) {
			continue
		}
		if strings.HasPrefix(t, "|+") && (len(t) == 2 || t[2] == ' ' || t[2] == '|') {
			cells := splitTableCellsInto(p.contCellsBuf[:0], t[2:])
			p.contCellsBuf = cells
			if nRows == 0 {
				dst := nextRowSlot()
				*dst = append((*dst)[:0], cells...)
				continue
			}
			prev := p.tableRowPool[nRows-1]
			for len(prev) < len(cells) {
				prev = append(prev, "")
			}
			p.tableRowPool[nRows-1] = prev
			for j, c := range cells {
				if c == `\` {
					prev[j] += "\n"
				} else if c != "" {
					prev[j] += "\n" + c
				}
			}
		} else if strings.HasPrefix(t, "|") {
			dst := nextRowSlot()
			*dst = splitTableCellsInto((*dst)[:0], t[1:])
		} else {
			dst := nextRowSlot()
			*dst = append((*dst)[:0], t)
		}
	}
	rawRows := p.tableRowPool[:nRows]
	colCount := max(len(cols), 1)
	for _, r := range rawRows {
		colCount = max(colCount, len(r))
	}
	rowBase := len(p.nodeBuf)
	for _, raw := range rawRows {
		cellBase := len(p.nodeBuf)
		for c := range colCount {
			var cellSlot doc.Slot
			if c < len(raw) && raw[c] != "" {
				cell := raw[c]
				if strings.IndexByte(cell, '\n') < 0 {
					cellSlot = p.parseInlineSlot(cell)
				} else {
					parts := p.lineParts[:0]
					for rem := cell; ; {
						ln, after, hasMore := strings.Cut(rem, "\n")
						parts = append(parts, ln)
						if !hasMore {
							break
						}
						rem = after
					}
					p.lineParts = parts
					cellSlot = p.parseInlineLinesSlot(parts)
				}
			} else {
				cellSlot = p.b.TextSlot("", nil)
			}
			p.nodeBuf = append(p.nodeBuf, p.b.Node(p.allocID(), profile.Cell, doc.Attrs{}, cellSlot))
		}
		p.nodeBuf = append(p.nodeBuf, p.b.Node(p.allocID(), profile.Row, doc.Attrs{}, p.finishNodeSlot(cellBase)))
	}
	rowsSlot := p.finishNodeSlot(rowBase)

	var attrs doc.Attrs
	if (!p.hasAnch || anchor == "") && p.hasLastTable && p.lastTableColsRaw == colsRaw && p.lastTableColCount == colCount && p.lastTableHasHeader == hasHeader {
		attrs = p.lastTableAttr
	} else {
		p.colRecsBuf = appendTableColRecs(p.b, p.colRecsBuf[:0], cols, colCount)
		var fields [3]doc.Field
		fields[0] = doc.Field{Num: profile.FieldColumns, Value: doc.List(p.colRecsBuf...)}
		fields[1] = doc.Field{Num: profile.FieldHeader, Value: doc.Bool(hasHeader)}
		nf := 2
		if p.hasAnch && anchor != "" {
			fields[2], nf = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}, 3
		}
		attrs = p.b.Attrs(p.schema, profile.Table, fields[:nf]...)
		if !p.hasAnch || anchor == "" {
			p.lastTableColsRaw, p.lastTableColCount, p.lastTableHasHeader = colsRaw, colCount, hasHeader
			p.lastTableAttr, p.hasLastTable = attrs, true
		}
	}
	return p.b.Node(p.allocID(), profile.Table, attrs, rowsSlot)
}
