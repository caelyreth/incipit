// Package profile is the product's document profile: its node and mark
// kinds with their slots, fields and validity, their notation, highlight
// groups and the roles they provide. Generic code never imports it; the
// composition root hands it to the framework as a vocab.Profile, and
// kind-aware policies name its kinds.
package profile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Node kinds. Values are persisted in notebook storage and must stay invariant.
const (
	Page         doc.Kind = 1
	Paragraph    doc.Kind = 2
	Heading      doc.Kind = 3
	Quote        doc.Kind = 4
	List         doc.Kind = 5
	Item         doc.Kind = 6
	Code         doc.Kind = 7
	Math         doc.Kind = 8
	Divider      doc.Kind = 9
	Figure       doc.Kind = 10
	Table        doc.Kind = 11
	Row          doc.Kind = 12
	Cell         doc.Kind = 13
	Formula      doc.Kind = 14
	OpaqueBlock  doc.Kind = 15
	Meta         doc.Kind = 16
	OpaqueInline doc.Kind = 17
	ExtInline    doc.Kind = 18
	Comment      doc.Kind = 19
)

// Mark kinds. Values are persisted in notebook storage and must stay invariant.
// Emphasis and strong are independent: bold italic is the set {strong, emphasis}.
const (
	Emphasis doc.MarkKind = 1
	Strong   doc.MarkKind = 2
	CodeMark doc.MarkKind = 3
	Strike   doc.MarkKind = 4
	Link     doc.MarkKind = 5
)

// MarkKinds are every mark kind, in kind order.
var MarkKinds = []doc.MarkKind{Emphasis, Strong, CodeMark, Strike}

// Field numbers. They are persisted, so they never change meaning.
const (
	FieldLevel = 1 // heading

	FieldListStyle = 1 // list
	FieldListStart = 2

	FieldTask = 1 // item

	FieldInfo = 1 // code

	FieldDialect = 1 // math, formula

	FieldMedia  = 1 // figure: its picture's media id
	FieldWidth  = 2 // the picture's size in pixels
	FieldAlign  = 3
	FieldHeight = 4
	FieldSpan   = 5 // the share of the column it takes, in thousandths

	FieldColumns = 1 // table
	FieldHeader  = 2

	FieldColumnAlign = 1 // a table column record
	FieldColumnWidth = 2 // in DIPs; 0 sets it from its text
	FieldColumnFit   = 3 // its text kept on one line

	FieldFlavor = 2 // opaque block/inline, ext inline, comment

	FieldMetaEntries = 1 // meta: list of key/value records
	FieldMetaKey     = 1 // a meta entry record's key
	FieldMetaValue   = 2 // a meta entry record's value

	FieldRaw  = 3 // opaque inline raw tag text
	FieldArgs = 3 // ext inline argument string

	FieldAuthor = 1 // comment author

	FieldURL      = 1 // link mark
	FieldTitle    = 2
	FieldRefStyle = 3
	FieldRefLabel = 4

	FieldDelim = 1 // emphasis, strong delimiter ('*' or '_') when CapUnderscoreEmphasis is enabled

	// FieldAnchor is the optional stable block anchor attribute (#id) on flow
	// blocks when CapBlockAnchors is enabled. Numbered above kind-specific fields.
	FieldAnchor = 10
)

// LinkRefStyle is how a Link mark is serialized in Markdown. Values are persisted.
type LinkRefStyle int64

const (
	LinkInline       LinkRefStyle = 0
	LinkRefFull      LinkRefStyle = 1
	LinkRefCollapsed LinkRefStyle = 2
	LinkRefShortcut  LinkRefStyle = 3
	LinkAutolink     LinkRefStyle = 4
)

// ListStyle is a list's style. Values are persisted.
type ListStyle int64

const (
	Bullet  ListStyle = 0
	Ordered ListStyle = 1
)

// Task is an item's task state. Values are persisted.
type Task int64

const (
	NoTask   Task = 0
	TaskOpen Task = 1
	TaskDone Task = 2
)

// MathDialect is the input syntax of a formula or math block. Values are persisted.
type MathDialect int64

const (
	DialectTeX   MathDialect = 0
	DialectTypst MathDialect = 1
)

