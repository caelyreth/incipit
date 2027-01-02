// Package syntax is the single bidirectional syntax authority for Incipit Beta
// (Layer 5). It owns both the locked .in v1 format codec and the direct
// CommonMark/GFM minimal-diff codec, plus the read-only vocab.NotationSpec
// derived directly from those specs.
package syntax

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// FormatID identifies a plain-text document format backed by a FileCodec.
type FormatID uint8

const (
	FormatIn FormatID = iota + 1
	FormatMarkdown
)

func (f FormatID) String() string {
	switch f {
	case FormatIn:
		return "in"
	case FormatMarkdown:
		return "markdown"
	}
	return "unknown"
}

// Capabilities returns the default capability set for format, or 0 if unknown.
func (f FormatID) Capabilities() vocab.CapabilitySet {
	switch f {
	case FormatIn:
		return vocab.CapsIn
	case FormatMarkdown:
		return vocab.CapsMarkdown
	}
	return 0
}

// Ext returns the canonical file extension (including leading dot) for format,
// or "" if unknown.
func (f FormatID) Ext() string {
	switch f {
	case FormatIn:
		return ".in"
	case FormatMarkdown:
		return ".md"
	}
	return ""
}

// FormatForExt maps a file extension (including leading dot, case-insensitive)
// to its FormatID. It is the single authority for recognized plain-text extensions.
func FormatForExt(ext string) (FormatID, bool) {
	switch strings.ToLower(ext) {
	case ".in":
		return FormatIn, true
	case ".md", ".markdown", ".mdown", ".mkd":
		return FormatMarkdown, true
	}
	return 0, false
}

// CodecFor returns the default FileCodec singleton for format, or nil if unknown.
func CodecFor(format FormatID) FileCodec {
	switch format {
	case FormatIn:
		return defaultIncCodec
	case FormatMarkdown:
		return defaultMDCodec
	}
	return nil
}

// CodecWith returns a FileCodec for format configured with schema, caps, and
// optional features. When arguments match the format's defaults and no features
// are supplied, it returns the shared default singleton without allocating.
func CodecWith(format FormatID, schema *doc.Schema, caps vocab.CapabilitySet, features ...Feature) FileCodec {
	if schema == nil && caps != 0 && len(features) == 0 {
		if (format == FormatIn && caps != vocab.CapsIn) || (format == FormatMarkdown && caps != vocab.CapsMarkdown) {
			schema = profile.SchemaFor(caps)
		}
	}
	switch format {
	case FormatIn:
		if len(features) == 0 && (caps == 0 || caps == vocab.CapsIn) && (schema == nil || schema == defaultIncCodec.schema) {
			return defaultIncCodec
		}
		return newIncCodecWithSchema(schema, caps, features...)
	case FormatMarkdown:
		if len(features) == 0 && (caps == 0 || caps == vocab.CapsMarkdown) && (schema == nil || schema == defaultMDCodec.schema) {
			return defaultMDCodec
		}
		return newMDCodecWithSchema(schema, caps)
	}
	return nil
}

// NotationOptions customizes the vocab.NotationSpec projected from a FileCodec.
type NotationOptions struct {
	Underscores bool
	Hidden      bool
	BulletDot   bool
}

// FileCodec is a bidirectional plain-text format authority (IncCodec or MDCodec).
type FileCodec interface {
	Format() FormatID
	Capabilities() vocab.CapabilitySet
	Schema() *doc.Schema
	Parse(src []byte) (*doc.Snapshot, error)
	ParseWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error)
	Emit(w io.Writer, snap *doc.Snapshot) error
	EmitBytes(snap *doc.Snapshot) ([]byte, error)
	ScanMeta(src []byte) (*MetaHeader, bool)
	HasMetaHeaderPrefix(head []byte) bool
	IsMetaOnlyStub(raw []byte, endByte int) bool
	FormatMetaStub(title string, created, updated time.Time) []byte
	AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec
}

// SlashBlockRule registers a custom extensible "/<kind>" block in IncCodec.
type SlashBlockRule struct {
	Kind  string
	Parse func(args string, headers []KV, body string, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, error)
	Emit  func(n *doc.Node) (args string, headers []KV, body string, ok bool)
}

