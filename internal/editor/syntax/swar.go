package syntax

import (
	"bytes"
	"math/bits"
	"unicode"
	"unicode/utf8"
)

// Pure-Go portable 64-bit SWAR (SIMD-Within-A-Register) lexical scanners and
// shared byteSeq (~[]byte | ~string) primitives. Zero unsafe, zero asm.

type byteSeq interface {
	~[]byte | ~string
}

const (
	ones64  uint64 = 0x0101010101010101
	highs64 uint64 = 0x8080808080808080
)

func hasZeroByte(v uint64) uint64 { return (v - ones64) &^ v & highs64 }

// eqZeroExact sets bit 7 in every lane equal to 0x00 with zero cross-lane borrow.
func eqZeroExact(v uint64) uint64 {
	return ^(((v &^ highs64) + 0x7F*ones64) | v) & highs64
}

func loadLE64[S byteSeq](b S) uint64 {
	_ = b[7]
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

// swarScanCleanASCII returns the index of the first byte c where
// (c < 0x20 && c != '\n' && c != '\t') || c >= 0x7F, or len(src).
func swarScanCleanASCII(src []byte) int {
	n, i := len(src), 0
	for i+8 <= n {
		w := loadLE64(src[i:])
		hi, ascii := w&highs64, w&^highs64
		lt20 := ^((ascii | highs64) - 0x20*ones64) & highs64 &^ hi
		eq7F := hasZeroByte(w ^ (0x7F * ones64))
		m := hi | lt20 | eq7F
		if m != 0 {
			if lt20 != 0 {
				m = hi | (lt20 &^ (eqZeroExact(w^('\n'*ones64)) | eqZeroExact(w^('\t'*ones64)))) | eq7F
			}
			if m != 0 {
				return i + bits.TrailingZeros64(m)>>3
			}
		}
		i += 8
	}
	for ; i < n; i++ {
		if c := src[i]; c >= 0x7F || (c < 0x20 && c != '\n' && c != '\t') {
			return i
		}
	}
	return n
}

func swarNextInInlineTriggerStr(s string) int {
	n, i := len(s), 0
	for i+8 <= n {
		w := loadLE64(s[i:])
		m := hasZeroByte(w^('\\'*ones64)) | hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) | hasZeroByte(w^('*'*ones64)) |
			hasZeroByte(w^('+'*ones64)) | hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('/'*ones64)) | hasZeroByte(w^('#'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if inCharTable[s[i]]&chInInlineTrig != 0 {
			return i
		}
	}
	return n
}

func swarNextInTableTriggerStr(s string) int {
	n, i := len(s), 0
	for i+8 <= n {
		w := loadLE64(s[i:])
		m := hasZeroByte(w^('\\'*ones64)) | hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) | hasZeroByte(w^('/'*ones64)) |
			hasZeroByte(w^('['*ones64)) | hasZeroByte(w^('|'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if inCharTable[s[i]]&chInTableTrig != 0 {
			return i
		}
	}
	return n
}

func swarNextMDInlineTrigger(b []byte) int {
	n, i := len(b), 0
	for i+8 <= n {
		w := loadLE64(b[i:])
		m := hasZeroByte(w^('\\'*ones64)) | hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('*'*ones64)) | hasZeroByte(w^('_'*ones64)) |
			hasZeroByte(w^('~'*ones64)) | hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('!'*ones64)) | hasZeroByte(w^('<'*ones64)) |
			hasZeroByte(w^('$'*ones64)) | hasZeroByte(w^('&'*ones64)) |
			hasZeroByte(w^('\n'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if mdCharTable[b[i]]&mdChInlineTrig != 0 {
			return i
		}
	}
	return n
}

func swarNextMDTableTrigger(b []byte) int {
	n, i := len(b), 0
	for i+8 <= n {
		w := loadLE64(b[i:])
		m := hasZeroByte(w^('\\'*ones64)) | hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) | hasZeroByte(w^('|'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if mdCharTable[b[i]]&mdChTableTrig != 0 {
			return i
		}
	}
	return n
}

func findNewline(src []byte) int {
	if idx := bytes.IndexByte(src, '\n'); idx >= 0 {
		return idx
	}
	return len(src)
}

func isLineCleanValidUTF8(line []byte) bool {
	for i, n := 0, len(line); i < n; {
		i += swarScanCleanASCII(line[i:])
		if i >= n {
			return true
		}
		b0 := line[i]
		if b0 < 0x80 {
			return false
		}
		switch {
		case b0 >= 0xE0 && b0 < 0xF0:
			if i+2 >= n {
				return false
			}
			b1, b2 := line[i+1], line[i+2]
			if (b1&0xC0) != 0x80 || (b2&0xC0) != 0x80 || (b0 == 0xE0 && b1 < 0xA0) || (b0 == 0xED && b1 >= 0xA0) {
				return false
			}
			i += 3
		case b0 >= 0xC2 && b0 < 0xE0:
			if i+1 >= n || (line[i+1]&0xC0) != 0x80 {
				return false
			}
			i += 2
		case b0 >= 0xF0 && b0 <= 0xF4:
			if i+3 >= n {
				return false
			}
			b1, b2, b3 := line[i+1], line[i+2], line[i+3]
			if (b1&0xC0) != 0x80 || (b2&0xC0) != 0x80 || (b3&0xC0) != 0x80 ||
				(b0 == 0xF0 && b1 < 0x90) || (b0 == 0xF4 && b1 >= 0x90) {
				return false
			}
			i += 4
		default:
			return false
		}
	}
	return true
}

// sanitizeInBytes validates and sanitizes raw .in bytes in a single SWAR pass.
// Clean UTF-8 LF inputs return a zero-copy subslice with modified == false.
func sanitizeInBytes(src []byte) (clean []byte, hasBOM, hasCRLF, modified bool) {
	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		hasBOM = true
		src = src[3:]
	}
	n := len(src)
	if n == 0 {
		return nil, hasBOM, false, false
	}
	dirtyAt := -1
	for i := 0; i < n; {
		i += swarScanCleanASCII(src[i:])
		if i >= n {
			return src, hasBOM, false, false
		}
		if src[i] < 0x80 {
			dirtyAt = i
			break
		}
		lineEnd := i + findNewline(src[i:])
		if !isLineCleanValidUTF8(src[i:lineEnd]) {
			dirtyAt = i
			break
		}
		i = lineEnd
		if i < n && src[i] == '\n' {
			i++
		}
	}
	if dirtyAt < 0 {
		return src, hasBOM, false, false
	}
	out := make([]byte, dirtyAt, n)
	copy(out, src[:dirtyAt])
	for i := dirtyAt; i < n; {
		if c := src[i]; c < 0x80 {
			switch {
			case c == '\r':
				out = append(out, '\n')
				if i+1 < n && src[i+1] == '\n' {
					hasCRLF = true
					i += 2
				} else {
					i++
				}
			case c == '\n' || c == '\t' || (c >= 0x20 && c != 0x7F):
				out = append(out, c)
				i++
			default:
				i++
			}
			continue
		}
		r, size := utf8.DecodeRune(src[i:])
		if r == utf8.RuneError && size == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
			i++
		} else {
			out = append(out, src[i:i+size]...)
			i += size
		}
	}
	return out, hasBOM, hasCRLF, true
}

// --- Shared Generic byteSeq Primitives ----------------------------------

func isBlankSeq[S byteSeq](s S) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func trimSpaceBounds[S byteSeq](s S) (int, int) {
	lo, hi := 0, len(s)
	for lo < hi && (s[lo] == ' ' || s[lo] == '\t') {
		lo++
	}
	for hi > lo && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return lo, hi
}

func trimSpaces[S byteSeq](s S) S {
	lo, hi := trimSpaceBounds(s)
	return s[lo:hi]
}

func trimRightSpaces[S byteSeq](s S) S {
	hi := len(s)
	for hi > 0 && (s[hi-1] == ' ' || s[hi-1] == '\t') {
		hi--
	}
	return s[:hi]
}

func countRun[S byteSeq](s S, i int, ch byte) int {
	j := i
	for j < len(s) && s[j] == ch {
		j++
	}
	return j - i
}

func maxCharRun(s string, ch byte) int {
	best, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == ch {
			cur++
			if cur > best {
				best = cur
			}
		} else {
			cur = 0
		}
	}
	return best
}

