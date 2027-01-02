package syntax

import (
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// --- Phase 2: Single-Pass O(n) .in Inline Parser (§5) -------------------

const (
	inMaskEm     uint8 = 1 << 0
	inMaskStrong uint8 = 1 << 1
	inMaskStrike uint8 = 1 << 2
)

type inTokKind uint8

const (
	inTokText inTokKind = iota
	inTokCode
	inTokLink
	inTokNode
	inTokDelim
)

type inDelimKind uint8

const (
	inDelimStar1 inDelimKind = iota + 1
	inDelimStar2
	inDelimStar3
	inDelimPlus2
)

type inTok struct {
	kind               inTokKind
	text, linkDest     string
	node               *doc.Node
	kidsStart, kidsEnd int
	delim              inDelimKind
	canOpen, canClose  bool
}

func (p *inParser) parseInlineSlot(line string) doc.Slot {
	if line == "" {
		return p.b.TextSlot("", nil)
	}
	first := swarNextInInlineTriggerStr(line)
	if first == len(line) {
		return p.b.TextSlot(line, p.emptyMS)
	}
	p.outItems = p.appendInlineAt(p.outItems[:0], line, first, true)
	return p.b.InlineSlot(p.outItems)
}

func (p *inParser) parseInlineLinesSlot(lines []string) doc.Slot {
	if len(lines) == 0 {
		return p.b.TextSlot("", nil)
	}
	if len(lines) == 1 {
		return p.parseInlineSlot(lines[0])
	}
	out := p.outItems[:0]
	for i, ln := range lines {
		if i > 0 {
			out = append(out, doc.TextItem("\n", p.emptyMS))
		}
		if ln != "" {
			out = p.appendInline(out, ln, true)
		}
	}
	p.outItems = out
	return p.b.InlineSlot(out)
}

func (p *inParser) appendInline(dst []doc.Item, line string, allowLinks bool) []doc.Item {
	if line == "" {
		return dst
	}
	first := swarNextInInlineTriggerStr(line)
	if first == len(line) {
		return append(dst, doc.TextItem(line, p.emptyMS))
	}
	return p.appendInlineAt(dst, line, first, allowLinks)
}

func (p *inParser) appendInlineAt(dst []doc.Item, line string, first int, allowLinks bool) []doc.Item {
	var failBT backtickFailCache
	var noDollar, noBracket, noCloseParen, noExt, noExtParen, hasDelim bool
	tokBase := len(p.tokBuf)
	kidsBase := len(p.linkKidsBuf)

	var lit strings.Builder
	runStart, runEnd := -1, 0
	if first > 0 {
		runStart, runEnd = 0, first
	}
	spillLit := func() {
		if lit.Len() == 0 && runStart >= 0 {
			lit.WriteString(line[runStart:runEnd])
			runStart = -1
		}
	}
	appendLitSlice := func(lo, hi int) {
		if lo >= hi {
			return
		}
		if lit.Len() == 0 {
			if runStart < 0 {
				runStart, runEnd = lo, hi
				return
			}
			if runEnd == lo {
				runEnd = hi
				return
			}
			spillLit()
		}
		lit.WriteString(line[lo:hi])
	}
	flushLit := func() {
		if lit.Len() > 0 {
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokText, text: lit.String()})
			lit.Reset()
		} else if runStart >= 0 {
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokText, text: line[runStart:runEnd]})
		}
		runStart = -1
	}

	for i, n := first, len(line); i < n; {
		if i > first {
			if off := swarNextInInlineTriggerStr(line[i:]); off > 0 {
				appendLitSlice(i, i+off)
				i += off
				if i >= n {
					break
				}
			}
		}
		switch c := line[i]; c {
		case '\\':
			if i+1 < n && inCharTable[line[i+1]]&chInEscape != 0 {
				spillLit()
				lit.WriteByte(line[i+1])
				i += 2
			} else {
				appendLitSlice(i, i+1)
				i++
			}
		case '`':
			run := countRun(line, i, '`')
			end := failBT.findClosing(line, i+run, run)
			if end < 0 {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			if code := stripCodeSpanPad(line[i+run : end]); code != "" {
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokCode, text: code})
			}
			i = end + run
		case '$':
			run := countRun(line, i, '$')
			if noDollar || run > 1 {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			end, scannedEOL, ok := findClosingDollar(line, i)
			if !ok {
				noDollar = noDollar || scannedEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			flushLit()
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokNode, node: p.newFormulaNode(profile.DialectTeX, line[i+1:end])})
			i = end + 1
		case '*':
			run := countRun(line, i, '*')
			canOpen, canClose := i+run < n && !startsWithSpaceSeq(line[i+run:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run > 3 || (!canOpen && !canClose) {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokDelim, delim: inDelimKind(run), text: line[i : i+run], canOpen: canOpen, canClose: canClose})
			i += run
		case '+':
			run := countRun(line, i, '+')
			blocked := i > 0 && i+2 < n && inCharTable[line[i-1]]&chInAlnum != 0 && inCharTable[line[i+2]]&chInAlnum != 0
			canOpen, canClose := i+2 < n && !startsWithSpaceSeq(line[i+2:]), i > 0 && !endsWithSpaceSeq(line[:i])
			if run != 2 || blocked || (!canOpen && !canClose) {
				appendLitSlice(i, i+run)
				i += run
				continue
			}
			flushLit()
			hasDelim = true
			p.tokBuf = append(p.tokBuf, inTok{kind: inTokDelim, delim: inDelimPlus2, text: "++", canOpen: canOpen, canClose: canClose})
			i += 2
		case '[':
			if !allowLinks || noBracket || noCloseParen || !p.hasGFM {
				appendLitSlice(i, i+1)
				i++
				continue
			}
			label, dest, end, foundClose, hitParenEOL, ok := matchInLink(line, i)
			if !ok {
				noBracket = noBracket || !foundClose
				noCloseParen = noCloseParen || hitParenEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			kStart := len(p.linkKidsBuf)
			p.linkKidsBuf = p.appendInline(p.linkKidsBuf, label, false)
			if !hasTextItem(p.linkKidsBuf[kStart:]) {
				p.linkKidsBuf = p.linkKidsBuf[:kStart]
				appendLitSlice(i, end)
			} else {
				flushLit()
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokLink, linkDest: dest, kidsStart: kStart, kidsEnd: len(p.linkKidsBuf)})
			}
			i = end
		case '/':
			if noExt {
				appendLitSlice(i, i+1)
				i++
				continue
			}
			extKind, rawText, args, end, hitEOL, hitParenEOL, ok := scanInlineExt(line, i, noExtParen)
			noExtParen = noExtParen || hitParenEOL
			if !ok {
				noExt = noExt || hitEOL
				appendLitSlice(i, i+1)
				i++
				continue
			}
			if node, built := p.buildInlineExtNode(extKind, rawText, args); built {
				flushLit()
				p.tokBuf = append(p.tokBuf, inTok{kind: inTokNode, node: node})
			} else {
				appendLitSlice(i, end)
			}
			i = end
		default:
			appendLitSlice(i, i+1)
			i++
		}
	}
	flushLit()
	dst = p.resolveInMarks(dst, p.tokBuf[tokBase:], hasDelim)
	p.tokBuf = p.tokBuf[:tokBase]
	if allowLinks {
		p.linkKidsBuf = p.linkKidsBuf[:kidsBase]
	}
	return dst
}

