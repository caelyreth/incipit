package syntax

import (
	"bytes"
	"strings"

	"github.com/caelyreth/incipit/internal/editor/doc"
	"github.com/caelyreth/incipit/internal/editor/profile"
)

// --- Phase 1: CommonMark/GFM Block Parser -------------------------------

func matchMDFrontmatter(src []byte, lines []mdLine) (closeIdx int, delim byte, ok bool) {
	delim, _, ok = frontmatterDelim(src[lines[0].innerStart:lines[0].innerEnd])
	if !ok || isBlankSeq(src[lines[1].innerStart:lines[1].innerEnd]) {
		return 0, 0, false
	}
	for i := 1; i < len(lines); i++ {
		if isFrontmatterClose(src[lines[i].innerStart:lines[i].innerEnd], delim) {
			return i, delim, true
		}
	}
	return 0, 0, false
}

func (p *mdParser) parseBlockSlice(lines []mdLine, origPrefix string, depth int, prevEnd uint32, isListItem bool) ([]mdSpan, []*mdDraftNode, uint32) {
	base := len(p.draftPtrBuf)
	var headLns []mdSpan
	firstBlock := isListItem
	for i, n := 0, len(lines); i < n; {
		ln := lines[i]
		text := p.src[ln.innerStart:ln.innerEnd]
		if isBlankSeq(text) {
			i++
			continue
		}
		omitPara := firstBlock
		firstBlock = false
		var d *mdDraftNode
		var paraSpans []mdSpan
		var next int
		var end uint32
		if depth >= maxMDNestingDepth {
			d, paraSpans, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd, omitPara)
		} else {
			indent, stripped := countMDIndentCols(text)
			bStart, rest := ln.origStart, text[stripped:]
			switch c0 := rest[0]; {
			case p.hasIndCode && indent >= 4:
				d, next, end = p.parseIndentedCode(lines, i, origPrefix, prevEnd)
			case c0 == '`' || (c0 == '~' && p.hasTilde):
				if delim, fLen, infoOff, infoLen, ok := matchMDFencedCodeOpen(rest); ok {
					var info string
					if infoLen > 0 {
						s0 := ln.innerStart + uint32(stripped+infoOff)
						info = p.sliceStr(s0, s0+uint32(infoLen))
					}
					d, next, end = p.parseFencedBlock(lines, i, origPrefix, prevEnd, indent, delim, fLen, info, false)
				}
			case c0 == '$' && len(rest) >= 2 && rest[1] == '$':
				if fLen, dialect, ok := matchMDMathBlockOpen(rest); ok {
					d, next, end = p.parseFencedBlock(lines, i, origPrefix, prevEnd, 0, '$', fLen, dialect, true)
				}
			case c0 == '#':
				if level, cOff, cLen, hasClosing, ok := matchATXHeading(rest); ok {
					var flags uint8
					if hasClosing {
						flags |= mdFlagClosingHashes
					}
					var lns []mdSpan
					if cLen > 0 {
						s0 := ln.innerStart + uint32(stripped+cOff)
						lns = p.singleSpan(mdSpan{s0, s0 + uint32(cLen)})
					}
					id := p.allocID()
					d = p.newDraft(mdDraftNode{
						id: id, kind: profile.Heading, singleLine: true, inlineLns: lns,
						attrs: p.attrs.heading[level],
					})
					p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingATX, Delim: '#', Flags: flags})
					next, end = i+1, ln.origEnd
				}
			case c0 == '-' || c0 == '*' || c0 == '_':
				if delim, ok := matchThematicBreak(rest); ok {
					id := p.allocID()
					d = p.newDraft(mdDraftNode{id: id, kind: profile.Divider, attrs: p.attrs.divider})
					p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: delim})
					next, end = i+1, ln.origEnd
				} else if c0 != '_' {
					if style, startNum, delim, _, ok := matchMDListMarker(rest); ok {
						d, next, end = p.parseMDList(lines, i, origPrefix, depth, prevEnd, style, startNum, delim)
					}
				}
			case c0 == '>':
				d, next, end = p.parseBlockQuote(lines, i, origPrefix, depth, prevEnd)
			case c0 == '+' || (c0 >= '0' && c0 <= '9'):
				if style, startNum, delim, _, ok := matchMDListMarker(rest); ok {
					d, next, end = p.parseMDList(lines, i, origPrefix, depth, prevEnd, style, startNum, delim)
				}
			case p.hasHTML && c0 == '<':
				if htmlType := matchHTMLBlockStart(rest, true); htmlType > 0 {
					d, next, end = p.parseHTMLBlock(lines, i, origPrefix, prevEnd, htmlType)
				}
			case p.hasRefLink && c0 == '[':
				if len(rest) >= 4 && rest[1] == '^' {
					if fd, fn, fe, ok := p.tryParseFootnoteDef(lines, i, origPrefix, prevEnd); ok {
						d, next, end = fd, fn, fe
					}
				}
				if d == nil {
					if rd, rn, re, ok := p.tryParseRefDef(lines, i, origPrefix, prevEnd); ok {
						d, next, end = rd, rn, re
					}
				}
			}
			if d == nil {
				d, paraSpans, next, end = p.parseMDParagraphOrSpecial(lines, i, origPrefix, prevEnd, omitPara)
			}
		}
		if d == nil {
			headLns = paraSpans
		} else {
			p.draftPtrBuf = append(p.draftPtrBuf, d)
		}
		prevEnd, i = end, next
	}
	res := p.draftPtrs.copySlice(p.draftPtrBuf[base:])
	clear(p.draftPtrBuf[base:])
	p.draftPtrBuf = p.draftPtrBuf[:base]
	return headLns, res, prevEnd
}