func bareSlashLen[S byteSeq](line S) int {
	trimmed := trimRightSpaces(line)
	if len(trimmed) == 0 {
		return 0
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '/' {
			return 0
		}
	}
	return len(trimmed)
}

func matchSlashOpen[S byteSeq](line S) (n int, kind, args S, ok bool) {
	var zero S
	if len(line) < 2 || line[0] != '/' {
		return 0, zero, zero, false
	}
	for n < len(line) && line[n] == '/' {
		n++
	}
	if n >= len(line) || line[n] < 'a' || line[n] > 'z' {
		return 0, zero, zero, false
	}
	j := n + 1
	for j < len(line) && inCharTable[line[j]]&chInKind != 0 {
		j++
	}
	if kLen := j - n; kLen < 1 || kLen > 32 {
		return 0, zero, zero, false
	}
	if j == len(line) {
		return n, line[n:j], zero, true
	}
	if line[j] == ' ' {
		return n, line[n:j], line[j+1:], true
	}
	return 0, zero, zero, false
}

func findClosingBackticks[S byteSeq](s S, from, run int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		r := countRun(s, i, '`')
		if r == run {
			return i
		}
		i += r
	}
	return -1
}

func startsWithSpaceSeq[S byteSeq](s S) bool {
	if len(s) == 0 {
		return true
	}
	if s[0] < 0x80 {
		return mdCharTable[s[0]]&mdChSpace != 0
	}
	r, _ := utf8.DecodeRuneInString(string(s[:min(len(s), 4)]))
	return unicode.IsSpace(r)
}

func endsWithSpaceSeq[S byteSeq](s S) bool {
	if len(s) == 0 {
		return true
	}
	if last := s[len(s)-1]; last < 0x80 {
		return mdCharTable[last]&mdChSpace != 0
	}
	r, _ := utf8.DecodeLastRuneInString(string(s[max(len(s)-4, 0):]))
	return unicode.IsSpace(r)
}

func findClosingDollar[S byteSeq](s S, openIdx int) (end int, scannedEOL, ok bool) {
	if openIdx+1 >= len(s) || s[openIdx+1] == '$' || startsWithSpaceSeq(s[openIdx+1:]) {
		return -1, false, false
	}
	for i := openIdx + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '$' {
			if i+1 < len(s) && s[i+1] == '$' {
				for i+1 < len(s) && s[i+1] == '$' {
					i++
				}
				continue
			}
			if i == openIdx+1 || endsWithSpaceSeq(s[:i]) || (i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9') {
				continue
			}
			return i, false, true
		}
	}
	return -1, true, false
}
