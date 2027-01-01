package manifest

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/engine"
	"github.com/caelyreth/incipit/internal/editor/policies/cjk"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policies/markdown"
	"github.com/caelyreth/incipit/internal/editor/policies/pairs"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policies/typography"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

func TestDeadOptionElimination(t *testing.T) {
	t.Parallel()

	// 1. cjk with both options disabled registers 0 rewrites.
	pCJK, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, cjk.Policy},
	}, policy.Values{
		"cjk.punctuation": false,
		"cjk.spacing":     false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(pCJK.Rewrites(policy.PhaseScript)); n != 0 {
		t.Fatalf("cjk disabled rewrites = %d, want 0", n)
	}

	// 2. typography with all 3 options disabled registers 0 rewrites.
	pTypo, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, typography.Policy},
	}, policy.Values{
		"typography.symbols":        false,
		"typography.punctuation":    false,
		"typography.quotePlacement": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(pTypo.Rewrites(policy.PhaseCharacters)); n != 0 {
		t.Fatalf("typography disabled rewrites = %d, want 0", n)
	}

	// 3. markdown with all options disabled registers 0 rules, 0 rewrites, 0 analyzers.
	pMD, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, markdown.Policy},
	}, policy.Values{
		"markdown.asterisks":   false,
		"markdown.underscores": false,
		"markdown.headings":    false,
		"markdown.lists":       false,
		"markdown.quotes":      false,
		"markdown.code":        false,
		"markdown.strike":      false,
		"markdown.rules":       false,
		"markdown.tables":      false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := pMD.RuleCount("markdown"); got != 0 {
		t.Fatalf("markdown disabled rules = %d, want 0", got)
	}
	if got := pMD.AnalyzerCount("markdown"); got != 0 {
		t.Fatalf("markdown disabled analyzers = %d, want 0", got)
	}
	if n := len(pMD.Rewrites(policy.PhaseStructure)); n != 0 {
		t.Fatalf("markdown disabled structure rewrites = %d, want 0", n)
	}

	// 3b. markdown compiled with CapsIn (no CapUnderscoreEmphasis) skips underscore rules.
	pMDIn, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, markdown.Policy},
		Caps:    vocab.CapsIn,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pMDAll, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, markdown.Policy},
		Caps:    vocab.CapsAll,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pMDIn.RuleCount("markdown") >= pMDAll.RuleCount("markdown") {
		t.Fatalf("markdown CapsIn rules (%d) should be fewer than CapsAll (%d)", pMDIn.RuleCount("markdown"), pMDAll.RuleCount("markdown"))
	}

	// 4. pairs with autoClose=false, overtype=false, quotes=false drops source-pair analyzer and open/quote rules.
	pPairsMin, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, pairs.Policy},
	}, policy.Values{
		"pairs.autoClose": false,
		"pairs.overtype":  false,
		"pairs.quotes":    false,
		"pairs.mates":     false,
	})
	if err != nil {
		t.Fatal(err)
	}
	pPairsFull, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, pairs.Policy},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pPairsMin.AnalyzerCount("pairs"); got != 1 {
		t.Fatalf("pairs with overtype=false analyzers = %d, want 1 (no source-pair)", got)
	}
	if pPairsMin.RuleCount("pairs") >= pPairsFull.RuleCount("pairs") {
		t.Fatalf("pairs minimal rules (%d) should be fewer than full (%d)", pPairsMin.RuleCount("pairs"), pPairsFull.RuleCount("pairs"))
	}
}

