package syntax

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// MaxMarkdownPasteBytes bounds clipboard Markdown input decoded into a slice.
const MaxMarkdownPasteBytes = 4 << 20

// --- Complete 1-Way md -> in Upgrade (beta-syntax-and-md-spec.md §3.1) --

type inAttrCache struct {
	para, divider, quote, codeEmpty    doc.Attrs
	mathTeX, mathTypst                 doc.Attrs
	formulaTeX, formulaTypst           doc.Attrs
	listBullet, listOrdered1           doc.Attrs
	tableHeader, tableNoHeader         doc.Attrs
	opaqueRef, rawFM, rawRefdef        doc.Attrs
	rawHTML, extRawHTML, extRawMD      doc.Attrs
	extFn                              doc.Attrs
	heading                            [7]doc.Attrs // levels 1..6
	item                               [3]doc.Attrs // NoTask, TaskOpen, TaskDone
}

func makeInAttrCache(schema *doc.Schema) inAttrCache {
	canon := func(k doc.Kind, fs ...doc.Field) doc.Attrs {
		if len(fs) == 0 {
			return schema.Canonical(k, doc.Attrs{})
		}
		return schema.Canonical(k, doc.MakeAttrs(fs...))
	}
	fInt := func(n uint16, v int) doc.Field { return doc.Field{Num: n, Value: doc.Int(int64(v))} }
	fTxt := func(n uint16, v string) doc.Field { return doc.Field{Num: n, Value: doc.Text(v)} }
	c := inAttrCache{
		para:          canon(profile.Paragraph),
		divider:       canon(profile.Divider),
		quote:         canon(profile.Quote),
		codeEmpty:     canon(profile.Code),
		mathTeX:       canon(profile.Math, fInt(profile.FieldDialect, int(profile.DialectTeX))),
		mathTypst:     canon(profile.Math, fInt(profile.FieldDialect, int(profile.DialectTypst))),
		formulaTeX:    canon(profile.Formula, fInt(profile.FieldDialect, int(profile.DialectTeX))),
		formulaTypst:  canon(profile.Formula, fInt(profile.FieldDialect, int(profile.DialectTypst))),
		listBullet:    canon(profile.List, fInt(profile.FieldListStyle, int(profile.Bullet)), fInt(profile.FieldListStart, 1)),
		listOrdered1:  canon(profile.List, fInt(profile.FieldListStyle, int(profile.Ordered)), fInt(profile.FieldListStart, 1)),
		tableHeader:   canon(profile.Table, doc.Field{Num: profile.FieldHeader, Value: doc.Bool(true)}),
		tableNoHeader: canon(profile.Table, doc.Field{Num: profile.FieldHeader, Value: doc.Bool(false)}),
		opaqueRef:     canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "ref")),
		rawFM:         canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "frontmatter")),
		rawRefdef:     canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "refdef")),
		rawHTML:       canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "html")),
		extRawHTML:    canon(profile.ExtInline, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldArgs, "html")),
		extRawMD:      canon(profile.ExtInline, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldArgs, "md")),
		extFn:         canon(profile.ExtInline, fTxt(profile.FieldFlavor, "fn")),
	}
	for lv := 1; lv <= 6; lv++ {
		c.heading[lv] = canon(profile.Heading, fInt(profile.FieldLevel, lv))
	}
	for t := profile.NoTask; t <= profile.TaskDone; t++ {
		c.item[t] = canon(profile.Item, fInt(profile.FieldTask, int(t)))
	}
	return c
}

var inConvertAttrs = makeInAttrCache(defaultIncCodec.Schema())

