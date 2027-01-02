package syntax

import (
	"bytes"
	"strconv"
	"strings"
	"sync"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

var inEmitterPool = sync.Pool{
	New: func() any { return new(inEmitter) },
}

func acquireInEmitter(c *IncCodec, snap *doc.Snapshot) *inEmitter {
	e := inEmitterPool.Get().(*inEmitter)
	e.codec = c
	e.snap = snap
	e.buf.Reset()
	e.lineBuf.Reset()
	return e
}

func releaseInEmitter(e *inEmitter) {
	e.codec, e.snap = nil, nil
	e.buf = resetSlice(e.buf, 4<<20)
	e.lineBuf = resetSlice(e.lineBuf, 64<<10)
	e.itemsBuf = clearResetSlice(e.itemsBuf, 4096)
	e.lineItemsBuf = clearResetSlice(e.lineItemsBuf, 4096)
	e.tmpSegsBuf = clearResetSlice(e.tmpSegsBuf, 4096)
	e.flatSegsBuf = clearResetSlice(e.flatSegsBuf, 4096)
	e.childSegsBuf = clearResetSlice(e.childSegsBuf, 4096)
	inEmitterPool.Put(e)
}

func (c *IncCodec) emitPrepared(snap *doc.Snapshot) (e *inEmitter, untouched []byte, ok bool) {
	if snap == nil || snap.Root() == nil {
		return nil, nil, false
	}
	if sf, isUntouched := snap.UntouchedSource(); isUntouched && sf.Format == uint8(FormatIn) {
		return nil, sf.Bytes, len(sf.Bytes) > 0
	}
	root := snap.Root()
	children := root.Slot(0).Children()
	if len(children) == 0 {
		return nil, nil, false
	}
	e = acquireInEmitter(c, snap)
	c.emitInto(e, snap, root, children)
	return e, nil, true
}

func (c *IncCodec) emitRootBytes(root *doc.Node) ([]byte, error) {
	if root == nil {
		return nil, nil
	}
	children := root.Slot(0).Children()
	if len(children) == 0 {
		return nil, nil
	}
	e := acquireInEmitter(c, nil)
	defer releaseInEmitter(e)
	c.emitInto(e, nil, root, children)
	if e.buf.Len() == 0 {
		return nil, nil
	}
	return bytes.Clone(e.buf.Bytes()), nil
}

func (c *IncCodec) emitInto(e *inEmitter, snap *doc.Snapshot, root *doc.Node, children []*doc.Node) {
	var sf *doc.SourceFile
	if snap != nil {
		sf = snap.SourceFile()
	}
	useProv := sf != nil && sf.Format == uint8(FormatIn)
	if useProv {
		e.buf.Grow(len(sf.Bytes) + 64)
		if sf.HasBOM {
			e.buf.WriteString("\xEF\xBB\xBF")
		}
	} else {
		e.buf.Grow(max(len(children)*64, 256))
	}
	allUntouched := useProv
	for i, child := range children {
		var prov doc.Provenance
		var hasProv bool
		if useProv {
			prov, hasProv = e.provOf(child.ID())
		}
		if i > 0 {
			if hasProv && prov.LeadTrivia.Valid() {
				e.buf.Write(prov.LeadTrivia.Bytes())
			} else {
				e.buf.WriteString("\n\n")
			}
		} else if hasProv && prov.LeadTrivia.Valid() &&
			(prov.LeadTrivia.Start == 0 || (sf.HasBOM && prov.LeadTrivia.Start == 3)) {
			e.buf.Write(prov.LeadTrivia.Bytes())
		}
		forceOrd := i > 0 && isOrderedList(child) && isOrderedList(children[i-1])
		if e.canUseRaw(child, prov, hasProv, "", forceOrd) {
			e.buf.Write(prov.Raw.Bytes())
		} else {
			allUntouched = false
			e.emitBlock(child, "", forceOrd)
		}
	}
	if allUntouched {
		if rProv, ok := e.provOf(root.ID()); ok && rProv.TrailTrivia.Valid() {
			e.buf.Write(rProv.TrailTrivia.Bytes())
			return
		}
	}
	if bs := e.buf.Bytes(); len(bs) > 0 && bs[len(bs)-1] != '\n' {
		e.buf.WriteByte('\n')
	}
}

type inEmitter struct {
	codec        *IncCodec
	snap         *doc.Snapshot
	buf          byteBuf
	lineBuf      byteBuf
	itemsBuf     []doc.Item
	lineItemsBuf []doc.Item
	tmpSegsBuf   []emitSeg
	flatSegsBuf  []emitSeg
	childSegsBuf []emitSeg
}

func (e *inEmitter) emittedBytes() []byte { return e.buf.Bytes() }

func (e *inEmitter) provOf(id doc.ID) (doc.Provenance, bool) {
	if e.snap == nil {
		return doc.Provenance{}, false
	}
	return e.snap.Provenance(id)
}

func firstLineOf[S byteSeq](s S) S {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i]
		}
	}
	return s
}

