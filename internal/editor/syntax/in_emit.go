package syntax

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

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
	e.codec = nil
	e.snap = nil
	if e.buf.Cap() > 4<<20 {
		e.buf = bytes.Buffer{}
	} else {
		e.buf.Reset()
	}
	if e.lineBuf.Cap() > 64<<10 {
		e.lineBuf = bytes.Buffer{}
	} else {
		e.lineBuf.Reset()
	}
	if cap(e.itemsBuf) > 4096 {
		e.itemsBuf = nil
	} else {
		clear(e.itemsBuf[:cap(e.itemsBuf)])
		e.itemsBuf = e.itemsBuf[:0]
	}
	if cap(e.lineItemsBuf) > 4096 {
		e.lineItemsBuf = nil
	} else {
		clear(e.lineItemsBuf[:cap(e.lineItemsBuf)])
		e.lineItemsBuf = e.lineItemsBuf[:0]
	}
	if cap(e.tmpSegsBuf) > 4096 {
		e.tmpSegsBuf = nil
	} else {
		clear(e.tmpSegsBuf[:cap(e.tmpSegsBuf)])
		e.tmpSegsBuf = e.tmpSegsBuf[:0]
	}
	if cap(e.flatSegsBuf) > 4096 {
		e.flatSegsBuf = nil
	} else {
		clear(e.flatSegsBuf[:cap(e.flatSegsBuf)])
		e.flatSegsBuf = e.flatSegsBuf[:0]
	}
	if cap(e.childSegsBuf) > 4096 {
		e.childSegsBuf = nil
	} else {
		clear(e.childSegsBuf[:cap(e.childSegsBuf)])
		e.childSegsBuf = e.childSegsBuf[:0]
	}
	inEmitterPool.Put(e)
}

func (c *IncCodec) emit(w io.Writer, snap *doc.Snapshot) error {
	if snap == nil || snap.Root() == nil {
		return nil
	}
	if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(FormatIn) {
		_, err := w.Write(sf.Bytes)
		return err
	}
	root := snap.Root()
	children := root.Slot(0).Children()
	if len(children) == 0 {
		return nil
	}
	e := acquireInEmitter(c, snap)
	defer releaseInEmitter(e)
	c.emitInto(e, snap, root, children)
	if e.buf.Len() == 0 {
		return nil
	}
	_, err := w.Write(e.buf.Bytes())
	return err
}

func (c *IncCodec) emitBytes(snap *doc.Snapshot) ([]byte, error) {
	if snap == nil || snap.Root() == nil {
		return nil, nil
	}
	if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(FormatIn) {
		if len(sf.Bytes) == 0 {
			return nil, nil
		}
		return bytes.Clone(sf.Bytes), nil
	}
	root := snap.Root()
	children := root.Slot(0).Children()
	if len(children) == 0 {
		return nil, nil
	}
	e := acquireInEmitter(c, snap)
	defer releaseInEmitter(e)
	c.emitInto(e, snap, root, children)
	if e.buf.Len() == 0 {
		return nil, nil
	}
	return bytes.Clone(e.buf.Bytes()), nil
}

