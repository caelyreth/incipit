package syntax

import (
	"bytes"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// --- Phase 2: O(n) CommonMark/GFM Inline Parser -------------------------

type mdTokKind uint8

const (
	mdTokText mdTokKind = iota
	mdTokCode
	mdTokLink
	mdTokNode
	mdTokDelim
)

type mdInlineTok struct {
	kind                      mdTokKind
	text, linkURL, linkTitle  string
	linkRef                   string
	linkStyle                 profile.LinkRefStyle
	node                      *doc.Node
	linkKids                  []doc.Item
	delim                     byte
	origLen, count            uint16
	canOpen, canClose, active bool
}

func (p *mdParser) parseMDInlineSpanSlot(sp mdSpan, singleLine bool) doc.Slot {
	b := trimRightSpaces(p.src[sp.start:sp.end])
	if len(b) == 0 {
		return p.b.InlineSlot(nil)
	}
	var baseStr string
	if p.srcClean || isMDLiteralClean(b) {
		baseStr = p.srcStr[sp.start : sp.start+uint32(len(b))]
	}
	return p.parseMDInlineBytesSlot(b, baseStr, singleLine)
}

func (p *mdParser) parseMDInlineLinesSlot(lines []mdSpan, singleLine bool) doc.Slot {
	if len(lines) == 0 {
		return p.b.InlineSlot(nil)
	}
	if len(lines) == 1 {
		return p.parseMDInlineSpanSlot(lines[0], singleLine)
	}
	if !singleLine && p.srcClean {
		contiguous := true
		for i := 1; i < len(lines); i++ {
			if lines[i].start != lines[i-1].end+1 || p.src[lines[i-1].end] != '\n' {
				contiguous = false
				break
			}
		}
		if contiguous {
			start := lines[0].start
			b := trimRightSpaces(p.src[start:lines[len(lines)-1].end])
			if len(b) == 0 {
				return p.b.InlineSlot(nil)
			}
			return p.parseMDInlineBytesSlot(b, p.srcStr[start:start+uint32(len(b))], false)
		}
	}
	joined := p.joinedBuf[:0]
	for i, sp := range lines {
		b := p.src[sp.start:sp.end]
		if i > 0 {
			if singleLine {
				joined = append(joined, ' ')
			} else {
				joined = append(joined, '\n')
			}
		}
		if i == len(lines)-1 {
			b = trimRightSpaces(b)
		}
		joined = append(joined, b...)
	}
	p.joinedBuf = joined
	return p.parseMDInlineBytesSlot(joined, "", singleLine)
}

func mdPlainText(s []byte, baseStr string, singleLine bool) string {
	txt := baseStr
	if txt == "" {
		txt = sanitizeMDLiteral(s)
	}
	if singleLine && strings.IndexByte(txt, '\n') >= 0 {
		return strings.ReplaceAll(txt, "\n", " ")
	}
	return txt
}

func mdSingleLineText(s []byte, baseStr string, lo, hi int) string {
	raw := s[lo:hi]
	if baseStr != "" && bytes.IndexByte(raw, '\n') < 0 {
		return baseStr[lo:hi]
	}
	return strings.ReplaceAll(sanitizeMDLiteral(raw), "\n", " ")
}

func (p *mdParser) parseMDInlineBytesSlot(s []byte, baseStr string, singleLine bool) doc.Slot {
	n := len(s)
	if n == 0 {
		return p.b.InlineSlot(nil)
	}
	if swarNextMDInlineTrigger(s) == n {
		return p.b.TextSlot(mdPlainText(s, baseStr, singleLine), p.emptyMS)
	}
	return p.b.InlineSlot(p.parseMDInlineBytes(s, baseStr, true, singleLine, true))
}

func mdDelimText(delim byte, run int, baseStr string, i int, s []byte) string {
	const stars, unders, tildes = "***", "___", "~~"
	switch delim {
	case '*':
		if run <= 3 {
			return stars[:run]
		}
	case '_':
		if run <= 3 {
			return unders[:run]
		}
	case '~':
		if run <= 2 {
			return tildes[:run]
		}
	}
	if baseStr != "" {
		return baseStr[i : i+run]
	}
	return string(s[i : i+run])
}

func (p *mdParser) parseMDInlineBytes(s []byte, baseStr string, allowLinks, singleLine, reuseOut bool) []doc.Item {
	n := len(s)
	if n == 0 {
		return nil
	}
	if swarNextMDInlineTrigger(s) == n {
		txt := mdPlainText(s, baseStr, singleLine)
		if txt == "" {
			return nil
		}
		if reuseOut {
			p.itemBuf = append(p.itemBuf[:0], doc.TextItem(txt, p.emptyMS))
			return p.itemBuf
		}
		return []doc.Item{doc.TextItem(txt, p.emptyMS)}
	}

	var failBT backtickFailCache
	var noCloseBracket, noCloseParen, noCloseAngle, noCloseDollar, hasDelim bool
	var toks []mdInlineTok
	if allowLinks {
		toks = p.toksBuf[:0]
	} else {
		toks = p.subToksBuf[:0]
	}

	litBase := len(p.litBuf)
	litStart, litEnd := -1, -1
	spillLit := func() {
		if litStart >= 0 {
			p.litBuf = append(p.litBuf, s[litStart:litEnd]...)
			litStart, litEnd = -1, -1
		}
	}
	appendRawLit := func(from, to int) {
		if from >= to {
			return
		}
		if baseStr == "" {
			p.litBuf = appendSanitizedMDBytes(p.litBuf, s[from:to])
			return
		}
		if len(p.litBuf) == litBase {
			if litStart < 0 {
				litStart, litEnd = from, to
				return
			}
			if litEnd == from {
				litEnd = to
				return
			}
			spillLit()
		}
		p.litBuf = append(p.litBuf, s[from:to]...)
	}
	flushLit := func() {
		var txt string
		if litStart >= 0 {
			txt = baseStr[litStart:litEnd]
			litStart, litEnd = -1, -1
		} else if len(p.litBuf) > litBase {
			txt = string(p.litBuf[litBase:])
			p.litBuf = p.litBuf[:litBase]
		} else {
			return
		}
		if singleLine && strings.IndexByte(txt, '\n') >= 0 {
			txt = strings.ReplaceAll(txt, "\n", " ")
		}
		if txt != "" {
			toks = append(toks, mdInlineTok{kind: mdTokText, text: txt})
		}
	}

	nlByte := byte('\n')
	if singleLine {
		nlByte = ' '
	}
	for i := 0; i < n; {
		switch c := s[i]; c {
		case '\n':
			if litStart >= 0 {
				origEnd := litEnd
				for litEnd > litStart && s[litEnd-1] == ' ' {
					litEnd--
				}
				if !singleLine && litEnd == origEnd && litEnd == i && baseStr != "" {
					litEnd = i + 1
					i++
					continue
				}
				if litEnd == litStart {
					litStart, litEnd = -1, -1
				} else {
					spillLit()
				}
			} else {
				for len(p.litBuf) > litBase && p.litBuf[len(p.litBuf)-1] == ' ' {
					p.litBuf = p.litBuf[:len(p.litBuf)-1]
				}
			}
			p.litBuf = append(p.litBuf, nlByte)
			i++
		case '\\':
			if i+1 < n && s[i+1] == '\n' {
				spillLit()
				p.litBuf = append(p.litBuf, nlByte)
				i += 2
			} else if i+1 < n && mdCharTable[s[i+1]]&mdChPunct != 0 {
				if baseStr != "" && len(p.litBuf) == litBase {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokText, text: baseStr[i+1 : i+2]})
				} else {
					spillLit()
					p.litBuf = append(p.litBuf, s[i+1])
				}
				i += 2
			} else {
				appendRawLit(i, i+1)
				i++
			}
		case '`':
			run := countRun(s, i, '`')
			end := findClosingBackticksCached(&failBT, s, i+run, run)
			if end < 0 {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			flushLit()
			if rawCode := stripCodeSpanPad(mdSingleLineText(s, baseStr, i+run, end)); rawCode != "" {
				toks = append(toks, mdInlineTok{kind: mdTokCode, text: rawCode})
			}
			i = end + run
		case '$':
			run := countRun(s, i, '$')
			if noCloseDollar || run > 1 {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(s, i)
			if !ok {
				noCloseDollar = noCloseDollar || scannedEOL
				appendRawLit(i, i+1)
				i++
				continue
			}
			flushLit()
			fn := p.b.Node(p.allocID(), profile.Formula, p.attrs.formula[profile.DialectTeX], p.b.TextSlot(mdSingleLineText(s, baseStr, i+1, end), p.emptyMS))
			toks = append(toks, mdInlineTok{kind: mdTokNode, node: fn})
			i = end + 1
		case '*', '_', '~':
			run := countRun(s, i, c)
			if (c == '~' && run > 2) || (c == '_' && !p.hasDelim) {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			canOpen, canClose := computeMDFlanking(s, i, run, c)
			if !canOpen && !canClose {
				appendRawLit(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			rl := uint16(min(run, 65535))
			toks = append(toks, mdInlineTok{
				kind: mdTokDelim, text: mdDelimText(c, run, baseStr, i, s),
				delim: c, origLen: rl, count: rl, canOpen: canOpen, canClose: canClose, active: true,
			})
			i += run
		case '!':
			if i+1 < n && s[i+1] == '[' && !noCloseBracket {
				if _, _, _, _, _, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, baseStr, i+1, noCloseParen); ok {
					if p.hasHTML {
						flushLit()
						rawImg := mdSingleLineText(s, baseStr, i, end)
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("image", rawImg, rawImg)})
						i = end
						continue
					}
				} else {
					noCloseBracket, noCloseParen = noCloseBracket || hitBrk, noCloseParen || hitPar
				}
			}
			appendRawLit(i, i+1)
			i++
		case '[':
			if p.hasHTML && i+2 < n && s[i+1] == '^' && !noCloseBracket {
				if fnEnd := findFootnoteRefClose(s, i+2); fnEnd > 0 {
					flushLit()
					lbl := strings.ReplaceAll(sanitizeMDLiteral(s[i+2:fnEnd]), "\n", " ")
					toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("footnote", "[^"+lbl+"]", lbl)})
					i = fnEnd + 1
					continue
				}
			}
			if allowLinks && !noCloseBracket && p.hasGFM {
				if labelBytes, labelBase, urlStr, titleStr, refStyle, end, hitBrk, hitPar, ok := p.matchMDLinkOrImage(s, baseStr, i, noCloseParen); ok {
					refLabel := ""
					if refStyle != profile.LinkInline && refStyle != profile.LinkAutolink {
						refLabel = p.lastRefLabel
					}
					if len(labelBytes) > 0 && swarNextMDInlineTrigger(labelBytes) == len(labelBytes) {
						if txt := mdPlainText(labelBytes, labelBase, singleLine); txt != "" {
							flushLit()
							toks = append(toks, mdInlineTok{kind: mdTokLink, text: txt, linkURL: urlStr, linkTitle: titleStr, linkStyle: refStyle, linkRef: refLabel})
							i = end
							continue
						}
					} else if kids := p.parseMDInlineBytes(labelBytes, labelBase, false, singleLine, false); hasTextItem(kids) {
						flushLit()
						toks = append(toks, mdInlineTok{kind: mdTokLink, linkURL: urlStr, linkTitle: titleStr, linkStyle: refStyle, linkRef: refLabel, linkKids: kids})
						i = end
						continue
					}
				} else {
					noCloseBracket, noCloseParen = noCloseBracket || hitBrk, noCloseParen || hitPar
				}
			}
			appendRawLit(i, i+1)
			i++
		case '<':
			if !noCloseAngle {
				if urlStr, end, hitEOL, ok := matchMDAutolink(s, i); ok && allowLinks && p.hasGFM {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokLink, text: urlStr, linkURL: urlStr, linkStyle: profile.LinkAutolink})
					i = end
					continue
				} else if hitEOL {
					noCloseAngle = true
				}
				if !noCloseAngle && p.hasHTML {
					if end, hitEOL, ok := matchInlineHTMLTag(s, i); ok {
						flushLit()
						rawTag := mdSingleLineText(s, baseStr, i, end)
						toks = append(toks, mdInlineTok{kind: mdTokNode, node: p.opaqueInline("html", rawTag, rawTag)})
						i = end
						continue
					} else if hitEOL {
						noCloseAngle = true
					}
				}
			}
			appendRawLit(i, i+1)
			i++
		case '&':
			if decStr, decBytes, end, ok := decodeHTMLEntity(s, i); ok {
				if decStr != "" && baseStr != "" && len(p.litBuf) == litBase {
					flushLit()
					toks = append(toks, mdInlineTok{kind: mdTokText, text: decStr})
				} else {
					spillLit()
					if decStr != "" {
						p.litBuf = append(p.litBuf, decStr...)
					} else {
						p.litBuf = append(p.litBuf, decBytes...)
					}
				}
				i = end
				continue
			}
			appendRawLit(i, i+1)
			i++
		default:
			j := i + 1 + swarNextMDInlineTrigger(s[i+1:])
			appendRawLit(i, j)
			i = j
		}
	}
	flushLit()
	p.litBuf = p.litBuf[:litBase]
	out := p.resolveMDMarks(toks, hasDelim, reuseOut)
	clear(toks)
	if allowLinks {
		p.toksBuf = toks[:0]
	} else {
		p.subToksBuf = toks[:0]
	}
	return out
}