func (e *inEmitter) fillItems(in *doc.Inline) []doc.Item {
	e.itemsBuf = readInlineItemsInto(e.itemsBuf, in)
	return e.itemsBuf
}

func writeKV(b *byteBuf, indent, key, val string) {
	b.WriteString(indent)
	b.WriteByte('/')
	b.WriteString(key)
	b.WriteString(" = ")
	b.WriteString(val)
	b.WriteByte('\n')
}

func (e *inEmitter) emitChildRawOrDirty(siblings []*doc.Node, idx int, indent string) (usedRaw bool) {
	child := siblings[idx]
	forceOrd := idx > 0 && isOrderedList(child) && isOrderedList(siblings[idx-1])
	prov, hasProv := e.provOf(child.ID())
	if e.canUseRaw(child, prov, hasProv, indent, forceOrd) {
		e.buf.Write(prov.Raw.Bytes())
		return true
	}
	e.emitBlock(child, indent, forceOrd)
	return false
}

func (e *inEmitter) canUseRaw(n *doc.Node, prov doc.Provenance, hasProv bool, indent string, forceOrdStart bool) bool {
	if !hasProv || !prov.Raw.Valid() || prov.Raw.File.Format != uint8(FormatIn) || prov.OrigPrefix != indent {
		return false
	}
	if forceOrdStart && isOrderedList(n) {
		_, _, _, explicit, _, ok := matchListMarker(stripIndent(firstLineOf(prov.Raw.Bytes()), len(indent)))
		return ok && explicit
	}
	return true
}

func isOrderedList(n *doc.Node) bool {
	if n == nil || n.Kind() != profile.List {
		return false
	}
	return profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet))) == profile.Ordered
}

func literalFenceWidth(body string) int {
	n := 1
	if body == "" {
		return n
	}
	for start, i := 0, 0; i <= len(body); i++ {
		if i == len(body) || body[i] == '\n' {
			if k := bareSlashLen(body[start:i]); k >= n {
				n = k + 1
			}
			start = i + 1
		}
	}
	return n
}

func (e *inEmitter) blockFenceWidth(n *doc.Node) int {
	switch n.Kind() {
	case profile.Divider:
		if attrText(n, profile.FieldAnchor) != "" {
			return 1
		}
	case profile.Code, profile.Math, profile.OpaqueBlock:
		return literalFenceWidth(n.Slot(0).Content().Text())
	case profile.Figure, profile.Table:
		return 1
	case profile.Quote, profile.Comment:
		if n.Kind() == profile.Quote && isCompactQuoteNode(n) {
			return 0
		}
		maxChild := 0
		for _, c := range n.Slot(0).Children() {
			maxChild = max(maxChild, e.maxSlashWidthInSubtree(c))
		}
		return maxChild + 1
	default:
		if rule := e.findCustomBlockRule(n); rule != nil {
			if _, _, body, ok := rule.Emit(n); ok {
				return literalFenceWidth(body)
			}
		}
	}
	return 0
}

func (e *inEmitter) maxSlashWidthInSubtree(n *doc.Node) int {
	w := e.blockFenceWidth(n)
	for _, sl := range n.Slots() {
		if !sl.IsInline() {
			for _, c := range sl.Children() {
				w = max(w, e.maxSlashWidthInSubtree(c))
			}
		}
	}
	return w
}