// Label is the short dialect label shown on open formula controls.
func (d MathDialect) Label() string {
	if d == DialectTypst {
		return "Typst"
	}
	return "TeX"
}

// Align is a figure's or a column's alignment. Values are persisted.
type Align int64

const (
	AlignStart  Align = 0
	AlignCenter Align = 1
	AlignEnd    Align = 2
)

func intIn(lo, hi int64) func(doc.Value) bool {
	return func(v doc.Value) bool { return v.Kind() == doc.ValueInt && v.Int() >= lo && v.Int() <= hi }
}

func isText(v doc.Value) bool { return v.Kind() == doc.ValueText }
func isBool(v doc.Value) bool { return v.Kind() == doc.ValueBool }

func columnFieldKnown(num uint16) bool {
	return num == FieldColumnAlign || num == FieldColumnWidth || num == FieldColumnFit
}

func columnsValid(v doc.Value) bool {
	if v.Kind() != doc.ValueList || v.Len() == 0 {
		return false
	}
	for _, column := range v.Records() {
		for _, f := range column.Fields() {
			switch f.Num {
			case FieldColumnAlign:
				if !intIn(0, 2)(f.Value) {
					return false
				}
			case FieldColumnWidth:
				if !intIn(0, 1<<16)(f.Value) {
					return false
				}
			case FieldColumnFit:
				if !isBool(f.Value) {
					return false
				}
			default:
				if f.Value.Kind() != doc.ValueRaw {
					return false
				}
			}
		}
	}
	return true
}

func metaEntryFieldKnown(num uint16) bool {
	return num == FieldMetaKey || num == FieldMetaValue
}

func metaEntriesValid(v doc.Value) bool {
	if v.Kind() != doc.ValueList {
		return false
	}
	for _, entry := range v.Records() {
		for _, f := range entry.Fields() {
			switch f.Num {
			case FieldMetaKey, FieldMetaValue:
				if !isText(f.Value) {
					return false
				}
			default:
				if f.Value.Kind() != doc.ValueRaw {
					return false
				}
			}
		}
	}
	return true
}

func isDelim(v doc.Value) bool {
	return v.Kind() == doc.ValueInt && (v.Int() == '*' || v.Int() == '_')
}

// RoleProvider supplies role declarations and implementations for custom
// extension kinds registered through a KindBundle.
type RoleProvider interface {
	Roles(k doc.Kind) []vocab.RoleID
	Role(r doc.Reader, n *doc.Node, role vocab.RoleID) (any, bool)
}

// KindBundle registers additional node and mark kinds (plus optional roles)
// into a dynamically compiled profile schema without editing lower layers.
type KindBundle struct {
	ID          string
	Cap         vocab.CapabilitySet
	Kinds       []doc.KindSpec
	Marks       []doc.MarkSpec
	FlowKinds   []doc.Kind
	InlineKinds []doc.Kind
	Roles       RoleProvider
}

func only(kind doc.Kind) func(doc.Kind) bool { return func(k doc.Kind) bool { return k == kind } }

func activeBundles(caps vocab.CapabilitySet, bundles []KindBundle) []KindBundle {
	if len(bundles) == 0 {
		return nil
	}
	var out []KindBundle
	for _, b := range bundles {
		if b.Cap == 0 || caps.Has(b.Cap) {
			out = append(out, b)
		}
	}
	return out
}

