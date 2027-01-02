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
	cleanStr := string(clean)
	lines := splitInLines(cleanStr)
	if end, ok := scanMetaBlock(cleanStr, lines, &s.hdr); ok {
		s.hdr.EndByte = end
		return &s.hdr, true
	}
	return nil, false
}

func scanMetaBlock(src string, lines []inLineRec, hdr *MetaHeader) (endByte int, ok bool) {
	if len(lines) == 0 {
		return 0, false
	}
	n, kind, args, matched := matchSlashOpen(src[lines[0].start:lines[0].end])
	if !matched || kind != "meta" || args != "" {
		return 0, false
	}
	i := scanMetaLines(src, lines, 1, n, func(txt string) { applyMetaLine(hdr, txt) })
	if i < len(lines) {
		return lines[i].end, true
	}
	return lines[len(lines)-1].end, true
}

func scanMetaLines(src string, lines []inLineRec, from, n int, visit func(string)) int {
	i := from
	for i < len(lines) {
		txt := src[lines[i].start:lines[i].end]
		if bareSlashLen(txt) == n {
			break
		}
		if !isBlankSeq(txt) {
			visit(txt)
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
			for rem := v; ; {
				part, after, hasMore := strings.Cut(rem, ",")
				if t := trimSpaces(part); t != "" {
					m.Tags = append(m.Tags, t)
				}
				if !hasMore {
					break
				}
				rem = after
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
	cleanStr := string(clean)
	lines := splitInLines(cleanStr)
	idx := &BlockIndex{}
	if len(lines) == 0 {
		return idx
	}
	i := 0
	if len(lines) > 0 {
		var hdr MetaHeader
		if end, ok := scanMetaBlock(cleanStr, lines, &hdr); ok {
			hdr.EndByte = end
			idx.Meta = &hdr
			for i < len(lines) && lines[i].end <= end {
				i++
			}
		}
	}
	for i < len(lines) {
		ln := lines[i]
		txt := cleanStr[ln.start:ln.end]
		if isBlankSeq(txt) {
			i++
			continue
		}
		if n, kind, _, ok := matchSlashOpen(txt); ok {
			j := i + 1
			for j < len(lines) && bareSlashLen(cleanStr[lines[j].start:lines[j].end]) != n {
				j++
			}
			end := lines[len(lines)-1].end
			if j < len(lines) {
				end, j = lines[j].end, j+1
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: slashBlockDocKind(kind), Tag: kind, StartByte: ln.start, EndByte: end})
			i = j
		} else if strings.HasPrefix(txt, "/ ") {
			j := i + 1
			for j < len(lines) && strings.HasPrefix(cleanStr[lines[j].start:lines[j].end], "/ ") {
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Quote, StartByte: ln.start, EndByte: lines[j-1].end})
			i = j
		} else if _, _, ok := matchHeading(txt); ok {
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Heading, StartByte: ln.start, EndByte: ln.end})
			i++
		} else if txt == "---" {
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.Divider, StartByte: ln.start, EndByte: ln.end})
			i++
		} else if style, _, _, _, ok := matchListMarker(txt); ok {
			j := i + 1
			for j < len(lines) {
				next := cleanStr[lines[j].start:lines[j].end]
				if isBlankSeq(next) {
					if j+1 < len(lines) {
						after := cleanStr[lines[j+1].start:lines[j+1].end]
						if strings.HasPrefix(after, "  ") || sameListStart(after, style) {
							j++
							continue
						}
					}
					break
				}
				if !strings.HasPrefix(next, "  ") && !sameListStart(next, style) {
					break
				}
				j++
			}
			idx.Blocks = append(idx.Blocks, BlockSpan{Kind: profile.List, StartByte: ln.start, EndByte: lines[j-1].end})
			i = j
		} else {
			j := i + 1
			for j < len(lines) {
				next := cleanStr[lines[j].start:lines[j].end]
				if isBlankSeq(next) || isBlockStarter(next) {
					break
				}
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

type inParser struct {
	codec   *IncCodec
	schema  *doc.Schema
	marks   *doc.Interner
	emptyMS *doc.MarkSet
	b       *doc.Builder
	nextID  doc.ID
	sf      *doc.SourceFile
	bomOff  int
	canRaw  bool
	inQuote bool
	clean   string
	markLUT [8]*doc.MarkSet
	codeMS  *doc.MarkSet
	hasAnch bool
	hasTyp  bool
	hasGFM  bool
	hasExt  bool
	hasWrt  bool

	// Cached canonical Attrs for frequent default (no-anchor) node shapes.
	headingAttrs [7]doc.Attrs
	headingInit  [7]bool
	itemAttrs    [3]doc.Attrs
	itemInit     [3]bool
	mathAttrs    [2]doc.Attrs
	mathInit     [2]bool
	formulaAttrs [2]doc.Attrs
	formulaInit  [2]bool
	listAttrs    [2]doc.Attrs
	listInit     [2]bool
	lastCodeInfo string
	lastCodeAttr doc.Attrs
	hasLastCode  bool

	lastTableColsRaw   string
	lastTableColCount  int
	lastTableHasHeader bool
	lastTableAttr      doc.Attrs
	hasLastTable       bool

	// Small bounded cache for link MarkSets to avoid repeated Intern calls on shared URLs.
	linkMSCache map[inLinkCacheKey]*doc.MarkSet

	// Reusable scratch buffers (safe across recursion via watermarks or leaf-only use).
	linesBuf     []inLineRec
	nodeBuf      []*doc.Node
	lineParts    []string
	headersBuf   []KV
	colSpecsBuf  []tableColSpec
	colRecsBuf   []doc.Attrs
	tableRowPool [][]string
	contCellsBuf []string
	outItems     []doc.Item
	extItemBuf   []doc.Item
	tokBuf       []inTok
	linkKidsBuf  []doc.Item
	markSpans    []inMarkSpan
	markUsed     []bool
	markLeftover []string
	markDelta    []int
}

var inParserPool = sync.Pool{
	New: func() any { return new(inParser) },
}

func acquireInParser() *inParser {
	return inParserPool.Get().(*inParser)
}

func releaseInParser(p *inParser) {
	p.codec = nil
	p.schema = nil
	p.marks = nil
	p.emptyMS = nil
	p.b = nil
	p.nextID = 0
	p.sf = nil
	p.bomOff = 0
	p.canRaw = false
	p.inQuote = false
	p.clean = ""
	p.markLUT = [8]*doc.MarkSet{}
	p.codeMS = nil
	p.hasAnch = false
	p.hasTyp = false
	p.hasGFM = false
	p.hasExt = false
	p.hasWrt = false
	p.headingAttrs = [7]doc.Attrs{}
	p.headingInit = [7]bool{}
	p.itemAttrs = [3]doc.Attrs{}
	p.itemInit = [3]bool{}
	p.mathAttrs = [2]doc.Attrs{}
	p.mathInit = [2]bool{}
	p.formulaAttrs = [2]doc.Attrs{}
	p.formulaInit = [2]bool{}
	p.listAttrs = [2]doc.Attrs{}
	p.listInit = [2]bool{}
	p.lastCodeInfo = ""
	p.lastCodeAttr = doc.Attrs{}
	p.hasLastCode = false
	p.lastTableColsRaw = ""
	p.lastTableColCount = 0
	p.lastTableHasHeader = false
	p.lastTableAttr = doc.Attrs{}
	p.hasLastTable = false
	clear(p.linkMSCache)

	if cap(p.linesBuf) > 131072 {
		p.linesBuf = nil
	} else {
		p.linesBuf = p.linesBuf[:0]
	}
	if cap(p.nodeBuf) > 32768 {
		p.nodeBuf = nil
	} else {
		clear(p.nodeBuf[:cap(p.nodeBuf)])
		p.nodeBuf = p.nodeBuf[:0]
	}
	if cap(p.lineParts) > 1024 {
		p.lineParts = nil
	} else {
		clear(p.lineParts[:cap(p.lineParts)])
		p.lineParts = p.lineParts[:0]
	}
	if cap(p.headersBuf) > 256 {
		p.headersBuf = nil
	} else {
		clear(p.headersBuf[:cap(p.headersBuf)])
		p.headersBuf = p.headersBuf[:0]
	}
	if cap(p.colSpecsBuf) > 256 {
		p.colSpecsBuf = nil
	} else {
		p.colSpecsBuf = p.colSpecsBuf[:0]
	}
	if cap(p.colRecsBuf) > 256 {
		p.colRecsBuf = nil
	} else {
		clear(p.colRecsBuf[:cap(p.colRecsBuf)])
		p.colRecsBuf = p.colRecsBuf[:0]
	}
	if len(p.tableRowPool) > 128 {
		p.tableRowPool = nil
	} else {
		for i := range p.tableRowPool {
			row := p.tableRowPool[i]
			if cap(row) > 64 {
				p.tableRowPool[i] = nil
			} else {
				clear(row[:cap(row)])
				p.tableRowPool[i] = row[:0]
			}
		}
	}
	if cap(p.contCellsBuf) > 64 {
		p.contCellsBuf = nil
	} else {
		clear(p.contCellsBuf[:cap(p.contCellsBuf)])
		p.contCellsBuf = p.contCellsBuf[:0]
	}
	if cap(p.outItems) > 4096 {
		p.outItems = nil
	} else {
		clear(p.outItems[:cap(p.outItems)])
		p.outItems = p.outItems[:0]
	}
	if cap(p.extItemBuf) > 1024 {
		p.extItemBuf = nil
	} else {
		clear(p.extItemBuf[:cap(p.extItemBuf)])
		p.extItemBuf = p.extItemBuf[:0]
	}
	if cap(p.tokBuf) > 4096 {
		p.tokBuf = nil
	} else {
		clear(p.tokBuf[:cap(p.tokBuf)])
		p.tokBuf = p.tokBuf[:0]
	}
	if cap(p.linkKidsBuf) > 1024 {
		p.linkKidsBuf = nil
	} else {
		clear(p.linkKidsBuf[:cap(p.linkKidsBuf)])
		p.linkKidsBuf = p.linkKidsBuf[:0]
	}
	if cap(p.markSpans) > 1024 {
		p.markSpans = nil
	} else {
		p.markSpans = p.markSpans[:0]
	}
	if cap(p.markUsed) > 4096 {
		p.markUsed = nil
	} else {
		p.markUsed = p.markUsed[:0]
	}
	if cap(p.markLeftover) > 4096 {
		p.markLeftover = nil
	} else {
		clear(p.markLeftover[:cap(p.markLeftover)])
		p.markLeftover = p.markLeftover[:0]
	}
	if cap(p.markDelta) > 16384 {
		p.markDelta = nil
	} else {
		p.markDelta = p.markDelta[:0]
	}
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

func (p *inParser) codeMarkSet() *doc.MarkSet {
	if p.codeMS == nil {
		p.codeMS = p.marks.Intern([]doc.Mark{{Kind: profile.CodeMark}})
	}
	return p.codeMS
}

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

func (p *inParser) headingAttr(level int, anchor string) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, profile.Heading,
			doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(level))},
			doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)},
		)
	}
	if !p.headingInit[level] {
		p.headingAttrs[level] = p.b.Attrs(p.schema, profile.Heading, doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(level))})
		p.headingInit[level] = true
	}
	return p.headingAttrs[level]
}