// MDToIn converts CommonMark/GFM bytes into canonical .in v1 bytes.
func MDToIn(mdBytes []byte) ([]byte, error) {
	topNodes, _ := defaultMDCodec.parseSliceNodes(mdBytes, false)
	inSnap, err := mdNodesToInSnapshot(topNodes, max(len(mdBytes)/32, 16))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if len(mdBytes) > 0 {
		buf.Grow(len(mdBytes) + len(mdBytes)/4)
	}
	if err := defaultIncCodec.Emit(&buf, inSnap); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// MDToInSnapshot upgrades a parsed Markdown *doc.Snapshot into a validated CapsIn *doc.Snapshot.
func MDToInSnapshot(mdSnap *doc.Snapshot) (*doc.Snapshot, error) {
	if mdSnap == nil || mdSnap.Root() == nil {
		return mdNodesToInSnapshot(nil, 1)
	}
	return mdNodesToInSnapshot(mdSnap.Root().Slot(0).Children(), mdSnap.Len())
}

func collectUsedRefs(nodes []*doc.Node, used map[string]bool) {
	for _, rootChild := range nodes {
		rootChild.Walk(func(n *doc.Node) bool {
			for _, sl := range n.Slots() {
				if sl.IsInline() {
					sl.Content().Each(func(_ int, it doc.Item) bool {
						if it.Node == nil && it.Marks != nil {
							if _, _, style, refLbl, ok := linkInfoOf(it.Marks); ok && style != profile.LinkInline && style != profile.LinkAutolink {
								used[normalizeRefLabel([]byte(refLbl))] = true
							}
						}
						return true
					})
				}
			}
			return true
		})
	}
}

func mdNodesToInSnapshot(topNodes []*doc.Node, nodeHint int) (*doc.Snapshot, error) {
	inSchema := defaultIncCodec.Schema()
	marks := doc.NewInterner()
	b := doc.NewBuilder(nodeHint)
	conv := mdToInConverter{
		inSchema: inSchema,
		marks:    marks,
		empty:    marks.Empty(),
		b:        b,
	}
	rootID := conv.allocID()
	if len(topNodes) == 0 {
		root := b.Node(rootID, profile.Page, doc.Attrs{}, doc.Slot{})
		return b.BuildSnapshot(inSchema, marks, root, uint64(conv.nextID)+1, nil, nil)
	}

	hasRefDef := false
	for _, ch := range topNodes {
		if ch.Kind() == profile.OpaqueBlock && attrText(ch, profile.FieldFlavor) == "refdef" {
			hasRefDef = true
			break
		}
	}
	var usedRefs map[string]bool
	if hasRefDef {
		usedRefs = make(map[string]bool)
		collectUsedRefs(topNodes, usedRefs)
	}

	outBlocks := make([]*doc.Node, 0, len(topNodes))
	var unrefValid []KV
	var unrefRaw []string

	for idx, child := range topNodes {
		if child.Kind() == profile.OpaqueBlock {
			flavor, lit := attrText(child, profile.FieldFlavor), child.Slot(0).Content().Text()
			switch flavor {
			case "frontmatter":
				if idx == 0 {
					if recs, ok := parseFlatFrontmatterEntries(lit); ok {
						outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.Meta,
							b.Attrs(inSchema, profile.Meta, doc.Field{Num: profile.FieldMetaEntries, Value: doc.List(recs...)})))
						continue
					}
				}
				outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inConvertAttrs.rawFM, b.TextSlot(lit, conv.empty)))
				continue
			case "refdef":
				label, dest, title, ok := parseRefDefLine([]byte(lit))
				if ok && usedRefs[normalizeRefLabel([]byte(label))] {
					continue
				}
				if ok && isValidInHeaderKey(label) && title == "" {
					unrefValid = append(unrefValid, KV{Key: label, Value: dest})
				} else {
					unrefRaw = append(unrefRaw, lit)
				}
				continue
			}
		}
		if converted := conv.convertBlock(child); converted != nil {
			outBlocks = append(outBlocks, converted)
		}
	}

	if len(unrefValid) > 0 {
		var sb strings.Builder
		for i, kv := range unrefValid {
			if i > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteByte('/')
			sb.WriteString(kv.Key)
			sb.WriteString(" = ")
			sb.WriteString(kv.Value)
		}
		outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inConvertAttrs.opaqueRef, b.TextSlot(sb.String(), conv.empty)))
	}
	if len(unrefRaw) > 0 {
		outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inConvertAttrs.rawRefdef, b.TextSlot(strings.Join(unrefRaw, "\n"), conv.empty)))
	}

	b.AssignOrds(outBlocks)
	root := b.Node(rootID, profile.Page, doc.Attrs{}, b.BlockSlot(outBlocks))
	return b.BuildSnapshot(inSchema, marks, root, uint64(conv.nextID)+1, nil, nil)
}

