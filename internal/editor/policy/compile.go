package policy

import (
	"fmt"
	"math/bits"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// CoreID is the core policy's id. Core is implicitly below every policy
// and cannot be disabled.
const CoreID = "core"

// Order is a manifest precedence entry.
type Order struct {
	over      bool
	a, b      *Policy
	qualifier any
	phase     doc.Phase
}

// Over gives a's rules precedence over b's where both match. The
// qualifier narrows where: a role, where either rule stands at it; a
// Subject, where both do; a vocab.IntentKind, for both; or nil for
// everywhere.
func Over(a, b *Policy, qualifier any) Order {
	return Order{over: true, a: a, b: b, qualifier: qualifier}
}

// RunsBefore runs a's rewrites before b's in a phase.
func RunsBefore(a, b *Policy, phase doc.Phase) Order { return Order{a: a, b: b, phase: phase} }

// Manifest is the composition root's declaration: the policies, in order,
// and their precedence. It is the only code that names more than one
// policy.
type Manifest struct {
	Enabled []*Policy
	Resolve []Order
	// Strict makes a rewrite's undeclared records errors. Tests set it; a
	// host may.
	Strict bool
	// Profile is the document profile the program edits.
	Profile vocab.Profile
	// Caps are the format capabilities enabled for this compile. Zero
	// defaults to vocab.CapsAll.
	Caps vocab.CapabilitySet
}

// OptionInfo is an option in the catalog.
type OptionInfo struct {
	Key     string
	Kind    OptionKind
	Default any
	Choices []any
	// ChoiceLabels are the choices' label keys, in Choices' order.
	ChoiceLabels []string
	Min, Max     int
	Label        string
	Description  string
	Group        string
	Requires     []Requirement
}

// PolicyInfo is a policy in the catalog.
type PolicyInfo struct {
	ID      string
	Enabled bool
	// Label and Description are the card's text keys.
	Label, Description string
	Options            []OptionInfo
	Showcase           *Showcase
	// Unlisted policies have no card in Settings (P.Unlisted).
	Unlisted bool
}

// Catalog lists policies, their options and the commands, for the
// settings UI and the keymap. It holds every listed policy's, enabled or
// not, so a person's keys and values outlive turning a policy off.
type Catalog struct {
	Policies []PolicyInfo
	Commands []Command
}

// Report is the compile report.
type Report struct {
	Errors []string
	// Dropped rules need facts no enabled analyzer produces.
	Dropped []string
	// Shadowed rules can never run: a rule before them answers wherever
	// they would, unless it passes.
	Shadowed []string
}

func (r *Report) errorf(format string, args ...any) {
	r.Errors = append(r.Errors, fmt.Sprintf(format, args...))
}

func (r *Report) String() string {
	var b strings.Builder
	for _, s := range r.Errors {
		fmt.Fprintf(&b, "error: %s\n", s)
	}
	for _, s := range r.Dropped {
		fmt.Fprintf(&b, "dropped: %s\n", s)
	}
	for _, s := range r.Shadowed {
		fmt.Fprintf(&b, "shadowed: %s\n", s)
	}
	return b.String()
}

// CompileError carries the report of a failed compile.
type CompileError struct{ Report *Report }

func (e *CompileError) Error() string {
	return "policy: compile failed:\n" + strings.Join(e.Report.Errors, "\n")
}

type tableKey struct {
	intent vocab.IntentKind
	scope  Scope
}

// factMask is a compact, value-comparable bitmask over Program.scopeKinds.
// Up to 128 scope fact kinds fit without allocation; >128 falls back to all.
type factMask struct {
	lo, hi uint64
	all    bool
}

func (m factMask) empty() bool { return m.lo == 0 && m.hi == 0 && !m.all }

func (m factMask) or(o factMask) factMask {
	return factMask{lo: m.lo | o.lo, hi: m.hi | o.hi, all: m.all || o.all}
}

const (
	crossDirBack uint8 = 1 << iota
	crossDirFwd
)

type factKeyLookup struct {
	intent vocab.IntentKind
	fact   FactID
	key    any
}

// Program is a compiled, immutable policy program. Its stack cache is an
// internal memo; all rule dispatch tables are immutable and lock-free.
type Program struct {
	version  uint64
	strict   bool
	profile  vocab.Profile
	caps     vocab.CapabilitySet
	policies []*P
	rank     map[string]int
	orders   []Order

	rules           []*rule
	phases          map[doc.Phase][]*rewrite
	phaseRewriters  map[doc.Phase][]Rewriter
	phaseHasAnyKind map[doc.Phase]bool
	phaseHasAnyCls  map[doc.Phase]bool
	phaseMasks      map[doc.Phase]TriggerMask
	observers       []*observer
	compiledObs     []Observer
	analyzerOf      map[FactID]*analyzer
	// analyzing are the policies with analyzers, in compile order.
	analyzing      []string
	projectingPols []int
	factDecls      map[FactID]*factDecl
	roleFacts  [16][]FactID
	scopeKinds []FactID
	scopeIdx   map[FactID]int
	allMask    factMask
	paintMask  factMask

	// Precomputed intent/character demand masks for stackAt and crossPhase.
	neededFacts       []factMask
	crossFacts        []factMask
	crossDirs         []uint8
	typeCharFacts     [128]factMask
	typeOtherFacts    factMask
	typeCharCross     [128]factMask
	typeOtherCross    factMask
	typeCharCrossDirs [128]uint8
	typeOtherCrossDir uint8
	guideDemand       factMask
	guideCrossDirs    uint8

	// Lock-free dense flat dispatch tables, indexed by [coreInt] (0=feature, 1=core).
	slotRules    [2][][]*rule
	nodeRules    [2][][][]*rule
	factRules    [2][][][]*rule
	factKeyRules [2]map[factKeyLookup][]*rule
	annRules     [2][][][]*rule
	crossRules   [][]*rule
	nodeKeyTable [][]Scope

	annotation map[annotationKey]AnnotationCheck
	commands   map[vocab.CommandID]Command
	catalog    Catalog
	report     *Report
	grouping   func(prev, next *doc.Entry) bool
	guides     []Guide
	offered    []OfferedGroup
	states     []stateDecl

	paints         []Paint
	projecting     []FactID
	styling        []Styling
	decorations    []Decoration
	suppressGuides map[AnnotationKind]bool

	stackMu sync.Mutex
	stacks  map[stackKey]*Stack
}

type annotationKey struct {
	kind  AnnotationKind
	owner string
}

var programVersion atomic.Uint64

// Version identifies the program; presentation keys include it.
func (p *Program) Version() uint64 { return p.version }

// Profile is the document profile the program edits; nil when none.
func (p *Program) Profile() vocab.Profile { return p.profile }

// Caps are the format capabilities enabled for this program.
func (p *Program) Caps() vocab.CapabilitySet { return p.caps }

// Report is the compile report.
func (p *Program) Report() *Report { return p.report }

// Catalog is the program's catalog.
func (p *Program) Catalog() Catalog { return p.catalog }

// Command resolves a command id to its intent.
func (p *Program) Command(id vocab.CommandID) (Command, bool) {
	c, ok := p.commands[id]
	return c, ok
}

// Rewrites returns the rewrites of a phase, in order.
func (p *Program) Rewrites(ph doc.Phase) []Rewriter {
	return p.phaseRewriters[ph]
}

// PhaseMayMatch reports whether any rewrite in ph could match a journal with
// bitmask jm (O(1) bitwise gate).
func (p *Program) PhaseMayMatch(ph doc.Phase, jm doc.Mask) bool {
	if jm == 0 || len(p.phaseRewriters[ph]) == 0 {
		return false
	}
	pm := p.phaseMasks[ph]
	if !p.phaseHasAnyKind[ph] && jm&pm.Kinds == 0 {
		return false
	}
	if !p.phaseHasAnyCls[ph] && jm&pm.Classes == 0 {
		return false
	}
	return true
}

// Observers returns the observers, in order.
func (p *Program) Observers() []Observer {
	return p.compiledObs
}

// Grouping is the history grouping function, or nil.
func (p *Program) Grouping() func(prev, next *doc.Entry) bool { return p.grouping }

// Styling is a fact kind whose facts style the text they span (Styles, StylesBy).
type Styling struct {
	Kind  FactID
	Group func(Fact) vocab.Group
}

// Paints and Decorations are presentation contributions; Projecting are
// the fact kinds whose facts may be glyphs, and Styled those whose facts
// style their text.
func (p *Program) Projecting() []FactID      { return p.projecting }
func (p *Program) Styled() []Styling         { return p.styling }
func (p *Program) Decorations() []Decoration { return p.decorations }
func (p *Program) Guides() []Guide           { return p.guides }

// GuideCrossesForward reports whether any registered guide command has a
// forward crossing rule.
func (p *Program) GuideCrossesForward() bool { return p.guideCrossDirs&crossDirFwd != 0 }

// GuideFactTouches reports whether any fact demanded by any registered guide
// command holds, ends at, or starts at caret.
func (p *Program) GuideFactTouches(store *Store, r doc.Reader, view *View, caret doc.Caret) bool {
	if p.guideDemand.empty() {
		return false
	}
	facts := p.factsForMask(store, r, view, caret.Pos.Ref(), p.guideDemand)
	for i := range facts {
		if facts[i].Holds(caret) || facts[i].Ends(caret) || facts[i].Starts(caret) {
			return true
		}
	}
	return false
}
// Strict reports whether undeclared rewrite records are rejected.
func (p *Program) Strict() bool { return p.strict }

// RuleCount returns the number of compiled rules registered by policyID
// (or total across all policies when policyID is empty).
func (p *Program) RuleCount(policyID string) int {
	if policyID == "" {
		return len(p.rules)
	}
	n := 0
	for _, r := range p.rules {
		if r.policy == policyID {
			n++
		}
	}
	return n
}

// AnalyzerCount returns the number of compiled analyzers registered by policyID
// (or total across all policies when policyID is empty).
func (p *Program) AnalyzerCount(policyID string) int {
	n := 0
	for _, pol := range p.policies {
		if policyID == "" || pol.policy.id == policyID {
			n += len(pol.analyzers)
		}
	}
	return n
}

// HasAnnotationKind reports whether annotations of k survive in this
// program: only while a policy declaring k is enabled.
func (p *Program) HasAnnotationKind(k AnnotationKind) bool {
	for key := range p.annotation {
		if key.kind == k {
			return true
		}
	}
	return false
}

// SuppressesGuides reports whether any active annotation in anns suppresses
// competing key guides.
func (p *Program) SuppressesGuides(anns Annotations) bool {
	if len(p.suppressGuides) == 0 || anns.Len() == 0 {
		return false
	}
	for _, a := range anns.All() {
		if p.suppressGuides[a.Kind] {
			return true
		}
	}
	return false
}

// CheckAnnotation runs the owner's re-check of an annotation.
func (p *Program) CheckAnnotation(r doc.Reader, a Annotation) bool {
	check, ok := p.annotation[annotationKey{kind: a.Kind, owner: a.Owner}]
	if !ok || check == nil {
		return true
	}
	return check(r, a)
}

// Compile builds every enabled policy with its option values, resolves,
// lowers and checks, and emits a program.
func Compile(m Manifest, values Values) (*Program, error) {
	caps := m.Caps
	if caps == 0 {
		caps = vocab.CapsAll
	}
	prog := &Program{
		version:        programVersion.Add(1),
		strict:         m.Strict,
		profile:        m.Profile,
		caps:           caps,
		rank:           map[string]int{},
		orders:         m.Resolve,
		phases:          map[doc.Phase][]*rewrite{},
		phaseRewriters:  map[doc.Phase][]Rewriter{},
		phaseHasAnyKind: map[doc.Phase]bool{},
		phaseHasAnyCls:  map[doc.Phase]bool{},
		phaseMasks:      map[doc.Phase]TriggerMask{},
		analyzerOf:      map[FactID]*analyzer{},
		factDecls:      map[FactID]*factDecl{},
		scopeIdx:       map[FactID]int{},
		annotation:     map[annotationKey]AnnotationCheck{},
		suppressGuides: map[AnnotationKind]bool{},
		commands:       map[vocab.CommandID]Command{},
		stacks:         map[stackKey]*Stack{},
	}
	table := map[tableKey][]*rule{}
	rep := &Report{}
	prog.report = rep

	// Build.
	seen := map[string]bool{}
	hasCore := false
	for i, pol := range m.Enabled {
		if seen[pol.id] {
			rep.errorf("policy %s listed twice", pol.id)
			continue
		}
		seen[pol.id] = true
		enabled := true
		if v, ok := values[EnabledKey(pol.id)].(bool); ok && pol.id != CoreID {
			enabled = v
		}
		p := &P{policy: pol, values: values, caps: caps}
		pol.build(p)
		info := PolicyInfo{ID: pol.id, Enabled: enabled, Label: pol.meta.label, Description: pol.meta.description, Showcase: p.showcase, Unlisted: p.unlisted}
		info.Options = append(info.Options, OptionInfo{Key: EnabledKey(pol.id), Kind: OptionBool, Default: true, Label: "settings." + pol.id + ".enabled"})
		for _, o := range p.options {
			info.Options = append(info.Options, OptionInfo{Key: o.Key, Kind: o.Kind, Default: o.Default, Choices: o.Choices, ChoiceLabels: o.ChoiceLabels,
				Min: o.Min, Max: o.Max, Label: o.meta.label, Description: o.meta.description, Group: o.meta.group, Requires: o.meta.requires})
		}
		prog.catalog.Policies = append(prog.catalog.Policies, info)
		prog.catalog.Commands = append(prog.catalog.Commands, p.commands...)
		if !enabled {
			continue
		}
		for _, err := range p.errs {
			rep.errorf("%v", err)
		}
		prog.rank[pol.id] = i
		prog.policies = append(prog.policies, p)
		if pol.id == CoreID {
			hasCore = true
		}
	}
	if !hasCore {
		rep.errorf("the manifest has no core policy")
	}

	// Resolve fact kinds, analyzers and annotation kinds.
	for _, p := range prog.policies {
		for _, d := range p.facts {
			prog.factDecls[d.kind] = d
			if d.projects {
				prog.projecting = append(prog.projecting, d.kind)
			}
			if fn := d.styleOf; fn != nil {
				prog.styling = append(prog.styling, Styling{Kind: d.kind, Group: func(f Fact) vocab.Group { return fn(f.Data) }})
			}
		}
		for _, a := range p.analyzers {
			if !slices.Contains(prog.analyzing, a.policy) {
				prog.analyzing = append(prog.analyzing, a.policy)
			}
			for _, k := range a.kinds {
				if prev, ok := prog.analyzerOf[k]; ok && prev != a {
					rep.errorf("fact %s has two analyzers", k)
				}
				prog.analyzerOf[k] = a
			}
		}
		for _, d := range p.annotations {
			key := annotationKey{kind: d.kind, owner: p.policy.id}
			if _, ok := prog.annotation[key]; ok {
				rep.errorf("policy %s declares annotation %s twice", p.policy.id, d.kind)
				continue
			}
			prog.annotation[key] = d.check
		}
		for _, k := range p.suppressGuides {
			prog.suppressGuides[k] = true
		}
		for _, c := range p.commands {
			if _, ok := prog.commands[c.ID]; ok {
				rep.errorf("command %s declared twice", c.ID)
			}
			prog.commands[c.ID] = c
		}
		if p.grouping != nil {
			if prog.grouping != nil {
				rep.errorf("two policies declare history grouping")
			}
			prog.grouping = p.grouping
		}
		prog.paints = append(prog.paints, p.paints...)
		prog.guides = append(prog.guides, p.guides...)
		prog.decorations = append(prog.decorations, p.decorations...)
	}
	// Precompute role -> providing FactIDs for O(1) zero-alloc lookups.
	for k, d := range prog.factDecls {
		for _, r := range d.roles {
			if int(r) < len(prog.roleFacts) {
				prog.roleFacts[r] = append(prog.roleFacts[r], k)
			}
		}
	}
	for r := range prog.roleFacts {
		slices.Sort(prog.roleFacts[r])
	}
	// Fold declared role-fact dependencies into each analyzer's cache config
	// so toggling a role-providing policy invalidates dependent caches.
	for _, p := range prog.policies {
		for _, a := range p.analyzers {
			if len(a.reads) == 0 {
				continue
			}
			var b strings.Builder
			b.WriteString(a.config)
			for _, r := range a.reads {
				fmt.Fprintf(&b, "|role:%d=%v", r, prog.factKindsProviding(r))
			}
			a.config = b.String()
		}
	}
	produced := func(k FactID) bool { _, ok := prog.analyzerOf[k]; return ok }
	roleProvided := func(r vocab.RoleID) bool {
		if len(prog.kindsProviding(r)) > 0 {
			return true
		}
		for k, d := range prog.factDecls {
			if slices.Contains(d.roles, r) && produced(k) {
				return true
			}
		}
		return false
	}
	needs := func(s Scope) (string, bool) {
		switch s.Class {
		case ScopeFact:
			if !produced(FactID(s.ID)) {
				return s.String(), false
			}
		case ScopeRole:
			if !roleProvided(vocab.RoleID(s.ID)) {
				return s.String(), false
			}
		}
		return "", true
	}

	// Index rules by the scopes their places are found at.
	scopeKinds := map[FactID]bool{}
	for _, p := range prog.policies {
	rules:
		for _, r := range p.rules {
			var scopes []Scope
			for _, a := range r.alts {
				scopes = append(scopes, a.scope)
			}
			for _, c := range r.conds {
				scopes = append(scopes, c.scopes...)
			}
			for _, s := range scopes {
				if what, ok := needs(s); !ok {
					rep.Dropped = append(rep.Dropped, fmt.Sprintf("%s: nothing produces %s", r.id(), what))
					continue rules
				}
			}
			for _, s := range scopes {
				prog.noteScopeKinds(s, scopeKinds)
			}
			prog.rules = append(prog.rules, r)
			var indexed []Scope
			for _, a := range r.alts {
				if s := a.index(); !slices.Contains(indexed, s) {
					indexed = append(indexed, s)
					key := tableKey{intent: r.match.kind, scope: s}
					table[key] = append(table[key], r)
				}
			}
		}
	}
	for _, pt := range prog.paints {
		for _, a := range pt.alts {
			prog.noteScopeKinds(a.scope, scopeKinds)
		}
	}
	for k := range scopeKinds {
		prog.scopeKinds = append(prog.scopeKinds, k)
	}
	slices.Sort(prog.scopeKinds)
	for i, k := range prog.scopeKinds {
		prog.scopeIdx[k] = i
		prog.allMask = prog.allMask.or(prog.factBit(k))
	}
	for _, pt := range prog.paints {
		for _, a := range pt.alts {
			prog.paintMask = prog.paintMask.or(prog.scopeFactMask(a.scope))
		}
	}
	for key, rs := range table {
		slices.SortStableFunc(rs, prog.precedes)
		table[key] = rs
	}
	prog.buildDispatchTables(table)
	prog.buildDemandTables()

	// Rewrites and observers.
	for _, p := range prog.policies {
		for _, r := range p.rewrites {
			if r.fn == nil {
				rep.errorf("rewrite %s has no function", r.id())
				continue
			}
			r.mask = r.trigger.Mask()
			prog.phases[r.phase] = append(prog.phases[r.phase], r)
		}
		for _, o := range p.observers {
			o.mask = o.trigger.Mask()
			prog.observers = append(prog.observers, o)
		}
	}
	for ph, rs := range prog.phases {
		ordered := prog.orderRewrites(ph, rs, rep)
		prog.phases[ph] = ordered
		rws := make([]Rewriter, len(ordered))
		var pm TriggerMask
		for i, r := range ordered {
			rws[i] = Rewriter{r: r}
			if r.mask.Kinds == 0 {
				prog.phaseHasAnyKind[ph] = true
			} else {
				pm.Kinds |= r.mask.Kinds
			}
			if r.mask.Classes == 0 {
				prog.phaseHasAnyCls[ph] = true
			} else {
				pm.Classes |= r.mask.Classes
			}
		}
		prog.phaseRewriters[ph] = rws
		prog.phaseMasks[ph] = pm
	}
	prog.compiledObs = make([]Observer, len(prog.observers))
	for i, o := range prog.observers {
		prog.compiledObs[i] = Observer{o: o}
	}
	// Precompute analyzing policy indices that own projecting facts (for
	// projecting-only stop caches).
	projSeen := map[int]bool{}
	for _, fk := range prog.projecting {
		if a, ok := prog.analyzerOf[fk]; ok {
			if idx := slices.Index(prog.analyzing, a.policy); idx >= 0 && !projSeen[idx] {
				projSeen[idx] = true
				prog.projectingPols = append(prog.projectingPols, idx)
			}
		}
	}
	slices.Sort(prog.projectingPols)

	prog.compileOffers(rep)
	for _, g := range prog.guides {
		cmd, ok := prog.commands[g.Command]
		if !ok {
			rep.errorf("a guide shows %s, which no enabled policy declares", g.Command)
			continue
		}
		prog.guideDemand = prog.guideDemand.or(prog.intentDemand(cmd.Intent))
		cm, cd := prog.crossDemand(cmd.Intent)
		prog.guideDemand = prog.guideDemand.or(cm)
		prog.guideCrossDirs |= cd
	}
	prog.check(table, rep)
	if len(rep.Errors) > 0 {
		return prog, &CompileError{Report: rep}
	}
	return prog, nil
}

func (p *Program) factBit(k FactID) factMask {
	i, ok := p.scopeIdx[k]
	if !ok {
		return factMask{}
	}
	switch {
	case i < 64:
		return factMask{lo: 1 << uint(i)}
	case i < 128:
		return factMask{hi: 1 << uint(i-64)}
	default:
		return factMask{all: true}
	}
}

func (p *Program) scopeFactMask(s Scope) factMask {
	var m factMask
	switch s.Class {
	case ScopeFact:
		m = m.or(p.factBit(FactID(s.ID)))
	case ScopeRole:
		for k, d := range p.factDecls {
			if slices.Contains(d.roles, vocab.RoleID(s.ID)) {
				if _, ok := p.analyzerOf[k]; ok {
					m = m.or(p.factBit(k))
				}
			}
		}
	}
	return m
}

func (p *Program) buildDemandTables() {
	maxIntent := vocab.IntentKind(0)
	for _, k := range vocab.IntentKinds() {
		if k > maxIntent {
			maxIntent = k
		}
	}
	for _, r := range p.rules {
		if r.match.kind > maxIntent {
			maxIntent = r.match.kind
		}
	}
	nIntents := int(maxIntent) + 1
	p.neededFacts = make([]factMask, nIntents)
	p.crossFacts = make([]factMask, nIntents)
	p.crossDirs = make([]uint8, nIntents)

	for _, r := range p.rules {
		var stackMask, crossMask factMask
		var cDirs uint8
		for _, a := range r.alts {
			if a.how == placeCross {
				crossMask = crossMask.or(p.scopeFactMask(a.scope))
				if a.dir == vocab.Backward {
					cDirs |= crossDirBack
				} else if a.dir == vocab.Forward {
					cDirs |= crossDirFwd
				}
			} else {
				stackMask = stackMask.or(p.scopeFactMask(a.scope))
			}
		}
		ik := r.match.kind
		p.neededFacts[ik] = p.neededFacts[ik].or(stackMask)
		p.crossFacts[ik] = p.crossFacts[ik].or(crossMask)
		p.crossDirs[ik] |= cDirs

		if ik != vocab.IntentType {
			continue
		}
		addASCII := func(b byte) {
			p.typeCharFacts[b] = p.typeCharFacts[b].or(stackMask)
			p.typeCharCross[b] = p.typeCharCross[b].or(crossMask)
			p.typeCharCrossDirs[b] |= cDirs
		}
		addOther := func() {
			p.typeOtherFacts = p.typeOtherFacts.or(stackMask)
			p.typeOtherCross = p.typeOtherCross.or(crossMask)
			p.typeOtherCrossDir |= cDirs
		}
		switch {
		case r.match.texts != nil:
			for _, t := range r.match.texts {
				if r.match.class != 0 && vocab.FirstClass(t)&r.match.class == 0 {
					continue
				}
				if len(t) == 1 && t[0] < 128 {
					addASCII(t[0])
				} else {
					addOther()
				}
			}
		case r.match.class != 0:
			for b := range 128 {
				if vocab.ClassOf(rune(b))&r.match.class != 0 {
					addASCII(byte(b))
				}
			}
			addOther()
		default:
			for b := range 128 {
				addASCII(byte(b))
			}
			addOther()
		}
	}
}

func (p *Program) intentDemand(in vocab.Intent) factMask {
	if t, ok := in.(vocab.Type); ok {
		if len(t.Text) == 1 && t.Text[0] < 128 {
			return p.typeCharFacts[t.Text[0]]
		}
		return p.typeOtherFacts
	}
	ik := int(in.Kind())
	if ik < len(p.neededFacts) {
		return p.neededFacts[ik]
	}
	return factMask{}
}

func (p *Program) crossDemand(in vocab.Intent) (factMask, uint8) {
	if t, ok := in.(vocab.Type); ok {
		if len(t.Text) == 1 && t.Text[0] < 128 {
			return p.typeCharCross[t.Text[0]], p.typeCharCrossDirs[t.Text[0]]
		}
		return p.typeOtherCross, p.typeOtherCrossDir
	}
	ik := int(in.Kind())
	if ik < len(p.crossDirs) {
		return p.crossFacts[ik], p.crossDirs[ik]
	}
	return factMask{}, 0
}

func (p *Program) buildDispatchTables(table map[tableKey][]*rule) {
	maxIntent := vocab.IntentKind(0)
	maxKind := doc.Kind(0)
	maxFact := FactID(0)
	maxAnn := uint32(0)

	for _, k := range vocab.IntentKinds() {
		if k > maxIntent {
			maxIntent = k
		}
	}
	if p.profile != nil {
		for _, k := range p.profile.Schema().Kinds() {
			if k > maxKind {
				maxKind = k
			}
		}
	}
	for fk := range p.factDecls {
		if fk > maxFact {
			maxFact = fk
		}
	}
	for ak := range p.annotation {
		if ak.kind.ID() > maxAnn {
			maxAnn = ak.kind.ID()
		}
	}
	for tk := range table {
		if tk.intent > maxIntent {
			maxIntent = tk.intent
		}
		switch tk.scope.Class {
		case ScopeNode:
			if doc.Kind(tk.scope.ID) > maxKind {
				maxKind = doc.Kind(tk.scope.ID)
			}
		case ScopeFact:
			if FactID(tk.scope.ID) > maxFact {
				maxFact = FactID(tk.scope.ID)
			}
		case ScopeAnnotation:
			if tk.scope.ID > maxAnn {
				maxAnn = tk.scope.ID
			}
		}
	}

	nIntents := int(maxIntent) + 1
	p.crossRules = make([][]*rule, nIntents)
	for ik := vocab.IntentKind(1); ik <= maxIntent; ik++ {
		p.crossRules[ik] = table[tableKey{intent: ik, scope: crossScope}]
	}

	// Precompute nodeKeys per doc.Kind.
	p.nodeKeyTable = make([][]Scope, int(maxKind)+1)
	for k := doc.Kind(0); k <= maxKind; k++ {
		keys := []Scope{nodeScope(k)}
		for _, r := range p.nodeRoles(k) {
			keys = append(keys, roleScope(r))
		}
		p.nodeKeyTable[k] = keys
	}

	mergeFor := func(scopes []Scope, ik vocab.IntentKind, core bool) []*rule {
		var rs []*rule
		for _, s := range scopes {
			for _, r := range table[tableKey{intent: ik, scope: s}] {
				if (r.policy == CoreID) == core && !slices.Contains(rs, r) {
					rs = append(rs, r)
				}
			}
		}
		if len(rs) > 1 {
			slices.SortStableFunc(rs, p.precedes)
		}
		return rs
	}

	for ci := range 2 {
		core := ci == 1

		// Slot rules.
		p.slotRules[ci] = make([][]*rule, nIntents)
		for ik := vocab.IntentKind(1); ik <= maxIntent; ik++ {
			if rs := mergeFor([]Scope{slotScope}, ik, core); len(rs) > 0 {
				p.slotRules[ci][ik] = rs
			}
		}

		// Node rules (node + its profile roles pre-merged).
		p.nodeRules[ci] = make([][][]*rule, int(maxKind)+1)
		for k := doc.Kind(0); k <= maxKind; k++ {
			var byIntent [][]*rule
			for ik := vocab.IntentKind(1); ik <= maxIntent; ik++ {
				if rs := mergeFor(p.nodeKeyTable[k], ik, core); len(rs) > 0 {
					if byIntent == nil {
						byIntent = make([][]*rule, nIntents)
					}
					byIntent[ik] = rs
				}
			}
			p.nodeRules[ci][k] = byIntent
		}

		// Fact rules (unkeyed fact + its declared roles pre-merged).
		p.factRules[ci] = make([][][]*rule, int(maxFact)+1)
		for fk := FactID(1); fk <= maxFact; fk++ {
			scopes := []Scope{factScope(fk)}
			if d, ok := p.factDecls[fk]; ok {
				for _, r := range d.roles {
					scopes = append(scopes, roleScope(r))
				}
			}
			var byIntent [][]*rule
			for ik := vocab.IntentKind(1); ik <= maxIntent; ik++ {
				if rs := mergeFor(scopes, ik, core); len(rs) > 0 {
					if byIntent == nil {
						byIntent = make([][]*rule, nIntents)
					}
					byIntent[ik] = rs
				}
			}
			p.factRules[ci][fk] = byIntent
		}

		// Keyed fact rules (keyed fact + unkeyed fact + declared roles pre-merged).
		for tk := range table {
			if tk.scope.Class != ScopeFact || tk.scope.Key == nil {
				continue
			}
			fk := FactID(tk.scope.ID)
			scopes := []Scope{factScope(fk), tk.scope}
			if d, ok := p.factDecls[fk]; ok {
				for _, r := range d.roles {
					scopes = append(scopes, roleScope(r))
				}
			}
			if rs := mergeFor(scopes, tk.intent, core); len(rs) > 0 {
				if p.factKeyRules[ci] == nil {
					p.factKeyRules[ci] = map[factKeyLookup][]*rule{}
				}
				p.factKeyRules[ci][factKeyLookup{intent: tk.intent, fact: fk, key: tk.scope.Key}] = rs
			}
		}

		// Annotation rules.
		p.annRules[ci] = make([][][]*rule, int(maxAnn)+1)
		for id := uint32(1); id <= maxAnn; id++ {
			sc := []Scope{{Class: ScopeAnnotation, ID: id}}
			var byIntent [][]*rule
			for ik := vocab.IntentKind(1); ik <= maxIntent; ik++ {
				if rs := mergeFor(sc, ik, core); len(rs) > 0 {
					if byIntent == nil {
						byIntent = make([][]*rule, nIntents)
					}
					byIntent[ik] = rs
				}
			}
			p.annRules[ci][id] = byIntent
		}
	}
}

func (p *Program) factsForMask(store *Store, r doc.Reader, view *View, ref doc.SlotRef, mask factMask) []Fact {
	if mask.empty() {
		return nil
	}
	if mask.all {
		return p.scopeFacts(store, r, view, ref)
	}
	var all []Fact
	for m := mask.lo; m != 0; m &= m - 1 {
		idx := bits.TrailingZeros64(m)
		all = append(all, p.facts(store, r, view, ref, p.scopeKinds[idx])...)
	}
	for m := mask.hi; m != 0; m &= m - 1 {
		idx := 64 + bits.TrailingZeros64(m)
		all = append(all, p.facts(store, r, view, ref, p.scopeKinds[idx])...)
	}
	if len(all) > 1 {
		sortFacts(all)
	}
	return all
}

// nodeRoles are the roles a node kind provides in the profile.
func (p *Program) nodeRoles(k doc.Kind) []vocab.RoleID {
	if p.profile == nil {
		return nil
	}
	return p.profile.Roles(k)
}

// nodeRole is n's implementation of role in the profile. A profile
// providing a role with what does not implement it is a programming
// error, as two meanings for one group are.
func (p *Program) nodeRole(r doc.Reader, n *doc.Node, role vocab.RoleID) (any, bool) {
	if p.profile == nil {
		return nil, false
	}
	v, ok := p.profile.Role(r, n, role)
	if ok && !reflect.TypeOf(v).Implements(role.Type()) {
		panic(fmt.Sprintf("policy: the profile provides %s for kind %d with %T", role, n.Kind(), v))
	}
	return v, ok
}

// factKindsProviding are the fact kinds that provide a role (O(1), zero-alloc).
func (p *Program) factKindsProviding(r vocab.RoleID) []FactID {
	if int(r) < len(p.roleFacts) {
		return p.roleFacts[r]
	}
	return nil
}

// roleFactsOf returns the cached facts of all fact kinds providing role r in
// slot ref. When a single kind provides r, its cached slice is returned
// directly without copying.
func (p *Program) roleFactsOf(store *Store, r doc.Reader, view *View, ref doc.SlotRef, role vocab.RoleID) []Fact {
	kinds := p.factKindsProviding(role)
	switch len(kinds) {
	case 0:
		return nil
	case 1:
		return p.facts(store, r, view, ref, kinds[0])
	default:
		var out []Fact
		for _, k := range kinds {
			out = append(out, p.facts(store, r, view, ref, k)...)
		}
		sortFacts(out)
		return out
	}
}

func (p *Program) kindsProviding(r vocab.RoleID) []doc.Kind {
	var out []doc.Kind
	if p.profile == nil {
		return nil
	}
	for _, k := range p.profile.Schema().Kinds() {
		if slices.Contains(p.nodeRoles(k), r) {
			out = append(out, k)
		}
	}
	return out
}

func (p *Program) noteScopeKinds(s Scope, into map[FactID]bool) {
	switch s.Class {
	case ScopeFact:
		into[FactID(s.ID)] = true
	case ScopeRole:
		for k, d := range p.factDecls {
			if slices.Contains(d.roles, vocab.RoleID(s.ID)) {
				if _, ok := p.analyzerOf[k]; ok {
					into[k] = true
				}
			}
		}
	}
}

// --- precedence ---------------------------------------------------------------

// ordered reports whether the manifest gives a precedence over b for two
// rules, under its qualifier.
func (p *Program) ordered(a, b *rule) bool {
	for _, o := range p.orders {
		if o.over && o.a.id == a.policy && o.b.id == b.policy && p.qualifies(o.qualifier, a, b) {
			return true
		}
	}
	return false
}

func (p *Program) qualifies(q any, a, b *rule) bool {
	switch q := q.(type) {
	case nil:
		return true
	case vocab.AnyRole:
		s := roleScope(q.RoleID())
		return p.standsAt(a, s) || p.standsAt(b, s)
	case subject:
		return p.standsAt(a, q.key()) && p.standsAt(b, q.key())
	case vocab.IntentKind:
		return a.match.kind == q && b.match.kind == q
	}
	return false
}

// standsAt reports whether a rule's place can be found at a level
// answering to s.
func (p *Program) standsAt(r *rule, s Scope) bool {
	return slices.ContainsFunc(r.alts, func(a alt) bool { return p.coincide(a.scope, s) })
}

// precedes orders candidates: the manifest's order first, then manifest
// position, then declaration order.
func (p *Program) precedes(a, b *rule) int {
	if ac, bc := a.policy == CoreID, b.policy == CoreID; ac != bc {
		// Core is below everything.
		if ac {
			return 1
		}
		return -1
	}
	switch {
	case p.ordered(a, b):
		return -1
	case p.ordered(b, a):
		return 1
	}
	if ra, rb := p.rank[a.policy], p.rank[b.policy]; ra != rb {
		return ra - rb
	}
	return a.order - b.order
}

// overlaps reports whether some intent matches both matchers.
func overlaps(a, b matcher) bool {
	if a.kind != b.kind {
		return false
	}
	if a.texts != nil && b.texts != nil && !slices.ContainsFunc(a.texts, func(t string) bool { return slices.Contains(b.texts, t) }) {
		return false
	}
	if !classed(a.texts, b.class) || !classed(b.texts, a.class) || a.class != 0 && b.class != 0 && a.class&b.class == 0 {
		return false
	}
	return (a.unit == 0 || b.unit == 0 || a.unit == b.unit) && (a.dir == 0 || b.dir == 0 || a.dir == b.dir) &&
		(a.extend == 0 || b.extend == 0 || a.extend == b.extend) && (a.click == 0 || b.click == 0 || a.click == b.click)
}

// classed reports whether some of texts (any text, for none) starts in
// class c (any class, for none).
func classed(texts []string, c vocab.CharClass) bool {
	return texts == nil || c == 0 || slices.ContainsFunc(texts, func(t string) bool { return vocab.FirstClass(t)&c != 0 })
}

// subsumes reports whether every intent b matches, a matches.
func subsumes(a, b matcher) bool {
	if a.kind != b.kind || a.unit != 0 && a.unit != b.unit || a.dir != 0 && a.dir != b.dir ||
		a.extend != 0 && a.extend != b.extend || a.click != 0 && a.click != b.click {
		return false
	}
	if a.texts != nil && (b.texts == nil || slices.ContainsFunc(b.texts, func(t string) bool { return !slices.Contains(a.texts, t) })) {
		return false
	}
	switch {
	case a.class == 0:
		return true
	case b.texts != nil:
		return !slices.ContainsFunc(b.texts, func(t string) bool { return vocab.FirstClass(t)&a.class == 0 })
	}
	return b.class != 0 && b.class&^a.class == 0
}

// meets reports whether two rules can both answer one intent at one level
// and selection: their patterns overlap, their shapes meet, and two of
// their places can hold at one level at once. Places in a level hold at
// once only where their zones meet.
func (p *Program) meets(a, b *rule) bool {
	if !overlaps(a.match, b.match) || a.shapes&b.shapes == 0 {
		return false
	}
	for _, x := range a.alts {
		for _, y := range b.alts {
			if (x.how == placeCross) != (y.how == placeCross) || !p.coincide(x.index(), y.index()) {
				// A crossing is never a level: the two stand apart.
				continue
			}
			if x.how == placeCross {
				if x.dir == y.dir && x.cross&y.cross != 0 && p.coincide(x.scope, y.scope) {
					return true
				}
				continue
			}
			if x.how != placeIn || y.how != placeIn || x.own != y.own || x.zones&y.zones != 0 {
				return true
			}
		}
	}
	return false
}

// shadows reports whether a, with no conditions, answers wherever b
// would: its pattern, shapes and places cover b's.
func (p *Program) shadows(a, b *rule) bool {
	if len(a.conds) > 0 || a.shapes&b.shapes != b.shapes || !subsumes(a.match, b.match) {
		return false
	}
	for _, y := range b.alts {
		if !slices.ContainsFunc(a.alts, func(x alt) bool { return p.altCovers(x, y) }) {
			return false
		}
	}
	return true
}

// altCovers reports whether place x holds wherever place y does.
func (p *Program) altCovers(x, y alt) bool {
	if !p.scopeCovers(x.index(), y.index()) {
		return false
	}
	if x.how == placeIn && x.zones == zoneAll && !x.own {
		// Anywhere inside: wherever the level is.
		return true
	}
	switch {
	case x.how != y.how:
		return false
	case x.how == placeIn:
		return x.own == y.own && x.zones&y.zones == y.zones
	case x.how == placeCross:
		return x.dir == y.dir && y.cross&^x.cross == 0 && p.scopeCovers(x.scope, y.scope)
	}
	return true
}

// scopeCovers reports whether every level answering to y answers to x.
func (p *Program) scopeCovers(x, y Scope) bool {
	if x == y || x == crossScope || x.Class == y.Class && x.ID == y.ID && x.Key == nil {
		return true
	}
	if x.Class != ScopeRole {
		return false
	}
	role := vocab.RoleID(x.ID)
	switch y.Class {
	case ScopeNode:
		return slices.Contains(p.nodeRoles(doc.Kind(y.ID)), role)
	case ScopeFact:
		d, ok := p.factDecls[FactID(y.ID)]
		return ok && slices.Contains(d.roles, role)
	}
	return false
}

// coincide reports whether two scope keys can name the same stack level.
func (p *Program) coincide(a, b Scope) bool {
	if a == crossScope || b == crossScope {
		return true
	}
	if a.Class == b.Class && a.ID == b.ID && (a.Key == nil || b.Key == nil || a.Key == b.Key) {
		return true
	}
	if a.Class == ScopeRole {
		a, b = b, a
	}
	if b.Class != ScopeRole {
		return false
	}
	role := vocab.RoleID(b.ID)
	switch a.Class {
	case ScopeNode:
		return slices.Contains(p.nodeRoles(doc.Kind(a.ID)), role)
	case ScopeFact:
		d, ok := p.factDecls[FactID(a.ID)]
		return ok && slices.Contains(d.roles, role)
	case ScopeRole:
		other := vocab.RoleID(a.ID)
		for _, k := range p.kindsProviding(role) {
			if slices.Contains(p.nodeRoles(k), other) {
				return true
			}
		}
		for _, d := range p.factDecls {
			if slices.Contains(d.roles, role) && slices.Contains(d.roles, other) {
				return true
			}
		}
	}
	return false
}

func (p *Program) orderRewrites(ph doc.Phase, rs []*rewrite, rep *Report) []*rewrite {
	before := func(a, b *rewrite) bool {
		for _, o := range p.orders {
			if !o.over && o.phase == ph && o.a.id == a.policy && o.b.id == b.policy {
				return true
			}
		}
		return false
	}
	// Interference: overlapping triggers and outputs between policies.
	for i, a := range rs {
		for _, b := range rs[i+1:] {
			if a.policy == b.policy || !interfere(a, b) {
				continue
			}
			if !before(a, b) && !before(b, a) {
				rep.errorf("rewrites %s and %s interfere in %v; the manifest must order them", a.id(), b.id(), ph)
			}
		}
	}
	out := slices.Clone(rs)
	// A stable topological order: by manifest Before, then rank, then
	// declaration.
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if before(a, b) {
			return true
		}
		if before(b, a) {
			return false
		}
		if p.rank[a.policy] != p.rank[b.policy] {
			return p.rank[a.policy] < p.rank[b.policy]
		}
		return a.order < b.order
	})
	return out
}