func (p *inParser) itemAttr(task profile.Task, anchor string) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, profile.Item,
			doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))},
			doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)},
		)
	}
	if !p.itemInit[task] {
		p.itemAttrs[task] = p.b.Attrs(p.schema, profile.Item, doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))})
		p.itemInit[task] = true
	}
	return p.itemAttrs[task]
}

func (p *inParser) mathAttr(dialect profile.MathDialect, anchor string) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, profile.Math,
			doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))},
			doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)},
		)
	}
	if !p.mathInit[dialect] {
		p.mathAttrs[dialect] = p.b.Attrs(p.schema, profile.Math, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))})
		p.mathInit[dialect] = true
	}
	return p.mathAttrs[dialect]
}

func (p *inParser) formulaAttr(dialect profile.MathDialect) doc.Attrs {
	if !p.formulaInit[dialect] {
		p.formulaAttrs[dialect] = p.b.Attrs(p.schema, profile.Formula, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(dialect))})
		p.formulaInit[dialect] = true
	}
	return p.formulaAttrs[dialect]
}

func (p *inParser) listAttr(style profile.ListStyle, start int) doc.Attrs {
	if start == 1 {
		if !p.listInit[style] {
			p.listAttrs[style] = p.b.Attrs(p.schema, profile.List,
				doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
				doc.Field{Num: profile.FieldListStart, Value: doc.Int(1)},
			)
			p.listInit[style] = true
		}
		return p.listAttrs[style]
	}
	return p.b.Attrs(p.schema, profile.List,
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
		doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
	)
}