type mdToInConverter struct {
	inSchema  *doc.Schema
	marks     *doc.Interner
	empty     *doc.MarkSet
	b         *doc.Builder
	nextID    doc.ID
	markMap   map[*doc.MarkSet]*doc.MarkSet
	codeAttrs map[string]doc.Attrs
	inlineBuf []doc.Item
}

func (c *mdToInConverter) allocID() doc.ID {
	c.nextID++
	return c.nextID
}

func (c *mdToInConverter) rawBlock(info, body string) *doc.Node {
	var attrs doc.Attrs
	switch info {
	case "html":
		attrs = inConvertAttrs.rawHTML
	case "frontmatter":
		attrs = inConvertAttrs.rawFM
	case "refdef":
		attrs = inConvertAttrs.rawRefdef
	default:
		attrs = c.b.Attrs(c.inSchema, profile.OpaqueBlock,
			doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")},
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})
	}
	return c.b.Node(c.allocID(), profile.OpaqueBlock, attrs, c.b.TextSlot(body, c.empty))
}

func (c *mdToInConverter) convertChildrenSlot(nodes []*doc.Node) doc.Slot {
	if len(nodes) == 0 {
		return doc.Slot{}
	}
	var buf [16]*doc.Node
	out := buf[:0]
	if len(nodes) > len(buf) {
		out = make([]*doc.Node, 0, len(nodes))
	}
	for _, ch := range nodes {
		if k := c.convertBlock(ch); k != nil {
			out = append(out, k)
		}
	}
	c.b.AssignOrds(out)
	return c.b.BlockSlot(out)
}

