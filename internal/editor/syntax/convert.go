package syntax

import (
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

// MDToIn converts CommonMark/GFM bytes into canonical .in v1 bytes.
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

// MDToInSnapshot upgrades a parsed Markdown *doc.Snapshot into a validated CapsIn *doc.Snapshot.
func MDToInSnapshot(mdSnap *doc.Snapshot) (*doc.Snapshot, error) {
	inSchema := defaultIncCodec.Schema()
	marks := doc.NewInterner()
	var nextID doc.ID
	alloc := func() doc.ID { nextID++; return nextID }

	rootID := alloc()
	if mdSnap == nil || mdSnap.Root() == nil {
		return doc.NewSnapshot(inSchema, marks, doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot()), uint64(nextID)+1)
	}

	usedRefs := map[string]bool{}
	mdSnap.Root().Walk(func(n *doc.Node) bool {
		for _, sl := range n.Slots() {
			if sl.IsInline() {
				sl.Content().Each(func(_ int, it doc.Item) bool {
					if it.Node == nil && it.Marks != nil {
						if _, _, style, refLbl, ok := linkInfoOf(it.Marks); ok && style != profile.LinkInline && style != profile.LinkAutolink {
							usedRefs[normalizeRefLabel([]byte(refLbl))] = true
						}
					}
					return true
				})
			}
		}
		return true
	})

	conv := &mdToInConverter{inSchema: inSchema, marks: marks, alloc: alloc, usedRefs: usedRefs}
	var outBlocks []*doc.Node
	var unrefValid []KV
	var unrefRaw []string

	for idx, child := range mdSnap.Root().Slot(0).Children() {
		if child.Kind() == profile.OpaqueBlock {
			flavor, lit := attrText(child, profile.FieldFlavor), child.Slot(0).Content().Text()
			switch flavor {
			case "frontmatter":
				if idx == 0 {
					if recs, ok := parseFlatFrontmatterEntries(lit); ok {
						outBlocks = append(outBlocks, conv.node(profile.Meta, []doc.Field{{Num: profile.FieldMetaEntries, Value: doc.List(recs...)}}))
						continue
					}
				}
				outBlocks = append(outBlocks, conv.rawBlock("frontmatter", lit))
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
		outBlocks = append(outBlocks, conv.node(profile.OpaqueBlock,
			[]doc.Field{{Num: profile.FieldFlavor, Value: doc.Text("ref")}}, literalSlot(marks, sb.String())))
	}
	if len(unrefRaw) > 0 {
		outBlocks = append(outBlocks, conv.rawBlock("refdef", strings.Join(unrefRaw, "\n")))
	}

	assignChildOrds(outBlocks)
	return doc.NewSnapshot(inSchema, marks, doc.NewNodeWithID(rootID, profile.Page, doc.Attrs{}, "", doc.BlockSlot(outBlocks...)), uint64(nextID)+1)
}

type mdToInConverter struct {
	inSchema *doc.Schema
	marks    *doc.Interner
	alloc    func() doc.ID
	usedRefs map[string]bool
}

func (c *mdToInConverter) node(kind doc.Kind, fields []doc.Field, slots ...doc.Slot) *doc.Node {
	var a doc.Attrs
	if len(fields) > 0 {
		a = doc.MakeAttrs(fields...)
	}
	return doc.NewNodeWithID(c.alloc(), kind, c.inSchema.Canonical(kind, a), "", slots...)
}

func (c *mdToInConverter) rawBlock(info, body string) *doc.Node {
	return c.node(profile.OpaqueBlock, []doc.Field{
		{Num: profile.FieldFlavor, Value: doc.Text("raw")},
		{Num: profile.FieldInfo, Value: doc.Text(info)},
	}, literalSlot(c.marks, body))
}

func (c *mdToInConverter) extInline(flavor, args, body string) doc.Item {
	fields := []doc.Field{{Num: profile.FieldFlavor, Value: doc.Text(flavor)}}
	if args != "" {
		fields = append(fields, doc.Field{Num: profile.FieldArgs, Value: doc.Text(args)})
	}
	return doc.NodeItem(c.node(profile.ExtInline, fields, literalSlot(c.marks, body)))
}

func (c *mdToInConverter) convertChildren(nodes []*doc.Node) []*doc.Node {
	var out []*doc.Node
	for _, ch := range nodes {
		if k := c.convertBlock(ch); k != nil {
			out = append(out, k)
		}
	}
	assignChildOrds(out)
	return out
}

func (c *mdToInConverter) convertBlock(n *doc.Node) *doc.Node {
	switch n.Kind() {
	case profile.Paragraph:
		return c.node(profile.Paragraph, nil, doc.InlineSlot(c.convertInline(docItemsOf(n.Slot(0).Content()), false, false)...))
	case profile.Heading:
		return c.node(profile.Heading,
			[]doc.Field{{Num: profile.FieldLevel, Value: doc.Int(int64(attrInt(n, profile.FieldLevel, 1)))}},
			doc.InlineSlot(c.convertInline(docItemsOf(n.Slot(0).Content()), false, true)...))
	case profile.Divider:
		return c.node(profile.Divider, nil)
	case profile.Code:
		return c.node(profile.Code,
			[]doc.Field{{Num: profile.FieldInfo, Value: doc.Text(attrText(n, profile.FieldInfo))}},
			literalSlot(c.marks, n.Slot(0).Content().Text()))
	case profile.Math:
		return c.node(profile.Math,
			[]doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))))}},
			literalSlot(c.marks, n.Slot(0).Content().Text()))
	case profile.Figure:
		return c.node(profile.Figure,
			[]doc.Field{{Num: profile.FieldMedia, Value: doc.Text(attrText(n, profile.FieldMedia))}},
			doc.InlineSlot(c.convertInline(docItemsOf(n.Slot(0).Content()), false, true)...))
	case profile.Quote:
		return c.node(profile.Quote, nil, doc.BlockSlot(c.convertChildren(n.Slot(0).Children())...))
	case profile.List:
		items := make([]*doc.Node, 0, len(n.Slot(0).Children()))
		for _, it := range n.Slot(0).Children() {
			items = append(items, c.node(profile.Item,
				[]doc.Field{{Num: profile.FieldTask, Value: doc.Int(int64(attrInt(it, profile.FieldTask, int(profile.NoTask))))}},
				doc.InlineSlot(c.convertInline(docItemsOf(it.Slot(0).Content()), false, false)...),
				doc.BlockSlot(c.convertChildren(it.Slot(1).Children())...)))
		}
		assignChildOrds(items)
		return c.node(profile.List, []doc.Field{
			{Num: profile.FieldListStyle, Value: doc.Int(int64(attrInt(n, profile.FieldListStyle, int(profile.Bullet))))},
			{Num: profile.FieldListStart, Value: doc.Int(int64(attrInt(n, profile.FieldListStart, 1)))},
		}, doc.BlockSlot(items...))
	case profile.Table:
		colsVal, _ := n.Attrs().Get(profile.FieldColumns)
		var rows []*doc.Node
		for _, r := range n.Slot(0).Children() {
			var cells []*doc.Node
			for _, cell := range r.Slot(0).Children() {
				cells = append(cells, doc.NewNodeWithID(c.alloc(), profile.Cell, doc.Attrs{}, "",
					doc.InlineSlot(c.convertInline(docItemsOf(cell.Slot(0).Content()), true, false)...)))
			}
			assignChildOrds(cells)
			rows = append(rows, doc.NewNodeWithID(c.alloc(), profile.Row, doc.Attrs{}, "", doc.BlockSlot(cells...)))
		}
		assignChildOrds(rows)
		return c.node(profile.Table, []doc.Field{
			{Num: profile.FieldColumns, Value: colsVal},
			{Num: profile.FieldHeader, Value: doc.Bool(attrBool(n, profile.FieldHeader, true))},
		}, doc.BlockSlot(rows...))
	case profile.OpaqueBlock:
		flavor, body := attrText(n, profile.FieldFlavor), n.Slot(0).Content().Text()
		if flavor == "footnote" {
			return c.node(profile.OpaqueBlock, []doc.Field{
				{Num: profile.FieldFlavor, Value: doc.Text("footnote")},
				{Num: profile.FieldInfo, Value: doc.Text(attrText(n, profile.FieldInfo))},
			}, literalSlot(c.marks, body))
		}
		return c.rawBlock(flavor, body)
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
				out = append(out, doc.NodeItem(c.node(profile.Formula,
					[]doc.Field{{Num: profile.FieldDialect, Value: doc.Int(int64(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))))}},
					literalSlot(c.marks, n.Slot(0).Content().Text()))))
			case profile.OpaqueInline:
				raw := attrText(n, profile.FieldRaw)
				if raw == "" && n.NumSlots() > 0 {
					raw = n.Slot(0).Content().Text()
				}
				switch attrText(n, profile.FieldFlavor) {
				case "html":
					if inTable && !singleLine && isHTMLBreakTag(raw) {
						out = append(out, doc.TextItem("\n", empty))
					} else {
						out = append(out, c.extInline("raw", "html", raw))
					}
				case "footnote":
					out = append(out, c.extInline("fn", "", n.Slot(0).Content().Text()))
				case "image":
					out = append(out, c.extInline("raw", "md", raw))
				}
			}
			continue
		}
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
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(raw, "\xEF\xBB\xBF"), "\r\n", "\n"), "\r", "\n")
	if clean == "" {
		return vocab.Slice{}, false
	}
	children, marks := defaultPasteMDCodec.parseSliceNodes([]byte(clean), true)
	if len(children) == 0 {
		return vocab.Slice{}, false
	}
	formatted := false
	resolved := make([]*doc.Node, 0, len(children))
	for _, ch := range children {
		ns, isFmt := adaptPasteNode(defaultPasteMDCodec.schema, marks, ch, opt)
		formatted = formatted || isFmt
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

func adaptPasteNode(schema *doc.Schema, marks *doc.Interner, n *doc.Node, opt MarkdownSliceOptions) ([]*doc.Node, bool) {
	switch n.Kind() {
	case profile.Paragraph:
		if parts, ok := splitParagraphStandaloneImages(n); ok {
			out, formatted := make([]*doc.Node, 0, len(parts)), false
			for _, part := range parts {
				if part.img != nil {
					if opt.Picture != nil {
						if pic, ok := opt.Picture(part.img.Source); ok {
							out, formatted = append(out, profile.NewFigure(schema, pic, part.img.Alt)), true
							continue
						}
					}
					out = append(out, profile.NewParagraph(doc.TextItem(part.raw, marks.Empty())))
					continue
				}
				formatted = formatted || hasFormattedItems(part.items)
				out = append(out, profile.NewParagraph(part.items...))
			}
			return out, formatted
		}
		return []*doc.Node{n}, hasFormattedInline(n.Slot(0).Content())
	case profile.Figure:
		media, alt := attrText(n, profile.FieldMedia), n.Slot(0).Content().Text()
		if opt.Picture != nil {
			if pic, ok := opt.Picture(media); ok {
				return []*doc.Node{profile.NewFigure(schema, pic, alt)}, true
			}
		}
		return []*doc.Node{profile.NewParagraph(doc.TextItem("!["+alt+"]("+media+")", marks.Empty()))}, false
	case profile.OpaqueBlock:
		if lit := n.Slot(0).Content().Text(); lit != "" {
			return []*doc.Node{profile.NewParagraph(doc.TextItem(lit, marks.Empty()))}, false
		}
		return nil, false
	default:
		return []*doc.Node{n}, true
	}
}

// LocalPictures extracts standalone local image references in document order.
func LocalPictures(raw string, accept func(path string) bool) []LocalPicture {
	if raw == "" || len(raw) > MaxMarkdownPasteBytes || accept == nil {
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