func buildSchema(caps vocab.CapabilitySet, bundles []KindBundle) *doc.Schema {
	active := activeBundles(caps, bundles)

	hasOpaqueBlock := caps.HasAny(vocab.CapOpaqueHTML | vocab.CapRefLinks | vocab.CapFrontmatter | vocab.CapExtBlocks)
	hasMeta := caps.Has(vocab.CapMeta)
	hasOpaqueInline := caps.Has(vocab.CapOpaqueHTML)
	hasExtInline := caps.Has(vocab.CapInlineExt)
	hasComment := caps.Has(vocab.CapWritingOnly)
	hasLink := caps.HasAny(vocab.CapGFM | vocab.CapRefLinks)
	hasAnchors := caps.Has(vocab.CapBlockAnchors)
	hasDelim := caps.Has(vocab.CapUnderscoreEmphasis)

	var extraFlow, extraInline []doc.Kind
	for _, b := range active {
		extraFlow = append(extraFlow, b.FlowKinds...)
		extraInline = append(extraInline, b.InlineKinds...)
	}

	flowBlocks := func(k doc.Kind) bool {
		switch k {
		case Paragraph, Heading, Quote, List, Code, Math, Divider, Figure, Table:
			return true
		case OpaqueBlock:
			return hasOpaqueBlock
		case Comment:
			return hasComment
		}
		return slices.Contains(extraFlow, k)
	}
	pageBlocks := func(k doc.Kind) bool {
		return flowBlocks(k) || (hasMeta && k == Meta)
	}
	inlineObjects := func(k doc.Kind) bool {
		switch k {
		case Formula:
			return true
		case OpaqueInline:
			return hasOpaqueInline
		case ExtInline:
			return hasExtInline
		}
		return slices.Contains(extraInline, k)
	}
	richMarks := func(m doc.MarkKind) bool {
		if m == Link {
			return hasLink
		}
		return true
	}
	richSlot := func(name string, lines bool) doc.SlotSpec {
		return doc.SlotSpec{Name: name, Marks: richMarks, Accepts: inlineObjects, Lines: lines}
	}

	dialectMax := int64(DialectTeX)
	if caps.Has(vocab.CapMathTypst) {
		dialectMax = int64(DialectTypst)
	}

	anchorField := doc.FieldSpec{Num: FieldAnchor, Name: "anchor", Default: doc.Text(""), Valid: isText}
	withAnchor := func(fields ...doc.FieldSpec) []doc.FieldSpec {
		if hasAnchors {
			return append(fields, anchorField)
		}
		return fields
	}

	specs := []doc.KindSpec{
		{Kind: Page, Name: "page", Placement: doc.PlaceRoot,
			Slots: []doc.SlotSpec{{Name: "blocks", Blocks: true, Accepts: pageBlocks}}},
		{Kind: Paragraph, Name: "paragraph", Placement: doc.PlaceBlock, Plain: true,
			Slots:  []doc.SlotSpec{richSlot("text", true)},
			Fields: withAnchor()},
		{Kind: Heading, Name: "heading", Placement: doc.PlaceBlock,
			Slots:  []doc.SlotSpec{richSlot("text", false)},
			Fields: withAnchor(doc.FieldSpec{Num: FieldLevel, Name: "level", Default: doc.Int(1), Valid: intIn(1, 6)})},
		{Kind: Quote, Name: "quote", Placement: doc.PlaceBlock,
			Slots:  []doc.SlotSpec{{Name: "body", Blocks: true, Accepts: flowBlocks}},
			Fields: withAnchor()},
		{Kind: List, Name: "list", Placement: doc.PlaceBlock,
			Slots: []doc.SlotSpec{{Name: "items", Blocks: true, Accepts: only(Item)}},
			Fields: withAnchor(
				doc.FieldSpec{Num: FieldListStyle, Name: "style", Default: doc.Int(int64(Bullet)), Valid: intIn(0, 1)},
				doc.FieldSpec{Num: FieldListStart, Name: "start", Default: doc.Int(1), Valid: intIn(0, 1<<31)},
			)},
		{Kind: Item, Name: "item", Placement: doc.PlaceBlock,
			Slots:  []doc.SlotSpec{richSlot("head", true), {Name: "body", Blocks: true, Accepts: flowBlocks}},
			Fields: withAnchor(doc.FieldSpec{Num: FieldTask, Name: "task", Default: doc.Int(int64(NoTask)), Valid: intIn(0, 2)})},
		{Kind: Code, Name: "code", Placement: doc.PlaceBlock,
			Slots:  []doc.SlotSpec{{Name: "text", Literal: true, Lines: true}},
			Fields: withAnchor(doc.FieldSpec{Num: FieldInfo, Name: "info", Default: doc.Text(""), Valid: isText})},
		{Kind: Math, Name: "math", Placement: doc.PlaceBlock, Object: true,
			Slots:  []doc.SlotSpec{{Name: "source", Literal: true, Lines: true}},
			Fields: withAnchor(doc.FieldSpec{Num: FieldDialect, Name: "dialect", Default: doc.Int(int64(DialectTeX)), Valid: intIn(0, dialectMax)})},
		{Kind: Divider, Name: "divider", Placement: doc.PlaceBlock, Object: true,
			Fields: withAnchor()},
		{Kind: Figure, Name: "figure", Placement: doc.PlaceBlock, Object: true,
			Slots: []doc.SlotSpec{richSlot("caption", false)},
			Fields: withAnchor(
				doc.FieldSpec{Num: FieldMedia, Name: "media", Default: doc.Text(""), Valid: isText},
				doc.FieldSpec{Num: FieldWidth, Name: "width", Default: doc.Int(0), Valid: intIn(0, 1<<16)},
				doc.FieldSpec{Num: FieldAlign, Name: "align", Default: doc.Int(int64(AlignCenter)), Valid: intIn(0, 2)},
				doc.FieldSpec{Num: FieldHeight, Name: "height", Default: doc.Int(0), Valid: intIn(0, 1<<16)},
				doc.FieldSpec{Num: FieldSpan, Name: "span", Default: doc.Int(0), Valid: intIn(0, SpanFull)},
			)},
		{Kind: Table, Name: "table", Placement: doc.PlaceBlock, Object: true,
			Slots: []doc.SlotSpec{{Name: "rows", Blocks: true, Accepts: only(Row)}},
			Fields: withAnchor(
				doc.FieldSpec{Num: FieldColumns, Name: "columns", Default: doc.List(), Valid: columnsValid, NestedFields: columnFieldKnown},
				doc.FieldSpec{Num: FieldHeader, Name: "header", Default: doc.Bool(true), Valid: isBool},
			),
			Check: checkTable},
		{Kind: Row, Name: "row", Placement: doc.PlaceBlock,
			Slots: []doc.SlotSpec{{Name: "cells", Blocks: true, Accepts: only(Cell)}}},
		{Kind: Cell, Name: "cell", Placement: doc.PlaceBlock,
			Slots: []doc.SlotSpec{richSlot("text", true)}},
		{Kind: Formula, Name: "formula", Placement: doc.PlaceInline, Object: true,
			Slots:  []doc.SlotSpec{{Name: "source", Literal: true}},
			Fields: []doc.FieldSpec{{Num: FieldDialect, Name: "dialect", Default: doc.Int(int64(DialectTeX)), Valid: intIn(0, dialectMax)}}},
	}

	if hasOpaqueBlock {
		specs = append(specs, doc.KindSpec{
			Kind: OpaqueBlock, Name: "opaque_block", Placement: doc.PlaceBlock, Object: true,
			Slots: []doc.SlotSpec{{Name: "raw", Literal: true, Lines: true}},
			Fields: withAnchor(
				doc.FieldSpec{Num: FieldInfo, Name: "info", Default: doc.Text(""), Valid: isText},
				doc.FieldSpec{Num: FieldFlavor, Name: "flavor", Default: doc.Text(""), Valid: isText},
			),
		})
	}
	if hasMeta {
		specs = append(specs, doc.KindSpec{
			Kind: Meta, Name: "meta", Placement: doc.PlaceBlock, Object: true,
			Fields: []doc.FieldSpec{
				{Num: FieldMetaEntries, Name: "entries", Default: doc.List(), Valid: metaEntriesValid, NestedFields: metaEntryFieldKnown},
			},
		})
	}
	if hasOpaqueInline {
		specs = append(specs, doc.KindSpec{
			Kind: OpaqueInline, Name: "opaque_inline", Placement: doc.PlaceInline, Object: true,
			Slots: []doc.SlotSpec{{Name: "raw", Literal: true}},
			Fields: []doc.FieldSpec{
				{Num: FieldFlavor, Name: "flavor", Default: doc.Text(""), Valid: isText},
				{Num: FieldRaw, Name: "raw", Default: doc.Text(""), Valid: isText},
			},
		})
	}
	if hasExtInline {
		specs = append(specs, doc.KindSpec{
			Kind: ExtInline, Name: "ext_inline", Placement: doc.PlaceInline, Object: true,
			Slots: []doc.SlotSpec{richSlot("text", false)},
			Fields: []doc.FieldSpec{
				{Num: FieldFlavor, Name: "flavor", Default: doc.Text(""), Valid: isText},
				{Num: FieldArgs, Name: "args", Default: doc.Text(""), Valid: isText},
			},
		})
	}
	if hasComment {
		specs = append(specs, doc.KindSpec{
			Kind: Comment, Name: "comment", Placement: doc.PlaceBlock,
			Slots: []doc.SlotSpec{{Name: "body", Blocks: true, Accepts: flowBlocks}},
			Fields: withAnchor(
				doc.FieldSpec{Num: FieldAuthor, Name: "author", Default: doc.Text(""), Valid: isText},
				doc.FieldSpec{Num: FieldFlavor, Name: "flavor", Default: doc.Text(""), Valid: isText},
			),
		})
	}

	var delimFields []doc.FieldSpec
	if hasDelim {
		delimFields = []doc.FieldSpec{{Num: FieldDelim, Name: "delim", Default: doc.Int('*'), Valid: isDelim}}
	}
	marks := []doc.MarkSpec{
		{Kind: Emphasis, Name: "emphasis", Fields: delimFields},
		{Kind: Strong, Name: "strong", Fields: delimFields},
		{Kind: CodeMark, Name: "code", Bounded: true, Literal: true, Excludes: func(k doc.MarkKind) bool { return k != Link }},
		{Kind: Strike, Name: "strike"},
	}
	if hasLink {
		marks = append(marks, doc.MarkSpec{
			Kind: Link, Name: "link",
			Fields: []doc.FieldSpec{
				{Num: FieldURL, Name: "url", Default: doc.Text(""), Valid: isText},
				{Num: FieldTitle, Name: "title", Default: doc.Text(""), Valid: isText},
				{Num: FieldRefStyle, Name: "ref_style", Default: doc.Int(int64(LinkInline)), Valid: intIn(0, 4)},
				{Num: FieldRefLabel, Name: "ref_label", Default: doc.Text(""), Valid: isText},
			},
		})
	}

	for _, b := range active {
		for _, k := range b.Kinds {
			ks := k
			if hasAnchors && slices.Contains(b.FlowKinds, ks.Kind) {
				hasField := false
				for _, f := range ks.Fields {
					if f.Num == FieldAnchor {
						hasField = true
						break
					}
				}
				if !hasField {
					ks.Fields = append(slices.Clone(ks.Fields), anchorField)
				}
			}
			specs = append(specs, ks)
		}
		marks = append(marks, b.Marks...)
	}

	s, err := doc.NewSchema(Page, specs, marks)
	if err != nil {
		panic(err)
	}
	return s
}