func (c *mdToInConverter) convertBlock(n *doc.Node) *doc.Node {
	switch n.Kind() {
	case profile.Paragraph:
		return c.b.Node(c.allocID(), profile.Paragraph, inConvertAttrs.para, c.convertInlineSlot(n.Slot(0).Content(), false, false))
	case profile.Heading:
		lv := attrInt(n, profile.FieldLevel, 1)
		var attrs doc.Attrs
		if lv >= 1 && lv <= 6 {
			attrs = inConvertAttrs.heading[lv]
		} else {
			attrs = c.b.Attrs(c.inSchema, profile.Heading, doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(lv))})
		}
		return c.b.Node(c.allocID(), profile.Heading, attrs, c.convertInlineSlot(n.Slot(0).Content(), false, true))
	case profile.Divider:
		return c.b.Node(c.allocID(), profile.Divider, inConvertAttrs.divider)
	case profile.Code:
		info := attrText(n, profile.FieldInfo)
		var attrs doc.Attrs
		if info == "" {
			attrs = inConvertAttrs.codeEmpty
		} else if cached, ok := c.codeAttrs[info]; ok {
			attrs = cached
		} else {
			attrs = c.b.Attrs(c.inSchema, profile.Code, doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})
			if c.codeAttrs == nil {
				c.codeAttrs = make(map[string]doc.Attrs, 8)
			}
			c.codeAttrs[info] = attrs
		}
		return c.b.Node(c.allocID(), profile.Code, attrs, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))
	case profile.Math:
		d := attrInt(n, profile.FieldDialect, int(profile.DialectTeX))
		var attrs doc.Attrs
		switch d {
		case int(profile.DialectTeX):
			attrs = inConvertAttrs.mathTeX
		case int(profile.DialectTypst):
			attrs = inConvertAttrs.mathTypst
		default:
			attrs = c.b.Attrs(c.inSchema, profile.Math, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})
		}
		return c.b.Node(c.allocID(), profile.Math, attrs, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))
	case profile.Figure:
		return c.b.Node(c.allocID(), profile.Figure,
			c.b.Attrs(c.inSchema, profile.Figure, doc.Field{Num: profile.FieldMedia, Value: doc.Text(attrText(n, profile.FieldMedia))}),
			c.convertInlineSlot(n.Slot(0).Content(), false, true))
	case profile.Quote:
		return c.b.Node(c.allocID(), profile.Quote, inConvertAttrs.quote, c.convertChildrenSlot(n.Slot(0).Children()))
	case profile.List:
		children := n.Slot(0).Children()
		var itemBuf [16]*doc.Node
		items := itemBuf[:0]
		if len(children) > len(itemBuf) {
			items = make([]*doc.Node, 0, len(children))
		}
		for _, it := range children {
			task := attrInt(it, profile.FieldTask, int(profile.NoTask))
			var itemAttrs doc.Attrs
			if task >= int(profile.NoTask) && task <= int(profile.TaskDone) {
				itemAttrs = inConvertAttrs.item[task]
			} else {
				itemAttrs = c.b.Attrs(c.inSchema, profile.Item, doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))})
			}
			items = append(items, c.b.Node(c.allocID(), profile.Item, itemAttrs,
				c.convertInlineSlot(it.Slot(0).Content(), false, false),
				c.convertChildrenSlot(it.Slot(1).Children())))
		}
		c.b.AssignOrds(items)
		style := attrInt(n, profile.FieldListStyle, int(profile.Bullet))
		start := attrInt(n, profile.FieldListStart, 1)
		var listAttrs doc.Attrs
		switch {
		case style == int(profile.Bullet) && start == 1:
			listAttrs = inConvertAttrs.listBullet
		case style == int(profile.Ordered) && start == 1:
			listAttrs = inConvertAttrs.listOrdered1
		default:
			listAttrs = c.b.Attrs(c.inSchema, profile.List,
				doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
				doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))})
		}
		return c.b.Node(c.allocID(), profile.List, listAttrs, c.b.BlockSlot(items))
	case profile.Table:
		srcRows := n.Slot(0).Children()
		var rowBuf [16]*doc.Node
		rows := rowBuf[:0]
		if len(srcRows) > len(rowBuf) {
			rows = make([]*doc.Node, 0, len(srcRows))
		}
		for _, r := range srcRows {
			srcCells := r.Slot(0).Children()
			var cellBuf [16]*doc.Node
			cells := cellBuf[:0]
			if len(srcCells) > len(cellBuf) {
				cells = make([]*doc.Node, 0, len(srcCells))
			}
			for _, cell := range srcCells {
				cells = append(cells, c.b.Node(c.allocID(), profile.Cell, doc.Attrs{},
					c.convertInlineSlot(cell.Slot(0).Content(), true, false)))
			}
			c.b.AssignOrds(cells)
			rows = append(rows, c.b.Node(c.allocID(), profile.Row, doc.Attrs{}, c.b.BlockSlot(cells)))
		}
		c.b.AssignOrds(rows)
		var tableAttrs doc.Attrs
		if fs := n.Attrs().Fields(); len(fs) == 1 && fs[0].Num == profile.FieldColumns && fs[0].Value.Kind() == doc.ValueList && len(fs[0].Value.Records()) > 0 {
			tableAttrs = n.Attrs()
		} else {
			hdr := attrBool(n, profile.FieldHeader, true)
			colsVal, hasCols := n.Attrs().Get(profile.FieldColumns)
			switch {
			case hasCols && hdr:
				tableAttrs = c.b.Attrs(c.inSchema, profile.Table, doc.Field{Num: profile.FieldColumns, Value: colsVal})
			case hasCols:
				tableAttrs = c.b.Attrs(c.inSchema, profile.Table,
					doc.Field{Num: profile.FieldColumns, Value: colsVal},
					doc.Field{Num: profile.FieldHeader, Value: doc.Bool(false)})
			case hdr:
				tableAttrs = inConvertAttrs.tableHeader
			default:
				tableAttrs = inConvertAttrs.tableNoHeader
			}
		}
		return c.b.Node(c.allocID(), profile.Table, tableAttrs, c.b.BlockSlot(rows))
	case profile.OpaqueBlock:
		flavor, body := attrText(n, profile.FieldFlavor), n.Slot(0).Content().Text()
		if flavor == "footnote" {
			return c.b.Node(c.allocID(), profile.OpaqueBlock,
				c.b.Attrs(c.inSchema, profile.OpaqueBlock,
					doc.Field{Num: profile.FieldFlavor, Value: doc.Text("footnote")},
					doc.Field{Num: profile.FieldInfo, Value: doc.Text(attrText(n, profile.FieldInfo))}),
				c.b.TextSlot(body, c.empty))
		}
		return c.rawBlock(flavor, body)
	}
	return nil
}

