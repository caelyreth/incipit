// Package pairs is the pairs policy: brackets and quotes typed in text
// close themselves, a closer typed at a pair's end steps over the one
// there, and deleting into a pair, a text pair or a mark between its
// signs, arms both sides before deleting them together. Every balanced
// text pair is a scope Leave exits and Return enters.
package pairs

import (
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// ID is the policy's id.
const ID = "pairs"

// GroupPairMatch is the highlight group for a pair or mark enclosing the caret.
var GroupPairMatch = vocab.NewGroup("pair.match", 0)

type side uint8

const (
	sideOpen side = iota + 1
	sideClose
)

// Options.
var (
	// AutoClose types a pair's closer with its opener.
	AutoClose = policy.Bool("autoClose", true, policy.Label("settings.pairs.autoClose"), policy.Description("settings.pairs.autoClose.description"))
	// Overtype steps over a pair's closer when it is typed right before
	// it, however the closer came to be there.
	Overtype = policy.Bool("overtype", true, policy.Label("settings.pairs.overtype"), policy.Description("settings.pairs.overtype.description"))
	// Quotes pairs straight double quotes.
	Quotes = policy.Bool("quotes", true, policy.Label("settings.pairs.quotes"), policy.Description("settings.pairs.quotes.description"))
	// Mates deletes an empty pair's two sides together.
	Mates = policy.Bool("mates", true, policy.Label("settings.pairs.mates"), policy.Description("settings.pairs.mates.description"))
)

// kind is a pair's two spellings.
type kind struct {
	open, close string
	// toggle marks a pair whose OS IME alternates open and close on one
	// key (such as “/” on macOS/CJK IMEs): typing close with no unclosed
	// open before the caret opens a new pair instead of stranding a closer.
	toggle bool
}

var (
	brackets = []kind{
		{open: "(", close: ")"},
		{open: "[", close: "]"},
		{open: "{", close: "}"},
		{open: "“", close: "”", toggle: true},
		{open: "「", close: "」"},
		{open: "（", close: "）"},
	}
	quote = kind{open: `"`, close: `"`}
)

// Policy is the pairs policy.
var Policy = policy.Define(ID, func(p *policy.P) {
	auto, over := policy.Get(p, AutoClose), policy.Get(p, Overtype)
	quotes, mates := policy.Get(p, Quotes), policy.Get(p, Mates)
	kinds := append([]kind(nil), brackets...)
	if quotes {
		kinds = append(kinds, quote)
	}

	// A pair is a Closer when overtyping: its closer typed at its inner
	// end is the closer already there, whoever typed it (navigation).
	// With mates a pair is a whole: deleting into it shows both sides, and
	// the next delete takes both (deletion).
	roles := []vocab.AnyRole{vocab.RoleLeavable}
	if mates {
		roles = append(roles, vocab.RoleStructure)
	}
	if over {
		roles = append(roles, vocab.RoleCloser)
	}
	span := policy.Facts[pair](p, "pair", policy.Provides(bound, roles...))
	sc := newPairScanner(kinds)
	p.Analyze(policy.Slots, analyzePairs(sc, span), []policy.FactID{span.Kind()},
		policy.Config(proseConfig{Quotes: quotes}),
		policy.Where(func(u *policy.Unit) bool { return !source(u.Spec) }))
	p.Paint(GroupPairMatch, span.Inside())
	// In source text, as code, a pair is the language's: it closes as
	// typed, but it is no scope Tab leaves, whose Tab indents, no whole a
	// delete arms, and no range to wash, which would cover whole lines.
	// When overtype is disabled, source-pair has zero consumers, so skip it.
	if over {
		inSource := policy.Facts[pair](p, "source-pair", policy.Provides(bound, vocab.RoleCloser))
		p.Analyze(policy.Slots, analyzePairs(sc, inSource), []policy.FactID{inSource.Kind()},
			policy.Config(sourceConfig{Quotes: quotes}),
			policy.Where(func(u *policy.Unit) bool { return source(u.Spec) }))
	}

	for _, k := range kinds {
		// A selection is wrapped in the pair, opener or not auto-closing:
		// the selection stays on what it held.
		policy.On(p, "wrap-"+k.open, policy.Typed(k.open), policy.Slot.Inside(), wrap(k)).Range()
		if k.toggle {
			policy.On(p, "wrap-"+k.close, policy.Typed(k.close), policy.Slot.Inside(), wrap(k)).Range()
		}
		if !auto {
			continue
		}
		open := policy.On(p, "open-"+k.open, policy.Typed(k.open), policy.Slot.Own(), openPair(k)).
			When(policy.Not(policy.NextChar(vocab.ClassWord)))
		if k == quote {
			// After a word a straight quote closes; it opens nothing.
			open.When(policy.Not(policy.PrevChar(vocab.ClassWord)))
		}
		if k.toggle {
			policy.On(p, "open-"+k.close, policy.Typed(k.close), policy.Slot.Own(), openToggledPair(k)).
				When(policy.Not(policy.NextChar(vocab.ClassWord)))
		}
	}
	// The card's demonstration, played by the engine itself.
	p.Showcase(2600*time.Millisecond,
		policy.Types("The tide turned (slowly"),
		policy.Waits(700*time.Millisecond),
		policy.Types(")"),
		policy.Waits(500*time.Millisecond),
		policy.Types(` and she said "stay`),
		policy.Waits(600*time.Millisecond),
		policy.Types(`".`),
	)
}, policy.Label("policies.pairs"), policy.Description("policies.pairs.description"))

// --- recognising ---------------------------------------------------------------

// source reports source text: a literal slot keeping lines, as code is.
func source(spec doc.SlotSpec) bool { return spec.Literal && spec.Lines }

type proseConfig struct{ Quotes bool }
type sourceConfig struct{ Quotes bool }

// pairScanner is a compiled [256]uint8 LUT-driven matcher over LineSlice using
// a packed []uint64 open-delimiter stack (kindIdx | offset<<8) with zero
// per-character heap allocations.
type pairScanner struct {
	kinds []kind
	// lead maps a first byte to a non-zero action code:
	//   0       -> not a delimiter lead byte (skip in 1 lookup)
	//   1..127  -> ASCII delimiter: low 6 bits = kind index, bit 6 (0x40) = closer,
	//              0x20 = symmetric (quote)
	//   0x80    -> multi-byte UTF-8 delimiter lead byte
	lead [256]uint8
}

const (
	lutSymmetric uint8 = 0x20
	lutCloser    uint8 = 0x40
	lutUTF8      uint8 = 0x80
	lutKindMask  uint8 = 0x1f
)

func newPairScanner(kinds []kind) pairScanner {
	ps := pairScanner{kinds: kinds}
	for i, k := range kinds {
		idx := uint8(i + 1) // 1-based so 0 stays "no trigger"
		if len(k.open) == 1 && len(k.close) == 1 {
			if k.open == k.close {
				ps.lead[k.open[0]] = lutSymmetric | idx
			} else {
				ps.lead[k.open[0]] = idx
				ps.lead[k.close[0]] = lutCloser | idx
			}
		} else {
			if len(k.open) > 0 {
				ps.lead[k.open[0]] = lutUTF8
			}
			if len(k.close) > 0 {
				ps.lead[k.close[0]] = lutUTF8
			}
		}
	}
	return ps
}

func (s pairScanner) matchUTF8(text string) (int, side, int) {
	for i, k := range s.kinds {
		if len(k.open) <= 1 && len(k.close) <= 1 {
			continue
		}
		if strings.HasPrefix(text, k.open) {
			return i, sideOpen, len(k.open)
		}
		if strings.HasPrefix(text, k.close) {
			return i, sideClose, len(k.close)
		}
	}
	return 0, 0, 0
}

// analyzePairs scans a slot's cached LineSlice with a packed []uint64 stack
// (backed by a 32-entry stack array -> 0 heap allocs for normal nesting).
// In prose slots (where LineSlice.ProseMask != nil), non-prose bytes (such as
// inline CodeMark and inline object nodes) are skipped via ProseMask; literal
// slots (such as Code, Math, and Formula) scan raw text directly.
func analyzePairs(sc pairScanner, factKind *policy.FactKind[pair]) func(u *policy.Unit, e *policy.Emit) {
	return func(u *policy.Unit, e *policy.Emit) {
		scanPairsSlice(sc, factKind, u.LineSlice(), u.From, e)
	}
}

func scanPairsSlice(sc pairScanner, factKind *policy.FactKind[pair], ls vocab.LineSlice, base int, e *policy.Emit) {
	raw := ls.Raw
	if len(raw) == 0 {
		return
	}
	checkProse := ls.ProseMask != nil
	var stackBuf [32]uint64
	stack := stackBuf[:0]
	n := len(raw)
	for i := 0; i < n; {
		code := sc.lead[raw[i]]
		if code == 0 {
			i++
			continue
		}
		if checkProse && !ls.IsProse(i) {
			i++
			continue
		}
		var k int
		var sd side
		step := 1
		switch {
		case code == lutUTF8:
			k, sd, step = sc.matchUTF8(raw[i:])
			if sd == 0 {
				i++
				continue
			}
		case code&lutSymmetric != 0:
			k = int(code&lutKindMask) - 1
			if m := len(stack); m > 0 && int(stack[m-1]&0xff) == k {
				sd = sideClose
			} else {
				sd = sideOpen
			}
		case code&lutCloser != 0:
			k = int(code&lutKindMask) - 1
			sd = sideClose
		default:
			k = int(code&lutKindMask) - 1
			sd = sideOpen
		}
		if sd == sideOpen {
			stack = append(stack, uint64(k)|(uint64(i)<<8))
		} else {
			for j := len(stack) - 1; j >= 0; j-- {
				if int(stack[j]&0xff) != k {
					continue
				}
				kd := sc.kinds[k]
				from := int(stack[j] >> 8)
				e.Fact(factKind.Delimited(
					base+from, base+from+len(kd.open),
					base+i, base+i+len(kd.close),
					pair{Open: kd.open, Close: kd.close},
				))
				stack = stack[:j]
				break
			}
		}
		i += step
	}
}

// --- the pair ------------------------------------------------------------------

// pair is a balanced pair's spellings; bound, it knows where it stands.
type pair struct {
	Open, Close string

	slot                         doc.SlotRef
	from, innerFrom, innerTo, to int
}

// bound is the pair where its fact stands.
func bound(at policy.At[pair]) pair {
	p, f := at.Data, at.Fact
	p.slot, p.from, p.innerFrom, p.innerTo, p.to = at.Slot, f.Outer.From.At, f.Inner.From.At, f.Inner.To.At, f.Outer.To.At
	return p
}

func (p pair) Sides() (open, close vocab.Edge) {
	at := func(off int) doc.Caret { return doc.CaretAt(doc.At(p.slot, off)) }
	return vocab.Edge{From: at(p.from), To: at(p.innerFrom)}, vocab.Edge{From: at(p.innerTo), To: at(p.to)}
}

// Extent is the pair's two sides; removing it deletes both, the closer
// first so the opener's place stands, and keeps what they held.
func (p pair) Extent() []vocab.Edge {
	open, close := p.Sides()
	return []vocab.Edge{open, close}
}
func (p pair) Remove() vocab.Edit {
	return vocab.Sequence(p.editSide(sideClose, ""), p.editSide(sideOpen, ""))
}

// editSide respells one side as text.
func (p pair) editSide(sd side, spelling vocab.Spelling) vocab.Edit {
	s := vocab.Span{Slot: p.slot, From: p.from, To: p.innerFrom}
	if sd == sideClose {
		s = vocab.Span{Slot: p.slot, From: p.innerTo, To: p.to}
	}
	return replace(s, string(spelling))
}

// Exit is after the closer; Entry is before it, where the caret was.
// Closes: the pair's closer closes it.
func (p pair) Closes(text string) bool {
	return text == p.Close || (p.Close == "）" && text == ")")
}

func (p pair) Exit() doc.Caret  { return doc.CaretAt(doc.At(p.slot, p.to)) }
func (p pair) Entry() doc.Caret { return doc.CaretAt(doc.At(p.slot, p.innerTo)) }

// --- rules -------------------------------------------------------------------

// replace puts text over a span, in explicit marks when given or the marks
// inherited before it.
func replace(s vocab.Span, text string) vocab.Edit {
	return replaceMarks(s, text, nil, true)
}

func replaceMarks(s vocab.Span, text string, marks *doc.MarkSet, inherit bool) vocab.Edit {
	return func(tx *doc.Tx) error {
		n, ok := tx.Node(s.Slot.Node)
		if !ok {
			return doc.ErrNoNode
		}
		var items []doc.Item
		if text != "" {
			ms := marks
			if inherit {
				ms = vocab.InheritedMarks(tx.Schema(), n.Slot(s.Slot.Slot).Content(), s.From)
			}
			items = []doc.Item{doc.TextItem(text, ms)}
		}
		return tx.Apply(doc.EditText{At: s.Slot, From: s.From, To: s.To, Items: items})
	}
}

func openPair(k kind) func(*policy.Ctx, vocab.Type, policy.At[doc.SlotRef]) policy.Result {
	return func(c *policy.Ctx, _ vocab.Type, _ policy.At[doc.SlotRef]) policy.Result {
		at := c.Head().Pos
		inner := doc.At(at.Ref(), at.Offset+len(k.open))
		var marks *doc.MarkSet
		inherit := true
		if p := c.Pending(); p != nil {
			marks, inherit = p.Marks, false
		}
		res := policy.Do(replaceMarks(vocab.Span{Slot: at.Ref(), From: at.Offset, To: at.Offset}, k.open+k.close, marks, inherit))
		res = res.With(doc.Collapsed(doc.CaretAt(inner)))
		res.Effects = []policy.Effect{policy.EffectReveal.Emit()}
		return res
	}
}

// openToggledPair opens k when an IME-toggled closer (such as ”) is typed
// with no unclosed opener before the caret; if an opener is still open, it
// passes so the typed closer closes it literally.
func openToggledPair(k kind) func(*policy.Ctx, vocab.Type, policy.At[doc.SlotRef]) policy.Result {
	open := openPair(k)
	return func(c *policy.Ctx, in vocab.Type, at policy.At[doc.SlotRef]) policy.Result {
		pos := c.Head().Pos
		if inl, ok := c.Inline(pos.Ref()); ok && hasUnclosed(inl.FlatRange(0, pos.Offset), k.open, k.close) {
			return policy.Pass
		}
		return open(c, in, at)
	}
}

func hasUnclosed(text, open, close string) bool {
	depth := 0
	for i := 0; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], open):
			depth++
			i += len(open)
		case strings.HasPrefix(text[i:], close):
			if depth > 0 {
				depth--
			}
			i += len(close)
		default:
			i++
		}
	}
	return depth > 0
}

