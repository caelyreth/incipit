package syntax

import (
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// LineScanOptions controls which lexical triggers a compiled LineScanner
// activates. Disabled triggers have zeroed entries in the [256]uint8 LUT so
// the hot loop skips them with a single table lookup and zero option branches.
type LineScanOptions struct {
	Tags        bool
	Asterisks   bool
	Underscores bool
	Strike      bool
	Code        bool
	Math        bool
}

const (
	scanClassNone uint8 = iota
	scanClassTag
	scanClassDelim
	scanClassMath
)

// DelimRun is one contiguous run of a markdown inline delimiter byte at prose
// offsets relative to LineSlice.Raw.
type DelimRun struct {
	From, To int
	Char     byte
}

// LineScan holds the lexical spans extracted by a single pass of ScanLine over
// a vocab.LineSlice.
type LineScan struct {
	// Tags are inline #tag spans with offsets relative to base.
	Tags []profile.Tag
	// Delims are inline delimiter runs (*, _, ~, `) with offsets relative to
	// LineSlice.Raw.
	Delims []DelimRun
	// Math are prose '$' byte offsets relative to LineSlice.Raw.
	Math []int
}

// LineScanner is a compiled [256]uint8 LUT-driven single-pass lexical scanner
// over vocab.LineSlice.
type LineScanner struct {
	lut    [256]uint8
	active bool
}

// NewLineScanner compiles opts into a [256]uint8 LUT. Disabled triggers leave
// their LUT entries at 0.
func NewLineScanner(opts LineScanOptions) LineScanner {
	var s LineScanner
	if opts.Tags {
		s.lut['#'] = scanClassTag
		s.active = true
	}
	if opts.Asterisks {
		s.lut['*'] = scanClassDelim
		s.active = true
	}
	if opts.Underscores {
		s.lut['_'] = scanClassDelim
		s.active = true
	}
	if opts.Strike {
		s.lut['~'] = scanClassDelim
		s.active = true
	}
	if opts.Code {
		s.lut['`'] = scanClassDelim
		s.active = true
	}
	if opts.Math {
		s.lut['$'] = scanClassMath
		s.active = true
	}
	return s
}

// Active reports whether at least one lexical trigger is enabled.
func (s *LineScanner) Active() bool { return s.active }

// LUT returns a pointer to the compiled 256-byte trigger table.
func (s *LineScanner) LUT() *[256]uint8 { return &s.lut }

// ScanLine runs a fused single-pass lexical scan over ls, returning all
// enabled spans. Non-prose bytes (as marked by ls.ProseMask) are skipped.
// Because every lexical trigger byte is ASCII (< 0x80), UTF-8 multi-byte
// continuation and lead bytes never match the LUT and require zero rune
// decoding in the common loop.
func (s *LineScanner) ScanLine(ls vocab.LineSlice, base int) LineScan {
	var out LineScan
	if !s.active || len(ls.Raw) == 0 || ls.ProseMask == nil {
		return out
	}
	raw := ls.Raw
	n := len(raw)
	for i := 0; i < n; {
		cls := s.lut[raw[i]]
		if cls == scanClassNone {
			i++
			continue
		}
		if !ls.IsProse(i) {
			i++
			continue
		}
		switch cls {
		case scanClassTag:
			if opensWordBefore(ls, i) {
				if end := scanTagEnd(ls, i+1); end > i+1 {
					out.Tags = append(out.Tags, profile.Tag{
						From: base + i,
						To:   base + end,
						Name: raw[i+1 : end],
					})
					i = end
					continue
				}
			}
			i++
		case scanClassDelim:
			c := raw[i]
			j := i + 1
			for j < n && raw[j] == c && ls.IsProse(j) {
				j++
			}
			out.Delims = append(out.Delims, DelimRun{From: i, To: j, Char: c})
			i = j
		case scanClassMath:
			out.Math = append(out.Math, i)
			i++
		}
	}
	return out
}

var (
	tagLineScanner  = NewLineScanner(LineScanOptions{Tags: true})
	mathLineScanner = NewLineScanner(LineScanOptions{Math: true})
)

// ScanLine is a convenience wrapper compiling opts and running one pass over ls.
func ScanLine(ls vocab.LineSlice, base int, opts LineScanOptions) LineScan {
	sc := NewLineScanner(opts)
	return sc.ScanLine(ls, base)
}

// ScanTags extracts inline #tags from a pre-extracted vocab.LineSlice using
// the shared compiled LUT scanner.
func ScanTags(ls vocab.LineSlice, base int) []profile.Tag {
	return tagLineScanner.ScanLine(ls, base).Tags
}

// ScanMath extracts prose '$' byte offsets from a pre-extracted vocab.LineSlice
// using the shared compiled LUT scanner.
func ScanMath(ls vocab.LineSlice) []int {
	return mathLineScanner.ScanLine(ls, 0).Math
}

func opensWordBefore(ls vocab.LineSlice, i int) bool {
	if i == 0 {
		return true
	}
	if !ls.IsProse(i - 1) {
		return false
	}
	b := ls.Raw[i-1]
	if b < utf8.RuneSelf {
		return b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r' || b == '(' || b == '[' || b == '{'
	}
	r, _ := utf8.DecodeLastRuneInString(ls.Raw[:i])
	return unicode.IsSpace(r) || unicode.In(r, unicode.Ps, unicode.Pi)
}

func scanTagEnd(ls vocab.LineSlice, i int) int {
	raw := ls.Raw
	n := len(raw)
	if i >= n || !ls.IsProse(i) {
		return i
	}
	var firstEnd int
	if b := raw[i]; b < utf8.RuneSelf {
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
			return i
		}
		firstEnd = i + 1
	} else {
		r, sz := utf8.DecodeRuneInString(raw[i:])
		if sz == 0 || !unicode.IsLetter(r) {
			return i
		}
		firstEnd = i + sz
	}
	end, j := firstEnd, firstEnd
	for j < n && ls.IsProse(j) {
		b := raw[j]
		if b < utf8.RuneSelf {
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' {
				j++
				end = j
				continue
			}
			if b == '-' {
				j++
				continue
			}
			break
		}
		r, sz := utf8.DecodeRuneInString(raw[j:])
		if !unicode.In(r, unicode.L, unicode.M, unicode.Nd) {
			break
		}
		j += sz
		end = j
	}
	return end
}
