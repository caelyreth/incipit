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

// Empty reports whether the export incurred zero feature loss.
func (r LossReport) Empty() bool { return len(r.Items) == 0 }

func (r *LossReport) add(kind, detail string) {
	if r == nil {
		return
	}
	r.Items = append(r.Items, LossItem{Kind: kind, Detail: detail})
}

// emit writes snap as CommonMark/GFM bytes with Model C+ minimal-diff semantics.
func (c *MDCodec) emit(w io.Writer, snap *doc.Snapshot) error {
	if snap == nil || snap.Root() == nil {
		return nil
	}
	e := &mdEmitter{
		snap: snap,
		eol:  "\n",
	}
	if sf := snap.SourceFile(); sf != nil {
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

// InToMD exports a .in (or mixed) snapshot to standard CommonMark/GFM Markdown,
// ignoring .in Provenance.Raw, stripping writing-only /comment blocks, and
// returning a LossReport of every degraded .in-only feature.
func InToMD(snap *doc.Snapshot, picture func(media string) string) ([]byte, LossReport, error) {
	var report LossReport
	if snap == nil || snap.Root() == nil {
		return nil, report, nil
	}
	e := &mdEmitter{
		snap:    snap.WithProvenance(nil, nil),
		eol:     "\n",
		picture: picture,
		loss:    &report,
		export:  true,
	}
	e.emitDocument(snap.Root(), true)
	if e.buf.Len() == 0 {
		return nil, report, nil
	}
	return []byte(e.buf.String()), report, nil
}

// StripComments returns a publish-ready snapshot with all writing-only
// /comment (profile.Comment) blocks removed. When snap contains no comment
// blocks, snap is returned unchanged with zero allocations.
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
		if child.Kind() == profile.Comment {
			continue
		}
		if cleaned := stripCommentsNode(child, marks); cleaned != nil {
			kept = append(kept, cleaned)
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
	if n == nil {
		return false
	}
	if n.Kind() == profile.Comment {
		return true
	}
	for _, sl := range n.Slots() {
		if sl.IsInline() {
			continue
		}
		for _, c := range sl.Children() {
			if hasCommentBlock(c) {
				return true
			}
		}
	}
	return false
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
			if c.Kind() == profile.Comment {
				continue
			}
			if cleaned := stripCommentsNode(c, marks); cleaned != nil {
				kids = append(kids, cleaned)
			}
		}
		if s.Len() > 0 && len(kids) == 0 {
			return nil
		}
		slots[i] = doc.BlockSlot(kids...)
	}
	return doc.NewNode(n.Kind(), n.Attrs(), slots...)
}

// EmitMarkdownDocument formats root's block children as standard Markdown
// ending in a trailing newline. picture maps a figure's media id to a link
// destination (nil uses the media id verbatim).
func EmitMarkdownDocument(root *doc.Node, picture func(media string) string) string {
	if root == nil {
		return ""
	}
	e := &mdEmitter{
		eol:     "\n",
		picture: picture,
		export:  true,
	}
	e.emitDocument(root, true)
	return e.buf.String()
}

// EmitMarkdownSlice formats a vocab.Slice as standard Markdown for clipboard export.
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
		openStart := 0
		if i == 0 {
			openStart = slice.OpenStart
		}
		e.emitSliceNode(n, openStart, "")
	}
	return e.buf.String()
}

type mdEmitter struct {
	snap    *doc.Snapshot // optional (nil for slice/document-only formatting)
	buf     strings.Builder
	eol     string
	picture func(media string) string
	loss    *LossReport
	export  bool // true for lossy InToMD / EmitMarkdownDocument (strips /comment, ignores Raw)
}

