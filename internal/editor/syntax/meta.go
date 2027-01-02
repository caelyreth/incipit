package syntax

import (
	"bytes"
	"strings"
	"time"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// KV is an ordered key-value header entry (used in /meta and slash-block headers).
type KV struct {
	Key   string
	Value string
}

// MetaHeader is the structured byte-0 metadata block of a document (.in /meta
// or .md YAML/TOML frontmatter), returned by FileCodec.ScanMeta and MetaScanner.Scan.
type MetaHeader struct {
	ID, Title, Created, Updated string
	Tags                        []string
	Extra                       []KV
	RawLines                    []string
	EndByte                     int
}

func (m *MetaHeader) reset() {
	m.ID, m.Title, m.Created, m.Updated, m.EndByte = "", "", "", "", 0
	m.Tags, m.Extra, m.RawLines = m.Tags[:0], m.Extra[:0], m.RawLines[:0]
}

// MetaScanner reuses internal MetaHeader buffers across repeated O(|meta|)
// byte-0 metadata scans for both FormatIn (/meta) and FormatMarkdown
// (YAML/TOML frontmatter).
type MetaScanner struct{ hdr MetaHeader }

func (s *MetaScanner) reset() { s.hdr.reset() }

// Scan parses a byte-0 metadata header in format in O(|meta|) time.
// The returned *MetaHeader is owned by s and overwritten on the next Scan call.
func (s *MetaScanner) Scan(format FormatID, src []byte) (*MetaHeader, bool) {
	switch format {
	case FormatIn:
		return s.scanIn(src)
	case FormatMarkdown:
		if scanMDFrontmatterMeta(src, &s.hdr) {
			return &s.hdr, true
		}
		return nil, false
	default:
		s.reset()
		return nil, false
	}
}

// HasMetaHeaderPrefix reports whether head begins with a byte-0 metadata
// header opener for format (stripping a leading UTF-8 BOM if present).
func HasMetaHeaderPrefix(format FormatID, head []byte) bool {
	if hasUTF8BOM(head) {
		head = head[3:]
	}
	switch format {
	case FormatIn:
		i := countRun(head, 0, '/')
		if i == 0 || !hasPrefixStr(head[i:], "meta") {
			return false
		}
		rest := head[i+len("meta"):]
		return len(rest) == 0 || rest[0] == '\n' || rest[0] == '\r' || rest[0] == ' ' || rest[0] == '\t'
	case FormatMarkdown:
		return hasPrefixStr(head, "---\n") || hasPrefixStr(head, "---\r\n") ||
			hasPrefixStr(head, "+++\n") || hasPrefixStr(head, "+++\r\n")
	default:
		return false
	}
}

// IsMetaOnlyStub reports whether raw contains nothing but whitespace after the
// byte-0 metadata header ending at endByte.
func IsMetaOnlyStub(format FormatID, raw []byte, endByte int) bool {
	src := raw
	if format == FormatIn {
		if hasUTF8BOM(src) {
			src = src[3:]
		}
		if bytes.IndexByte(src, '\r') >= 0 {
			src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
		}
	}
	endByte = max(endByte, 0)
	return len(bytes.TrimSpace(src[min(endByte, len(src)):])) == 0
}

// FormatMetaStub formats a metadata-only stub document for format containing
// title and optional created/updated timestamps. Returns nil when title is empty
// or format is unknown.
func FormatMetaStub(format FormatID, title string, created, updated time.Time) []byte {
	if title == "" {
		return nil
	}
	var open, closeStr, prefix, sep string
	switch format {
	case FormatIn:
		open, closeStr, prefix, sep = "/meta\n", "/\n", "/", " = "
	case FormatMarkdown:
		open, closeStr, prefix, sep = "---\n", "---\n", "", ": "
	default:
		return nil
	}
	cleanTitle := strings.ReplaceAll(strings.ReplaceAll(title, "\r", " "), "\n", " ")
	if format == FormatMarkdown {
		cleanTitle = quoteYAMLStubScalar(cleanTitle)
	}
	var b bytes.Buffer
	b.WriteString(open)
	writeField := func(k, v string) {
		b.WriteString(prefix)
		b.WriteString(k)
		b.WriteString(sep)
		b.WriteString(v)
		b.WriteByte('\n')
	}
	writeField("title", cleanTitle)
	if !created.IsZero() {
		writeField("created", created.UTC().Format(time.RFC3339Nano))
	}
	if !updated.IsZero() {
		writeField("updated", updated.UTC().Format(time.RFC3339Nano))
	}
	b.WriteString(closeStr)
	return b.Bytes()
}

func quoteYAMLStubScalar(s string) string {
	n := len(s)
	if n == 0 {
		return s
	}
	need := s[0] == ' ' || s[0] == '\t' || s[n-1] == ' ' || s[n-1] == '\t' ||
		(n >= 2 && ((s[0] == '"' && s[n-1] == '"') || (s[0] == '\'' && s[n-1] == '\'')))
	if !need {
		return s
	}
	if strings.IndexByte(s, '"') < 0 {
		return `"` + s + `"`
	}
	if strings.IndexByte(s, '\'') < 0 {
		return `'` + s + `'`
	}
	return s
}

func appendMetaTags(dst []string, raw string, stripQuotes bool) []string {
	for rem := raw; ; {
		part, after, hasMore := strings.Cut(rem, ",")
		part = trimSpaces(part)
		if stripQuotes {
			part = trimSpaces(stripWrappingQuotes(part))
		}
		if part != "" {
			dst = append(dst, part)
		}
		if !hasMore {
			break
		}
		rem = after
	}
	return dst
}

func appendMetaTagBytes(dst []string, raw []byte) []string {
	for start, i := 0, 0; i <= len(raw); i++ {
		if i == len(raw) || raw[i] == ',' {
			if part := trimSpaces(stripWrappingQuotes(trimSpaces(raw[start:i]))); len(part) > 0 {
				dst = append(dst, sanitizeMDLiteral(part))
			}
			start = i + 1
		}
	}
	return dst
}

func (s *MetaScanner) scanIn(src []byte) (*MetaHeader, bool) {
	s.reset()
	if hasUTF8BOM(src) {
		src = src[3:]
	}
	if len(src) == 0 {
		return nil, false
	}
	if c0 := src[0]; c0 != '/' && c0 != 0x7F && (c0 >= 0x20 || c0 == '\n' || c0 == '\t') {
		return nil, false
	}

	// Zero-copy fast path for clean LF /meta headers.
	if src[0] == '/' {
		nl := findNewline(src)
		if line0 := src[:nl]; isLineCleanValidUTF8(line0) {
			n, kind, args, ok := matchSlashOpen(line0)
			if !ok || len(args) != 0 || string(kind) != "meta" {
				return nil, false
			}
			effLen := len(src)
			if src[effLen-1] == '\n' {
				effLen--
			}
			pos := nl + 1
			if nl == len(src) || pos > effLen {
				s.hdr.EndByte = effLen
				return &s.hdr, true
			}
			dirty := false
			for pos <= effLen {
				lEnd := pos + findNewline(src[pos:effLen])
				line := src[pos:lEnd]
				if !isLineCleanValidUTF8(line) {
					dirty = true
					break
				}
				if len(line) > 0 && line[0] == '/' && bareSlashLen(line) == n {
					s.hdr.EndByte = lEnd
					return &s.hdr, true
				}
				applyInMetaLine(&s.hdr, string(line))
				pos = lEnd + 1
			}
			if !dirty {
				s.hdr.EndByte = effLen
				return &s.hdr, true
			}
			s.reset()
		}
	}

	clean, _, _, _ := sanitizeInBytes(src)
	cleanStr := string(clean)
	lines := splitInLinesInto(nil, cleanStr)
	if len(lines) == 0 {
		return nil, false
	}
	n, kind, args, matched := matchSlashOpen(cleanStr[lines[0].start:lines[0].end])
	if !matched || kind != "meta" || args != "" {
		return nil, false
	}
	i := scanMetaLines(cleanStr, lines, 1, n, func(txt string) { applyInMetaLine(&s.hdr, txt) })
	s.hdr.EndByte = lines[min(i, len(lines)-1)].end
	return &s.hdr, true
}

func scanMetaLines(src string, lines []inLineRec, from, n int, visit func(string)) int {
	i := from
	for i < len(lines) {
		txt := src[lines[i].start:lines[i].end]
		if bareSlashLen(txt) == n {
			break
		}
		if !isBlankSeq(txt) {
			visit(txt)
		}
		i++
	}
	return i
}

func applyInMetaLine(m *MetaHeader, txt string) {
	if isBlankSeq(txt) {
		return
	}
	k, v, ok := matchHeaderKV(txt)
	if !ok {
		m.RawLines = append(m.RawLines, txt)
		return
	}
	switch k {
	case "id":
		m.ID = v
	case "title":
		m.Title = v
	case "created":
		m.Created = v
	case "updated":
		m.Updated = v
	case "tags":
		m.Tags = appendMetaTags(m.Tags, v, false)
	default:
		m.Extra = append(m.Extra, KV{Key: k, Value: v})
	}
}

// scanMDFrontmatterMeta parses byte-0 YAML (--- ... ---/...) or TOML (+++ ... +++)
// frontmatter into hdr in O(|frontmatter|) time without scanning the document body.
func scanMDFrontmatterMeta(src []byte, hdr *MetaHeader) bool {
	if hdr == nil {
		return false
	}
	hdr.reset()
	pos := 0
	if hasUTF8BOM(src) {
		pos = 3
	}
	n := len(src)
	if n-pos < 7 {
		return false
	}
	l0, _, le0, next := nextLineBytes(src, pos)
	delim, sepChar, ok := frontmatterDelim(l0)
	if le0 >= n || !ok || next >= n {
		return false
	}
	pos = next

	inTagsList, lineNum := false, 0
	var keyBuf [64]byte
	for pos < n {
		line, ce, _, nextPos := nextLineBytes(src, pos)
		pos = nextPos
		if lineNum == 0 && isBlankSeq(line) {
			hdr.reset()
			return false
		}
		lineNum++
		if isFrontmatterClose(line, delim) {
			hdr.EndByte = ce
			return true
		}
		if isBlankSeq(line) {
			continue
		}
		if inTagsList && delim == '-' {
			if tr := trimSpaces(line); len(tr) >= 1 && tr[0] == '-' && (len(tr) == 1 || tr[1] == ' ' || tr[1] == '\t') {
				if part := trimSpaces(stripWrappingQuotes(trimSpaces(tr[1:]))); len(part) > 0 {
					hdr.Tags = append(hdr.Tags, sanitizeMDLiteral(part))
				}
				continue
			}
			inTagsList = false
		}
		if line[0] != ' ' && line[0] != '\t' && line[0] != '-' {
			if sep := bytes.IndexByte(line, sepChar); sep > 0 {
				if rawKey := trimSpaces(line[:sep]); len(rawKey) > 0 {
					rawVal := trimSpaces(line[sep+1:])
					valBytes := stripWrappingQuotes(rawVal)
					var keyStr string
					if len(rawKey) <= len(keyBuf) {
						for i, c := range rawKey {
							keyBuf[i] = asciiLower(c)
						}
						switch string(keyBuf[:len(rawKey)]) {
						case "id":
							hdr.ID = sanitizeMDLiteral(valBytes)
							continue
						case "title":
							hdr.Title = sanitizeMDLiteral(valBytes)
							continue
						case "created":
							hdr.Created = sanitizeMDLiteral(valBytes)
							continue
						case "updated":
							hdr.Updated = sanitizeMDLiteral(valBytes)
							continue
						case "tags":
							if len(rawVal) == 0 {
								inTagsList = delim == '-'
								continue
							}
							inner := valBytes
							if len(rawVal) >= 2 && rawVal[0] == '[' && rawVal[len(rawVal)-1] == ']' {
								inner = rawVal[1 : len(rawVal)-1]
							}
							hdr.Tags = appendMetaTagBytes(hdr.Tags, inner)
							continue
						default:
							keyStr = string(keyBuf[:len(rawKey)])
						}
					} else {
						keyStr = strings.ToLower(sanitizeMDLiteral(rawKey))
					}
					hdr.Extra = append(hdr.Extra, KV{Key: keyStr, Value: sanitizeMDLiteral(valBytes)})
					continue
				}
			}
		}
		hdr.RawLines = append(hdr.RawLines, sanitizeMDLiteral(line))
	}
	hdr.reset()
	return false
}

func parseFlatFrontmatterEntries(raw string) ([]doc.Attrs, bool) {
	first, rem, hasNL := strings.Cut(raw, "\n")
	if !hasNL {
		return nil, false
	}
	delim, sepChar, ok := frontmatterDelim(strings.TrimSuffix(first, "\r"))
	if !ok {
		return nil, false
	}
	var recs []doc.Attrs
	for rem != "" {
		ln, after, more := strings.Cut(rem, "\n")
		ln = strings.TrimSuffix(ln, "\r")
		if !more {
			if !isFrontmatterClose(ln, delim) {
				return nil, false
			}
			break
		}
		rem = after
		if isBlankSeq(ln) {
			continue
		}
		if ln[0] == ' ' || ln[0] == '\t' || ln[0] == '-' {
			return nil, false
		}
		sep := strings.IndexByte(ln, sepChar)
		if sep <= 0 {
			return nil, false
		}
		key := strings.ToLower(trimSpaces(ln[:sep]))
		if !isValidInIdent(key, 1, 64, chInKey) {
			return nil, false
		}
		val := stripWrappingQuotes(trimSpaces(ln[sep+1:]))
		if key == "tags" && len(val) >= 2 && val[0] == '[' && val[len(val)-1] == ']' {
			val = strings.Join(appendMetaTags(nil, val[1:len(val)-1], true), ", ")
		}
		recs = append(recs, doc.MakeAttrs(
			doc.Field{Num: profile.FieldMetaKey, Value: doc.Text(key)},
			doc.Field{Num: profile.FieldMetaValue, Value: doc.Text(val)},
		))
	}
	return recs, len(recs) > 0
}

func stripWrappingQuotes[S byteSeq](s S) S {
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func frontmatterDelim[S byteSeq](line S) (delim, sep byte, ok bool) {
	if len(line) == 3 {
		if line[0] == '-' && line[1] == '-' && line[2] == '-' {
			return '-', ':', true
		}
		if line[0] == '+' && line[1] == '+' && line[2] == '+' {
			return '+', '=', true
		}
	}
	return 0, 0, false
}

func isFrontmatterClose[S byteSeq](line S, delim byte) bool {
	li := trimRightSpaces(line)
	if len(li) != 3 {
		return false
	}
	if delim == '-' {
		return (li[0] == '-' && li[1] == '-' && li[2] == '-') || (li[0] == '.' && li[1] == '.' && li[2] == '.')
	}
	return delim == '+' && li[0] == '+' && li[1] == '+' && li[2] == '+'
}