// InlineExtRule registers a custom extensible "/<kind>[text](args)" inline object in IncCodec.
type InlineExtRule struct {
	Kind  string
	Rich  bool
	Parse func(text, args string, rich []doc.Item, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, bool)
	Emit  func(n *doc.Node) (text, args string, rich []doc.Item, ok bool)
}

// Feature is a self-contained extensible .in construct bundle.
type Feature struct {
	ID        string
	Cap       vocab.CapabilitySet
	Bundle    profile.KindBundle
	IncBlock  *SlashBlockRule
	IncInline *InlineExtRule
}

// StyleToken variants stored in doc.Provenance.Style.Variant.
const (
	variantDefault       uint8 = 0
	variantHeadingATX    uint8 = 1
	variantHeadingSetext uint8 = 2
	variantCodeFenced    uint8 = 1
	variantCodeIndented  uint8 = 2
	variantQuoteCompact  uint8 = 1
	variantQuoteSlash    uint8 = 2
	variantListTight     uint8 = 1
	variantListLoose     uint8 = 2
)

// IncCodec is the locked .in v1 FileCodec.
type IncCodec struct {
	caps     vocab.CapabilitySet
	schema   *doc.Schema
	attrs    codecAttrCache
	features []Feature
	blocks   map[string]*SlashBlockRule
	inlines  map[string]*InlineExtRule
}

// NewIncCodec constructs a locked .in v1 codec with optional custom Features.
func NewIncCodec(features ...Feature) *IncCodec {
	return newIncCodecWithSchema(nil, 0, features...)
}

// newIncCodecWithSchema constructs an IncCodec backed by an optional caller-supplied schema.
func newIncCodecWithSchema(schema *doc.Schema, caps vocab.CapabilitySet, features ...Feature) *IncCodec {
	effCaps := vocab.CapsIn
	var bundles []profile.KindBundle
	var blocks map[string]*SlashBlockRule
	var inlines map[string]*InlineExtRule
	for _, f := range features {
		if f.Cap != 0 {
			effCaps = effCaps.With(f.Cap)
		}
		if f.Bundle.ID != "" {
			bundles = append(bundles, f.Bundle)
		}
		if f.IncBlock != nil && f.IncBlock.Kind != "" {
			if blocks == nil {
				blocks = map[string]*SlashBlockRule{}
			}
			blocks[f.IncBlock.Kind] = f.IncBlock
		}
		if f.IncInline != nil && f.IncInline.Kind != "" {
			if inlines == nil {
				inlines = map[string]*InlineExtRule{}
			}
			inlines[f.IncInline.Kind] = f.IncInline
		}
	}
	if caps != 0 {
		effCaps = caps
	}
	if schema == nil {
		schema = profile.SchemaFor(effCaps, bundles...)
	}
	return &IncCodec{
		caps:     effCaps,
		schema:   schema,
		attrs:    makeCodecAttrCache(schema),
		features: slices.Clone(features),
		blocks:   blocks,
		inlines:  inlines,
	}
}

var defaultIncCodec = NewIncCodec()

func (*IncCodec) Format() FormatID                          { return FormatIn }
func (c *IncCodec) Capabilities() vocab.CapabilitySet       { return c.caps }
func (c *IncCodec) Schema() *doc.Schema                     { return c.schema }
func (c *IncCodec) Parse(src []byte) (*doc.Snapshot, error) { return c.parse(src) }
func (c *IncCodec) ParseWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == c.schema {
		return c.parse(src)
	}
	tmp := *c
	tmp.schema = schema
	tmp.attrs = makeCodecAttrCache(schema)
	return tmp.parse(src)
}
func (c *IncCodec) Emit(w io.Writer, snap *doc.Snapshot) error {
	e, untouched, ok := c.emitPrepared(snap)
	return writePreparedEmit(w, e, releaseInEmitter, untouched, ok)
}
func (c *IncCodec) EmitBytes(snap *doc.Snapshot) ([]byte, error) {
	e, untouched, ok := c.emitPrepared(snap)
	return bytesPreparedEmit(e, releaseInEmitter, untouched, ok)
}
func (c *IncCodec) ScanMeta(src []byte) (*MetaHeader, bool) {
	if !c.caps.Has(vocab.CapMeta) {
		return nil, false
	}
	var s MetaScanner
	return s.Scan(FormatIn, src)
}
func (*IncCodec) HasMetaHeaderPrefix(head []byte) bool { return HasMetaHeaderPrefix(FormatIn, head) }
func (*IncCodec) IsMetaOnlyStub(raw []byte, endByte int) bool {
	return IsMetaOnlyStub(FormatIn, raw, endByte)
}
func (*IncCodec) FormatMetaStub(title string, created, updated time.Time) []byte {
	return FormatMetaStub(FormatIn, title, created, updated)
}
func (c *IncCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatIn, caps, opts)
}

