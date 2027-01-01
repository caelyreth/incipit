// Package code is the code policy: a code block's text is coloured by
// the language its info string names, the word after its opening fence,
// or detected from its text when none is named, using limn to tokenize
// the slot as a whole.
package code

import (
	"strings"

	"ekesti.dev/limn"
	"ekesti.dev/limn/lang"
	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// ID is the policy's id.
const ID = "code"

var tokenGroups = [limn.KindCount]vocab.Group{
	limn.Keyword:     profile.GroupCodeKeyword,
	limn.Type:        profile.GroupCodeType,
	limn.Constant:    profile.GroupCodeConstant,
	limn.Number:      profile.GroupCodeNumber,
	limn.String:      profile.GroupCodeString,
	limn.Escape:      profile.GroupCodeEscape,
	limn.Comment:     profile.GroupCodeComment,
	limn.Func:        profile.GroupCodeFunc,
	limn.Variable:    profile.GroupCodeVariable,
	limn.Property:    profile.GroupCodeProperty,
	limn.Operator:    profile.GroupCodeOperator,
	limn.Punctuation: profile.GroupCodePunctuation,
	limn.Section:     profile.GroupCodeSection,
	limn.Inserted:    profile.GroupCodeInserted,
	limn.Deleted:     profile.GroupCodeDeleted,
	limn.Error:       profile.GroupCodeError,
}

// Policy is the code policy.
var Policy = policy.Define(ID, func(p *policy.P) {
	tok := policy.Facts[vocab.Group](p, "token", policy.StylesBy(func(g vocab.Group) vocab.Group { return g }))
	hint := policy.Facts[string](p, "hint", policy.Projects())

	p.Analyze(policy.Slots, func(u *policy.Unit, e *policy.Emit) {
		reg := lang.All()
		text := u.Text()
		info := profile.CodeInfo(u.Owner)
		language := profile.CodeLanguage(info)
		if language == "" {
			language = limn.Detect(text)
			if info == "" && language != "" && language != "plain" {
				hint.Glyph(e, 0, policy.Glyph{
					Spelling: vocab.Spelling(language),
					Attach:   policy.AttachBefore,
					Groups:   []vocab.Group{profile.GroupCodeHint},
					Virtual:  true,
				}, language)
			}
		}
		reg.EachToken(text, language, func(t limn.Token) {
			if g := tokenGroups[t.Kind]; g != 0 {
				e.Fact(tok.Span(int(t.Start), int(t.End), g))
			}
		})
	}, []policy.FactID{tok.Kind(), hint.Kind()}, policy.Where(func(u *policy.Unit) bool {
		return u.Owner.Kind() == profile.Code
	}))

	// Return in code starts the new line where the line it leaves starts,
	// a level in after an opening bracket.
	policy.On(p, "indent-new-line", policy.Intent[vocab.Break](), policy.Node(profile.Code).Own(), newLine)
}, policy.Label("policies.code"), policy.Description("policies.code.description"))

// closers are the brackets a line ending in an opener is a level in after,
// and the closer that ends that level.
var closers = map[byte]byte{'{': '}', '(': ')', '[': ']'}

// newLine breaks the line at the selection: on a second trailing empty
// line at the end of the code block it leaves the block into a new
// paragraph (code keeps one blank line as its own); otherwise the new line
// is indented as the line it leaves, one level further after an opening
// bracket, and with the bracket's closer right after the caret, that
// closer put on a line of its own at the line's indentation.
func newLine(c *policy.Ctx, _ vocab.Break, _ policy.At[*doc.Node]) policy.Result {
	from, to := c.Range()
	in, ok := c.Inline(from.Ref())
	if !ok || to.Ref() != from.Ref() {
		return policy.Pass
	}
	text := in.Flat()
	if from == to && from.Offset == len(text) && strings.HasSuffix(text, "\n\n") {
		r := c.Doc()
		if parent, slot, index, ok := vocab.Index(r, from.Node); ok && vocab.Accepts(r, from.Node, profile.Paragraph) {
			res := policy.Do(vocab.Ops(
				doc.EditText{At: from.Ref(), From: from.Offset - 2, To: from.Offset},
				doc.Insert{Parent: parent, Slot: slot, Index: index + 1, Nodes: []*doc.Node{profile.NewParagraph()}},
			))
			nodeID := from.Node
			res.Then = func(r doc.Reader) doc.Selection {
				if p, sl, idx, ok := vocab.Index(r, nodeID); ok {
					if caret, ok := vocab.BlockCaret(r, doc.Pos{Node: p, Slot: sl, Offset: idx + 1}, vocab.Backward); ok {
						return doc.Collapsed(caret)
					}
				}
				return doc.Collapsed(doc.CaretAt(doc.Pos{Node: r.Root().ID()}))
			}
			return res
		}
	}
	start := strings.LastIndexByte(text[:from.Offset], '\n') + 1
	head := text[start:from.Offset]
	indent := head[:len(head)-len(strings.TrimLeft(head, " \t"))]
	before := strings.TrimRight(head, " \t")
	next := indent
	var after string
	if n := len(before); n > 0 {
		if closer, ok := closers[before[n-1]]; ok {
			next += profile.SourceIndent
			if to.Offset < len(text) && text[to.Offset] == closer {
				after = "\n" + indent
			}
		}
	}
	if next == "" {
		return policy.Pass
	}
	line := "\n" + next
	res := policy.Do(vocab.Ops(doc.EditText{At: from.Ref(), From: from.Offset, To: to.Offset,
		Items: []doc.Item{doc.TextItem(line+after, nil)}}))
	sel := doc.Collapsed(doc.CaretAt(doc.At(from.Ref(), from.Offset+len(line))))
	res.Selection = &sel
	return res
}
