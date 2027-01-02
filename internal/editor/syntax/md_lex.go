package syntax

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caelyreth/incipit/internal/editor/profile"
)

// Stateless CommonMark/GFM lexical helpers shared by parser and emitter.

func asciiLower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func normalizeRefLabel[S byteSeq](b S) string {
	var out strings.Builder
	inWS := true
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if !inWS {
				out.WriteByte(' ')
				inWS = true
			}
			continue
		}
		inWS = false
		out.WriteByte(asciiLower(c))
	}
	return strings.TrimRight(out.String(), " ")
}

func flankRunes(before, after rune, delim byte) (canOpen, canClose bool) {
	bSpace, aSpace := isMDSpaceRune(before), isMDSpaceRune(after)
	bPunct, aPunct := isMDPunctRune(before), isMDPunctRune(after)
	left := !aSpace && (!aPunct || bSpace || bPunct)
	right := !bSpace && (!bPunct || aSpace || aPunct)
	if delim == '_' {
		return left && (!right || bPunct), right && (!left || aPunct)
	}
	return left, right
}

func computeMDFlanking[S byteSeq](s S, i, run int, delim byte) (canOpen, canClose bool) {
	before, after := rune(' '), rune(' ')
	if i > 0 {
		if s[i-1] < 0x80 {
			before = rune(s[i-1])
		} else {
			before = decodeEdgeRune(s[:i], true)
		}
	}
	if i+run < len(s) {
		if s[i+run] < 0x80 {
			after = rune(s[i+run])
		} else {
			after = decodeEdgeRune(s[i+run:], false)
		}
	}
	canOpen, canClose = flankRunes(before, after, delim)
	if delim == '~' && run > 2 {
		return false, false
	}
	return canOpen, canClose
}

func isMDSpaceRune(r rune) bool {
	if r < 0x80 {
		return mdCharTable[byte(r)]&mdChSpace != 0
	}
	return unicode.IsSpace(r)
}

func isMDPunctRune(r rune) bool {
	if r < 0x80 {
		return mdCharTable[byte(r)]&mdChPunct != 0
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}

func skipMDSpace[S byteSeq](s S, i int) int {
	for i < len(s) && mdCharTable[s[i]]&mdChSpace != 0 {
		i++
	}
	return i
}

func scanMDQuotedTitle[S byteSeq](s S, start int) (raw S, end int, ok bool) {
	var zero S
	if start >= len(s) {
		return zero, 0, false
	}
	var closeCh byte
	switch s[start] {
	case '"', '\'':
		closeCh = s[start]
	case '(':
		closeCh = ')'
	default:
		return zero, 0, false
	}
	j := start + 1
	for j < len(s) && s[j] != closeCh {
		if s[j] == '\\' && j+1 < len(s) {
			j += 2
			continue
		}
		j++
	}
	if j >= len(s) {
		return zero, 0, false
	}
	return s[start+1 : j], j + 1, true
}

func scanMDLinkDest[S byteSeq](s S, start int, allowParens bool) (raw S, end int, angle, ok bool) {
	var zero S
	n := len(s)
	if start >= n {
		return zero, 0, false, false
	}
	if s[start] == '<' {
		j := start + 1
		for j < n && s[j] != '>' && s[j] != '\n' {
			if s[j] == '\\' && j+1 < n {
				j += 2
				continue
			}
			j++
		}
		if j >= n || s[j] != '>' {
			return zero, 0, false, false
		}
		return s[start+1 : j], j + 1, true, true
	}
	i, pDepth := start, 0
	for i < n && mdCharTable[s[i]]&mdChSpace == 0 {
		if allowParens {
			if s[i] == '\\' && i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				i += 2
				continue
			}
			if s[i] == '(' {
				pDepth++
			} else if s[i] == ')' {
				if pDepth == 0 {
					break
				}
				pDepth--
			}
		}
		i++
	}
	if pDepth != 0 || (!allowParens && i == start) {
		return zero, 0, false, false
	}
	return s[start:i], i, false, true
}

