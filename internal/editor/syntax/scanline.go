package syntax

import (
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/profile"
	"github.com/caelyreth/incipit/internal/editor/vocab"
)

// LineScanOptions controls which lexical triggers a compiled LineScanner activates.
type LineScanOptions struct {
	Tags, Asterisks, Underscores, Strike, Code, Math bool
}

const (
	scanClassNone uint8 = iota
	scanClassTag
	scanClassDelim
	scanClassMath
)

type DelimRun struct {
	From, To int
	Char     byte
}

type LineScan struct {
	Tags   []profile.Tag
	Delims []DelimRun
	Math   []int
}

// LineScanner is a compiled [256]uint8 LUT-driven single-pass lexical scanner over vocab.LineSlice.
type LineScanner struct {
	lut    [256]uint8
	active bool
}

func NewLineScanner(opts LineScanOptions) LineScanner {
	var s LineScanner
	set := func(on bool, ch, cls byte) {
		if on {
			s.lut[ch] = cls
			s.active = true
		}
	}
	set(opts.Tags, '#', scanClassTag)
	set(opts.Asterisks, '*', scanClassDelim)
	set(opts.Underscores, '_', scanClassDelim)
	set(opts.Strike, '~', scanClassDelim)
	set(opts.Code, '`', scanClassDelim)
	set(opts.Math, '$', scanClassMath)
	return s
}

func (s *LineScanner) Active() bool    { return s.active }
func (s *LineScanner) LUT() *[256]uint8 { return &s.lut }

func (s *LineScanner) ScanLine(ls vocab.LineSlice, base int) LineScan {
	var out LineScan
	if !s.active || len(ls.Raw) == 0 || ls.ProseMask == nil {
		return out
	}
	raw := ls.Raw
	for i, n := 0, len(raw); i < n; {
		cls := s.lut[raw[i]]
		if cls == scanClassNone || !ls.IsProse(i) {
			i++
			continue
		}
		switch cls {
		case scanClassTag:
			if opensWordBefore(ls, i) {
				if end := scanTagEnd(ls, i+1); end > i+1 {
					out.Tags = append(out.Tags, profile.Tag{From: base + i, To: base + end, Name: raw[i+1 : end]})
					i = end
					continue
				}
			}
			i++
		case scanClassDelim:
			c, j := raw[i], i+1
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

func ScanLine(ls vocab.LineSlice, base int, opts LineScanOptions) LineScan {
	sc := NewLineScanner(opts)
	return sc.ScanLine(ls, base)
}
func ScanTags(ls vocab.LineSlice, base int) []profile.Tag { return tagLineScanner.ScanLine(ls, base).Tags }
func ScanMath(ls vocab.LineSlice) []int                   { return mathLineScanner.ScanLine(ls, 0).Math }

func opensWordBefore(ls vocab.LineSlice, i int) bool {
	if i == 0 {
		return true
	}
	if !ls.IsProse(i - 1) {
		return false
	}
	if b := ls.Raw[i-1]; b < utf8.RuneSelf {
		return mdCharTable[b]&mdChSpace != 0 || b == '(' || b == '[' || b == '{'
	}
	r, _ := utf8.DecodeLastRuneInString(ls.Raw[:i])
	return unicode.IsSpace(r) || unicode.In(r, unicode.Ps, unicode.Pi)
}

func scanTagEnd(ls vocab.LineSlice, i int) int {
	raw, n := ls.Raw, len(ls.Raw)
	if i >= n || !ls.IsProse(i) {
		return i
	}
	var firstEnd int
	if b := raw[i]; b < utf8.RuneSelf {
		if mdCharTable[b]&mdChAlpha == 0 {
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
	end := firstEnd
	for j := firstEnd; j < n && ls.IsProse(j); {
		if b := raw[j]; b < utf8.RuneSelf {
			if mdCharTable[b]&mdChAlnum != 0 || b == '_' {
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
