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

// maxMarkdownPasteBytes bounds clipboard Markdown input decoded into a slice.
const maxMarkdownPasteBytes = 4 << 20

// --- Lossy in -> md Export, Comment Stripping & Markdown Slice Emit -----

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

// InToMD exports a snapshot to standard CommonMark/GFM Markdown, stripping
// writing-only /comment blocks and returning a LossReport.
func InToMD(snap *doc.Snapshot, picture func(media string) string) ([]byte, LossReport, error) {
	var report LossReport
	if snap == nil || snap.Root() == nil {
		return nil, report, nil
	}
	e := acquireMDEmitter(nil, picture, &report, true)
	defer releaseMDEmitter(e)
	e.emitDocument(snap.Root(), true)
	if e.buf.Len() == 0 {
		return nil, report, nil
	}
	return bytes.Clone(e.buf.Bytes()), report, nil
}

// StripComments returns a publish-ready snapshot with all profile.Comment blocks removed.
func StripComments(snap *doc.Snapshot) *doc.Snapshot {
	if snap == nil || snap.Root() == nil || !hasCommentBlock(snap.Root()) {
		return snap
	}
	marks := doc.NewInterner()
	b := doc.NewBuilder(snap.Len())
	s := commentStripper{b: b, marks: marks, empty: marks.Empty()}
	root := snap.Root()
	rootID, orig := root.ID(), root.Slot(0).Children()
	kept := make([]*doc.Node, 0, len(orig))
	for _, child := range orig {
		if child.Kind() != profile.Comment {
			if cleaned := s.stripNode(child); cleaned != nil {
				kept = append(kept, cleaned)
			}
		}
	}
	seed := snap.Seed()
	if len(kept) == 0 {
		paraID := doc.ID(max(seed, uint64(rootID)+1))
		seed = max(seed, uint64(paraID)+1)
		kept = append(kept, b.Node(paraID, profile.Paragraph, doc.Attrs{}, b.TextSlot("", s.empty)))
	}
	newRoot := b.Node(rootID, root.Kind(), root.Attrs(), finishBlockSlot(b, kept))
	if cleaned, err := b.BuildSnapshot(snap.Schema(), marks, newRoot, seed, nil, nil); err == nil {
		return cleaned
	}
	return snap
}

type commentStripper struct {
	b       *doc.Builder
	marks   *doc.Interner
	empty   *doc.MarkSet
	markMap map[*doc.MarkSet]*doc.MarkSet
	itemBuf []doc.Item
}

func (s *commentStripper) internMarks(src *doc.MarkSet) *doc.MarkSet {
	if src == nil || src.Empty() {
		return s.empty
	}
	if dst, ok := s.markMap[src]; ok {
		return dst
	}
	dst := s.marks.Intern(src.Marks())
	if s.markMap == nil {
		s.markMap = make(map[*doc.MarkSet]*doc.MarkSet, 16)
	}
	s.markMap[src] = dst
	return dst
}

func (s *commentStripper) stripInlineSlot(in *doc.Inline) doc.Slot {
	if in == nil || in.Len() == 0 {
		return s.b.TextSlot("", s.empty)
	}
	base := len(s.itemBuf)
	in.Each(func(_ int, it doc.Item) bool {
		if it.Node != nil {
			if cleaned := s.stripNode(it.Node); cleaned != nil {
				s.itemBuf = append(s.itemBuf, doc.NodeItem(cleaned))
			}
			return true
		}
		s.itemBuf = append(s.itemBuf, doc.TextItem(it.Text, s.internMarks(it.Marks)))
		return true
	})
	items := s.itemBuf[base:]
	slot := buildInlineSlotFromItems(s.b, s.empty, items)
	clear(items)
	s.itemBuf = s.itemBuf[:base]
	return slot
}