func parseRefDefLine[S byteSeq](rest S) (label, url, title string, ok bool) {
	if len(rest) < 4 || rest[0] != '[' {
		return "", "", "", false
	}
	j := 1
	for j < len(rest) && rest[j] != ']' {
		if rest[j] == '\\' && j+1 < len(rest) {
			j += 2
			continue
		}
		if rest[j] == '[' {
			return "", "", "", false
		}
		j++
	}
	if j <= 1 || j+1 >= len(rest) || rest[j] != ']' || rest[j+1] != ':' {
		return "", "", "", false
	}
	label = sanitizeMDLiteralSeq(rest[1:j])
	k := j + 2
	for k < len(rest) && (rest[k] == ' ' || rest[k] == '\t') {
		k++
	}
	rawURL, k, _, uok := scanMDLinkDest(rest, k, false)
	if !uok {
		return "", "", "", false
	}
	url = sanitizeMDLiteralSeq(rawURL)
	spBefore := 0
	for k < len(rest) && (rest[k] == ' ' || rest[k] == '\t') {
		spBefore, k = spBefore+1, k+1
	}
	if k < len(rest) {
		if spBefore == 0 {
			return "", "", "", false
		}
		tRaw, tEnd, tok := scanMDQuotedTitle(rest, k)
		if !tok || !isBlankSeq(rest[tEnd:]) {
			return "", "", "", false
		}
		title = sanitizeMDLiteralSeq(tRaw)
	}
	return label, url, title, true
}

func parseMDLinkDestAndTitle[S byteSeq](s S, baseStr string, start int) (url, title string, end int, angleDest, ok bool) {
	n := len(s)
	i := skipMDSpace(s, start)
	if i >= n {
		return "", "", 0, false, false
	}
	if s[i] == ')' {
		return "", "", i + 1, false, true
	}
	uStart := i
	rawURL, next, angle, uok := scanMDLinkDest(s, i, true)
	if !uok {
		return "", "", 0, false, false
	}
	if baseStr != "" && indexByteSeq(rawURL, '\\') < 0 {
		if angle {
			url = baseStr[uStart+1 : next-1]
		} else {
			url = baseStr[uStart:next]
		}
	} else {
		url = unescapeMDPunctSeq(rawURL)
	}
	angleDest = angle
	i = skipMDSpace(s, next)
	if i < n && s[i] == ')' {
		return url, "", i + 1, angleDest, true
	}
	if i == next || i >= n {
		return "", "", 0, false, false
	}
	tStart := i
	tRaw, tEnd, tok := scanMDQuotedTitle(s, i)
	if !tok {
		return "", "", 0, false, false
	}
	if baseStr != "" && indexByteSeq(tRaw, '\\') < 0 {
		title = baseStr[tStart+1 : tEnd-1]
	} else {
		title = unescapeMDPunctSeq(tRaw)
	}
	i = skipMDSpace(s, tEnd)
	if i >= n || s[i] != ')' {
		return "", "", 0, false, false
	}
	return url, title, i + 1, angleDest, true
}

func matchMDStandaloneImage[S byteSeq](baseOff uint32, line S) (alt mdSpan, url, title string, angleDest, ok bool) {
	line = trimRightSpaces(line)
	if len(line) < 5 || line[0] != '!' || line[1] != '[' {
		return mdSpan{}, "", "", false, false
	}
	i := scanBracketSpan(line, 1, false)
	if i < 0 || i >= len(line) || line[i] != '(' {
		return mdSpan{}, "", "", false, false
	}
	uStr, tStr, endPos, angle, matched := parseMDLinkDestAndTitle(line, "", i+1)
	if !matched || endPos != len(line) {
		return mdSpan{}, "", "", false, false
	}
	return mdSpan{baseOff + 2, baseOff + uint32(i-1)}, uStr, tStr, angle, true
}

func unescapeMDPunctSeq[S byteSeq](b S) string {
	s := sanitizeMDLiteralSeq(b)
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && mdCharTable[s[i+1]]&mdChPunct != 0 {
			sb.WriteByte(s[i+1])
			i += 2
		} else {
			sb.WriteByte(s[i])
			i++
		}
	}
	return sb.String()
}

func findFootnoteRefClose(s []byte, from int) int {
	i := from
	for i < len(s) && s[i] != ']' {
		if mdCharTable[s[i]]&mdChSpace != 0 || s[i] == '[' {
			return -1
		}
		i++
	}
	if i > from && i < len(s) && s[i] == ']' {
		return i
	}
	return -1
}

