package syntax

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// LossItem describes one .in-only feature degraded during lossy in -> md export.
type LossItem struct {
	Kind   string
	Detail string
}

// LossReport summarizes all .in-only features stripped or downgraded by InToMD.
type LossReport struct {
	Items []LossItem
}

func (r LossReport) Empty() bool { return len(r.Items) == 0 }
func (r *LossReport) add(kind, detail string) {
	if r != nil {
		r.Items = append(r.Items, LossItem{Kind: kind, Detail: detail})
	}
}

func (c *MDCodec) emit(w io.Writer, snap *doc.Snapshot) error {
	if snap == nil || snap.Root() == nil {
		return nil
	}
	if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(FormatMarkdown) {
		_, err := w.Write(sf.Bytes)
		return err
	}
	e := &mdEmitter{snap: snap, eol: "\n"}
	if sf := snap.SourceFile(); sf != nil && sf.Format == uint8(FormatMarkdown) {
		if sf.HasCRLF {
			e.eol = "\r\n"
		}
		e.buf.Grow(len(sf.Bytes) + 64)
	}
	e.emitDocument(snap.Root(), false)
	if e.buf.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(w, e.buf.String())
	return err
}

func (c *MDCodec) emitBytes(snap *doc.Snapshot) ([]byte, error) {
	if snap == nil || snap.Root() == nil {
		return nil, nil
	}
	if sf, ok := snap.UntouchedSource(); ok && sf.Format == uint8(FormatMarkdown) {
		if len(sf.Bytes) == 0 {
			return nil, nil
		}
		return bytes.Clone(sf.Bytes), nil
	}
	e := &mdEmitter{snap: snap, eol: "\n"}
	if sf := snap.SourceFile(); sf != nil && sf.Format == uint8(FormatMarkdown) {
		if sf.HasCRLF {
			e.eol = "\r\n"
		}
		e.buf.Grow(len(sf.Bytes) + 64)
	}
	e.emitDocument(snap.Root(), false)
	if e.buf.Len() == 0 {
		return nil, nil
	}
	return []byte(e.buf.String()), nil
}

// InToMD exports a snapshot to standard CommonMark/GFM Markdown, stripping
// writing-only /comment blocks and returning a LossReport.
func InToMD(snap *doc.Snapshot, picture func(media string) string) ([]byte, LossReport, error) {
	var report LossReport
	if snap == nil || snap.Root() == nil {
		return nil, report, nil
	}
	e := &mdEmitter{snap: snap.WithProvenance(nil, nil), eol: "\n", picture: picture, loss: &report, export: true}
	e.emitDocument(snap.Root(), true)
	if e.buf.Len() == 0 {
		return nil, report, nil
	}
	return []byte(e.buf.String()), report, nil
}

// StripComments returns a publish-ready snapshot with all profile.Comment blocks removed.
func StripComments(snap *doc.Snapshot) *doc.Snapshot {
	if snap == nil || snap.Root() == nil || !hasCommentBlock(snap.Root()) {
		return snap
	}
	marks := doc.NewInterner()
	rootID := snap.Root().ID()
	bare, err := doc.NewSnapshot(snap.Schema(), marks, doc.NewNodeWithID(rootID, snap.Root().Kind(), snap.Root().Attrs(), "", doc.BlockSlot()), snap.Seed())
	if err != nil {
		return snap
	}
	var kept []*doc.Node
	for _, child := range snap.Root().Slot(0).Children() {
		if child.Kind() != profile.Comment {
			if cleaned := stripCommentsNode(child, marks); cleaned != nil {
				kept = append(kept, cleaned)
			}
		}
	}
	if len(kept) == 0 {
		kept = []*doc.Node{profile.NewParagraph()}
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: rootID, Nodes: kept}); err != nil {
		return snap
	}
	cleaned, err := tx.Commit()
	if err != nil {
		return snap
	}
	return cleaned
}

func hasCommentBlock(n *doc.Node) bool {
	found := false
	n.Walk(func(c *doc.Node) bool {
		if c.Kind() == profile.Comment {
			found = true
			return false
		}
		return true
	})
	return found
}