// checkTable holds every row to as many cells as the table has columns.
func checkTable(n *doc.Node) error {
	columns, _ := n.Attrs().Get(FieldColumns)
	for _, row := range n.Slot(0).Children() {
		if got := row.Slot(0).Len(); got != columns.Len() {
			return fmt.Errorf("a row has %d cells for %d columns", got, columns.Len())
		}
	}
	return nil
}

type schemaCacheKey struct {
	caps      vocab.CapabilitySet
	bundleSig string
}

var (
	schemaCacheMu sync.RWMutex
	schemaCache   = map[schemaCacheKey]*doc.Schema{}
)

func bundleSignature(bundles []KindBundle) (string, bool) {
	if len(bundles) == 0 {
		return "", true
	}
	var sb strings.Builder
	for i, b := range bundles {
		if b.ID == "" {
			return "", false
		}
		if i > 0 {
			sb.WriteByte(';')
		}
		sb.WriteString(b.ID)
		sb.WriteByte(':')
		sb.WriteString(strconv.FormatUint(uint64(b.Cap), 16))
		for _, k := range b.Kinds {
			sb.WriteByte(',')
			sb.WriteString(strconv.Itoa(int(k.Kind)))
		}
		for _, m := range b.Marks {
			sb.WriteByte('.')
			sb.WriteString(strconv.Itoa(int(m.Kind)))
		}
	}
	return sb.String(), true
}

