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

// MDToIn converts CommonMark/GFM bytes into canonical .in v1 bytes via the
// 3-step pipeline: MDCodec.Parse -> ResolveRefLinks -> IncCodec.Emit.
func MDToIn(mdBytes []byte) ([]byte, error) {
	mdSnap, err := defaultMDCodec.Parse(mdBytes)
	if err != nil {
		return nil, err
	}
	inSnap, err := MDToInSnapshot(mdSnap)
	if err != nil {
		return nil, err
	}
	return EmitInBytes(inSnap)
}

// MDToInSnapshot upgrades a parsed Markdown *doc.Snapshot into a validated
// CapsIn *doc.Snapshot (resolving reference links, upgrading flat frontmatter
// to /meta, preserving unreferenced refdefs cleanly in /ref or /raw refdef,
// converting HTML blocks/inlines to /raw, table <br> to multi-line cells, and
// footnotes to /fn + /footnote).
func MDToInSnapshot(mdSnap *doc.Snapshot) (*doc.Snapshot, error) {
	inSchema := defaultIncCodec.Schema()
	marks := doc.NewInterner()
	var nextID doc.ID
	alloc := func() doc.ID {
		nextID++
		return nextID
	}

	rootID := alloc()
	if mdSnap == nil || mdSnap.Root() == nil {
		root := doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot())
		return doc.NewSnapshot(inSchema, marks, root, uint64(nextID)+1)
	}

	// Collect all referenced RefLabel keys across the entire Markdown tree.
	usedRefs := map[string]bool{}
	mdSnap.Root().Walk(func(n *doc.Node) bool {
		for _, sl := range n.Slots() {
			if !sl.IsInline() {
				continue
			}
			sl.Content().Each(func(_ int, it doc.Item) bool {
				if it.Node == nil && it.Marks != nil {
					if _, _, style, refLbl, ok := linkInfoOf(it.Marks); ok && style != profile.LinkInline && style != profile.LinkAutolink {
						usedRefs[normalizeRefLabel([]byte(refLbl))] = true
					}
				}
				return true
			})
		}
		return true
	})

	conv := &mdToInConverter{
		inSchema: inSchema,
		marks:    marks,
		alloc:    alloc,
		usedRefs: usedRefs,
	}

	topChildren := mdSnap.Root().Slot(0).Children()
	var outBlocks []*doc.Node
	var unrefValid []KV
	var unrefRaw []string

	for idx, child := range topChildren {
		if child.Kind() == profile.OpaqueBlock {
			flavor := attrText(child, profile.FieldFlavor)
			lit := child.Slot(0).Content().Text()
			switch flavor {
			case "frontmatter":
				if idx == 0 {
					if recs, ok := parseFlatFrontmatterEntries(lit); ok {
						metaNode := doc.NewNodeWithID(alloc(), profile.Meta,
							inSchema.Canonical(profile.Meta, doc.MakeAttrs(doc.Field{Num: profile.FieldMetaEntries, Value: doc.List(recs...)})), "")
						outBlocks = append(outBlocks, metaNode)
						continue
					}
				}
				outBlocks = append(outBlocks, conv.newRawBlock("frontmatter", lit))
				continue

			case "refdef":
				label, dest, title, ok := parseRefDefLine([]byte(lit))
				if ok && usedRefs[normalizeRefLabel([]byte(label))] {
					continue // referenced def already inlined on its Link marks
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
		outBlocks = append(outBlocks, doc.NewNodeWithID(alloc(), profile.OpaqueBlock,
			inSchema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(doc.Field{Num: profile.FieldFlavor, Value: doc.Text("ref")})),
			"", conv.litSlot(sb.String())))
	}
	if len(unrefRaw) > 0 {
		outBlocks = append(outBlocks, conv.newRawBlock("refdef", strings.Join(unrefRaw, "\n")))
	}

	assignChildOrds(outBlocks)
	root := doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(outBlocks...))
	return doc.NewSnapshot(inSchema, marks, root, uint64(nextID)+1)
}