func isCompactQuoteNode(n *doc.Node) bool {
	if n.Kind() != profile.Quote || attrText(n, profile.FieldAnchor) != "" {
		return false
	}
	kids := n.Slot(0).Children()
	if len(kids) != 1 {
		return false
	}
	return kids[0].Kind() == profile.Paragraph || (kids[0].Kind() == profile.Quote && isCompactQuoteNode(kids[0]))
}

func (e *inEmitter) findCustomBlockRule(n *doc.Node) *SlashBlockRule {
	for _, r := range e.codec.blocks {
		if r.Emit != nil {
			if _, _, _, ok := r.Emit(n); ok {
				return r
			}
		}
	}
	return nil
}

func writeSlashLine(b *byteBuf, indent string, fenceN int, kind, args string) {
	b.WriteString(indent)
	writeRepeat(b, '/', fenceN)
	b.WriteString(kind)
	if args != "" {
		b.WriteByte(' ')
		b.WriteString(args)
	}
	b.WriteByte('\n')
}

func (e *inEmitter) emitInlineBlockLines(in *doc.Inline, firstPrefix, contPrefix, anchor string, escapeFirstBOL bool) {
	items := e.fillItems(in)
	if len(items) == 0 {
		e.buf.WriteString(firstPrefix)
		writeAnchorSuffix(&e.buf, false, anchor)
		return
	}
	emitOneLine := func(lineItems []doc.Item, lineIdx int, isLast bool) {
		if lineIdx > 0 {
			e.buf.WriteByte('\n')
			e.buf.WriteString(contPrefix)
		} else {
			e.buf.WriteString(firstPrefix)
		}
		e.lineBuf.Reset()
		e.emitInlineLineBuf(&e.lineBuf, lineItems, false, false, isLast && anchor == "")
		raw := e.lineBuf.Bytes()
		needBS := false
		if lineIdx > 0 || escapeFirstBOL {
			needBS = needsBOLEscape(raw, false, isLast && anchor == "")
		} else if isLast && anchor == "" && len(raw) > 0 && raw[0] == '^' && isValidAnchor(raw[1:]) {
			needBS = true
		}
		if needBS {
			e.buf.WriteByte('\\')
		}
		e.buf.Write(raw)
		if isLast {
			writeAnchorSuffix(&e.buf, needBS || len(raw) > 0, anchor)
		}
	}

	if strings.IndexByte(in.Text(), '\n') < 0 {
		emitOneLine(items, 0, true)
		return
	}
	totalLines := strings.Count(in.Text(), "\n") + 1
	lineIdx := 0
	e.lineItemsBuf = e.lineItemsBuf[:0]
	for _, it := range items {
		if it.Node != nil || strings.IndexByte(it.Text, '\n') < 0 {
			e.lineItemsBuf = append(e.lineItemsBuf, it)
			continue
		}
		rem := it.Text
		for {
			part, after, hasNL := strings.Cut(rem, "\n")
			if part != "" {
				e.lineItemsBuf = append(e.lineItemsBuf, doc.TextItem(part, it.Marks))
			}
			if !hasNL {
				break
			}
			emitOneLine(e.lineItemsBuf, lineIdx, lineIdx == totalLines-1)
			lineIdx++
			e.lineItemsBuf = e.lineItemsBuf[:0]
			rem = after
		}
	}
	emitOneLine(e.lineItemsBuf, lineIdx, true)
}