func (c *IncCodec) emitInto(e *inEmitter, snap *doc.Snapshot, root *doc.Node, children []*doc.Node) {
	sf := snap.SourceFile()
	useProv := sf != nil && sf.Format == uint8(FormatIn)
	if useProv {
		if e.buf.Cap() < len(sf.Bytes)+64 {
			e.buf.Grow(len(sf.Bytes) + 64)
		}
		if sf.HasBOM {
			e.buf.WriteString("\xEF\xBB\xBF")
		}
	} else if want := max(len(children)*64, 256); e.buf.Cap() < want {
		e.buf.Grow(want)
	}
	allUntouched := useProv
	for i, child := range children {
		var prov doc.Provenance
		var hasProv bool
		if useProv {
			prov, hasProv = snap.Provenance(child.ID())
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
		if rProv, ok := snap.Provenance(root.ID()); ok && rProv.TrailTrivia.Valid() {
			e.buf.Write(rProv.TrailTrivia.Bytes())
		} else if bs := e.buf.Bytes(); len(bs) > 0 && bs[len(bs)-1] != '\n' {
			e.buf.WriteByte('\n')
		}
	} else if bs := e.buf.Bytes(); len(bs) > 0 && bs[len(bs)-1] != '\n' {
		e.buf.WriteByte('\n')
	}
}

type inEmitter struct {
	codec        *IncCodec
	snap         *doc.Snapshot
	buf          bytes.Buffer
	lineBuf      bytes.Buffer
	itemsBuf     []doc.Item
	lineItemsBuf []doc.Item
	tmpSegsBuf   []emitSeg
	flatSegsBuf  []emitSeg
	childSegsBuf []emitSeg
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
	e.itemsBuf = e.itemsBuf[:0]
	if in == nil || in.Len() == 0 {
		return nil
	}
	in.Each(func(_ int, it doc.Item) bool {
		e.itemsBuf = append(e.itemsBuf, it)
		return true
	})
	return e.itemsBuf
}

func writeKV(b *bytes.Buffer, indent, key, val string) {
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
	prov, hasProv := e.snap.Provenance(child.ID())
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
		_, _, _, explicit, ok := matchListMarker(stripIndent(firstLineOf(prov.Raw.Bytes()), len(indent)))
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

func writeSlashLine(b *bytes.Buffer, indent string, fenceN int, kind, args string) {
	b.WriteString(indent)
	writeRepeatBuf(b, '/', fenceN)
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
		writeRepeatBuf(&e.buf, '=', level)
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
			sub := &inEmitter{codec: e.codec, snap: e.snap}
			sub.emitBlock(n.Slot(0).Children()[0], "", false)
			s := sub.buf.String()
			for i := 0; ; i++ {
				ln, after, hasNL := strings.Cut(s, "\n")
				if i > 0 {
					e.buf.WriteByte('\n')
				}
				e.buf.WriteString(indent)
				e.buf.WriteString("/ ")
				e.buf.WriteString(ln)
				if !hasNL {
					break
				}
				s = after
			}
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
			prov, hasProv := e.snap.Provenance(item.ID())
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
				writeRepeatBuf(&e.buf, '/', fw)
			}
		}
	}
}