type mdToInConverter struct {
	inSchema *doc.Schema
	marks    *doc.Interner
	alloc    func() doc.ID
	usedRefs map[string]bool
}

func (c *mdToInConverter) litSlot(s string) doc.Slot {
	if s == "" {
		return doc.InlineSlot()
	}
	return doc.InlineSlot(doc.TextItem(s, c.marks.Empty()))
}

func (c *mdToInConverter) newRawBlock(info, body string) *doc.Node {
	return doc.NewNodeWithID(c.alloc(), profile.OpaqueBlock,
		c.inSchema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
			doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")},
			doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)},
		)), "", c.litSlot(body))
}

func (c *mdToInConverter) convertBlock(n *doc.Node) *doc.Node {
	switch n.Kind() {
	case profile.Paragraph:
		items := c.convertInline(docItemsOf(n.Slot(0).Content()), false, false)
		return doc.NewNodeWithID(c.alloc(), profile.Paragraph, c.inSchema.Canonical(profile.Paragraph, doc.Attrs{}), "", doc.InlineSlot(items...))

	case profile.Heading:
		level := attrInt(n, profile.FieldLevel, 1)
		items := c.convertInline(docItemsOf(n.Slot(0).Content()), false, true)
		return doc.NewNodeWithID(c.alloc(), profile.Heading,
			c.inSchema.Canonical(profile.Heading, doc.MakeAttrs(doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(level))})),
			"", doc.InlineSlot(items...))

	case profile.Divider:
		return doc.NewNodeWithID(c.alloc(), profile.Divider, c.inSchema.Canonical(profile.Divider, doc.Attrs{}), "")

	case profile.Code:
		info := attrText(n, profile.FieldInfo)
		return doc.NewNodeWithID(c.alloc(), profile.Code,
			c.inSchema.Canonical(profile.Code, doc.MakeAttrs(doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})),
			"", c.litSlot(n.Slot(0).Content().Text()))

	case profile.Math:
		d := attrInt(n, profile.FieldDialect, int(profile.DialectTeX))
		return doc.NewNodeWithID(c.alloc(), profile.Math,
			c.inSchema.Canonical(profile.Math, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})),
			"", c.litSlot(n.Slot(0).Content().Text()))

	case profile.Figure:
		media := attrText(n, profile.FieldMedia)
		items := c.convertInline(docItemsOf(n.Slot(0).Content()), false, true)
		return doc.NewNodeWithID(c.alloc(), profile.Figure,
			c.inSchema.Canonical(profile.Figure, doc.MakeAttrs(doc.Field{Num: profile.FieldMedia, Value: doc.Text(media)})),
			"", doc.InlineSlot(items...))

	case profile.Quote:
		var kids []*doc.Node
		for _, ch := range n.Slot(0).Children() {
			if k := c.convertBlock(ch); k != nil {
				kids = append(kids, k)
			}
		}
		assignChildOrds(kids)
		return doc.NewNodeWithID(c.alloc(), profile.Quote, c.inSchema.Canonical(profile.Quote, doc.Attrs{}), "", doc.BlockSlot(kids...))

	case profile.List:
		style := attrInt(n, profile.FieldListStyle, int(profile.Bullet))
		start := attrInt(n, profile.FieldListStart, 1)
		var items []*doc.Node
		for _, it := range n.Slot(0).Children() {
			task := attrInt(it, profile.FieldTask, int(profile.NoTask))
			head := c.convertInline(docItemsOf(it.Slot(0).Content()), false, false)
			var body []*doc.Node
			for _, ch := range it.Slot(1).Children() {
				if k := c.convertBlock(ch); k != nil {
					body = append(body, k)
				}
			}
			assignChildOrds(body)
			items = append(items, doc.NewNodeWithID(c.alloc(), profile.Item,
				c.inSchema.Canonical(profile.Item, doc.MakeAttrs(doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))})),
				"", doc.InlineSlot(head...), doc.BlockSlot(body...)))
		}
		assignChildOrds(items)
		return doc.NewNodeWithID(c.alloc(), profile.List,
			c.inSchema.Canonical(profile.List, doc.MakeAttrs(
				doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
				doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
			)), "", doc.BlockSlot(items...))

	case profile.Table:
		colsVal, _ := n.Attrs().Get(profile.FieldColumns)
		var rows []*doc.Node
		for _, r := range n.Slot(0).Children() {
			var cells []*doc.Node
			for _, cell := range r.Slot(0).Children() {
				items := c.convertInline(docItemsOf(cell.Slot(0).Content()), true, false)
				cells = append(cells, doc.NewNodeWithID(c.alloc(), profile.Cell, doc.Attrs{}, "", doc.InlineSlot(items...)))
			}
			assignChildOrds(cells)
			rows = append(rows, doc.NewNodeWithID(c.alloc(), profile.Row, doc.Attrs{}, "", doc.BlockSlot(cells...)))
		}
		assignChildOrds(rows)
		return doc.NewNodeWithID(c.alloc(), profile.Table,
			c.inSchema.Canonical(profile.Table, doc.MakeAttrs(
				doc.Field{Num: profile.FieldColumns, Value: colsVal},
				doc.Field{Num: profile.FieldHeader, Value: doc.Bool(attrBool(n, profile.FieldHeader, true))},
			)), "", doc.BlockSlot(rows...))

	case profile.OpaqueBlock:
		flavor := attrText(n, profile.FieldFlavor)
		info := attrText(n, profile.FieldInfo)
		body := n.Slot(0).Content().Text()
		switch flavor {
		case "html", "frontmatter", "refdef":
			return c.newRawBlock(flavor, body)
		case "footnote":
			return doc.NewNodeWithID(c.alloc(), profile.OpaqueBlock,
				c.inSchema.Canonical(profile.OpaqueBlock, doc.MakeAttrs(
					doc.Field{Num: profile.FieldFlavor, Value: doc.Text("footnote")},
					doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)},
				)), "", c.litSlot(body))
		default:
			return c.newRawBlock(flavor, body)
		}
	}
	return nil
}