func (e *mdEmitter) provOf(id doc.ID) (doc.Provenance, bool) {
	if e.export || e.snap == nil {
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
				switch child.Kind() {
				case profile.Meta:
					e.loss.add("meta", "stripped /meta header block on Markdown export")
					continue
				case profile.Comment:
					e.loss.add("comment", "stripped writing-only /comment block on Markdown export")
					continue
				}
			}
			blocks = append(blocks, child)
		}
	}
	if len(blocks) == 0 {
		if e.snap != nil {
			if rProv, ok := e.provOf(root.ID()); ok && rProv.TrailTrivia != nil && rProv.TrailTrivia.Valid() {
				e.buf.Write(rProv.TrailTrivia.Bytes())
			}
		}
		return
	}

	for i, blk := range blocks {
		prov, hasProv := e.provOf(blk.ID())
		if i == 0 {
			// LeadTrivia guard: emit LeadTrivia on block 0 ONLY if Start == 0;
			// otherwise suppress inter-block blank lines (preserving BOM if present).
			if hasProv && prov.LeadTrivia != nil && prov.LeadTrivia.Valid() && prov.LeadTrivia.Start == 0 {
				e.buf.Write(prov.LeadTrivia.Bytes())
			} else if !e.export && e.snap != nil && e.snap.SourceFile() != nil && e.snap.SourceFile().HasBOM {
				e.buf.WriteString("\xEF\xBB\xBF")
			}
		} else {
			if hasProv && prov.LeadTrivia != nil && prov.LeadTrivia.Valid() && prov.LeadTrivia.Len() > 0 {
				e.buf.Write(prov.LeadTrivia.Bytes())
			} else {
				e.buf.WriteString(e.eol)
				e.buf.WriteString(e.eol)
			}
		}
		e.emitBlock(blk, "")
	}

	if rProv, ok := e.provOf(root.ID()); ok && rProv.TrailTrivia != nil && rProv.TrailTrivia.Valid() {
		e.buf.Write(rProv.TrailTrivia.Bytes())
	} else if e.buf.Len() > 0 && !strings.HasSuffix(e.buf.String(), "\n") {
		e.buf.WriteString(e.eol)
	}
}

func (e *mdEmitter) emitSliceNode(n *doc.Node, openStart int, prefix string) {
	if n == nil {
		return
	}
	if openStart > 0 && n.Kind() == profile.Heading {
		e.buf.WriteString(e.emitInlineItems(docItemsOf(n.Slot(0).Content()), false))
		return
	}
	e.emitBlock(n, prefix)
}

