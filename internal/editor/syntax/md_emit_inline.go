package syntax

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// --- Dirty Markdown Inline Emission (§2.4) ------------------------------

type mdEmitItem struct {
	kind                     uint8 // 0=text, 1=code, 2=link, 3=formula, 4=opaque, 5=ext
	text, linkURL, linkTitle string
	linkRef, extKind         string
	mask, fieldDelim         uint8
	linkStyle                profile.LinkRefStyle
	dialect                  profile.MathDialect
	children                 []mdEmitItem
}

func linkInfoOf(ms *doc.MarkSet) (url, title string, style profile.LinkRefStyle, refLabel string, ok bool) {
	if ms == nil {
		return "", "", 0, "", false
	}
	m, has := ms.Get(profile.Link)
	if !has {
		return "", "", 0, "", false
	}
	if v, h := m.Attrs.Get(profile.FieldURL); h {
		url = v.Text()
	}
	if v, h := m.Attrs.Get(profile.FieldTitle); h {
		title = v.Text()
	}
	if v, h := m.Attrs.Get(profile.FieldRefStyle); h {
		style = profile.LinkRefStyle(v.Int())
	}
	if v, h := m.Attrs.Get(profile.FieldRefLabel); h {
		refLabel = v.Text()
	}
	return url, title, style, refLabel, true
}

func fieldDelimOf(ms *doc.MarkSet) byte {
	if ms != nil {
		for _, k := range [2]doc.MarkKind{profile.Emphasis, profile.Strong} {
			if m, ok := ms.Get(k); ok {
				if v, h := m.Attrs.Get(profile.FieldDelim); h && v.Int() == '_' {
					return '_'
				}
			}
		}
	}
	return '*'
}

func (e *mdEmitter) buildMDEmitItems(items []doc.Item, allowLinks bool) []mdEmitItem {
	var out []mdEmitItem
	if allowLinks {
		out = e.emitBuf[:0]
	}
	for i := 0; i < len(items); {
		it := items[i]
		if it.Node != nil {
			n := it.Node
			switch n.Kind() {
			case profile.Formula:
				out = append(out, mdEmitItem{kind: 3, text: n.Slot(0).Content().Text(), dialect: profile.MathDialect(attrInt(n, profile.FieldDialect, int(profile.DialectTeX)))})
			case profile.OpaqueInline:
				out = append(out, mdEmitItem{kind: 4, text: opaqueInlineRaw(n)})
			case profile.ExtInline:
				ek := attrText(n, profile.FieldFlavor)
				e.loss.add("ext.inline", "unwrapped .in inline extension /"+ek)
				out = append(out, mdEmitItem{kind: 5, extKind: ek, children: e.buildMDEmitItems(docItemsOf(n.Slot(0).Content()), false)})
			}
			i++
			continue
		}
		if allowLinks {
			if url, title, st, refLbl, isLink := linkInfoOf(it.Marks); isLink {
				j := i + 1
				for j < len(items) && items[j].Node == nil {
					if u2, t2, s2, r2, ok2 := linkInfoOf(items[j].Marks); ok2 && u2 == url && t2 == title && s2 == st && r2 == refLbl {
						j++
						continue
					}
					break
				}
				if j == i+1 && !it.Marks.Has(profile.CodeMark) && proseMaskOf(it.Marks) == 0 {
					out = append(out, mdEmitItem{kind: 2, text: it.Text, linkURL: url, linkTitle: title, linkStyle: st, linkRef: refLbl})
				} else {
					out = append(out, mdEmitItem{kind: 2, linkURL: url, linkTitle: title, linkStyle: st, linkRef: refLbl, children: e.buildMDEmitItems(items[i:j], false)})
				}
				i = j
				continue
			}
		}
		if it.Marks != nil && it.Marks.Has(profile.CodeMark) {
			out = append(out, mdEmitItem{kind: 1, text: it.Text})
			i++
			continue
		}
		if mask := proseMaskOf(it.Marks); mask != 0 {
			lo, hi := trimSpaceBounds(it.Text)
			if lo > 0 {
				out = append(out, mdEmitItem{text: it.Text[:lo]})
			}
			if hi > lo {
				out = append(out, mdEmitItem{text: it.Text[lo:hi], mask: mask, fieldDelim: fieldDelimOf(it.Marks)})
			}
			if hi < len(it.Text) {
				out = append(out, mdEmitItem{text: it.Text[hi:]})
			}
		} else {
			out = append(out, mdEmitItem{text: it.Text})
		}
		i++
	}
	if allowLinks {
		e.emitBuf = out
	}
	return out
}