func TestSpellingDeadOptionElimination(t *testing.T) {
	// Not parallel: swaps global spelling checker.
	spelling.Use(nil)
	pNil, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, spelling.Policy},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pNil.AnalyzerCount(spelling.ID) != 0 || pNil.RuleCount(spelling.ID) != 0 ||
		len(pNil.Rewrites(policy.PhaseCharacters)) != 0 || len(pNil.Observers()) != 0 {
		t.Fatalf("spelling with nil checker registered analyzers=%d rules=%d rewrites=%d observers=%d, want all 0",
			pNil.AnalyzerCount(spelling.ID), pNil.RuleCount(spelling.ID),
			len(pNil.Rewrites(policy.PhaseCharacters)), len(pNil.Observers()))
	}

	spelling.Use(knows{"teh"})
	t.Cleanup(func() { spelling.Use(nil) })
	pOff, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, spelling.Policy},
	}, policy.Values{
		"spelling.correct": false,
		"spelling.predict": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	pOn, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, spelling.Policy},
	}, policy.Values{
		"spelling.correct": true,
		"spelling.predict": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pOff.Rewrites(policy.PhaseCharacters)) != 0 {
		t.Fatalf("spelling with correct=false registered %d rewrites, want 0", len(pOff.Rewrites(policy.PhaseCharacters)))
	}
	if pOff.RuleCount(spelling.ID) >= pOn.RuleCount(spelling.ID) {
		t.Fatalf("spelling off rules (%d) should be fewer than on (%d)", pOff.RuleCount(spelling.ID), pOn.RuleCount(spelling.ID))
	}
	if len(pOff.Observers()) >= len(pOn.Observers()) {
		t.Fatalf("spelling off observers (%d) should be fewer than on (%d)", len(pOff.Observers()), len(pOn.Observers()))
	}
}

// TestSpellingReusesCachedRoleTagFactsOncePerEdit verifies that with
// autocorrect, typingWord, predict, spelling analyzer, and presentation all
// active, tag scanning runs at most 1x per keystroke (5x -> 1x).
func TestSpellingReusesCachedRoleTagFactsOncePerEdit(t *testing.T) {
	// Not parallel: swaps global spelling checker.
	spelling.Use(corrector{knows: knows{"teh"}, fix: map[string]string{"teh": "the"}})
	t.Cleanup(func() { spelling.Use(nil) })

	var tagScans atomic.Int64
	type spyTag struct{ Name string }
	spyTags := policy.Define("spytags", func(p *policy.P) {
		fk := policy.Facts[spyTag](p, "tag",
			policy.Styles(profile.GroupTag),
			policy.Provides(func(policy.At[spyTag]) vocab.Tag { return struct{}{} }, vocab.RoleTag),
		)
		p.Analyze(policy.Lines, func(u *policy.Unit, e *policy.Emit) {
			tagScans.Add(1)
			for _, tg := range syntax.ScanTags(u.LineSlice(), u.From) {
				e.Fact(fk.Span(tg.From, tg.To, spyTag{Name: tg.Name}))
			}
		}, []policy.FactID{fk.Kind()},
			policy.Where(func(u *policy.Unit) bool { return !u.Spec.Literal && u.Spec.Marks != nil }))
	})

	prog, err := policy.Compile(policy.Manifest{
		Profile: profile.Profile,
		Enabled: []*policy.Policy{core.Policy, spyTags, spelling.Policy},
	}, policy.Values{
		"spelling.correct":         true,
		"spelling.predict":         true,
		"spelling.predictNextWord": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := profile.EmptyPage(1, 5, doc.NewInterner())
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(snap, prog, engine.Options{})
	e.OpenView(1)
	now := time.Unix(10, 0)

	// Type "#teh" then finish with a space (triggers autocorrect, observeTypingWord,
	// observePredict, spelling.analyze, and Present).
	for _, r := range "#teh" {
		now = now.Add(100 * time.Millisecond)
		if _, err := e.Do(1, vocab.Input{Intent: vocab.Type{Text: string(r)}, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	tagScans.Store(0)
	now = now.Add(100 * time.Millisecond)
	if _, err := e.Do(1, vocab.Input{Intent: vocab.Type{Text: " "}, At: now}); err != nil {
		t.Fatal(err)
	}
	v, _ := e.View(1)
	_ = e.Present(1, []doc.ID{v.Selection.Head.Pos.Node})
	_ = e.Decorations(1)

	// #teh must NOT have been autocorrected to #the.
	if got := e.Snapshot().Root().Slot(0).Child(0).Text(); got != "#teh " {
		t.Fatalf("text = %q, want %q (tag should be skipped by autocorrect)", got, "#teh ")
	}
	// Tag analyzer must have scanned the edited line EXACTLY ONCE across
	// autocorrect + observeTypingWord + observePredict + spelling.analyze + Present!
	if got := tagScans.Load(); got != 1 {
		t.Fatalf("tagScans on space keystroke + Present = %d, want 1", got)
	}
}