func interfere(a, b *rewrite) bool {
	feeds := func(out []doc.RecordKind, t Trigger) bool {
		if len(out) == 0 {
			return false
		}
		if len(t.Kinds) == 0 {
			return true
		}
		for _, k := range out {
			if slices.Contains(t.Kinds, k) {
				return true
			}
		}
		return false
	}
	return feeds(a.produces, b.trigger) || feeds(b.produces, a.trigger)
}

// --- checks -------------------------------------------------------------------

func (p *Program) check(table map[tableKey][]*rule, rep *Report) {
	// Rules of two policies that can answer one intent at one level need
	// the manifest's order; within a policy, declaration order decides.
	for i, a := range p.rules {
		for _, b := range p.rules[i+1:] {
			if a.policy == b.policy || (a.policy == CoreID) != (b.policy == CoreID) || !p.meets(a, b) {
				continue
			}
			if !p.ordered(a, b) && !p.ordered(b, a) {
				rep.errorf("rules %s and %s overlap; the manifest must order them", a.id(), b.id())
			}
		}
	}
	// A rule after one that answers wherever it would never runs.
	for _, rs := range table {
		for i, a := range rs {
			for _, b := range rs[i+1:] {
				if (a.policy == CoreID) == (b.policy == CoreID) && p.shadows(a, b) {
					if s := fmt.Sprintf("%s by %s", b.id(), a.id()); !slices.Contains(rep.Shadowed, s) {
						rep.Shadowed = append(rep.Shadowed, s)
					}
				}
			}
		}
	}
	slices.Sort(rep.Shadowed)
	pg := map[string][]string{}
	for _, o := range p.orders {
		if o.over {
			pg[o.a.id] = append(pg[o.a.id], o.b.id)
		}
	}
	if cyc := findCycle(pg); cyc != "" {
		rep.errorf("manifest precedence forms a cycle: %s", cyc)
	}
	for _, o := range p.orders {
		if o.a.id == CoreID {
			rep.errorf("core cannot be ordered over %s", o.b.id)
		}
	}
	// Core answers every intent everywhere: a core rule inside the slot,
	// for the bare intent kind, at every selection, with no conditions.
	if !slices.ContainsFunc(p.policies, func(x *P) bool { return x.policy.id == CoreID }) {
		return
	}
	for _, k := range vocab.IntentKinds() {
		ok := slices.ContainsFunc(table[tableKey{intent: k, scope: slotScope}], func(r *rule) bool {
			return r.policy == CoreID && r.match.bare() && r.shapes == shapeAny && len(r.conds) == 0 &&
				slices.ContainsFunc(r.alts, func(a alt) bool { return a.how == placeIn && a.zones == zoneAll && !a.own })
		})
		if !ok {
			rep.errorf("core has no fallback for %s", k)
		}
	}
}

func findCycle[K comparable](g map[K][]K) string {
	const (
		white = iota
		grey
		black
	)
	color := map[K]int{}
	var path []K
	var found []K
	var visit func(K) bool
	visit = func(n K) bool {
		color[n] = grey
		path = append(path, n)
		for _, m := range g[n] {
			switch color[m] {
			case grey:
				i := slices.Index(path, m)
				found = append(slices.Clone(path[i:]), m)
				return true
			case white:
				if visit(m) {
					return true
				}
			}
		}
		path = path[:len(path)-1]
		color[n] = black
		return false
	}
	keys := make([]K, 0, len(g))
	for k := range g {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	for _, k := range keys {
		if color[k] == white && visit(k) {
			parts := make([]string, len(found))
			for i, f := range found {
				parts[i] = fmt.Sprint(f)
			}
			return strings.Join(parts, " -> ")
		}
	}
	return ""
}
