// Package clipboard carries Incipit slices across page instances as a
// versioned wire value. It is a serialization boundary, not a second
// document model: the slice remains vocab.Slice.
package clipboard

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Format is the clipboard representation of a Incipit slice. Plain text
// remains the fallback for every other application.
const Format = "application/x-incipit-slice+json"

// MaxBytes bounds a slice read from the clipboard before it is decoded.
const MaxBytes = 4 << 20

const version = 1

var (
	// ErrInvalid rejects a slice record this build cannot read.
	ErrInvalid = errors.New("clipboard: invalid slice")
)

type wireSlice struct {
	Version   int        `json:"version"`
	OpenStart int        `json:"openStart,omitempty"`
	OpenEnd   int        `json:"openEnd,omitempty"`
	Inline    []wireItem `json:"inline,omitempty"`
	Nodes     []wireNode `json:"nodes,omitempty"`
}

type wireNode struct {
	Kind  doc.Kind   `json:"kind"`
	Attrs []byte     `json:"attrs,omitempty"`
	Slots []wireSlot `json:"slots,omitempty"`
}

type wireSlot struct {
	Blocks   bool       `json:"blocks,omitempty"`
	Inline   []wireItem `json:"inline,omitempty"`
	Children []wireNode `json:"children,omitempty"`
}

type wireItem struct {
	Text  string     `json:"text,omitempty"`
	Marks []wireMark `json:"marks,omitempty"`
	Node  *wireNode  `json:"node,omitempty"`
}

type wireMark struct {
	Kind  doc.MarkKind `json:"kind"`
	Attrs []byte       `json:"attrs,omitempty"`
}

// Encode serializes a slice. The result contains only stable kind,
// attribute-field and mark-field numbers; node ids and order keys never
// leave the page.
func Encode(slice vocab.Slice) ([]byte, error) {
	w := wireSlice{Version: version, OpenStart: slice.OpenStart, OpenEnd: slice.OpenEnd}
	var err error
	if w.Inline, err = encodeItems(slice.Inline); err != nil {
		return nil, err
	}
	w.Nodes = make([]wireNode, len(slice.Nodes))
	for i, n := range slice.Nodes {
		if n == nil {
			return nil, fmt.Errorf("%w: nil node", ErrInvalid)
		}
		w.Nodes[i], err = encodeNode(n)
		if err != nil {
			return nil, err
		}
	}
	return json.Marshal(w)
}

func encodeNode(n *doc.Node) (wireNode, error) {
	w := wireNode{Kind: n.Kind(), Attrs: encodeAttrs(n.Attrs())}
	w.Slots = make([]wireSlot, n.NumSlots())
	for i, slot := range n.Slots() {
		ws := wireSlot{Blocks: !slot.IsInline()}
		if slot.IsInline() {
			var items []doc.Item
			slot.Content().Each(func(_ int, item doc.Item) bool {
				items = append(items, item)
				return true
			})
			var err error
			if ws.Inline, err = encodeItems(items); err != nil {
				return wireNode{}, err
			}
		} else {
			ws.Children = make([]wireNode, slot.Len())
			for j, child := range slot.Children() {
				var err error
				if ws.Children[j], err = encodeNode(child); err != nil {
					return wireNode{}, err
				}
			}
		}
		w.Slots[i] = ws
	}
	return w, nil
}

func encodeItems(items []doc.Item) ([]wireItem, error) {
	out := make([]wireItem, len(items))
	for i, item := range items {
		if item.Node != nil {
			n, err := encodeNode(item.Node)
			if err != nil {
				return nil, err
			}
			out[i].Node = &n
			continue
		}
		out[i].Text = item.Text
		if item.Marks != nil {
			out[i].Marks = make([]wireMark, 0, item.Marks.Len())
			for _, m := range item.Marks.Marks() {
				out[i].Marks = append(out[i].Marks, wireMark{Kind: m.Kind, Attrs: encodeAttrs(m.Attrs)})
			}
		}
	}
	return out, nil
}

