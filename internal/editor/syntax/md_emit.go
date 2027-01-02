package syntax

import (
	"strconv"
	"strings"
	"sync"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

var mdEmitterPool = sync.Pool{
	New: func() any { return new(mdEmitter) },
}

func acquireMDEmitter(snap *doc.Snapshot, picture func(string) string, loss *LossReport, export bool) *mdEmitter {
	e := mdEmitterPool.Get().(*mdEmitter)
	e.snap, e.eol, e.picture, e.loss, e.export = snap, "\n", picture, loss, export
	e.buf.Reset()
	e.lineBuf.Reset()
	if !export && snap != nil {
		if sf := snap.SourceFile(); sf != nil && sf.Format == uint8(FormatMarkdown) {
			if sf.HasCRLF {
				e.eol = "\r\n"
			}
			e.buf.Grow(len(sf.Bytes) + 64)
		}
	}
	return e
}

func releaseMDEmitter(e *mdEmitter) {
	e.snap, e.picture, e.loss, e.export = nil, nil, nil, false
	e.buf = resetSlice(e.buf, 4<<20)
	e.lineBuf = resetSlice(e.lineBuf, 64<<10)
	e.itemBuf = clearResetSlice(e.itemBuf, 4096)
	e.emitBuf = clearResetSlice(e.emitBuf, 4096)
	mdEmitterPool.Put(e)
}

func (c *MDCodec) emitPrepared(snap *doc.Snapshot) (e *mdEmitter, untouched []byte, ok bool) {
	if snap == nil || snap.Root() == nil {
		return nil, nil, false
	}
	if sf, isUntouched := snap.UntouchedSource(); isUntouched && sf.Format == uint8(FormatMarkdown) {
		return nil, sf.Bytes, len(sf.Bytes) > 0
	}
	e = acquireMDEmitter(snap, nil, nil, false)
	e.emitDocument(snap.Root(), false)
	return e, nil, true
}

type mdEmitter struct {
	snap    *doc.Snapshot
	buf     byteBuf
	lineBuf byteBuf
	eol     string
	picture func(media string) string
	loss    *LossReport
	export  bool

	itemBuf []doc.Item
	emitBuf []mdEmitItem
}

func (e *mdEmitter) emittedBytes() []byte { return e.buf.Bytes() }

func (e *mdEmitter) readInlineItems(in *doc.Inline) []doc.Item {
	e.itemBuf = readInlineItemsInto(e.itemBuf, in)
	return e.itemBuf
}

func (e *mdEmitter) emitInlineTo(b *byteBuf, in *doc.Inline, inTable bool) {
	items := e.readInlineItems(in)
	if len(items) == 0 {
		return
	}
	e.emitMDEmitListTo(b, e.buildMDEmitItems(items, true), inTable)
}

func (e *mdEmitter) provOf(id doc.ID) (doc.Provenance, bool) {
	if e.export || e.snap == nil {
		return doc.Provenance{}, false
	}
	if sf := e.snap.SourceFile(); sf != nil && sf.Format != uint8(FormatMarkdown) {
		return doc.Provenance{}, false
	}
	return e.snap.Provenance(id)
}

func (e *mdEmitter) emitDocument(root *doc.Node, stripExportOnly bool) {
	var blocks []*doc.Node
	if !stripExportOnly && root.NumSlots() == 1 && !root.Slot(0).IsInline() {
		blocks = root.Slot(0).Children()
	} else {
		for _, sl := range root.Slots() {
			if sl.IsInline() {
				continue
			}
			for _, child := range sl.Children() {
				if stripExportOnly {
					if child.Kind() == profile.Meta {
						e.loss.add("meta", "stripped /meta header block on Markdown export")
						continue
					}
					if child.Kind() == profile.Comment {
						e.loss.add("comment", "stripped writing-only /comment block on Markdown export")
						continue
					}
				}
				blocks = append(blocks, child)
			}
		}
	}
	if len(blocks) == 0 {
		if rProv, ok := e.provOf(root.ID()); ok && rProv.TrailTrivia.Valid() {
			e.buf.Write(rProv.TrailTrivia.Bytes())
		}
		return
	}
	for i, blk := range blocks {
		prov, hasProv := e.provOf(blk.ID())
		if i == 0 {
			if hasProv && prov.LeadTrivia.Valid() && prov.LeadTrivia.Start == 0 {
				e.buf.Write(prov.LeadTrivia.Bytes())
			} else if !e.export && e.snap != nil && e.snap.SourceFile() != nil && e.snap.SourceFile().Format == uint8(FormatMarkdown) && e.snap.SourceFile().HasBOM {
				e.buf.WriteString("\xEF\xBB\xBF")
			}
		} else if hasProv && prov.LeadTrivia.Valid() && prov.LeadTrivia.Len() > 0 {
			e.buf.Write(prov.LeadTrivia.Bytes())
		} else {
			e.buf.WriteString(e.eol)
			e.buf.WriteString(e.eol)
		}
		e.emitBlock(blk, "")
	}
	if rProv, ok := e.provOf(root.ID()); ok && rProv.TrailTrivia.Valid() {
		e.buf.Write(rProv.TrailTrivia.Bytes())
	} else if bs := e.buf.Bytes(); len(bs) > 0 && bs[len(bs)-1] != '\n' {
		e.buf.WriteString(e.eol)
	}
}

func (e *mdEmitter) emitRawOrPrefix(prov doc.Provenance, curPrefix string) {
	if prov.OrigPrefix == curPrefix {
		e.buf.Write(prov.Raw.Bytes())
	} else {
		rewriteMDRawPrefix(&e.buf, prov.Raw.Bytes(), prov.OrigPrefix, curPrefix)
	}
}

func (e *mdEmitter) emitFenced(delim byte, minLen int, info, body, curPrefix string) {
	fLen := max(minLen, maxCharRun(body, delim)+1)
	e.buf.WriteString(curPrefix)
	writeRepeat(&e.buf, delim, fLen)
	e.buf.WriteString(info)
	e.buf.WriteString(e.eol)
	if body != "" {
		writeMDLines(&e.buf, body, curPrefix, e.eol, false, false)
		e.buf.WriteString(e.eol)
	}
	e.buf.WriteString(curPrefix)
	writeRepeat(&e.buf, delim, fLen)
}

func (e *mdEmitter) emitQuotedChildren(n *doc.Node, curPrefix string) {
	childPrefix := curPrefix + "> "
	for i, child := range n.Slot(0).Children() {
		if i > 0 {
			e.buf.WriteString(e.eol)
			writeMDBlankPrefix(&e.buf, childPrefix)
			e.buf.WriteString(e.eol)
		}
		e.emitBlock(child, childPrefix)
	}
}

func (e *mdEmitter) emitBlock(n *doc.Node, curPrefix string) {
	if n == nil {
		return
	}
	if e.loss != nil && attrText(n, profile.FieldAnchor) != "" {
		e.loss.add("anchor", "dropped block anchor ^"+attrText(n, profile.FieldAnchor))
	}
	prov, hasProv := e.provOf(n.ID())
	if hasProv && prov.Raw.Valid() {
		e.emitRawOrPrefix(prov, curPrefix)
		return
	}

	switch n.Kind() {
	case profile.Paragraph:
		in := n.Slot(0).Content()
		items := e.readInlineItems(in)
		list := e.buildMDEmitItems(items, true)
		if curPrefix == "" && e.eol == "\n" && mdEmitListSafeDirectParagraph(list) {
			e.emitMDEmitListTo(&e.buf, list, false)
			return
		}
		writeMDLines(&e.buf, e.emitMDEmitList(list, false), curPrefix, e.eol, false, true)
	case profile.Heading:
		level := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6)
		in := n.Slot(0).Content()
		if hasProv && prov.Style.Variant == variantHeadingSetext && level <= 2 {
			text := e.emitInlineItems(e.readInlineItems(in), false)
			delim := byte('=')
			if level == 2 {
				delim = '-'
			}
			writeMDLines(&e.buf, text, curPrefix, e.eol, false, false)
			e.buf.WriteString(e.eol)
			e.buf.WriteString(curPrefix)
			writeRepeat(&e.buf, delim, max(int(prov.Style.FenceLen), 3))
			return
		}
		e.buf.WriteString(curPrefix)
		writeRepeat(&e.buf, '#', level)
		items := e.readInlineItems(in)
		if len(items) > 0 {
			list := e.buildMDEmitItems(items, true)
			if len(list) > 0 && mdEmitListSingleLine(list) {
				e.buf.WriteByte(' ')
				e.emitMDEmitListTo(&e.buf, list, false)
			} else if text := e.emitMDEmitList(list, false); text != "" {
				e.buf.WriteByte(' ')
				e.buf.WriteString(strings.ReplaceAll(text, "\n", " "))
			}
		}
	case profile.Divider:
		delim := prov.Style.Delim
		if delim != '-' && delim != '*' && delim != '_' {
			delim = '-'
		}
		e.buf.WriteString(curPrefix)
		writeRepeat(&e.buf, delim, 3)
	case profile.Code:
		body, info := n.Slot(0).Content().Text(), attrText(n, profile.FieldInfo)
		if hasProv && prov.Style.Variant == variantCodeIndented && info == "" {
			writeMDLines(&e.buf, body, curPrefix+"    ", e.eol, false, false)
			return
		}
		delim := prov.Style.Delim
		if delim != '`' && delim != '~' {
			delim = '`'
		}
		e.emitFenced(delim, max(int(prov.Style.FenceLen), 3), info, body, curPrefix)
	case profile.Math:
		body, info := n.Slot(0).Content().Text(), ""
		if profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))) == profile.DialectTypst {
			info = "typst"
			e.loss.add("math.typst", "exported Typst display math block as $$typst fence")
		}
		e.emitFenced('$', max(int(prov.Style.FenceLen), 2), info, body, curPrefix)
	case profile.Figure:
		media := attrText(n, profile.FieldMedia)
		dest := media
		if e.picture != nil {
			dest = e.picture(media)
		}
		if e.loss != nil && (attrInt(n, profile.FieldSpan, 0) > 0 || attrInt(n, profile.FieldWidth, 0) > 0 ||
			profile.Align(attrInt(n, profile.FieldAlign, int(profile.AlignCenter))) != profile.AlignCenter) {
			e.loss.add("figure.layout", "dropped figure span/size/align layout attributes")
		}
		e.buf.WriteString(curPrefix)
		e.buf.WriteString("![")
		e.emitInlineTo(&e.buf, n.Slot(0).Content(), false)
		e.buf.WriteString("](")
		if prov.Style.Flags&mdFlagAngleDest != 0 || needsMDAngleDest(dest) {
			e.buf.WriteByte('<')
			e.buf.WriteString(dest)
			e.buf.WriteByte('>')
		} else {
			e.buf.WriteString(dest)
		}
		e.buf.WriteByte(')')
	case profile.Table:
		e.emitDirtyGFMTable(n, curPrefix)
	case profile.OpaqueBlock:
		lit, flavor := n.Slot(0).Content().Text(), attrText(n, profile.FieldFlavor)
		if e.export && flavor != "html" && flavor != "raw" && flavor != "refdef" && flavor != "frontmatter" && flavor != "footnote" {
			e.loss.add("ext.block", "downgraded unknown .in block /"+flavor+" to fenced code")
			e.emitFenced('`', 3, flavor, lit, curPrefix)
			return
		}
		writeMDLines(&e.buf, lit, curPrefix, e.eol, false, false)
	case profile.Quote:
		e.emitQuotedChildren(n, curPrefix)
	case profile.Comment:
		if !e.export {
			e.emitQuotedChildren(n, curPrefix)
		}
	case profile.List:
		style := profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet)))
		start, delim := attrInt(n, profile.FieldListStart, 1), prov.Style.Delim
		if style == profile.Bullet {
			if delim != '-' && delim != '*' && delim != '+' {
				delim = '-'
			}
		} else if delim != '.' && delim != ')' {
			delim = '.'
		}
		loose := prov.Style.Variant == variantListLoose
		for i, item := range n.Slot(0).Children() {
			cProv, hasCProv := e.provOf(item.ID())
			if i > 0 {
				if hasCProv && cProv.LeadTrivia.Valid() && cProv.LeadTrivia.Len() > 0 && cProv.OrigPrefix == curPrefix {
					e.buf.Write(cProv.LeadTrivia.Bytes())
				} else if loose {
					e.buf.WriteString(e.eol)
					writeMDBlankPrefix(&e.buf, curPrefix)
					e.buf.WriteString(e.eol)
				} else {
					e.buf.WriteString(e.eol)
				}
			}
			if e.canUseMDItemRaw(item, cProv, hasCProv, style, delim) {
				e.emitRawOrPrefix(cProv, curPrefix)
				continue
			}
			e.emitDirtyListItem(item, style, start+i, delim, curPrefix)
		}
	}
}

