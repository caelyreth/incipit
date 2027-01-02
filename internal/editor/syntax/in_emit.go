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

func (c *IncCodec) emit(w io.Writer, snap *doc.Snapshot) error {
	if snap == nil || snap.Root() == nil {
		return nil
	}
	e := &inEmitter{codec: c, snap: snap}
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
		} else if hasProv && prov.LeadTrivia != nil && prov.LeadTrivia.Valid() &&
			(prov.LeadTrivia.Start == 0 || (snap.SourceFile() != nil && snap.SourceFile().HasBOM && prov.LeadTrivia.Start == 3)) {
			e.buf.Write(prov.LeadTrivia.Bytes())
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

func firstLineOf(s string) string {
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		return s[:nl]
	}
	return s
}

func writeKV(b *strings.Builder, indent, key, val string) {
	b.WriteString(indent)
	b.WriteByte('/')
	b.WriteString(key)
	b.WriteString(" = ")
	b.WriteString(val)
	b.WriteByte('\n')
}

func (e *inEmitter) canUseRaw(n *doc.Node, prov doc.Provenance, hasProv bool, indent string, forceOrdStart bool) bool {
	if !hasProv || prov.Raw == nil || !prov.Raw.Valid() || prov.OrigPrefix != indent {
		return false
	}
	if forceOrdStart && isOrderedList(n) {
		_, _, _, explicit, ok := matchListMarker(stripIndent(firstLineOf(string(prov.Raw.Bytes())), len(indent)))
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

func (e *inEmitter) emitBlock(n *doc.Node, indent string, forceOrdStart bool) {
	switch n.Kind() {
	case profile.Meta:
		e.emitMetaNode(n)
	case profile.Heading:
		level, anchor := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6), attrText(n, profile.FieldAnchor)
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
			raw := escapeBOLIfNeeded(e.emitInlineLine(ln, false, false, isLast && anchor == ""), false, isLast && anchor == "")
			e.buf.WriteString(raw)
			if isLast {
				writeAnchorSuffix(&e.buf, raw, anchor)
			}
		}
	case profile.Divider:
		if anchor := attrText(n, profile.FieldAnchor); anchor != "" {
			e.buf.WriteString(indent)
			e.buf.WriteString("/divider\n")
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
		switch flavor {
		case "raw":
			emitLiteralSlashBlock(&e.buf, "raw", info, attrText(n, profile.FieldAnchor), body, indent, true)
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
				fence := strings.Repeat("/", literalFenceWidth(body))
				e.buf.WriteString(indent)
				e.buf.WriteString(fence)
				e.buf.WriteString(rule.Kind)
				if args != "" {
					e.buf.WriteByte(' ')
					e.buf.WriteString(args)
				}
				e.buf.WriteByte('\n')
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
				e.buf.WriteString(fence)
			}
		}
	}
}

func (e *inEmitter) canUseItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, indent string, style profile.ListStyle, start int, first, forceOrdStart bool) bool {
	if !hasProv || prov.Raw == nil || !prov.Raw.Valid() || prov.OrigPrefix != indent {
		return false
	}
	st, gotStart, gotTask, explicit, ok := matchListMarker(stripIndent(firstLineOf(string(prov.Raw.Bytes())), len(indent)))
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
	fence := strings.Repeat("/", fw)
	e.buf.WriteString(fence)
	e.buf.WriteString("meta\n")
	for _, rec := range records {
		if k, v := metaKVOf(rec); k == "" {
			e.buf.WriteString(v)
			e.buf.WriteByte('\n')
		} else {
			writeKV(&e.buf, "", k, v)
		}
	}
	e.buf.WriteString(fence)
}