func (s *commentStripper) stripNode(n *doc.Node) *doc.Node {
	ns := n.NumSlots()
	if ns == 0 {
		return s.b.Node(n.ID(), n.Kind(), n.Attrs())
	}
	var slotBuf [4]doc.Slot
	slots := slotBuf[:0]
	if ns > len(slotBuf) {
		slots = make([]doc.Slot, 0, ns)
	}
	for _, sl := range n.Slots() {
		if sl.IsInline() {
			slots = append(slots, s.stripInlineSlot(sl.Content()))
			continue
		}
		orig := sl.Children()
		var kidBuf [16]*doc.Node
		kids := nodeSliceCap(kidBuf[:0], len(orig))
		for _, c := range orig {
			if c.Kind() != profile.Comment {
				if cleaned := s.stripNode(c); cleaned != nil {
					kids = append(kids, cleaned)
				}
			}
		}
		if len(orig) > 0 && len(kids) == 0 {
			return nil
		}
		slots = append(slots, finishBlockSlot(s.b, kids))
	}
	return s.b.Node(n.ID(), n.Kind(), n.Attrs(), slots...)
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

func EmitMarkdownDocument(root *doc.Node, picture func(media string) string) string {
	if root == nil {
		return ""
	}
	e := acquireMDEmitter(nil, picture, nil, true)
	defer releaseMDEmitter(e)
	e.emitDocument(root, true)
	return e.buf.String()
}

func EmitMarkdownSlice(slice vocab.Slice) string {
	if slice.Empty() {
		return ""
	}
	e := acquireMDEmitter(nil, nil, nil, true)
	defer releaseMDEmitter(e)
	if len(slice.Nodes) == 0 {
		return e.emitInlineItems(slice.Inline, false)
	}
	for i, n := range slice.Nodes {
		if i > 0 {
			e.buf.WriteString("\n\n")
		}
		if i == 0 && slice.OpenStart > 0 && n != nil && n.Kind() == profile.Heading {
			e.emitInlineTo(&e.buf, n.Slot(0).Content(), false)
		} else {
			e.emitBlock(n, "")
		}
	}
	return e.buf.String()
}

// --- Complete 1-Way md -> in Upgrade (beta-syntax-and-md-spec.md §3.1) --

// MDToIn converts CommonMark/GFM bytes into canonical .in v1 bytes.
func MDToIn(mdBytes []byte) ([]byte, error) {
	topNodes, _ := defaultMDCodec.parseSliceNodes(mdBytes, "", false)
	_, _, root, _ := mdNodesToInRoot(topNodes, max(len(mdBytes)/32, 16))
	return defaultIncCodec.emitRootBytes(root)
}

// MDToInSnapshot upgrades a parsed Markdown *doc.Snapshot into a validated CapsIn *doc.Snapshot.
func MDToInSnapshot(mdSnap *doc.Snapshot) (*doc.Snapshot, error) {
	var topNodes []*doc.Node
	hint := 1
	if mdSnap != nil && mdSnap.Root() != nil {
		topNodes = mdSnap.Root().Slot(0).Children()
		hint = mdSnap.Len()
	}
	b, marks, root, nextSeed := mdNodesToInRoot(topNodes, hint)
	return b.BuildSnapshot(defaultIncCodec.Schema(), marks, root, nextSeed, nil, nil)
}

func collectUsedRefs(nodes []*doc.Node, used map[string]bool) {
	for _, rootChild := range nodes {
		rootChild.Walk(func(n *doc.Node) bool {
			for _, sl := range n.Slots() {
				if sl.IsInline() {
					sl.Content().Each(func(_ int, it doc.Item) bool {
						if it.Node == nil && it.Marks != nil {
							if _, _, style, refLbl, ok := linkInfoOf(it.Marks); ok && style != profile.LinkInline && style != profile.LinkAutolink {
								used[normalizeRefLabel(refLbl)] = true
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

func mdNodesToInRoot(topNodes []*doc.Node, nodeHint int) (*doc.Builder, *doc.Interner, *doc.Node, uint64) {
	inSchema := defaultIncCodec.Schema()
	marks := doc.NewInterner()
	b := doc.NewBuilder(nodeHint)
	conv := mdToInConverter{inSchema: inSchema, marks: marks, empty: marks.Empty(), b: b}
	rootID := conv.allocID()
	if len(topNodes) == 0 {
		root := b.Node(rootID, profile.Page, doc.Attrs{}, doc.Slot{})
		return b, marks, root, uint64(conv.nextID) + 1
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

	inAttrs := &defaultIncCodec.attrs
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
				outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inAttrs.rawFM, b.TextSlot(lit, conv.empty)))
				continue
			case "refdef":
				label, dest, title, ok := parseRefDefLine(lit)
				if ok && usedRefs[normalizeRefLabel(label)] {
					continue
				}
				if ok && isValidInIdent(label, 1, 64, chInKey) && title == "" {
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
		outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inAttrs.opaqueRef, b.TextSlot(sb.String(), conv.empty)))
	}
	if len(unrefRaw) > 0 {
		outBlocks = append(outBlocks, b.Node(conv.allocID(), profile.OpaqueBlock, inAttrs.rawRefdef, b.TextSlot(strings.Join(unrefRaw, "\n"), conv.empty)))
	}

	b.AssignOrds(outBlocks)
	root := b.Node(rootID, profile.Page, doc.Attrs{}, b.BlockSlot(outBlocks))
	return b, marks, root, uint64(conv.nextID) + 1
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
	inAttrs := &defaultIncCodec.attrs
	var attrs doc.Attrs
	switch info {
	case "html":
		attrs = inAttrs.rawHTML
	case "frontmatter":
		attrs = inAttrs.rawFM
	case "refdef":
		attrs = inAttrs.rawRefdef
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
	out := nodeSliceCap(buf[:0], len(nodes))
	for _, ch := range nodes {
		if k := c.convertBlock(ch); k != nil {
			out = append(out, k)
		}
	}
	return finishBlockSlot(c.b, out)
}

func (c *mdToInConverter) convertBlock(n *doc.Node) *doc.Node {
	inAttrs := &defaultIncCodec.attrs
	switch n.Kind() {
	case profile.Paragraph:
		return c.b.Node(c.allocID(), profile.Paragraph, inAttrs.para, c.convertInlineSlot(n.Slot(0).Content(), false, false))
	case profile.Heading:
		return c.b.Node(c.allocID(), profile.Heading,
			inAttrs.headingAttr(c.b, c.inSchema, attrInt(n, profile.FieldLevel, 1)),
			c.convertInlineSlot(n.Slot(0).Content(), false, true))
	case profile.Divider:
		return c.b.Node(c.allocID(), profile.Divider, inAttrs.divider)
	case profile.Code:
		info := attrText(n, profile.FieldInfo)
		attrs := inAttrs.codeEmpty
		if info != "" {
			if cached, ok := c.codeAttrs[info]; ok {
				attrs = cached
			} else {
				attrs = c.b.Attrs(c.inSchema, profile.Code, doc.Field{Num: profile.FieldInfo, Value: doc.Text(info)})
				if c.codeAttrs == nil {
					c.codeAttrs = make(map[string]doc.Attrs, 8)
				}
				c.codeAttrs[info] = attrs
			}
		}
		return c.b.Node(c.allocID(), profile.Code, attrs, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))
	case profile.Math:
		d := profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))
		return c.b.Node(c.allocID(), profile.Math, inAttrs.mathAttr(c.b, c.inSchema, d), c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))
	case profile.Figure:
		return c.b.Node(c.allocID(), profile.Figure,
			c.b.Attrs(c.inSchema, profile.Figure, doc.Field{Num: profile.FieldMedia, Value: doc.Text(attrText(n, profile.FieldMedia))}),
			c.convertInlineSlot(n.Slot(0).Content(), false, true))
	case profile.Quote:
		return c.b.Node(c.allocID(), profile.Quote, inAttrs.quote, c.convertChildrenSlot(n.Slot(0).Children()))
	case profile.List:
		children := n.Slot(0).Children()
		var itemBuf [16]*doc.Node
		items := nodeSliceCap(itemBuf[:0], len(children))
		for _, it := range children {
			task := profile.Task(attrInt(it, profile.FieldTask, int(profile.NoTask)))
			items = append(items, c.b.Node(c.allocID(), profile.Item,
				inAttrs.itemAttr(c.b, c.inSchema, task),
				c.convertInlineSlot(it.Slot(0).Content(), false, false),
				c.convertChildrenSlot(it.Slot(1).Children())))
		}
		style := profile.ListStyle(attrInt(n, profile.FieldListStyle, int(profile.Bullet)))
		return c.b.Node(c.allocID(), profile.List,
			inAttrs.listAttr(c.b, c.inSchema, style, attrInt(n, profile.FieldListStart, 1)),
			finishBlockSlot(c.b, items))
	case profile.Table:
		srcRows := n.Slot(0).Children()
		var rowBuf, cellBuf [16]*doc.Node
		rows := nodeSliceCap(rowBuf[:0], len(srcRows))
		for _, r := range srcRows {
			srcCells := r.Slot(0).Children()
			cells := nodeSliceCap(cellBuf[:0], len(srcCells))
			for _, cell := range srcCells {
				cells = append(cells, c.b.Node(c.allocID(), profile.Cell, doc.Attrs{},
					c.convertInlineSlot(cell.Slot(0).Content(), true, false)))
			}
			rows = append(rows, c.b.Node(c.allocID(), profile.Row, doc.Attrs{}, finishBlockSlot(c.b, cells)))
		}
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
				tableAttrs = inAttrs.tableHeader
			default:
				tableAttrs = inAttrs.tableNoHeader
			}
		}
		return c.b.Node(c.allocID(), profile.Table, tableAttrs, finishBlockSlot(c.b, rows))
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
	inAttrs := &defaultIncCodec.attrs
	c.inlineBuf = c.inlineBuf[:0]
	in.Each(func(_ int, it doc.Item) bool {
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				d := profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))
				c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
					c.b.Node(c.allocID(), profile.Formula, inAttrs.formulaAttr(c.b, c.inSchema, d), c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))))
			case profile.OpaqueInline:
				switch attrText(n, profile.FieldFlavor) {
				case "html":
					raw := opaqueInlineRaw(n)
					if inTable && !singleLine && isHTMLBreakTag(raw) {
						c.inlineBuf = append(c.inlineBuf, doc.TextItem("\n", c.empty))
					} else {
						c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
							c.b.Node(c.allocID(), profile.ExtInline, inAttrs.extRawHTML, c.b.TextSlot(raw, c.empty))))
					}
				case "footnote":
					c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
						c.b.Node(c.allocID(), profile.ExtInline, inAttrs.extFn, c.b.TextSlot(n.Slot(0).Content().Text(), c.empty))))
				case "image":
					c.inlineBuf = append(c.inlineBuf, doc.NodeItem(
						c.b.Node(c.allocID(), profile.ExtInline, inAttrs.extRawMD, c.b.TextSlot(opaqueInlineRaw(n), c.empty))))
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
	return buildInlineSlotFromItems(c.b, c.empty, c.inlineBuf)
}

