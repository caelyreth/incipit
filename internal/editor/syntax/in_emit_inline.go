package syntax

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// --- Inline Canonical Emission (§6.2) -----------------------------------

type emitSegKind uint8

const (
	segText emitSegKind = iota
	segCode
	segLink
	segFormula
	segExt
)

type emitSeg struct {
	kind                 emitSegKind
	text, dest, dialect  string
	extKind, extArgs     string
	mask                 uint8
	rich                 bool
	childStart, childEnd int
}

func linkURLOf(ms *doc.MarkSet) (string, bool) {
	if ms == nil {
		return "", false
	}
	m, ok := ms.Get(profile.Link)
	if !ok {
		return "", false
	}
	if v, has := m.Attrs.Get(profile.FieldURL); has {
		return v.Text(), true
	}
	return "", true
}

func proseMaskOf(ms *doc.MarkSet) uint8 {
	if ms == nil {
		return 0
	}
	var mask uint8
	if ms.Has(profile.Emphasis) {
		mask |= inMaskEm
	}
	if ms.Has(profile.Strong) {
		mask |= inMaskStrong
	}
	if ms.Has(profile.Strike) {
		mask |= inMaskStrike
	}
	return mask
}

func (e *inEmitter) buildNormalizedSegs(items []doc.Item, allowLinks bool) (start, end int) {
	tmpBase := len(e.tmpSegsBuf)
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			e.tmpSegsBuf = append(e.tmpSegsBuf, e.nodeToEmitSeg(it.Node))
			i++
			continue
		}
		if allowLinks {
			if url, isLink := linkURLOf(it.Marks); isLink {
				j := i + 1
				for j < len(items) && items[j].Node == nil {
					if u2, ok2 := linkURLOf(items[j].Marks); ok2 && u2 == url {
						j++
						continue
					}
					break
				}
				cs, ce := e.buildNormalizedSegs(items[i:j], false)
				e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segLink, dest: url, childStart: cs, childEnd: ce})
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segCode, text: it.Text})
		} else {
			e.tmpSegsBuf = append(e.tmpSegsBuf, emitSeg{kind: segText, text: it.Text, mask: proseMaskOf(it.Marks)})
		}
		i++
	}
	start, end = e.normalizeSegsIntoPool(e.tmpSegsBuf[tmpBase:])
	e.tmpSegsBuf = e.tmpSegsBuf[:tmpBase]
	return start, end
}

func (e *inEmitter) nodeToEmitSeg(n *doc.Node) emitSeg {
	switch n.Kind() {
	case profile.Formula:
		d := "tex"
		if profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX))) == profile.DialectTypst {
			d = "typst"
		}
		return emitSeg{kind: segFormula, dialect: d, text: n.Slot(0).Content().Text()}
	case profile.ExtInline:
		kind, args := attrText(n, profile.FieldFlavor), attrText(n, profile.FieldArgs)
		if isKnownRichExt(kind) {
			cs, ce := e.buildNormalizedSegs(docItemsOf(n.Slot(0).Content()), false)
			return emitSeg{kind: segExt, extKind: kind, extArgs: args, rich: true, childStart: cs, childEnd: ce}
		}
		return emitSeg{kind: segExt, extKind: kind, extArgs: args, text: n.Slot(0).Content().Text()}
	case profile.OpaqueInline:
		flavor := attrText(n, profile.FieldFlavor)
		if flavor == "" {
			flavor = "html"
		}
		return emitSeg{kind: segExt, extKind: "raw", extArgs: flavor, text: opaqueInlineRaw(n)}
	default:
		for _, r := range e.codec.inlines {
			if r.Emit != nil {
				if text, args, richItems, ok := r.Emit(n); ok {
					if r.Rich {
						cs, ce := e.buildNormalizedSegs(richItems, false)
						return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, rich: true, childStart: cs, childEnd: ce}
					}
					return emitSeg{kind: segExt, extKind: r.Kind, extArgs: args, text: text}
				}
			}
		}
		return emitSeg{kind: segText}
	}
}

func trimUnicodeSpaceBounds(s string) (lo, hi int) {
	hi = len(s)
	for lo < hi {
		r, sz := utf8.DecodeRuneInString(s[lo:])
		if !unicode.IsSpace(r) {
			break
		}
		lo += sz
	}
	for hi > lo {
		r, sz := utf8.DecodeLastRuneInString(s[:hi])
		if !unicode.IsSpace(r) {
			break
		}
		hi -= sz
	}
	return lo, hi
}