func (e *mdEmitter) canUseMDItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, style profile.ListStyle, delim byte) bool {
	if !hasProv || !prov.Raw.Valid() {
		return false
	}
	raw := prov.Raw.Bytes()
	line0 := raw[:findNewline(raw)]
	if len(line0) > 0 && line0[len(line0)-1] == '\r' {
		line0 = line0[:len(line0)-1]
	}
	line0 = stripOrigMDPrefix(line0, prov.OrigPrefix)
	_, st := countMDIndentCols(line0)
	if st >= len(line0) {
		return false
	}
	gotStyle, _, gotDelim, mLen, ok := matchMDListMarker(line0[st:])
	if !ok || gotStyle != style || gotDelim != delim {
		return false
	}
	gotTask, _, _ := parseMDTask(line0[st+mLen:])
	return gotTask == profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask)))
}

func (e *mdEmitter) emitDirtyListItem(item *doc.Node, style profile.ListStyle, num int, delim byte, curPrefix string) {
	prov, _ := e.provOf(item.ID())
	var markerLen int
	e.buf.WriteString(curPrefix)
	if style == profile.Bullet {
		e.buf.WriteByte(delim)
		e.buf.WriteByte(' ')
		markerLen = 2
	} else {
		var numBuf [24]byte
		ns := strconv.AppendInt(numBuf[:0], int64(num), 10)
		e.buf.Write(ns)
		e.buf.WriteByte(delim)
		e.buf.WriteByte(' ')
		markerLen = len(ns) + 2
	}
	switch profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask))) {
	case profile.TaskOpen:
		e.buf.WriteString("[ ] ")
	case profile.TaskDone:
		if prov.Style.Flags&mdFlagUpperTaskX != 0 {
			e.buf.WriteString("[X] ")
		} else {
			e.buf.WriteString("[x] ")
		}
	}

	headIn, bodyChildren := item.Slot(0).Content(), item.Slot(1).Children()
	startBody := 0
	var childPrefix string
	getChildPrefix := func() string {
		if childPrefix == "" {
			childPrefix = appendMDIndentPrefix(curPrefix, markerLen)
		}
		return childPrefix
	}
	if headIn != nil && headIn.Len() > 0 {
		items := e.readInlineItems(headIn)
		list := e.buildMDEmitItems(items, true)
		if mdEmitListSingleLine(list) {
			e.emitMDEmitListTo(&e.buf, list, false)
		} else {
			writeMDLines(&e.buf, e.emitMDEmitList(list, false), getChildPrefix(), e.eol, true, false)
		}
	} else if len(bodyChildren) > 0 {
		sub := acquireMDEmitter(e.snap, e.picture, e.loss, e.export)
		sub.eol = e.eol
		sub.emitBlock(bodyChildren[0], "")
		writeMDLines(&e.buf, sub.buf.String(), getChildPrefix(), e.eol, true, false)
		releaseMDEmitter(sub)
		startBody = 1
	}
	if startBody < len(bodyChildren) {
		cp := getChildPrefix()
		for _, child := range bodyChildren[startBody:] {
			e.buf.WriteString(e.eol)
			if child.Kind() != profile.List {
				writeMDBlankPrefix(&e.buf, curPrefix)
				e.buf.WriteString(e.eol)
			}
			e.emitBlock(child, cp)
		}
	}
}

