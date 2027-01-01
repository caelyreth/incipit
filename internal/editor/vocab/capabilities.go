package vocab

import "github.com/caelyreth/incipit/internal/editor/doc"

// CapabilitySet is a compact, comparable bitmask of document and syntax
// capabilities enabled for a compiled editor bundle.
type CapabilitySet uint64

const (
	// Shared base capabilities (enabled in both .in and .md).
	CapProse   CapabilitySet = 1 << iota // paragraphs, headings, quotes, lists, code, divider, figures, emphasis/strong/code marks
	CapGFM                               // pipe tables, task items, strikethrough, links
	CapMathTeX                           // TeX inline formulas and display math blocks
	CapTags                              // inline #tags

	// .in-only capabilities (enabled in .in, disabled in .md).
	CapMeta         // byte-0 /meta block
	CapFigureLayout // figure width/height/align/span layout attributes
	CapTableLayout  // table column width/fit/headerless layout attributes
	CapMathTypst    // Typst math dialect
	CapBlockAnchors // stable block anchor (#id) attributes on flow blocks
	CapWritingOnly  // /comment writing-only blocks
	CapInlineExt    // extensible /<kind>[text](args) inline objects
	CapExtBlocks    // extensible /<kind> blocks and unknown opaque .in blocks

	// .md-compatibility capabilities (enabled in .md, disabled in .in).
	CapSetextHeading      // Setext (===/---) headings
	CapIndentedCode       // 4-space indented code blocks
	CapTildeFence         // ~~~ fenced code blocks
	CapUnderscoreEmphasis // _em_ / __strong__ preserving FieldDelim
	CapRefLinks           // reference links [text][ref] and link reference definitions
	CapOpaqueHTML         // raw HTML blocks (CM §4.6) and flanking inline HTML
	CapFrontmatter        // byte-0 YAML/TOML frontmatter
	CapLooseSyntax        // */+/) list markers, tightness, lazy continuations, CRLF preservation
)

// Capability presets.
const (
	CapBase     = CapProse | CapGFM | CapMathTeX | CapTags
	CapInOnly   = CapMeta | CapFigureLayout | CapTableLayout | CapMathTypst | CapBlockAnchors | CapWritingOnly | CapInlineExt | CapExtBlocks
	CapMDCompat = CapSetextHeading | CapIndentedCode | CapTildeFence | CapUnderscoreEmphasis | CapRefLinks | CapOpaqueHTML | CapFrontmatter | CapLooseSyntax

	CapsIn       = CapBase | CapInOnly
	CapsMarkdown = CapBase | CapMDCompat
	CapsAll      = CapsIn | CapsMarkdown
)

// Has reports whether every capability bit in want is enabled in c.
func (c CapabilitySet) Has(want CapabilitySet) bool { return (c & want) == want }

// HasAny reports whether at least one capability bit in anyOf is enabled in c.
func (c CapabilitySet) HasAny(anyOf CapabilitySet) bool { return (c & anyOf) != 0 }

// With returns c with every bit in add enabled.
func (c CapabilitySet) With(add CapabilitySet) CapabilitySet { return c | add }

// Without returns c with every bit in rem cleared.
func (c CapabilitySet) Without(rem CapabilitySet) CapabilitySet { return c &^ rem }

// NotationSpec is the narrow read-only notation view exported by a syntax
// codec (Layer 5) and consumed by notation/syntax policies and presentation
// without importing the syntax or profile packages.
type NotationSpec interface {
	// Capabilities returns the capability set this notation spec was compiled for.
	Capabilities() CapabilitySet
	// MarkSpellings returns the active spellings for mark kind k, canonical first.
	MarkSpellings(k doc.MarkKind) []Spelling
	// MarkDelims returns the opening and closing delimiters for a concrete mark.
	MarkDelims(m doc.Mark) (open, close Spelling)
	// MarkOfSpelling resolves a delimiter spelling to its mark kind.
	MarkOfSpelling(s Spelling) (doc.MarkKind, bool)
	// MarkStep steps a mark kind one level in dir (for example Emphasis <-> Strong).
	MarkStep(k doc.MarkKind, dir Direction) (doc.MarkKind, bool)
	// SpelledMarks returns the mark kinds notation spells, innermost first.
	SpelledMarks() []doc.MarkKind
	// BlockMarker returns the opening and optional closing ghost spelling for block n.
	BlockMarker(r doc.Reader, n *doc.Node) (open, close Spelling, ok bool)
	// InlineTriggerTable returns the compiled 256-byte trigger LUT (0 = plain prose)
	// for fused single-pass inline line scanning, or nil if unused.
	InlineTriggerTable() *[256]uint8
}