func isHTMLBreakTag(s string) bool {
	lo := strings.ToLower(strings.TrimSpace(s))
	return lo == "<br>" || lo == "<br/>" || lo == "<br />"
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

var defaultPasteMDCodec = newMDCodecWithSchema(profile.Schema(), vocab.CapsAll)

// ParseMarkdownSlice parses clipboard Markdown text into a normalized vocab.Slice.
func ParseMarkdownSlice(raw string, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	if raw == "" || len(raw) > maxMarkdownPasteBytes {
		return vocab.Slice{}, false
	}
	if hasUTF8BOM(raw) {
		raw = raw[3:]
	}
	if raw == "" {
		return vocab.Slice{}, false
	}
	clean, cleanStr := []byte(raw), raw
	if strings.IndexByte(raw, '\r') >= 0 {
		clean, cleanStr = normalizeCR(raw), ""
	}
	children, marks := defaultPasteMDCodec.parseSliceNodes(clean, cleanStr, true)
	return normalizeMarkdownSliceNodes(children, marks, opt)
}

// ParseMarkdownSliceBytes parses clipboard Markdown bytes into a normalized vocab.Slice.
func ParseMarkdownSliceBytes(raw []byte, opt MarkdownSliceOptions) (vocab.Slice, bool) {
	clean, ok := cleanMarkdownPasteBytes(raw)
	if !ok {
		return vocab.Slice{}, false
	}
	children, marks := defaultPasteMDCodec.parseSliceNodes(clean, "", true)
	return normalizeMarkdownSliceNodes(children, marks, opt)
}

// ParseMarkdownSliceWithPictures parses clipboard Markdown bytes once, extracting
// accepted local standalone pictures if accept != nil and returning them without
// building the slice; otherwise it normalizes the parsed nodes into a vocab.Slice.
func ParseMarkdownSliceWithPictures(raw []byte, accept func(path string) bool) (vocab.Slice, []LocalPicture, bool) {
	clean, ok := cleanMarkdownPasteBytes(raw)
	if !ok {
		return vocab.Slice{}, nil, false
	}
	children, marks := defaultPasteMDCodec.parseSliceNodes(clean, "", true)
	if len(children) == 0 {
		return vocab.Slice{}, nil, false
	}
	if accept != nil && bytes.Contains(clean, []byte("![")) {
		if pics := collectLocalPicturesFromNodes(children, accept); len(pics) > 0 {
			return vocab.Slice{}, pics, false
		}
	}
	slice, hasSlice := normalizeMarkdownSliceNodes(children, marks, MarkdownSliceOptions{})
	return slice, nil, hasSlice
}

func cleanMarkdownPasteBytes(raw []byte) ([]byte, bool) {
	if len(raw) == 0 || len(raw) > maxMarkdownPasteBytes {
		return nil, false
	}
	if hasUTF8BOM(raw) {
		raw = raw[3:]
	}
	if len(raw) == 0 {
		return nil, false
	}
	if bytes.IndexByte(raw, '\r') >= 0 {
		raw = normalizeCR(raw)
	}
	return raw, true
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

func normalizeMarkdownSliceNodes(children []*doc.Node, marks *doc.Interner, opt MarkdownSliceOptions) (vocab.Slice, bool) {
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
	resolvePic := func(src, alt, fallback string) *doc.Node {
		if opt.Picture != nil {
			if pic, ok := opt.Picture(src); ok {
				formatted = true
				return profile.NewFigure(defaultPasteMDCodec.schema, pic, alt)
			}
		}
		return profile.NewParagraph(doc.TextItem(fallback, marks.Empty()))
	}
	for i, ch := range children {
		switch ch.Kind() {
		case profile.Paragraph:
			if parts, ok := splitParagraphStandaloneImages(ch); ok {
				ensureResolved(i, len(parts))
				for _, part := range parts {
					if part.img != nil {
						resolved = append(resolved, resolvePic(part.img.Source, part.img.Alt, part.raw))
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
			resolved = append(resolved, resolvePic(media, alt, "!["+alt+"]("+media+")"))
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
			rawTrim := strings.TrimSpace(rawImg)
			if altSp, dst, _, _, ok2 := matchMDStandaloneImage(0, rawTrim); ok2 {
				hasStandalone = true
				flushText()
				parts = append(parts, pastePart{
					img: &LocalPicture{Source: dst, Alt: strings.TrimSpace(rawTrim[altSp.start:altSp.end])},
					raw: rawTrim,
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
	if raw == "" || len(raw) > maxMarkdownPasteBytes || accept == nil || !strings.Contains(raw, "![") {
		return nil
	}
	nodes, _ := defaultMDCodec.parseSliceNodes([]byte(raw), raw, true)
	return collectLocalPicturesFromNodes(nodes, accept)
}

func collectLocalPicturesFromNodes(nodes []*doc.Node, accept func(path string) bool) []LocalPicture {
	var out []LocalPicture
	add := func(src, alt string) {
		if path, ok := localFile(src); ok && accept(path) {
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

// localFile returns the local filesystem path named by source when it refers to a local file.
func localFile(source string) (string, bool) { return localFileFor(source, runtime.GOOS) }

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