func (c *mdToInConverter) convertMarks(src *doc.MarkSet) *doc.MarkSet {
	if src == nil || src.Empty() {
		return c.empty
	}
	if dst, ok := c.markMap[src]; ok {
		return dst
	}
	var msBuf [8]doc.Mark
	ms := msBuf[:0]
	for _, m := range src.Marks() {
		switch m.Kind {
		case profile.Emphasis, profile.Strong, profile.CodeMark, profile.Strike:
			ms = append(ms, doc.Mark{Kind: m.Kind})
		case profile.Link:
			var linkAttrs doc.Attrs
			if v, ok := m.Attrs.Get(profile.FieldURL); ok && v.Text() != "" {
				linkAttrs = c.b.MakeAttrs(doc.Field{Num: profile.FieldURL, Value: v})
			}
			ms = append(ms, doc.Mark{Kind: profile.Link, Attrs: linkAttrs})
		}
	}
	dst := c.marks.Intern(ms)
	if c.markMap == nil {
		c.markMap = make(map[*doc.MarkSet]*doc.MarkSet, 16)
	}
	c.markMap[src] = dst
	return dst
}

func (c *mdToInConverter) convertInlineSlot(in *doc.Inline, inTable, singleLine bool) doc.Slot {
	if in == nil || in.Len() == 0 {
		return c.b.TextSlot("", c.empty)
	}
	c.inlineBuf = c.inlineBuf[:0]
	in.Each(func(_ int, it doc.Item) bool {
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				d := attrInt(n, profile.FieldDialect, int(profile.DialectTeX))
				var attrs doc.Attrs
				switch d {
				case int(profile.DialectTeX):
					attrs = inConvertAttrs.formulaTeX
				case int(profile.DialectTypst):
					attrs = inConvertAttrs.formulaTypst
				default:
					attrs = c.b.Attrs(c.inSchema, profile.Formula, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})
				}
				c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
					c.b.Node(c.allocID(), profile.Formula, attrs, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))))
			case profile.OpaqueInline:
				switch attrText(n, profile.FieldFlavor) {
				case "html":
					raw := attrText(n, profile.FieldRaw)
					if raw == "" && n.NumSlots() > 0 {
						raw = n.Slot(0).Content().Text()
					}
					if inTable && !singleLine && isHTMLBreakTag(raw) {
						c.inlineBuf = append(c.inlineBuf, doc.TextItem("\n", c.empty))
					} else {
						c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
							c.b.Node(c.allocID(), profile.ExtInline, inConvertAttrs.extRawHTML, c.b.TextSlot(raw, c.empty))))
					}
				case "footnote":
					c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
						c.b.Node(c.allocID(), profile.ExtInline, inConvertAttrs.extFn, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))))
				case "image":
					raw := attrText(n, profile.FieldRaw)
					if raw == "" && n.NumSlots() > 0 {
						raw = n.Slot(0).Content().Text()
					}
					c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
						c.b.Node(c.allocID(), profile.ExtInline, inConvertAttrs.extRawMD, c.b.TextSlot(raw, c.empty))))
				}
			}
			return true
		}
		if len(it.Text) == 0 {
			return true
		}
		txt := it.Text
		if singleLine && strings.IndexByte(txt, '\n') >= 0 {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		c.inlineBuf = append(c.inlineBuf, doc.TextItem(txt, c.convertMarks(it.Marks)))
		return true
	})
	if len(c.inlineBuf) == 0 {
		return c.b.TextSlot("", c.empty)
	}
	if len(c.inlineBuf) == 1 && c.inlineBuf[0].Node == nil {
		return c.b.TextSlot(c.inlineBuf[0].Text, c.inlineBuf[0].Marks)
	}
	return c.b.InlineSlot(c.inlineBuf)
}