func (p *mdParser) parseIndentedCode(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32) {
	lastNonBlank := startIdx
	for i := startIdx; i < len(lines); i++ {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isBlankSeq(txt) {
			continue
		}
		if ind, _ := countMDIndentCols(txt); ind < 4 {
			break
		}
		lastNonBlank = i
	}
	bStart, bEnd := lines[startIdx].origStart, lines[lastNonBlank].origEnd
	var sb strings.Builder
	for k := startIdx; k <= lastNonBlank; k++ {
		if k > startIdx {
			sb.WriteByte('\n')
		}
		txt := p.src[lines[k].innerStart:lines[k].innerEnd]
		writeSanitizedMD(&sb, txt[stripMDIndentCols(txt, 4):])
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeIndented, Indent: 4})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Code, attrs: p.attrs.codeEmpty, literal: sb.String()}), lastNonBlank + 1, bEnd
}

func (p *mdParser) parseFencedBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, openIndent int, delim byte, fLen uint8, info string, isMath bool) (*mdDraftNode, int, uint32) {
	bodyEndIdx, endIdx := len(lines)-1, len(lines)-1
	for i := startIdx + 1; i < len(lines); i++ {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == delim {
			r := txt[st:]
			if cnt := countRun(r, 0, delim); cnt >= int(fLen) && isBlankSeq(r[cnt:]) {
				bodyEndIdx, endIdx = i-1, i
				break
			}
		}
	}
	bStart, bEnd := lines[startIdx].origStart, lines[endIdx].origEnd
	var literal string
	if bodyEndIdx >= startIdx+1 {
		contiguous := p.srcClean && (isMath || openIndent == 0)
		if contiguous {
			for k := startIdx + 2; k <= bodyEndIdx; k++ {
				if lines[k].innerStart != lines[k-1].innerEnd+1 || p.src[lines[k-1].innerEnd] != '\n' {
					contiguous = false
					break
				}
			}
		}
		if contiguous {
			literal = p.srcStr[lines[startIdx+1].innerStart:lines[bodyEndIdx].innerEnd]
		} else {
			var sb strings.Builder
			for k := startIdx + 1; k <= bodyEndIdx; k++ {
				if k > startIdx+1 {
					sb.WriteByte('\n')
				}
				txt := p.src[lines[k].innerStart:lines[k].innerEnd]
				if !isMath && openIndent > 0 {
					txt = txt[stripMDIndentCols(txt, openIndent):]
				}
				writeSanitizedMD(&sb, txt)
			}
			literal = sb.String()
		}
	}
	id := p.allocID()
	if isMath {
		d := profile.DialectTeX
		if info == "typst" && p.hasTypst {
			d = profile.DialectTypst
		}
		p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: '$', FenceLen: fLen})
		return p.newDraft(mdDraftNode{id: id, kind: profile.Math, attrs: p.attrs.math[d], literal: literal}), endIdx + 1, bEnd
	}
	attrs := p.attrs.codeEmpty
	if info != "" {
		attrs = p.canon1(profile.Code, profile.FieldInfo, doc.Text(info))
	}
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantCodeFenced, Delim: delim, FenceLen: fLen, Indent: uint8(openIndent)})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Code, attrs: attrs, literal: literal}), endIdx + 1, bEnd
}