func isMDBOLTriggerByte(c byte) bool {
	switch c {
	case '#', '>', '`', '~', '$', '-', '*', '_', '+', '<', '[':
		return true
	}
	return c >= '0' && c <= '9'
}

func isSafeMDBOLPrefix(s string) bool {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) {
		return false
	}
	return !isMDBOLTriggerByte(s[i])
}

func mdLinkHasNewline(it *mdEmitItem) bool {
	return strings.IndexByte(it.text, '\n') >= 0 ||
		strings.IndexByte(it.linkTitle, '\n') >= 0 ||
		strings.IndexByte(it.linkURL, '\n') >= 0 ||
		strings.IndexByte(it.linkRef, '\n') >= 0 ||
		!mdEmitListSingleLine(it.children)
}

func mdEmitListSingleLine(list []mdEmitItem) bool {
	for i := range list {
		it := &list[i]
		if it.kind == 5 || (it.kind == 2 && mdLinkHasNewline(it)) || strings.IndexByte(it.text, '\n') >= 0 {
			return false
		}
	}
	return true
}

func mdEmitListSafeDirectParagraph(list []mdEmitItem) bool {
	if len(list) == 0 {
		return true
	}
	if list[0].kind != 0 || list[0].mask != 0 || !isSafeMDBOLPrefix(list[0].text) {
		return false
	}
	for i := range list {
		it := &list[i]
		if it.kind == 5 {
			return false
		}
		if it.kind == 2 {
			if mdLinkHasNewline(it) {
				return false
			}
			continue
		}
		if it.kind != 0 || it.mask != 0 {
			if strings.IndexByte(it.text, '\n') >= 0 {
				return false
			}
			continue
		}
		for rem := it.text; ; {
			nl := strings.IndexByte(rem, '\n')
			if nl < 0 {
				break
			}
			rem = rem[nl+1:]
			if !isSafeMDBOLPrefix(rem) {
				return false
			}
		}
	}
	return true
}

func (e *mdEmitter) emitInlineItems(items []doc.Item, inTable bool) string {
	return e.emitMDEmitList(e.buildMDEmitItems(items, true), inTable)
}

func (e *mdEmitter) emitMDEmitList(list []mdEmitItem, inTable bool) string {
	if len(list) == 0 {
		return ""
	}
	var b byteBuf
	e.emitMDEmitListTo(&b, list, inTable)
	return b.String()
}

