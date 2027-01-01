// Package manifest is the composition root: the only code that names more
// than one policy, and orders them.
package manifest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/policies/blocks"
	"github.com/caelyreth/incipit/internal/editor/policies/cjk"
	"github.com/caelyreth/incipit/internal/editor/policies/code"
	"github.com/caelyreth/incipit/internal/editor/policies/core"
	"github.com/caelyreth/incipit/internal/editor/policies/deletion"
	"github.com/caelyreth/incipit/internal/editor/policies/feedback"
	"github.com/caelyreth/incipit/internal/editor/policies/figures"
	"github.com/caelyreth/incipit/internal/editor/policies/find"
	"github.com/caelyreth/incipit/internal/editor/policies/formats"
	"github.com/caelyreth/incipit/internal/editor/policies/formulas"
	"github.com/caelyreth/incipit/internal/editor/policies/guides"
	"github.com/caelyreth/incipit/internal/editor/policies/history"
	"github.com/caelyreth/incipit/internal/editor/policies/lists"
	"github.com/caelyreth/incipit/internal/editor/policies/markdown"
	"github.com/caelyreth/incipit/internal/editor/policies/navigation"
	"github.com/caelyreth/incipit/internal/editor/policies/notation"
	outlinepolicy "github.com/caelyreth/incipit/internal/editor/policies/outline"
	"github.com/caelyreth/incipit/internal/editor/policies/pairs"
	"github.com/caelyreth/incipit/internal/editor/policies/scopes"
	"github.com/caelyreth/incipit/internal/editor/policies/slash"
	"github.com/caelyreth/incipit/internal/editor/policies/spelling"
	"github.com/caelyreth/incipit/internal/editor/policies/statistics"
	"github.com/caelyreth/incipit/internal/editor/policies/tables"
	"github.com/caelyreth/incipit/internal/editor/policies/tags"
	"github.com/caelyreth/incipit/internal/editor/policies/typography"
	"github.com/caelyreth/incipit/internal/editor/policies/words"
	"github.com/caelyreth/incipit/internal/editor/policy"
	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/syntax"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// Feature is a self-contained extensible construct bundle combining its
// syntax rule + profile KindBundle with an optional live editing policy and
// policy ordering rules. Registered at manifest.Compile with zero edits to
// doc, vocab, policy, present, or engine.
type Feature struct {
	Syntax  syntax.Feature
	Policy  *policy.Policy
	Resolve []policy.Order
}

// CompiledBundle is the single compile-time partial evaluation output for
// (Capabilities × OptionValues × Features): one schema, profile, bidirectional
// syntax codec, read-only notation spec, and compiled policy program.
type CompiledBundle struct {
	Caps    vocab.CapabilitySet
	Schema  *doc.Schema
	Profile vocab.Profile
	Codec   syntax.FileCodec
	Dialect vocab.NotationSpec
	Program *policy.Program
}

// Manifest lists the product's policies.
//
// TODO(policies): once pairs spell a typed '*', markdown must take
// precedence over pairs for that character.
var Manifest = policy.Manifest{
	Enabled: []*policy.Policy{core.Policy, notation.Policy, pairs.Policy, markdown.Policy, formulas.Policy,
		typography.Policy, cjk.Policy, navigation.Policy, scopes.Policy, deletion.Policy, formats.Policy,
		blocks.Policy, code.Policy, lists.Policy, figures.Policy, tables.Policy, tags.Policy, slash.Policy, words.Policy, spelling.Policy, history.Policy, feedback.Policy, find.Policy, guides.Policy,
		statistics.Policy, outlinepolicy.Policy},
	Profile: profile.Profile,
	Resolve: []policy.Order{
		// Return in a code block's closing fence leaves the block before
		// the code's indents its new line.
		policy.Over(notation.Policy, code.Policy, vocab.IntentBreak),
		// A double click in a code block's opening fence selects the fence's
		// run, its backticks or info string, not a word of the code.
		policy.Over(notation.Policy, words.Policy, vocab.IntentPlace),
		// Autocorrect finishes a word before typography shapes trailing
		// punctuation.
		policy.RunsBefore(spelling.Policy, typography.Policy, policy.PhaseCharacters),
	},
}

var (
	// Checked has every program compiled check that each rewrite's edits are
	// of the kinds it declares it Produces (§11.14): the app sets it in
	// development builds, and tests ask for it by Compile's strict.
	Checked      bool
	compileMu    sync.Mutex
	compileCache = map[string]*CompiledBundle{}
)

const maxCompileCacheEntries = 128