// SchemaFor returns the compiled document schema for caps and optional
// extension KindBundles, cached by (caps, bundleSig).
func SchemaFor(caps vocab.CapabilitySet, bundles ...KindBundle) *doc.Schema {
	sig, cacheable := bundleSignature(bundles)
	if cacheable {
		key := schemaCacheKey{caps: caps, bundleSig: sig}
		schemaCacheMu.RLock()
		if s, ok := schemaCache[key]; ok {
			schemaCacheMu.RUnlock()
			return s
		}
		schemaCacheMu.RUnlock()

		s := buildSchema(caps, bundles)
		schemaCacheMu.Lock()
		if existing, ok := schemaCache[key]; ok {
			schemaCacheMu.Unlock()
			return existing
		}
		schemaCache[key] = s
		schemaCacheMu.Unlock()
		return s
	}
	return buildSchema(caps, bundles)
}

// Schema is the full product document schema (all built-in capabilities enabled).
func Schema() *doc.Schema { return SchemaFor(vocab.CapsAll) }

// HeadingLevel is a heading's level.
func HeadingLevel(n *doc.Node) int { return int(Schema().Attr(n, FieldLevel).Int()) }

// ListStyleOf is a list's style.
func ListStyleOf(n *doc.Node) ListStyle { return ListStyle(Schema().Attr(n, FieldListStyle).Int()) }