func (e *mdEmitter) emitMDEmitListTo(b *byteBuf, list []mdEmitItem, inTable bool) {
	if len(list) == 0 {
		return
	}
	startLen := b.Len()
	for i, it := range list {
		switch it.kind {
		case 1:
			writeCodeSpan(b, it.text, inTable)
		case 3:
			if it.dialect == profile.DialectTypst {
				e.loss.add("math.typst", "exported inline Typst formula as $...$")
			}
			b.WriteByte('$')
			if inTable && strings.IndexByte(it.text, '|') >= 0 {
				b.WriteString(strings.ReplaceAll(it.text, "|", `\|`))
			} else {
				b.WriteString(it.text)
			}
			b.WriteByte('$')
		case 4:
			b.WriteString(it.text)
		case 5:
			e.emitMDEmitListTo(b, it.children, inTable)
		case 2:
			if it.linkStyle == profile.LinkInline {
				b.WriteByte('[')
				if len(it.children) == 0 {
					emitMDPlainText(b, it.text, inTable)
				} else {
					e.emitMDEmitListTo(b, it.children, inTable)
				}
				b.WriteString("](")
				writeMDLinkDest(b, it.linkURL, it.linkTitle)
				b.WriteByte(')')
				continue
			}
			var label string
			if len(it.children) == 0 {
				var lb byteBuf
				emitMDPlainText(&lb, it.text, inTable)
				label = lb.String()
			} else {
				label = e.emitMDEmitList(it.children, inTable)
			}
			switch it.linkStyle {
			case profile.LinkAutolink:
				if label == it.linkURL {
					b.WriteByte('<')
					b.WriteString(it.linkURL)
					b.WriteByte('>')
					continue
				}
			case profile.LinkRefShortcut, profile.LinkRefCollapsed, profile.LinkRefFull:
				b.WriteByte('[')
				b.WriteString(label)
				b.WriteByte(']')
				if it.linkStyle != profile.LinkRefFull && normalizeRefLabel(label) == normalizeRefLabel(it.linkRef) {
					if it.linkStyle == profile.LinkRefCollapsed {
						b.WriteString("[]")
					}
				} else {
					b.WriteByte('[')
					b.WriteString(it.linkRef)
					b.WriteByte(']')
				}
				continue
			}
			b.WriteByte('[')
			b.WriteString(label)
			b.WriteString("](")
			writeMDLinkDest(b, it.linkURL, it.linkTitle)
			b.WriteByte(')')
		case 0:
			emitPart := func(part string, nextR rune) {
				if it.mask == 0 {
					emitMDPlainText(b, part, inTable)
				} else {
					emitMDMarkedText(b, part, it.mask, it.fieldDelim, lastEmittedRune(b.Bytes()[startLen:]), nextR, inTable)
				}
			}
			if inTable && strings.IndexByte(it.text, '\n') >= 0 {
				for pi, rem := 0, it.text; ; pi++ {
					if pi > 0 {
						b.WriteString("<br>")
					}
					part, after, hasNL := strings.Cut(rem, "\n")
					if part != "" {
						nextR := rune('<')
						if !hasNL {
							nextR = nextMDEmitRune(list, i+1)
						}
						emitPart(part, nextR)
					}
					if !hasNL {
						break
					}
					rem = after
				}
			} else {
				emitPart(it.text, nextMDEmitRune(list, i+1))
			}
		}
	}
}