// MDCodec is the direct CommonMark/GFM minimal-diff FileCodec.
type MDCodec struct {
	caps   vocab.CapabilitySet
	schema *doc.Schema
	attrs  codecAttrCache
}

// NewMDCodec constructs a default CommonMark/GFM codec.
func NewMDCodec() *MDCodec {
	return newMDCodecWithSchema(nil, vocab.CapsMarkdown)
}

func newMDCodecWithSchema(schema *doc.Schema, caps vocab.CapabilitySet) *MDCodec {
	if caps == 0 {
		caps = vocab.CapsMarkdown
	}
	if schema == nil {
		schema = profile.SchemaFor(caps)
	}
	return &MDCodec{caps: caps, schema: schema, attrs: makeCodecAttrCache(schema)}
}

var defaultMDCodec = NewMDCodec()

func (*MDCodec) Format() FormatID                          { return FormatMarkdown }
func (c *MDCodec) Capabilities() vocab.CapabilitySet       { return c.caps }
func (c *MDCodec) Schema() *doc.Schema                     { return c.schema }
func (c *MDCodec) Parse(src []byte) (*doc.Snapshot, error) { return c.parse(src, false) }
func (c *MDCodec) ParseWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == c.schema {
		return c.parse(src, false)
	}
	tmp := MDCodec{
		caps:   c.caps,
		schema: schema,
		attrs:  makeCodecAttrCache(schema),
	}
	return tmp.parse(src, false)
}
func (c *MDCodec) Emit(w io.Writer, snap *doc.Snapshot) error {
	e, untouched, ok := c.emitPrepared(snap)
	return writePreparedEmit(w, e, releaseMDEmitter, untouched, ok)
}
func (c *MDCodec) EmitBytes(snap *doc.Snapshot) ([]byte, error) {
	e, untouched, ok := c.emitPrepared(snap)
	return bytesPreparedEmit(e, releaseMDEmitter, untouched, ok)
}
func (c *MDCodec) ScanMeta(src []byte) (*MetaHeader, bool) {
	if !c.caps.Has(vocab.CapFrontmatter) {
		return nil, false
	}
	var s MetaScanner
	return s.Scan(FormatMarkdown, src)
}
func (*MDCodec) HasMetaHeaderPrefix(head []byte) bool {
	return HasMetaHeaderPrefix(FormatMarkdown, head)
}
func (*MDCodec) IsMetaOnlyStub(raw []byte, endByte int) bool {
	return IsMetaOnlyStub(FormatMarkdown, raw, endByte)
}
func (*MDCodec) FormatMetaStub(title string, created, updated time.Time) []byte {
	return FormatMetaStub(FormatMarkdown, title, created, updated)
}
func (c *MDCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatMarkdown, caps, opts)
}

type preparedEmitter[T any] interface {
	*T
	emittedBytes() []byte
}

func writePreparedEmit[T any, E preparedEmitter[T]](w io.Writer, e E, release func(E), untouched []byte, ok bool) error {
	if !ok {
		return nil
	}
	if e == nil {
		_, err := w.Write(untouched)
		return err
	}
	defer release(e)
	bs := e.emittedBytes()
	if len(bs) == 0 {
		return nil
	}
	_, err := w.Write(bs)
	return err
}

