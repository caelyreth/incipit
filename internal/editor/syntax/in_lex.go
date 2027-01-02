package syntax

import (
	"strconv"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/profile"
)

// Stateless .in v1 lexical helpers shared by parser and emitter (§2.2, §4.1, §4.8, §5).

func isKeyChar(c byte) bool    { return inCharTable[c]&chInKey != 0 }
func isLowerAlpha(c byte) bool { return c >= 'a' && c <= 'z' }

func splitInLinesInto(dst []inLineRec, s string) []inLineRec {
	if s == "" {
		return dst[:0]
	}
	if s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	if cap(dst) == 0 {
		dst = make([]inLineRec, 0, strings.Count(s, "\n")+1)
	} else {
		dst = dst[:0]
	}
	for start := 0; start <= len(s); {
		rel := strings.IndexByte(s[start:], '\n')
		if rel < 0 {
			dst = append(dst, inLineRec{start: start, end: len(s)})
			break
		}
		end := start + rel
		dst = append(dst, inLineRec{start: start, end: end})
		start = end + 1
	}
	return dst
}

func spacesOf(n int) string {
	const pad64 = "                                                                "
	if n <= 0 {
		return ""
	}
	if n <= len(pad64) {
		return pad64[:n]
	}
	return strings.Repeat(" ", n)
}

func stripIndent[S byteSeq](s S, cols int) S {
	if cols == 0 {
		return s
	}
	return s[min(countRun(s, 0, ' '), cols):]
}

func matchHeaderKV[S byteSeq](line S) (key, val S, ok bool) {
	var zero S
	if len(line) < 4 || line[0] != '/' || !isLowerAlpha(line[1]) {
		return zero, zero, false
	}
	j := 2
	for j < len(line) && isKeyChar(line[j]) {
		j++
	}
	if j-1 > 64 {
		return zero, zero, false
	}
	rem := len(line) - j
	if rem >= 3 && line[j] == ' ' && line[j+1] == '=' && line[j+2] == ' ' {
		return line[1:j], line[j+3:], true
	}
	if rem == 2 && line[j] == ' ' && line[j+1] == '=' {
		return line[1:j], zero, true
	}
	return zero, zero, false
}

func matchHeading[S byteSeq](line S) (level int, content S, ok bool) {
	var zero S
	if len(line) < 2 || line[0] != '=' {
		return 0, zero, false
	}
	for level < len(line) && level < 7 && line[level] == '=' {
		level++
	}
	if level < 1 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, zero, false
	}
	return level, line[level+1:], true
}

func matchTaskSuffix[S byteSeq](line S, idx int) (profile.Task, int, bool) {
	if idx >= len(line) {
		return 0, 0, false
	}
	if line[idx] == ' ' {
		return profile.NoTask, idx + 1, true
	}
	if idx+1 < len(line) && line[idx+1] == ' ' {
		if line[idx] == '-' {
			return profile.TaskOpen, idx + 2, true
		}
		if line[idx] == '+' {
			return profile.TaskDone, idx + 2, true
		}
	}
	return 0, 0, false
}

func matchListMarker[S byteSeq](line S) (style profile.ListStyle, start int, task profile.Task, explicitStart bool, mLen int, ok bool) {
	if len(line) < 2 {
		return 0, 0, 0, false, 0, false
	}
	switch line[0] {
	case '-':
		if t, n, ok := matchTaskSuffix(line, 1); ok {
			return profile.Bullet, 1, t, false, n, true
		}
	case '+':
		if t, n, ok := matchTaskSuffix(line, 1); ok {
			return profile.Ordered, 1, t, false, n, true
		}
		j, val := 1, 0
		for j < len(line) && j <= 10 && line[j] >= '0' && line[j] <= '9' {
			val, j = val*10+int(line[j]-'0'), j+1
		}
		if digits := j - 1; digits >= 1 && digits <= 9 {
			if t, n, ok := matchTaskSuffix(line, j); ok {
				return profile.Ordered, val, t, true, n, true
			}
		}
	}
	return 0, 0, 0, false, 0, false
}