func (e *inEmitter) emitBlock(n *doc.Node, indent string, forceOrdStart bool) {
	switch n.Kind() {
	case profile.Meta:
		e.emitMetaNode(n)
	case profile.Heading:
		level, anchor := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6), attrText(n, profile.FieldAnchor)
		e.buf.WriteString(indent)
		writeRepeat(&e.buf, '=', level)
		e.buf.WriteByte(' ')
		e.lineBuf.Reset()
		e.emitInlineLineBuf(&e.lineBuf, e.fillItems(n.Slot(0).Content()), false, false, anchor == "")
		text := e.lineBuf.Bytes()
		needBS := anchor == "" && len(text) > 0 && text[0] == '^' && isValidAnchor(text[1:])
		if needBS {
			e.buf.WriteByte('\\')
		}
		e.buf.Write(text)
		writeAnchorSuffix(&e.buf, needBS || len(text) > 0, anchor)
	case profile.Paragraph:
		e.emitInlineBlockLines(n.Slot(0).Content(), indent, indent, attrText(n, profile.FieldAnchor), true)
	case profile.Divider:
		if anchor := attrText(n, profile.FieldAnchor); anchor != "" {
			writeSlashLine(&e.buf, indent, 1, "divider", "")
			writeKV(&e.buf, indent, "id", anchor)
			e.buf.WriteString(indent)
			e.buf.WriteByte('/')
			return
		}
		e.buf.WriteString(indent)
		e.buf.WriteString("---")
	case profile.Quote:
		if isCompactQuoteNode(n) {
			sub := acquireInEmitter(e.codec, e.snap)
			sub.emitBlock(n.Slot(0).Children()[0], "", false)
			for i, rem := 0, sub.buf.Bytes(); ; i++ {
				ln, after, more := bytes.Cut(rem, []byte{'\n'})
				if i > 0 {
					e.buf.WriteByte('\n')
				}
				e.buf.WriteString(indent)
				e.buf.WriteString("/ ")
				e.buf.Write(ln)
				if !more {
					break
				}
				rem = after
			}
			releaseInEmitter(sub)
			return
		}
		e.emitContainerSlashBlock("quote", n, indent)
	case profile.Comment:
		flavor := attrText(n, profile.FieldFlavor)
		if flavor != "scratch" {
			flavor = "comment"
		}
		e.emitContainerSlashBlock(flavor, n, indent)
	case profile.List:
		style, start := profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet))), attrInt(n, profile.FieldListStart, 1)
		for i, item := range n.Slot(0).Children() {
			if i > 0 {
				e.buf.WriteByte('\n')
			}
			prov, hasProv := e.provOf(item.ID())
			if e.canUseItemRaw(item, prov, hasProv, indent, style, start, i == 0, forceOrdStart) {
				e.buf.Write(prov.Raw.Bytes())
			} else {
				e.emitListItem(style, start, i == 0, forceOrdStart, item, indent)
			}
		}
	case profile.Code:
		emitLiteralSlashBlock(&e.buf, "code", attrText(n, profile.FieldInfo), attrText(n, profile.FieldAnchor), n.Slot(0).Content().Text(), indent, true)
	case profile.Math:
		dialect := ""
		if profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))) == profile.DialectTypst {
			dialect = "typst"
		}
		emitLiteralSlashBlock(&e.buf, "math", dialect, attrText(n, profile.FieldAnchor), n.Slot(0).Content().Text(), indent, true)
	case profile.OpaqueBlock:
		flavor, info, body := attrText(n, profile.FieldFlavor), attrText(n, profile.FieldInfo), n.Slot(0).Content().Text()
		if flavor == "raw" {
			emitLiteralSlashBlock(&e.buf, "raw", info, attrText(n, profile.FieldAnchor), body, indent, true)
		} else {
			if flavor == "" {
				flavor = "opaque"
			}
			if flavor == "ref" {
				info = ""
			}
			emitLiteralSlashBlock(&e.buf, flavor, info, "", body, indent, false)
		}
	case profile.Figure:
		e.emitFigureNode(n, indent)
	case profile.Table:
		e.emitTableNode(n, indent)
	default:
		if rule := e.findCustomBlockRule(n); rule != nil {
			if args, headers, body, ok := rule.Emit(n); ok {
				fw := literalFenceWidth(body)
				writeSlashLine(&e.buf, indent, fw, rule.Kind, args)
				for _, kv := range headers {
					writeKV(&e.buf, indent, kv.Key, kv.Value)
				}
				if body != "" {
					if _, _, isKV := matchHeaderKV(firstLineOf(body)); isKV {
						e.buf.WriteByte('\n')
					}
					writeIndentedBody(&e.buf, body, indent)
				}
				e.buf.WriteString(indent)
				writeRepeat(&e.buf, '/', fw)
			}
		}
	}
}