func (p *mdParser) parseBlockQuote(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32) (*mdDraftNode, int, uint32) {
	base := len(p.lineBuf)
	i := startIdx
	for i < len(lines) {
		ln := lines[i]
		txt := p.src[ln.innerStart:ln.innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind < 4 && st < len(txt) && txt[st] == '>' {
			after := st + 1
			if after < len(txt) && (txt[after] == ' ' || txt[after] == '\t') {
				after++
			}
			p.lineBuf = append(p.lineBuf, mdLine{ln.origStart, ln.origEnd, ln.innerStart + uint32(after), ln.innerEnd})
			i++
			continue
		}
		if i > startIdx && !isBlankSeq(txt) && !isMDBlockInterrupt(txt, p.hasHTML) {
			prev := p.lineBuf[len(p.lineBuf)-1]
			if prevTxt := p.src[prev.innerStart:prev.innerEnd]; !isBlankSeq(prevTxt) && !isQuoteNonLazyPrev(prevTxt) {
				p.lineBuf = append(p.lineBuf, ln)
				i++
				continue
			}
		}
		break
	}
	sub := p.lineBuf[base:]
	bStart, bEnd := lines[startIdx].origStart, lines[i-1].origEnd
	qID := p.allocID()
	_, children, _ := p.parseBlockSlice(sub, origPrefix+"> ", depth+1, bStart, false)
	p.lineBuf = p.lineBuf[:base]
	p.setProv(qID, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Delim: '>'})
	return p.newDraft(mdDraftNode{id: qID, kind: profile.Quote, attrs: p.attrs.quote, children: children}), i, bEnd
}

func isQuoteNonLazyPrev(prevTxt []byte) bool {
	ind, st := countMDIndentCols(prevTxt)
	if ind >= 4 || st >= len(prevTxt) {
		return true
	}
	r := prevTxt[st:]
	if _, _, _, _, ok := matchATXHeading(r); ok {
		return true
	}
	if _, ok := matchThematicBreak(r); ok {
		return true
	}
	if r[0] == '`' || r[0] == '~' {
		_, _, _, _, ok := matchMDFencedCodeOpen(r)
		return ok
	}
	return false
}

func parseMDTask(after []byte) (task profile.Task, upperX bool, skip int) {
	if len(after) < 3 || after[0] != '[' || after[2] != ']' || (len(after) > 3 && after[3] != ' ' && after[3] != '\t') {
		return profile.NoTask, false, 0
	}
	switch after[1] {
	case ' ':
		return profile.TaskOpen, false, min(4, len(after))
	case 'x', 'X':
		return profile.TaskDone, after[1] == 'X', min(4, len(after))
	}
	return profile.NoTask, false, 0
}