func isHTMLBreakTag(s string) bool {
	lo := strings.ToLower(strings.TrimSpace(s))
	return lo == "<br>" || lo == "<br/>" || lo == "<br />"
}

func stripWrappingQuotes(s string) string {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func parseFlatFrontmatterEntries(raw string) ([]doc.Attrs, bool) {
	lines := splitLinesAny(raw)
	if len(lines) < 3 {
		return nil, false
	}
	sepChar := byte(':')
	if strings.HasPrefix(lines[0], "+++") {
		sepChar = '='
	}
	var recs []doc.Attrs
	for _, ln := range lines[1 : len(lines)-1] {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if ln[0] == ' ' || ln[0] == '\t' || ln[0] == '-' {
			return nil, false
		}
		sep := strings.IndexByte(ln, sepChar)
		if sep <= 0 {
			return nil, false
		}
		key := strings.ToLower(strings.TrimSpace(ln[:sep]))
		if !isValidInHeaderKey(key) {
			return nil, false
		}
		val := stripWrappingQuotes(strings.TrimSpace(ln[sep+1:]))
		if key == "tags" && len(val) >= 2 && val[0] == '[' && val[len(val)-1] == ']' {
			parts := strings.Split(val[1:len(val)-1], ",")
			cleaned := make([]string, 0, len(parts))
			for _, p := range parts {
				if t := stripWrappingQuotes(strings.TrimSpace(p)); t != "" {
					cleaned = append(cleaned, t)
				}
			}
			val = strings.Join(cleaned, ", ")
		}
		recs = append(recs, doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text(key)},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(val)},
		))
	}
	return recs, len(recs) > 0
}

func isValidInHeaderKey(s string) bool {
	if len(s) < 1 || len(s) > 64 || !isLowerAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isKeyChar(s[i]) {
			return false
		}
	}
	return true
}

// --- Clipboard / Paste Markdown Slice & Local Picture Helpers -----------

type MarkdownSliceOptions struct {
	Picture func(source string) (profile.Picture, bool)
}

type LocalPicture struct {
	Source string
	Path   string
	Alt    string
}

var defaultPasteMDCodec = NewMDCodecWithSchema(profile.Schema(), vocab.CapsAll)

// ParseMarkdownSlice parses clipboard Markdown text into a normalized vocab.Slice.
func ParseMarkdownSlice(raw string, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	if raw == "" || len(raw) > MaxMarkdownPasteBytes {
		return vocab.Slice{}, false
	}
	clean := strings.TrimPrefix(raw, "\xEF\xBB\xBF")
	if clean == "" {
		return vocab.Slice{}, false
	}
	if strings.IndexByte(clean, '\r') < 0 {
		return parseMarkdownSliceClean([]byte(clean), opt)
	}
	return parseMarkdownSliceClean(normalizeCR(clean), opt)
}

// ParseMarkdownSliceBytes parses clipboard Markdown bytes into a normalized vocab.Slice.
func ParseMarkdownSliceBytes(raw []byte, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	if len(raw) == 0 || len(raw) > MaxMarkdownPasteBytes {
		return vocab.Slice{}, false
	}
	clean := raw
	if len(clean) >= 3 && clean[0] == 0xEF && clean[1] == 0xBB && clean[2] == 0xBF {
		clean = clean[3:]
	}
	if len(clean) == 0 {
		return vocab.Slice{}, false
	}
	if bytes.IndexByte(clean, '\r') >= 0 {
		clean = normalizeCR(clean)
	}
	return parseMarkdownSliceClean(clean, opt)
}