func (p *mdParser) matchMDLinkOrImage(s []byte, baseStr string, bracketIdx int, noParen bool) (label []byte, labelBase, url, title string, style profile.LinkRefStyle, end int, hitBracketEOL, hitParenEOL, ok bool) {
	n, i := len(s), scanBracketSpan(s, bracketIdx, true)
	if i < 0 {
		return nil, "", "", "", 0, 0, true, false, false
	}
	label = s[bracketIdx+1 : i-1]
	if baseStr != "" {
		labelBase = baseStr[bracketIdx+1 : i-1]
	}
	if !noParen && i < n && s[i] == '(' {
		if uStr, tStr, endPos, _, matched := parseMDLinkDestAndTitle(s, baseStr, i+1); matched {
			return label, labelBase, uStr, tStr, profile.LinkInline, endPos, false, false, true
		}
		if bytes.IndexByte(s[i+1:], ')') < 0 {
			hitParenEOL = true
		}
	}
	if p.hasRefLink && len(p.refs) > 0 {
		lookupRef := func(raw []byte, base string) (mdRefEntry, bool) {
			entry, found := p.refs[normalizeRefLabel(raw)]
			if found {
				if base != "" {
					p.lastRefLabel = base
				} else {
					p.lastRefLabel = sanitizeMDLiteral(raw)
				}
			}
			return entry, found
		}
		if i < n && s[i] == '[' {
			if i+1 < n && s[i+1] == ']' {
				if entry, found := lookupRef(label, labelBase); found {
					return label, labelBase, entry.url, entry.title, profile.LinkRefCollapsed, i + 2, false, hitParenEOL, true
				}
			} else {
				rEnd := i + 1
				for rEnd < n && s[rEnd] != ']' && s[rEnd] != '[' {
					if s[rEnd] == '\\' && rEnd+1 < n {
						rEnd += 2
						continue
					}
					rEnd++
				}
				if rEnd < n && s[rEnd] == ']' && rEnd > i+1 {
					refBase := ""
					if baseStr != "" {
						refBase = baseStr[i+1 : rEnd]
					}
					if entry, found := lookupRef(s[i+1:rEnd], refBase); found {
						return label, labelBase, entry.url, entry.title, profile.LinkRefFull, rEnd + 1, false, hitParenEOL, true
					}
				}
			}
		} else if entry, found := lookupRef(label, labelBase); found {
			return label, labelBase, entry.url, entry.title, profile.LinkRefShortcut, i, false, hitParenEOL, true
		}
	}
	return nil, "", "", "", 0, 0, false, hitParenEOL, false
}