func (p *mdParser) parseMDList(lines []mdLine, startIdx int, origPrefix string, depth int, prevEnd uint32, style profile.ListStyle, startNum int, delim byte) (*mdDraftNode, int, uint32) {
	bStart, listID := lines[startIdx].origStart, p.allocID()
	itemBase := len(p.draftPtrBuf)
	i, prevItemEnd, isLoose := startIdx, bStart, false

	for i < len(lines) {
		sawBlank, j := false, i
		for j < len(lines) && isBlankSeq(p.src[lines[j].innerStart:lines[j].innerEnd]) {
			sawBlank, j = true, j+1
		}
		if j >= len(lines) {
			break
		}
		txt := p.src[lines[j].innerStart:lines[j].innerEnd]
		ind, st := countMDIndentCols(txt)
		if ind >= 4 {
			break
		}
		rest := txt[st:]
		if _, isTB := matchThematicBreak(rest); isTB {
			break
		}
		st2, _, delim2, mLen, ok := matchMDListMarker(rest)
		if !ok || st2 != style || delim2 != delim {
			break
		}
		if i > startIdx && sawBlank {
			isLoose = true
		}
		i = j
		contentIndent, itemStart := ind+mLen, lines[i].origStart
		task, upperX, taskSkip := parseMDTask(rest[mLen:])
		var itemFlags uint8
		if upperX {
			itemFlags |= mdFlagUpperTaskX
		}

		base := len(p.lineBuf)
		p.lineBuf = append(p.lineBuf, mdLine{lines[i].origStart, lines[i].origEnd, lines[i].innerStart + uint32(st+mLen+taskSkip), lines[i].innerEnd})
		lastNonBlank, itemHasInternalBlank, sawBlankInItem := i, false, false
		for k := i + 1; k < len(lines); k++ {
			kt := p.src[lines[k].innerStart:lines[k].innerEnd]
			if isBlankSeq(kt) {
				p.lineBuf = append(p.lineBuf, lines[k])
				sawBlankInItem = true
				continue
			}
			kind, kst := countMDIndentCols(kt)
			if kind >= contentIndent {
				itemHasInternalBlank = itemHasInternalBlank || sawBlankInItem
				cut := stripMDIndentCols(kt, contentIndent)
				p.lineBuf = append(p.lineBuf, mdLine{lines[k].origStart, lines[k].origEnd, lines[k].innerStart + uint32(cut), lines[k].innerEnd})
				lastNonBlank = k
				continue
			}
			if kind < 4 {
				if st2, _, delim2, _, ok := matchMDListMarker(kt[kst:]); ok && st2 == style && delim2 == delim {
					break
				}
			}
			if !sawBlankInItem && !isMDBlockInterrupt(kt, p.hasHTML) {
				p.lineBuf = append(p.lineBuf, lines[k])
				lastNonBlank = k
				continue
			}
			break
		}
		p.lineBuf = p.lineBuf[:base+lastNonBlank-i+1]
		sub := p.lineBuf[base:]
		isLoose = isLoose || itemHasInternalBlank

		itemEnd, itemID := lines[lastNonBlank].origEnd, p.allocID()
		var headLns []mdSpan
		var body []*mdDraftNode
		plainHandled := false
		if lastNonBlank == i {
			ln0 := lines[i]
			firstStart := ln0.innerStart + uint32(st+mLen+taskSkip)
			firstTxt := p.src[firstStart:ln0.innerEnd]
			if isBlankSeq(firstTxt) {
				plainHandled = true
			} else if fInd, fSt := countMDIndentCols(firstTxt); !(p.hasIndCode && fInd >= 4) && !isMDListItemBlockStarterByte(firstTxt[fSt]) {
				headLns = p.singleSpan(mdSpan{firstStart + uint32(fSt), ln0.innerEnd})
				plainHandled = true
			}
		}
		if !plainHandled {
			headLns, body, _ = p.parseBlockSlice(sub, appendMDIndentPrefix(origPrefix, contentIndent), depth+1, itemStart, true)
		}
		p.lineBuf = p.lineBuf[:base]
		p.draftPtrBuf = append(p.draftPtrBuf, p.newDraft(mdDraftNode{
			id: itemID, kind: profile.Item, inlineLns: headLns, children: body,
			attrs: p.attrs.item[task],
		}))
		p.setProv(itemID, itemStart, itemEnd, prevItemEnd, itemStart, origPrefix, doc.StyleToken{Delim: delim, Indent: uint8(min(contentIndent, 255)), Flags: itemFlags})
		prevItemEnd, i = itemEnd, lastNonBlank+1
	}

	variant := variantListTight
	if isLoose {
		variant = variantListLoose
	}
	p.setProv(listID, bStart, prevItemEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variant, Delim: delim})
	items := p.draftPtrs.copySlice(p.draftPtrBuf[itemBase:])
	clear(p.draftPtrBuf[itemBase:])
	p.draftPtrBuf = p.draftPtrBuf[:itemBase]
	return p.newDraft(mdDraftNode{
		id: listID, kind: profile.List, children: items, attrs: p.attrs.listAttr(p.b, p.schema, style, startNum),
	}), i, prevItemEnd
}