func (p *inParser) codeAttr(info, anchor string) doc.Attrs {
	if p.hasAnch && anchor != "" {
		return p.b.Attrs(p.schema, profile.Code,
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)},
			doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)},
		)
	}
	if info == "" {
		return doc.Attrs{}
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
	p := acquireInParser()
	defer releaseInParser(p)

	var lines []inLineRec
	if len(cleanStr) > 0 {
		lines = splitInLinesInto(p.linesBuf[:0], cleanStr)
		p.linesBuf = lines
	}
	hint := max(len(clean)/64, len(lines)/2+1)
	b := doc.NewBuilder(hint)
	p.codec = c
	p.schema = c.schema
	p.marks = marks
	p.emptyMS = marks.Empty()
	p.b = b
	p.sf = sf
	p.bomOff = bomOff
	p.canRaw = canRaw
	p.clean = cleanStr
	p.hasAnch = c.caps.Has(vocab.CapBlockAnchors)
	p.hasTyp = c.caps.Has(vocab.CapMathTypst)
	p.hasGFM = c.caps.Has(vocab.CapGFM)
	p.hasExt = c.caps.Has(vocab.CapInlineExt)
	p.hasWrt = c.caps.Has(vocab.CapWritingOnly)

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

func splitInLines(s string) []inLineRec {
	return splitInLinesInto(nil, s)
}

func splitInLinesInto(dst []inLineRec, s string) []inLineRec {
	if s == "" {
		return dst[:0]
	}
	if s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	if cap(dst) == 0 {
		dst = make([]inLineRec, 0, strings.Count(s, "\n")+1)
	} else {
		dst = dst[:0]
	}
	for start := 0; start <= len(s); {
		rel := strings.IndexByte(s[start:], '\n')
		if rel < 0 {
			dst = append(dst, inLineRec{start: start, end: len(s)})
			break
		}
		end := start + rel
		dst = append(dst, inLineRec{start: start, end: end})
		start = end + 1
	}
	return dst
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
		if depth >= maxInNestingDepth || len(line) == 0 {
			node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
		} else {
			switch line[0] {
			case '/':
				if n, kind, args, ok := matchSlashOpen(line); ok {
					node, next, endByte = p.parseSlashBlock(lines, i, to, indentCols, indentStr, depth, n, kind, args, leadStart, leadEnd)
				} else if len(line) >= 2 && line[1] == ' ' {
					node, next, endByte = p.parseCompactQuote(lines, i, to, indentCols, indentStr, depth, leadStart, leadEnd)
				} else {
					node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
				}
			case '=':
				if level, content, ok := matchHeading(line); ok {
					text, anchor := stripTrailingAnchor(content)
					node = p.b.Node(p.allocID(), profile.Heading, p.headingAttr(level, anchor), p.parseInlineSlot(text))
					p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: variantHeadingATX, Delim: '='})
					next, endByte = i+1, lines[i].end
				} else {
					node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
				}
			case '-':
				if line == "---" {
					node = p.b.Node(p.allocID(), profile.Divider, doc.Attrs{})
					p.recordProv(node.ID(), lines[i].start, lines[i].end, leadStart, leadEnd, indentStr, doc.StyleToken{Delim: '-'})
					next, endByte = i+1, lines[i].end
				} else if style, start, _, _, ok := matchListMarker(line); ok {
					node, next, endByte = p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
				} else {
					node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
				}
			case '+':
				if style, start, _, _, ok := matchListMarker(line); ok {
					node, next, endByte = p.parseList(lines, i, to, indentCols, indentStr, depth, style, start, leadStart, leadEnd)
				} else {
					node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
				}
			default:
				node, next, endByte = p.parseParagraph(lines, i, to, indentCols, indentStr, leadStart, leadEnd)
			}
		}
		p.nodeBuf = append(p.nodeBuf, node)
		curPrevEnd, i = endByte, next
	}
	children := p.nodeBuf[base:]
	p.b.AssignOrds(children)
	slot := p.b.BlockSlot(children)
	p.nodeBuf = p.nodeBuf[:base]
	return slot, curPrevEnd
}