func matchMDAutolink[S byteSeq](s S, start int) (url string, end int, hitEOL, ok bool) {
	gt := indexByteSeq(s[start+1:], '>')
	if gt < 0 {
		return "", 0, true, false
	}
	inner := s[start+1 : start+1+gt]
	if len(inner) < 3 {
		return "", 0, false, false
	}
	noCtrl := func(b S) bool {
		for k := 0; k < len(b); k++ {
			if b[k] <= 0x20 || b[k] == '<' {
				return false
			}
		}
		return true
	}
	if mdCharTable[inner[0]]&mdChAlpha != 0 {
		if colon := indexByteSeq(inner, ':'); colon >= 2 && colon <= 32 && noCtrl(inner[colon+1:]) {
			valid := true
			for k := 1; k < colon; k++ {
				if c := inner[k]; mdCharTable[c]&mdChAlnum == 0 && c != '+' && c != '.' && c != '-' {
					valid = false
					break
				}
			}
			if valid {
				return sanitizeMDLiteralSeq(inner), start + 2 + gt, false, true
			}
		}
	}
	if at := indexByteSeq(inner, '@'); at > 0 && at < len(inner)-1 && noCtrl(inner) && indexByteSeq(inner[at+1:], '.') > 0 {
		return sanitizeMDLiteralSeq(inner), start + 2 + gt, false, true
	}
	return "", 0, false, false
}

func matchInlineHTMLTag[S byteSeq](s S, start int) (end int, hitEOL, ok bool) {
	n := len(s)
	if start+2 >= n {
		return 0, false, false
	}
	if start+4 <= n && s[start+1] == '!' && s[start+2] == '-' && s[start+3] == '-' {
		if idx := index3Bytes(s[start+4:], '-', '-', '>'); idx >= 0 {
			return start + 7 + idx, false, true
		}
		return 0, true, false
	}
	if s[start+1] == '/' {
		if start+3 >= n || mdCharTable[s[start+2]]&mdChAlpha == 0 {
			return 0, false, false
		}
		j := start + 3
		for j < n && mdCharTable[s[j]]&mdChHTMLName != 0 {
			j++
		}
		j = skipMDSpace(s, j)
		if j < n && s[j] == '>' {
			return j + 1, false, true
		}
		return 0, j >= n, false
	}
	if mdCharTable[s[start+1]]&mdChAlpha == 0 {
		return 0, false, false
	}
	j := start + 2
	for j < n && mdCharTable[s[j]]&mdChHTMLName != 0 {
		j++
	}
	if j >= n || mdCharTable[s[j]]&mdChTagStop == 0 {
		return 0, false, false
	}
	for inQuote := byte(0); j < n; j++ {
		c := s[j]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
		} else if c == '<' {
			return 0, false, false
		} else if c == '>' {
			return j + 1, false, true
		}
	}
	return 0, true, false
}

func decodeHTMLEntity(s []byte, start int) (str string, raw []byte, end int, ok bool) {
	semi, lim := -1, min(start+16, len(s))
	for j := start + 1; j < lim; j++ {
		if s[j] == ';' {
			semi = j
			break
		}
		if s[j] == '&' || mdCharTable[s[j]]&mdChSpace != 0 {
			return "", nil, 0, false
		}
	}
	if semi <= start+1 {
		return "", nil, 0, false
	}
	inner := s[start+1 : semi]
	if inner[0] == '#' {
		base, digits := 10, inner[1:]
		if len(inner) >= 2 && (inner[1] == 'x' || inner[1] == 'X') {
			base, digits = 16, inner[2:]
		}
		val, err := strconv.ParseUint(string(digits), base, 32)
		if err != nil {
			return "", nil, 0, false
		}
		r := rune(val)
		if r == 0 || !utf8.ValidRune(r) {
			r = utf8.RuneError
		}
		var buf [4]byte
		return "", buf[:utf8.EncodeRune(buf[:], r)], semi + 1, true
	}
	switch string(inner) {
	case "amp":
		return "&", nil, semi + 1, true
	case "lt":
		return "<", nil, semi + 1, true
	case "gt":
		return ">", nil, semi + 1, true
	case "quot":
		return "\"", nil, semi + 1, true
	case "apos":
		return "'", nil, semi + 1, true
	case "nbsp":
		return "\u00a0", nil, semi + 1, true
	}
	return "", nil, 0, false
}