func (p *mdParser) parseHTMLBlock(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, htmlType int) (*mdDraftNode, int, uint32) {
	i := startIdx
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if htmlType == 6 || htmlType == 7 {
			if i > startIdx && isBlankSeq(txt) {
				i--
				break
			}
		} else if isHTMLBlockEnd(txt, htmlType) {
			break
		}
		if i == len(lines)-1 {
			break
		}
		i++
	}
	bStart, bEnd, id := lines[startIdx].origStart, lines[i].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: p.sliceStr(bStart, bEnd),
		attrs: p.canon1(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("html")),
	}), i + 1, bEnd
}

func (p *mdParser) tryParseFootnoteDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	_, st := countMDIndentCols(p.src[ln.innerStart:ln.innerEnd])
	rest := p.src[ln.innerStart+uint32(st) : ln.innerEnd]
	if len(rest) < 5 || rest[0] != '[' || rest[1] != '^' {
		return nil, 0, 0, false
	}
	closeIdx := bytes.IndexByte(rest[2:], ']')
	if closeIdx <= 0 || closeIdx+3 >= len(rest) || rest[closeIdx+3] != ':' {
		return nil, 0, 0, false
	}
	closeIdx += 2
	label := sanitizeMDLiteral(rest[2:closeIdx])
	bodyStart := closeIdx + 2
	if bodyStart < len(rest) && (rest[bodyStart] == ' ' || rest[bodyStart] == '\t') {
		bodyStart++
	}
	endIdx := startIdx
	for k := startIdx + 1; k < len(lines); k++ {
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		if isBlankSeq(kt) {
			break
		}
		if ind, _ := countMDIndentCols(kt); ind < 4 {
			break
		}
		endIdx = k
	}
	var sb strings.Builder
	writeSanitizedMD(&sb, rest[bodyStart:])
	for k := startIdx + 1; k <= endIdx; k++ {
		sb.WriteByte('\n')
		kt := p.src[lines[k].innerStart:lines[k].innerEnd]
		writeSanitizedMD(&sb, kt[stripMDIndentCols(kt, 4):])
	}
	bStart, bEnd, id := ln.origStart, lines[endIdx].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: sb.String(),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("footnote"), profile.FieldInfo, doc.Text(label)),
	}), endIdx + 1, bEnd, true
}

func (p *mdParser) tryParseRefDef(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	ln := lines[startIdx]
	_, st := countMDIndentCols(p.src[ln.innerStart:ln.innerEnd])
	label, url, title, ok := parseRefDefLine(p.src[ln.innerStart+uint32(st) : ln.innerEnd])
	if !ok {
		return nil, 0, 0, false
	}
	key := normalizeRefLabel(label)
	if key == "" {
		return nil, 0, 0, false
	}
	bStart, bEnd, id := ln.origStart, ln.origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	if p.refs == nil {
		p.refs = make(map[string]mdRefEntry, 8)
	}
	if _, exists := p.refs[key]; !exists {
		p.refs[key] = mdRefEntry{origLabel: label, url: url, title: title, blockID: id}
	}
	return p.newDraft(mdDraftNode{
		id: id, kind: profile.OpaqueBlock, literal: p.sliceStr(bStart, bEnd),
		attrs: p.canon2(profile.OpaqueBlock, profile.FieldFlavor, doc.Text("refdef"), profile.FieldInfo, doc.Text(label)),
	}), startIdx + 1, bEnd, true
}