func (p *inParser) parseParagraph(lines []inLineRec, startIdx, to, indentCols int, indentStr string, leadStart, leadEnd int) (*doc.Node, int, int) {
	parts := p.lineParts[:0]
	i := startIdx
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) || (indentCols != 0 && countLeadingSpaces(rawLine) < indentCols) {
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
		if isBlankSeq(rawLine) || (indentCols != 0 && countLeadingSpaces(rawLine) < indentCols) {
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
	node := p.b.Node(p.allocID(), profile.Quote, doc.Attrs{}, childSlot)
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
		if countLeadingSpaces(rawLine)/2 != indentCols/2 {
			break
		}
		stripped := stripIndent(rawLine, indentCols)
		st, _, task, explicit, ok := matchListMarker(stripped)
		if !ok || st != style || (i > startIdx && sawBlank && explicit) {
			break
		}
		var item *doc.Node
		var itemEnd int
		item, i, itemEnd = p.parseListItem(lines, j, to, indentCols, indentStr, stripped, depth, task, itemPrevEnd, lines[j].start)
		p.nodeBuf = append(p.nodeBuf, item)
		itemPrevEnd = itemEnd
	}
	items := p.nodeBuf[base:]
	p.b.AssignOrds(items)
	itemSlot := p.b.BlockSlot(items)
	p.nodeBuf = p.nodeBuf[:base]
	node := p.b.Node(listID, profile.List, p.listAttr(style, start), itemSlot)
	p.recordProv(listID, lines[startIdx].start, itemPrevEnd, leadStart, leadEnd, indentStr, doc.StyleToken{Variant: uint8(style)})
	return node, i, itemPrevEnd
}

