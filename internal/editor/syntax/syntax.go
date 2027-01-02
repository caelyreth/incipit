// Package syntax is the single bidirectional syntax authority for Incipit Beta
// (Layer 5). It owns both the locked .in v1 format codec and the direct
// CommonMark/GFM minimal-diff codec, plus the read-only vocab.NotationSpec
// derived directly from those specs.
package syntax

import (
	"io"
	"slices"
	"strings"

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
	default:
		return "unknown"
	}
}

// Capabilities returns the default capability set for format, or 0 if unknown.
func (f FormatID) Capabilities() vocab.CapabilitySet {
	switch f {
	case FormatIn:
		return vocab.CapsIn
	case FormatMarkdown:
		return vocab.CapsMarkdown
	default:
		return 0
	}
}

// Ext returns the canonical file extension (including leading dot) for format,
// or "" if unknown.
func (f FormatID) Ext() string {
	switch f {
	case FormatIn:
		return ".in"
	case FormatMarkdown:
		return ".md"
	default:
		return ""
	}
}

// FormatForExt maps a file extension (including leading dot, case-insensitive)
// to its FormatID. It is the single authority for recognized plain-text extensions.
func FormatForExt(ext string) (FormatID, bool) {
	switch strings.ToLower(ext) {
	case ".in":
		return FormatIn, true
	case ".md", ".markdown", ".mdown", ".mkd":
		return FormatMarkdown, true
	default:
		return 0, false
	}
}

// CodecFor returns the default FileCodec singleton for format, or nil if unknown.
func CodecFor(format FormatID) FileCodec {
	switch format {
	case FormatIn:
		return defaultIncCodec
	case FormatMarkdown:
		return defaultMDCodec
	default:
		return nil
	}
}

// CodecWith returns a FileCodec for format configured with schema, caps, and
// optional features. When arguments match the format's defaults and no features
// are supplied, it returns the shared default singleton without allocating.
func CodecWith(format FormatID, schema *doc.Schema, caps vocab.CapabilitySet, features ...Feature) FileCodec {
	switch format {
	case FormatIn:
		if len(features) == 0 && (caps == 0 || caps == vocab.CapsIn) && (schema == nil || schema == defaultIncCodec.schema) {
			return defaultIncCodec
		}
		if schema == nil && caps != 0 && len(features) == 0 {
			schema = profile.SchemaFor(caps)
		}
		return NewIncCodecWithSchema(schema, caps, features...)
	case FormatMarkdown:
		if len(features) == 0 && (caps == 0 || caps == vocab.CapsMarkdown) && (schema == nil || schema == defaultMDCodec.schema) {
			return defaultMDCodec
		}
		if schema == nil && caps != 0 {
			schema = profile.SchemaFor(caps)
		}
		return NewMDCodecWithSchema(schema, caps)
	default:
		return nil
	}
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
	AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec
}

// KV is an ordered key-value header entry (used in /meta and slash-block headers).
type KV struct {
	Key   string
	Value string
}

// MetaHeader is the structured byte-0 metadata block of a document (.in /meta
// or .md YAML/TOML frontmatter), returned by FileCodec.ScanMeta and MetaScanner.Scan.
type MetaHeader struct {
	ID       string
	Title    string
	Created  string
	Updated  string
	Tags     []string
	Extra    []KV
	RawLines []string
	EndByte  int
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
	features []Feature
	blocks   map[string]*SlashBlockRule
	inlines  map[string]*InlineExtRule
}

// NewIncCodec constructs a locked .in v1 codec with optional custom Features.
func NewIncCodec(features ...Feature) *IncCodec {
	caps := vocab.CapsIn
	var bundles []profile.KindBundle
	var blocks map[string]*SlashBlockRule
	var inlines map[string]*InlineExtRule
	for _, f := range features {
		if f.Cap != 0 {
			caps = caps.With(f.Cap)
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
	return &IncCodec{
		caps:     caps,
		schema:   profile.SchemaFor(caps, bundles...),
		features: slices.Clone(features),
		blocks:   blocks,
		inlines:  inlines,
	}
}

// NewIncCodecWithSchema constructs an IncCodec backed by a caller-supplied schema.
func NewIncCodecWithSchema(schema *doc.Schema, caps vocab.CapabilitySet, features ...Feature) *IncCodec {
	c := NewIncCodec(features...)
	if schema != nil {
		c.schema = schema
	}
	if caps != 0 {
		c.caps = caps
	}
	return c
}

var defaultIncCodec = NewIncCodec()

func (*IncCodec) Format() FormatID                             { return FormatIn }
func (c *IncCodec) Capabilities() vocab.CapabilitySet          { return c.caps }
func (c *IncCodec) Schema() *doc.Schema                        { return c.schema }
func (c *IncCodec) Parse(src []byte) (*doc.Snapshot, error)    { return c.parse(src) }
func (c *IncCodec) ParseWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == c.schema {
		return c.parse(src)
	}
	tmp := *c
	tmp.schema = schema
	return tmp.parse(src)
}
func (c *IncCodec) Emit(w io.Writer, snap *doc.Snapshot) error { return c.emit(w, snap) }
func (c *IncCodec) EmitBytes(snap *doc.Snapshot) ([]byte, error) {
	return c.emitBytes(snap)
}
func (c *IncCodec) ScanMeta(src []byte) (*MetaHeader, bool) {
	var s MetaScanner
	return s.Scan(FormatIn, src)
}
func (c *IncCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatIn, caps, opts)
}