func (e *inEmitter) normalizeSegsIntoPool(segs []emitSeg) (start, end int) {
	flat := e.flatSegsBuf[:0]
	for _, s := range segs {
		if s.kind == segText && s.text == "" {
			continue
		}
		if s.kind != segText || s.mask == 0 {
			flat = append(flat, s)
			continue
		}
		lo, hi := trimUnicodeSpaceBounds(s.text)
		if lo == hi {
			flat = append(flat, emitSeg{kind: segText, text: s.text})
			continue
		}
		if lo > 0 {
			flat = append(flat, emitSeg{kind: segText, text: s.text[:lo]})
		}
		flat = append(flat, emitSeg{kind: segText, text: s.text[lo:hi], mask: s.mask})
		if hi < len(s.text) {
			flat = append(flat, emitSeg{kind: segText, text: s.text[hi:]})
		}
	}
	e.flatSegsBuf = flat

	start = len(e.childSegsBuf)
	for _, s := range flat {
		if n := len(e.childSegsBuf); n > start && s.kind == segText && e.childSegsBuf[n-1].kind == segText && e.childSegsBuf[n-1].mask == s.mask {
			e.childSegsBuf[n-1].text += s.text
			continue
		}
		e.childSegsBuf = append(e.childSegsBuf, s)
	}
	return start, len(e.childSegsBuf)
}

func (e *inEmitter) emitInlineLineBuf(out *byteBuf, items []doc.Item, inTable, inLink, escapeTrailingAnchor bool) {
	if len(items) == 0 {
		return
	}
	if len(items) == 1 && items[0].Node == nil && (items[0].Marks == nil || items[0].Marks.Empty()) {
		text := items[0].Text
		if text == "" {
			return
		}
		startLen := out.Len()
		emitInLiteralRunBuf(out, text, inLitCtx{inTable: inTable, inLink: inLink})
		if escapeTrailingAnchor {
			escapeTrailingAnchorInBuf(out, startLen)
		}
		return
	}
	e.childSegsBuf = e.childSegsBuf[:0]
	e.tmpSegsBuf = e.tmpSegsBuf[:0]
	start, end := e.buildNormalizedSegs(items, !inLink)
	e.emitSegRange(out, start, end, inTable, inLink, escapeTrailingAnchor)
}