func (p *inParser) newFormulaNode(dialect profile.MathDialect, src string) *doc.Node {
	if dialect == profile.DialectTypst && !p.hasTyp {
		dialect = profile.DialectTeX
	}
	return p.b.Node(p.allocID(), profile.Formula, p.attrs.formulaAttr(p.b, p.schema, dialect), p.b.TextSlot(src, p.emptyMS))
}

func (p *inParser) buildInlineExtNode(kind, rawText, args string) (*doc.Node, bool) {
	if kind == "math" {
		dialect := profile.DialectTeX
		if p.hasTyp && strings.EqualFold(trimSpaces(args), "typst") {
			dialect = profile.DialectTypst
		}
		return p.newFormulaNode(dialect, rawText), true
	}
	if rule := p.codec.inlines[kind]; rule != nil && rule.Parse != nil {
		var rich []doc.Item
		text := rawText
		if rule.Rich {
			extBase := len(p.extItemBuf)
			p.extItemBuf = p.appendInline(p.extItemBuf, rawText, false)
			rich = coalesceDocItems(p.extItemBuf[extBase:])
			p.extItemBuf = p.extItemBuf[:extBase]
		} else {
			text = unescapePair(rawText, '[', ']')
		}
		if node, ok := rule.Parse(text, args, rich, p.schema, p.marks, p.allocID); ok && node != nil {
			return node, true
		}
	}
	if !p.hasExt {
		return nil, false
	}
	var slot doc.Slot
	if isKnownRichExt(kind) {
		extBase := len(p.extItemBuf)
		p.extItemBuf = p.appendInline(p.extItemBuf, rawText, false)
		slot = p.b.InlineSlot(p.extItemBuf[extBase:])
		p.extItemBuf = p.extItemBuf[:extBase]
	} else {
		slot = p.b.TextSlot(unescapePair(rawText, '[', ']'), p.emptyMS)
	}
	attrs := p.b.Attrs(p.schema, profile.ExtInline,
		doc.Field{Num: profile.FieldFlavor, Value: doc.Text(kind)},
		doc.Field{Num: profile.FieldArgs, Value: doc.Text(args)},
	)
	return p.b.Node(p.allocID(), profile.ExtInline, attrs, slot), true
}