func compileCacheKey(caps vocab.CapabilitySet, strict bool, values policy.Values) (string, bool) {
	var sb strings.Builder
	sb.WriteString(strconv.FormatUint(uint64(caps), 16))
	sb.WriteByte(';')
	if strict {
		sb.WriteString("1;")
	} else {
		sb.WriteString("0;")
	}
	sb.WriteString(strconv.FormatUint(spelling.CheckerEpoch(), 10))
	sb.WriteByte(';')
	if len(values) == 0 {
		return sb.String(), true
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		sb.WriteString(k)
		sb.WriteByte('=')
		switch v := values[k].(type) {
		case nil:
			sb.WriteString("n;")
		case bool:
			if v {
				sb.WriteString("b1;")
			} else {
				sb.WriteString("b0;")
			}
		case string:
			sb.WriteString("s")
			sb.WriteString(strconv.Itoa(len(v)))
			sb.WriteByte(':')
			sb.WriteString(v)
			sb.WriteByte(';')
		case int:
			sb.WriteString("i")
			sb.WriteString(strconv.Itoa(v))
			sb.WriteByte(';')
		case int64:
			sb.WriteString("i64:")
			sb.WriteString(strconv.FormatInt(v, 10))
			sb.WriteByte(';')
		case uint:
			sb.WriteString("u")
			sb.WriteString(strconv.FormatUint(uint64(v), 10))
			sb.WriteByte(';')
		case uint64:
			sb.WriteString("u64:")
			sb.WriteString(strconv.FormatUint(v, 10))
			sb.WriteByte(';')
		case float32:
			sb.WriteString("f32:")
			sb.WriteString(fmt.Sprint(v))
			sb.WriteByte(';')
		case float64:
			sb.WriteString("f64:")
			sb.WriteString(fmt.Sprint(v))
			sb.WriteByte(';')
		default:
			return "", false
		}
	}
	return sb.String(), true
}

// Compile evaluates (caps × values × features) once and returns a cohesive
// *CompiledBundle{Caps, Schema, Profile, Codec, Dialect, Program}.
// When caps == 0, vocab.CapsAll is used. Default-feature calls are cached by
// (caps, strict, spellingEpoch, values).
func Compile(caps vocab.CapabilitySet, values policy.Values, strict bool, features ...Feature) (*CompiledBundle, error) {
	if caps == 0 {
		caps = vocab.CapsAll
	}
	compileMu.Lock()
	defer compileMu.Unlock()

	effStrict := strict || Checked
	cacheable := false
	var key string
	if len(features) == 0 {
		key, cacheable = compileCacheKey(caps, effStrict, values)
		if cacheable {
			if b, ok := compileCache[key]; ok {
				return b, nil
			}
		}
	}

	var kindBundles []profile.KindBundle
	var syntaxFeatures []syntax.Feature
	enabled := slices.Clone(Manifest.Enabled)
	resolve := slices.Clone(Manifest.Resolve)
	for _, f := range features {
		if f.Syntax.Cap != 0 && !caps.Has(f.Syntax.Cap) {
			continue
		}
		if f.Syntax.Bundle.ID != "" {
			kindBundles = append(kindBundles, f.Syntax.Bundle)
		}
		if f.Syntax.ID != "" || f.Syntax.IncBlock != nil || f.Syntax.IncInline != nil || f.Syntax.Bundle.ID != "" {
			syntaxFeatures = append(syntaxFeatures, f.Syntax)
		}
		if f.Policy != nil {
			enabled = append(enabled, f.Policy)
		}
		resolve = append(resolve, f.Resolve...)
	}

	prof := profile.ProfileFor(caps, kindBundles...)
	schema := prof.Schema()

	var codec syntax.FileCodec
	if !caps.HasAny(vocab.CapInOnly) && caps.HasAny(vocab.CapMDCompat) && len(syntaxFeatures) == 0 {
		codec = syntax.NewMDCodecWithSchema(schema, caps)
	} else {
		codec = syntax.NewIncCodecWithSchema(schema, caps, syntaxFeatures...)
	}

	nopts := notationOptionsFrom(values)
	dialect := codec.AsNotation(caps, nopts)

	m := policy.Manifest{
		Enabled: enabled,
		Profile: prof,
		Caps:    caps,
		Resolve: resolve,
		Strict:  effStrict,
	}
	prog, err := policy.Compile(m, values)
	if err != nil {
		return nil, err
	}

	bundle := &CompiledBundle{
		Caps:    caps,
		Schema:  schema,
		Profile: prof,
		Codec:   codec,
		Dialect: dialect,
		Program: prog,
	}
	if cacheable {
		if len(compileCache) >= maxCompileCacheEntries {
			clear(compileCache)
		}
		compileCache[key] = bundle
	}
	return bundle, nil
}

func notationOptionsFrom(values policy.Values) syntax.NotationOptions {
	var opts syntax.NotationOptions
	if v, ok := values[notation.ID+".underscores"].(bool); ok {
		opts.Underscores = v
	}
	if v, ok := values[notation.ID+".reveal"].(string); ok && v == notation.RevealHidden {
		opts.Hidden = true
	}
	if v, ok := values[notation.ID+".bulletStyle"].(string); ok && v == notation.BulletDot {
		opts.BulletDot = true
	}
	return opts
}