func (e *inEmitter) emitSegRange(b *byteBuf, segStart, segEnd int, inTable, inLink, escapeTrailingAnchor bool) {
	segs := e.childSegsBuf[segStart:segEnd]
	if len(segs) == 0 {
		return
	}
	startLen := b.Len()
	var active uint8

	transition := func(target uint8) byte {
		diff := active ^ target
		if diff == 0 {
			return 0
		}
		var last byte
		if active&inMaskStrike != 0 && target&inMaskStrike == 0 {
			b.WriteString("++")
			last = '+'
		}
		if stars := int(diff & (inMaskEm | inMaskStrong)); stars > 0 {
			writeRepeat(b, '*', stars)
			last = '*'
		}
		if active&inMaskStrike == 0 && target&inMaskStrike != 0 {
			b.WriteString("++")
			last = '+'
		}
		active = target
		return last
	}

	firstTransitionByte := func(from, to uint8) byte {
		diff := from ^ to
		switch {
		case diff == 0:
			return 0
		case from&inMaskStrike != 0 && to&inMaskStrike == 0:
			return '+'
		case diff&(inMaskEm|inMaskStrong) != 0:
			return '*'
		case from&inMaskStrike == 0 && to&inMaskStrike != 0:
			return '+'
		}
		return 0
	}

	lastDollarIdx, lastCloseBracketIdx := -1, -1
	for i, s := range segs {
		if e.segContainsByte(s, '$') {
			lastDollarIdx = i
		}
		if s.kind == segLink || e.segContainsByte(s, ']') {
			lastCloseBracketIdx = i
		}
	}

	afterArglessExt, afterDollarFormula := false, false
	for i, s := range segs {
		var nextByte byte
		nextNonSpace := false
		if i+1 < len(segs) {
			nextByte = firstSegEmittedByte(segs[i+1])
			nextNonSpace = segs[i+1].kind != segText || segs[i+1].mask != 0 || !startsWithSpaceSeq(segs[i+1].text)
		}
		prevNonSpace := b.Len() > startLen && !endsWithSpaceSeq(b.Bytes()[startLen:])
		prevArgless, prevDollar := afterArglessExt, afterDollarFormula
		afterArglessExt, afterDollarFormula = false, false

		switch s.kind {
		case segCode:
			transition(0)
			writeCodeSpan(b, s.text, false)
		case segText:
			openDelim := transition(s.mask)
			var nextTarget uint8
			if i+1 < len(segs) && segs[i+1].kind == segText {
				nextTarget = segs[i+1].mask
			}
			closeDelim := firstTransitionByte(active, nextTarget)
			nb := closeDelim
			if nb == 0 {
				nb = nextByte
			}
			emitInLiteralRunBuf(b, s.text, inLitCtx{
				inTable: inTable, inLink: inLink, openDelim: openDelim, closeDelim: closeDelim, nextByte: nb,
				prevNonSpace: prevNonSpace || openDelim != 0, nextNonSpace: nextNonSpace || closeDelim != 0,
				hasLaterDollar: i < lastDollarIdx, hasLaterBracket: i < lastCloseBracketIdx,
				afterArglessExt: prevArgless, afterDollar: prevDollar,
			})
		case segFormula:
			transition(0)
			var prevByte byte
			if b.Len() > startLen {
				prevByte = b.Bytes()[b.Len()-1]
			}
			if (s.dialect == "" || s.dialect == "tex") && prevByte != '$' && canEmitDollarFormula(s.text, nextByte) {
				b.WriteByte('$')
				b.WriteString(s.text)
				b.WriteByte('$')
				afterDollarFormula = true
			} else {
				dialect := s.dialect
				if dialect == "" {
					dialect = "tex"
				}
				b.WriteString("/math[")
				writeEscapedPairBuf(b, s.text, '[', ']')
				b.WriteString("](")
				writeEscapedPairBuf(b, dialect, '(', ')')
				b.WriteByte(')')
			}
		case segLink:
			transition(0)
			b.WriteByte('[')
			e.emitSegRange(b, s.childStart, s.childEnd, inTable, true, false)
			b.WriteString("](")
			writeInLinkDestBuf(b, s.dest)
			b.WriteByte(')')
		case segExt:
			transition(0)
			b.WriteByte('/')
			b.WriteString(s.extKind)
			b.WriteByte('[')
			if s.rich {
				e.emitSegRange(b, s.childStart, s.childEnd, inTable, true, false)
			} else {
				writeEscapedPairBuf(b, s.text, '[', ']')
			}
			b.WriteByte(']')
			if s.extArgs != "" {
				b.WriteByte('(')
				writeEscapedPairBuf(b, s.extArgs, '(', ')')
				b.WriteByte(')')
			} else {
				afterArglessExt = true
			}
		}
	}
	transition(0)
	if escapeTrailingAnchor {
		escapeTrailingAnchorInBuf(b, startLen)
	}
}

func (e *inEmitter) segContainsByte(s emitSeg, b byte) bool {
	switch s.kind {
	case segFormula:
		return b == '$' || strings.IndexByte(s.text, b) >= 0
	case segText, segCode:
		return strings.IndexByte(s.text, b) >= 0
	case segLink, segExt:
		if strings.IndexByte(s.dest, b) >= 0 || strings.IndexByte(s.text, b) >= 0 || strings.IndexByte(s.extArgs, b) >= 0 {
			return true
		}
		for _, c := range e.childSegsBuf[s.childStart:s.childEnd] {
			if e.segContainsByte(c, b) {
				return true
			}
		}
	}
	return false
}

func firstSegEmittedByte(s emitSeg) byte {
	switch s.kind {
	case segCode:
		return '`'
	case segText:
		if s.mask&(inMaskStrong|inMaskEm) != 0 {
			return '*'
		}
		if s.mask != 0 {
			return '+'
		}
		if len(s.text) > 0 {
			return s.text[0]
		}
	case segFormula:
		return '$'
	case segLink:
		return '['
	case segExt:
		return '/'
	}
	return 0
}

func trailingBackslashes(s string, end int) int {
	k := 0
	for i := end - 1; i >= 0 && s[i] == '\\'; i-- {
		k++
	}
	return k
}

func canEmitDollarFormula(src string, nextByte byte) bool {
	if src == "" || startsWithSpaceSeq(src) || endsWithSpaceSeq(src) || src[0] == '$' ||
		nextByte == '$' || (nextByte >= '0' && nextByte <= '9') || trailingBackslashes(src, len(src))%2 == 1 {
		return false
	}
	for i := 0; i < len(src); i++ {
		if src[i] == '$' && trailingBackslashes(src, i)%2 == 0 {
			return false
		}
	}
	return true
}