func (e *inEmitter) canUseItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, indent string, style profile.ListStyle, start int, first, forceOrdStart bool) bool {
	if !hasProv || !prov.Raw.Valid() || prov.Raw.File.Format != uint8(FormatIn) || prov.OrigPrefix != indent {
		return false
	}
	st, gotStart, gotTask, explicit, ok := matchListMarker(stripIndent(firstLineOf(prov.Raw.Bytes()), len(indent)))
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
	writeRepeatBuf(&e.buf, '/', fw)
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

func writeIndentedBody(b *bytes.Buffer, body, indent string) {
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

func emitLiteralSlashBlock(b *bytes.Buffer, kind, info, anchor, body, indent string, escapeArgs bool) {
	fw := literalFenceWidth(body)
	b.WriteString(indent)
	writeRepeatBuf(b, '/', fw)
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
	writeRepeatBuf(b, '/', fw)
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
		sub := acquireInEmitter(e.codec, e.snap)
		for i := range children {
			if i > 0 {
				sub.buf.WriteString("\n\n")
			}
			sub.emitChildRawOrDirty(children, i, indent)
		}
		bs := sub.buf.Bytes()
		if _, _, isKV := matchHeaderKV(stripIndent(firstLineOf(bs), len(indent))); isKV {
			e.buf.WriteByte('\n')
		}
		e.buf.Write(bs)
		e.buf.WriteByte('\n')
		releaseInEmitter(sub)
	}
	e.buf.WriteString(indent)
	writeRepeatBuf(&e.buf, '/', fw)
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
		if rec.Len() > 0 {
			var align profile.Align
			var width int
			var fit bool
			if a, ok := rec.Get(profile.FieldColumnAlign); ok {
				align = profile.Align(a.Int())
			}
			if w, ok := rec.Get(profile.FieldColumnWidth); ok {
				width = int(w.Int())
			}
			if f, ok := rec.Get(profile.FieldColumnFit); ok {
				fit = f.Bool()
			}
			if align != profile.AlignStart || width != 0 || fit {
				nonDefault = true
				break
			}
		}
	}
	if nonDefault {
		e.buf.WriteString(indent)
		e.buf.WriteString("/columns = ")
		for i, rec := range colRecs {
			if i > 0 {
				e.buf.WriteString(", ")
			}
			var align profile.Align
			var width int
			var fit bool
			if a, ok := rec.Get(profile.FieldColumnAlign); ok {
				align = profile.Align(a.Int())
			}
			if w, ok := rec.Get(profile.FieldColumnWidth); ok {
				width = int(w.Int())
			}
			if f, ok := rec.Get(profile.FieldColumnFit); ok {
				fit = f.Bool()
			}
			e.buf.WriteString(alignName(align))
			if width > 0 {
				e.buf.WriteByte(' ')
				var numBuf [20]byte
				e.buf.Write(strconv.AppendInt(numBuf[:0], int64(width), 10))
			}
			if fit {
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

func hasNonDefaultTableCols(cols []tableColSpec) bool {
	for _, c := range cols {
		if c.align != profile.AlignStart || c.width != 0 || c.fit {
			return true
		}
	}
	return false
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

func writeRepeatBuf(b *bytes.Buffer, ch byte, n int) {
	for range n {
		b.WriteByte(ch)
	}
}

func writeCodeSpanBuf(b *bytes.Buffer, s string) {
	n := maxCharRun(s, '`') + 1
	writeRepeatBuf(b, '`', n)
	pad := len(s) > 0 && (s[0] == '`' || s[len(s)-1] == '`' || (len(s) >= 2 && s[0] == ' ' && s[len(s)-1] == ' ' && hasNonSpace(s)))
	if pad {
		b.WriteByte(' ')
	}
	b.WriteString(s)
	if pad {
		b.WriteByte(' ')
	}
	writeRepeatBuf(b, '`', n)
}

func writeBackslashRunBuf(b *bytes.Buffer, k int, needDouble bool) {
	if k == 1 && !needDouble {
		b.WriteByte('\\')
	} else {
		writeRepeatBuf(b, '\\', 2*k)
	}
}

func writeBackslashRun(b *strings.Builder, k int, needDouble bool) {
	if k == 1 && !needDouble {
		b.WriteByte('\\')
	} else {
		writeRepeat(b, '\\', 2*k)
	}
}

func escapeLiteralArgs(s string, checkTrailingAnchor bool) string {
	out := s
	if strings.IndexByte(s, '\\') >= 0 {
		var b strings.Builder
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
		out = escapeTrailingAnchorIfNeeded(out)
		if out != "" && out[0] == '^' && isValidAnchor(out[1:]) {
			out = `\` + out
		}
	}
	return out
}

func writeAnchorSuffix(b *bytes.Buffer, hasText bool, anchor string) {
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

// --- Inline Canonical Emission (§6.2) -----------------------------------

type emitSegKind uint8

const (
	segText emitSegKind = iota
	segCode
	segLink
	segFormula
	segExt
)

type emitSeg struct {
	kind                 emitSegKind
	text, dest, dialect  string
	extKind, extArgs     string
	mask                 uint8
	rich                 bool
	childStart, childEnd int
}

func linkURLOf(ms *doc.MarkSet) (string, bool) {
	if ms == nil {
		return "", false
	}
	m, ok := ms.Get(profile.Link)
	if !ok {
		return "", false
	}
	if v, has := m.Attrs.Get(profile.FieldURL); has {
		return v.Text(), true
	}
	return "", true
}

func proseMaskOf(ms *doc.MarkSet) uint8 {
	if ms == nil {
		return 0
	}
	var mask uint8
	if ms.Has(profile.Emphasis) {
		mask |= inMaskEm
	}
	if ms.Has(profile.Strong) {
		mask |= inMaskStrong
	}
	if ms.Has(profile.Strike) {
		mask |= inMaskStrike
	}
	return mask
}

func (e *inEmitter) buildNormalizedSegs(items []doc.Item, allowLinks bool) (start, end int) {
	tmpBase := len(e.tmpSegsBuf)
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			e.tmpSegsBuf = append(e.tmpSegsBuf, e.nodeToEmitSeg(it.Node))
			i++
			continue
		}
		if allowLinks {
			if url, isLink := linkURLOf(it.Marks); isLink {
				j := i + 1
				for j < len(items) && items[j].Node == nil {
					if u2, ok2 := linkURLOf(items[j].Marks); ok2 && u2 == url {
						j++
						continue
					}
					break
				}
				cs, ce := e.buildNormalizedSegs(items[i:j], false)
				e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segLink, dest: url, childStart: cs, childEnd: ce})
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segCode, text: it.Text})
		} else {
			e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segText, text: it.Text, mask: proseMaskOf(it.Marks)})
		}
		i++
	}
	start, end = e.normalizeSegsIntoPool(e.tmpSegsBuf[tmpBase:])
	e.tmpSegsBuf = e.tmpSegsBuf[:tmpBase]
	return start, end
}

func (e *inEmitter) nodeToEmitSeg(n *doc.Node) emitSeg {
	switch n.Kind() {
	case profile.Formula:
		d := "tex"
		if profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))) == profile.DialectTypst {
			d = "typst"
		}
		return emitSeg{kind: segFormula, dialect: d, text: n.Slot(0).Content().Text()}
	case profile.ExtInline:
		kind, args := attrText(n, profile.FieldFlavor), attrText(n, profile.FieldArgs)
		if isKnownRichExt(kind) {
			cs, ce := e.buildNormalizedSegs(docItemsOf(n.Slot(0).Content()), false)
			return emitSeg{kind: segExt, extKind: kind, extArgs: args, rich: true, childStart: cs, childEnd: ce}
		}
		return emitSeg{kind: segExt, extKind: kind, extArgs: args, text: n.Slot(0).Content().Text()}
	case profile.OpaqueInline:
		flavor, raw := attrText(n, profile.FieldFlavor), attrText(n, profile.FieldRaw)
		if flavor == "" {
			flavor = "html"
		}
		if raw == "" && n.NumSlots() > 0 {
			raw = n.Slot(0).Content().Text()
		}
		return emitSeg{kind: segExt, extKind: "raw", extArgs: flavor, text: raw}
	default:
		for _, r := range e.codec.inlines {
			if r.Emit != nil {
				if text, args, richItems, ok := r.Emit(n); ok {
					if r.Rich {
						cs, ce := e.buildNormalizedSegs(richItems, false)
						return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, rich: true, childStart: cs, childEnd: ce}
					}
					return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, text: text}
				}
			}
		}
		return emitSeg{kind: segText}
	}
}

func trimUnicodeSpaceBounds(s string) (lo, hi int) {
	hi = len(s)
	for lo < hi {
		r, sz := utf8.DecodeRuneInString(s[lo:])
		if !unicode.IsSpace(r) {
			break
		}
		lo += sz
	}
	for hi > lo {
		r, sz := utf8.DecodeLastRuneInString(s[:hi])
		if !unicode.IsSpace(r) {
			break
		}
		hi -= sz
	}
	return lo, hi
}

func (e *inEmitter) normalizeSegsIntoPool(segs []emitSeg) (start, end int) {
	flat := e.flatSegsBuf[:0]
	for _, s := range segs {
		if s.kind == segText && s.text == "" {
			continue
		}
		if s.kind != segText || s.mask == 0 {
			flat = append(flat, s)
			continue
		}
		lo, hi := trimUnicodeSpaceBounds(s.text)
		if lo == hi {
			flat = append(flat, emitSeg{kind: segText, text: s.text})
			continue
		}
		if lo > 0 {
			flat = append(flat, emitSeg{kind: segText, text: s.text[:lo]})
		}
		flat = append(flat, emitSeg{kind: segText, text: s.text[lo:hi], mask: s.mask})
		if hi < len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text[hi:]})
		}
	}
	e.flatSegsBuf = flat

	start = len(e.childSegsBuf)
	for _, s := range flat {
		if n := len(e.childSegsBuf); n > start && s.kind == segText && e.childSegsBuf[n-1].kind == segText && e.childSegsBuf[n-1].mask == s.mask {
			e.childSegsBuf[n-1].text += s.text
			continue
		}
		e.childSegsBuf = append(e.childSegsBuf, s)
	}
	return start, len(e.childSegsBuf)
}

func (e *inEmitter) emitInlineLineBuf(out *bytes.Buffer, items []doc.Item, inTable, inLink, escapeTrailingAnchor bool) {
	if len(items) == 0 {
		return
	}
	if len(items) == 1 && items[0].Node == nil && (items[0].Marks == nil || items[0].Marks.Empty()) {
		text := items[0].Text
		if text == "" {
			return
		}
		startLen := out.Len()
		emitInLiteralRunBuf(out, text, inLitCtx{inTable: inTable, inLink: inLink})
		if escapeTrailingAnchor {
			escapeTrailingAnchorInBuf(out, startLen)
		}
		return
	}
	e.childSegsBuf = e.childSegsBuf[:0]
	e.tmpSegsBuf = e.tmpSegsBuf[:0]
	start, end := e.buildNormalizedSegs(items, !inLink)
	e.emitSegRange(out, start, end, inTable, inLink, escapeTrailingAnchor)
}

func (e *inEmitter) emitSegRange(b *bytes.Buffer, segStart, segEnd int, inTable, inLink, escapeTrailingAnchor bool) {
	segs := e.childSegsBuf[segStart:segEnd]
	if len(segs) == 0 {
		return
	}
	startLen := b.Len()
	var active uint8

	transition := func(target uint8) byte {
		diff := active ^ target
		if diff == 0 {
			return 0
		}
		var last byte
		if active&inMaskStrike != 0 && target&inMaskStrike == 0 {
			b.WriteString("++")
			last = '+'
		}
		stars := 0
		if diff&inMaskEm != 0 {
			stars++
		}
		if diff&inMaskStrong != 0 {
			stars += 2
		}
		if stars > 0 {
			writeRepeatBuf(b, '*', stars)
			last = '*'
		}
		if active&inMaskStrike == 0 && target&inMaskStrike != 0 {
			b.WriteString("++")
			last = '+'
		}
		active = target
		return last
	}

	firstTransitionByte := func(from, to uint8) byte {
		diff := from ^ to
		switch {
		case diff == 0:
			return 0
		case from&inMaskStrike != 0 && to&inMaskStrike == 0:
			return '+'
		case diff&(inMaskEm|inMaskStrong) != 0:
			return '*'
		case from&inMaskStrike == 0 && to&inMaskStrike != 0:
			return '+'
		}
		return 0
	}

	lastDollarIdx, lastCloseBracketIdx := -1, -1
	for i, s := range segs {
		if e.segContainsByte(s, '$') {
			lastDollarIdx = i
		}
		if s.kind == segLink || e.segContainsByte(s, ']') {
			lastCloseBracketIdx = i
		}
	}

	afterArglessExt, afterDollarFormula := false, false
	for i, s := range segs {
		var nextByte byte
		nextNonSpace := false
		if i+1 < len(segs) {
			nextByte = firstSegEmittedByte(segs[i+1])
			nextNonSpace = segs[i+1].kind != segText || segs[i+1].mask != 0 || !startsWithSpaceSeq(segs[i+1].text)
		}
		prevNonSpace := b.Len() > startLen && !endsWithSpaceSeq(b.Bytes()[startLen:])

		switch s.kind {
		case segCode:
			transition(0)
			writeCodeSpanBuf(b, s.text)
			afterArglessExt, afterDollarFormula = false, false
		case segText:
			openDelim := transition(s.mask)
			var nextTarget uint8
			if i+1 < len(segs) && segs[i+1].kind == segText {
				nextTarget = segs[i+1].mask
			}
			closeDelim := firstTransitionByte(active, nextTarget)
			nb := closeDelim
			if nb == 0 {
				nb = nextByte
			}
			emitInLiteralRunBuf(b, s.text, inLitCtx{
				inTable: inTable, inLink: inLink, openDelim: openDelim, closeDelim: closeDelim, nextByte: nb,
				prevNonSpace: prevNonSpace || openDelim != 0, nextNonSpace: nextNonSpace || closeDelim != 0,
				hasLaterDollar: i < lastDollarIdx, hasLaterBracket: i < lastCloseBracketIdx,
				afterArglessExt: afterArglessExt, afterDollar: afterDollarFormula,
			})
			afterArglessExt, afterDollarFormula = false, false
		case segFormula:
			transition(0)
			var prevByte byte
			if b.Len() > startLen {
				prevByte = b.Bytes()[b.Len()-1]
			}
			if (s.dialect == "" || s.dialect == "tex") && prevByte != '$' && canEmitDollarFormula(s.text, nextByte) {
				b.WriteByte('$')
				b.WriteString(s.text)
				b.WriteByte('$')
				afterDollarFormula = true
			} else {
				dialect := s.dialect
				if dialect == "" {
					dialect = "tex"
				}
				b.WriteString("/math[")
				writeEscapedPairBuf(b, s.text, '[', ']')
				b.WriteString("](")
				writeEscapedPairBuf(b, dialect, '(', ')')
				b.WriteByte(')')
				afterDollarFormula = false
			}
			afterArglessExt = false
		case segLink:
			transition(0)
			b.WriteByte('[')
			e.emitSegRange(b, s.childStart, s.childEnd, inTable, true, false)
			b.WriteString("](")
			writeInLinkDestBuf(b, s.dest)
			b.WriteByte(')')
			afterArglessExt, afterDollarFormula = false, false
		case segExt:
			transition(0)
			b.WriteByte('/')
			b.WriteString(s.extKind)
			b.WriteByte('[')
			if s.rich {
				e.emitSegRange(b, s.childStart, s.childEnd, inTable, true, false)
			} else {
				writeEscapedPairBuf(b, s.text, '[', ']')
			}
			b.WriteByte(']')
			if s.extArgs != "" {
				b.WriteByte('(')
				writeEscapedPairBuf(b, s.extArgs, '(', ')')
				b.WriteByte(')')
				afterArglessExt = false
			} else {
				afterArglessExt = true
			}
			afterDollarFormula = false
		}
	}
	transition(0)
	if escapeTrailingAnchor {
		escapeTrailingAnchorInBuf(b, startLen)
	}
}

func (e *inEmitter) segContainsByte(s emitSeg, b byte) bool {
	switch s.kind {
	case segFormula:
		return b == '$' || strings.IndexByte(s.text, b) >= 0
	case segText, segCode:
		return strings.IndexByte(s.text, b) >= 0
	case segLink, segExt:
		if strings.IndexByte(s.dest, b) >= 0 || strings.IndexByte(s.text, b) >= 0 || strings.IndexByte(s.extArgs, b) >= 0 {
			return true
		}
		for _, c := range e.childSegsBuf[s.childStart:s.childEnd] {
			if e.segContainsByte(c, b) {
				return true
			}
		}
	}
	return false
}

func firstSegEmittedByte(s emitSeg) byte {
	switch s.kind {
	case segCode:
		return '`'
	case segText:
		if s.mask&(inMaskStrong|inMaskEm) != 0 {
			return '*'
		}
		if s.mask != 0 {
			return '+'
		}
		if len(s.text) > 0 {
			return s.text[0]
		}
	case segFormula:
		return '$'
	case segLink:
		return '['
	case segExt:
		return '/'
	}
	return 0
}

func canEmitDollarFormula(src string, nextByte byte) bool {
	if src == "" || startsWithSpaceSeq(src) || endsWithSpaceSeq(src) || src[0] == '$' ||
		nextByte == '$' || (nextByte >= '0' && nextByte <= '9') {
		return false
	}
	bs := 0
	for i := len(src) - 1; i >= 0 && src[i] == '\\'; i-- {
		bs++
	}
	if bs%2 == 1 {
		return false
	}
	for i := 0; i < len(src); i++ {
		if src[i] == '$' {
			k := 0
			for j := i - 1; j >= 0 && src[j] == '\\'; j-- {
				k++
			}
			if k%2 == 0 {
				return false
			}
		}
	}
	return true
}

func writeEscapedPairBuf(b *bytes.Buffer, s string, open, close byte) {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\\' || c == open || c == close {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
}

func writeInLinkDestBuf(b *bytes.Buffer, dest string) {
	needAngles := len(dest) > 0 && dest[0] == '<'
	if !needAngles {
		depth := 0
		for i := 0; i < len(dest); i++ {
			switch dest[i] {
			case ' ', '\t':
				needAngles = true
			case '(':
				depth++
			case ')':
				depth--
				if depth < 0 {
					needAngles = true
				}
			}
			if needAngles {
				break
			}
		}
		needAngles = needAngles || depth != 0
	}
	if needAngles {
		b.WriteByte('<')
		writeEscapedPairBuf(b, dest, '<', '>')
		b.WriteByte('>')
		return
	}
	writeEscapedPairBuf(b, dest, '\\', '\\')
}

type inLitCtx struct {
	inTable, inLink                 bool
	openDelim, closeDelim           byte
	nextByte                        byte
	prevNonSpace, nextNonSpace      bool
	hasLaterDollar, hasLaterBracket bool
	afterArglessExt, afterDollar    bool
}

func emitInLiteralRunBuf(b *bytes.Buffer, s string, ctx inLitCtx) {
	for i, n := 0, len(s); i < n; {
		start := i
		for i < n && inCharTable[s[i]]&chInEscape == 0 {
			i++
		}
		if i > start {
			b.WriteString(s[start:i])
			if i >= n {
				break
			}
		}
		switch c := s[i]; c {
		case '\\':
			k := countRun(s, i, '\\')
			next := ctx.nextByte
			if i+k < n {
				next = s[i+k]
			}
			writeBackslashRunBuf(b, k, next != 0 && inCharTable[next]&chInEscape != 0)
			i += k
		case '`':
			b.WriteString("\\`")
			i++
		case '*', '+':
			run := countRun(s, i, c)
			adjDelim := (i == 0 && ctx.openDelim == c) || (i+run == n && ctx.closeDelim == c)
			canOpen := (i+run < n && !startsWithSpaceSeq(s[i+run:])) || (i+run == n && ctx.nextNonSpace)
			canClose := (i > 0 && !endsWithSpaceSeq(s[:i])) || (i == 0 && ctx.prevNonSpace)
			if adjDelim || (c == '*' && run <= 3 && (canOpen || canClose)) {
				for range run {
					b.WriteByte('\\')
					b.WriteByte(c)
				}
			} else if c == '+' && run == 2 && (canOpen || canClose) &&
				!(i > 0 && i+2 < n && inCharTable[s[i-1]]&chInAlnum != 0 && inCharTable[s[i+2]]&chInAlnum != 0) {
				b.WriteString(`\++`)
			} else {
				b.WriteString(s[i : i+run])
			}
			i += run
		case '$':
			if i == 0 && ctx.afterDollar {
				b.WriteString(`\$`)
				i++
				continue
			}
			run := countRun(s, i, '$')
			if run == 1 {
				_, _, okInRun := findClosingDollar(s, i)
				canOpen := (i+1 < n && s[i+1] != '$' && !startsWithSpaceSeq(s[i+1:])) || (i+1 == n && ctx.nextNonSpace && ctx.nextByte != '$')
				if okInRun || ((ctx.hasLaterDollar || ctx.inTable) && canOpen) {
					b.WriteString(`\$`)
					i++
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run
		case '[', ']', '(', '/', '|':
			esc := (c == '[' && (ctx.inLink || ctx.hasLaterBracket || strings.Contains(s[i+1:], "]("))) ||
				(c == ']' && ctx.inLink) ||
				(c == '(' && i == 0 && ctx.afterArglessExt) ||
				(c == '/' && looksLikeExtOpen(s, i)) ||
				(c == '|' && ctx.inTable)
			if esc {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
}

func looksLikeExtOpen(s string, i int) bool {
	if i+2 >= len(s) || !isLowerAlpha(s[i+1]) {
		return false
	}
	j := i + 2
	for j < len(s) && inCharTable[s[j]]&chInKind != 0 {
		j++
	}
	return j-(i+1) <= 32 && j < len(s) && s[j] == '['
}

func escapeTrailingAnchorInBuf(b *bytes.Buffer, startLen int) {
	line := b.Bytes()[startLen:]
	if idx := bytes.LastIndexByte(line, '^'); idx > 0 && line[idx-1] == ' ' && isValidAnchor(line[idx+1:]) {
		pos := startLen + idx
		b.WriteByte(0)
		bs := b.Bytes()
		copy(bs[pos+1:], bs[pos:len(bs)-1])
		bs[pos] = '\\'
	}
}

func escapeTrailingAnchorIfNeeded(line string) string {
	if idx := strings.LastIndexByte(line, '^'); idx > 0 && line[idx-1] == ' ' && isValidAnchor(line[idx+1:]) {
		return line[:idx] + `\^` + line[idx+1:]
	}
	return line
}
