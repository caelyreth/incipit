package syntax

import (
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// emit writes snap as .in v1 bytes to w.
// Untouched nodes carrying valid doc.Provenance.Raw emit their exact original
// bytes verbatim (0-byte diff); dirty or synthesized nodes emit canonical .in v1.
func (c *IncCodec) emit(w io.Writer, snap *doc.Snapshot) error {
	if snap == nil || snap.Root() == nil {
		return nil
	}
	e := &inEmitter{
		codec: c,
		snap:  snap,
	}
	if sf := snap.SourceFile(); sf != nil && sf.HasBOM {
		e.buf.WriteString("\xEF\xBB\xBF")
	}

	root := snap.Root()
	children := root.Slot(0).Children()
	if len(children) == 0 {
		return nil
	}

	allUntouched := true
	for i, child := range children {
		forceOrdStart := i > 0 && isOrderedList(child) && isOrderedList(children[i-1])
		prov, hasProv := snap.Provenance(child.ID())
		if i > 0 {
			if hasProv && prov.LeadTrivia != nil && prov.LeadTrivia.Valid() {
				e.buf.Write(prov.LeadTrivia.Bytes())
			} else {
				e.buf.WriteString("\n\n")
			}
		} else if hasProv && prov.LeadTrivia != nil && prov.LeadTrivia.Valid() {
			// Preserve leading trivia only if block 0 was originally at file start
			// (no inter-block blank lines leaked when original block 0 was deleted).
			if prov.LeadTrivia.Start == 0 || (snap.SourceFile() != nil && snap.SourceFile().HasBOM && prov.LeadTrivia.Start == 3) {
				e.buf.Write(prov.LeadTrivia.Bytes())
			}
		}

		if e.canUseRaw(child, prov, hasProv, "", forceOrdStart) {
			e.buf.Write(prov.Raw.Bytes())
		} else {
			allUntouched = false
			e.emitBlock(child, "", forceOrdStart)
		}
	}

	if rProv, ok := snap.Provenance(root.ID()); ok && rProv.TrailTrivia != nil && rProv.TrailTrivia.Valid() && allUntouched {
		e.buf.Write(rProv.TrailTrivia.Bytes())
	} else if e.buf.Len() > 0 && e.buf.String()[e.buf.Len()-1] != '\n' {
		e.buf.WriteByte('\n')
	}

	if e.buf.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(w, e.buf.String())
	return err
}

type inEmitter struct {
	codec *IncCodec
	snap  *doc.Snapshot
	buf   strings.Builder
}

func (e *inEmitter) canUseRaw(n *doc.Node, prov doc.Provenance, hasProv bool, indent string, forceOrdStart bool) bool {
	if !hasProv || prov.Raw == nil || !prov.Raw.Valid() {
		return false
	}
	if prov.OrigPrefix != indent {
		return false
	}
	if forceOrdStart && isOrderedList(n) {
		// Ensure raw starts with an explicit +<digits> marker so adjacent ordered lists don't merge.
		raw := string(prov.Raw.Bytes())
		line0 := raw
		if nl := strings.IndexByte(line0, '\n'); nl >= 0 {
			line0 = line0[:nl]
		}
		_, _, _, explicit, ok := matchListMarker(stripIndent(line0, len(indent)))
		if !ok || !explicit {
			return false
		}
	}
	return true
}

func isOrderedList(n *doc.Node) bool {
	if n == nil || n.Kind() != profile.List {
		return false
	}
	if v, ok := n.Attrs().Get(profile.FieldListStyle); ok {
		return profile.ListStyle(v.Int()) == profile.Ordered
	}
	return false
}

func attrText(n *doc.Node, num uint16) string {
	if v, ok := n.Attrs().Get(num); ok && v.Kind() == doc.ValueText {
		return v.Text()
	}
	return ""
}

func attrInt(n *doc.Node, num uint16, def int) int {
	if v, ok := n.Attrs().Get(num); ok && v.Kind() == doc.ValueInt {
		return int(v.Int())
	}
	return def
}

func attrBool(n *doc.Node, num uint16, def bool) bool {
	if v, ok := n.Attrs().Get(num); ok && v.Kind() == doc.ValueBool {
		return v.Bool()
	}
	return def
}

func literalFenceWidth(body string) int {
	n := 1
	if body == "" {
		return n
	}
	start := 0
	for i := 0; i <= len(body); i++ {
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
		return 0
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
			if w := e.maxSlashWidthInSubtree(c); w > maxChild {
				maxChild = w
			}
		}
		return maxChild + 1
	default:
		if rule := e.findCustomBlockRule(n); rule != nil {
			if _, _, body, ok := rule.Emit(n); ok {
				return literalFenceWidth(body)
			}
		}
		return 0
	}
}

