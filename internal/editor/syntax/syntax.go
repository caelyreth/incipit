// Package syntax is the single bidirectional syntax authority for Incipit Beta
// (Layer 5). It owns both the locked .in v1 format codec and the direct
// CommonMark/GFM minimal-diff codec, plus the read-only vocab.NotationSpec
// derived directly from those specs.
package syntax

import (
	"bytes"
	"io"
	"slices"
	"strconv"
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

// String returns the canonical short format name ("in" or "markdown").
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
	Parse(src []byte) (*doc.Snapshot, error)
	Emit(w io.Writer, snap *doc.Snapshot) error
	AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec
}

// KV is an ordered key-value header entry (used in /meta and slash-block headers).
type KV struct {
	Key   string
	Value string
}

// MetaHeader is the structured byte-0 /meta block of a .in document, returned
// by ParseMetaOnly and ParseBlocksOnly for fast cold library indexing.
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

// BlockSpan records the byte bounds and kind of one top-level block from
// ParseBlocksOnly without parsing inline runs.
type BlockSpan struct {
	Kind      doc.Kind
	Tag       string
	StartByte int
	EndByte   int
}

// BlockIndex holds the byte-0 /meta header and top-level block spans of a file.
type BlockIndex struct {
	Meta   *MetaHeader
	Blocks []BlockSpan
}

// SlashBlockRule registers a custom extensible "/<kind>" block in IncCodec
// without editing doc, vocab, policy, present, or engine.
type SlashBlockRule struct {
	Kind  string
	Parse func(args string, headers []KV, body string, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, error)
	Emit  func(n *doc.Node) (args string, headers []KV, body string, ok bool)
}

// InlineExtRule registers a custom extensible "/<kind>[text](args)" inline
// object in IncCodec.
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
	variantDefault uint8 = 0

	// Heading variants.
	variantHeadingATX    uint8 = 1
	variantHeadingSetext uint8 = 2

	// Code variants.
	variantCodeFenced   uint8 = 1
	variantCodeIndented uint8 = 2

	// Quote variants.
	variantQuoteCompact uint8 = 1
	variantQuoteSlash   uint8 = 2

	// List variants.
	variantListTight uint8 = 1
	variantListLoose uint8 = 2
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
// Passing zero features uses profile.SchemaFor(vocab.CapsIn).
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

// NewIncCodecWithSchema constructs an IncCodec backed by a caller-supplied schema
// (for example, profile.Schema() with CapsAll during incremental migration).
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

// Format returns FormatIn.
func (*IncCodec) Format() FormatID { return FormatIn }

// Capabilities returns the capability set for this codec.
func (c *IncCodec) Capabilities() vocab.CapabilitySet { return c.caps }

// Schema returns the doc.Schema used by this codec.
func (c *IncCodec) Schema() *doc.Schema { return c.schema }

// Parse parses .in v1 bytes into a validated *doc.Snapshot with detached provenance.
func (c *IncCodec) Parse(src []byte) (*doc.Snapshot, error) {
	return c.parse(src)
}

// Emit writes a *doc.Snapshot as .in v1 bytes, preserving untouched Provenance.Raw
// verbatim and emitting canonical .in v1 for dirty/synthesized nodes.
func (c *IncCodec) Emit(w io.Writer, snap *doc.Snapshot) error {
	return c.emit(w, snap)
}

// AsNotation projects a read-only vocab.NotationSpec from this codec's rules.
func (c *IncCodec) AsNotation(caps vocab.CapabilitySet, opts NotationOptions) vocab.NotationSpec {
	if caps == 0 {
		caps = c.caps
	}
	return newNotationSpec(FormatIn, caps, opts)
}

// ParseIn parses .in v1 bytes using the default CapsIn codec.
func ParseIn(src []byte) (*doc.Snapshot, error) { return defaultIncCodec.Parse(src) }

// ParseInWith parses .in v1 bytes using a caller-supplied schema.
func ParseInWith(src []byte, schema *doc.Schema) (*doc.Snapshot, error) {
	if schema == nil || schema == defaultIncCodec.schema {
		return defaultIncCodec.Parse(src)
	}
	return NewIncCodecWithSchema(schema, vocab.CapsIn).Parse(src)
}

// EmitIn writes snap as .in v1 bytes to w using the default CapsIn codec.
func EmitIn(w io.Writer, snap *doc.Snapshot) error { return defaultIncCodec.Emit(w, snap) }