func scanMDIndent(b []byte, maxCols int) (cols, off int) {
	for off < len(b) && (maxCols < 0 || cols < maxCols) {
		if b[off] == ' ' {
			cols, off = cols+1, off+1
		} else if b[off] == '\t' {
			cols, off = cols+4-(cols%4), off+1
		} else {
			break
		}
	}
	return cols, off
}

func countMDIndentCols(b []byte) (int, int) { return scanMDIndent(b, -1) }
func stripMDIndentCols(b []byte, maxCols int) int {
	_, off := scanMDIndent(b, maxCols)
	return off
}

func matchMDFencedCodeOpen[S byteSeq](rest S) (delim byte, fLen uint8, infoOff, infoLen int, ok bool) {
	delim = rest[0]
	n := countRun(rest, 0, delim)
	if n < 3 {
		return 0, 0, 0, 0, false
	}
	after := rest[n:]
	if delim == '`' && indexByteSeq(after, '`') >= 0 {
		return 0, 0, 0, 0, false
	}
	if lo, hi := trimSpaceBounds(after); hi > lo {
		infoOff, infoLen = n+lo, hi-lo
	}
	return delim, uint8(min(n, 255)), infoOff, infoLen, true
}

func matchMDMathBlockOpen[S byteSeq](rest S) (fLen uint8, dialect string, ok bool) {
	n := countRun(rest, 0, '$')
	if n < 2 || indexByteSeq(rest[n:], '$') >= 0 {
		return 0, "", false
	}
	if lo, hi := trimSpaceBounds(rest[n:]); hi > lo {
		for k := lo; k < hi; k++ {
			if mdCharTable[rest[n+k]]&mdChSpace != 0 {
				return 0, "", false
			}
		}
		dialect = strings.ToLower(string(rest[n+lo : n+hi]))
	}
	return uint8(min(n, 255)), dialect, true
}

func matchATXHeading[S byteSeq](rest S) (level, contentOff, contentLen int, hasClosing, ok bool) {
	level = min(countRun(rest, 0, '#'), 7)
	if level < 1 || level > 6 || (level < len(rest) && rest[level] != ' ' && rest[level] != '\t') {
		return 0, 0, 0, false, false
	}
	lo, hi := trimSpaceBounds(rest[level:])
	lo, hi = lo+level, hi+level
	hEnd := hi
	for hEnd > lo && rest[hEnd-1] == '#' {
		hEnd--
	}
	if hEnd < hi && (hEnd == lo || rest[hEnd-1] == ' ' || rest[hEnd-1] == '\t') {
		hasClosing = true
		hi = hEnd
		for hi > lo && (rest[hi-1] == ' ' || rest[hi-1] == '\t') {
			hi--
		}
	}
	return level, lo, hi - lo, hasClosing, true
}

func matchSetextUnderline(rest []byte) (delim byte, fLen uint8, ok bool) {
	delim = rest[0]
	n := countRun(rest, 0, delim)
	if n == 0 || !isBlankSeq(rest[n:]) {
		return 0, 0, false
	}
	return delim, uint8(min(n, 255)), true
}

func matchThematicBreak[S byteSeq](rest S) (byte, bool) {
	ch := rest[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return 0, false
	}
	cnt := 0
	for i := 0; i < len(rest); i++ {
		if rest[i] == ch {
			cnt++
		} else if rest[i] != ' ' && rest[i] != '\t' {
			return 0, false
		}
	}
	return ch, cnt >= 3
}

func matchMDListMarker[S byteSeq](rest S) (style profile.ListStyle, startNum int, delim byte, markerLen int, ok bool) {
	if len(rest) == 0 {
		return 0, 0, 0, 0, false
	}
	c0 := rest[0]
	if c0 == '-' || c0 == '*' || c0 == '+' {
		if len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t' {
			return profile.Bullet, 1, c0, min(2, len(rest)), true
		}
		return 0, 0, 0, 0, false
	}
	if c0 >= '0' && c0 <= '9' {
		j, val := 0, 0
		for j < len(rest) && j < 9 && rest[j] >= '0' && rest[j] <= '9' {
			val, j = val*10+int(rest[j]-'0'), j+1
		}
		if j > 0 && j < len(rest) && (rest[j] == '.' || rest[j] == ')') &&
			(j+1 == len(rest) || rest[j+1] == ' ' || rest[j+1] == '\t') {
			return profile.Ordered, val, rest[j], min(j+2, len(rest)), true
		}
	}
	return 0, 0, 0, 0, false
}