// Decode reads a slice record. Data is bounded and malformed records are
// rejected before any node reaches a transaction.
func Decode(data []byte) (vocab.Slice, error) {
	if len(data) > MaxBytes {
		return vocab.Slice{}, fmt.Errorf("%w: %d bytes", ErrInvalid, len(data))
	}
	var w wireSlice
	if err := json.Unmarshal(data, &w); err != nil {
		return vocab.Slice{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if w.Version != version {
		return vocab.Slice{}, fmt.Errorf("%w: version %d", ErrInvalid, w.Version)
	}
	marks := doc.NewInterner()
	inline, err := decodeItems(w.Inline, marks, doc.SlotSpec{
		Accepts: func(doc.Kind) bool { return true },
		Marks:   func(doc.MarkKind) bool { return true },
	})
	if err != nil {
		return vocab.Slice{}, err
	}
	nodes := make([]*doc.Node, len(w.Nodes))
	for i, n := range w.Nodes {
		if nodes[i], err = decodeNode(n, marks); err != nil {
			return vocab.Slice{}, err
		}
	}
	return vocab.Slice{Nodes: nodes, OpenStart: w.OpenStart, OpenEnd: w.OpenEnd, Inline: inline}, nil
}

func decodeNode(w wireNode, marks *doc.Interner) (*doc.Node, error) {
	spec, ok := profile.Schema().Kind(w.Kind)
	if !ok {
		return nil, fmt.Errorf("%w: kind %d", ErrInvalid, w.Kind)
	}
	if spec.Placement == doc.PlaceRoot || len(w.Slots) != len(spec.Slots) {
		return nil, fmt.Errorf("%w: kind %d has the wrong slot shape", ErrInvalid, w.Kind)
	}
	attrs, err := decodeAttrs(w.Attrs, knownFields(spec))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	slots := make([]doc.Slot, len(w.Slots))
	for i, ws := range w.Slots {
		if ws.Blocks != spec.Slots[i].Blocks {
			return nil, fmt.Errorf("%w: kind %d slot %d has the wrong type", ErrInvalid, w.Kind, i)
		}
		if ws.Blocks {
			if len(ws.Inline) > 0 {
				return nil, fmt.Errorf("%w: block slot %d holds inline items", ErrInvalid, i)
			}
			children := make([]*doc.Node, len(ws.Children))
			for j, child := range ws.Children {
				if children[j], err = decodeNode(child, marks); err != nil {
					return nil, err
				}
				if spec.Slots[i].Accepts == nil || !spec.Slots[i].Accepts(children[j].Kind()) {
					return nil, fmt.Errorf("%w: kind %d slot %d does not accept %d", ErrInvalid, w.Kind, i, child.Kind)
				}
			}
			slots[i] = doc.BlockSlot(children...)
			continue
		}
		if len(ws.Children) > 0 {
			return nil, fmt.Errorf("%w: inline slot %d holds blocks", ErrInvalid, i)
		}
		items, err := decodeItems(ws.Inline, marks, spec.Slots[i])
		if err != nil {
			return nil, err
		}
		slots[i] = doc.InlineSlot(items...)
	}
	return doc.NewNode(w.Kind, attrs, slots...), nil
}

func decodeItems(items []wireItem, marks *doc.Interner, spec doc.SlotSpec) ([]doc.Item, error) {
	out := make([]doc.Item, len(items))
	for i, item := range items {
		if item.Node != nil {
			if spec.Accepts == nil || spec.Literal || !spec.Accepts(item.Node.Kind) {
				return nil, fmt.Errorf("%w: slot does not accept inline kind %d", ErrInvalid, item.Node.Kind)
			}
			n, err := decodeNode(*item.Node, marks)
			if err != nil {
				return nil, err
			}
			out[i] = doc.NodeItem(n)
			continue
		}
		var set *doc.MarkSet
		if item.Marks != nil {
			if spec.Literal || spec.Marks == nil {
				return nil, fmt.Errorf("%w: slot does not accept marks", ErrInvalid)
			}
			ms := make([]doc.Mark, len(item.Marks))
			for j, m := range item.Marks {
				mspec, ok := profile.Schema().Mark(m.Kind)
				if !ok {
					return nil, fmt.Errorf("%w: mark %d", ErrInvalid, m.Kind)
				}
				if !spec.Marks(m.Kind) {
					return nil, fmt.Errorf("%w: slot does not accept mark %d", ErrInvalid, m.Kind)
				}
				attrs, err := decodeAttrs(m.Attrs, knownFields(mspec))
				if err != nil {
					return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
				}
				ms[j] = doc.Mark{Kind: m.Kind, Attrs: attrs}
			}
			set = marks.Intern(ms)
		}
		out[i] = doc.TextItem(item.Text, set)
	}
	return out, nil
}

func knownFields(spec any) func(uint16) bool {
	switch spec := spec.(type) {
	case *doc.KindSpec:
		return func(num uint16) bool {
			for _, f := range spec.Fields {
				if f.Num == num {
					return true
				}
			}
			return false
		}
	case *doc.MarkSpec:
		return func(num uint16) bool {
			for _, f := range spec.Fields {
				if f.Num == num {
					return true
				}
			}
			return false
		}
	}
	return func(uint16) bool { return false }
}

const (
	attrWireInt  = 0
	attrWireBool = 1
	attrWireText = 2
	attrWireList = 3
)

func encodeAttrs(a doc.Attrs) []byte {
	var b []byte
	for _, f := range a.Fields() {
		b = binary.AppendUvarint(b, uint64(f.Num))
		v := f.Value
		switch v.Kind() {
		case doc.ValueInt:
			b = binary.AppendUvarint(b, attrWireInt)
			b = binary.AppendVarint(b, v.Int())
		case doc.ValueBool:
			b = binary.AppendUvarint(b, attrWireBool)
			if v.Bool() {
				b = binary.AppendUvarint(b, 1)
			} else {
				b = binary.AppendUvarint(b, 0)
			}
		case doc.ValueText:
			b = binary.AppendUvarint(b, attrWireText)
			s := v.Text()
			b = binary.AppendUvarint(b, uint64(len(s)))
			b = append(b, s...)
		case doc.ValueList:
			b = binary.AppendUvarint(b, attrWireList)
			b = binary.AppendUvarint(b, uint64(v.Len()))
			for _, rec := range v.Records() {
				sub := encodeAttrs(rec)
				b = binary.AppendUvarint(b, uint64(len(sub)))
				b = append(b, sub...)
			}
		case doc.ValueRaw:
			wire, payload := v.RawWire()
			b = binary.AppendUvarint(b, uint64(wire))
			b = append(b, payload...)
		}
	}
	return b
}

func decodeAttrs(b []byte, known func(uint16) bool) (doc.Attrs, error) {
	var fields []doc.Field
	readU := func() (uint64, bool) {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return 0, false
		}
		b = b[n:]
		return v, true
	}
	readBytes := func() ([]byte, bool) {
		n, ok := readU()
		if !ok || n > uint64(len(b)) {
			return nil, false
		}
		out := b[:n]
		b = b[n:]
		return out, true
	}
	for len(b) > 0 {
		num, ok1 := readU()
		wire, ok2 := readU()
		if !ok1 || !ok2 {
			return doc.Attrs{}, ErrInvalid
		}
		start := b
		var v doc.Value
		switch wire {
		case attrWireInt:
			x, n := binary.Varint(b)
			if n <= 0 {
				return doc.Attrs{}, ErrInvalid
			}
			b = b[n:]
			v = doc.Int(x)
		case attrWireBool:
			x, ok := readU()
			if !ok {
				return doc.Attrs{}, ErrInvalid
			}
			v = doc.Bool(x != 0)
		case attrWireText:
			raw, ok := readBytes()
			if !ok {
				return doc.Attrs{}, ErrInvalid
			}
			v = doc.Text(string(raw))
		case attrWireList:
			cnt, ok := readU()
			if !ok || cnt > uint64(len(b)) {
				return doc.Attrs{}, ErrInvalid
			}
			recs := make([]doc.Attrs, 0, cnt)
			for range cnt {
				raw, ok := readBytes()
				if !ok {
					return doc.Attrs{}, ErrInvalid
				}
				rec, err := decodeAttrs(raw, nil)
				if err != nil {
					return doc.Attrs{}, err
				}
				recs = append(recs, rec)
			}
			v = doc.List(recs...)
		default:
			return doc.Attrs{}, ErrInvalid
		}
		if known != nil && !known(uint16(num)) {
			v = doc.Raw(uint8(wire), string(start[:len(start)-len(b)]))
		}
		fields = append(fields, doc.Field{Num: uint16(num), Value: v})
	}
	return doc.MakeAttrs(fields...), nil
}