func (p *inParser) parseListItem(lines []inLineRec, startIdx, to, indentCols int, indentStr, firstLine string, depth int, task profile.Task, leadStart, leadEnd int) (*doc.Node, int, int) {
	parts := append(p.lineParts[:0], firstLine[listMarkerLen(firstLine):])
	childIndent, i := indentCols+2, startIdx+1
	for i < to {
		rawLine := p.lineText(lines[i])
		if isBlankSeq(rawLine) || countLeadingSpaces(rawLine) < childIndent {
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
		if countLeadingSpaces(rawLine) < childIndent {
			break
		}
		if n, _, _, ok := matchSlashOpen(stripIndent(rawLine, childIndent)); ok {
			i++
			for i < to {
				innerRaw := p.lineText(lines[i])
				if countLeadingSpaces(innerRaw) >= childIndent && bareSlashLen(stripIndent(innerRaw, childIndent)) == n {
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
		if countLeadingSpaces(rawLine) >= indentCols && bareSlashLen(stripIndent(rawLine, indentCols)) == n {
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
		info = unescapeLiteralArgs(trimSpaces(info))
		body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		node = p.b.Node(p.allocID(), profile.Code, p.codeAttr(info, anchor), p.b.TextSlot(body, p.emptyMS))
		style.Variant = variantCodeFenced
	case "math":
		info, anchor := stripTrailingAnchor(args)
		dialect := profile.DialectTeX
		if p.hasTyp && strings.EqualFold(unescapeLiteralArgs(trimSpaces(info)), "typst") {
			dialect = profile.DialectTypst
		}
		body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		node = p.b.Node(p.allocID(), profile.Math, p.mathAttr(dialect, anchor), p.b.TextSlot(body, p.emptyMS))
	case "raw":
		info, anchor := stripTrailingAnchor(args)
		info = unescapeLiteralArgs(trimSpaces(info))
		var fields [3]doc.Field
		fields[0] = doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")}
		fields[1] = doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)}
		nf := 2
		if p.hasAnch && anchor != "" {
			fields[2] = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}
			nf = 3
		}
		body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		node = p.b.Node(p.allocID(), profile.OpaqueBlock, p.b.Attrs(p.schema, profile.OpaqueBlock, fields[:nf]...), p.b.TextSlot(body, p.emptyMS))
	case "ref":
		body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
		attrs := p.b.Attrs(p.schema, profile.OpaqueBlock, doc.Field{Num: profile.FieldFlavor, Value: doc.Text("ref")})
		node = p.b.Node(p.allocID(), profile.OpaqueBlock, attrs, p.b.TextSlot(body, p.emptyMS))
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
				attrs := p.headerAnchorAttr(profile.Quote, headers)
				node = p.parseContainerSlash(profile.Quote, attrs, lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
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
						fields[nf] = doc.Field{Num: profile.FieldAuthor, Value: doc.Text(author)}
						nf++
					}
					if anchor != "" {
						fields[nf] = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}
						nf++
					}
					attrs := p.b.Attrs(p.schema, profile.Comment, fields[:nf]...)
					node = p.parseContainerSlash(profile.Comment, attrs, lines, startIdx, bodyFrom, remFrom, bodyTo, indentCols, depth)
				}
			}
		}
		if node == nil {
			attrs := p.b.Attrs(p.schema, profile.OpaqueBlock,
				doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)},
				doc.Field{Num: profile.FieldInfo, Value: doc.Text(args)},
			)
			body := p.joinStrippedLines(lines[bodyFrom:bodyTo], indentCols)
			node = p.b.Node(p.allocID(), profile.OpaqueBlock, attrs, p.b.TextSlot(body, p.emptyMS))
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
	fields[1] = doc.Field{Num: profile.FieldAlign, Value: doc.Int(int64(align))}
	fields[2] = doc.Field{Num: profile.FieldSpan, Value: doc.Int(int64(span))}
	fields[3] = doc.Field{Num: profile.FieldWidth, Value: doc.Int(int64(width))}
	fields[4] = doc.Field{Num: profile.FieldHeight, Value: doc.Int(int64(height))}
	nf := 5
	if p.hasAnch && anchor != "" {
		fields[5] = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}
		nf = 6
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
	for _, ln := range rem {
		t := stripIndent(p.lineText(ln), indentCols)
		if isBlankSeq(t) {
			continue
		}
		if strings.HasPrefix(t, "|+") && (len(t) == 2 || t[2] == ' ' || t[2] == '|') {
			cells := splitTableCellsInto(p.contCellsBuf[:0], t[2:])
			p.contCellsBuf = cells
			if nRows == 0 {
				if len(p.tableRowPool) == 0 {
					p.tableRowPool = append(p.tableRowPool, nil)
				}
				p.tableRowPool[0] = append(p.tableRowPool[0][:0], cells...)
				nRows = 1
				continue
			}
			prev := p.tableRowPool[nRows-1]
			if len(cells) > len(prev) {
				for len(prev) < len(cells) {
					prev = append(prev, "")
				}
				p.tableRowPool[nRows-1] = prev
			}
			for j, c := range cells {
				if c == `\` {
					prev[j] += "\n"
				} else if c != "" {
					prev[j] += "\n" + c
				}
			}
		} else if strings.HasPrefix(t, "|") {
			if nRows == len(p.tableRowPool) {
				p.tableRowPool = append(p.tableRowPool, nil)
			}
			p.tableRowPool[nRows] = splitTableCellsInto(p.tableRowPool[nRows][:0], t[1:])
			nRows++
		} else {
			if nRows == len(p.tableRowPool) {
				p.tableRowPool = append(p.tableRowPool, nil)
			}
			p.tableRowPool[nRows] = append(p.tableRowPool[nRows][:0], t)
			nRows++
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
		cells := p.nodeBuf[cellBase:]
		p.b.AssignOrds(cells)
		cellsSlot := p.b.BlockSlot(cells)
		p.nodeBuf = p.nodeBuf[:cellBase]
		p.nodeBuf = append(p.nodeBuf, p.b.Node(p.allocID(), profile.Row, doc.Attrs{}, cellsSlot))
	}
	rowNodes := p.nodeBuf[rowBase:]
	p.b.AssignOrds(rowNodes)
	rowsSlot := p.b.BlockSlot(rowNodes)
	p.nodeBuf = p.nodeBuf[:rowBase]

	var attrs doc.Attrs
	if (!p.hasAnch || anchor == "") && p.hasLastTable && p.lastTableColsRaw == colsRaw && p.lastTableColCount == colCount && p.lastTableHasHeader == hasHeader {
		attrs = p.lastTableAttr
	} else {
		colRecords := p.makeTableColRecs(cols, colCount)
		var fields [3]doc.Field
		fields[0] = doc.Field{Num: profile.FieldColumns, Value: doc.List(colRecords...)}
		fields[1] = doc.Field{Num: profile.FieldHeader, Value: doc.Bool(hasHeader)}
		nf := 2
		if p.hasAnch && anchor != "" {
			fields[2] = doc.Field{Num: profile.FieldAnchor, Value: doc.Text(anchor)}
			nf = 3
		}
		attrs = p.b.Attrs(p.schema, profile.Table, fields[:nf]...)
		if !p.hasAnch || anchor == "" {
			p.lastTableColsRaw, p.lastTableColCount, p.lastTableHasHeader = colsRaw, colCount, hasHeader
			p.lastTableAttr, p.hasLastTable = attrs, true
		}
	}
	return p.b.Node(p.allocID(), profile.Table, attrs, rowsSlot)
}

func (p *inParser) makeTableColRecs(cols []tableColSpec, numCols int) []doc.Attrs {
	numCols = max(numCols, 1)
	colRecs := p.colRecsBuf[:0]
	for i := range numCols {
		var rec doc.Attrs
		if i < len(cols) {
			c := cols[i]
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
			if n > 0 {
				rec = p.b.MakeAttrs(cf[:n]...)
			}
		}
		colRecs = append(colRecs, rec)
	}
	p.colRecsBuf = colRecs
	return colRecs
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

func parseColumnSpecsInto(s string, out []tableColSpec) []tableColSpec {
	for rem := s; ; {
		part, after, hasMore := strings.Cut(rem, ",")
		i, n := 0, len(part)
		first := true
		var col tableColSpec
		hasField := false
		for i < n {
			for i < n && (part[i] == ' ' || part[i] == '\t') {
				i++
			}
			if i >= n {
				break
			}
			j := i
			for j < n && part[j] != ' ' && part[j] != '\t' {
				j++
			}
			tok := part[i:j]
			hasField = true
			if first {
				first = false
				if a, ok := parseAlignVal(tok); ok {
					col.align = a
					i = j
					continue
				}
			}
			if tok == "fit" {
				col.fit = true
			} else if w, err := strconv.Atoi(tok); err == nil && w >= 1 && w <= 65535 {
				col.width = w
			}
			i = j
		}
		if hasField {
			out = append(out, col)
		}
		if !hasMore {
			break
		}
		rem = after
	}
	return out
}

func splitTableCellsInto(cells []string, s string) []string {
	start := 0
	for i := 0; i < len(s); {
		i += swarNextInTableTriggerStr(s[i:])
		if i >= len(s) {
			break
		}
		if next, handled := skipTableProtected(s, i); handled {
			i = next
			continue
		}
		switch s[i] {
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
	kind               inTokKind
	text, linkDest     string
	node               *doc.Node
	kidsStart, kidsEnd int
	delim              inDelimKind
	canOpen, canClose  bool
}

func (p *inParser) parseInlineSlot(line string) doc.Slot {
	if line == "" {
		return p.b.TextSlot("", nil)
	}
	first := swarNextInInlineTriggerStr(line)
	if first == len(line) {
		return p.b.TextSlot(line, p.emptyMS)
	}
	p.outItems = p.appendInlineAt(p.outItems[:0], line, first, true)
	return p.b.InlineSlot(p.outItems)
}

func (p *inParser) parseInlineLinesSlot(lines []string) doc.Slot {
	if len(lines) == 0 {
		return p.b.TextSlot("", nil)
	}
	if len(lines) == 1 {
		return p.parseInlineSlot(lines[0])
	}
	out := p.outItems[:0]
	for i, ln := range lines {
		if i > 0 {
			out = append(out, doc.TextItem("\n", p.emptyMS))
		}
		if ln != "" {
			out = p.appendInline(out, ln, true)
		}
	}
	p.outItems = out
	return p.b.InlineSlot(out)
}

func (p *inParser) appendInline(dst []doc.Item, line string, allowLinks bool) []doc.Item {
	if line == "" {
		return dst
	}
	first := swarNextInInlineTriggerStr(line)
	if first == len(line) {
		return append(dst, doc.TextItem(line, p.emptyMS))
	}
	return p.appendInlineAt(dst, line, first, allowLinks)
}

func (p *inParser) appendInlineAt(dst []doc.Item, line string, first int, allowLinks bool) []doc.Item {
	var failBacktickMask uint64
	var failBacktick map[int]bool
	var noDollar, noBracket, noCloseParen, noExt, noExtParen, hasDelim bool
	tokBase := len(p.tokBuf)
	kidsBase := len(p.linkKidsBuf)

	var lit strings.Builder
	runStart, runEnd := -1, 0
	if first > 0 {
		runStart, runEnd = 0, first
	}
	appendLitSlice := func(lo, hi int) {
		if lo >= hi {
			return
		}
		if lit.Len() == 0 {
			if runStart < 0 {
				runStart, runEnd = lo, hi
				return
			}
			if runEnd == lo {
				runEnd = hi
				return
			}
			lit.WriteString(line[runStart:runEnd])
			runStart = -1
		}
		lit.WriteString(line[lo:hi])
	}
	appendLitByte := func(b byte) {
		if lit.Len() == 0 && runStart >= 0 {
			lit.WriteString(line[runStart:runEnd])
			runStart = -1
		}
		lit.WriteByte(b)
	}
	flushLit := func() {
		if lit.Len() > 0 {
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokText, text: lit.String()})
			lit.Reset()
			runStart = -1
		} else if runStart >= 0 {
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokText, text: line[runStart:runEnd]})
			runStart = -1
		}
	}

	for i, n := first, len(line); i < n; {
		if i > first {
			if off := swarNextInInlineTriggerStr(line[i:]); off > 0 {
				appendLitSlice(i, i+off)
				i += off
				if i >= n {
					break
				}
			}
		}
		switch c := line[i]; c {
		case '\\':
			if i+1 < n && inCharTable[line[i+1]]&chInEscape != 0 {
				appendLitByte(line[i+1])
				i += 2
			} else {
				appendLitSlice(i, i+1)
				i++
			}
		case '`':
			run := countRun(line, i, '`')
			failed := (run < 64 && failBacktickMask&(uint64(1)<<run) != 0) || (run >= 64 && failBacktick[run])
			end := -1
			if !failed {
				end = findClosingBackticks(line, i+run, run)
			}
			if end < 0 {
				if run < 64 {
					failBacktickMask |= uint64(1) << run
				} else {
					if failBacktick == nil {
						failBacktick = map[int]bool{}
					}
					failBacktick[run] = true
				}
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			if code := stripCodeSpanPad(line[i+run : end]); code != "" {
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokCode, text: code})
			}
			i = end + run
		case '$':
			run := countRun(line, i, '$')
			if noDollar || run > 1 {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(line, i)
			if !ok {
				noDollar = noDollar || scannedEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			flushLit()
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokNode, node: p.newFormulaNode(profile.DialectTeX, line[i+1:end])})
			i = end + 1
		case '*':
			run := countRun(line, i, '*')
			canOpen, canClose := i+run < n && !startsWithSpaceSeq(line[i+run:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run > 3 || (!canOpen && !canClose) {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokDelim, delim: inDelimKind(run), text: line[i : i+run], canOpen: canOpen, canClose: canClose})
			i += run
		case '+':
			run := countRun(line, i, '+')
			blocked := i > 0 && i+2 < n && inCharTable[line[i-1]]&chInAlnum != 0 && inCharTable[line[i+2]]&chInAlnum != 0
			canOpen, canClose := i+2 < n && !startsWithSpaceSeq(line[i+2:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run != 2 || blocked || (!canOpen && !canClose) {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokDelim, delim: inDelimPlus2, text: "++", canOpen: canOpen, canClose: canClose})
			i += 2
		case '[':
			if !allowLinks || noBracket || noCloseParen || !p.hasGFM {
				appendLitSlice(i, i+1)
				i++
				continue
			}
			label, dest, end, foundClose, hitParenEOL, ok := matchInLink(line, i)
			if !ok {
				noBracket = noBracket || !foundClose
				noCloseParen = noCloseParen || hitParenEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			kStart := len(p.linkKidsBuf)
			p.linkKidsBuf = p.appendInline(p.linkKidsBuf, label, false)
			if !hasTextItem(p.linkKidsBuf[kStart:]) {
				p.linkKidsBuf = p.linkKidsBuf[:kStart]
				appendLitSlice(i, end)
			} else {
				flushLit()
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokLink, linkDest: dest, kidsStart: kStart, kidsEnd: len(p.linkKidsBuf)})
			}
			i = end
		case '/':
			if noExt {
				appendLitSlice(i, i+1)
				i++
				continue
			}
			extKind, rawText, args, end, hitEOL, hitParenEOL, ok := scanInlineExt(line, i, noExtParen)
			noExtParen = noExtParen || hitParenEOL
			if !ok {
				noExt = noExt || hitEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			if node, built := p.buildInlineExtNode(extKind, rawText, args); built {
				flushLit()
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokNode, node: node})
			} else {
				appendLitSlice(i, end)
			}
			i = end
		default:
			appendLitSlice(i, i+1)
			i++
		}
	}
	flushLit()
	dst = p.resolveInMarks(dst, p.tokBuf[tokBase:], hasDelim)
	p.tokBuf = p.tokBuf[:tokBase]
	if allowLinks {
		p.linkKidsBuf = p.linkKidsBuf[:kidsBase]
	}
	return dst
}