func isMDBlockInterrupt(txt []byte, hasHTML bool) bool {
	ind, st := countMDIndentCols(txt)
	return ind < 4 && st < len(txt) && isMDBlockLine(txt[st:], false, hasHTML, false)
}

func isMDBlockLine[S byteSeq](rest S, allowAnyOrdered, hasHTML, allowType7 bool) bool {
	switch rest[0] {
	case '#':
		_, _, _, _, ok := matchATXHeading(rest)
		return ok
	case '>':
		return true
	case '`', '~':
		_, _, _, _, ok := matchMDFencedCodeOpen(rest)
		return ok
	case '$':
		_, _, ok := matchMDMathBlockOpen(rest)
		return ok
	case '-', '*', '_':
		if _, ok := matchThematicBreak(rest); ok {
			return true
		}
		if rest[0] != '_' {
			_, _, _, _, ok := matchMDListMarker(rest)
			return ok
		}
	case '+':
		_, _, _, _, ok := matchMDListMarker(rest)
		return ok
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		_, startNum, _, _, ok := matchMDListMarker(rest)
		return ok && (allowAnyOrdered || startNum == 1)
	case '<':
		return hasHTML && matchHTMLBlockStart(rest, allowType7) > 0
	}
	return false
}

func matchHTMLBlockStart[S byteSeq](rest S, allowType7 bool) int {
	if len(rest) < 3 || rest[0] != '<' {
		return 0
	}
	if len(rest) >= 4 && rest[1] == '!' && rest[2] == '-' && rest[3] == '-' {
		return 2
	}
	if rest[1] == '?' {
		return 3
	}
	if hasPrefixStr(rest, "<![CDATA[") {
		return 5
	}
	if rest[1] == '!' && mdCharTable[rest[2]]&mdChAlpha != 0 {
		return 4
	}
	isClose, nameStart := rest[1] == '/', 1
	if isClose {
		nameStart = 2
	}
	if nameStart >= len(rest) || mdCharTable[rest[nameStart]]&mdChAlpha == 0 {
		return 0
	}
	j := nameStart
	for j < len(rest) && mdCharTable[rest[j]]&mdChHTMLName != 0 {
		j++
	}
	if tagLen := j - nameStart; tagLen <= 12 {
		var lower [12]byte
		for k := range tagLen {
			lower[k] = asciiLower(rest[nameStart+k])
		}
		tag := string(lower[:tagLen])
		atEnd := j == len(rest) || rest[j] == ' ' || rest[j] == '\t' || rest[j] == '>'
		if !isClose && atEnd && (tag == "pre" || tag == "script" || tag == "style" || tag == "textarea") {
			return 1
		}
		if (atEnd || (j+1 < len(rest) && rest[j] == '/' && rest[j+1] == '>')) && isHTMLType6Tag(tag) {
			return 6
		}
	}
	if allowType7 {
		if end, _, ok := matchInlineHTMLTag(rest, 0); ok && isBlankSeq(rest[end:]) {
			return 7
		}
	}
	return 0
}

func isHTMLType6Tag(tag string) bool {
	switch tag {
	case "address", "article", "aside", "base", "basefont", "blockquote", "body",
		"caption", "center", "col", "colgroup", "dd", "details", "dialog", "dir",
		"div", "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form",
		"frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head", "header",
		"hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem",
		"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search",
		"section", "summary", "table", "tbody", "td", "tfoot", "th", "thead",
		"title", "tr", "track", "ul":
		return true
	}
	return false
}

func isHTMLBlockEnd(txt []byte, htmlType int) bool {
	switch htmlType {
	case 1:
		return containsFoldBytes(txt, "</pre>") || containsFoldBytes(txt, "</script>") || containsFoldBytes(txt, "</style>") || containsFoldBytes(txt, "</textarea>")
	case 2:
		return bytes.Contains(txt, []byte("-->"))
	case 3:
		return bytes.Contains(txt, []byte("?>"))
	case 4:
		return bytes.IndexByte(txt, '>') >= 0
	case 5:
		return bytes.Contains(txt, []byte("]]>"))
	}
	return false
}

func containsFoldBytes(haystack []byte, lowerNeedle string) bool {
	nl := len(lowerNeedle)
	for i := 0; i <= len(haystack)-nl; i++ {
		match := true
		for j := range nl {
			if asciiLower(haystack[i+j]) != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