func (e *inEmitter) canUseItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, indent string, style profile.ListStyle, start int, first, forceOrdStart bool) bool {
	if !hasProv || !prov.Raw.Valid() || prov.Raw.File.Format != uint8(FormatIn) || prov.OrigPrefix != indent {
		return false
	}
	st, gotStart, gotTask, explicit, _, ok := matchListMarker(stripIndent(firstLineOf(prov.Raw.Bytes()), len(indent)))
	if !ok || st != style || gotTask != profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask))) {
		return false
	}
	if first && style == profile.Ordered {
		if (forceOrdStart && !explicit) || (start != 1 && (!explicit || gotStart != start)) || (start == 1 && explicit && gotStart != 1) {
			return false
		}
	}
	return true
}

func metaKVOf(rec doc.Attrs) (k, v string) {
	if fk, ok := rec.Get(profile.FieldMetaKey); ok {
		k = fk.Text()
	}
	if fv, ok := rec.Get(profile.FieldMetaValue); ok {
		v = fv.Text()
	}
	return k, v
}

func (e *inEmitter) emitMetaNode(n *doc.Node) {
	var records []doc.Attrs
	if v, ok := n.Attrs().Get(profile.FieldMetaEntries); ok && v.Kind() == doc.ValueList {
		records = v.Records()
	}
	fw := 1
	for _, rec := range records {
		if k, v := metaKVOf(rec); k == "" {
			if sl := bareSlashLen(v); sl >= fw {
				fw = sl + 1
			}
		}
	}
	writeSlashLine(&e.buf, "", fw, "meta", "")
	for _, rec := range records {
		if k, v := metaKVOf(rec); k == "" {
			e.buf.WriteString(v)
			e.buf.WriteByte('\n')
		} else {
			writeKV(&e.buf, "", k, v)
		}
	}
	writeRepeat(&e.buf, '/', fw)
}

func (e *inEmitter) emitListItem(style profile.ListStyle, start int, first, forceOrdStart bool, item *doc.Node, indent string) {
	task, anchor := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask))), attrText(item, profile.FieldAnchor)
	e.buf.WriteString(indent)
	if style == profile.Bullet {
		e.buf.WriteByte('-')
	} else {
		e.buf.WriteByte('+')
		if first && (start != 1 || forceOrdStart) {
			var numBuf [20]byte
			e.buf.Write(strconv.AppendInt(numBuf[:0], int64(start), 10))
		}
	}
	if task == profile.TaskOpen {
		e.buf.WriteString("- ")
	} else if task == profile.TaskDone {
		e.buf.WriteString("+ ")
	} else {
		e.buf.WriteByte(' ')
	}

	childIndent := spacesOf(len(indent) + 2)
	e.emitInlineBlockLines(item.Slot(0).Content(), "", childIndent, anchor, false)
	children := item.Slot(1).Children()
	for i, child := range children {
		if i == 0 && child.Kind() == profile.List {
			e.buf.WriteByte('\n')
		} else {
			e.buf.WriteString("\n\n")
		}
		e.emitChildRawOrDirty(children, i, childIndent)
	}
}

func writeIndentedBody(b *byteBuf, body, indent string) {
	for start, i := 0, 0; i <= len(body); i++ {
		if i == len(body) || body[i] == '\n' {
			if ln := body[start:i]; ln != "" {
				b.WriteString(indent)
				b.WriteString(ln)
			}
			b.WriteByte('\n')
			start = i + 1
		}
	}
}

func emitLiteralSlashBlock(b *byteBuf, kind, info, anchor, body, indent string, escapeArgs bool) {
	fw := literalFenceWidth(body)
	b.WriteString(indent)
	writeRepeat(b, '/', fw)
	b.WriteString(kind)
	if info != "" {
		b.WriteByte(' ')
		if escapeArgs {
			b.WriteString(escapeLiteralArgs(info, anchor == ""))
		} else {
			b.WriteString(info)
		}
	}
	if anchor != "" {
		b.WriteString(" ^")
		b.WriteString(anchor)
	}
	b.WriteByte('\n')
	if body != "" {
		writeIndentedBody(b, body, indent)
	}
	b.WriteString(indent)
	writeRepeat(b, '/', fw)
}

