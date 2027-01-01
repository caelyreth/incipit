// Package lists is the lists policy, over items: Enter in an empty item
// steps it out of its list, and nesting moves an item into the item before
// it or one level out. Both step the item's own level (vocab.Leveled), as
// Backspace at an item's start does through core, so an item has one
// notion of its depth whichever key changes it.
package lists

import (
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// ID is the policy's id.
const ID = "lists"

// Policy is the lists policy.
var Policy = policy.Define(ID, func(p *policy.P) {
	kinds := policy.Spans(policy.SpanWriting)
	// ⇧⌘8 and ⇧⌘7 make lists, as word processors have them.
	p.Command("lists.bullet", "commands.bulletList", profile.MakeList{}, policy.Offer(profile.KindOffers, 5, "l", kinds), policy.Key("shift+primary+8"))
	p.Command("lists.nest", "commands.nest", profile.Nest{Dir: vocab.Forward}, policy.Key("tab"))
	p.Command("lists.outdent", "commands.outdent", profile.Nest{Dir: vocab.Backward}, policy.Key("shift+tab"))
	p.Command("lists.toggleTask", "commands.toggleTask", profile.ToggleTask{}, policy.Key("primary+enter"))
	p.Command("lists.numbered", "commands.numberedList", profile.MakeList{
		Attrs: doc.MakeAttrs(doc.Field{Num: profile.FieldListStyle, Value: doc.Int(int64(profile.Ordered))},
			doc.Field{Num: profile.FieldListStart, Value: doc.Int(1)}),
	}, policy.Offer(profile.KindOffers, 6, "n", kinds), policy.Key("shift+primary+7"))
	policy.State(p, policy.Intent[profile.MakeList](), listed)

	items := policy.Node(profile.Item)
	policy.On(p, "leave-empty", policy.Intent[vocab.Break](), items.Empty().Own(), leave)
	policy.On(p, "split-item", policy.Intent[vocab.Break](), items.Own(), splitItem).Caret().Range()
	policy.On(p, "paste-lines", policy.Intent[vocab.Paste](), items.Own(), pasteLines).Caret().Range()
	policy.On(p, "nest", policy.Intent[profile.Nest](), items.Own(), nest).Any()
	policy.On(p, "make-list", policy.Intent[profile.MakeList](), policy.Slot.Inside(), makeList).Caret().Range()
	policy.On(p, "toggle-task", policy.Intent[profile.ToggleTask](), policy.Slot.Inside(), toggleTask).Any()

	// The card's demonstration, played by the engine itself.
	p.Showcase(2400*time.Millisecond,
		policy.Types("- tides\nebb"),
		policy.Waits(500*time.Millisecond),
		policy.Presses(profile.Nest{Dir: vocab.Forward}),
		policy.Waits(300*time.Millisecond),
		policy.Types("\nflow"),
		policy.Waits(500*time.Millisecond),
		policy.Presses(profile.Nest{Dir: vocab.Backward}),
	)
}, policy.Label("policies.lists"), policy.Description("policies.lists.description"))

// level is the item's own level.
func level(c *policy.Ctx, item *doc.Node) (vocab.Leveled, bool) {
	return policy.As(c, item, vocab.RoleLeveled)
}

// leave steps an empty item one level out: a nested item follows the item
// holding it, a top-level one becomes a paragraph after its list.
func leave(c *policy.Ctx, _ vocab.Break, at policy.At[*doc.Node]) policy.Result {
	l, ok := level(c, at.Data)
	if !ok {
		return policy.Swallow
	}
	return policy.Result{Edits: []vocab.Edit{l.Step(vocab.Backward)}, Effects: []policy.Effect{policy.EffectReveal.Emit()}}
}

// itemNextAttrs returns the attributes for a new item continuing b: a task
// opens an open task, a plain item opens a plain item.
func itemNextAttrs(b *doc.Node) doc.Attrs {
	if profile.TaskOf(b) != profile.NoTask {
		return doc.MakeAttrs(doc.Field{Num: profile.FieldTask, Value: doc.Int(int64(profile.TaskOpen))})
	}
	return doc.Attrs{}
}

// splitItem handles Enter inside an item: at start of a non-empty item it
// opens a new item before it; otherwise it clears any selection and splits,
// continuing an item at its end as an open task (for tasks) or plain item.
func splitItem(c *policy.Ctx, _ vocab.Break, _ policy.At[*doc.Node]) policy.Result {
	r := c.Doc()
	var edits []vocab.Edit
	clear, pos, cleared := c.Replacing()
	if !vocab.IsText(r, pos) {
		return policy.Pass
	}
	if cleared {
		edits = append(edits, clear)
	}
	block, ok := vocab.Block(r, pos)
	if !ok {
		return policy.Pass
	}
	if !cleared && pos.Offset == 0 && pos.Slot == 0 && block.Slot(0).Len() > 0 && block.Kind() == profile.Item {
		parent, slot, index, ok := vocab.Index(r, block.ID())
		if !ok {
			return policy.Swallow
		}
		res := policy.Do(vocab.Ops(doc.Insert{
			Parent: parent, Slot: slot, Index: index,
			Nodes: []*doc.Node{vocab.NewBlock(r.Schema(), profile.Item, itemNextAttrs(block))},
		}))
		res.Effects = []policy.Effect{policy.EffectReveal.Emit()}
		return res
	}
	var split doc.ID
	res := policy.Do(append(edits, func(tx *doc.Tx) error {
		at, _ := doc.Steps(tx.Steps()).Map(pos, doc.BiasBefore)
		b, ok := vocab.Block(tx, at)
		if !ok {
			return vocab.ErrHelper
		}
		split = b.ID()
		kind, attrs := b.Kind(), b.Attrs()
		if at.Offset >= b.Slot(at.Slot).Len() {
			if b.Kind() == profile.Item {
				kind, attrs = profile.Item, itemNextAttrs(b)
			} else if vocab.Accepts(tx, b.ID(), tx.Schema().Plain()) {
				kind, attrs = tx.Schema().Plain(), doc.Attrs{}
			}
		}
		return vocab.Split(at, kind, attrs)(tx)
	})...)
	res.Then = func(r doc.Reader) doc.Selection {
		if parent, slot, index, ok := vocab.Index(r, split); ok {
			if caret, ok := vocab.BlockCaret(r, doc.Pos{Node: parent, Slot: slot, Offset: index + 1}, vocab.Backward); ok {
				return doc.Collapsed(caret)
			}
		}
		return doc.Collapsed(doc.CaretAt(doc.Pos{Node: r.Root().ID()}))
	}
	res.Effects = []policy.Effect{policy.EffectReveal.Emit()}
	return res
}

// pasteLines pastes multi-line plain text into an item as sibling items in
// its list rather than paragraphs after the list.
func pasteLines(c *policy.Ctx, in vocab.Paste, _ policy.At[*doc.Node]) policy.Result {
	if !in.Slice.Empty() || !strings.ContainsAny(in.Text, "\n\r") {
		return policy.Pass
	}
	text := strings.ToValidUTF8(in.Text, "\uFFFD")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\x00", "")
	text = strings.ReplaceAll(text, string(doc.NodeByte), "")
	lines := strings.Split(text, "\n")
	if len(lines) <= 1 {
		return policy.Pass
	}
	var edits []vocab.Edit
	clear, pos, ok := c.Replacing()
	if !vocab.IsText(c.Doc(), pos) {
		return policy.Pass
	}
	if ok {
		edits = append(edits, clear)
	}
	var pending *doc.MarkSet
	if p := c.Pending(); p != nil {
		pending = p.Marks
	}
	var end *doc.Pos
	edits = append(edits, func(tx *doc.Tx) error {
		at, _ := doc.Steps(tx.Steps()).Map(pos, doc.BiasBefore)
		var marks *doc.MarkSet
		if spec, ok := vocab.SlotSpec(tx, at.Ref()); ok && !spec.Blocks && !spec.Literal && spec.Marks != nil {
			m := pending
			if m == nil {
				n, _ := tx.Node(at.Node)
				m = vocab.InheritedMarks(tx.Schema(), n.Slot(at.Slot).Content(), at.Offset)
			}
			if tx.Schema().Literal(m) {
				marks = m
			}
		}
		kind := tx.Schema().Plain()
		if b, ok := vocab.Block(tx, at); ok && b.Kind() == profile.Item {
			kind = profile.Item
		}
		nodes := make([]*doc.Node, len(lines))
		for i, l := range lines {
			if l != "" {
				nodes[i] = vocab.NewBlock(tx.Schema(), kind, doc.Attrs{}, doc.TextItem(l, marks))
			} else {
				nodes[i] = vocab.NewBlock(tx.Schema(), kind, doc.Attrs{})
			}
		}
		end = &doc.Pos{}
		if err := vocab.PasteSlice(at, vocab.Slice{Nodes: nodes, OpenStart: 1, OpenEnd: 1}, end)(tx); err != nil {
			return err
		}
		if end.Node == 0 {
			end = nil
		}
		return nil
	})
	res := policy.Result{Edits: edits, Effects: []policy.Effect{policy.EffectReveal.Emit()}}
	res.Then = func(r doc.Reader) doc.Selection {
		if end == nil {
			at := pos
			if tx, ok := r.(*doc.Tx); ok {
				at, _ = doc.Steps(tx.Steps()).Map(pos, doc.BiasAfter)
			}
			return doc.Collapsed(doc.CaretAt(at))
		}
		return doc.Collapsed(doc.CaretAt(*end))
	}
	if ok {
		res.Replaced = &pos
	}
	return res
}

// nest moves the item in (Forward) or out.
func nest(c *policy.Ctx, in profile.Nest, at policy.At[*doc.Node]) policy.Result {
	l, ok := level(c, at.Data)
	if !ok {
		return policy.Swallow
	}
	dir := in.Dir
	if dir == 0 {
		dir = vocab.Forward
	}
	if dir > 0 {
		if _, _, index, ok := vocab.Index(c.Doc(), at.Data.ID()); !ok || index == 0 {
			return policy.Swallow
		}
	}
	shift := 1
	if dir < 0 {
		shift = -1
	}
	res := policy.Do(l.Step(dir))
	res.Hint = &policy.PreviewHint{At: doc.Caret{Pos: doc.Pos{Node: at.Data.ID()}}, Shift: shift}
	return res
}

// listed is whether every text block the selection touches is in a list
// of the style, the nearest list holding it.
func listed(c *policy.Ctx, in profile.MakeList) bool {
	style := profile.Bullet
	if v, ok := in.Attrs.Get(profile.FieldListStyle); ok {
		style = profile.ListStyle(v.Int())
	}
	blocks := c.Span().Blocks
	for _, b := range blocks {
		list, ok := policy.Within(c.Doc(), b, profile.List)
		if !ok || profile.ListStyleOf(list) != style {
			return false
		}
	}
	return len(blocks) > 0
}

// makeList makes each block the selection touches an item; lists of one
// style meet as one list.
func makeList(c *policy.Ctx, in profile.MakeList, _ policy.At[doc.SlotRef]) policy.Result {
	blocks := c.Span().Blocks
	if len(blocks) == 0 {
		return policy.Swallow
	}
	edits := make([]vocab.Edit, len(blocks))
	for i, b := range blocks {
		edits[i] = profile.IntoList(b.ID(), in.Attrs)
	}
	return policy.Do(edits...)
}

// toggleTask completes or reopens the task the intent names, or the one
// holding the caret, its body included. At a caret in an item that is no
// task, or in a paragraph, it makes the line an open task, as typing
// "- [ ] " before it does.
func toggleTask(c *policy.Ctx, in profile.ToggleTask, at policy.At[doc.SlotRef]) policy.Result {
	id := in.ID
	if id == 0 {
		id = itemAt(c.Doc(), c.Head().Pos)
	}
	n, ok := c.Doc().Node(id)
	switch {
	case ok && n.Kind() == profile.Item && profile.TaskOf(n) != profile.NoTask:
		return policy.Do(profile.FlipTask(id))
	case ok && n.Kind() == profile.Item:
		return policy.Do(profile.IntoTask(id, doc.Attrs{}))
	case in.ID == 0:
		if b, ok := c.Doc().Node(at.Data.Node); ok && b.Kind() == profile.Paragraph {
			return policy.Do(profile.IntoTask(b.ID(), doc.Attrs{}))
		}
	}
	return policy.Swallow
}

// itemAt is the item holding p, or zero.
func itemAt(r doc.Reader, p doc.Pos) doc.ID {
	for id := p.Node; ; {
		n, ok := r.Node(id)
		if !ok {
			return 0
		}
		if n.Kind() == profile.Item {
			return n.ID()
		}
		parent, _, ok := r.Parent(id)
		if !ok {
			return 0
		}
		id = parent
	}
}