func isMDListItemBlockStarterByte(c byte) bool {
	return c == '!' || isMDBOLTriggerByte(c)
}

func (p *mdParser) parseMDParagraphOrSpecial(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32, omitParaDraft bool) (*mdDraftNode, []mdSpan, int, uint32) {
	bStart := lines[startIdx].origStart
	if startIdx+1 < len(lines) && p.hasGFM {
		if bytes.IndexByte(p.src[lines[startIdx].innerStart:lines[startIdx].innerEnd], '|') >= 0 &&
			bytes.IndexByte(p.src[lines[startIdx+1].innerStart:lines[startIdx+1].innerEnd], '-') >= 0 {
			if d, next, end, ok := p.tryParseGFMTable(lines, startIdx, origPrefix, prevEnd); ok {
				return d, nil, next, end
			}
		}
	}
	pLines := p.spanBuf[:0]
	i := startIdx
	for i < len(lines) {
		ln := lines[i]
		txt := p.src[ln.innerStart:ln.innerEnd]
		if isBlankSeq(txt) {
			break
		}
		if i > startIdx {
			if p.hasSetext {
				if ind, st := countMDIndentCols(txt); ind < 4 && st < len(txt) && (txt[st] == '=' || txt[st] == '-') {
					if delim, uLen, ok := matchSetextUnderline(txt[st:]); ok {
						level := 1
						if delim == '-' {
							level = 2
						}
						id := p.allocID()
						p.setProv(id, bStart, ln.origEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Variant: variantHeadingSetext, Delim: delim, FenceLen: uLen})
						copied := p.spans.copySlice(pLines)
						p.spanBuf = pLines[:0]
						return p.newDraft(mdDraftNode{
							id: id, kind: profile.Heading, inlineLns: copied, singleLine: true,
							attrs: p.attrs.heading[level],
						}), nil, i + 1, ln.origEnd
					}
				}
			}
			if isMDBlockInterrupt(txt, p.hasHTML) {
				break
			}
		}
		lo := 0
		for lo < len(txt) && (txt[lo] == ' ' || txt[lo] == '\t') {
			lo++
		}
		pLines = append(pLines, mdSpan{ln.innerStart + uint32(lo), ln.innerEnd})
		i++
	}
	bEnd := lines[i-1].origEnd
	if len(pLines) == 1 {
		sp := pLines[0]
		if line := p.src[sp.start:sp.end]; len(line) >= 5 && line[0] == '!' && line[1] == '[' {
			if altSp, urlStr, _, angleDest, ok := matchMDStandaloneImage(sp.start, line); ok {
				var flags uint8
				if angleDest {
					flags |= mdFlagAngleDest
				}
				var capLns []mdSpan
				if altSp.end > altSp.start {
					capLns = p.singleSpan(altSp)
				}
				id := p.allocID()
				p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
				p.spanBuf = pLines[:0]
				return p.newDraft(mdDraftNode{
					id: id, kind: profile.Figure, inlineLns: capLns, singleLine: true,
					attrs: p.canon1(profile.Figure, profile.FieldMedia, doc.Text(urlStr)),
				}), nil, i, bEnd
			}
		}
	}
	copied := p.spans.copySlice(pLines)
	p.spanBuf = pLines[:0]
	if omitParaDraft {
		return nil, copied, i, bEnd
	}
	id := p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{})
	return p.newDraft(mdDraftNode{id: id, kind: profile.Paragraph, attrs: p.attrs.para, inlineLns: copied}), nil, i, bEnd
}