func appendDocItem(out []doc.Item, it doc.Item) []doc.Item {
	if it.Node == nil && it.Text == "" {
		return out
	}
	return append(out, it)
}

func (p *mdParser) resolveMDMarks(toks []mdInlineTok, hasDelim, reuseOut bool) []doc.Item {
	nt := len(toks)
	if nt == 0 {
		return nil
	}
	spans := p.markSpans[:0]
	if hasDelim {
		delimIdx := p.delimIdx[:0]
		for i := range toks {
			if toks[i].kind == mdTokDelim {
				delimIdx = append(delimIdx, i)
			}
		}
		var openersBottom [3][3][2]int
		for a := range 3 {
			for b := range 3 {
				openersBottom[a][b] = [2]int{-1, -1}
			}
		}
		for ci := range delimIdx {
			cTokIdx := delimIdx[ci]
			closer := &toks[cTokIdx]
			if !closer.active || !closer.canClose || closer.count == 0 {
				continue
			}
			dType := 0
			if closer.delim == '_' {
				dType = 1
			} else if closer.delim == '~' {
				dType = 2
			}
			co, lenMod := 0, int(closer.origLen%3)
			if closer.canOpen {
				co = 1
			}
			for closer.count > 0 {
				bottom, found := openersBottom[dType][lenMod][co], -1
				for oi := ci - 1; oi > bottom; oi-- {
					opener := &toks[delimIdx[oi]]
					if !opener.active || !opener.canOpen || opener.count == 0 || opener.delim != closer.delim {
						continue
					}
					if dType == 2 {
						if opener.origLen != closer.origLen {
							continue
						}
					} else if (opener.canClose || closer.canOpen) && closer.origLen%3 != 0 && (opener.origLen+closer.origLen)%3 == 0 {
						continue
					}
					found = oi
					break
				}
				if found < 0 {
					openersBottom[dType][lenMod][co] = ci - 1
					if !closer.canOpen {
						closer.active = false
					}
					break
				}
				oTokIdx := delimIdx[found]
				opener := &toks[oTokIdx]
				use, mk := uint16(1), inMaskEm
				if dType == 2 {
					use, mk = opener.count, inMaskStrike
				} else if opener.count >= 2 && closer.count >= 2 {
					use, mk = 2, inMaskStrong
				}
				opener.count -= use
				closer.count -= use
				spans = append(spans, mdMarkSpan{oTokIdx + 1, cTokIdx, mk, closer.delim})
				for mid := found + 1; mid < ci; mid++ {
					toks[delimIdx[mid]].active = false
				}
				if opener.count == 0 {
					opener.active = false
				}
			}
		}
		p.delimIdx = delimIdx[:0]
	}
	p.markSpans = spans[:0]

	stride := nt + 1
	var delta []int
	var emDelim, strongDelim []byte
	if len(spans) > 0 {
		p.markDelta = ensureZeroSlice(p.markDelta, 3*stride)
		p.emDelim = ensureZeroSlice(p.emDelim, stride)
		p.strongDelim = ensureZeroSlice(p.strongDelim, stride)
		delta, emDelim, strongDelim = p.markDelta, p.emDelim, p.strongDelim
		for _, sp := range spans {
			var bit int
			switch sp.mask {
			case inMaskEm:
				bit, emDelim[sp.from] = 0, sp.delim
			case inMaskStrong:
				bit, strongDelim[sp.from] = 1, sp.delim
			case inMaskStrike:
				bit = 2
			}
			delta[bit*stride+sp.from]++
			delta[bit*stride+sp.to]--
		}
	}

	var c0, c1, c2 int
	var curEmD, curStrongD byte
	empty := p.emptyMS
	var out []doc.Item
	if reuseOut {
		out = p.itemBuf[:0]
	} else {
		out = make([]doc.Item, 0, nt)
	}
	for i := range toks {
		ms := empty
		if len(spans) > 0 {
			c0, c1, c2 = c0+delta[i], c1+delta[stride+i], c2+delta[2*stride+i]
			if emDelim[i] != 0 {
				curEmD = emDelim[i]
			}
			if strongDelim[i] != 0 {
				curStrongD = strongDelim[i]
			}
			ms = p.mdProseMarkSet(c0 > 0, curEmD, c1 > 0, curStrongD, c2 > 0)
		}
		tk := &toks[i]
		switch tk.kind {
		case mdTokDelim:
			if tk.count > 0 {
				out = appendDocItem(out, doc.TextItem(tk.text[:tk.count], ms))
			}
		case mdTokText:
			out = appendDocItem(out, doc.TextItem(tk.text, ms))
		case mdTokCode:
			out = appendDocItem(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case mdTokNode:
			out = appendDocItem(out, doc.NodeItem(tk.node))
		case mdTokLink:
			linkMS := func() *doc.MarkSet { return p.linkMarkSet(tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef) }
			if tk.linkKids == nil {
				if ms == empty {
					out = appendDocItem(out, doc.TextItem(tk.text, linkMS()))
				} else {
					out = appendDocItem(out, doc.TextItem(tk.text, ms.With(doc.Mark{Kind: profile.Link, Attrs: buildLinkAttrs(p.b, tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)})))
				}
				continue
			}
			if ms == empty && len(tk.linkKids) == 1 && tk.linkKids[0].Node == nil && (tk.linkKids[0].Marks == nil || tk.linkKids[0].Marks == empty) {
				out = appendDocItem(out, doc.TextItem(tk.linkKids[0].Text, linkMS()))
				continue
			}
			linkMark := doc.Mark{Kind: profile.Link, Attrs: buildLinkAttrs(p.b, tk.linkURL, tk.linkTitle, tk.linkStyle, tk.linkRef)}
			for _, kid := range tk.linkKids {
				if kid.Node != nil {
					out = appendDocItem(out, kid)
					continue
				}
				kms := mergeOuterMarks(kid.Marks, ms, empty)
				if kms == empty {
					out = appendDocItem(out, doc.TextItem(kid.Text, linkMS()))
				} else {
					out = appendDocItem(out, doc.TextItem(kid.Text, kms.With(linkMark)))
				}
			}
		}
	}
	if reuseOut {
		p.itemBuf = out
	}
	return out
}

func (p *mdParser) mdProseMarkSet(hasEm bool, emD byte, hasStrong bool, strongD byte, hasStrike bool) *doc.MarkSet {
	var key uint8
	if hasEm {
		key |= 1
		if p.hasDelim && emD == '_' {
			key |= 8
		}
	}
	if hasStrong {
		key |= 2
		if p.hasDelim && strongD == '_' {
			key |= 16
		}
	}
	if hasStrike {
		key |= 4
	}
	if key == 0 {
		return p.emptyMS
	}
	if cached := p.markLUT[key]; cached != nil {
		return cached
	}
	var ms [3]doc.Mark
	n := 0
	if hasEm {
		var a doc.Attrs
		if key&8 != 0 {
			a = p.attrs.delimUnder
		}
		ms[n], n = doc.Mark{Kind: profile.Emphasis, Attrs: a}, n+1
	}
	if hasStrong {
		var a doc.Attrs
		if key&16 != 0 {
			a = p.attrs.delimUnder
		}
		ms[n], n = doc.Mark{Kind: profile.Strong, Attrs: a}, n+1
	}
	if hasStrike {
		ms[n], n = doc.Mark{Kind: profile.Strike}, n+1
	}
	res := p.marks.Intern(ms[:n])
	p.markLUT[key] = res
	return res
}