func normalizeCR[S byteSeq](src S) []byte {
	out := make([]byte, 0, len(src))
	start := 0
	for i := 0; i < len(src); i++ {
		if src[i] != '\r' {
			continue
		}
		out = append(out, src[start:i]...)
		out = append(out, '\n')
		if i+1 < len(src) && src[i+1] == '\n' {
			i++
		}
		start = i + 1
	}
	return append(out, src[start:]...)
}

func parseMarkdownSliceClean(clean []byte, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	children, marks := defaultPasteMDCodec.parseSliceNodes(clean, true)
	if len(children) == 0 {
		return vocab.Slice{}, false
	}
	formatted := false
	var resolved []*doc.Node
	ensureResolved := func(i, extra int) {
		if resolved == nil {
			resolved = make([]*doc.Node, 0, len(children)+extra)
			resolved = append(resolved, children[:i]...)
		}
	}
	for i, ch := range children {
		switch ch.Kind() {
		case profile.Paragraph:
			if parts, ok := splitParagraphStandaloneImages(ch); ok {
				ensureResolved(i, len(parts))
				for _, part := range parts {
					if part.img != nil {
						if opt.Picture != nil {
							if pic, ok := opt.Picture(part.img.Source); ok {
								resolved = append(resolved, profile.NewFigure(defaultPasteMDCodec.schema, pic, part.img.Alt))
								formatted = true
								continue
							}
						}
						resolved = append(resolved, profile.NewParagraph(doc.TextItem(part.raw, marks.Empty())))
						continue
					}
					if !formatted {
						formatted = hasFormattedItems(part.items)
					}
					resolved = append(resolved, profile.NewParagraph(part.items...))
				}
				continue
			}
			if !formatted {
				formatted = hasFormattedInline(ch.Slot(0).Content())
			}
			if resolved != nil {
				resolved = append(resolved, ch)
			}
		case profile.Figure:
			ensureResolved(i, 0)
			media, alt := attrText(ch, profile.FieldMedia), ch.Slot(0).Content().Text()
			if opt.Picture != nil {
				if pic, ok := opt.Picture(media); ok {
					resolved = append(resolved, profile.NewFigure(defaultPasteMDCodec.schema, pic, alt))
					formatted = true
					continue
				}
			}
			resolved = append(resolved, profile.NewParagraph(doc.TextItem("!["+alt+"]("+media+")", marks.Empty())))
		case profile.OpaqueBlock:
			ensureResolved(i, 0)
			if lit := ch.Slot(0).Content().Text(); lit != "" {
				resolved = append(resolved, profile.NewParagraph(doc.TextItem(lit, marks.Empty())))
			}
		default:
			formatted = true
			if resolved != nil {
				resolved = append(resolved, ch)
			}
		}
	}
	if resolved == nil {
		resolved = children
	}
	if !formatted || len(resolved) == 0 {
		return vocab.Slice{}, false
	}
	if len(resolved) == 1 && resolved[0].Kind() == profile.Paragraph {
		return vocab.Slice{Inline: docItemsOf(resolved[0].Slot(0).Content())}, true
	}
	return vocab.Slice{Nodes: resolved}, true
}

type pastePart struct {
	items []doc.Item
	img   *LocalPicture
	raw   string
}

func hasInlineImage(in *doc.Inline) bool {
	if in == nil || in.Len() == len(in.Text()) {
		return false
	}
	found := false
	in.Each(func(_ int, it doc.Item) bool {
		if it.Node != nil && it.Node.Kind() == profile.OpaqueInline && attrText(it.Node, profile.FieldFlavor) == "image" {
			found = true
			return false
		}
		return true
	})
	return found
}