func (p *mdParser) tryParseGFMTable(lines []mdLine, startIdx int, origPrefix string, prevEnd uint32) (*mdDraftNode, int, uint32, bool) {
	hLn, dLn := lines[startIdx], lines[startIdx+1]
	cols, hasOuterPipes, ok := parseGFMAlignRow(trimSpaces(p.src[dLn.innerStart:dLn.innerEnd]), p.colBuf[:0])
	if !ok || len(cols) == 0 {
		return nil, 0, 0, false
	}
	p.colBuf = cols
	headerCells := p.splitGFMTableRow(hLn.innerStart, hLn.innerEnd)
	if len(headerCells) != len(cols) {
		return nil, 0, 0, false
	}
	copiedCols := p.tableCols.copySlice(cols)
	rows := append(p.rowBuf[:0], headerCells)
	i := startIdx + 2
	for i < len(lines) {
		txt := p.src[lines[i].innerStart:lines[i].innerEnd]
		if isBlankSeq(txt) || isMDBlockInterrupt(txt, p.hasHTML) || bytes.IndexByte(txt, '|') < 0 {
			break
		}
		rows = append(rows, p.splitGFMTableRow(lines[i].innerStart, lines[i].innerEnd))
		i++
	}
	copiedRows := p.tableRows.copySlice(rows)
	clear(rows)
	p.rowBuf = rows[:0]
	var flags uint8
	if hasOuterPipes {
		flags |= mdFlagOuterPipes
	}
	bStart, bEnd, id := hLn.origStart, lines[i-1].origEnd, p.allocID()
	p.setProv(id, bStart, bEnd, prevEnd, bStart, origPrefix, doc.StyleToken{Flags: flags})
	td := p.tables.allocOne()
	*td = mdTableDraft{cols: copiedCols, rows: copiedRows}
	return p.newDraft(mdDraftNode{id: id, kind: profile.Table, table: td}), i, bEnd, true
}

func parseGFMAlignRow(row []byte, cols []tableColSpec) ([]tableColSpec, bool, bool) {
	if len(row) == 0 {
		return nil, false, false
	}
	hasOuter := row[0] == '|'
	if hasOuter {
		row = row[1:]
	}
	if len(row) > 0 && row[len(row)-1] == '|' {
		row = row[:len(row)-1]
	}
	if len(row) == 0 {
		return nil, false, false
	}
	for start, i := 0, 0; i <= len(row); i++ {
		if i < len(row) && row[i] != '|' {
			continue
		}
		cell := trimSpaces(row[start:i])
		start = i + 1
		if len(cell) == 0 {
			return nil, false, false
		}
		left, right := cell[0] == ':', cell[len(cell)-1] == ':'
		if left {
			cell = cell[1:]
		}
		if right && len(cell) > 0 {
			cell = cell[:len(cell)-1]
		}
		if len(cell) == 0 || countRun(cell, 0, '-') != len(cell) {
			return nil, false, false
		}
		a := profile.AlignStart
		if left && right {
			a = profile.AlignCenter
		} else if right {
			a = profile.AlignEnd
		}
		cols = append(cols, tableColSpec{align: a})
	}
	return cols, hasOuter, true
}

func (p *mdParser) splitGFMTableRow(baseStart, baseEnd uint32) []mdSpan {
	s := p.src[baseStart:baseEnd]
	lo, hi := trimSpaceBounds(s)
	if lo < hi && s[lo] == '|' {
		lo++
	}
	if hi > lo && s[hi-1] == '|' {
		bs := 0
		for k := hi - 2; k >= lo && s[k] == '\\'; k-- {
			bs++
		}
		if bs%2 == 0 {
			hi--
		}
	}
	sub, subBase := s[lo:hi], baseStart+uint32(lo)
	cells := p.spanBuf[:0]
	start := 0
	for i := 0; i < len(sub); {
		i += swarNextMDTableTrigger(sub[i:])
		if i >= len(sub) {
			break
		}
		if next, handled := skipTableProtected(sub, i); handled {
			i = next
			continue
		}
		if sub[i] == '|' {
			cLo, cHi := trimSpaceBounds(sub[start:i])
			cells = append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
			i++
			start = i
		}
	}
	cLo, cHi := trimSpaceBounds(sub[start:])
	cells = append(cells, mdSpan{subBase + uint32(start+cLo), subBase + uint32(start+cHi)})
	copied := p.spans.copySlice(cells)
	p.spanBuf = cells[:0]
	return copied
}