func (e *mdEmitter) emitBlock(n *doc.Node, curPrefix string) {
	if n == nil {
		return
	}
	if e.loss != nil && attrText(n, profile.FieldAnchor) != "" {
		e.loss.add("anchor", "dropped block anchor ^"+attrText(n, profile.FieldAnchor))
	}

	prov, hasProv := e.provOf(n.ID())
	if hasProv && prov.Raw != nil && prov.Raw.Valid() {
		raw := prov.Raw.Bytes()
		if prov.OrigPrefix == curPrefix {
			e.buf.Write(raw)
			return
		}
		// Mechanical container prefix rewriting (§2.3).
		rewriteMDRawPrefix(&e.buf, raw, prov.OrigPrefix, curPrefix)
		return
	}

	switch n.Kind() {
	case profile.Paragraph:
		text := e.emitInlineItems(docItemsOf(n.Slot(0).Content()), false)
		writeMDPrefixedLines(&e.buf, text, curPrefix, e.eol, true)

	case profile.Heading:
		level := min(max(attrInt(n, profile.FieldLevel, 1), 1), 6)
		text := e.emitInlineItems(docItemsOf(n.Slot(0).Content()), false)
		if hasProv && prov.Style.Variant == variantHeadingSetext && level <= 2 {
			delim := byte('=')
			if level == 2 {
				delim = '-'
			}
			fLen := max(int(prov.Style.FenceLen), 3)
			writeMDPrefixedLines(&e.buf, text, curPrefix, e.eol, false)
			e.buf.WriteString(e.eol)
			e.buf.WriteString(curPrefix)
			for range fLen {
				e.buf.WriteByte(delim)
			}
			return
		}
		e.buf.WriteString(curPrefix)
		for range level {
			e.buf.WriteByte('#')
		}
		if text != "" {
			e.buf.WriteByte(' ')
			e.buf.WriteString(strings.ReplaceAll(text, "\n", " "))
		}

	case profile.Divider:
		delim := prov.Style.Delim
		if delim != '-' && delim != '*' && delim != '_' {
			delim = '-'
		}
		e.buf.WriteString(curPrefix)
		e.buf.WriteByte(delim)
		e.buf.WriteByte(delim)
		e.buf.WriteByte(delim)

	case profile.Code:
		body := n.Slot(0).Content().Text()
		info := attrText(n, profile.FieldInfo)
		if hasProv && prov.Style.Variant == variantCodeIndented && info == "" {
			lines := splitLF(body)
			for i, ln := range lines {
				if i > 0 {
					e.buf.WriteString(e.eol)
				}
				if ln == "" {
					writeMDBlankPrefix(&e.buf, curPrefix)
				} else {
					e.buf.WriteString(curPrefix)
					e.buf.WriteString("    ")
					e.buf.WriteString(ln)
				}
			}
			return
		}
		delim := prov.Style.Delim
		if delim != '`' && delim != '~' {
			delim = '`'
		}
		fLen := max(int(prov.Style.FenceLen), 3)
		if r := maxCharRun(body, delim); r >= fLen {
			fLen = r + 1
		}
		e.buf.WriteString(curPrefix)
		for range fLen {
			e.buf.WriteByte(delim)
		}
		e.buf.WriteString(info)
		e.buf.WriteString(e.eol)
		if body != "" {
			for _, ln := range splitLF(body) {
				if ln == "" {
					writeMDBlankPrefix(&e.buf, curPrefix)
				} else {
					e.buf.WriteString(curPrefix)
					e.buf.WriteString(ln)
				}
				e.buf.WriteString(e.eol)
			}
		}
		e.buf.WriteString(curPrefix)
		for range fLen {
			e.buf.WriteByte(delim)
		}

	case profile.Math:
		body := n.Slot(0).Content().Text()
		dialect := profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))
		info := ""
		if dialect == profile.DialectTypst {
			info = "typst"
			e.loss.add("math.typst", "exported Typst display math block as $$typst fence")
		}
		fLen := max(int(prov.Style.FenceLen), 2)
		if r := maxCharRun(body, '$'); r >= fLen {
			fLen = r + 1
		}
		e.buf.WriteString(curPrefix)
		for range fLen {
			e.buf.WriteByte('$')
		}
		e.buf.WriteString(info)
		e.buf.WriteString(e.eol)
		if body != "" {
			for _, ln := range splitLF(body) {
				if ln == "" {
					writeMDBlankPrefix(&e.buf, curPrefix)
				} else {
					e.buf.WriteString(curPrefix)
					e.buf.WriteString(ln)
				}
				e.buf.WriteString(e.eol)
			}
		}
		e.buf.WriteString(curPrefix)
		for range fLen {
			e.buf.WriteByte('$')
		}

	case profile.Figure:
		alt := e.emitInlineItems(docItemsOf(n.Slot(0).Content()), false)
		media := attrText(n, profile.FieldMedia)
		dest := media
		if e.picture != nil {
			dest = e.picture(media)
		}
		if e.loss != nil {
			if attrInt(n, profile.FieldSpan, 0) > 0 ||
				attrInt(n, profile.FieldWidth, 0) > 0 ||
				profile.Align(attrInt(n, profile.FieldAlign, int(profile.AlignCenter))) != profile.AlignCenter {
				e.loss.add("figure.layout", "dropped figure span/size/align layout attributes")
			}
		}
		e.buf.WriteString(curPrefix)
		e.buf.WriteString("![")
		e.buf.WriteString(alt)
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
		lit := n.Slot(0).Content().Text()
		flavor := attrText(n, profile.FieldFlavor)
		if e.export && flavor != "html" && flavor != "raw" && flavor != "refdef" && flavor != "frontmatter" && flavor != "footnote" {
			e.loss.add("ext.block", "downgraded unknown .in block /"+flavor+" to fenced code")
			e.buf.WriteString(curPrefix)
			e.buf.WriteString("```")
			e.buf.WriteString(flavor)
			e.buf.WriteString(e.eol)
			if lit != "" {
				writeMDPrefixedLines(&e.buf, lit, curPrefix, e.eol, false)
				e.buf.WriteString(e.eol)
			}
			e.buf.WriteString(curPrefix)
			e.buf.WriteString("```")
			return
		}
		writeMDPrefixedLines(&e.buf, lit, curPrefix, e.eol, false)

	case profile.Quote:
		childPrefix := curPrefix + "> "
		children := n.Slot(0).Children()
		for i, child := range children {
			if i > 0 {
				e.buf.WriteString(e.eol)
				writeMDBlankPrefix(&e.buf, childPrefix)
				e.buf.WriteString(e.eol)
			}
			e.emitBlock(child, childPrefix)
		}

	case profile.List:
		style := profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet)))
		start := attrInt(n, profile.FieldListStart, 1)
		delim := prov.Style.Delim
		if style == profile.Bullet {
			if delim != '-' && delim != '*' && delim != '+' {
				delim = '-'
			}
		} else {
			if delim != '.' && delim != ')' {
				delim = '.'
			}
		}
		loose := prov.Style.Variant == variantListLoose
		items := n.Slot(0).Children()
		for i, item := range items {
			cProv, hasCProv := e.provOf(item.ID())
			if i > 0 {
				if hasCProv && cProv.LeadTrivia != nil && cProv.LeadTrivia.Valid() && cProv.LeadTrivia.Len() > 0 && cProv.OrigPrefix == curPrefix {
					e.buf.Write(cProv.LeadTrivia.Bytes())
				} else if loose {
					e.buf.WriteString(e.eol)
					writeMDBlankPrefix(&e.buf, curPrefix)
					e.buf.WriteString(e.eol)
				} else {
					e.buf.WriteString(e.eol)
				}
			}
			// Untouched sibling item emits verbatim when list style/task matches!
			if e.canUseMDItemRaw(item, cProv, hasCProv, style, delim) {
				if cProv.OrigPrefix == curPrefix {
					e.buf.Write(cProv.Raw.Bytes())
				} else {
					rewriteMDRawPrefix(&e.buf, cProv.Raw.Bytes(), cProv.OrigPrefix, curPrefix)
				}
				continue
			}
			e.emitDirtyListItem(item, style, start+i, delim, curPrefix)
		}

	case profile.Comment:
		if !e.export {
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
	}
}

