package syntax

import (
	"strconv"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Shared syntax spelling constants owned by Layer 5 (syntax) as the single
// authority for live typing, ghost notation, and serialization.
const (
	QuoteSpelling       vocab.Spelling = ">"
	HeadingMarker       vocab.Spelling = "#"
	TaskOpenSpelling    vocab.Spelling = "[ ]"
	TaskDoneSpelling    vocab.Spelling = "[x]"
	TaskDoneAltSpelling vocab.Spelling = "[X]"
	FenceSpelling       vocab.Spelling = "```"
	FormulaSpelling     vocab.Spelling = "$"
	MathSpelling        vocab.Spelling = "$$"
	DividerSpelling     vocab.Spelling = "---"
	RuleChars                          = "-*_"
)

var (
	BulletSpellings   = []vocab.Spelling{"-", "*", "+"}
	OrderedDelimiters = []byte{'.', ')'}

	// IncSpec and MDSpec are the default bidirectional codec authorities from
	// which vocab.NotationSpec views are projected via AsNotation.
	IncSpec = defaultIncCodec
	MDSpec  = defaultMDCodec
)

// DefaultNotation returns the default Markdown vocab.NotationSpec for opts.
func DefaultNotation(opts NotationOptions) vocab.NotationSpec {
	return MDSpec.AsNotation(vocab.CapsAll, opts)
}

// ParseOrdered reads an ordered list marker such as "12." and returns its number.
func ParseOrdered(s string) (int, bool) {
	if len(s) < 2 || s[len(s)-1] != '.' {
		return 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	return n, err == nil && n >= 0
}

// TableRow reads a Markdown pipe-table row such as "| a | b |" as its cells'
// texts; nil when line is not a pipe-table row. An escaped pipe "\|" stays text.
func TableRow(line string) []string {
	t := strings.TrimSpace(line)
	if len(t) < 2 || t[0] != '|' || t[len(t)-1] != '|' || strings.HasSuffix(t, `\|`) {
		return nil
	}
	var cells []string
	var b strings.Builder
	for i := 1; i < len(t); i++ {
		switch {
		case t[i] == '\\' && i+1 < len(t) && t[i+1] == '|':
			b.WriteByte('|')
			i++
		case t[i] == '|':
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(t[i])
		}
	}
	return cells
}

// TableAligns reads a Markdown pipe-table delimiter row ("| --- | :-: | --: |")
// as column alignments; false when line is not a valid delimiter row.
func TableAligns(line string) ([]profile.Align, bool) {
	cells := TableRow(line)
	if cells == nil {
		return nil, false
	}
	aligns := make([]profile.Align, len(cells))
	for i, c := range cells {
		dashes := strings.Trim(c, ":")
		if dashes == "" || strings.Trim(dashes, "-") != "" {
			return nil, false
		}
		switch left, right := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":"); {
		case left && right:
			aligns[i] = profile.AlignCenter
		case right:
			aligns[i] = profile.AlignEnd
		}
	}
	return aligns, true
}

// CodeFence computes the opening and closing fence ghost spellings for a code
// block with body and info, sizing the fence dynamically so it matches Emit
// 1:1 whenever body contains delimiter runs. prefixLen is the grapheme count
// of the opening fence delimiter before info.
func CodeFence(body, info string, delim byte, minLen int) (open, close vocab.Spelling, prefixLen int) {
	if delim != '~' {
		delim = '`'
	}
	if minLen < 3 {
		minLen = 3
	}
	fenceLen := max(minLen, maxCharRun(body, delim)+1)
	fence := strings.Repeat(string(delim), fenceLen)
	return vocab.Spelling(fence + info + "\n"), vocab.Spelling("\n" + fence), fenceLen
}

// CodeSpanDelim computes the dynamic backtick delimiter matching Emit 1:1 for
// an inline code span holding text.
func CodeSpanDelim(text string) vocab.Spelling {
	n := maxCharRun(text, '`') + 1
	if n <= 1 {
		return "`"
	}
	return vocab.Spelling(strings.Repeat("`", n))
}

// MarkerSpelling formats a semantic profile.Marker into its Markdown ghost
// spelling with its trailing separator ("## ", "- ", "3. ", "- [ ] ", or
// "```<info>\n").
func MarkerSpelling(m profile.Marker) vocab.Spelling {
	switch m.Kind {
	case profile.Heading:
		return vocab.Spelling(strings.Repeat(string(HeadingMarker), m.Level) + " ")
	case profile.Code:
		return FenceSpelling + vocab.Spelling(m.Info) + "\n"
	}
	s := BulletSpellings[0]
	if m.Style == profile.Ordered {
		s = vocab.Spelling(strconv.Itoa(m.Ordinal) + ".")
	}
	switch m.Task {
	case profile.TaskOpen:
		s += " " + TaskOpenSpelling
	case profile.TaskDone:
		s += " " + TaskDoneSpelling
	}
	return s + " "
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
	// Innermost-first ordering: where two marks start or end at one offset
	// with equal runs, the inner mark's sign stands nearer its text.
	spelledMarkOrder = []doc.MarkKind{profile.CodeMark, profile.Strike, profile.Emphasis, profile.Strong}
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
		level := min(max(profile.HeadingLevel(node), 1), 6)
		ch := string(HeadingMarker)
		if n.format == FormatIn {
			ch = "="
		}
		return vocab.Spelling(strings.Repeat(ch, level) + " "), "", true

	case profile.Code:
		info := profile.CodeInfo(node)
		body := node.Text()
		if n.format == FormatIn {
			slashLen := literalFenceWidth(body)
			slashes := strings.Repeat("/", slashLen)
			if info != "" {
				return vocab.Spelling(slashes + "code " + info + "\n"), vocab.Spelling("\n" + slashes), true
			}
			return vocab.Spelling(slashes + "code\n"), vocab.Spelling("\n" + slashes), true
		}
		delim := byte('`')
		minLen := 3
		if snap, isSnap := r.(*doc.Snapshot); isSnap {
			if prov, has := snap.Provenance(node.ID()); has {
				if prov.Style.Delim == '~' && n.caps.Has(vocab.CapTildeFence) {
					delim = '~'
				}
				if int(prov.Style.FenceLen) > minLen {
					minLen = int(prov.Style.FenceLen)
				}
			}
		}
		open, close, _ = CodeFence(body, info, delim, minLen)
		return open, close, true

	case profile.Item:
		m, has := profile.MarkerOf(r, node)
		if !has {
			return "", "", false
		}
		if n.format == FormatIn {
			if m.Style == profile.Bullet {
				switch m.Task {
				case profile.TaskOpen:
					return "-- ", "", true
				case profile.TaskDone:
					return "-+ ", "", true
				default:
					return "- ", "", true
				}
			}
			switch m.Task {
			case profile.TaskOpen:
				return "+- ", "", true
			case profile.TaskDone:
				return "++ ", "", true
			default:
				return "+ ", "", true
			}
		}
		return MarkerSpelling(m), "", true
	}
	return "", "", false
}

func (n *notationSpec) InlineTriggerTable() *[256]uint8 { return &n.trigger }
