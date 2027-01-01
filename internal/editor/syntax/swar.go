package syntax

import (
	"bytes"
	"math/bits"
	"unicode/utf8"
)

// Pure-Go portable 64-bit SWAR (SIMD-Within-A-Register) lexical scanners.
// Zero unsafe, zero assembly, CGO_ENABLED=0 clean.

const (
	ones64  uint64 = 0x0101010101010101
	highs64 uint64 = 0x8080808080808080
)

// hasZeroByte sets bit 7 of the lowest lane equal to 0x00 (safe for
// TrailingZeros64; higher lanes may borrow if preceded by 0x00).
func hasZeroByte(v uint64) uint64 {
	return (v - ones64) &^ v & highs64
}

// eqZeroExact sets bit 7 in EVERY lane equal to 0x00 with zero cross-lane
// borrow or carry, making it safe to invert/mask with &^.
func eqZeroExact(v uint64) uint64 {
	return ^(((v &^ highs64) + 0x7F*ones64) | v) & highs64
}

func loadLE64(b []byte) uint64 {
	_ = b[7]
	return uint64(b[0]) |
		uint64(b[1])<<8 |
		uint64(b[2])<<16 |
		uint64(b[3])<<24 |
		uint64(b[4])<<32 |
		uint64(b[5])<<40 |
		uint64(b[6])<<48 |
		uint64(b[7])<<56
}

// swarScanCleanASCII returns the index of the first byte c where
// (c < 0x20 && c != '\n' && c != '\t') || c >= 0x7F, or len(src).
// Uses borrow-free lane arithmetic: (ascii|0x80) >= 0x80 > 0x20 guarantees
// subtraction never borrows across byte lanes.
func swarScanCleanASCII(src []byte) int {
	n := len(src)
	i := 0
	for i+8 <= n {
		w := loadLE64(src[i:])
		hi := w & highs64
		ascii := w &^ highs64
		lt20 := ^((ascii | highs64) - 0x20*ones64) & highs64 &^ hi
		eq7F := hasZeroByte(w ^ (0x7F * ones64))
		m := hi | lt20 | eq7F
		if m != 0 {
			if lt20 != 0 {
				eqLF := eqZeroExact(w ^ ('\n' * ones64))
				eqTab := eqZeroExact(w ^ ('\t' * ones64))
				m = hi | (lt20 &^ (eqLF | eqTab)) | eq7F
			}
			if m != 0 {
				return i + bits.TrailingZeros64(m)>>3
			}
		}
		i += 8
	}
	for ; i < n; i++ {
		c := src[i]
		if c >= 0x7F || (c < 0x20 && c != '\n' && c != '\t') {
			return i
		}
	}
	return n
}