func (e *inEmitter) emitContainerSlashBlock(kind string, n *doc.Node, indent string) {
	fw := e.blockFenceWidth(n)
	writeSlashLine(&e.buf, indent, fw, kind, "")
	if anchor := attrText(n, profile.FieldAnchor); anchor != "" {
		writeKV(&e.buf, indent, "id", anchor)
	}
	if n.Kind() == profile.Comment {
		if author := attrText(n, profile.FieldAuthor); author != "" {
			writeKV(&e.buf, indent, "author", author)
		}
	}
	children := n.Slot(0).Children()
	if len(children) > 0 {
		bodyStart := e.buf.Len()
		for i := range children {
			if i > 0 {
				e.buf.WriteString("\n\n")
			}
			e.emitChildRawOrDirty(children, i, indent)
		}
		if _, _, isKV := matchHeaderKV(stripIndent(firstLineOf(e.buf.Bytes()[bodyStart:]), len(indent))); isKV {
			e.buf.WriteByte(0)
			bs := e.buf.Bytes()
			copy(bs[bodyStart+1:], bs[bodyStart:len(bs)-1])
			bs[bodyStart] = '\n'
		}
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	writeRepeat(&e.buf, '/', fw)
}

func (e *inEmitter) emitFigureNode(n *doc.Node, indent string) {
	media, anchor := attrText(n, profile.FieldMedia), attrText(n, profile.FieldAnchor)
	align := profile.Align(attrInt(n, profile.FieldAlign, int(profile.AlignCenter)))
	span, width, height := attrInt(n, profile.FieldSpan, 0), attrInt(n, profile.FieldWidth, 0), attrInt(n, profile.FieldHeight, 0)
	writeSlashLine(&e.buf, indent, 1, "figure", media)
	if anchor != "" {
		writeKV(&e.buf, indent, "id", anchor)
	}
	if align != profile.AlignCenter {
		writeKV(&e.buf, indent, "align", alignName(align))
	}
	if span > 0 {
		writeKV(&e.buf, indent, "span", strconv.Itoa(span))
	}
	if width > 0 && height > 0 {
		writeKV(&e.buf, indent, "size", strconv.Itoa(width)+"x"+strconv.Itoa(height))
	}
	if capIn := n.Slot(0).Content(); capIn != nil && capIn.Len() > 0 {
		e.buf.WriteString(indent)
		e.lineBuf.Reset()
		e.emitInlineLineBuf(&e.lineBuf, e.fillItems(capIn), false, false, false)
		raw := e.lineBuf.Bytes()
		if needsBOLEscape(raw, true, false) {
			e.buf.WriteByte('\\')
		}
		e.buf.Write(raw)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	e.buf.WriteByte('/')
}

func (e *inEmitter) emitTableNode(n *doc.Node, indent string) {
	anchor, hasHeader := attrText(n, profile.FieldAnchor), attrBool(n, profile.FieldHeader, true)
	var colRecs []doc.Attrs
	if v, ok := n.Attrs().Get(profile.FieldColumns); ok && v.Kind() == doc.ValueList {
		colRecs = v.Records()
	}
	e.buf.WriteString(indent)
	e.buf.WriteString("/table\n")
	if anchor != "" {
		writeKV(&e.buf, indent, "id", anchor)
	}
	nonDefault := false
	for _, rec := range colRecs {
		if c := tableColSpecOf(rec); c.align != profile.AlignStart || c.width != 0 || c.fit {
			nonDefault = true
			break
		}
	}
	if nonDefault {
		e.buf.WriteString(indent)
		e.buf.WriteString("/columns = ")
		for i, rec := range colRecs {
			if i > 0 {
				e.buf.WriteString(", ")
			}
			c := tableColSpecOf(rec)
			e.buf.WriteString(alignName(c.align))
			if c.width > 0 {
				e.buf.WriteByte(' ')
				var numBuf [20]byte
				e.buf.Write(strconv.AppendInt(numBuf[:0], int64(c.width), 10))
			}
			if c.fit {
				e.buf.WriteString(" fit")
			}
		}
		e.buf.WriteByte('\n')
	}
	if !hasHeader {
		writeKV(&e.buf, indent, "header", "false")
	}
	numCols := len(colRecs)
	for _, row := range n.Slot(0).Children() {
		cells := row.Slot(0).Children()
		hasMultiLine := false
		for j := range min(numCols, len(cells)) {
			if strings.IndexByte(cells[j].Slot(0).Content().Text(), '\n') >= 0 {
				hasMultiLine = true
				break
			}
		}
		if !hasMultiLine {
			e.buf.WriteString(indent)
			e.buf.WriteString("| ")
			for j := range numCols {
				if j > 0 {
					e.buf.WriteString(" | ")
				}
				if j < len(cells) {
					if in := cells[j].Slot(0).Content(); in != nil && in.Len() > 0 {
						e.lineBuf.Reset()
						e.emitInlineLineBuf(&e.lineBuf, e.fillItems(in), true, false, false)
						e.buf.Write(e.lineBuf.Bytes())
					}
				}
			}
			e.buf.WriteString(" |\n")
			continue
		}
		cellLines := make([][]string, numCols)
		maxLines := 1
		for j := range numCols {
			if j < len(cells) {
				if items := docItemsOf(cells[j].Slot(0).Content()); len(items) > 0 {
					parts := splitDocItemsByNewline(items)
					ss := make([]string, len(parts))
					for k, p := range parts {
						e.lineBuf.Reset()
						e.emitInlineLineBuf(&e.lineBuf, p, true, false, false)
						ss[k] = e.lineBuf.String()
					}
					cellLines[j] = ss
					maxLines = max(maxLines, len(ss))
					continue
				}
			}
			cellLines[j] = []string{""}
		}
		for ln := range maxLines {
			e.buf.WriteString(indent)
			if ln == 0 {
				e.buf.WriteString("| ")
			} else {
				e.buf.WriteString("|+ ")
			}
			for j := range numCols {
				if j > 0 {
					e.buf.WriteString(" | ")
				}
				if ln < len(cellLines[j]) {
					val := cellLines[j][ln]
					if ln > 0 && val == "" {
						val = `\`
					} else if ln > 0 && val == `\` {
						val = `\\`
					}
					e.buf.WriteString(val)
				}
			}
			e.buf.WriteString(" |\n")
		}
	}
	e.buf.WriteString(indent)
	e.buf.WriteByte('/')
}

func alignName(a profile.Align) string {
	switch a {
	case profile.AlignCenter:
		return "center"
	case profile.AlignEnd:
		return "end"
	default:
		return "start"
	}
}

func writeBackslashRun(b *byteBuf, k int, needDouble bool) {
	if k == 1 && !needDouble {
		b.WriteByte('\\')
	} else {
		writeRepeat(b, '\\', 2*k)
	}
}

func escapeLiteralArgs(s string, checkTrailingAnchor bool) string {
	out := s
	if strings.IndexByte(s, '\\') >= 0 {
		var b byteBuf
		b.Grow(len(s))
		for i := 0; i < len(s); {
			if s[i] == '\\' {
				k := countRun(s, i, '\\')
				var next byte
				if i+k < len(s) {
					next = s[i+k]
				}
				writeBackslashRun(&b, k, next == '^' || next == '\\')
				i += k
				continue
			}
			b.WriteByte(s[i])
			i++
		}
		out = b.String()
	}
	if checkTrailingAnchor {
		if idx := trailingAnchorPos(out); idx > 0 {
			out = out[:idx] + `\^` + out[idx+1:]
		}
		if out != "" && out[0] == '^' && isValidAnchor(out[1:]) {
			out = `\` + out
		}
	}
	return out
}

func writeAnchorSuffix(b *byteBuf, hasText bool, anchor string) {
	if anchor == "" {
		return
	}
	if hasText {
		b.WriteByte(' ')
	}
	b.WriteByte('^')
	b.WriteString(anchor)
}

func needsBOLEscape[S byteSeq](line S, inStructured, checkBareAnchor bool) bool {
	if len(line) == 0 {
		return false
	}
	if isBlockStarter(line) || bareSlashLen(line) > 0 {
		return true
	}
	if inStructured {
		if _, _, ok := matchHeaderKV(line); ok {
			return true
		}
	}
	if checkBareAnchor && line[0] == '^' && isValidAnchor(line[1:]) {
		return true
	}
	return false
}