func (p *inParser) resolveInMarks(out []doc.Item, toks []inTok, hasDelim bool) []doc.Item {
	n := len(toks)
	if n == 0 {
		return out
	}
	if !hasDelim && n == 1 && toks[0].kind == inTokText {
		return append(out, doc.TextItem(toks[0].text, p.emptyMS))
	}

	var spans []inMarkSpan
	var used []bool
	var leftover []string
	if hasDelim {
		p.markUsed = ensureZeroSlice(p.markUsed, n)
		p.markLeftover = ensureZeroSlice(p.markLeftover, n)
		used, leftover, spans = p.markUsed, p.markLeftover, p.markSpans[:0]
		open := [3]int{-1, -1, -1} // 0=em, 1=strong, 2=strike

		closeSlot := func(bit, closeIdx int) bool {
			if open[bit] < 0 || open[bit]+1 >= closeIdx {
				return false
			}
			spans = append(spans, inMarkSpan{open[bit] + 1, closeIdx, bit})
			used[open[bit]], used[closeIdx], open[bit] = true, true, -1
			return true
		}

		for i, tk := range toks {
			if tk.kind != inTokDelim {
				continue
			}
			switch tk.delim {
			case inDelimStar1, inDelimStar2, inDelimPlus2:
				bit := 0
				if tk.delim == inDelimStar2 {
					bit = 1
				} else if tk.delim == inDelimPlus2 {
					bit = 2
				}
				if tk.canClose && closeSlot(bit, i) {
					continue
				}
				if tk.canOpen && open[bit] < 0 {
					open[bit] = i
				}
			case inDelimStar3:
				if tk.canClose {
					canEm, canStrong := open[0] >= 0 && open[0]+1 < i, open[1] >= 0 && open[1]+1 < i
					switch {
					case canEm && canStrong:
						closeSlot(0, i)
						closeSlot(1, i)
						continue
					case canStrong:
						closeSlot(1, i)
						if tk.canOpen && open[0] < 0 {
							open[0] = i
						} else {
							leftover[i] = "*"
						}
						continue
					case canEm:
						closeSlot(0, i)
						if tk.canOpen && open[1] < 0 {
							open[1] = i
						} else {
							leftover[i] = "**"
						}
						continue
					}
				}
				if tk.canOpen {
					if open[1] < 0 && open[0] < 0 {
						open[1], open[0] = i, i
					} else if open[1] < 0 {
						open[1], leftover[i] = i, "*"
					} else if open[0] < 0 {
						open[0], leftover[i] = i, "**"
					}
				}
			}
		}
		if open[0] >= 0 && used[open[0]] {
			leftover[open[0]] = "*"
		}
		if open[1] >= 0 && used[open[1]] {
			leftover[open[1]] = "**"
		}
		p.markSpans = spans
	}

	stride := n + 1
	var delta []int
	if len(spans) > 0 {
		p.markDelta = ensureZeroSlice(p.markDelta, 3*stride)
		delta = p.markDelta
		for _, sp := range spans {
			base := sp.bit * stride
			delta[base+sp.from]++
			delta[base+sp.to]--
		}
	}
	var counts [3]int
	for i, tk := range toks {
		var active uint8
		if len(spans) > 0 {
			for k := range 3 {
				counts[k] += delta[k*stride+i]
				if counts[k] > 0 {
					active |= 1 << k
				}
			}
		}
		switch tk.kind {
		case inTokDelim:
			if !used[i] {
				out = append(out, doc.TextItem(tk.text, p.proseMarkSet(active)))
			} else if leftover[i] != "" {
				out = append(out, doc.TextItem(leftover[i], p.proseMarkSet(active)))
			}
		case inTokText:
			out = append(out, doc.TextItem(tk.text, p.proseMarkSet(active)))
		case inTokCode:
			out = append(out, doc.TextItem(tk.text, p.codeMarkSet()))
		case inTokNode:
			out = append(out, doc.NodeItem(tk.node))
		case inTokLink:
			outer := p.proseMarkSet(active)
			for _, kid := range p.linkKidsBuf[tk.kidsStart:tk.kidsEnd] {
				if kid.Node != nil {
					out = append(out, kid)
					continue
				}
				ms := mergeOuterMarks(kid.Marks, outer, p.emptyMS)
				out = append(out, doc.TextItem(kid.Text, p.linkMarkSet(ms, tk.linkDest)))
			}
		}
	}
	return out
}