func splitParagraphStandaloneImages(n *doc.Node) ([]pastePart, bool) {
	in := n.Slot(0).Content()
	if !hasInlineImage(in) {
		return nil, false
	}
	items := docItemsOf(in)
	var parts []pastePart
	var textBuf []doc.Item
	hasStandalone := false
	flushText := func() {
		if len(textBuf) > 0 {
			parts = append(parts, pastePart{items: textBuf})
			textBuf = nil
		}
	}
	for _, ln := range splitDocItemsByNewline(items) {
		if rawImg, ok := standaloneImageLine(ln); ok {
			rawBytes := []byte(strings.TrimSpace(rawImg))
			if altSp, dst, _, _, ok2 := matchMDStandaloneImage(0, rawBytes); ok2 {
				hasStandalone = true
				flushText()
				parts = append(parts, pastePart{
					img: &LocalPicture{Source: dst, Alt: strings.TrimSpace(string(rawBytes[altSp.start:altSp.end]))},
					raw: string(rawBytes),
				})
				continue
			}
		}
		if len(textBuf) > 0 {
			textBuf = append(textBuf, doc.TextItem("\n", nil))
		}
		textBuf = append(textBuf, ln...)
	}
	flushText()
	return parts, hasStandalone
}

func standaloneImageLine(items []doc.Item) (string, bool) {
	var img *doc.Node
	for _, it := range items {
		if it.Node != nil {
			if it.Node.Kind() == profile.OpaqueInline && attrText(it.Node, profile.FieldFlavor) == "image" && img == nil {
				img = it.Node
				continue
			}
			return "", false
		}
		if strings.Trim(it.Text, " \t") != "" {
			return "", false
		}
	}
	if img == nil {
		return "", false
	}
	return attrText(img, profile.FieldRaw), true
}

func hasFormattedItems(items []doc.Item) bool {
	for _, it := range items {
		if it.Node != nil || (it.Marks != nil && !it.Marks.Empty()) {
			return true
		}
	}
	return false
}

func hasFormattedInline(in *doc.Inline) bool {
	if in == nil || in.Len() == 0 {
		return false
	}
	found := false
	in.Each(func(_ int, it doc.Item) bool {
		if it.Node != nil || (it.Marks != nil && !it.Marks.Empty()) {
			found = true
			return false
		}
		return true
	})
	return found
}

// LocalPictures extracts standalone local image references in document order.
func LocalPictures(raw string, accept func(path string) bool) []LocalPicture {
	if raw == "" || len(raw) > MaxMarkdownPasteBytes || accept == nil || !strings.Contains(raw, "![") {
		return nil
	}
	nodes, _ := defaultMDCodec.parseSliceNodes([]byte(raw), true)
	var out []LocalPicture
	add := func(src, alt string) {
		if path, ok := LocalFile(src); ok && accept(path) {
			out = append(out, LocalPicture{Source: src, Path: path, Alt: alt})
		}
	}
	for _, rootChild := range nodes {
		rootChild.Walk(func(n *doc.Node) bool {
			switch n.Kind() {
			case profile.Figure:
				add(attrText(n, profile.FieldMedia), strings.TrimSpace(n.Slot(0).Content().Text()))
				return false
			case profile.Paragraph:
				if parts, ok := splitParagraphStandaloneImages(n); ok {
					for _, p := range parts {
						if p.img != nil {
							add(p.img.Source, p.img.Alt)
						}
					}
				}
				return false
			}
			return true
		})
	}
	return out
}

// LocalFile returns the local filesystem path named by source when it refers to a local file.
func LocalFile(source string) (string, bool) { return localFileFor(source, runtime.GOOS) }

func localFileFor(source, goos string) (string, bool) {
	switch {
	case len(source) >= 7 && strings.EqualFold(source[:7], "file://"):
		u, err := url.Parse(source)
		if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) {
			return "", false
		}
		p, err := url.PathUnescape(u.Path)
		if err != nil || p == "" {
			return "", false
		}
		if goos == "windows" && len(p) >= 3 && p[0] == '/' && mdCharTable[p[1]]&mdChAlpha != 0 && p[2] == ':' {
			p = p[1:]
		}
		return filepath.Clean(p), true
	case strings.HasPrefix(source, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		return filepath.Join(home, source[2:]), true
	case filepath.IsAbs(source):
		return filepath.Clean(source), true
	case goos == "windows" && len(source) >= 3 && mdCharTable[source[0]]&mdChAlpha != 0 && source[1] == ':' && (source[2] == '\\' || source[2] == '/'):
		return filepath.Clean(source), true
	}
	return "", false
}