func bytesPreparedEmit[T any, E preparedEmitter[T]](e E, release func(E), untouched []byte, ok bool) ([]byte, error) {
	if !ok {
		return nil, nil
	}
	if e == nil {
		return bytes.Clone(untouched), nil
	}
	defer release(e)
	bs := e.emittedBytes()
	if len(bs) == 0 {
		return nil, nil
	}
	return bytes.Clone(bs), nil
}

// --- Shared Canonical Attr Cache ----------------------------------------

type codecAttrCache struct {
	para, divider, quote, codeEmpty doc.Attrs
	math                            [2]doc.Attrs // DialectTeX, DialectTypst
	formula                         [2]doc.Attrs // DialectTeX, DialectTypst
	list                            [2]doc.Attrs // Bullet, Ordered (start=1)
	tableHeader, tableNoHeader      doc.Attrs
	opaqueRef, rawFM, rawRefdef     doc.Attrs
	rawHTML, extRawHTML, extRawMD   doc.Attrs
	extFn, delimUnder               doc.Attrs
	heading                         [7]doc.Attrs // levels 1..6
	item                            [3]doc.Attrs // NoTask, TaskOpen, TaskDone
	colAlign                        [3]doc.Attrs // AlignStart, AlignCenter, AlignEnd
}

func makeCodecAttrCache(schema *doc.Schema) codecAttrCache {
	canon := func(k doc.Kind, fs ...doc.Field) doc.Attrs {
		if len(fs) == 0 {
			return schema.Canonical(k, doc.Attrs{})
		}
		return schema.Canonical(k, doc.MakeAttrs(fs...))
	}
	fInt := func(n uint16, v int) doc.Field { return doc.Field{Num: n, Value: doc.Int(int64(v))} }
	fTxt := func(n uint16, v string) doc.Field { return doc.Field{Num: n, Value: doc.Text(v)} }
	c := codecAttrCache{
		para:          canon(profile.Paragraph),
		divider:       canon(profile.Divider),
		quote:         canon(profile.Quote),
		codeEmpty:     canon(profile.Code),
		tableHeader:   canon(profile.Table, doc.Field{Num: profile.FieldHeader, Value: doc.Bool(true)}),
		tableNoHeader: canon(profile.Table, doc.Field{Num: profile.FieldHeader, Value: doc.Bool(false)}),
		opaqueRef:     canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "ref")),
		rawFM:         canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "frontmatter")),
		rawRefdef:     canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "refdef")),
		rawHTML:       canon(profile.OpaqueBlock, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldInfo, "html")),
		extRawHTML:    canon(profile.ExtInline, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldArgs, "html")),
		extRawMD:      canon(profile.ExtInline, fTxt(profile.FieldFlavor, "raw"), fTxt(profile.FieldArgs, "md")),
		extFn:         canon(profile.ExtInline, fTxt(profile.FieldFlavor, "fn")),
		delimUnder:    doc.MakeAttrs(doc.Field{Num: profile.FieldDelim, Value: doc.Int('_')}),
	}
	for d := profile.DialectTeX; d <= profile.DialectTypst; d++ {
		c.math[d] = canon(profile.Math, fInt(profile.FieldDialect, int(d)))
		c.formula[d] = canon(profile.Formula, fInt(profile.FieldDialect, int(d)))
	}
	for st := profile.Bullet; st <= profile.Ordered; st++ {
		c.list[st] = canon(profile.List, fInt(profile.FieldListStyle, int(st)), fInt(profile.FieldListStart, 1))
	}
	for lv := 1; lv <= 6; lv++ {
		c.heading[lv] = canon(profile.Heading, fInt(profile.FieldLevel, lv))
	}
	for t := profile.NoTask; t <= profile.TaskDone; t++ {
		c.item[t] = canon(profile.Item, fInt(profile.FieldTask, int(t)))
	}
	c.colAlign[profile.AlignCenter] = doc.MakeAttrs(fInt(profile.FieldColumnAlign, int(profile.AlignCenter)))
	c.colAlign[profile.AlignEnd] = doc.MakeAttrs(fInt(profile.FieldColumnAlign, int(profile.AlignEnd)))
	return c
}