// ListStart is an ordered list's first number.
func ListStart(n *doc.Node) int { return int(Schema().Attr(n, FieldListStart).Int()) }

// TaskOf is an item's task state.
func TaskOf(n *doc.Node) Task { return Task(Schema().Attr(n, FieldTask).Int()) }

// MathDialectOf is a formula or math block's input dialect.
func MathDialectOf(n *doc.Node) MathDialect {
	if n == nil {
		return DialectTeX
	}
	return MathDialect(Schema().Attr(n, FieldDialect).Int())
}

// MathDialectAttrs returns the node attributes for dialect.
func MathDialectAttrs(d MathDialect) doc.Attrs {
	if d == DialectTypst {
		return doc.MakeAttrs(doc.Field{Num: FieldDialect, Value: doc.Int(int64(DialectTypst))})
	}
	return doc.Attrs{}
}

// EmptyPageWithSchema is a page holding one empty paragraph built against
// schema (falling back to Schema() when nil). Its node ids come from seed's
// stream, so the same seed builds the same page.
func EmptyPageWithSchema(schema *doc.Schema, root doc.ID, seed uint64, marks *doc.Interner) (*doc.Snapshot, error) {
	if schema == nil {
		schema = Schema()
	}
	bare, err := doc.NewSnapshot(schema, marks, doc.NewNodeWithID(root, Page, doc.Attrs{}, "", doc.BlockSlot()), seed)
	if err != nil {
		return nil, err
	}
	tx := bare.Begin(doc.Origin{Class: doc.OriginCommand})
	if err := tx.Apply(doc.Insert{Parent: root, Nodes: []*doc.Node{NewParagraph()}}); err != nil {
		return nil, err
	}
	return tx.Commit()
}

// EmptyPage is a page holding one empty paragraph. Its node ids come from
// seed's stream, so the same seed builds the same page.
func EmptyPage(root doc.ID, seed uint64, marks *doc.Interner) (*doc.Snapshot, error) {
	return EmptyPageWithSchema(Schema(), root, seed, marks)
}

// NewParagraph is an empty paragraph to insert.
func NewParagraph(items ...doc.Item) *doc.Node {
	return doc.NewNode(Paragraph, doc.Attrs{}, doc.InlineSlot(items...))
}

// CodeInfo is a code block's info string.
func CodeInfo(n *doc.Node) string {
	return Schema().Attr(n, FieldInfo).Text()
}

// CodeLanguage is the language a code block's info string names: its
// first word, lower-cased.
func CodeLanguage(info string) string {
	lang, _, _ := strings.Cut(strings.TrimSpace(info), " ")
	return strings.ToLower(lang)
}

// ValidInfo reports text a code block's info string may take: one line,
// and no backtick, which would end its fence.
func ValidInfo(text string) bool {
	for _, r := range text {
		if r == '`' || r < ' ' || r == 0x7f {
			return false
		}
	}
	return true
}