func (e *mdEmitter) emitDirtyGFMTable(n *doc.Node, curPrefix string) {
	v, ok := n.Attrs().Get(profile.FieldColumns)
	if !ok || v.Kind() != doc.ValueList {
		return
	}
	recs := v.Records()
	if e.loss != nil {
		if !attrBool(n, profile.FieldHeader, true) {
			e.loss.add("table.header", "GFM tables require a header row")
		}
		for _, rec := range recs {
			if c := tableColSpecOf(rec); c.width > 0 || c.fit {
				e.loss.add("table.layout", "dropped table column width/fit attributes")
				break
			}
		}
	}
	numCols := len(recs)
	if numCols == 0 {
		return
	}
	for r, row := range n.Slot(0).Children() {
		if r > 0 {
			e.buf.WriteString(e.eol)
		}
		cells := row.Slot(0).Children()
		e.buf.WriteString(curPrefix)
		e.buf.WriteByte('|')
		for c := range numCols {
			e.buf.WriteByte(' ')
			if c < len(cells) {
				e.emitInlineTo(&e.buf, cells[c].Slot(0).Content(), true)
			}
			e.buf.WriteString(" |")
		}
		if r == 0 {
			e.buf.WriteString(e.eol)
			e.buf.WriteString(curPrefix)
			e.buf.WriteByte('|')
			for c := range numCols {
				switch tableColSpecOf(recs[c]).align {
				case profile.AlignCenter:
					e.buf.WriteString(" :---: |")
				case profile.AlignEnd:
					e.buf.WriteString(" ---: |")
				default:
					e.buf.WriteString(" --- |")
				}
			}
		}
	}
}