func (c *codecAttrCache) headingAttr(b *doc.Builder, schema *doc.Schema, lv int) doc.Attrs {
	if lv >= 1 && lv <= 6 {
		return c.heading[lv]
	}
	return b.Attrs(schema, profile.Heading, doc.Field{Num: profile.FieldLevel, Value: doc.Int(int64(lv))})
}

func (c *codecAttrCache) itemAttr(b *doc.Builder, schema *doc.Schema, task profile.Task) doc.Attrs {
	if task >= profile.NoTask && task <= profile.TaskDone {
		return c.item[task]
	}
	return b.Attrs(schema, profile.Item, doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(task))})
}

func (c *codecAttrCache) mathAttr(b *doc.Builder, schema *doc.Schema, d profile.MathDialect) doc.Attrs {
	if d <= profile.DialectTypst {
		return c.math[d]
	}
	return b.Attrs(schema, profile.Math, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})
}

func (c *codecAttrCache) formulaAttr(b *doc.Builder, schema *doc.Schema, d profile.MathDialect) doc.Attrs {
	if d <= profile.DialectTypst {
		return c.formula[d]
	}
	return b.Attrs(schema, profile.Formula, doc.Field{Num: profile.FieldDialect, Value: doc.Int(int64(d))})
}

func (c *codecAttrCache) listAttr(b *doc.Builder, schema *doc.Schema, style profile.ListStyle, start int) doc.Attrs {
	if start == 1 && style <= profile.Ordered {
		return c.list[style]
	}
	return b.Attrs(schema, profile.List,
		doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(style))},
		doc.Field{Num: profile.FieldListStart, Value: doc.Int(int64(start))},
	)
}

// --- Shared Pool, Buffer, AST, Attr, Inline & Table Helpers -------------

// byteBuf is a minimal, inline-friendly append buffer shared by inEmitter and mdEmitter.
type byteBuf []byte

func (b *byteBuf) WriteByte(c byte) error            { *b = append(*b, c); return nil }
func (b *byteBuf) WriteString(s string) (int, error) { *b = append(*b, s...); return len(s), nil }
func (b *byteBuf) Write(p []byte) (int, error)       { *b = append(*b, p...); return len(p), nil }
func (b *byteBuf) Reset()                            { *b = (*b)[:0] }
func (b *byteBuf) Len() int                          { return len(*b) }
func (b *byteBuf) Bytes() []byte                     { return *b }
func (b *byteBuf) String() string                    { return string(*b) }
func (b *byteBuf) Grow(n int) {
	if cap(*b)-len(*b) < n {
		nb := make([]byte, len(*b), max(2*cap(*b), len(*b)+n))
		copy(nb, *b)
		*b = nb
	}
}

func resetSlice[T any](s []T, maxCap int) []T {
	if cap(s) > maxCap {
		return nil
	}
	return s[:0]
}

func clearResetSlice[T any](s []T, maxCap int) []T {
	if cap(s) > maxCap {
		return nil
	}
	clear(s[:cap(s)])
	return s[:0]
}

func ensureZeroSlice[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	s = s[:n]
	clear(s)
	return s
}

func resetMap[K comparable, V any](m map[K]V, maxLen int) map[K]V {
	if len(m) > maxLen {
		return nil
	}
	clear(m)
	return m
}

func internCodeMark(marks *doc.Interner, dst **doc.MarkSet) *doc.MarkSet {
	if *dst == nil {
		var m [1]doc.Mark
		m[0] = doc.Mark{Kind: profile.CodeMark}
		*dst = marks.Intern(m[:])
	}
	return *dst
}

func nodeSliceCap(buf []*doc.Node, n int) []*doc.Node {
	if n > cap(buf) {
		return make([]*doc.Node, 0, n)
	}
	return buf[:0]
}

func buildInlineSlotFromItems(b *doc.Builder, empty *doc.MarkSet, items []doc.Item) doc.Slot {
	if len(items) == 0 {
		return b.TextSlot("", empty)
	}
	if len(items) == 1 && items[0].Node == nil {
		return b.TextSlot(items[0].Text, items[0].Marks)
	}
	return b.InlineSlot(items)
}

type backtickFailCache struct {
	mask uint64
	big  map[int]bool
}

func (c *backtickFailCache) findClosing(s string, from, run int) int {
	return findClosingBackticksCached(c, s, from, run)
}