func (e *inEmitter) emitListItem(style profile.ListStyle, start int, first, forceOrdStart bool, item *doc.Node, indent string) {
	task, anchor := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask))), attrText(item, profile.FieldAnchor)
	e.buf.WriteString(indent)
	if style == profile.Bullet {
		e.buf.WriteByte('-')
	} else {
		e.buf.WriteByte('+')
		if first && (start != 1 || forceOrdStart) {
			e.buf.WriteString(strconv.Itoa(start))
		}
	}
	if task == profile.TaskOpen {
		e.buf.WriteString("- ")
	} else if task == profile.TaskDone {
		e.buf.WriteString("+ ")
	} else {
		e.buf.WriteByte(' ')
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

func writeIndentedBody(b *strings.Builder, body, indent string) {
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

func emitLiteralSlashBlock(b *strings.Builder, kind, info, anchor, body, indent string, escapeArgs bool) {
	fence := strings.Repeat("/", literalFenceWidth(body))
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
		writeIndentedBody(b, body, indent)
	}
	b.WriteString(indent)
	b.WriteString(fence)
}

func (e *inEmitter) emitContainerSlashBlock(kind string, n *doc.Node, indent string) {
	fence := strings.Repeat("/", e.blockFenceWidth(n))
	e.buf.WriteString(indent)
	e.buf.WriteString(fence)
	e.buf.WriteString(kind)
	e.buf.WriteByte('\n')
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
		if _, _, isKV := matchHeaderKV(stripIndent(firstLineOf(bs), len(indent))); isKV {
			e.buf.WriteByte('\n')
		}
		e.buf.WriteString(bs)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	e.buf.WriteString(fence)
}

func (e *inEmitter) emitFigureNode(n *doc.Node, indent string) {
	media, anchor := attrText(n, profile.FieldMedia), attrText(n, profile.FieldAnchor)
	align := profile.Align(attrInt(n, profile.FieldAlign, int(profile.AlignCenter)))
	span, width, height := attrInt(n, profile.FieldSpan, 0), attrInt(n, profile.FieldWidth, 0), attrInt(n, profile.FieldHeight, 0)
	e.buf.WriteString(indent)
	e.buf.WriteString("/figure")
	if media != "" {
		e.buf.WriteByte(' ')
		e.buf.WriteString(media)
	}
	e.buf.WriteByte('\n')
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
	if capItems := docItemsOf(n.Slot(0).Content()); len(capItems) > 0 {
		e.buf.WriteString(indent)
		e.buf.WriteString(escapeBOLIfNeeded(e.emitInlineLine(capItems, false, false, false), true, false))
		e.buf.WriteByte('\n')
	}
	e.buf.WriteString(indent)
	e.buf.WriteByte('/')
}

func (e *inEmitter) emitTableNode(n *doc.Node, indent string) {
	anchor, hasHeader := attrText(n, profile.FieldAnchor), attrBool(n, profile.FieldHeader, true)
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
		writeKV(&e.buf, indent, "id", anchor)
	}
	if hasNonDefaultTableCols(cols) {
		var cb strings.Builder
		for i, col := range cols {
			if i > 0 {
				cb.WriteString(", ")
			}
			cb.WriteString(alignName(col.align))
			if col.width > 0 {
				cb.WriteByte(' ')
				cb.WriteString(strconv.Itoa(col.width))
			}
			if col.fit {
				cb.WriteString(" fit")
			}
		}
		writeKV(&e.buf, indent, "columns", cb.String())
	}
	if !hasHeader {
		writeKV(&e.buf, indent, "header", "false")
	}
	numCols := len(cols)
	for _, row := range n.Slot(0).Children() {
		cells := row.Slot(0).Children()
		cellLines := make([][]string, numCols)
		maxLines := 1
		for j := range numCols {
			if j < len(cells) {
				if items := docItemsOf(cells[j].Slot(0).Content()); len(items) > 0 {
					parts := splitDocItemsByNewline(items)
					ss := make([]string, len(parts))
					for k, p := range parts {
						ss[k] = e.emitInlineLine(p, true, false, false)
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
		_, _, need = matchHeaderKV(line)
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

type emitSegKind uint8

const (
	segText emitSegKind = iota
	segCode
	segLink
	segFormula
	segExt
)

type emitSeg struct {
	kind                        emitSegKind
	text, dest, dialect         string
	extKind, extArgs            string
	mask                        uint8
	rich                        bool
	children                    []emitSeg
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
				segs = append(segs, emitSeg{kind: segLink, dest: url, children: e.buildEmitSegs(items[i:j], false)})
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			segs = append(segs, emitSeg{kind: segCode, text: it.Text})
		} else {
			segs = append(segs, emitSeg{kind: segText, text: it.Text, mask: proseMaskOf(it.Marks)})
		}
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
		kind, args := attrText(n, profile.FieldFlavor), attrText(n, profile.FieldArgs)
		if isKnownRichExt(kind) {
			return emitSeg{kind: segExt, extKind: kind, extArgs: args, rich: true, children: e.buildEmitSegs(docItemsOf(n.Slot(0).Content()), false)}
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
						return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, rich: true, children: e.buildEmitSegs(richItems, false)}
					}
					return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, text: text}
				}
			}
		}
		return emitSeg{kind: segText}
	}
}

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
		lo := 0
		for lo < len(s.text) {
			r, sz := utf8.DecodeRuneInString(s.text[lo:])
			if !unicode.IsSpace(r) {
				break
			}
			lo += sz
		}
		if lo == len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text})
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
			flat = append(flat, emitSeg{kind: segText, text: s.text[:lo]})
		}
		flat = append(flat, emitSeg{kind: segText, text: s.text[lo:hi], mask: s.mask})
		if hi < len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text[hi:]})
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
	return emitSegLine(e.buildEmitSegs(items, !inLink), inTable, inLink, escapeTrailingAnchor)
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
		if segContainsByte(s, '$') {
			lastDollarIdx = i
		}
		if s.kind == segLink || segContainsByte(s, ']') {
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
		prevNonSpace := b.Len() > 0 && !endsWithSpaceSeq(b.String())

		switch s.kind {
		case segCode:
			transition(0)
			writeCodeSpan(&b, s.text, false)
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
			emitInLiteralRun(&b, s.text, inLitCtx{
				inTable: inTable, inLink: inLink, openDelim: openDelim, closeDelim: closeDelim, nextByte: nb,
				prevNonSpace: prevNonSpace || openDelim != 0, nextNonSpace: nextNonSpace || closeDelim != 0,
				hasLaterDollar: i < lastDollarIdx, hasLaterBracket: i < lastCloseBracketIdx,
				afterArglessExt: afterArglessExt, afterDollar: afterDollarFormula,
			})
			afterArglessExt, afterDollarFormula = false, false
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
				writeEscapedPair(&b, s.text, '[', ']')
				b.WriteString("](")
				writeEscapedPair(&b, dialect, '(', ')')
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
			afterArglessExt, afterDollarFormula = false, false
		case segExt:
			transition(0)
			b.WriteByte('/')
			b.WriteString(s.extKind)
			b.WriteByte('[')
			if s.rich {
				b.WriteString(emitSegLine(s.children, inTable, true, false))
			} else {
				writeEscapedPair(&b, s.text, '[', ']')
			}
			b.WriteByte(']')
			if s.extArgs != "" {
				b.WriteByte('(')
				writeEscapedPair(&b, s.extArgs, '(', ')')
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
	case segLink, segExt:
		if strings.IndexByte(s.dest, b) >= 0 || strings.IndexByte(s.text, b) >= 0 || strings.IndexByte(s.extArgs, b) >= 0 {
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

func writeEscapedPair(b *strings.Builder, s string, open, close byte) {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\\' || c == open || c == close {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
}

func writeInLinkDest(b *strings.Builder, dest string) {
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
		writeEscapedPair(b, dest, '<', '>')
		b.WriteByte('>')
		return
	}
	writeEscapedPair(b, dest, '\\', '\\')
}

type inLitCtx struct {
	inTable, inLink               bool
	openDelim, closeDelim         byte
	nextByte                      byte
	prevNonSpace, nextNonSpace    bool
	hasLaterDollar, hasLaterBracket bool
	afterArglessExt, afterDollar  bool
}

func emitInLiteralRun(b *strings.Builder, s string, ctx inLitCtx) {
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
			if k == 1 && (next == 0 || inCharTable[next]&chInEscape == 0) {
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
			canOpen := (i+run < n && !startsWithSpaceSeq(s[i+run:])) || (i+run == n && ctx.nextNonSpace)
			canClose := (i > 0 && !endsWithSpaceSeq(s[:i])) || (i == 0 && ctx.prevNonSpace)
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
			if (i == 0 && ctx.openDelim == '+') || (i+run == n && ctx.closeDelim == '+') {
				for range run {
					b.WriteString(`\+`)
				}
			} else if run == 2 {
				blocked := i > 0 && i+2 < n && inCharTable[s[i-1]]&chInAlnum != 0 && inCharTable[s[i+2]]&chInAlnum != 0
				canOpen := (i+2 < n && !startsWithSpaceSeq(s[i+2:])) || (i+2 == n && ctx.nextNonSpace)
				canClose := (i > 0 && !endsWithSpaceSeq(s[:i])) || (i == 0 && ctx.prevNonSpace)
				if !blocked && (canOpen || canClose) {
					b.WriteString(`\++`)
				} else {
					b.WriteString("++")
				}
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
	for j < len(s) && inCharTable[s[j]]&chInKind != 0 {
		j++
	}
	return j-(i+1) <= 32 && j < len(s) && s[j] == '['
}

func escapeTrailingAnchorIfNeeded(line string) string {
	if idx := strings.LastIndexByte(line, '^'); idx > 0 && line[idx-1] == ' ' && isValidAnchor(line[idx+1:]) {
		return line[:idx] + `\^` + line[idx+1:]
	}
	return line
}