func writeEscapedPairBuf(b *byteBuf, s string, open, close byte) {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '\\' || c == open || c == close {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
}

func writeInLinkDestBuf(b *byteBuf, dest string) {
	needAngles := len(dest) > 0 && dest[0] == '<'
	if !needAngles {
		depth := 0
		for i := 0; i < len(dest) && !needAngles; i++ {
			switch dest[i] {
			case ' ', '\t':
				needAngles = true
			case '(':
				depth++
			case ')':
				depth--
				needAngles = depth < 0
			}
		}
		needAngles = needAngles || depth != 0
	}
	if needAngles {
		b.WriteByte('<')
		writeEscapedPairBuf(b, dest, '<', '>')
		b.WriteByte('>')
		return
	}
	writeEscapedPairBuf(b, dest, '\\', '\\')
}

type inLitCtx struct {
	inTable, inLink                 bool
	openDelim, closeDelim           byte
	nextByte                        byte
	prevNonSpace, nextNonSpace      bool
	hasLaterDollar, hasLaterBracket bool
	afterArglessExt, afterDollar    bool
}

func emitInLiteralRunBuf(b *byteBuf, s string, ctx inLitCtx) {
	for i, n := 0, len(s); i < n; {
		start := i
		for i < n && inCharTable[s[i]]&chInEscape == 0 {
			i++
		}
		if i > start {
			b.WriteString(s[start:i])
			if i >= n {
				break
			}
		}
		switch c := s[i]; c {
		case '\\':
			k := countRun(s, i, '\\')
			next := ctx.nextByte
			if i+k < n {
				next = s[i+k]
			}
			writeBackslashRun(b, k, next != 0 && inCharTable[next]&chInEscape != 0)
			i += k
		case '`':
			b.WriteString("\\`")
			i++
		case '*', '+':
			run := countRun(s, i, c)
			adjDelim := (i == 0 && ctx.openDelim == c) || (i+run == n && ctx.closeDelim == c)
			canOpen := (i+run < n && !startsWithSpaceSeq(s[i+run:])) || (i+run == n && ctx.nextNonSpace)
			canClose := (i > 0 && !endsWithSpaceSeq(s[:i])) || (i == 0 && ctx.prevNonSpace)
			if adjDelim || (c == '*' && run <= 3 && (canOpen || canClose)) {
				for range run {
					b.WriteByte('\\')
					b.WriteByte(c)
				}
			} else if c == '+' && run == 2 && (canOpen || canClose) &&
				!(i > 0 && i+2 < n && inCharTable[s[i-1]]&chInAlnum != 0 && inCharTable[s[i+2]]&chInAlnum != 0) {
				b.WriteString(`\++`)
			} else {
				b.WriteString(s[i : i+run])
			}
			i += run
		case '$':
			if i == 0 && ctx.afterDollar {
				b.WriteString(`\$`)
				i++
				continue
			}
			run := countRun(s, i, '$')
			if run == 1 {
				_, _, okInRun := findClosingDollar(s, i)
				canOpen := (i+1 < n && s[i+1] != '$' && !startsWithSpaceSeq(s[i+1:])) || (i+1 == n && ctx.nextNonSpace && ctx.nextByte != '$')
				if okInRun || ((ctx.hasLaterDollar || ctx.inTable) && canOpen) {
					b.WriteString(`\$`)
					i++
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run
		case '[', ']', '(', '/', '|':
			esc := (c == '[' && (ctx.inLink || ctx.hasLaterBracket || strings.Contains(s[i+1:], "]("))) ||
				(c == ']' && ctx.inLink) ||
				(c == '(' && i == 0 && ctx.afterArglessExt) ||
				(c == '/' && scanExtKindEnd(s, i) >= 0) ||
				(c == '|' && ctx.inTable)
			if esc {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
}

func escapeTrailingAnchorInBuf(b *byteBuf, startLen int) {
	if idx := trailingAnchorPos(b.Bytes()[startLen:]); idx > 0 {
		pos := startLen + idx
		b.WriteByte(0)
		bs := b.Bytes()
		copy(bs[pos+1:], bs[pos:len(bs)-1])
		bs[pos] = '\\'
	}
}