func (p *inParser) newFormulaNode(dialect profile.MathDialect, src string) *doc.Node {
	if dialect == profile.DialectTypst && !p.hasTyp {
		dialect = profile.DialectTeX
	}
	return p.b.Node(p.allocID(), profile.Formula, p.formulaAttr(dialect), p.b.TextSlot(src, p.emptyMS))
}

func (p *inParser) buildInlineExtNode(kind, rawText, args string) (*doc.Node, bool) {
	if kind == "math" {
		dialect := profile.DialectTeX
		if p.hasTyp && strings.EqualFold(trimSpaces(args), "typst") {
			dialect = profile.DialectTypst
		}
		return p.newFormulaNode(dialect, rawText), true
	}
	if rule := p.codec.inlines[kind]; rule != nil && rule.Parse != nil {
		var rich []doc.Item
		text := rawText
		if rule.Rich {
			extBase := len(p.extItemBuf)
			p.extItemBuf = p.appendInline(p.extItemBuf, rawText, false)
			rich = coalesceDocItems(p.extItemBuf[extBase:])
			p.extItemBuf = p.extItemBuf[:extBase]
		} else {
			text = unescapePair(rawText, '[', ']')
		}
		if node, ok := rule.Parse(text, args, rich, p.schema, p.marks, p.allocID); ok && node != nil {
			return node, true
		}
	}
	if !p.hasExt {
		return nil, false
	}
	var slot doc.Slot
	if isKnownRichExt(kind) {
		extBase := len(p.extItemBuf)
		p.extItemBuf = p.appendInline(p.extItemBuf, rawText, false)
		slot = p.b.InlineSlot(p.extItemBuf[extBase:])
		p.extItemBuf = p.extItemBuf[:extBase]
	} else {
		slot = p.b.TextSlot(unescapePair(rawText, '[', ']'), p.emptyMS)
	}
	attrs := p.b.Attrs(p.schema, profile.ExtInline,
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)},
		doc.Field{Num: profile.FieldArgs, Value: doc.Text(args)},
	)
	return p.b.Node(p.allocID(), profile.ExtInline, attrs, slot), true
}