// swarNextInInlineTrigger returns the index of the first byte in src matching
// any of {\, `, $, *, +, [, /, #}, or len(src) if none.
func swarNextInInlineTrigger(src []byte) int {
	n := len(src)
	i := 0
	for i+8 <= n {
		w := loadLE64(src[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('*'*ones64)) |
			hasZeroByte(w^('+'*ones64)) |
			hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('/'*ones64)) |
			hasZeroByte(w^('#'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if inCharTable[src[i]]&chInInlineTrig != 0 {
			return i
		}
	}
	return n
}

// swarNextInTableTrigger returns the index of the first byte in src matching
// any of {\, `, $, /, [, |}, or len(src) if none.
func swarNextInTableTrigger(src []byte) int {
	n := len(src)
	i := 0
	for i+8 <= n {
		w := loadLE64(src[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('/'*ones64)) |
			hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('|'*ones64))
		if m != 0 {
			return i + bits.TrailingZeros64(m)>>3
		}
		i += 8
	}
	for ; i < n; i++ {
		if inCharTable[src[i]]&chInTableTrig != 0 {
			return i
		}
	}
	return n
}

func loadLE64Str(s string) uint64 {
	_ = s[7]
	return uint64(s[0]) |
		uint64(s[1])<<8 |
		uint64(s[2])<<16 |
		uint64(s[3])<<24 |
		uint64(s[4])<<32 |
		uint64(s[5])<<40 |
		uint64(s[6])<<48 |
		uint64(s[7])<<56
}

// swarNextInInlineTriggerStr returns the index of the first byte in s matching
// any of {\, `, $, *, +, [, /, #}, or len(s) if none. Zero allocations.
func swarNextInInlineTriggerStr(s string) int {
	n := len(s)
	i := 0
	for i+8 <= n {
		w := loadLE64Str(s[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('*'*ones64)) |
			hasZeroByte(w^('+'*ones64)) |
			hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('/'*ones64)) |
			hasZeroByte(w^('#'*ones64))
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

// swarNextInTableTriggerStr returns the index of the first byte in s matching
// any of {\, `, $, /, [, |}, or len(s) if none. Zero allocations.
func swarNextInTableTriggerStr(s string) int {
	n := len(s)
	i := 0
	for i+8 <= n {
		w := loadLE64Str(s[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('/'*ones64)) |
			hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('|'*ones64))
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

// swarNextMDInlineTrigger returns the offset of the first byte in b matching
// any of {\, `, *, _, ~, [, !, <, $, &, \n}, or len(b) if none.
func swarNextMDInlineTrigger(b []byte) int {
	n := len(b)
	i := 0
	for i+8 <= n {
		w := loadLE64(b[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('*'*ones64)) |
			hasZeroByte(w^('_'*ones64)) |
			hasZeroByte(w^('~'*ones64)) |
			hasZeroByte(w^('['*ones64)) |
			hasZeroByte(w^('!'*ones64)) |
			hasZeroByte(w^('<'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('&'*ones64)) |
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

// swarNextMDTableTrigger returns the offset of the first byte in b matching
// any of {\, `, $, |}, or len(b) if none.
func swarNextMDTableTrigger(b []byte) int {
	n := len(b)
	i := 0
	for i+8 <= n {
		w := loadLE64(b[i:])
		m := hasZeroByte(w^('\\'*ones64)) |
			hasZeroByte(w^('`'*ones64)) |
			hasZeroByte(w^('$'*ones64)) |
			hasZeroByte(w^('|'*ones64))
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

// findNewline returns the offset of the next '\n' in src, or len(src).
func findNewline(src []byte) int {
	if idx := bytes.IndexByte(src, '\n'); idx >= 0 {
		return idx
	}
	return len(src)
}

// isLineCleanValidUTF8 reports whether line contains zero forbidden control
// bytes (including '\r', NUL, 0x7F, < 0x20 other than '\t') and valid UTF-8.
func isLineCleanValidUTF8(line []byte) bool {
	n := len(line)
	for i := 0; i < n; {
		off := swarScanCleanASCII(line[i:])
		i += off
		if i >= n {
			return true
		}
		b0 := line[i]
		if b0 < 0x80 {
			return false
		}
		// Fast RFC 3629 UTF-8 validation (3-byte CJK first).
		if b0 >= 0xE0 && b0 < 0xF0 {
			if i+2 >= n {
				return false
			}
			b1, b2 := line[i+1], line[i+2]
			if (b1&0xC0) != 0x80 || (b2&0xC0) != 0x80 || (b0 == 0xE0 && b1 < 0xA0) || (b0 == 0xED && b1 >= 0xA0) {
				return false
			}
			i += 3
			continue
		}
		if b0 >= 0xC2 && b0 < 0xE0 {
			if i+1 >= n || (line[i+1]&0xC0) != 0x80 {
				return false
			}
			i += 2
			continue
		}
		if b0 >= 0xF0 && b0 <= 0xF4 {
			if i+3 >= n {
				return false
			}
			b1, b2, b3 := line[i+1], line[i+2], line[i+3]
			if (b1&0xC0) != 0x80 || (b2&0xC0) != 0x80 || (b3&0xC0) != 0x80 ||
				(b0 == 0xF0 && b1 < 0x90) || (b0 == 0xF4 && b1 >= 0x90) {
				return false
			}
			i += 4
			continue
		}
		return false
	}
	return true
}

// sanitizeInBytes validates and sanitizes raw .in bytes in a single SWAR pass:
//   - strips optional leading UTF-8 BOM (recording hasBOM)
//   - replaces invalid UTF-8 sequences with U+FFFD
//   - normalizes \r\n and bare \r to \n (recording hasCRLF)
//   - strips NUL, 0x7F, and ASCII control bytes < 0x20 other than '\t' and '\n'
//
// When input is already clean UTF-8 LF (with or without BOM), clean is a
// zero-copy subslice of src and modified is false!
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
		off := swarScanCleanASCII(src[i:])
		i += off
		if i >= n {
			return src, hasBOM, false, false
		}
		if src[i] < 0x80 {
			dirtyAt = i
			break
		}
		// High byte (>= 0x80): validate through end of line.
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
		c := src[i]
		if c < 0x80 {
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
				i++ // strip NUL, NodeByte (0x1A), and control bytes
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