func findClosingBackticksCached[S byteSeq](c *backtickFailCache, s S, from, run int) int {
	if (run < 64 && c.mask&(uint64(1)<<run) != 0) || (run >= 64 && c.big[run]) {
		return -1
	}
	end := findClosingBackticks(s, from, run)
	if end < 0 {
		if run < 64 {
			c.mask |= uint64(1) << run
		} else {
			if c.big == nil {
				c.big = map[int]bool{}
			}
			c.big[run] = true
		}
	}
	return end
}

func mergeOuterMarks(ms, outer, empty *doc.MarkSet) *doc.MarkSet {
	if ms == nil {
		ms = empty
	}
	if outer != empty && !ms.Has(profile.CodeMark) {
		for _, m := range outer.Marks() {
			ms = ms.With(m)
		}
	}
	return ms
}

func buildLinkAttrs(b *doc.Builder, url, title string, style profile.LinkRefStyle, refLabel string) doc.Attrs {
	var fields [4]doc.Field
	n := 0
	if url != "" {
		fields[n], n = doc.Field{Num: profile.FieldURL, Value: doc.Text(url)}, n+1
	}
	if title != "" {
		fields[n], n = doc.Field{Num: profile.FieldTitle, Value: doc.Text(title)}, n+1
	}
	if style != profile.LinkInline {
		fields[n], n = doc.Field{Num: profile.FieldRefStyle, Value: doc.Int(int64(style))}, n+1
	}
	if refLabel != "" {
		fields[n], n = doc.Field{Num: profile.FieldRefLabel, Value: doc.Text(refLabel)}, n+1
	}
	if n == 0 {
		return doc.Attrs{}
	}
	if b != nil {
		return b.MakeAttrs(fields[:n]...)
	}
	return doc.MakeAttrs(fields[:n]...)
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

func finishBlockSlot(b *doc.Builder, kids []*doc.Node) doc.Slot {
	b.AssignOrds(kids)
	return b.BlockSlot(kids)
}

func opaqueInlineRaw(n *doc.Node) string {
	if raw := attrText(n, profile.FieldRaw); raw != "" {
		return raw
	}
	if n.NumSlots() > 0 {
		return n.Slot(0).Content().Text()
	}
	return ""
}

func readInlineItemsInto(dst []doc.Item, in *doc.Inline) []doc.Item {
	dst = dst[:0]
	if in == nil || in.Len() == 0 {
		return nil
	}
	in.Each(func(_ int, it doc.Item) bool {
		dst = append(dst, it)
		return true
	})
	return dst
}

func docItemsOf(in *doc.Inline) []doc.Item { return readInlineItemsInto(nil, in) }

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

func coalesceDocItems(items []doc.Item) []doc.Item {
	if len(items) == 0 {
		return nil
	}
	out := make([]doc.Item, 0, len(items))
	for _, it := range items {
		if it.Node == nil && it.Text == "" {
			continue
		}
		if n := len(out); n > 0 && it.Node == nil && out[n-1].Node == nil && out[n-1].Marks == it.Marks {
			out[n-1].Text += it.Text
			continue
		}
		out = append(out, it)
	}
	return out
}

func writeRepeat(b *byteBuf, ch byte, n int) {
	for range n {
		b.WriteByte(ch)
	}
}

func hasNonSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			return true
		}
	}
	return false
}

func hasTextItem(items []doc.Item) bool {
	for _, k := range items {
		if k.Node == nil && k.Text != "" {
			return true
		}
	}
	return false
}

func stripCodeSpanPad(s string) string {
	if len(s) >= 2 && s[0] == ' ' && s[len(s)-1] == ' ' && hasNonSpace(s) {
		return s[1 : len(s)-1]
	}
	return s
}

func writeCodeSpan(b *byteBuf, s string, escapePipe bool) {
	if escapePipe && strings.IndexByte(s, '|') >= 0 {
		s = strings.ReplaceAll(s, "|", `\|`)
	}
	n := maxCharRun(s, '`') + 1
	writeRepeat(b, '`', n)
	pad := len(s) > 0 && (s[0] == '`' || s[len(s)-1] == '`' || (len(s) >= 2 && s[0] == ' ' && s[len(s)-1] == ' ' && hasNonSpace(s)))
	if pad {
		b.WriteByte(' ')
	}
	b.WriteString(s)
	if pad {
		b.WriteByte(' ')
	}
	writeRepeat(b, '`', n)
}