func (p *inParser) resolveInMarks(out []doc.Item, toks []inTok, hasDelim bool) []doc.Item {
	n := len(toks)
	if n == 0 {
		return out
	}
	if !hasDelim && n == 1 && toks[0].kind == inTokText {
		return append(out, doc.TextItem(toks[0].text, p.emptyMS))
	}

	var spans []inMarkSpan
	var used []bool
	var leftover []string
	if hasDelim {
		if cap(p.markUsed) < n {
			p.markUsed = make([]bool, n)
		} else {
			p.markUsed = p.markUsed[:n]
			clear(p.markUsed)
		}
		used = p.markUsed

		if cap(p.markLeftover) < n {
			p.markLeftover = make([]string, n)
		} else {
			p.markLeftover = p.markLeftover[:n]
			clear(p.markLeftover)
		}
		leftover = p.markLeftover

		spans = p.markSpans[:0]
		open := [3]int{-1, -1, -1} // 0=em, 1=strong, 2=strike

		closeSlot := func(bit, closeIdx int) bool {
			if open[bit] < 0 || open[bit]+1 >= closeIdx {
				return false
			}
			spans = append(spans, inMarkSpan{open[bit] + 1, closeIdx, bit})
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
		p.markSpans = spans
	}

	stride := n + 1
	var delta []int
	if len(spans) > 0 {
		need := 3 * stride
		if cap(p.markDelta) < need {
			p.markDelta = make([]int, need)
		} else {
			p.markDelta = p.markDelta[:need]
			clear(p.markDelta)
		}
		delta = p.markDelta
		for _, sp := range spans {
			base := sp.bit * stride
			delta[base+sp.from]++
			delta[base+sp.to]--
		}
	}
	var counts [3]int
	for i, tk := range toks {
		var active uint8
		if len(spans) > 0 {
			counts[0] += delta[i]
			counts[1] += delta[stride+i]
			counts[2] += delta[2*stride+i]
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
			outer := p.proseMarkSet(active)
			for _, kid := range p.linkKidsBuf[tk.kidsStart:tk.kidsEnd] {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				ms := kid.Marks
				if ms == nil {
					ms = p.emptyMS
				}
				if outer != p.emptyMS && !ms.Has(profile.CodeMark) {
					for _, m := range outer.Marks() {
						ms = ms.With(m)
					}
				}
				out = append(out, doc.TextItem(kid.Text, p.linkMarkSet(ms, tk.linkDest)))
			}
		}
	}
	return out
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

func stripIndent[S byteSeq](s S, cols int) S {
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

func matchHeaderKV[S byteSeq](line S) (key, val S, ok bool) {
	var zero S
	if len(line) < 4 || line[0] != '/' || !isLowerAlpha(line[1]) {
		return zero, zero, false
	}
	j := 2
	for j < len(line) && isKeyChar(line[j]) {
		j++
	}
	if j-1 > 64 {
		return zero, zero, false
	}
	rem := len(line) - j
	if rem >= 3 && line[j] == ' ' && line[j+1] == '=' && line[j+2] == ' ' {
		return line[1:j], line[j+3:], true
	}
	if rem == 2 && line[j] == ' ' && line[j+1] == '=' {
		return line[1:j], zero, true
	}
	return zero, zero, false
}

func matchHeading[S byteSeq](line S) (level int, content S, ok bool) {
	var zero S
	if len(line) < 2 || line[0] != '=' {
		return 0, zero, false
	}
	for level < len(line) && level < 7 && line[level] == '=' {
		level++
	}
	if level < 1 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, zero, false
	}
	return level, line[level+1:], true
}

func matchTaskSuffix[S byteSeq](line S, idx int) (profile.Task, bool) {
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

func matchListMarker[S byteSeq](line S) (style profile.ListStyle, start int, task profile.Task, explicitStart bool, ok bool) {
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
		val := 0
		for j < len(line) && j <= 10 && line[j] >= '0' && line[j] <= '9' {
			val = val*10 + int(line[j]-'0')
			j++
		}
		if digits := j - 1; digits >= 1 && digits <= 9 {
			if t, ok := matchTaskSuffix(line, j); ok {
				return profile.Ordered, val, t, true, true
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

func isBlockStarter[S byteSeq](line S) bool {
	if len(line) == 0 {
		return false
	}
	switch line[0] {
	case '/':
		if len(line) >= 2 && line[1] == ' ' {
			return true
		}
		_, _, _, ok := matchSlashOpen(line)
		return ok
	case '=':
		_, _, ok := matchHeading(line)
		return ok
	case '-':
		if len(line) == 3 && line[1] == '-' && line[2] == '-' {
			return true
		}
		_, _, _, _, ok := matchListMarker(line)
		return ok
	case '+':
		_, _, _, _, ok := matchListMarker(line)
		return ok
	default:
		return false
	}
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

func isValidAnchor[S byteSeq](s S) bool {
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
	for j < len(s) && depth > 0 {
		switch c := s[j]; c {
		case ' ', '\t':
			if forbidSpace {
				return "", 0, true, false
			}
			j++
		case '\\':
			if j+1 < len(s) && (s[j+1] == '(' || s[j+1] == ')' || s[j+1] == '\\') {
				j += 2
			} else {
				j++
			}
		case '(':
			depth, j = depth+1, j+1
		case ')':
			depth, j = depth-1, j+1
		default:
			j++
		}
	}
	if depth != 0 {
		return "", 0, false, false
	}
	return unescapePair(s[start:j-1], '(', ')'), j, false, true
}

func matchInLink(s string, start int) (label, dest string, end int, foundClose, hitParenEOL, ok bool) {
	i := scanBracketSpan(s, start, true)
	if i < 0 {
		return "", "", 0, false, false, false
	}
	if i >= len(s) || s[i] != '(' {
		return "", "", 0, true, false, false
	}
	label, i = s[start+1:i-1], i+1
	if i < len(s) && s[i] == '<' {
		j := i + 1
		for j < len(s) && s[j] != '>' {
			if s[j] == '\\' && j+1 < len(s) && (s[j+1] == '>' || s[j+1] == '<' || s[j+1] == '\\') {
				j += 2
			} else {
				j++
			}
		}
		if j+1 >= len(s) || s[j+1] != ')' {
			return "", "", 0, true, j+1 >= len(s), false
		}
		return label, unescapePair(s[i+1:j], '<', '>'), j + 2, true, false, true
	}
	dest, end, hitSpace, ok := scanBalancedParens(s, i, true)
	return label, dest, end, true, !ok && !hitSpace, ok
}

func isKnownRichExt(kind string) bool {
	return kind == "ref" || kind == "ruby" || kind == "hl" || kind == "note" || kind == "fn"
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
	k := scanBracketSpan(s, j, kind != "math")
	if k < 0 {
		return "", "", "", 0, true, false, false
	}
	rawText = s[j+1 : k-1]
	if kind == "math" {
		rawText = unescapePair(rawText, '[', ']')
	}
	if !noParen && k < len(s) && s[k] == '(' {
		if a, m, _, matched := scanBalancedParens(s, k+1, false); matched {
			args, k = a, m
		} else {
			hitParenEOL = true
		}
	}
	return kind, rawText, args, k, false, hitParenEOL, true
}