func isBlockStarter[S byteSeq](line S) bool {
	if len(line) == 0 {
		return false
	}
	switch line[0] {
	case '/':
		if len(line) >= 2 && line[1] == ' ' {
			return true
		}
		_, _, _, ok := matchSlashOpen(line)
		return ok
	case '=':
		_, _, ok := matchHeading(line)
		return ok
	case '-':
		if len(line) == 3 && line[1] == '-' && line[2] == '-' {
			return true
		}
		_, _, _, _, _, ok := matchListMarker(line)
		return ok
	case '+':
		_, _, _, _, _, ok := matchListMarker(line)
		return ok
	default:
		return false
	}
}

func unescapePair(s string, a, b byte) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && (s[i+1] == a || s[i+1] == b || s[i+1] == '\\') {
			out.WriteByte(s[i+1])
			i += 2
		} else {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

func isValidAnchor[S byteSeq](s S) bool { return isValidInIdent(s, 2, 32, chInKind) }

func trailingAnchorPos[S byteSeq](line S) int {
	for idx := len(line) - 1; idx > 0; idx-- {
		if line[idx] == '^' {
			if line[idx-1] == ' ' && isValidAnchor(line[idx+1:]) {
				return idx
			}
			return -1
		}
	}
	return -1
}

func stripTrailingAnchor(line string) (text, anchor string) {
	if len(line) < 3 {
		return line, ""
	}
	if line[0] == '^' && isValidAnchor(line[1:]) {
		return "", line[1:]
	}
	if idx := trailingAnchorPos(line); idx > 0 {
		return line[:idx-1], line[idx+1:]
	}
	return line, ""
}

// scanBalancedParens scans a balanced (...) group starting at s[start] (after '(').
func scanBalancedParens(s string, start int, forbidSpace bool) (val string, end int, hitSpace, ok bool) {
	depth, j := 1, start
	for j < len(s) && depth > 0 {
		switch c := s[j]; c {
		case ' ', '\t':
			if forbidSpace {
				return "", 0, true, false
			}
			j++
		case '\\':
			if j+1 < len(s) && (s[j+1] == '(' || s[j+1] == ')' || s[j+1] == '\\') {
				j += 2
			} else {
				j++
			}
		case '(':
			depth, j = depth+1, j+1
		case ')':
			depth, j = depth-1, j+1
		default:
			j++
		}
	}
	if depth != 0 {
		return "", 0, false, false
	}
	return unescapePair(s[start:j-1], '(', ')'), j, false, true
}

func matchInLink(s string, start int) (label, dest string, end int, foundClose, hitParenEOL, ok bool) {
	i := scanBracketSpan(s, start, true)
	if i < 0 {
		return "", "", 0, false, false, false
	}
	if i >= len(s) || s[i] != '(' {
		return "", "", 0, true, false, false
	}
	label, i = s[start+1:i-1], i+1
	if i < len(s) && s[i] == '<' {
		j := i + 1
		for j < len(s) && s[j] != '>' {
			if s[j] == '\\' && j+1 < len(s) && (s[j+1] == '>' || s[j+1] == '<' || s[j+1] == '\\') {
				j += 2
			} else {
				j++
			}
		}
		if j+1 >= len(s) || s[j+1] != ')' {
			return "", "", 0, true, j+1 >= len(s), false
		}
		return label, unescapePair(s[i+1:j], '<', '>'), j + 2, true, false, true
	}
	dest, end, hitSpace, ok := scanBalancedParens(s, i, true)
	return label, dest, end, true, !ok && !hitSpace, ok
}

func isKnownRichExt(kind string) bool {
	return kind == "ref" || kind == "ruby" || kind == "hl" || kind == "note" || kind == "fn"
}

func scanExtKindEnd(s string, start int) int {
	if start+2 >= len(s) || !isLowerAlpha(s[start+1]) {
		return -1
	}
	j := start + 2
	for j < len(s) && inCharTable[s[j]]&chInKind != 0 {
		j++
	}
	if j-(start+1) > 32 || j >= len(s) || s[j] != '[' {
		return -1
	}
	return j
}

func scanInlineExt(s string, start int, noParen bool) (kind, rawText, args string, end int, hitEOL, hitParenEOL, ok bool) {
	j := scanExtKindEnd(s, start)
	if j < 0 {
		return "", "", "", 0, false, false, false
	}
	kind = s[start+1 : j]
	k := scanBracketSpan(s, j, kind != "math")
	if k < 0 {
		return "", "", "", 0, true, false, false
	}
	rawText = s[j+1 : k-1]
	if kind == "math" {
		rawText = unescapePair(rawText, '[', ']')
	}
	if !noParen && k < len(s) && s[k] == '(' {
		if a, m, _, matched := scanBalancedParens(s, k+1, false); matched {
			args, k = a, m
		} else {
			hitParenEOL = true
		}
	}
	return kind, rawText, args, k, false, hitParenEOL, true
}

func parseAlignVal(s string) (profile.Align, bool) {
	switch trimSpaces(s) {
	case "start":
		return profile.AlignStart, true
	case "center":
		return profile.AlignCenter, true
	case "end":
		return profile.AlignEnd, true
	}
	return profile.AlignStart, false
}

func parseSizeVal(s string) (int, int, bool) {
	s = trimSpaces(s)
	x := strings.IndexByte(s, 'x')
	if x <= 0 || x >= len(s)-1 {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(s[:x])
	h, err2 := strconv.Atoi(s[x+1:])
	if err1 != nil || err2 != nil || w < 0 || h < 0 || w > 1<<16 || h > 1<<16 {
		return 0, 0, false
	}
	return w, h, true
}

func parseColumnSpecsInto(s string, out []tableColSpec) []tableColSpec {
	for rem := s; ; {
		part, after, hasMore := strings.Cut(rem, ",")
		var col tableColSpec
		hasField := false
		for p := trimSpaces(part); p != ""; {
			j := 0
			for j < len(p) && p[j] != ' ' && p[j] != '\t' {
				j++
			}
			tok := p[:j]
			if !hasField {
				hasField = true
				if a, ok := parseAlignVal(tok); ok {
					col.align = a
					p = trimSpaces(p[j:])
					continue
				}
			}
			if tok == "fit" {
				col.fit = true
			} else if w, err := strconv.Atoi(tok); err == nil && w >= 1 && w <= 65535 {
				col.width = w
			}
			p = trimSpaces(p[j:])
		}
		if hasField {
			out = append(out, col)
		}
		if !hasMore {
			break
		}
		rem = after
	}
	return out
}

func splitTableCellsInto(cells []string, s string) []string {
	start := 0
	for i := 0; i < len(s); {
		i += swarNextInTableTriggerStr(s[i:])
		if i >= len(s) {
			break
		}
		if next, handled := skipTableProtected(s, i); handled {
			i = next
			continue
		}
		switch s[i] {
		case '/':
			if _, _, _, end, _, _, ok := scanInlineExt(s, i, false); ok {
				i = end
			} else {
				i++
			}
		case '[':
			if _, _, end, _, _, ok := matchInLink(s, i); ok {
				i = end
			} else {
				i++
			}
		case '|':
			cells = append(cells, trimTableCell(s[start:i]))
			i++
			start = i
		default:
			i++
		}
	}
	if tail := trimTableCell(s[start:]); tail != "" {
		cells = append(cells, tail)
	}
	return cells
}

func trimTableCell(s string) string {
	if s == "" || s == " " {
		return ""
	}
	if s[0] == ' ' {
		s = s[1:]
	}
	if len(s) > 0 && s[len(s)-1] == ' ' {
		s = s[:len(s)-1]
	}
	return s
}