// EmitInBytes returns snap serialized as .in v1 bytes using the default CapsIn codec.
func EmitInBytes(snap *doc.Snapshot) ([]byte, error) {
	var buf bytes.Buffer
	if err := defaultIncCodec.Emit(&buf, snap); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	return buf.Bytes(), nil
}

// --- Shared Order Key Generation ----------------------------------------

const ordDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// makeLinkAttrs builds canonical Link mark attrs (omitting zero defaults).
func makeLinkAttrs(url, title string, style profile.LinkRefStyle, refLabel string) doc.Attrs {
	var fields []doc.Field
	if url != "" {
		fields = append(fields, doc.Field{Num: profile.FieldURL, Value: doc.Text(url)})
	}
	if title != "" {
		fields = append(fields, doc.Field{Num: profile.FieldTitle, Value: doc.Text(title)})
	}
	if style != profile.LinkInline {
		fields = append(fields, doc.Field{Num: profile.FieldRefStyle, Value: doc.Int(int64(style))})
	}
	if refLabel != "" {
		fields = append(fields, doc.Field{Num: profile.FieldRefLabel, Value: doc.Text(refLabel)})
	}
	if len(fields) == 0 {
		return doc.Attrs{}
	}
	return doc.MakeAttrs(fields...)
}

// spreadOrds generates n evenly spaced, strictly increasing base-62 order keys
// compatible with doc.Snapshot validation and subsequent fractional inserts.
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
	step := room / (n + 1)
	if step == 0 {
		step = 1
	}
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

// --- Read-Only NotationSpec Projection ----------------------------------

type notationSpec struct {
	format  FormatID
	caps    vocab.CapabilitySet
	opts    NotationOptions
	trigger [256]uint8
}

var (
	inEmSpellings     = []vocab.Spelling{"*"}
	inStrongSpellings = []vocab.Spelling{"**"}
	mdEmSpellings     = []vocab.Spelling{"*", "_"}
	mdStrongSpellings = []vocab.Spelling{"**", "__"}
	codeSpellings     = []vocab.Spelling{"`"}
	inStrikeSpellings = []vocab.Spelling{"++"}
	mdStrikeSpellings = []vocab.Spelling{"~~"}
	spelledMarkOrder  = []doc.MarkKind{profile.CodeMark, profile.Emphasis, profile.Strong, profile.Strike}
)

func newNotationSpec(format FormatID, caps vocab.CapabilitySet, opts NotationOptions) *notationSpec {
	ns := &notationSpec{format: format, caps: caps, opts: opts}
	ns.trigger['\\'] = 1
	ns.trigger['`'] = 2
	ns.trigger['$'] = 3
	ns.trigger['*'] = 4
	ns.trigger['['] = 5
	ns.trigger['#'] = 6
	if format == FormatIn {
		ns.trigger['+'] = 7
		ns.trigger['/'] = 8
	} else {
		ns.trigger['~'] = 7
		if caps.Has(vocab.CapUnderscoreEmphasis) {
			ns.trigger['_'] = 4
		}
		if caps.Has(vocab.CapOpaqueHTML) {
			ns.trigger['<'] = 8
		}
	}
	return ns
}

func (n *notationSpec) Capabilities() vocab.CapabilitySet { return n.caps }

func (n *notationSpec) MarkSpellings(k doc.MarkKind) []vocab.Spelling {
	switch k {
	case profile.Emphasis:
		if n.caps.Has(vocab.CapUnderscoreEmphasis) {
			return mdEmSpellings
		}
		return inEmSpellings
	case profile.Strong:
		if n.caps.Has(vocab.CapUnderscoreEmphasis) {
			return mdStrongSpellings
		}
		return inStrongSpellings
	case profile.CodeMark:
		return codeSpellings
	case profile.Strike:
		if n.format == FormatIn {
			return inStrikeSpellings
		}
		return mdStrikeSpellings
	}
	return nil
}

func (n *notationSpec) MarkDelims(m doc.Mark) (open, close vocab.Spelling) {
	sps := n.MarkSpellings(m.Kind)
	if len(sps) == 0 {
		return "", ""
	}
	sp := sps[0]
	if len(sps) > 1 {
		if v, ok := m.Attrs.Get(profile.FieldDelim); ok && v.Kind() == doc.ValueInt && v.Int() == '_' {
			sp = sps[1]
		} else if n.opts.Underscores {
			sp = sps[1]
		}
	}
	return sp, sp
}

