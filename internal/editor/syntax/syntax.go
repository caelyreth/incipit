// Package syntax is the single bidirectional syntax authority for Incipit Beta
// (Layer 5). It owns both the locked .in v1 format codec and the direct
// CommonMark/GFM minimal-diff codec, plus the read-only vocab.NotationSpec
// derived directly from those specs.
package syntax

import (
	"bytes"
	"io"
	"slices"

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
