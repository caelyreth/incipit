package syntax

import (
	"strconv"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Shared syntax spelling constants owned by Layer 5 (syntax).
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
	IncSpec           = defaultIncCodec
	MDSpec            = defaultMDCodec
)

func DefaultNotation(opts NotationOptions) vocab.NotationSpec {
	return MDSpec.AsNotation(vocab.CapsAll, opts)
}

func ParseOrdered(s string) (int, bool) {
	if len(s) < 2 || s[len(s)-1] != '.' {
		return 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	return n, err == nil && n >= 0
}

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

func TableAligns(line string) ([]profile.Align, bool) {
	cells := TableRow(line)
	if cells == nil {
		return nil, false
	}
	aligns := make([]profile.Align, len(cells))
	for i, c := range cells {
		if dashes := strings.Trim(c, ":"); dashes == "" || strings.Trim(dashes, "-") != "" {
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

func CodeFence(body, info string, delim byte, minLen int) (open, close vocab.Spelling, prefixLen int) {
	if delim != '~' {
		delim = '`'
	}
	fenceLen := max(max(minLen, 3), maxCharRun(body, delim)+1)
	fence := strings.Repeat(string(delim), fenceLen)
	return vocab.Spelling(fence + info + "\n"), vocab.Spelling("\n" + fence), fenceLen
}

func CodeSpanDelim(text string) vocab.Spelling {
	if n := maxCharRun(text, '`') + 1; n > 1 {
		return vocab.Spelling(strings.Repeat("`", n))
	}
	return "`"
}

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
	if m.Task == profile.TaskOpen {
		s += " " + TaskOpenSpelling
	} else if m.Task == profile.TaskDone {
		s += " " + TaskDoneSpelling
	}
	return s + " "
}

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
	spelledMarkOrder  = []doc.MarkKind{profile.CodeMark, profile.Strike, profile.Emphasis, profile.Strong}
)

func newNotationSpec(format FormatID, caps vocab.CapabilitySet, opts NotationOptions) *notationSpec {
	ns := &notationSpec{format: format, caps: caps, opts: opts}
	ns.trigger['\\'], ns.trigger['`'], ns.trigger['$'], ns.trigger['*'], ns.trigger['['], ns.trigger['#'] = 1, 2, 3, 4, 5, 6
	if format == FormatIn {
		ns.trigger['+'], ns.trigger['/'] = 7, 8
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
func (n *notationSpec) SpelledMarks() []doc.MarkKind      { return spelledMarkOrder }
func (n *notationSpec) InlineTriggerTable() *[256]uint8   { return &n.trigger }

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
		if v, ok := m.Attrs.Get(profile.FieldDelim); (ok && v.Kind() == doc.ValueInt && v.Int() == '_') || n.opts.Underscores {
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
		return profile.Emphasis, n.caps.Has(vocab.CapUnderscoreEmphasis)
	case "__":
		return profile.Strong, n.caps.Has(vocab.CapUnderscoreEmphasis)
	case "`":
		return profile.CodeMark, true
	case "++":
		return profile.Strike, n.format == FormatIn
	case "~~":
		return profile.Strike, n.format != FormatIn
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
		return profile.Emphasis, dir == vocab.Backward
	case profile.CodeMark, profile.Strike:
		return 0, dir == vocab.Backward
	}
	return 0, false
}

func (n *notationSpec) BlockMarker(r doc.Reader, node *doc.Node) (open, close vocab.Spelling, ok bool) {
	if node == nil {
		return "", "", false
	}
	switch node.Kind() {
	case profile.Heading:
		ch := string(HeadingMarker)
		if n.format == FormatIn {
			ch = "="
		}
		return vocab.Spelling(strings.Repeat(ch, min(max(profile.HeadingLevel(node), 1), 6)) + " "), "", true
	case profile.Code:
		info, body := profile.CodeInfo(node), node.Text()
		if n.format == FormatIn {
			slashes := strings.Repeat("/", literalFenceWidth(body))
			if info != "" {
				return vocab.Spelling(slashes + "code " + info + "\n"), vocab.Spelling("\n" + slashes), true
			}
			return vocab.Spelling(slashes + "code\n"), vocab.Spelling("\n" + slashes), true
		}
		delim, minLen := byte('`'), 3
		if snap, isSnap := r.(*doc.Snapshot); isSnap {
			if prov, has := snap.Provenance(node.ID()); has {
				if prov.Style.Delim == '~' && n.caps.Has(vocab.CapTildeFence) {
					delim = '~'
				}
				minLen = max(minLen, int(prov.Style.FenceLen))
			}
		}
		open, close, _ = CodeFence(body, info, delim, minLen)
		return open, close, true
	case profile.Item:
		m, has := profile.MarkerOf(r, node)
		if !has {
			return "", "", false
		}
		if n.format != FormatIn {
			return MarkerSpelling(m), "", true
		}
		if m.Style == profile.Bullet {
			if m.Task == profile.TaskOpen {
				return "-- ", "", true
			}
			if m.Task == profile.TaskDone {
				return "-+ ", "", true
			}
			return "- ", "", true
		}
		if m.Task == profile.TaskOpen {
			return "+- ", "", true
		}
		if m.Task == profile.TaskDone {
			return "++ ", "", true
		}
		return "+ ", "", true
	}
	return "", "", false
}