func (n *notationSpec) MarkOfSpelling(s vocab.Spelling) (doc.MarkKind, bool) {
	switch s {
	case "*":
		return profile.Emphasis, true
	case "**":
		return profile.Strong, true
	case "_":
		if n.caps.Has(vocab.CapUnderscoreEmphasis) {
			return profile.Emphasis, true
		}
	case "__":
		if n.caps.Has(vocab.CapUnderscoreEmphasis) {
			return profile.Strong, true
		}
	case "`":
		return profile.CodeMark, true
	case "++":
		if n.format == FormatIn {
			return profile.Strike, true
		}
	case "~~":
		if n.format != FormatIn {
			return profile.Strike, true
		}
	}
	return 0, false
}

func (n *notationSpec) MarkStep(k doc.MarkKind, dir vocab.Direction) (doc.MarkKind, bool) {
	switch k {
	case profile.Emphasis:
		if dir == vocab.Forward {
			return profile.Strong, true
		}
		return 0, true
	case profile.Strong:
		if dir == vocab.Backward {
			return profile.Emphasis, true
		}
		return 0, false
	case profile.CodeMark, profile.Strike:
		if dir == vocab.Backward {
			return 0, true
		}
		return 0, false
	}
	return 0, false
}

func (n *notationSpec) SpelledMarks() []doc.MarkKind { return spelledMarkOrder }

func (n *notationSpec) BlockMarker(r doc.Reader, node *doc.Node) (open, close vocab.Spelling, ok bool) {
	if node == nil {
		return "", "", false
	}
	switch node.Kind() {
	case profile.Heading:
		level := 1
		if v, has := node.Attrs().Get(profile.FieldLevel); has {
			level = int(v.Int())
		}
		level = min(max(level, 1), 6)
		ch := "#"
		if n.format == FormatIn {
			ch = "="
		}
		return vocab.Spelling(strings.Repeat(ch, level) + " "), "", true

	case profile.Code:
		info := ""
		if v, has := node.Attrs().Get(profile.FieldInfo); has {
			info = v.Text()
		}
		if n.format == FormatIn {
			if info != "" {
				return vocab.Spelling("/code " + info + "\n"), "/", true
			}
			return "/code\n", "/", true
		}
		return vocab.Spelling("```" + info + "\n"), "```", true

	case profile.Item:
		parent, _, has := r.Parent(node.ID())
		if !has {
			return "", "", false
		}
		list, has := r.Node(parent)
		if !has || list.Kind() != profile.List {
			return "", "", false
		}
		style := profile.Bullet
		if v, has := list.Attrs().Get(profile.FieldListStyle); has {
			style = profile.ListStyle(v.Int())
		}
		task := profile.NoTask
		if v, has := node.Attrs().Get(profile.FieldTask); has {
			task = profile.Task(v.Int())
		}
		if n.format == FormatIn {
			if style == profile.Bullet {
				switch task {
				case profile.TaskOpen:
					return "-- ", "", true
				case profile.TaskDone:
					return "-+ ", "", true
				default:
					return "- ", "", true
				}
			}
			switch task {
			case profile.TaskOpen:
				return "+- ", "", true
			case profile.TaskDone:
				return "++ ", "", true
			default:
				return "+ ", "", true
			}
		}
		// Markdown list marker.
		if style == profile.Bullet {
			switch task {
			case profile.TaskOpen:
				return "- [ ] ", "", true
			case profile.TaskDone:
				return "- [x] ", "", true
			default:
				return "- ", "", true
			}
		}
		start := 1
		if v, has := list.Attrs().Get(profile.FieldListStart); has {
			start = int(v.Int())
		}
		idx := 0
		for i, c := range list.Slot(0).Children() {
			if c.ID() == node.ID() {
				idx = i
				break
			}
		}
		prefix := strconv.Itoa(start+idx) + ". "
		switch task {
		case profile.TaskOpen:
			return vocab.Spelling(prefix + "[ ] "), "", true
		case profile.TaskDone:
			return vocab.Spelling(prefix + "[x] "), "", true
		default:
			return vocab.Spelling(prefix), "", true
		}
	}
	return "", "", false
}

func (n *notationSpec) InlineTriggerTable() *[256]uint8 { return &n.trigger }