func stripCommentsNode(n *doc.Node, marks *doc.Interner) *doc.Node {
	slots := make([]doc.Slot, n.NumSlots())
	for i, s := range n.Slots() {
		if s.IsInline() {
			var items []doc.Item
			s.Content().Each(func(_ int, it doc.Item) bool {
				if it.Node != nil {
					if cleaned := stripCommentsNode(it.Node, marks); cleaned != nil {
						it.Node = cleaned
						items = append(items, it)
					}
					return true
				}
				if it.Marks != nil {
					it.Marks = marks.Intern(it.Marks.Marks())
				}
				items = append(items, it)
				return true
			})
			slots[i] = doc.InlineSlot(items...)
			continue
		}
		var kids []*doc.Node
		for _, c := range s.Children() {
			if c.Kind() != profile.Comment {
				if cleaned := stripCommentsNode(c, marks); cleaned != nil {
					kids = append(kids, cleaned)
				}
			}
		}
		if s.Len() > 0 && len(kids) == 0 {
			return nil
		}
		slots[i] = doc.BlockSlot(kids...)
	}
	return doc.NewNode(n.Kind(), n.Attrs(), slots...)
}

func EmitMarkdownDocument(root *doc.Node, picture func(media string) string) string {
	if root == nil {
		return ""
	}
	e := &mdEmitter{eol: "\n", picture: picture, export: true}
	e.emitDocument(root, true)
	return e.buf.String()
}

func EmitMarkdownSlice(slice vocab.Slice) string {
	if slice.Empty() {
		return ""
	}
	e := &mdEmitter{eol: "\n", export: true}
	if len(slice.Nodes) == 0 {
		return e.emitInlineItems(slice.Inline, false)
	}
	for i, n := range slice.Nodes {
		if i > 0 {
			e.buf.WriteString("\n\n")
		}
		if i == 0 && slice.OpenStart > 0 && n != nil && n.Kind() == profile.Heading {
			e.buf.WriteString(e.emitInlineItems(docItemsOf(n.Slot(0).Content()), false))
		} else {
			e.emitBlock(n, "")
		}
	}
	return e.buf.String()
}

type mdEmitter struct {
	snap    *doc.Snapshot
	buf     strings.Builder
	eol     string
	picture func(media string) string
	loss    *LossReport
	export  bool

	itemBuf []doc.Item
	emitBuf []mdEmitItem
}

func (e *mdEmitter) readInlineItems(in *doc.Inline) []doc.Item {
	if in == nil || in.Len() == 0 {
		return nil
	}
	out := e.itemBuf[:0]
	in.Each(func(_ int, it doc.Item) bool {
		out = append(out, it)
		return true
	})
	e.itemBuf = out
	return out
}

