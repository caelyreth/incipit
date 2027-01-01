package manifest

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

type calloutRoleProvider struct{ kind doc.Kind }

func (cr calloutRoleProvider) Roles(k doc.Kind) []vocab.RoleID {
	if k == cr.kind {
		return []vocab.RoleID{vocab.RoleStructure.ID}
	}
	return nil
}

func (cr calloutRoleProvider) Role(doc.Reader, *doc.Node, vocab.RoleID) (any, bool) {
	return nil, false
}

var intentToggleTone = vocab.NewIntentKind("ext.callout.toggleTone")

type toggleToneIntent struct{}

func (toggleToneIntent) Kind() vocab.IntentKind { return intentToggleTone }

// TestGoalB5CalloutFeatureEndToEnd proves that a brand-new /callout construct
// (kind + role + .in syntax block rule + live editing policy) registers once at
// manifest.Compile and runs Parse -> Edit -> Emit end-to-end with ZERO edits to
// doc, vocab, policy, present, or engine.
func TestGoalB5CalloutFeatureEndToEnd(t *testing.T) {
	t.Parallel()

	const calloutKind doc.Kind = 120
	const fieldTone uint16 = 1

	calloutPolicy := policy.Define("callout-ext", func(p *policy.P) {
		if !p.Has(vocab.CapExtBlocks) {
			return
		}
		calloutNode := policy.Node(calloutKind)
		policy.On(p, "toggle-tone", policy.Intent[toggleToneIntent](), calloutNode.Inside(), func(c *policy.Ctx, _ toggleToneIntent, at policy.At[*doc.Node]) policy.Result {
			cur := c.Doc().Schema().Attr(at.Data, fieldTone).Text()
			next := "warning"
			if cur == "warning" {
				next = "note"
			}
			attrs := c.Doc().Schema().Canonical(calloutKind, doc.MakeAttrs(doc.Field{Num: fieldTone, Value: doc.Text(next)}))
			return policy.Do(vocab.SetAttrs(at.Data.ID(), attrs))
		}).Any()
	})

	calloutFeature := Feature{
		Syntax: syntax.Feature{
			ID:  "ext.callout",
			Cap: vocab.CapExtBlocks,
			Bundle: profile.KindBundle{
				ID:  "ext.callout",
				Cap: vocab.CapExtBlocks,
				Kinds: []doc.KindSpec{
					{
						Kind:      calloutKind,
						Name:      "callout",
						Placement: doc.PlaceBlock,
						Slots: []doc.SlotSpec{{
							Name:   "body",
							Blocks: true,
							Accepts: func(k doc.Kind) bool {
								return k == profile.Paragraph || k == profile.Heading || k == profile.List || k == profile.Quote
							},
						}},
						Fields: []doc.FieldSpec{
							{Num: fieldTone, Name: "tone", Default: doc.Text("note"), Valid: func(v doc.Value) bool { return v.Kind() == doc.ValueText }},
						},
					},
				},
				FlowKinds: []doc.Kind{calloutKind},
				Roles:     calloutRoleProvider{kind: calloutKind},
			},
			IncBlock: &syntax.SlashBlockRule{
				Kind: "callout",
				Parse: func(args string, _ []syntax.KV, body string, schema *doc.Schema, marks *doc.Interner, allocID func() doc.ID) (*doc.Node, error) {
					var attrs doc.Attrs
					if tone := strings.TrimSpace(args); tone != "" && tone != "note" {
						attrs = doc.MakeAttrs(doc.Field{Num: fieldTone, Value: doc.Text(tone)})
					}
					text := strings.TrimRight(body, "\n")
					var items []doc.Item
					if text != "" {
						items = []doc.Item{doc.TextItem(text, marks.Empty())}
					}
					para := doc.NewNodeWithID(allocID(), profile.Paragraph, doc.Attrs{}, "V", doc.InlineSlot(items...))
					return doc.NewNodeWithID(allocID(), calloutKind, attrs, "", doc.BlockSlot(para)), nil
				},
				Emit: func(n *doc.Node) (string, []syntax.KV, string, bool) {
					if n.Kind() != calloutKind {
						return "", nil, "", false
					}
					tone := "note"
					if v, ok := n.Attrs().Get(fieldTone); ok && v.Text() != "" {
						tone = v.Text()
					}
					var body strings.Builder
					for i, ch := range n.Slot(0).Children() {
						if i > 0 {
							body.WriteByte('\n')
						}
						body.WriteString(ch.Text())
					}
					return tone, nil, body.String(), true
				},
			},
		},
		Policy: calloutPolicy,
	}

	// 1. Compile bundle under CapsIn + calloutFeature.
	inBundle, err := Compile(vocab.CapsIn, nil, true, calloutFeature)
	if err != nil {
		t.Fatalf("Compile(CapsIn, calloutFeature) failed: %v", err)
	}
	if inBundle.Codec.Format() != syntax.FormatIn {
		t.Fatalf("inBundle codec format = %v, want FormatIn", inBundle.Codec.Format())
	}

	// 2. Parse a .in document containing a /callout block.
	src := []byte("/callout note\nRemember the tide.\n/\n")
	snap, err := inBundle.Codec.Parse(src)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	callout := snap.Root().Slot(0).Child(0)
	if callout.Kind() != calloutKind {
		t.Fatalf("parsed block kind = %v, want calloutKind (%v)", callout.Kind(), calloutKind)
	}
	para := callout.Slot(0).Child(0)

	// 3. Edit inside the callout via Engine: type text + invoke custom callout policy intent.
	eng := engine.New(snap, inBundle.Program, engine.Options{})
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	const v uint64 = 1
	eng.OpenView(v)
	if _, err := eng.Do(v, vocab.Input{Intent: vocab.Place{Stop: doc.CaretAt(doc.At(doc.SlotRef{Node: para.ID()}, para.Slot(0).Len()))}, At: now}); err != nil {
		t.Fatalf("placing caret inside callout failed: %v", err)
	}
	if _, err := eng.Do(v, vocab.Input{Intent: vocab.Type{Text: " Stay sharp."}, At: now.Add(time.Millisecond)}); err != nil {
		t.Fatalf("typing inside callout failed: %v", err)
	}
	if _, err := eng.Do(v, vocab.Input{Intent: toggleToneIntent{}, At: now.Add(time.Second)}); err != nil {
		t.Fatalf("custom callout intent failed: %v", err)
	}

	// 4. Emit back to .in v1 and verify round-trip output!
	var out bytes.Buffer
	if err := inBundle.Codec.Emit(&out, eng.Snapshot()); err != nil {
		t.Fatalf("Emit failed: %v", err)
	}
	want := "/callout warning\nRemember the tide. Stay sharp.\n/\n"
	if got := out.String(); got != want {
		t.Fatalf("emitted .in =\n%q\nwant\n%q", got, want)
	}

	// 5. Under CapsMarkdown, CapExtBlocks is OFF so calloutFeature is pruned out cleanly.
	mdBundle, err := Compile(vocab.CapsMarkdown, nil, true, calloutFeature)
	if err != nil {
		t.Fatalf("Compile(CapsMarkdown) failed: %v", err)
	}
	if mdBundle.Codec.Format() != syntax.FormatMarkdown {
		t.Fatalf("mdBundle codec format = %v, want FormatMarkdown", mdBundle.Codec.Format())
	}
	if _, ok := mdBundle.Schema.Kind(calloutKind); ok {
		t.Fatal("calloutKind must not be registered under CapsMarkdown")
	}

	// 6. Default-feature Compile caches per (caps, strict, values).
	b1, err := Compile(vocab.CapsIn, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := Compile(vocab.CapsIn, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if b1 != b2 {
		t.Fatal("Compile(CapsIn) should return cached *CompiledBundle")
	}
	bMD, err := Compile(vocab.CapsMarkdown, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if bMD == b1 || bMD.Codec.Format() != syntax.FormatMarkdown {
		t.Fatal("Compile(CapsMarkdown) must return distinct Markdown *CompiledBundle")
	}
}