func wrapMarks(c *policy.Ctx, in *doc.Inline, from, to doc.Pos) *doc.MarkSet {
	sel := c.Selection()
	selStart := sel.Anchor
	if doc.Compare(c.Doc(), sel.Head, sel.Anchor) < 0 {
		selStart = sel.Head
	}
	empty := c.Doc().Marks().Empty()
	before := empty
	if from.Offset > 0 {
		if ms := vocab.InheritedMarks(c.Doc().Schema(), in, from.Offset); ms != nil {
			before = ms
		}
	}
	after := empty
	if from.Offset < to.Offset {
		if it, _, ok := in.ItemAt(from.Offset); ok && it.Node == nil && it.Marks != nil {
			after = it.Marks
		}
	}
	first, last := c.Stops().Around(from)
	switch {
	case selStart.Stop > 0 && from.Offset < to.Offset:
		return after
	case selStart.Stop < 0:
		return before
	case last > 0 && first < 0:
		if ms := vocab.CommonMarks(before, after); ms != nil {
			return ms
		}
		return empty
	case last > 0:
		return before
	case first < 0:
		return after
	case from.Offset == 0:
		return empty
	default:
		return before
	}
}

func wrap(k kind) func(*policy.Ctx, vocab.Type, policy.At[doc.SlotRef]) policy.Result {
	return func(c *policy.Ctx, _ vocab.Type, _ policy.At[doc.SlotRef]) policy.Result {
		from, to := c.Range()
		if from.Ref() != to.Ref() || !vocab.IsText(c.Doc(), from) {
			// Across blocks there is no one text to wrap: the opener
			// replaces the selection, as typing does.
			return policy.Do(vocab.DeleteRange(c.Profile(), from, to), replace(vocab.Span{Slot: from.Ref(), From: from.Offset, To: from.Offset}, k.open)).
				With(doc.Collapsed(doc.CaretAt(doc.At(from.Ref(), from.Offset+len(k.open)))))
		}
		ref := from.Ref()
		in, _ := c.Inline(ref)
		marks := wrapMarks(c, in, from, to)
		res := policy.Do(
			replaceMarks(vocab.Span{Slot: ref, From: to.Offset, To: to.Offset}, k.close, marks, false),
			replaceMarks(vocab.Span{Slot: ref, From: from.Offset, To: from.Offset}, k.open, marks, false),
		)
		start := doc.CaretAt(doc.At(ref, from.Offset+len(k.open)))
		end := doc.CaretAt(doc.At(ref, to.Offset+len(k.open)))
		return res.With(doc.Selection{Kind: doc.SelectText, Anchor: start, Head: end})
	}
}