func emitMDMarkedText(b *byteBuf, text string, mask uint8, fieldDelim byte, prevRune, nextRune rune, inTable bool) {
	if text == "" {
		return
	}
	firstInner, _ := utf8.DecodeRuneInString(text)
	lastInner, _ := utf8.DecodeLastRuneInString(text)
	delim := fieldDelim
	if (delim != '_' && delim != '*') || (delim == '_' && (isWordRune(prevRune) || isWordRune(nextRune))) {
		delim = '*'
	}
	canOpenStar, _ := flankRunes(prevRune, firstInner, delim)
	_, canCloseStar := flankRunes(lastInner, nextRune, delim)
	canOpenStrike, _ := flankRunes(prevRune, firstInner, '~')
	_, canCloseStrike := flankRunes(lastInner, nextRune, '~')
	canFlankStar, canFlankStrike := canOpenStar && canCloseStar, canOpenStrike && canCloseStrike

	writeStrike := func(tag string) {
		if mask&inMaskStrike == 0 {
			return
		}
		if canFlankStrike {
			b.WriteString("~~")
		} else {
			b.WriteString(tag)
		}
	}
	writeStrike("<del>")
	if mask&(inMaskEm|inMaskStrong) == 0 {
		emitMDPlainText(b, text, inTable)
	} else if !canFlankStar {
		if mask&inMaskStrong != 0 {
			b.WriteString("<strong>")
		}
		if mask&inMaskEm != 0 {
			b.WriteString("<em>")
		}
		emitMDPlainText(b, text, inTable)
		if mask&inMaskEm != 0 {
			b.WriteString("</em>")
		}
		if mask&inMaskStrong != 0 {
			b.WriteString("</strong>")
		}
	} else {
		n := int(mask & (inMaskEm | inMaskStrong))
		writeRepeat(b, delim, n)
		emitMDPlainText(b, text, inTable)
		writeRepeat(b, delim, n)
	}
	writeStrike("</del>")
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func lastEmittedRune(b []byte) rune {
	if len(b) == 0 {
		return ' '
	}
	r, _ := utf8.DecodeLastRune(b)
	return r
}

func nextMDEmitRune(list []mdEmitItem, idx int) rune {
	if idx >= len(list) {
		return ' '
	}
	switch it := list[idx]; it.kind {
	case 0:
		if it.text == "" {
			return ' '
		}
		r, _ := utf8.DecodeRuneInString(it.text)
		return r
	case 1:
		return '`'
	case 2:
		return '['
	case 3:
		return '$'
	case 4:
		return '<'
	}
	return ' '
}

func emitMDPlainText(b *byteBuf, s string, inTable bool) {
	for i, n := 0, len(s); i < n; {
		start := i
		for i < n && mdCharTable[s[i]]&(mdChInlineTrig|mdChTableTrig) == 0 {
			i++
		}
		if i > start {
			b.WriteString(s[start:i])
			if i >= n {
				break
			}
		}
		switch c := s[i]; c {
		case '*', '_', '~':
			run := countRun(s, i, c)
			if c != '~' || run <= 2 {
				if co, cc := computeMDFlanking(s, i, run, c); co || cc {
					for range run {
						b.WriteByte('\\')
						b.WriteByte(c)
					}
					i += run
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run
		case '\\', '`', '|', '[', '<', '$':
			esc := false
			switch c {
			case '\\':
				esc = i+1 < n && (mdCharTable[s[i+1]]&mdChPunct != 0 || s[i+1] == '\n')
			case '`':
				esc = true
			case '|':
				esc = inTable
			case '[':
				cl := strings.IndexByte(s[i+1:], ']')
				esc = (i+1 < n && s[i+1] == '^') || (cl >= 0 && i+2+cl < n && (s[i+2+cl] == '(' || s[i+2+cl] == '['))
			case '<':
				_, _, _, isAuto := matchMDAutolink(s, i)
				_, _, isHTML := matchInlineHTMLTag(s, i)
				esc = isAuto || isHTML
			case '$':
				_, _, esc = findClosingDollar(s, i)
			}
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

func escapeMDBOLIfNeeded(line string) string {
	st := 0
	for st < len(line) && (line[st] == ' ' || line[st] == '\t') {
		st++
	}
	if st >= len(line) || !isMDBOLTriggerByte(line[st]) {
		return line
	}
	rest := line[st:]
	if rest[0] >= '0' && rest[0] <= '9' {
		if _, _, _, mLen, ok := matchMDListMarker(rest); ok && mLen >= 2 {
			dIdx := st + mLen - 2
			return line[:dIdx] + `\` + line[dIdx:]
		}
		return line
	}
	need := isMDBlockLine(rest, false, true, true)
	if !need && rest[0] == '[' {
		end := scanBracketSpan(rest, 0, false)
		need = end > 2 && end < len(rest) && rest[end] == ':' && strings.IndexByte(rest[1:end-1], '[') < 0
	}
	if need {
		return line[:st] + `\` + line[st:]
	}
	return line
}

func writeMDLinkDest(b *byteBuf, url, title string) {
	if needsMDAngleDest(url) {
		b.WriteByte('<')
		b.WriteString(url)
		b.WriteByte('>')
	} else {
		b.WriteString(url)
	}
	if title != "" {
		b.WriteString(` "`)
		b.WriteString(strings.ReplaceAll(title, `"`, `\"`))
		b.WriteByte('"')
	}
}

func needsMDAngleDest(url string) bool {
	for i := 0; i < len(url); i++ {
		if url[i] == ' ' || url[i] == '\t' || url[i] == '(' || url[i] == ')' {
			return true
		}
	}
	return false
}