// --- Mechanical Container Prefix Rewriting (§2.3) -----------------------

func rewriteMDRawPrefix(b *byteBuf, raw []byte, origPrefix, curPrefix string) {
	for pos, n := 0, len(raw); pos <= n; {
		rawLine, contentEnd, lineEnd, next := nextLineBytes(raw, pos)
		if line := stripOrigMDPrefix(rawLine, origPrefix); len(line) == 0 {
			writeMDBlankPrefix(b, curPrefix)
		} else {
			b.WriteString(curPrefix)
			b.Write(line)
		}
		if lineEnd >= n {
			break
		}
		b.Write(raw[contentEnd : lineEnd+1])
		pos = next
		if pos == n {
			break
		}
	}
}

func stripOrigMDPrefix(line []byte, origPrefix string) []byte {
	if origPrefix == "" {
		return line
	}
	i := 0
	for p := 0; p < len(origPrefix); {
		if origPrefix[p] == '>' {
			sp := 0
			for i+sp < len(line) && sp < 3 && line[i+sp] == ' ' {
				sp++
			}
			if i+sp < len(line) && line[i+sp] == '>' {
				i += sp + 1
				if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
					i++
				}
			}
			p++
			if p < len(origPrefix) && origPrefix[p] == ' ' {
				p++
			}
		} else if origPrefix[p] == ' ' {
			want := countRun(origPrefix, p, ' ')
			p += want
			i += stripMDIndentCols(line[i:], want)
		} else {
			p++
		}
	}
	return line[i:]
}

func writeMDBlankPrefix(b *byteBuf, prefix string) {
	end := len(prefix)
	for end > 0 && prefix[end-1] == ' ' {
		end--
	}
	b.WriteString(prefix[:end])
}

func writeMDLines(b *byteBuf, text, prefix, eol string, skipFirstPrefix, escapeBOL bool) {
	for i, rem := 0, text; ; i++ {
		if i > 0 {
			b.WriteString(eol)
		}
		ln, after, more := strings.Cut(rem, "\n")
		ln = strings.TrimSuffix(ln, "\r")
		if escapeBOL && ln != "" {
			ln = escapeMDBOLIfNeeded(ln)
		}
		if i == 0 && skipFirstPrefix {
			b.WriteString(ln)
		} else if ln == "" {
			writeMDBlankPrefix(b, prefix)
		} else {
			b.WriteString(prefix)
			b.WriteString(ln)
		}
		if !more {
			break
		}
		rem = after
	}
}