func (c *mdToInConverter) convertInline(items []doc.Item, inTable, singleLine bool) []doc.Item {
	if len(items) == 0 {
		return nil
	}
	out := make([]doc.Item, 0, len(items))
	empty := c.marks.Empty()
	for _, it := range items {
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				d := attrInt(n, profile.FieldDialect, int(profile.DialectTeX))
				fn := doc.NewNodeWithID(c.alloc(), profile.Formula,
					c.inSchema.Canonical(profile.Formula, doc.MakeAttrs(doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})),
					"", c.litSlot(n.Slot(0).Content().Text()))
				out = append(out, doc.NodeItem(fn))

			case profile.OpaqueInline:
				flavor := attrText(n, profile.FieldFlavor)
				raw := attrText(n, profile.FieldRaw)
				if raw == "" && n.NumSlots() > 0 {
					raw = n.Slot(0).Content().Text()
				}
				switch flavor {
				case "html":
					if inTable && !singleLine && isHTMLBreakTag(raw) {
						out = append(out, doc.TextItem("\n", empty))
						continue
					}
					en := doc.NewNodeWithID(c.alloc(), profile.ExtInline,
						c.inSchema.Canonical(profile.ExtInline, doc.MakeAttrs(
							doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")},
							doc.Field{Num: profile.FieldArgs, Value: doc.Text("html")},
						)), "", c.litSlot(raw))
					out = append(out, doc.NodeItem(en))

				case "footnote":
					lbl := n.Slot(0).Content().Text()
					en := doc.NewNodeWithID(c.alloc(), profile.ExtInline,
						c.inSchema.Canonical(profile.ExtInline, doc.MakeAttrs(
							doc.Field{Num: profile.FieldFlavor, Value: doc.Text("fn")},
						)), "", c.litSlot(lbl))
					out = append(out, doc.NodeItem(en))

				case "image":
					en := doc.NewNodeWithID(c.alloc(), profile.ExtInline,
						c.inSchema.Canonical(profile.ExtInline, doc.MakeAttrs(
							doc.Field{Num: profile.FieldFlavor, Value: doc.Text("raw")},
							doc.Field{Num: profile.FieldArgs, Value: doc.Text("md")},
						)), "", c.litSlot(raw))
					out = append(out, doc.NodeItem(en))
				}
			}
			continue
		}

		// Strip Markdown-only attrs (FieldDelim on Em/Strong; RefStyle/RefLabel/Title on Link) -> clean CapsIn MarkSet!
		var ms []doc.Mark
		if it.Marks != nil {
			for _, m := range it.Marks.Marks() {
				switch m.Kind {
				case profile.Emphasis, profile.Strong, profile.CodeMark, profile.Strike:
					ms = append(ms, doc.Mark{Kind: m.Kind})
				case profile.Link:
					urlStr := ""
					if v, ok := m.Attrs.Get(profile.FieldURL); ok {
						urlStr = v.Text()
					}
					ms = append(ms, doc.Mark{Kind: profile.Link, Attrs: makeLinkAttrs(urlStr, "", profile.LinkInline, "")})
				}
			}
		}
		txt := it.Text
		if singleLine {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		out = append(out, doc.TextItem(txt, c.marks.Intern(ms)))
	}
	return coalesceDocItems(out)
}