// --- Shared AST, Attr, Inline & Code-Span Helpers -----------------------

const ordDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func makeLinkAttrs(url, title string, style profile.LinkRefStyle, refLabel string) doc.Attrs {
	var fields [4]doc.Field
	n := 0
	if url != "" {
		fields[n] = doc.Field{Num: profile.FieldURL, Value: doc.Text(url)}
		n++
	}
	if title != "" {
		fields[n] = doc.Field{Num: profile.FieldTitle, Value: doc.Text(title)}
		n++
	}
	if style != profile.LinkInline {
		fields[n] = doc.Field{Num: profile.FieldRefStyle, Value: doc.Int(int64(style))}
		n++
	}
	if refLabel != "" {
		fields[n] = doc.Field{Num: profile.FieldRefLabel, Value: doc.Text(refLabel)}
		n++
	}
	if n == 0 {
		return doc.Attrs{}
	}
	return doc.MakeAttrs(fields[:n]...)
}

func spreadOrds(n int) []string {
	if n <= 0 {
		return nil
	}
	width, room := 1, len(ordDigits)
	for room <= n {
		width++
		room *= len(ordDigits)
	}
	keys := make([]string, n)
	step := max(room/(n+1), 1)
	buf := make([]byte, width)
	for i := range keys {
		v := step * (i + 1)
		for j := width - 1; j >= 0; j-- {
			buf[j] = ordDigits[v%len(ordDigits)]
			v /= len(ordDigits)
		}
		keys[i] = string(buf)
	}
	return keys
}

func assignChildOrds(nodes []*doc.Node) {
	if len(nodes) == 0 {
		return
	}
	ords := spreadOrds(len(nodes))
	for i, n := range nodes {
		nodes[i] = doc.NewNodeWithID(n.ID(), n.Kind(), n.Attrs(), ords[i], n.Slots()...)
	}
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

func writeRepeat(b *strings.Builder, ch byte, n int) {
	for range n {
		b.WriteByte(ch)
	}
}

func literalSlot(marks *doc.Interner, s string) doc.Slot {
	if s == "" {
		return doc.InlineSlot()
	}
	return doc.InlineSlot(doc.TextItem(s, marks.Empty()))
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

func writeCodeSpan(b *strings.Builder, s string, escapePipe bool) {
	if escapePipe {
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

func splitLF(s string) []string {
	if s == "" {
		return []string{""}
	}
	return strings.Split(s, "\n")
}

func splitLinesAny(s string) []string {
	return strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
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
				} else {
					i += run
				}
			} else {
				i++
			}
		case '[':
			depth++
			i++
		case ']':
			depth--
			i++
		default:
			i++
		}
	}
	if depth != 0 {
		return -1
	}
	return i
}

// appendLinkKids appends link child items to out, merging outer prose marks
// (when non-empty and kid is not CodeMark) and applying linkMark.
func appendLinkKids(out, kids []doc.Item, outer, empty *doc.MarkSet, linkMark doc.Mark) []doc.Item {
	for _, kid := range kids {
		if kid.Node != nil {
			out = append(out, kid)
			continue
		}
		ms := kid.Marks
		if ms == nil {
			ms = empty
		}
		if outer != empty && !ms.Has(profile.CodeMark) {
			for _, m := range outer.Marks() {
				ms = ms.With(m)
			}
		}
		out = append(out, doc.TextItem(kid.Text, ms.With(linkMark)))
	}
	return out
}

type tableColSpec struct {
	align profile.Align
	width int
	fit   bool
}

func tableColSpecsOf(n *doc.Node) []tableColSpec {
	v, ok := n.Attrs().Get(profile.FieldColumns)
	if !ok || v.Kind() != doc.ValueList {
		return nil
	}
	recs := v.Records()
	cols := make([]tableColSpec, len(recs))
	for i, rec := range recs {
		if a, ok := rec.Get(profile.FieldColumnAlign); ok {
			cols[i].align = profile.Align(a.Int())
		}
		if w, ok := rec.Get(profile.FieldColumnWidth); ok {
			cols[i].width = int(w.Int())
		}
		if f, ok := rec.Get(profile.FieldColumnFit); ok {
			cols[i].fit = f.Bool()
		}
	}
	return cols
}

func makeTableColRecs(cols []tableColSpec, numCols int) []doc.Attrs {
	numCols = max(numCols, 1)
	colRecs := make([]doc.Attrs, numCols)
	for i := range min(len(cols), numCols) {
		c := cols[i]
		var cf [3]doc.Field
		n := 0
		if c.align != profile.AlignStart {
			cf[n] = doc.Field{Num: profile.FieldColumnAlign, Value: doc.Int(int64(c.align))}
			n++
		}
		if c.width > 0 {
			cf[n] = doc.Field{Num: profile.FieldColumnWidth, Value: doc.Int(int64(c.width))}
			n++
		}
		if c.fit {
			cf[n] = doc.Field{Num: profile.FieldColumnFit, Value: doc.Bool(true)}
			n++
		}
		if n > 0 {
			colRecs[i] = doc.MakeAttrs(cf[:n]...)
		}
	}
	return colRecs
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