func (e *mdEmitter) canUseMDItemRaw(item *doc.Node, prov doc.Provenance, hasProv bool, style profile.ListStyle, delim byte) bool {
	if !hasProv || prov.Raw == nil || !prov.Raw.Valid() {
		return false
	}
	raw := prov.Raw.Bytes()
	line0 := raw
	if nl := findNewline(raw); nl < len(raw) {
		line0 = raw[:nl]
	}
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
	after := line0[st+mLen:]
	gotTask := profile.NoTask
	if len(after) >= 3 && after[0] == '[' && after[2] == ']' && (len(after) == 3 || after[3] == ' ' || after[3] == '\t') {
		switch after[1] {
		case ' ':
			gotTask = profile.TaskOpen
		case 'x', 'X':
			gotTask = profile.TaskDone
		}
	}
	wantTask := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask)))
	return gotTask == wantTask
}

func (e *mdEmitter) emitDirtyListItem(item *doc.Node, style profile.ListStyle, num int, delim byte, curPrefix string) {
	prov, _ := e.provOf(item.ID())
	var marker string
	if style == profile.Bullet {
		marker = string([]byte{delim, ' '})
	} else {
		marker = strconv.Itoa(num) + string([]byte{delim, ' '})
	}
	contIndent := spacesOf(len(marker))
	childPrefix := curPrefix + contIndent

	task := profile.Task(attrInt(item, profile.FieldTask, int(profile.NoTask)))
	taskPrefix := ""
	switch task {
	case profile.TaskOpen:
		taskPrefix = "[ ] "
	case profile.TaskDone:
		if prov.Style.Flags&mdFlagUpperTaskX != 0 {
			taskPrefix = "[X] "
		} else {
			taskPrefix = "[x] "
		}
	}

	e.buf.WriteString(curPrefix)
	e.buf.WriteString(marker)
	e.buf.WriteString(taskPrefix)

	headItems := docItemsOf(item.Slot(0).Content())
	bodyChildren := item.Slot(1).Children()
	if len(headItems) > 0 {
		headText := e.emitInlineItems(headItems, false)
		for li, ln := range splitLF(headText) {
			if li > 0 {
				e.buf.WriteString(e.eol)
				if ln == "" {
					writeMDBlankPrefix(&e.buf, childPrefix)
				} else {
					e.buf.WriteString(childPrefix)
					e.buf.WriteString(ln)
				}
			} else {
				e.buf.WriteString(ln)
			}
		}
		for _, child := range bodyChildren {
			e.buf.WriteString(e.eol)
			if child.Kind() != profile.List {
				writeMDBlankPrefix(&e.buf, curPrefix)
				e.buf.WriteString(e.eol)
			}
			e.emitBlock(child, childPrefix)
		}
		return
	}

	// Empty head: emit first body child right after marker (if any).
	for i, child := range bodyChildren {
		if i == 0 {
			sub := &mdEmitter{snap: e.snap, eol: e.eol, picture: e.picture, loss: e.loss, export: e.export}
			sub.emitBlock(child, "")
			for li, ln := range splitLinesAny(sub.buf.String()) {
				if li > 0 {
					e.buf.WriteString(e.eol)
					if ln == "" {
						writeMDBlankPrefix(&e.buf, childPrefix)
					} else {
						e.buf.WriteString(childPrefix)
						e.buf.WriteString(ln)
					}
				} else {
					e.buf.WriteString(ln)
				}
			}
		} else {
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
	if e.loss != nil {
		if !attrBool(n, profile.FieldHeader, true) {
			e.loss.add("table.header", "GFM tables require a header row")
		}
		for _, cs := range cols {
			if cs.width > 0 || cs.fit {
				e.loss.add("table.layout", "dropped table column width/fit attributes")
				break
			}
		}
	}
	numCols := len(cols)
	if numCols == 0 {
		return
	}
	rows := n.Slot(0).Children()
	for r, row := range rows {
		if r > 0 {
			e.buf.WriteString(e.eol)
		}
		cells := row.Slot(0).Children()
		e.buf.WriteString(curPrefix)
		e.buf.WriteByte('|')
		for c := range numCols {
			e.buf.WriteByte(' ')
			if c < len(cells) {
				cellText := e.emitInlineItems(docItemsOf(cells[c].Slot(0).Content()), true)
				e.buf.WriteString(cellText)
			}
			e.buf.WriteString(" |")
		}
		if r == 0 {
			e.buf.WriteString(e.eol)
			e.buf.WriteString(curPrefix)
			e.buf.WriteByte('|')
			for c := range numCols {
				switch cols[c].align {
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
	pos := 0
	n := len(raw)
	for pos <= n {
		nl := findNewline(raw[pos:])
		lineEnd := pos + nl
		termEnd := lineEnd
		if lineEnd < n {
			termEnd = lineEnd + 1
		}
		contentEnd := lineEnd
		if contentEnd > pos && raw[contentEnd-1] == '\r' {
			contentEnd--
		}
		line := stripOrigMDPrefix(raw[pos:contentEnd], origPrefix)
		if len(line) == 0 {
			writeMDBlankPrefix(b, curPrefix)
		} else {
			b.WriteString(curPrefix)
			b.Write(line)
		}
		if lineEnd < n {
			b.Write(raw[contentEnd:termEnd])
			pos = termEnd
			if pos == n {
				break
			}
		} else {
			break
		}
	}
}

// stripOrigMDPrefix removes one CommonMark quote marker (0..3 spaces + '>' +
// optional 1 space/tab) per '>' segment in origPrefix, or leading space budget
// for list indent segments. Lazy lines lacking '>' are preserved intact.
func stripOrigMDPrefix(line []byte, origPrefix string) []byte {
	if origPrefix == "" {
		return line
	}
	i, p := 0, 0
	for p < len(origPrefix) {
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
			want := 0
			for p < len(origPrefix) && origPrefix[p] == ' ' {
				want++
				p++
			}
			cols := 0
			for i < len(line) && cols < want {
				if line[i] == ' ' {
					cols++
					i++
				} else if line[i] == '\t' {
					cols += 4 - (cols % 4)
					i++
				} else {
					break
				}
			}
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
	for i, ln := range splitLF(text) {
		if i > 0 {
			b.WriteString(eol)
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
	}
}

// --- Dirty Markdown Inline Emission (§2.4) ------------------------------

type mdEmitItem struct {
	kind       uint8 // 0=text, 1=code, 2=link, 3=formula, 4=opaque, 5=ext
	text       string
	mask       uint8
	fieldDelim byte
	linkURL    string
	linkTitle  string
	linkStyle  profile.LinkRefStyle
	linkRef    string
	children   []mdEmitItem
	dialect    profile.MathDialect
	extKind    string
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
	if ms == nil {
		return '*'
	}
	if m, ok := ms.Get(profile.Emphasis); ok {
		if v, h := m.Attrs.Get(profile.FieldDelim); h && v.Int() == '_' {
			return '_'
		}
	}
	if m, ok := ms.Get(profile.Strong); ok {
		if v, h := m.Attrs.Get(profile.FieldDelim); h && v.Int() == '_' {
			return '_'
		}
	}
	return '*'
}

func (e *mdEmitter) buildMDEmitItems(items []doc.Item, allowLinks bool) []mdEmitItem {
	var out []mdEmitItem
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				d := profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))
				out = append(out, mdEmitItem{kind: 3, text: n.Slot(0).Content().Text(), dialect: d})
			case profile.OpaqueInline:
				raw := attrText(n, profile.FieldRaw)
				if raw == "" && n.NumSlots() > 0 {
					raw = n.Slot(0).Content().Text()
				}
				out = append(out, mdEmitItem{kind: 4, text: raw})
			case profile.ExtInline:
				ek := attrText(n, profile.FieldFlavor)
				e.loss.add("ext.inline", "unwrapped .in inline extension /"+ek)
				out = append(out, mdEmitItem{
					kind:     5,
					extKind:  ek,
					children: e.buildMDEmitItems(docItemsOf(n.Slot(0).Content()), false),
				})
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
				out = append(out, mdEmitItem{
					kind:      2,
					linkURL:   url,
					linkTitle: title,
					linkStyle: st,
					linkRef:   refLbl,
					children:  e.buildMDEmitItems(items[i:j], false),
				})
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			out = append(out, mdEmitItem{kind: 1, text: it.Text})
			i++
			continue
		}
		mask := proseMaskOf(it.Marks)
		fd := fieldDelimOf(it.Marks)
		// Hoist leading/trailing ASCII spaces out of marked runs (§2.4 #1).
		if mask != 0 {
			lo := 0
			for lo < len(it.Text) && (it.Text[lo] == ' ' || it.Text[lo] == '\t') {
				lo++
			}
			hi := len(it.Text)
			for hi > lo && (it.Text[hi-1] == ' ' || it.Text[hi-1] == '\t') {
				hi--
			}
			if lo > 0 {
				out = append(out, mdEmitItem{kind: 0, text: it.Text[:lo]})
			}
			if hi > lo {
				out = append(out, mdEmitItem{kind: 0, text: it.Text[lo:hi], mask: mask, fieldDelim: fd})
			}
			if hi < len(it.Text) {
				out = append(out, mdEmitItem{kind: 0, text: it.Text[hi:]})
			}
		} else {
			out = append(out, mdEmitItem{kind: 0, text: it.Text})
		}
		i++
	}
	return out
}

func (e *mdEmitter) emitInlineItems(items []doc.Item, inTable bool) string {
	return e.emitMDEmitList(e.buildMDEmitItems(items, true), inTable)
}

func (e *mdEmitter) emitMDEmitList(list []mdEmitItem, inTable bool) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	for i, it := range list {
		switch it.kind {
		case 1: // CodeMark
			emitMDCodeSpan(&b, it.text, inTable)
		case 3: // Formula
			if it.dialect == profile.DialectTypst {
				e.loss.add("math.typst", "exported inline Typst formula as $...$")
			}
			b.WriteByte('$')
			if inTable {
				b.WriteString(strings.ReplaceAll(it.text, "|", `\|`))
			} else {
				b.WriteString(it.text)
			}
			b.WriteByte('$')
		case 4: // OpaqueInline
			b.WriteString(it.text)
		case 5: // ExtInline fallback unwrap
			b.WriteString(e.emitMDEmitList(it.children, inTable))
		case 2: // Link
			label := e.emitMDEmitList(it.children, inTable)
			switch it.linkStyle {
			case profile.LinkAutolink:
				// Auto-upgrade to inline link when edited text != URL.
				if label == it.linkURL {
					b.WriteByte('<')
					b.WriteString(it.linkURL)
					b.WriteByte('>')
				} else {
					b.WriteByte('[')
					b.WriteString(label)
					b.WriteString("](")
					writeMDLinkDest(&b, it.linkURL, it.linkTitle)
					b.WriteByte(')')
				}
			case profile.LinkRefShortcut:
				if normalizeRefLabel([]byte(label)) == normalizeRefLabel([]byte(it.linkRef)) {
					b.WriteByte('[')
					b.WriteString(label)
					b.WriteByte(']')
				} else {
					b.WriteByte('[')
					b.WriteString(label)
					b.WriteString("][")
					b.WriteString(it.linkRef)
					b.WriteByte(']')
				}
			case profile.LinkRefCollapsed:
				if normalizeRefLabel([]byte(label)) == normalizeRefLabel([]byte(it.linkRef)) {
					b.WriteByte('[')
					b.WriteString(label)
					b.WriteString("][]")
				} else {
					b.WriteByte('[')
					b.WriteString(label)
					b.WriteString("][")
					b.WriteString(it.linkRef)
					b.WriteByte(']')
				}
			case profile.LinkRefFull:
				b.WriteByte('[')
				b.WriteString(label)
				b.WriteString("][")
				b.WriteString(it.linkRef)
				b.WriteByte(']')
			default:
				b.WriteByte('[')
				b.WriteString(label)
				b.WriteString("](")
				writeMDLinkDest(&b, it.linkURL, it.linkTitle)
				b.WriteByte(')')
			}
		case 0: // Text
			txt := it.text
			if inTable && strings.ContainsRune(txt, '\n') {
				parts := strings.Split(txt, "\n")
				for pi, part := range parts {
					if pi > 0 {
						b.WriteString("<br>")
					}
					if part == "" {
						continue
					}
					if it.mask == 0 {
						emitMDPlainText(&b, part, true)
					} else {
						prevR := lastEmittedRune(b.String())
						nextR := rune('<')
						if pi == len(parts)-1 {
							nextR = nextMDEmitRune(list, i+1)
						}
						emitMDMarkedText(&b, part, it.mask, it.fieldDelim, prevR, nextR, true)
					}
				}
				continue
			}
			if it.mask == 0 {
				emitMDPlainText(&b, txt, inTable)
				continue
			}
			prevR := lastEmittedRune(b.String())
			nextR := nextMDEmitRune(list, i+1)
			emitMDMarkedText(&b, txt, it.mask, it.fieldDelim, prevR, nextR, inTable)
		}
	}
	return b.String()
}

func emitMDCodeSpan(b *strings.Builder, code string, inTable bool) {
	if inTable {
		code = strings.ReplaceAll(code, "|", `\|`)
	}
	n := maxCharRun(code, '`') + 1
	for range n {
		b.WriteByte('`')
	}
	needPad := len(code) > 0 && (code[0] == '`' || code[len(code)-1] == '`' || (len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && hasNonSpace(code)))
	if needPad {
		b.WriteByte(' ')
	}
	b.WriteString(code)
	if needPad {
		b.WriteByte(' ')
	}
	for range n {
		b.WriteByte('`')
	}
}

func emitMDMarkedText(b *strings.Builder, text string, mask uint8, fieldDelim byte, prevRune, nextRune rune, inTable bool) {
	if text == "" {
		return
	}
	firstInner, _ := utf8.DecodeRuneInString(text)
	lastInner, _ := utf8.DecodeLastRuneInString(text)

	// Intraword '_' switches to '*' (§2.4 #2).
	delim := fieldDelim
	if delim != '_' && delim != '*' {
		delim = '*'
	}
	if delim == '_' && (isWordRune(prevRune) || isWordRune(nextRune)) {
		delim = '*'
	}

	// Deterministic CJK punctuation-flanking fallback (§2.4 #4).
	canFlankStar := canMDFlankOpen(prevRune, firstInner, delim) && canMDFlankClose(lastInner, nextRune, delim)
	canFlankStrike := canMDFlankOpen(prevRune, firstInner, '~') && canMDFlankClose(lastInner, nextRune, '~')

	var inner strings.Builder
	emitMDPlainText(&inner, text, inTable)
	escaped := inner.String()

	if mask&inMaskStrike != 0 {
		if !canFlankStrike {
			b.WriteString("<del>")
		} else {
			b.WriteString("~~")
		}
	}

	useHTML := (mask&(inMaskEm|inMaskStrong) != 0) && !canFlankStar
	if useHTML {
		if mask&inMaskStrong != 0 {
			b.WriteString("<strong>")
		}
		if mask&inMaskEm != 0 {
			b.WriteString("<em>")
		}
		b.WriteString(escaped)
		if mask&inMaskEm != 0 {
			b.WriteString("</em>")
		}
		if mask&inMaskStrong != 0 {
			b.WriteString("</strong>")
		}
	} else if mask&(inMaskEm|inMaskStrong) != 0 {
		var openD strings.Builder
		if mask&inMaskStrong != 0 {
			openD.WriteByte(delim)
			openD.WriteByte(delim)
		}
		if mask&inMaskEm != 0 {
			openD.WriteByte(delim)
		}
		d := openD.String()
		b.WriteString(d)
		b.WriteString(escaped)
		b.WriteString(d)
	} else {
		b.WriteString(escaped)
	}

	if mask&inMaskStrike != 0 {
		if !canFlankStrike {
			b.WriteString("</del>")
		} else {
			b.WriteString("~~")
		}
	}
}

func canMDFlankOpen(before, after rune, delim byte) bool {
	bSpace := isMDSpaceRune(before)
	aSpace := isMDSpaceRune(after)
	bPunct := isMDPunctRune(before)
	aPunct := isMDPunctRune(after)
	left := !aSpace && (!aPunct || bSpace || bPunct)
	if delim == '_' {
		right := !bSpace && (!bPunct || aSpace || aPunct)
		return left && (!right || bPunct)
	}
	return left
}

func canMDFlankClose(before, after rune, delim byte) bool {
	bSpace := isMDSpaceRune(before)
	aSpace := isMDSpaceRune(after)
	bPunct := isMDPunctRune(before)
	aPunct := isMDPunctRune(after)
	right := !bSpace && (!bPunct || aSpace || aPunct)
	if delim == '_' {
		left := !aSpace && (!aPunct || bSpace || bPunct)
		return right && (!left || aPunct)
	}
	return right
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
	it := list[idx]
	switch it.kind {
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
	bs := []byte(s)
	n := len(bs)
	for i := 0; i < n; i++ {
		c := bs[i]
		switch c {
		case '\\':
			if i+1 < n && (mdCharTable[bs[i+1]]&mdChPunct != 0 || bs[i+1] == '\n') {
				b.WriteString(`\\`)
			} else {
				b.WriteByte('\\')
			}
		case '`':
			b.WriteString("\\`")
		case '|':
			if inTable {
				b.WriteString(`\|`)
			} else {
				b.WriteByte('|')
			}
		case '*':
			run := countRunBytes(bs, i, '*')
			co, cc := computeMDFlanking(bs, i, run, '*')
			if co || cc {
				for range run {
					b.WriteString(`\*`)
				}
			} else {
				b.Write(bs[i : i+run])
			}
			i += run - 1
		case '_':
			run := countRunBytes(bs, i, '_')
			co, cc := computeMDFlanking(bs, i, run, '_')
			if co || cc {
				for range run {
					b.WriteString(`\_`)
				}
			} else {
				b.Write(bs[i : i+run])
			}
			i += run - 1
		case '~':
			run := countRunBytes(bs, i, '~')
			if run <= 2 {
				co, cc := computeMDFlanking(bs, i, run, '~')
				if co || cc {
					for range run {
						b.WriteString(`\~`)
					}
					i += run - 1
					continue
				}
			}
			b.Write(bs[i : i+run])
			i += run - 1
		case '[':
			if i+1 < n && bs[i+1] == '^' {
				b.WriteString(`\[`)
			} else if cl := bytes.IndexByte(bs[i+1:], ']'); cl >= 0 && i+2+cl < n && (bs[i+2+cl] == '(' || bs[i+2+cl] == '[') {
				b.WriteString(`\[`)
			} else {
				b.WriteByte('[')
			}
		case '<':
			if _, _, _, ok := matchMDAutolink(bs, i); ok {
				b.WriteString(`\<`)
			} else if _, _, ok := matchInlineHTMLTag(bs, i); ok {
				b.WriteString(`\<`)
			} else {
				b.WriteByte('<')
			}
		case '$':
			if _, _, ok := findClosingDollarBytes(bs, i); ok {
				b.WriteString(`\$`)
			} else {
				b.WriteByte('$')
			}
		default:
			b.WriteByte(c)
		}
	}
}

func escapeMDBOLIfNeeded(line string) string {
	b := []byte(line)
	_, st := countMDIndentCols(b)
	if st >= len(b) {
		return line
	}
	rest := b[st:]
	need := false
	switch rest[0] {
	case '#':
		_, _, _, _, need = matchATXHeading(rest)
	case '>':
		need = true
	case '`', '~':
		_, _, _, need = matchMDFencedCodeOpen(rest)
	case '$':
		_, _, need = matchMDMathBlockOpen(rest)
	case '-', '*', '_':
		if _, ok := matchThematicBreak(rest); ok {
			need = true
		} else if rest[0] != '_' {
			_, _, _, _, need = matchMDListMarker(rest)
		}
	case '+':
		_, _, _, _, need = matchMDListMarker(rest)
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if _, _, _, mLen, ok := matchMDListMarker(rest); ok && mLen >= 2 {
			dIdx := st + mLen - 2
			return line[:dIdx] + `\` + line[dIdx:]
		}
	case '[':
		for j := 1; j < len(rest); j++ {
			if rest[j] == '\\' && j+1 < len(rest) {
				j++
				continue
			}
			if rest[j] == '[' {
				break
			}
			if rest[j] == ']' {
				if j > 1 && j+1 < len(rest) && rest[j+1] == ':' {
					need = true
				}
				break
			}
		}
	case '<':
		if matchHTMLBlockStart(rest, true) > 0 {
			need = true
		}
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

func maxCharRun(s string, ch byte) int {
	best, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == ch {
			cur++
			if cur > best {
				best = cur
			}
		} else {
			cur = 0
		}
	}
	return best
}

func splitLF(s string) []string {
	if s == "" {
		return []string{""}
	}
	return strings.Split(s, "\n")
}

func splitLinesAny(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(s, "\n")
}