func (e *mdEmitter) emitInlineTo(b *strings.Builder, in *doc.Inline, inTable bool) {
	items := e.readInlineItems(in)
	if len(items) == 0 {
		return
	}
	list := e.buildMDEmitItems(items, true)
	e.emitMDEmitListTo(b, list, inTable)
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
	} else if e.buf.Len() > 0 && !strings.HasSuffix(e.buf.String(), "\n") {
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
		for rem := body; ; {
			nl := strings.IndexByte(rem, '\n')
			var ln string
			if nl < 0 {
				ln = rem
			} else {
				ln = rem[:nl]
			}
			if ln == "" {
				writeMDBlankPrefix(&e.buf, curPrefix)
			} else {
				e.buf.WriteString(curPrefix)
				e.buf.WriteString(ln)
			}
			e.buf.WriteString(e.eol)
			if nl < 0 {
				break
			}
			rem = rem[nl+1:]
		}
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
		writeMDPrefixedLines(&e.buf, e.emitMDEmitList(list, false), curPrefix, e.eol, true)
	case profile.Heading:
		level := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6)
		in := n.Slot(0).Content()
		if hasProv && prov.Style.Variant == variantHeadingSetext && level <= 2 {
			text := e.emitInlineItems(e.readInlineItems(in), false)
			delim := byte('=')
			if level == 2 {
				delim = '-'
			}
			writeMDPrefixedLines(&e.buf, text, curPrefix, e.eol, false)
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
			if mdEmitListSingleLineNonEmpty(list) {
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
			for i, rem := 0, body; ; i++ {
				if i > 0 {
					e.buf.WriteString(e.eol)
				}
				nl := strings.IndexByte(rem, '\n')
				var ln string
				if nl < 0 {
					ln = rem
				} else {
					ln = rem[:nl]
				}
				if ln == "" {
					writeMDBlankPrefix(&e.buf, curPrefix)
				} else {
					e.buf.WriteString(curPrefix)
					e.buf.WriteString("    ")
					e.buf.WriteString(ln)
				}
				if nl < 0 {
					break
				}
				rem = rem[nl+1:]
			}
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
		writeMDPrefixedLines(&e.buf, lit, curPrefix, e.eol, false)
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

func (e *mdEmitter) writeListFirstLines(lines []string, childPrefix string) {
	for li, ln := range lines {
		if li == 0 {
			e.buf.WriteString(ln)
			continue
		}
		e.buf.WriteString(e.eol)
		if ln == "" {
			writeMDBlankPrefix(&e.buf, childPrefix)
		} else {
			e.buf.WriteString(childPrefix)
			e.buf.WriteString(ln)
		}
	}
}

func (e *mdEmitter) writeListFirstText(text, childPrefix string) {
	for li, rem := 0, text; ; li++ {
		nl := strings.IndexByte(rem, '\n')
		var ln string
		if nl < 0 {
			ln = rem
		} else {
			ln = rem[:nl]
		}
		if li == 0 {
			e.buf.WriteString(ln)
		} else {
			e.buf.WriteString(e.eol)
			if ln == "" {
				writeMDBlankPrefix(&e.buf, childPrefix)
			} else {
				e.buf.WriteString(childPrefix)
				e.buf.WriteString(ln)
			}
		}
		if nl < 0 {
			break
		}
		rem = rem[nl+1:]
	}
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
	if headIn != nil && headIn.Len() > 0 {
		items := e.readInlineItems(headIn)
		list := e.buildMDEmitItems(items, true)
		if mdEmitListSingleLine(list) {
			e.emitMDEmitListTo(&e.buf, list, false)
		} else {
			childPrefix := spacesOf(markerLen)
			if curPrefix != "" {
				childPrefix = curPrefix + childPrefix
			}
			e.writeListFirstText(e.emitMDEmitList(list, false), childPrefix)
		}
	} else if len(bodyChildren) > 0 {
		childPrefix := spacesOf(markerLen)
		if curPrefix != "" {
			childPrefix = curPrefix + childPrefix
		}
		sub := &mdEmitter{snap: e.snap, eol: e.eol, picture: e.picture, loss: e.loss, export: e.export}
		sub.emitBlock(bodyChildren[0], "")
		e.writeListFirstLines(splitLinesAny(sub.buf.String()), childPrefix)
		startBody = 1
	}
	if startBody < len(bodyChildren) {
		childPrefix := spacesOf(markerLen)
		if curPrefix != "" {
			childPrefix = curPrefix + childPrefix
		}
		for _, child := range bodyChildren[startBody:] {
			e.buf.WriteString(e.eol)
			if child.Kind() != profile.List {
				writeMDBlankPrefix(&e.buf, curPrefix)
				e.buf.WriteString(e.eol)
			}
			e.emitBlock(child, childPrefix)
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
			if w, ok := rec.Get(profile.FieldColumnWidth); ok && w.Int() > 0 {
				e.loss.add("table.layout", "dropped table column width/fit attributes")
				break
			}
			if f, ok := rec.Get(profile.FieldColumnFit); ok && f.Bool() {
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
				var align profile.Align
				if a, ok := recs[c].Get(profile.FieldColumnAlign); ok {
					align = profile.Align(a.Int())
				}
				switch align {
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

func rewriteMDRawPrefix(b *strings.Builder, raw []byte, origPrefix, curPrefix string) {
	for pos, n := 0, len(raw); pos <= n; {
		lineEnd := pos + findNewline(raw[pos:])
		contentEnd := lineEnd
		if contentEnd > pos && raw[contentEnd-1] == '\r' {
			contentEnd--
		}
		if line := stripOrigMDPrefix(raw[pos:contentEnd], origPrefix); len(line) == 0 {
			writeMDBlankPrefix(b, curPrefix)
		} else {
			b.WriteString(curPrefix)
			b.Write(line)
		}
		if lineEnd >= n {
			break
		}
		b.Write(raw[contentEnd : lineEnd+1])
		pos = lineEnd + 1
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

func writeMDBlankPrefix(b *strings.Builder, prefix string) {
	end := len(prefix)
	for end > 0 && prefix[end-1] == ' ' {
		end--
	}
	b.WriteString(prefix[:end])
}

func writeMDPrefixedLines(b *strings.Builder, text, prefix, eol string, escapeBOL bool) {
	for i, rem := 0, text; ; i++ {
		if i > 0 {
			b.WriteString(eol)
		}
		nl := strings.IndexByte(rem, '\n')
		var ln string
		if nl < 0 {
			ln = rem
		} else {
			ln = rem[:nl]
		}
		if escapeBOL && ln != "" {
			ln = escapeMDBOLIfNeeded(ln)
		}
		if ln == "" {
			writeMDBlankPrefix(b, prefix)
		} else {
			b.WriteString(prefix)
			b.WriteString(ln)
		}
		if nl < 0 {
			break
		}
		rem = rem[nl+1:]
	}
}

// --- Dirty Markdown Inline Emission (§2.4) ------------------------------

type mdEmitItem struct {
	kind                        uint8 // 0=text, 1=code, 2=link, 3=formula, 4=opaque, 5=ext
	text, linkURL, linkTitle    string
	linkRef, extKind            string
	mask, fieldDelim            uint8
	linkStyle                   profile.LinkRefStyle
	dialect                     profile.MathDialect
	children                    []mdEmitItem
}

func linkInfoOf(ms *doc.MarkSet) (url, title string, style profile.LinkRefStyle, refLabel string, ok bool) {
	if ms == nil {
		return "", "", 0, "", false
	}
	m, has := ms.Get(profile.Link)
	if !has {
		return "", "", 0, "", false
	}
	if v, h := m.Attrs.Get(profile.FieldURL); h {
		url = v.Text()
	}
	if v, h := m.Attrs.Get(profile.FieldTitle); h {
		title = v.Text()
	}
	if v, h := m.Attrs.Get(profile.FieldRefStyle); h {
		style = profile.LinkRefStyle(v.Int())
	}
	if v, h := m.Attrs.Get(profile.FieldRefLabel); h {
		refLabel = v.Text()
	}
	return url, title, style, refLabel, true
}

func fieldDelimOf(ms *doc.MarkSet) byte {
	if ms != nil {
		for _, k := range [2]doc.MarkKind{profile.Emphasis, profile.Strong} {
			if m, ok := ms.Get(k); ok {
				if v, h := m.Attrs.Get(profile.FieldDelim); h && v.Int() == '_' {
					return '_'
				}
			}
		}
	}
	return '*'
}

func (e *mdEmitter) buildMDEmitItems(items []doc.Item, allowLinks bool) []mdEmitItem {
	var out []mdEmitItem
	if allowLinks {
		out = e.emitBuf[:0]
	}
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				out = append(out, mdEmitItem{kind: 3, text: n.Slot(0).Content().Text(), dialect: profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))})
			case profile.OpaqueInline:
				raw := attrText(n, profile.FieldRaw)
				if raw == "" && n.NumSlots() > 0 {
					raw = n.Slot(0).Content().Text()
				}
				out = append(out, mdEmitItem{kind: 4, text: raw})
			case profile.ExtInline:
				ek := attrText(n, profile.FieldFlavor)
				e.loss.add("ext.inline", "unwrapped .in inline extension /"+ek)
				out = append(out, mdEmitItem{kind: 5, extKind: ek, children: e.buildMDEmitItems(docItemsOf(n.Slot(0).Content()), false)})
			}
			i++
			continue
		}
		if allowLinks {
			if url, title, st, refLbl, isLink := linkInfoOf(it.Marks); isLink {
				j := i + 1
				for j < len(items) && items[j].Node == nil {
					if u2, t2, s2, r2, ok2 := linkInfoOf(items[j].Marks); ok2 && u2 == url && t2 == title && s2 == st && r2 == refLbl {
						j++
						continue
					}
					break
				}
				if j == i+1 && !it.Marks.Has(profile.CodeMark) && proseMaskOf(it.Marks) == 0 {
					out = append(out, mdEmitItem{kind: 2, text: it.Text, linkURL: url, linkTitle: title, linkStyle: st, linkRef: refLbl})
				} else {
					out = append(out, mdEmitItem{kind: 2, linkURL: url, linkTitle: title, linkStyle: st, linkRef: refLbl, children: e.buildMDEmitItems(items[i:j], false)})
				}
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			out = append(out, mdEmitItem{kind: 1, text: it.Text})
			i++
			continue
		}
		if mask := proseMaskOf(it.Marks); mask != 0 {
			lo, hi := trimSpaceBounds(it.Text)
			if lo > 0 {
				out = append(out, mdEmitItem{text: it.Text[:lo]})
			}
			if hi > lo {
				out = append(out, mdEmitItem{text: it.Text[lo:hi], mask: mask, fieldDelim: fieldDelimOf(it.Marks)})
			}
			if hi < len(it.Text) {
				out = append(out, mdEmitItem{text: it.Text[hi:]})
			}
		} else {
			out = append(out, mdEmitItem{text: it.Text})
		}
		i++
	}
	if allowLinks {
		e.emitBuf = out
	}
	return out
}

func isMDBOLTriggerByte(c byte) bool {
	switch c {
	case '#', '>', '`', '~', '$', '-', '*', '_', '+', '<', '[':
		return true
	}
	return c >= '0' && c <= '9'
}

func isSafeMDBOLPrefix(s string) bool {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return false
	}
	return !isMDBOLTriggerByte(s[i])
}

func mdEmitListSingleLine(list []mdEmitItem) bool {
	for i := range list {
		it := &list[i]
		if it.kind == 5 {
			return false
		}
		if it.kind == 2 && (strings.IndexByte(it.linkTitle, '\n') >= 0 ||
			strings.IndexByte(it.linkURL, '\n') >= 0 ||
			strings.IndexByte(it.linkRef, '\n') >= 0 ||
			!mdEmitListSingleLine(it.children)) {
			return false
		}
		if strings.IndexByte(it.text, '\n') >= 0 {
			return false
		}
	}
	return true
}

func mdEmitListSingleLineNonEmpty(list []mdEmitItem) bool {
	return len(list) > 0 && mdEmitListSingleLine(list)
}

func mdEmitListSafeDirectParagraph(list []mdEmitItem) bool {
	if len(list) == 0 {
		return true
	}
	if list[0].kind != 0 || list[0].mask != 0 || !isSafeMDBOLPrefix(list[0].text) {
		return false
	}
	for i := range list {
		it := &list[i]
		if it.kind == 5 {
			return false
		}
		if it.kind == 2 {
			if strings.IndexByte(it.text, '\n') >= 0 ||
				strings.IndexByte(it.linkTitle, '\n') >= 0 ||
				strings.IndexByte(it.linkURL, '\n') >= 0 ||
				strings.IndexByte(it.linkRef, '\n') >= 0 ||
				!mdEmitListSingleLine(it.children) {
				return false
			}
			continue
		}
		if it.kind != 0 || it.mask != 0 {
			if strings.IndexByte(it.text, '\n') >= 0 {
				return false
			}
			continue
		}
		rem := it.text
		for {
			nl := strings.IndexByte(rem, '\n')
			if nl < 0 {
				break
			}
			rem = rem[nl+1:]
			if !isSafeMDBOLPrefix(rem) {
				return false
			}
		}
	}
	return true
}

func (e *mdEmitter) emitInlineItems(items []doc.Item, inTable bool) string {
	return e.emitMDEmitList(e.buildMDEmitItems(items, true), inTable)
}

func (e *mdEmitter) emitMDEmitList(list []mdEmitItem, inTable bool) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	e.emitMDEmitListTo(&b, list, inTable)
	return b.String()
}

func (e *mdEmitter) emitMDEmitListTo(b *strings.Builder, list []mdEmitItem, inTable bool) {
	if len(list) == 0 {
		return
	}
	startLen := b.Len()
	for i, it := range list {
		switch it.kind {
		case 1:
			writeCodeSpan(b, it.text, inTable)
		case 3:
			if it.dialect == profile.DialectTypst {
				e.loss.add("math.typst", "exported inline Typst formula as $...$")
			}
			b.WriteByte('$')
			if inTable && strings.IndexByte(it.text, '|') >= 0 {
				b.WriteString(strings.ReplaceAll(it.text, "|", `\|`))
			} else {
				b.WriteString(it.text)
			}
			b.WriteByte('$')
		case 4:
			b.WriteString(it.text)
		case 5:
			e.emitMDEmitListTo(b, it.children, inTable)
		case 2:
			if it.linkStyle == profile.LinkInline {
				b.WriteByte('[')
				if len(it.children) == 0 {
					emitMDPlainText(b, it.text, inTable)
				} else {
					e.emitMDEmitListTo(b, it.children, inTable)
				}
				b.WriteString("](")
				writeMDLinkDest(b, it.linkURL, it.linkTitle)
				b.WriteByte(')')
				continue
			}
			var label string
			if len(it.children) == 0 {
				var lb strings.Builder
				emitMDPlainText(&lb, it.text, inTable)
				label = lb.String()
			} else {
				label = e.emitMDEmitList(it.children, inTable)
			}
			switch it.linkStyle {
			case profile.LinkAutolink:
				if label == it.linkURL {
					b.WriteByte('<')
					b.WriteString(it.linkURL)
					b.WriteByte('>')
					continue
				}
			case profile.LinkRefShortcut, profile.LinkRefCollapsed, profile.LinkRefFull:
				b.WriteByte('[')
				b.WriteString(label)
				b.WriteByte(']')
				if it.linkStyle != profile.LinkRefFull && normalizeRefLabel([]byte(label)) == normalizeRefLabel([]byte(it.linkRef)) {
					if it.linkStyle == profile.LinkRefCollapsed {
						b.WriteString("[]")
					}
				} else {
					b.WriteByte('[')
					b.WriteString(it.linkRef)
					b.WriteByte(']')
				}
				continue
			}
			b.WriteByte('[')
			b.WriteString(label)
			b.WriteString("](")
			writeMDLinkDest(b, it.linkURL, it.linkTitle)
			b.WriteByte(')')
		case 0:
			if inTable && strings.IndexByte(it.text, '\n') >= 0 {
				for pi, rem := 0, it.text; ; pi++ {
					if pi > 0 {
						b.WriteString("<br>")
					}
					nl := strings.IndexByte(rem, '\n')
					var part string
					if nl < 0 {
						part = rem
					} else {
						part = rem[:nl]
					}
					if part != "" {
						if it.mask == 0 {
							emitMDPlainText(b, part, inTable)
						} else {
							nextR := rune('<')
							if nl < 0 {
								nextR = nextMDEmitRune(list, i+1)
							}
							emitMDMarkedText(b, part, it.mask, it.fieldDelim, lastEmittedRune(b.String()[startLen:]), nextR, inTable)
						}
					}
					if nl < 0 {
						break
					}
					rem = rem[nl+1:]
				}
			} else if it.mask == 0 {
				emitMDPlainText(b, it.text, inTable)
			} else {
				emitMDMarkedText(b, it.text, it.mask, it.fieldDelim, lastEmittedRune(b.String()[startLen:]), nextMDEmitRune(list, i+1), inTable)
			}
		}
	}
}

func emitMDMarkedText(b *strings.Builder, text string, mask uint8, fieldDelim byte, prevRune, nextRune rune, inTable bool) {
	if text == "" {
		return
	}
	firstInner, _ := utf8.DecodeRuneInString(text)
	lastInner, _ := utf8.DecodeLastRuneInString(text)
	delim := fieldDelim
	if (delim != '_' && delim != '*') || (delim == '_' && (isWordRune(prevRune) || isWordRune(nextRune))) {
		delim = '*'
	}
	canOpenStar, _ := flankRunes(prevRune, firstInner, delim)
	_, canCloseStar := flankRunes(lastInner, nextRune, delim)
	canOpenStrike, _ := flankRunes(prevRune, firstInner, '~')
	_, canCloseStrike := flankRunes(lastInner, nextRune, '~')
	canFlankStar, canFlankStrike := canOpenStar && canCloseStar, canOpenStrike && canCloseStrike

	if mask&inMaskStrike != 0 {
		if canFlankStrike {
			b.WriteString("~~")
		} else {
			b.WriteString("<del>")
		}
	}
	if mask&(inMaskEm|inMaskStrong) == 0 {
		emitMDPlainText(b, text, inTable)
	} else if !canFlankStar {
		if mask&inMaskStrong != 0 {
			b.WriteString("<strong>")
		}
		if mask&inMaskEm != 0 {
			b.WriteString("<em>")
		}
		emitMDPlainText(b, text, inTable)
		if mask&inMaskEm != 0 {
			b.WriteString("</em>")
		}
		if mask&inMaskStrong != 0 {
			b.WriteString("</strong>")
		}
	} else {
		n := 0
		if mask&inMaskStrong != 0 {
			n += 2
		}
		if mask&inMaskEm != 0 {
			n++
		}
		writeRepeat(b, delim, n)
		emitMDPlainText(b, text, inTable)
		writeRepeat(b, delim, n)
	}
	if mask&inMaskStrike != 0 {
		if canFlankStrike {
			b.WriteString("~~")
		} else {
			b.WriteString("</del>")
		}
	}
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func lastEmittedRune(s string) rune {
	if s == "" {
		return ' '
	}
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func nextMDEmitRune(list []mdEmitItem, idx int) rune {
	if idx >= len(list) {
		return ' '
	}
	switch it := list[idx]; it.kind {
	case 0:
		if it.text == "" {
			return ' '
		}
		r, _ := utf8.DecodeRuneInString(it.text)
		return r
	case 1:
		return '`'
	case 2:
		return '['
	case 3:
		return '$'
	case 4:
		return '<'
	}
	return ' '
}

func emitMDPlainText(b *strings.Builder, s string, inTable bool) {
	var bs []byte
	bytesOf := func() []byte {
		if bs == nil {
			bs = []byte(s)
		}
		return bs
	}
	for i, n := 0, len(s); i < n; {
		start := i
		for i < n && mdCharTable[s[i]]&(mdChInlineTrig|mdChTableTrig) == 0 {
			i++
		}
		if i > start {
			b.WriteString(s[start:i])
			if i >= n {
				break
			}
		}
		switch c := s[i]; c {
		case '*', '_', '~':
			run := countRun(s, i, c)
			if c != '~' || run <= 2 {
				if co, cc := computeMDFlanking(bytesOf(), i, run, c); co || cc {
					for range run {
						b.WriteByte('\\')
						b.WriteByte(c)
					}
					i += run
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run
		case '\\', '`', '|', '[', '<', '$':
			esc := false
			switch c {
			case '\\':
				esc = i+1 < n && (mdCharTable[s[i+1]]&mdChPunct != 0 || s[i+1] == '\n')
			case '`':
				esc = true
			case '|':
				esc = inTable
			case '[':
				cl := strings.IndexByte(s[i+1:], ']')
				esc = (i+1 < n && s[i+1] == '^') || (cl >= 0 && i+2+cl < n && (s[i+2+cl] == '(' || s[i+2+cl] == '['))
			case '<':
				b0 := bytesOf()
				_, _, _, isAuto := matchMDAutolink(b0, i)
				_, _, isHTML := matchInlineHTMLTag(b0, i)
				esc = isAuto || isHTML
			case '$':
				_, _, esc = findClosingDollar(s, i)
			}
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

func escapeMDBOLIfNeeded(line string) string {
	st := 0
	for st < len(line) && (line[st] == ' ' || line[st] == '\t') {
		st++
	}
	if st >= len(line) || !isMDBOLTriggerByte(line[st]) {
		return line
	}
	rest := []byte(line[st:])
	if rest[0] >= '0' && rest[0] <= '9' {
		if _, _, _, mLen, ok := matchMDListMarker(rest); ok && mLen >= 2 {
			dIdx := st + mLen - 2
			return line[:dIdx] + `\` + line[dIdx:]
		}
		return line
	}
	need := isMDBlockLine(rest, false, true, true)
	if !need && rest[0] == '[' {
		end := scanBracketSpan(rest, 0, false)
		need = end > 2 && end < len(rest) && rest[end] == ':' && bytes.IndexByte(rest[1:end-1], '[') < 0
	}
	if need {
		return line[:st] + `\` + line[st:]
	}
	return line
}

func writeMDLinkDest(b *strings.Builder, url, title string) {
	if needsMDAngleDest(url) {
		b.WriteByte('<')
		b.WriteString(url)
		b.WriteByte('>')
	} else {
		b.WriteString(url)
	}
	if title != "" {
		b.WriteString(` "`)
		b.WriteString(strings.ReplaceAll(title, `"`, `\"`))
		b.WriteByte('"')
	}
}

func needsMDAngleDest(url string) bool {
	for i := 0; i < len(url); i++ {
		if url[i] == ' ' || url[i] == '\t' || url[i] == '(' || url[i] == ')' {
			return true
		}
	}
	return false
}