func isValidInIdent[S byteSeq](s S, minLen, maxLen int, mask uint8) bool {
	if len(s) < minLen || len(s) > maxLen || !isLowerAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if inCharTable[s[i]]&mask == 0 {
			return false
		}
	}
	return true
}

func appendMDIndentPrefix(origPrefix string, cols int) string {
	if origPrefix == "" {
		return spacesOf(cols)
	}
	if strings.IndexByte(origPrefix, '>') < 0 {
		return spacesOf(len(origPrefix) + cols)
	}
	return origPrefix + spacesOf(cols)
}

func nextLineBytes(src []byte, pos int) (line []byte, contentEnd, lineEnd, nextPos int) {
	lineEnd = pos + findNewline(src[pos:])
	contentEnd = lineEnd
	if contentEnd > pos && src[contentEnd-1] == '\r' {
		contentEnd--
	}
	return src[pos:contentEnd], contentEnd, lineEnd, min(lineEnd+1, len(src))
}

// scanBracketSpan finds the matching ']' for '[' at s[start], respecting escapes
// and (when skipCode is true) inline backtick spans. Returns the index after ']', or -1.
func scanBracketSpan[S byteSeq](s S, start int, skipCode bool) int {
	depth, i, n := 1, start+1, len(s)
	for i < n && depth > 0 {
		switch s[i] {
		case '\\':
			i = min(i+2, n)
		case '`':
			if skipCode {
				run := countRun(s, i, '`')
				if ce := findClosingBackticks(s, i+run, run); ce >= 0 {
					i = ce + run
					continue
				}
				i += run
				continue
			}
			i++
		case '[':
			depth, i = depth+1, i+1
		case ']':
			depth, i = depth-1, i+1
		default:
			i++
		}
	}
	if depth != 0 {
		return -1
	}
	return i
}

type tableColSpec struct {
	align profile.Align
	width int
	fit   bool
}

func tableColSpecOf(rec doc.Attrs) tableColSpec {
	var c tableColSpec
	if rec.Len() == 0 {
		return c
	}
	if a, ok := rec.Get(profile.FieldColumnAlign); ok {
		c.align = profile.Align(a.Int())
	}
	if w, ok := rec.Get(profile.FieldColumnWidth); ok {
		c.width = int(w.Int())
	}
	if f, ok := rec.Get(profile.FieldColumnFit); ok {
		c.fit = f.Bool()
	}
	return c
}

func appendTableColRecs(b *doc.Builder, dst []doc.Attrs, cols []tableColSpec, numCols int) []doc.Attrs {
	numCols = max(numCols, 1)
	for i := range numCols {
		var rec doc.Attrs
		if i < len(cols) {
			c := cols[i]
			var cf [3]doc.Field
			n := 0
			if c.align != profile.AlignStart {
				cf[n], n = doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(c.align))}, n+1
			}
			if c.width > 0 {
				cf[n], n = doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(int64(c.width))}, n+1
			}
			if c.fit {
				cf[n], n = doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)}, n+1
			}
			if n > 0 {
				rec = b.MakeAttrs(cf[:n]...)
			}
		}
		dst = append(dst, rec)
	}
	return dst
}

// skipTableProtected advances past '\\', backtick code spans, and inline '$...$'
// inside a table row. Returns the new index and true if s[i] was handled.
func skipTableProtected[S byteSeq](s S, i int) (int, bool) {
	switch s[i] {
	case '\\':
		return min(i+2, len(s)), true
	case '`':
		run := countRun(s, i, '`')
		if end := findClosingBackticks(s, i+run, run); end >= 0 {
			return end + run, true
		}
		return i + run, true
	case '$':
		if run := countRun(s, i, '$'); run > 1 {
			return i + run, true
		}
		if end, _, ok := findClosingDollar(s, i); ok {
			return end + 1, true
		}
		return i + 1, true
	}
	return i, false
}