func isHTMLBreakTag(s string) bool {
	lo := strings.ToLower(strings.TrimSpace(s))
	return lo == "<br>" || lo == "<br/>" || lo == "<br />"
}

func parseFlatFrontmatterEntries(raw string) ([]doc.Attrs, bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	if len(lines) < 3 {
		return nil, false
	}
	isTOML := strings.HasPrefix(lines[0], "+++")
	body := lines[1 : len(lines)-1]
	var recs []doc.Attrs
	for _, ln := range body {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if ln[0] == ' ' || ln[0] == '\t' || ln[0] == '-' {
			return nil, false
		}
		var sep int
		if isTOML {
			sep = strings.IndexByte(ln, '=')
		} else {
			sep = strings.IndexByte(ln, ':')
		}
		if sep <= 0 {
			return nil, false
		}
		key := strings.ToLower(strings.TrimSpace(ln[:sep]))
		val := strings.TrimSpace(ln[sep+1:])
		if !isValidInHeaderKey(key) {
			return nil, false
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key == "tags" && len(val) >= 2 && val[0] == '[' && val[len(val)-1] == ']' {
			parts := strings.Split(val[1:len(val)-1], ",")
			cleaned := make([]string, 0, len(parts))
			for _, p := range parts {
				t := strings.TrimSpace(p)
				if len(t) >= 2 && ((t[0] == '"' && t[len(t)-1] == '"') || (t[0] == '\'' && t[len(t)-1] == '\'')) {
					t = t[1 : len(t)-1]
				}
				if t != "" {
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
	if len(recs) == 0 {
		return nil, false
	}
	return recs, true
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

// MarkdownSliceOptions configures ParseMarkdownSlice for clipboard pasting.
type MarkdownSliceOptions struct {
	// Picture resolves a standalone image destination to a kept notebook Picture.
	// When nil or returning false, images remain literal Markdown text.
	Picture func(source string) (profile.Picture, bool)
}

// LocalPicture is a local picture file referenced on its own line in Markdown.
type LocalPicture struct {
	Source string
	Path   string
	Alt    string
}

var defaultPasteMDCodec = NewMDCodecWithSchema(profile.Schema(), vocab.CapsAll)

// ParseMarkdownSlice parses clipboard Markdown text into a normalized,
// schema-valid vocab.Slice using our native SWAR parser (disabling Setext
// headings so pasted paragraphs followed by "---" stay paragraphs).
// formatted reports whether the input carried Markdown structure or marks.
func ParseMarkdownSlice(raw string, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	if raw == "" || len(raw) > MaxMarkdownPasteBytes {
		return vocab.Slice{}, false
	}
	// Strip BOM and normalize CRLF -> LF for clipboard slice parsing.
	clean := strings.TrimPrefix(raw, "\xEF\xBB\xBF")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	if clean == "" {
		return vocab.Slice{}, false
	}

	children, marks := defaultPasteMDCodec.parseSliceNodes([]byte(clean), true) // noSetext = true
	if len(children) == 0 {
		return vocab.Slice{}, false
	}

	schema := defaultPasteMDCodec.schema
	formatted := false
	resolved := make([]*doc.Node, 0, len(children))
	for _, ch := range children {
		ns, isFmt := adaptPasteNode(schema, marks, ch, opt)
		if isFmt {
			formatted = true
		}
		resolved = append(resolved, ns...)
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

func splitParagraphStandaloneImages(n *doc.Node) ([]pastePart, bool) {
	items := docItemsOf(n.Slot(0).Content())
	hasImg := false
	for _, it := range items {
		if it.Node != nil && it.Node.Kind() == profile.OpaqueInline && attrText(it.Node, profile.FieldFlavor) == "image" {
			hasImg = true
			break
		}
	}
	if !hasImg {
		return nil, false
	}

	// Split items into lines separated by '\n'.
	type lineItems struct {
		items []doc.Item
	}
	var lines []lineItems
	var cur []doc.Item
	for _, it := range items {
		if it.Node != nil {
			cur = append(cur, it)
			continue
		}
		s := it.Text
		for {
			nl := strings.IndexByte(s, '\n')
			if nl < 0 {
				if s != "" {
					cur = append(cur, doc.TextItem(s, it.Marks))
				}
				break
			}
			if nl > 0 {
				cur = append(cur, doc.TextItem(s[:nl], it.Marks))
			}
			lines = append(lines, lineItems{items: cur})
			cur = nil
			s = s[nl+1:]
		}
	}
	lines = append(lines, lineItems{items: cur})

	var parts []pastePart
	var textBuf []doc.Item
	hasStandalone := false
	flushText := func() {
		if len(textBuf) == 0 {
			return
		}
		parts = append(parts, pastePart{items: textBuf})
		textBuf = nil
	}
	for _, ln := range lines {
		if imgNode, rawImg, ok := standaloneImageLine(ln.items); ok {
			rawBytes := []byte(strings.TrimSpace(rawImg))
			if altSp, dst, _, _, ok2 := matchMDStandaloneImage(0, rawBytes); ok2 {
				hasStandalone = true
				flushText()
				alt := strings.TrimSpace(string(rawBytes[altSp.start:altSp.end]))
				parts = append(parts, pastePart{
					img: &LocalPicture{Source: dst, Alt: alt},
					raw: string(rawBytes),
				})
				_ = imgNode
				continue
			}
		}
		if len(textBuf) > 0 {
			textBuf = append(textBuf, doc.TextItem("\n", nil))
		}
		textBuf = append(textBuf, ln.items...)
	}
	flushText()
	if !hasStandalone {
		return nil, false
	}
	return parts, true
}

func standaloneImageLine(items []doc.Item) (*doc.Node, string, bool) {
	var img *doc.Node
	for _, it := range items {
		if it.Node != nil {
			if it.Node.Kind() == profile.OpaqueInline && attrText(it.Node, profile.FieldFlavor) == "image" && img == nil {
				img = it.Node
				continue
			}
			return nil, "", false
		}
		if strings.Trim(it.Text, " \t") != "" {
			return nil, "", false
		}
	}
	if img == nil {
		return nil, "", false
	}
	return img, attrText(img, profile.FieldRaw), true
}

func adaptPasteNode(schema *doc.Schema, marks *doc.Interner, n *doc.Node, opt MarkdownSliceOptions) ([]*doc.Node, bool) {
	switch n.Kind() {
	case profile.Paragraph:
		if parts, ok := splitParagraphStandaloneImages(n); ok {
			out := make([]*doc.Node, 0, len(parts))
			formatted := false
			for _, part := range parts {
				if part.img != nil {
					if opt.Picture != nil {
						if pic, ok := opt.Picture(part.img.Source); ok {
							out = append(out, profile.NewFigure(schema, pic, part.img.Alt))
							formatted = true
							continue
						}
					}
					out = append(out, profile.NewParagraph(doc.TextItem(part.raw, marks.Empty())))
					continue
				}
				for _, it := range part.items {
					if it.Node != nil || (it.Marks != nil && !it.Marks.Empty()) {
						formatted = true
						break
					}
				}
				out = append(out, profile.NewParagraph(part.items...))
			}
			return out, formatted
		}
		hasFmt := false
		n.Slot(0).Content().Each(func(_ int, it doc.Item) bool {
			if it.Node != nil || (it.Marks != nil && !it.Marks.Empty()) {
				hasFmt = true
				return false
			}
			return true
		})
		return []*doc.Node{n}, hasFmt

	case profile.Figure:
		media := attrText(n, profile.FieldMedia)
		alt := n.Slot(0).Content().Text()
		if opt.Picture != nil {
			if pic, ok := opt.Picture(media); ok {
				return []*doc.Node{profile.NewFigure(schema, pic, alt)}, true
			}
		}
		// Unresolved image stays literal Markdown text so nothing is silently lost.
		lit := "![" + alt + "](" + media + ")"
		return []*doc.Node{profile.NewParagraph(doc.TextItem(lit, marks.Empty()))}, false

	case profile.OpaqueBlock:
		// Paste preserves raw opaque blocks as plain paragraphs so clipboard never injects unknown blocks.
		lit := n.Slot(0).Content().Text()
		if lit == "" {
			return nil, false
		}
		return []*doc.Node{profile.NewParagraph(doc.TextItem(lit, marks.Empty()))}, false

	default:
		return []*doc.Node{n}, true
	}
}

// LocalPictures extracts standalone local image references in document order
// that pass accept, skipping images inside code blocks/spans or remote URLs.
func LocalPictures(raw string, accept func(path string) bool) []LocalPicture {
	if raw == "" || len(raw) > MaxMarkdownPasteBytes || accept == nil {
		return nil
	}
	nodes, _ := defaultMDCodec.parseSliceNodes([]byte(raw), true)
	if len(nodes) == 0 {
		return nil
	}
	var out []LocalPicture
	for _, rootChild := range nodes {
		rootChild.Walk(func(n *doc.Node) bool {
			switch n.Kind() {
			case profile.Figure:
				dst := attrText(n, profile.FieldMedia)
				if path, ok := LocalFile(dst); ok && accept(path) {
					out = append(out, LocalPicture{
						Source: dst,
						Path:   path,
						Alt:    strings.TrimSpace(n.Slot(0).Content().Text()),
					})
				}
				return false
			case profile.Paragraph:
				if parts, ok := splitParagraphStandaloneImages(n); ok {
					for _, part := range parts {
						if part.img == nil {
							continue
						}
						if path, ok := LocalFile(part.img.Source); ok && accept(path) {
							out = append(out, LocalPicture{
								Source: part.img.Source,
								Path:   path,
								Alt:    part.img.Alt,
							})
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

// LocalFile returns the local filesystem path named by source when source
// refers to a file on this computer (an absolute path, ~/..., or a file: URL).
func LocalFile(source string) (string, bool) {
	return localFileFor(source, runtime.GOOS)
}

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
		if goos == "windows" && len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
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
	case goos == "windows" && len(source) >= 3 && isASCIIAlpha(source[0]) && source[1] == ':' && (source[2] == '\\' || source[2] == '/'):
		return filepath.Clean(source), true
	}
	return "", false
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// helper ensuring bytes import stays used cleanly if needed
var _ = bytes.Equal