func (e *inEmitter) maxSlashWidthInSubtree(n *doc.Node) int {
	w := e.blockFenceWidth(n)
	for _, sl := range n.Slots() {
		if sl.IsInline() {
			continue
		}
		for _, c := range sl.Children() {
			if cw := e.maxSlashWidthInSubtree(c); cw > w {
				w = cw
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
	if kids[0].Kind() == profile.Paragraph {
		return true
	}
	if kids[0].Kind() == profile.Quote {
		return isCompactQuoteNode(kids[0])
	}
	return false
}

func (e *inEmitter) findCustomBlockRule(n *doc.Node) *SlashBlockRule {
	if len(e.codec.blocks) == 0 {
		return nil
	}
	for _, r := range e.codec.blocks {
		if r.Emit != nil {
			if _, _, _, ok := r.Emit(n); ok {
				return r
			}
		}
	}
	return nil
}

func (e *inEmitter) emitBlock(n *doc.Node, indent string, forceOrdStart bool) {
	switch n.Kind() {
	case profile.Meta:
		e.emitMetaNode(n)

	case profile.Heading:
		level := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6)
		anchor := attrText(n, profile.FieldAnchor)
		e.buf.WriteString(indent)
		for range level {
			e.buf.WriteByte('=')
		}
		e.buf.WriteByte(' ')
		text := e.emitInlineLine(docItemsOf(n.Slot(0).Content()), false, false, anchor == "")
		if anchor == "" && text != "" && text[0] == '^' && isValidAnchor(text[1:]) {
			text = `\` + text
		}
		e.buf.WriteString(text)
		writeAnchorSuffix(&e.buf, text, anchor)

	case profile.Paragraph:
		anchor := attrText(n, profile.FieldAnchor)
		lines := splitDocItemsByNewline(docItemsOf(n.Slot(0).Content()))
		if len(lines) == 0 {
			lines = [][]doc.Item{nil}
		}
		for i, ln := range lines {
			if i > 0 {
				e.buf.WriteByte('\n')
			}
			e.buf.WriteString(indent)
			isLast := i == len(lines)-1
			raw := e.emitInlineLine(ln, false, false, isLast && anchor == "")
			raw = escapeBOLIfNeeded(raw, false, isLast && anchor == "")
			e.buf.WriteString(raw)
			if isLast {
				writeAnchorSuffix(&e.buf, raw, anchor)
			}
		}

	case profile.Divider:
		anchor := attrText(n, profile.FieldAnchor)
		if anchor != "" {
			e.buf.WriteString(indent)
			e.buf.WriteString("/divider\n")
			e.buf.WriteString(indent)
			e.buf.WriteString("/id = ")
			e.buf.WriteString(anchor)
			e.buf.WriteByte('\n')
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
			for i, ln := range strings.Split(sub.buf.String(), "\n") {
				if i > 0 {
					e.buf.WriteByte('\n')
				}
				e.buf.WriteString(indent)
				e.buf.WriteString("/ ")
				e.buf.WriteString(ln)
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
		style := profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet)))
		start := attrInt(n, profile.FieldListStart, 1)
		items := n.Slot(0).Children()
		for i, item := range items {
			if i > 0 {
				e.buf.WriteByte('\n')
			}
			prov, hasProv := e.snap.Provenance(item.ID())
			if e.canUseItemRaw(item, prov, hasProv, indent, style, start, i == 0, forceOrdStart) {
				e.buf.Write(prov.Raw.Bytes())
				continue
			}
			e.emitListItem(style, start, i == 0, forceOrdStart, item, indent)
		}

	case profile.Code:
		info := attrText(n, profile.FieldInfo)
		anchor := attrText(n, profile.FieldAnchor)
		body := n.Slot(0).Content().Text()
		emitLiteralSlashBlock(&e.buf, "code", info, anchor, body, indent, true)

	case profile.Math:
		dialect := ""
		if profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))) == profile.DialectTypst {
			dialect = "typst"
		}
		anchor := attrText(n, profile.FieldAnchor)
		body := n.Slot(0).Content().Text()
		emitLiteralSlashBlock(&e.buf, "math", dialect, anchor, body, indent, true)

	case profile.OpaqueBlock:
		flavor := attrText(n, profile.FieldFlavor)
		info := attrText(n, profile.FieldInfo)
		anchor := attrText(n, profile.FieldAnchor)
		body := n.Slot(0).Content().Text()
		switch flavor {
		case "raw":
			emitLiteralSlashBlock(&e.buf, "raw", info, anchor, body, indent, true)
		case "ref":
			emitLiteralSlashBlock(&e.buf, "ref", "", "", body, indent, false)
		default:
			if flavor == "" {
				flavor = "opaque"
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
				fence := strings.Repeat("/", fw)
				e.buf.WriteString(indent)
				e.buf.WriteString(fence)
				e.buf.WriteString(rule.Kind)
				if args != "" {
					e.buf.WriteByte(' ')
					e.buf.WriteString(args)
				}
				e.buf.WriteByte('\n')
				for _, kv := range headers {
					e.buf.WriteString(indent)
					e.buf.WriteByte('/')
					e.buf.WriteString(kv.Key)
					e.buf.WriteString(" = ")
					e.buf.WriteString(kv.Value)
					e.buf.WriteByte('\n')
				}
				if body != "" {
					firstLine := body
					if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
						firstLine = firstLine[:nl]
					}
					if _, _, isKV := matchHeaderKV(firstLine); isKV {
						e.buf.WriteByte('\n')
					}
					for _, ln := range strings.Split(body, "\n") {
						if ln != "" {
							e.buf.WriteString(indent)
							e.buf.WriteString(ln)
						}
						e.buf.WriteByte('\n')
					}
				}
				e.buf.WriteString(indent)
				e.buf.WriteString(fence)
			}
		}
	}
}

func (e *inEmitter) canUseItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, indent string, style profile.ListStyle, start int, first, forceOrdStart bool) bool {
	if !hasProv || prov.Raw == nil || !prov.Raw.Valid() || prov.OrigPrefix != indent {
		return false
	}
	raw := string(prov.Raw.Bytes())
	line0 := raw
	if nl := strings.IndexByte(line0, '\n'); nl >= 0 {
		line0 = line0[:nl]
	}
	st, gotStart, gotTask, explicit, ok := matchListMarker(stripIndent(line0, len(indent)))
	if !ok || st != style {
		return false
	}
	wantTask := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask)))
	if gotTask != wantTask {
		return false
	}
	if first && style == profile.Ordered {
		if forceOrdStart && !explicit {
			return false
		}
		if start != 1 && (!explicit || gotStart != start) {
			return false
		}
		if start == 1 && explicit && gotStart != 1 {
			return false
		}
	}
	return true
}

func (e *inEmitter) emitMetaNode(n *doc.Node) {
	v, ok := n.Attrs().Get(profile.FieldMetaEntries)
	var records []doc.Attrs
	if ok && v.Kind() == doc.ValueList {
		records = v.Records()
	}
	fw := 1
	for _, rec := range records {
		kvKey := ""
		kvVal := ""
		if fk, ok := rec.Get(profile.FieldMetaKey); ok {
			kvKey = fk.Text()
		}
		if fv, ok := rec.Get(profile.FieldMetaValue); ok {
			kvVal = fv.Text()
		}
		if kvKey == "" {
			if k := bareSlashLen(kvVal); k >= fw {
				fw = k + 1
			}
		}
	}
	fence := strings.Repeat("/", fw)
	e.buf.WriteString(fence)
	e.buf.WriteString("meta\n")
	for _, rec := range records {
		kvKey := ""
		kvVal := ""
		if fk, ok := rec.Get(profile.FieldMetaKey); ok {
			kvKey = fk.Text()
		}
		if fv, ok := rec.Get(profile.FieldMetaValue); ok {
			kvVal = fv.Text()
		}
		if kvKey == "" {
			e.buf.WriteString(kvVal)
			e.buf.WriteByte('\n')
			continue
		}
		e.buf.WriteByte('/')
		e.buf.WriteString(kvKey)
		e.buf.WriteString(" = ")
		e.buf.WriteString(kvVal)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(fence)
}

func (e *inEmitter) emitListItem(style profile.ListStyle, start int, first, forceOrdStart bool, item *doc.Node, indent string) {
	task := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask)))
	anchor := attrText(item, profile.FieldAnchor)

	e.buf.WriteString(indent)
	if style == profile.Bullet {
		switch task {
		case profile.TaskOpen:
			e.buf.WriteString("-- ")
		case profile.TaskDone:
			e.buf.WriteString("-+ ")
		default:
			e.buf.WriteString("- ")
		}
	} else {
		e.buf.WriteByte('+')
		if first && (start != 1 || forceOrdStart) {
			e.buf.WriteString(strconv.Itoa(start))
		}
		switch task {
		case profile.TaskOpen:
			e.buf.WriteString("- ")
		case profile.TaskDone:
			e.buf.WriteString("+ ")
		default:
			e.buf.WriteByte(' ')
		}
	}

	childIndent := indent + "  "
	lines := splitDocItemsByNewline(docItemsOf(item.Slot(0).Content()))
	if len(lines) == 0 {
		lines = [][]doc.Item{nil}
	}
	for i, ln := range lines {
		isLast := i == len(lines)-1
		if i > 0 {
			e.buf.WriteByte('\n')
			e.buf.WriteString(childIndent)
		}
		raw := e.emitInlineLine(ln, false, false, isLast && anchor == "")
		if i > 0 {
			raw = escapeBOLIfNeeded(raw, false, isLast && anchor == "")
		} else if isLast && anchor == "" && raw != "" && raw[0] == '^' && isValidAnchor(raw[1:]) {
			raw = `\` + raw
		}
		e.buf.WriteString(raw)
		if isLast {
			writeAnchorSuffix(&e.buf, raw, anchor)
		}
	}

	children := item.Slot(1).Children()
	for i, child := range children {
		if i == 0 && child.Kind() == profile.List {
			e.buf.WriteByte('\n')
		} else {
			e.buf.WriteString("\n\n")
		}
		forceOrd := i > 0 && isOrderedList(child) && isOrderedList(children[i-1])
		prov, hasProv := e.snap.Provenance(child.ID())
		if e.canUseRaw(child, prov, hasProv, childIndent, forceOrd) {
			e.buf.Write(prov.Raw.Bytes())
		} else {
			e.emitBlock(child, childIndent, forceOrd)
		}
	}
}

func emitLiteralSlashBlock(b *strings.Builder, kind, info, anchor, body, indent string, escapeArgs bool) {
	n := literalFenceWidth(body)
	fence := strings.Repeat("/", n)
	b.WriteString(indent)
	b.WriteString(fence)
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
		start := 0
		for i := 0; i <= len(body); i++ {
			if i == len(body) || body[i] == '\n' {
				ln := body[start:i]
				if ln != "" {
					b.WriteString(indent)
					b.WriteString(ln)
				}
				b.WriteByte('\n')
				start = i + 1
			}
		}
	}
	b.WriteString(indent)
	b.WriteString(fence)
}

func (e *inEmitter) emitContainerSlashBlock(kind string, n *doc.Node, indent string) {
	fw := e.blockFenceWidth(n)
	fence := strings.Repeat("/", fw)
	e.buf.WriteString(indent)
	e.buf.WriteString(fence)
	e.buf.WriteString(kind)
	e.buf.WriteByte('\n')

	if anchor := attrText(n, profile.FieldAnchor); anchor != "" {
		e.buf.WriteString(indent)
		e.buf.WriteString("/id = ")
		e.buf.WriteString(anchor)
		e.buf.WriteByte('\n')
	}
	if n.Kind() == profile.Comment {
		if author := attrText(n, profile.FieldAuthor); author != "" {
			e.buf.WriteString(indent)
			e.buf.WriteString("/author = ")
			e.buf.WriteString(author)
			e.buf.WriteByte('\n')
		}
	}

	children := n.Slot(0).Children()
	if len(children) > 0 {
		sub := &inEmitter{codec: e.codec, snap: e.snap}
		for i, c := range children {
			if i > 0 {
				sub.buf.WriteString("\n\n")
			}
			forceOrd := i > 0 && isOrderedList(c) && isOrderedList(children[i-1])
			prov, hasProv := e.snap.Provenance(c.ID())
			if e.canUseRaw(c, prov, hasProv, indent, forceOrd) {
				sub.buf.Write(prov.Raw.Bytes())
			} else {
				sub.emitBlock(c, indent, forceOrd)
			}
		}
		bs := sub.buf.String()
		firstLine := bs
		if nl := strings.IndexByte(firstLine, '\n'); nl >= 0 {
			firstLine = firstLine[:nl]
		}
		if _, _, isKV := matchHeaderKV(stripIndent(firstLine, len(indent))); isKV {
			e.buf.WriteByte('\n')
		}
		e.buf.WriteString(bs)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	e.buf.WriteString(fence)
}

func (e *inEmitter) emitFigureNode(n *doc.Node, indent string) {
	media := attrText(n, profile.FieldMedia)
	anchor := attrText(n, profile.FieldAnchor)
	align := profile.Align(attrInt(n, profile.FieldAlign, int(profile.AlignCenter)))
	span := attrInt(n, profile.FieldSpan, 0)
	width := attrInt(n, profile.FieldWidth, 0)
	height := attrInt(n, profile.FieldHeight, 0)

	e.buf.WriteString(indent)
	e.buf.WriteString("/figure")
	if media != "" {
		e.buf.WriteByte(' ')
		e.buf.WriteString(media)
	}
	e.buf.WriteByte('\n')
	if anchor != "" {
		e.buf.WriteString(indent)
		e.buf.WriteString("/id = ")
		e.buf.WriteString(anchor)
		e.buf.WriteByte('\n')
	}
	if align != profile.AlignCenter {
		e.buf.WriteString(indent)
		e.buf.WriteString("/align = ")
		e.buf.WriteString(alignName(align))
		e.buf.WriteByte('\n')
	}
	if span > 0 {
		e.buf.WriteString(indent)
		e.buf.WriteString("/span = ")
		e.buf.WriteString(strconv.Itoa(span))
		e.buf.WriteByte('\n')
	}
	if width > 0 && height > 0 {
		e.buf.WriteString(indent)
		e.buf.WriteString("/size = ")
		e.buf.WriteString(strconv.Itoa(width))
		e.buf.WriteByte('x')
		e.buf.WriteString(strconv.Itoa(height))
		e.buf.WriteByte('\n')
	}
	if capItems := docItemsOf(n.Slot(0).Content()); len(capItems) > 0 {
		cap := e.emitInlineLine(capItems, false, false, false)
		cap = escapeBOLIfNeeded(cap, true, false)
		e.buf.WriteString(indent)
		e.buf.WriteString(cap)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	e.buf.WriteByte('/')
}

func (e *inEmitter) emitTableNode(n *doc.Node, indent string) {
	anchor := attrText(n, profile.FieldAnchor)
	hasHeader := attrBool(n, profile.FieldHeader, true)
	var cols []tableColSpec
	if v, ok := n.Attrs().Get(profile.FieldColumns); ok && v.Kind() == doc.ValueList {
		for _, rec := range v.Records() {
			var cs tableColSpec
			if a, ok := rec.Get(profile.FieldColumnAlign); ok {
				cs.align = profile.Align(a.Int())
			}
			if w, ok := rec.Get(profile.FieldColumnWidth); ok {
				cs.width = int(w.Int())
			}
			if f, ok := rec.Get(profile.FieldColumnFit); ok {
				cs.fit = f.Bool()
			}
			cols = append(cols, cs)
		}
	}

	e.buf.WriteString(indent)
	e.buf.WriteString("/table\n")
	if anchor != "" {
		e.buf.WriteString(indent)
		e.buf.WriteString("/id = ")
		e.buf.WriteString(anchor)
		e.buf.WriteByte('\n')
	}
	if hasNonDefaultTableCols(cols) {
		e.buf.WriteString(indent)
		e.buf.WriteString("/columns = ")
		for i, col := range cols {
			if i > 0 {
				e.buf.WriteString(", ")
			}
			e.buf.WriteString(alignName(col.align))
			if col.width > 0 {
				e.buf.WriteByte(' ')
				e.buf.WriteString(strconv.Itoa(col.width))
			}
			if col.fit {
				e.buf.WriteString(" fit")
			}
		}
		e.buf.WriteByte('\n')
	}
	if !hasHeader {
		e.buf.WriteString(indent)
		e.buf.WriteString("/header = false\n")
	}

	rows := n.Slot(0).Children()
	numCols := len(cols)
	for _, row := range rows {
		cells := row.Slot(0).Children()
		cellLines := make([][]string, numCols)
		maxLines := 1
		for j := 0; j < numCols; j++ {
			if j < len(cells) {
				items := docItemsOf(cells[j].Slot(0).Content())
				if len(items) > 0 {
					parts := splitDocItemsByNewline(items)
					ss := make([]string, len(parts))
					for k, p := range parts {
						ss[k] = e.emitInlineLine(p, true, false, false)
					}
					cellLines[j] = ss
					if len(ss) > maxLines {
						maxLines = len(ss)
					}
					continue
				}
			}
			cellLines[j] = []string{""}
		}
		for ln := 0; ln < maxLines; ln++ {
			e.buf.WriteString(indent)
			if ln == 0 {
				e.buf.WriteString("| ")
			} else {
				e.buf.WriteString("|+ ")
			}
			for j := 0; j < numCols; j++ {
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

func escapeLiteralArgs(s string, checkTrailingAnchor bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' {
			k := countRun(s, i, '\\')
			var next byte
			if i+k < len(s) {
				next = s[i+k]
			}
			if k == 1 && next != '^' && next != '\\' {
				b.WriteByte('\\')
			} else {
				for range 2 * k {
					b.WriteByte('\\')
				}
			}
			i += k
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	out := b.String()
	if checkTrailingAnchor {
		out = escapeTrailingAnchorIfNeeded(out)
		if out != "" && out[0] == '^' && isValidAnchor(out[1:]) {
			out = `\` + out
		}
	}
	return out
}

func writeAnchorSuffix(b *strings.Builder, emittedText, anchor string) {
	if anchor == "" {
		return
	}
	if emittedText != "" {
		b.WriteByte(' ')
	}
	b.WriteByte('^')
	b.WriteString(anchor)
}

func escapeBOLIfNeeded(line string, inStructured, checkBareAnchor bool) string {
	if line == "" {
		return line
	}
	need := isBlockStarter(line) || bareSlashLen(line) > 0
	if !need && inStructured {
		if _, _, ok := matchHeaderKV(line); ok {
			need = true
		}
	}
	if !need && checkBareAnchor && line[0] == '^' && isValidAnchor(line[1:]) {
		need = true
	}
	if need {
		return `\` + line
	}
	return line
}

// --- Inline Canonical Emission (§6.2) -----------------------------------

func docItemsOf(in *doc.Inline) []doc.Item {
	if in == nil || in.Len() == 0 {
		return nil
	}
	var out []doc.Item
	in.Each(func(_ int, it doc.Item) bool {
		out = append(out, it)
		return true
	})
	return out
}

func splitDocItemsByNewline(items []doc.Item) [][]doc.Item {
	if len(items) == 0 {
		return nil
	}
	lines := [][]doc.Item{{}}
	for _, it := range items {
		if it.Node != nil || !strings.ContainsRune(it.Text, '\n') {
			lines[len(lines)-1] = append(lines[len(lines)-1], it)
			continue
		}
		parts := strings.Split(it.Text, "\n")
		for i, part := range parts {
			if part != "" {
				lines[len(lines)-1] = append(lines[len(lines)-1], doc.TextItem(part, it.Marks))
			}
			if i+1 < len(parts) {
				lines = append(lines, nil)
			}
		}
	}
	return lines
}

// emitSegment is a normalized inline segment ready for canonical .in emission.
type emitSegKind uint8

const (
	segText emitSegKind = iota
	segCode
	segLink
	segFormula
	segExt
)

type emitSeg struct {
	kind     emitSegKind
	text     string
	mask     uint8
	dest     string
	children []emitSeg
	dialect  string
	extKind  string
	extArgs  string
	rich     bool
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

func (e *inEmitter) buildEmitSegs(items []doc.Item, allowLinks bool) []emitSeg {
	var segs []emitSeg
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			segs = append(segs, e.nodeToEmitSeg(it.Node))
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
				kids := e.buildEmitSegs(items[i:j], false)
				segs = append(segs, emitSeg{kind: segLink, dest: url, children: kids})
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			segs = append(segs, emitSeg{kind: segCode, text: it.Text})
			i++
			continue
		}
		segs = append(segs, emitSeg{kind: segText, text: it.Text, mask: proseMaskOf(it.Marks)})
		i++
	}
	return normalizeEmitSegs(segs)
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
		kind := attrText(n, profile.FieldFlavor)
		args := attrText(n, profile.FieldArgs)
		items := docItemsOf(n.Slot(0).Content())
		if isKnownRichExt(kind) {
			return emitSeg{kind: segExt, extKind: kind, extArgs: args, rich: true, children: e.buildEmitSegs(items, false)}
		}
		return emitSeg{kind: segExt, extKind: kind, extArgs: args, text: n.Slot(0).Content().Text()}

	case profile.OpaqueInline:
		flavor := attrText(n, profile.FieldFlavor)
		if flavor == "" {
			flavor = "html"
		}
		raw := attrText(n, profile.FieldRaw)
		if raw == "" && n.NumSlots() > 0 {
			raw = n.Slot(0).Content().Text()
		}
		return emitSeg{kind: segExt, extKind: "raw", extArgs: flavor, text: raw}

	default:
		for _, r := range e.codec.inlines {
			if r.Emit != nil {
				if text, args, richItems, ok := r.Emit(n); ok {
					if r.Rich {
						return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, rich: true, children: e.buildEmitSegs(richItems, false)}
					}
					return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, text: text}
				}
			}
		}
		return emitSeg{kind: segText}
	}
}

// normalizeEmitSegs hoists leading/trailing spaces outside Em/Strong/Strike runs
// and coalesces adjacent text runs with identical marks (§6.2).
func normalizeEmitSegs(segs []emitSeg) []emitSeg {
	var flat []emitSeg
	for _, s := range segs {
		if s.kind == segText && s.text == "" {
			continue
		}
		if s.kind != segText || s.mask == 0 {
			flat = append(flat, s)
			continue
		}
		// Hoist leading/trailing Unicode whitespace out of marked prose runs.
		lo := 0
		for lo < len(s.text) {
			r, sz := utf8.DecodeRuneInString(s.text[lo:])
			if !unicode.IsSpace(r) {
				break
			}
			lo += sz
		}
		if lo == len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text, mask: 0})
			continue
		}
		hi := len(s.text)
		for hi > lo {
			r, sz := utf8.DecodeLastRuneInString(s.text[:hi])
			if !unicode.IsSpace(r) {
				break
			}
			hi -= sz
		}
		if lo > 0 {
			flat = append(flat, emitSeg{kind: segText, text: s.text[:lo], mask: 0})
		}
		flat = append(flat, emitSeg{kind: segText, text: s.text[lo:hi], mask: s.mask})
		if hi < len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text[hi:], mask: 0})
		}
	}
	out := make([]emitSeg, 0, len(flat))
	for _, s := range flat {
		if n := len(out); n > 0 && s.kind == segText && out[n-1].kind == segText && out[n-1].mask == s.mask {
			out[n-1].text += s.text
			continue
		}
		out = append(out, s)
	}
	return out
}

func (e *inEmitter) emitInlineLine(items []doc.Item, inTable, inLink, escapeTrailingAnchor bool) string {
	segs := e.buildEmitSegs(items, !inLink)
	return emitSegLine(segs, inTable, inLink, escapeTrailingAnchor)
}

func emitSegLine(segs []emitSeg, inTable, inLink, escapeTrailingAnchor bool) string {
	if len(segs) == 0 {
		return ""
	}
	var b strings.Builder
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
			for range stars {
				b.WriteByte('*')
			}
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
		if diff == 0 {
			return 0
		}
		if from&inMaskStrike != 0 && to&inMaskStrike == 0 {
			return '+'
		}
		if diff&(inMaskEm|inMaskStrong) != 0 {
			return '*'
		}
		if from&inMaskStrike == 0 && to&inMaskStrike != 0 {
			return '+'
		}
		return 0
	}

	lastDollarIdx := -1
	lastCloseBracketIdx := -1
	for i, s := range segs {
		if segContainsByte(s, '$') {
			lastDollarIdx = i
		}
		if s.kind == segLink || segContainsByte(s, ']') {
			lastCloseBracketIdx = i
		}
	}

	afterArglessExt := false
	afterDollarFormula := false

	for i, s := range segs {
		var nextByte byte
		nextNonSpace := false
		if i+1 < len(segs) {
			nextByte = firstSegEmittedByte(segs[i+1])
			nextNonSpace = startsNonSpaceSeg(segs[i+1])
		}
		prevNonSpace := b.Len() > 0 && !endsWithSpace(b.String())
		hasLaterDollar := i < lastDollarIdx
		hasLaterBracket := i < lastCloseBracketIdx

		switch s.kind {
		case segCode:
			transition(0)
			writeCodeSpan(&b, s.text)
			afterArglessExt = false
			afterDollarFormula = false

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
			emitInLiteralRun(&b, s.text, inLitCtx{
				inTable:         inTable,
				inLink:          inLink,
				openDelim:       openDelim,
				closeDelim:      closeDelim,
				nextByte:        nb,
				prevNonSpace:    prevNonSpace || openDelim != 0,
				nextNonSpace:    nextNonSpace || closeDelim != 0,
				hasLaterDollar:  hasLaterDollar,
				hasLaterBracket: hasLaterBracket,
				afterArglessExt: afterArglessExt,
				afterDollar:     afterDollarFormula,
			})
			afterArglessExt = false
			afterDollarFormula = false

		case segFormula:
			transition(0)
			var prevByte byte
			if b.Len() > 0 {
				prevByte = b.String()[b.Len()-1]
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
				writeEscapedBrackets(&b, s.text)
				b.WriteString("](")
				writeEscapedParens(&b, dialect)
				b.WriteByte(')')
				afterDollarFormula = false
			}
			afterArglessExt = false

		case segLink:
			transition(0)
			b.WriteByte('[')
			b.WriteString(emitSegLine(s.children, inTable, true, false))
			b.WriteString("](")
			writeInLinkDest(&b, s.dest)
			b.WriteByte(')')
			afterArglessExt = false
			afterDollarFormula = false

		case segExt:
			transition(0)
			b.WriteByte('/')
			b.WriteString(s.extKind)
			b.WriteByte('[')
			if s.rich {
				b.WriteString(emitSegLine(s.children, inTable, true, false))
			} else {
				writeEscapedBrackets(&b, s.text)
			}
			b.WriteByte(']')
			if s.extArgs != "" {
				b.WriteByte('(')
				writeEscapedParens(&b, s.extArgs)
				b.WriteByte(')')
				afterArglessExt = false
			} else {
				afterArglessExt = true
			}
			afterDollarFormula = false
		}
	}
	transition(0)

	out := b.String()
	if escapeTrailingAnchor {
		out = escapeTrailingAnchorIfNeeded(out)
	}
	return out
}

func segContainsByte(s emitSeg, b byte) bool {
	switch s.kind {
	case segFormula:
		return b == '$' || strings.IndexByte(s.text, b) >= 0
	case segText, segCode:
		return strings.IndexByte(s.text, b) >= 0
	case segLink:
		if strings.IndexByte(s.dest, b) >= 0 {
			return true
		}
		for _, c := range s.children {
			if segContainsByte(c, b) {
				return true
			}
		}
	case segExt:
		if strings.IndexByte(s.text, b) >= 0 || strings.IndexByte(s.extArgs, b) >= 0 {
			return true
		}
		for _, c := range s.children {
			if segContainsByte(c, b) {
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
		if s.mask != 0 {
			if s.mask&(inMaskStrong|inMaskEm) != 0 {
				return '*'
			}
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

func startsNonSpaceSeg(s emitSeg) bool {
	if s.kind != segText || s.mask != 0 {
		return true
	}
	return !startsWithSpace(s.text)
}

func canEmitDollarFormula(src string, nextByte byte) bool {
	if src == "" || startsWithSpace(src) || endsWithSpace(src) || src[0] == '$' {
		return false
	}
	if nextByte == '$' || (nextByte >= '0' && nextByte <= '9') {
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

func writeCodeSpan(b *strings.Builder, s string) {
	maxRun, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	pad := len(s) > 0 && (s[0] == '`' || s[len(s)-1] == '`' || (len(s) >= 2 && s[0] == ' ' && s[len(s)-1] == ' ' && hasNonSpace(s)))
	b.WriteString(fence)
	if pad {
		b.WriteByte(' ')
	}
	b.WriteString(s)
	if pad {
		b.WriteByte(' ')
	}
	b.WriteString(fence)
}

func writeEscapedBrackets(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '[' || c == ']' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
}

func writeEscapedParens(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '(' || c == ')' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
}

func writeInLinkDest(b *strings.Builder, dest string) {
	needAngles := len(dest) > 0 && dest[0] == '<'
	depth := 0
	if !needAngles {
		for i := 0; i < len(dest); i++ {
			c := dest[i]
			if c == ' ' || c == '\t' {
				needAngles = true
				break
			}
			if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth < 0 {
					needAngles = true
					break
				}
			}
		}
		if depth != 0 {
			needAngles = true
		}
	}
	if needAngles {
		b.WriteByte('<')
		for i := 0; i < len(dest); i++ {
			if dest[i] == '>' || dest[i] == '<' || dest[i] == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(dest[i])
		}
		b.WriteByte('>')
		return
	}
	for i := 0; i < len(dest); i++ {
		if dest[i] == '\\' {
			b.WriteString(`\\`)
		} else {
			b.WriteByte(dest[i])
		}
	}
}

type inLitCtx struct {
	inTable         bool
	inLink          bool
	openDelim       byte
	closeDelim      byte
	nextByte        byte
	prevNonSpace    bool
	nextNonSpace    bool
	hasLaterDollar  bool
	hasLaterBracket bool
	afterArglessExt bool
	afterDollar     bool
}

func emitInLiteralRun(b *strings.Builder, s string, ctx inLitCtx) {
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		switch c {
		case '\\':
			k := countRun(s, i, '\\')
			var next byte
			if i+k < n {
				next = s[i+k]
			} else {
				next = ctx.nextByte
			}
			if k == 1 && (next == 0 || !isInEscapeByte(next)) {
				b.WriteByte('\\')
			} else {
				for range 2 * k {
					b.WriteByte('\\')
				}
			}
			i += k

		case '`':
			b.WriteString("\\`")
			i++

		case '*':
			run := countRun(s, i, '*')
			adjDelim := (i == 0 && ctx.openDelim == '*') || (i+run == n && ctx.closeDelim == '*')
			canOpen := (i+run < n && !startsWithSpace(s[i+run:])) || (i+run == n && ctx.nextNonSpace)
			canClose := (i > 0 && !endsWithSpace(s[:i])) || (i == 0 && ctx.prevNonSpace)
			if adjDelim || (run <= 3 && (canOpen || canClose)) {
				for range run {
					b.WriteString(`\*`)
				}
			} else {
				b.WriteString(s[i : i+run])
			}
			i += run

		case '+':
			run := countRun(s, i, '+')
			adjDelim := (i == 0 && ctx.openDelim == '+') || (i+run == n && ctx.closeDelim == '+')
			if adjDelim {
				for range run {
					b.WriteString(`\+`)
				}
				i += run
				continue
			}
			if run == 2 {
				blocked := i > 0 && i+2 < n && isASCIIAlnum(s[i-1]) && isASCIIAlnum(s[i+2])
				canOpen := (i+2 < n && !startsWithSpace(s[i+2:])) || (i+2 == n && ctx.nextNonSpace)
				canClose := (i > 0 && !endsWithSpace(s[:i])) || (i == 0 && ctx.prevNonSpace)
				if !blocked && (canOpen || canClose) {
					b.WriteString(`\++`)
					i += 2
					continue
				}
			}
			b.WriteString(s[i : i+run])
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
				canOpen := (i+1 < n && s[i+1] != '$' && !startsWithSpace(s[i+1:])) || (i+1 == n && ctx.nextNonSpace && ctx.nextByte != '$')
				if okInRun || ((ctx.hasLaterDollar || ctx.inTable) && canOpen) {
					b.WriteString(`\$`)
					i++
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run

		case '[':
			if ctx.inLink || ctx.hasLaterBracket || strings.Contains(s[i+1:], "](") {
				b.WriteString(`\[`)
			} else {
				b.WriteByte('[')
			}
			i++

		case ']':
			if ctx.inLink {
				b.WriteString(`\]`)
			} else {
				b.WriteByte(']')
			}
			i++

		case '(':
			if i == 0 && ctx.afterArglessExt {
				b.WriteString(`\(`)
			} else {
				b.WriteByte('(')
			}
			i++

		case '/':
			if looksLikeExtOpen(s, i) {
				b.WriteString(`\/`)
			} else {
				b.WriteByte('/')
			}
			i++

		case '|':
			if ctx.inTable {
				b.WriteString(`\|`)
			} else {
				b.WriteByte('|')
			}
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
	for j < len(s) && isKindChar(s[j]) {
		j++
	}
	return j-(i+1) <= 32 && j < len(s) && s[j] == '['
}

func escapeTrailingAnchorIfNeeded(line string) string {
	idx := strings.LastIndexByte(line, '^')
	if idx <= 0 || line[idx-1] != ' ' {
		return line
	}
	if isValidAnchor(line[idx+1:]) {
		return line[:idx] + `\^` + line[idx+1:]
	}
	return line
}
