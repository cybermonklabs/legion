package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"
)

type escapeContext struct {
	scan                          *forwardScan
	footnoteLabels                footnoteLabelSet
	textLineStart                 int
	tableCell                     bool
	schemeColons, wwwDots, ats    bool
	label                         labelBrackets
	followed                      bool
	beforeLabel                   bool
	delimiters                    delimiterEscapes
	heading                       bool
	paragraph                     bool
	marked                        bool
	afterMarker                   bool
	opener, closer                byte
	flankFirst, flankLast         bool
	pairBackslash, tildeBackslash bool
	cuts                          []runCut
	segment                       int
}

func (c *escapeContext) spell(spelling runSpelling, hasLink, bareURL bool) {
	c.schemeColons = spelling.schemeColons && !hasLink || bareURL
	c.wwwDots = spelling.wwwDots && !hasLink
	c.ats = spelling.ats && !hasLink
	c.delimiters = spelling.escapes
	c.pairBackslash = spelling.pairBackslash
	c.tildeBackslash = spelling.tildeBackslash
}

func needsInlineEscape(value string, offset int, char rune, context escapeContext) bool {
	textLineStart := context.textLineStart
	switch char {
	case '\\':
		return offset+1 < len(value) && isASCIIPunctuation(value[offset+1]) ||
			offset+1 < len(value) && value[offset+1] == '\r' ||
			offset+1 < len(value) && value[offset+1] == '\n' ||
			offset+1 == len(value) && context.followed ||
			offset+1 < len(value) && (value[offset+1] == ' ' || value[offset+1] == '\t') &&
				needsInlineEscape(value, offset+1, rune(value[offset+1]), context)
	case '*':
		return (blockStart(value, textLineStart, offset) && markerTerminator(value, offset+1)) ||
			emphasisDelimiter(value, offset, '*', context.scan) || besideDelimiter(value, offset, '*', context) ||
			context.delimiters == delimitersAll
	case '_':
		return emphasisDelimiter(value, offset, '_', context.scan) || context.delimiters == delimitersAll
	case '`':
		return true
	case '~':
		return context.delimiters >= delimitersTildes
	case '!':
		return offset+1 == len(value) && context.beforeLabel
	case '[':
		return context.label == labelBracketsEscaped ||
			context.label != labelBracketsWritten && (linkOpener(value, offset, context.scan) || footnoteReferenceText(value, offset, context.footnoteLabels, context.scan))
	case '(':
		return offset > 0 && value[offset-1] == ']'
	case ']':
		return context.label == labelBracketsEscaped
	case '<':
		return angleConstruct(value, offset, context.scan)
	case '&':
		return entityReference(value, offset)
	case '#':
		return blockStart(value, textLineStart, offset) && atxHeadingRun(value, offset) ||
			context.heading && !context.followed && closingSequence(value, offset)
	case '>':
		return blockStart(value, textLineStart, offset)
	case '-', '+':
		return blockStart(value, textLineStart, offset) && markerTerminator(value, offset+1)
	case '|':
		return context.tableCell
	case ':':
		return context.schemeColons && urlSchemeColon(value, offset)
	case '@':
		return context.ats
	case '\r':
		return true
	case ' ', '\t':
		return offset == textLineStart && !context.afterMarker && !context.marked ||
			offset+1 == len(value) && !context.followed ||
			offset+1 < len(value) && value[offset+1] == '\n' ||
			offset == 0 && context.opener != 0 ||
			offset+1 == len(value) && context.closer != 0
	case '.', ')':
		return orderedListMarkerPunctuation(value, offset, textLineStart) || char == '.' && context.wwwDots && wwwDot(value, offset)
	default:
		return false
	}
}

func escaped(char rune) string {
	switch char {
	case '&':
		return "&amp;"
	case ' ', '\t', '\r':
		return numericEntity(char)
	default:
		return "\\" + string(char)
	}
}

func loneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func textEscape(char rune, tildeBackslash bool) string {
	if char == '~' && !tildeBackslash {
		return numericEntity(char)
	}
	return escaped(char)
}

type delimiterEscapes int

const (
	delimitersAsRuled delimiterEscapes = iota
	delimitersTildes
	delimitersAll
)

func delimitersInText(nodes []*Node) (held, lastHeld delimiterEscapes) {
	stars, codeStars, underscores := 0, 0, 0
	for _, node := range nodes {
		if node.Type != "text" {
			continue
		}
		marked := HasMark(node, "strong") || HasMark(node, "emphasis")
		if HasMark(node, "inlineCode") {
			if marked {
				codeStars++
			}
			continue
		}
		if strings.ContainsRune(node.Text, '~') {
			return delimitersTildes, delimitersTildes
		}
		stars += freeDelimiterRuns(node.Text, '*')
		underscores += freeDelimiterRuns(node.Text, '_')
		if marked {
			stars++
		}
	}
	return delimitersPairing(stars, underscores), delimitersPairing(stars+codeStars, underscores)
}

func delimitersPairing(stars, underscores int) delimiterEscapes {
	if stars >= 2 || underscores >= 2 {
		return delimitersAll
	}
	return delimitersAsRuled
}

func freeDelimiterRuns(text string, delimiter byte) int {
	runs := 0
	for start := 0; start < len(text); start++ {
		if text[start] != delimiter {
			continue
		}
		end := start + 1
		for end < len(text) && text[end] == delimiter {
			end++
		}
		before, after := byte('!'), byte('!')
		if start > 0 {
			before = text[start-1]
		}
		if end < len(text) {
			after = text[end]
		}
		if !isASCIIAlphaNumeric(before) && !isASCIIAlphaNumeric(after) && !(isLineWhitespace(before) && isLineWhitespace(after)) {
			runs++
		}
		start = end - 1
	}
	return runs
}

func isLineWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n'
}

func inlineSignature(nodes []*Node) []string {
	var signature []string
	lastMarks := ""
	for _, node := range nodes {
		if node.Type != "text" {
			value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			src := attrsOf[ImageAttrs](node.Attrs.Core).Src.Value()
			label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
			signature = append(signature, node.Type+"|"+value+"|"+src+"|"+label)
			lastMarks = "\x00"
			continue
		}
		var marks []string
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			href, title := link.Href.Value(), link.Title.Value()
			marks = append(marks, mark.Type+"|"+href+"|"+title)
		}
		key := strings.Join(marks, ",")
		if len(signature) > 0 && key == lastMarks {
			signature[len(signature)-1] += node.Text
			continue
		}
		signature = append(signature, key+"\x00"+node.Text)
		lastMarks = key
	}
	return signature
}

type lineStartVerdict int

const (
	lineStartUndecided lineStartVerdict = iota
	lineStartAsIs
	lineStartEscaped
	lineStartHeld
)

func lineStartOf(value string, lineStart, offset int, char rune, escape, paragraph bool) lineStartVerdict {
	switch {
	case offset == lineStart && (char == ' ' || char == '\t') && indentedCodeRun(value, offset):
		if escape {
			return lineStartEscaped
		}
		return lineStartHeld
	case paragraph && char != '\n' && jsWhitespace(char):
		return lineStartUndecided
	case paragraph && char == ':' && !escape:
		return lineStartHeld
	case char != ' ' && char != '\t' && blockStart(value, lineStart, offset):
		if !escape && lineStartMarker(value, offset, char) {
			return lineStartHeld
		}
		return lineStartAsIs
	case !blockStart(value, lineStart, offset):
		return lineStartAsIs
	}
	return lineStartUndecided
}

func lineStartMarker(value string, offset int, char rune) bool {
	if char == '[' {
		return taskCheckboxText(value, offset) || !strings.Contains(value[offset:], "]")
	}
	return strings.ContainsRune("-*_=~:<|", char)
}

func taskCheckboxText(value string, offset int) bool {
	rest := value[offset:]
	return len(rest) >= 3 && rest[0] == '[' && strings.ContainsRune(" xX", rune(rest[1])) && rest[2] == ']' &&
		(len(rest) == 3 || strings.IndexByte(" \t\n", rest[3]) >= 0)
}

func closesTypedBlock(line, prefix string) bool {
	return fenceColons(strings.TrimPrefix(line, prefix)) == 3
}

func typedFenceReach(typed, prefix string) bool {
	rest, ok := strings.CutPrefix(prefix, typed)
	return ok && len(rest) < 4 && strings.Trim(rest, " ") == ""
}

func lineReadsAsText(before, line, rewrittenLine, prefix, footnote string) bool {
	if footnote != "" {
		opener := "[^" + footnote + "]: "
		if before != "" {
			before = definitionIndent + strings.TrimPrefix(before, opener)
		} else {
			line = definitionIndent + strings.TrimPrefix(line, opener)
			rewrittenLine = definitionIndent + strings.TrimPrefix(rewrittenLine, opener)
		}
	}
	quote, indentation := splitPrefix(prefix)
	written := dedent(unquote(before+line, quote), indentation)
	rewritten := dedent(unquote(before+rewrittenLine, quote), indentation)
	return slices.Equal(blockKinds(written), blockKinds(rewritten))
}

const definitionIndent = "    "

func splitPrefix(prefix string) (quote string, indentation int) {
	if last := strings.LastIndexByte(prefix, '>'); last >= 0 {
		quote, prefix = prefix[:last+1], prefix[last+1:]
		if strings.HasPrefix(prefix, " ") {
			quote, prefix = quote+" ", prefix[1:]
		}
	}
	return quote, len(prefix) - len(strings.TrimLeft(prefix, " "))
}

func unquote(lines, quote string) string {
	if quote == "" {
		return lines
	}
	blank := strings.TrimRight(quote, " ")
	parts := strings.Split(lines, "\n")
	for index, line := range parts {
		if quotedBy(line, quote) {
			parts[index] = line[len(quote):]
		} else if quotedBy(line, blank) {
			parts[index] = line[len(blank):]
		}
	}
	return strings.Join(parts, "\n")
}

func quotedBy(line, quote string) bool {
	if len(line) < len(quote) {
		return false
	}
	for index := range len(quote) {
		if quote[index] != line[index] && (quote[index] != ' ' || !strings.ContainsRune("-+*.)0123456789", rune(line[index]))) {
			return false
		}
	}
	return true
}

func blockKinds(markdown string) []ast.NodeKind {
	source := []byte(markdown)
	if !loneCRsAsLineFeeds(source) {
		return sourceBlockKinds(source)
	}
	if kinds := sourceBlockKinds(source); kinds != nil {
		return kinds
	}
	return sourceBlockKinds([]byte(markdown))
}

func sourceBlockKinds(source []byte) []ast.NodeKind {
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	var kinds []ast.NodeKind
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering && (node.Type() == ast.TypeBlock || node.Kind() == extensionast.KindTaskCheckBox) {
			kinds = append(kinds, node.Kind())
		}
		return ast.WalkContinue, nil
	})
	return kinds
}

func dedent(lines string, limit int) string {
	shared := limit
	parts := strings.Split(lines, "\n")
	for _, line := range parts {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if spaces := len(line) - len(strings.TrimLeft(line, " ")); spaces < shared {
			shared = spaces
		}
	}
	if shared <= 0 {
		return lines
	}
	for index, line := range parts {
		if len(line) >= shared {
			parts[index] = line[shared:]
		} else {
			parts[index] = strings.TrimLeft(line, " ")
		}
	}
	return strings.Join(parts, "\n")
}

func blockStart(value string, lineStart, offset int) bool {
	if lineStart < 0 || lineStart > offset {
		return false
	}
	spaces := 0
	for index := lineStart; index < offset; index++ {
		switch value[index] {
		case ' ':
			spaces++
		case '\t':
		default:
			return false
		}
	}
	return spaces <= 3
}

func markerTerminator(value string, offset int) bool {
	return offset >= len(value) || value[offset] == ' ' || value[offset] == '\t' || value[offset] == '\n'
}

func atxHeadingRun(value string, offset int) bool {
	hashes := markerRun(value, offset)
	return hashes <= 6 && markerTerminator(value, offset+hashes)
}

func closingSequence(value string, offset int) bool {
	if offset > 0 && value[offset-1] != ' ' && value[offset-1] != '\t' {
		return false
	}
	return strings.Trim(value[offset+markerRun(value, offset):], " \t") == ""
}

func markerRun(value string, offset int) int {
	marker := value[offset]
	end := offset
	for end < len(value) && value[end] == marker {
		end++
	}
	return end - offset
}

func indentedCodeRun(value string, offset int) bool {
	spaces := 0
	for index := offset; index < len(value); index++ {
		switch value[index] {
		case '\t':
			return true
		case ' ':
			spaces++
			if spaces >= 4 {
				return true
			}
		default:
			return false
		}
	}
	return false
}

func numericEntity(char rune) string {
	return fmt.Sprintf("&#%d;", char)
}

func besideDelimiter(value string, offset int, delimiter byte, context escapeContext) bool {
	start, end := context.scan.delimiterBounds(offset, delimiter)
	return start == 0 && context.opener == delimiter || end == len(value) && context.closer == delimiter
}

func emphasisDelimiter(value string, offset int, delimiter byte, scan *forwardScan) bool {
	start, end := scan.delimiterBounds(offset, delimiter)
	before := start > 0 && isASCIIAlphaNumeric(value[start-1])
	after := end < len(value) && isASCIIAlphaNumeric(value[end])
	return (delimiter != '_' || !before || !after) && (before || after)
}

func footnoteReferenceText(value string, offset int, labels footnoteLabelSet, scan *forwardScan) bool {
	if offset+1 >= len(value) || value[offset+1] != '^' || len(labels.keys) == 0 {
		return false
	}
	closing := scan.indexFrom(offset+2, ']')
	if closing <= offset+2 {
		return false
	}
	label := value[offset+2 : closing]
	if len(label) > 4*labels.longestRuneCount || strings.Contains(label, "[") && !labels.hasBracket {
		return false
	}
	return labels.refersTo(label)
}

func linkOpener(value string, offset int, scan *forwardScan) bool {
	closing := scan.indexFrom(offset+1, ']')
	if closing < 0 {
		return false
	}
	return linkCloser(value, closing)
}

type typedAddresses struct {
	reader         parser.Context
	text           []byte
	end            int
	url, taken     bool
	openLabels     int
	bareUnderscore bool
	openingTildes  map[int]bool
	found          []typedAddress
}

type typedAddress struct {
	at   int
	link *Node
}

func newTypedAddresses(nodes []*Node) *typedAddresses {
	return &typedAddresses{bareUnderscore: !slices.ContainsFunc(nodes, func(node *Node) bool {
		return node.Type == "text" && !HasMark(node, "inlineCode") && freeDelimiterRuns(node.Text, '_') > 0
	})}
}

func (a *typedAddresses) shift(after, by int) {
	if a == nil {
		return
	}
	for index := len(a.found) - 1; index >= 0 && a.found[index].at > after; index-- {
		a.found[index].at += by
	}
}

func escapesNearAddress(written string) bool {
	return strings.Contains(written, `\*`) || strings.Contains(written, `\_`) || holdsBlankOrBreak(written)
}

func holdsBlankOrBreak(written string) bool {
	return strings.Contains(written, escaped(' ')) || strings.Contains(written, escaped('\t')) || strings.Contains(written, "\\\n")
}

func needsALink(taken string) bool {
	behind := strings.TrimLeft(taken, "*~")
	return holdsBlankOrBreak(taken) || behind != taken && strings.HasPrefix(behind, `\`)
}

func (r *renderer) escapesTyped(node *Node, offset int, char rune, unwritten string, escape bool) bool {
	if HasMark(node, "link") {
		return escape
	}
	typed := r.addresses
	if offset == 0 {
		typed.reader, typed.text, typed.end = parser.NewContext(), []byte(node.Text), 0
		typed.openingTildes = tildesThatOpenAPair(typed.text, r.characterBefore(unwritten))
	}
	if offset >= typed.end && typed.openLabels == 0 && gfmAtext(typed.text[offset]) {
		length, kind, www := literalAddress(typed.text[offset:], r.characterBefore(unwritten), typed.reader, offset)
		typed.end, typed.url, typed.taken = offset+length, length != 0 && kind == ast.AutoLinkURL, false
		if typed.url {
			address := node.Text[offset:typed.end]
			href := address
			if www {
				href = "http://" + address
			}
			link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
			typed.found = append(typed.found, typedAddress{at: r.b.Len() + len(unwritten), link: &Node{Type: "text", Text: address, Marks: []Mark{link}}})
			for typed.bareUnderscore && typed.end < len(typed.text) && typed.text[typed.end] == '_' {
				typed.end++
			}
		}
	}
	inside := offset < typed.end
	if char == '~' && !inside && !escape {
		escape = typed.openingTildes[offset]
	}
	if char == '~' && offset == 0 && !flankingNeutral(r.characterBefore(unwritten)) && !HasMark(node, "strike_through") {
		return false
	}
	switch {
	case escape && inside && typed.url && (char == '*' || char == '_' || char == '~'):
		typed.taken = typed.taken || r.addressTakes(unwritten, escaped(char))
		if !typed.taken {
			typed.end = offset
		}
		return !typed.taken
	case !escape && !inside && char == '[':
		typed.openLabels++
	case !escape && !inside && char == ']' && typed.openLabels > 0:
		typed.openLabels--
	}
	return escape
}

func tildesThatOpenAPair(text []byte, previous rune) map[int]bool {
	openers, waiting, reader := map[int]bool{}, map[int][]int{}, parser.NewContext()
	inWord := !util.IsSpaceRune(previous)
	for start, end := 0, 0; start < len(text); start = end {
		if start > 0 {
			previous, _ = utf8.DecodeLastRune(text[:start])
		}
		end = start + 1
		if text[start] != '~' {
			inWord = !isLineWhitespace(text[start]) && (inWord || isASCIIAlphaNumeric(text[start]))
			if gfmAtext(text[start]) {
				if length, _, _ := literalAddress(text[start:], previous, reader, start); length != 0 {
					end, inWord = start+length, true
				}
			}
			continue
		}
		for end < len(text) && text[end] == '~' {
			end++
		}
		after, _ := utf8.DecodeRune(text[end:])
		opens, closes := flanks(previous, after)
		if closes {
			for _, opener := range waiting[end-start] {
				for at := opener; at < opener+end-start; at++ {
					openers[at] = true
				}
			}
			waiting[end-start] = nil
		}
		if opens && !inWord {
			waiting[end-start] = append(waiting[end-start], start)
		}
	}
	return openers
}

func (r *renderer) addressTakes(unwritten, next string) bool {
	at, written := r.addresses.found[len(r.addresses.found)-1].at, r.b.Bytes()
	word := string(written[min(at, len(written)):]) + unwritten[max(0, at-len(written)):]
	return literalLength(word+next) > len(word)
}

func (r *renderer) writeBesideAddresses(nodes []*Node, prefix string, context inlineContext, held delimiterEscapes) {
	from := r.b.Len()
	r.addresses = newTypedAddresses(nodes)
	fused := r.writeInlineRun(nodes, prefix, context, runSpelling{tildeBackslash: true})
	written, addresses := string(r.b.Bytes()[from:]), r.addresses
	for index := range addresses.found {
		if _, _, taken := addresses.takenBy(index, written, from); fused || !needsALink(taken) {
			continue
		}
		spelling := runSpelling{tildeBackslash: true}
		if held != delimitersAsRuled {
			spelling.escapes = delimitersAll
		}
		r.b.Truncate(from)
		r.addresses = &typedAddresses{}
		r.writeInlineRun(nodes, prefix, context, spelling)
		if r.linkAddressesThatTakeAnEscape(from, context.tableCell) {
			r.addresses = nil
			return
		}
		r.b.Truncate(from)
		r.b.WriteString(written)
		break
	}
	r.addresses = nil
	if last := len(addresses.found) - 1; last >= 0 {
		if _, end, taken := addresses.takenBy(last, written, from); end+len(taken) == len(written) && !strings.Contains(taken, `\`) {
			r.b.Truncate(from + len(strings.TrimSuffix(strings.TrimSuffix(written, escaped(' ')), escaped('\t'))))
		}
	}
}

func (a *typedAddresses) takenBy(index int, written string, from int) (start, end int, taken string) {
	start, stop := a.found[index].at-from, len(written)
	if index+1 < len(a.found) {
		stop = a.found[index+1].at - from
	}
	stop = min(stop, start+literalLength(written[start:stop])+1)
	end = start + len(a.found[index].link.Text)
	if _, offsets := decodeMarkdown([]byte(written[start:stop]), true); offsets != nil {
		end = start + int(offsets[min(len(a.found[index].link.Text), len(offsets)-1)])
	}
	return start, end, written[min(end, stop):stop]
}

func (r *renderer) linkAddressesThatTakeAnEscape(from int, tableCell bool) bool {
	written, copied := string(r.b.Bytes()[from:]), 0
	r.b.Truncate(from)
	for index, address := range r.addresses.found {
		start, end, taken := r.addresses.takenBy(index, written, from)
		if !strings.ContainsAny(taken, `\&`) {
			continue
		}
		if marksHoldAWord(written[:start], written[end:]) {
			return false
		}
		r.b.WriteString(written[copied:start])
		if escapedByBackslashes(r.b.Bytes(), r.b.Len()) {
			r.b.WriteByte('\\')
		}
		at := r.b.Len()
		r.writeInlineNodes([]*Node{address.link}, "", inlineContext{tableCell: tableCell}, runSpelling{angleURLs: true, escapes: delimitersAll})
		if link := string(r.b.Bytes()[at:]); strings.HasPrefix(link, "[") && strings.HasSuffix(written[:start], "!") {
			r.b.Truncate(at - len("!"))
			r.b.WriteString(escaped('!') + link)
		}
		copied = end
	}
	r.b.WriteString(written[copied:])
	return true
}

func marksHoldAWord(before, after string) bool {
	outside, behind := strings.TrimRight(before, "*~"), strings.TrimLeft(after, "*~")
	return outside != "" && outside != before && !flankingNeutral(lastRune(outside)) ||
		behind != "" && behind != after && !flankingNeutral(firstRune(behind))
}

func (r *renderer) characterBefore(unwritten string) rune {
	if unwritten != "" {
		return lastRune(unwritten)
	}
	if r.b.Len() == 0 {
		return '\n'
	}
	char, _ := utf8.DecodeLastRune(r.b.Bytes())
	return char
}

type forwardScan struct {
	value     string
	closer    [2]scanSlot
	delimiter [2]delimiterRun
}

type scanSlot struct {
	next, asked int
	seen        bool
}

type delimiterRun struct {
	start, end int
	seen       bool
}

func newForwardScan(value string) *forwardScan {
	return &forwardScan{value: value}
}

func (s *forwardScan) indexFrom(offset int, b byte) int {
	var slot *scanSlot
	switch b {
	case ']':
		slot = &s.closer[0]
	case '>':
		slot = &s.closer[1]
	default:
		panic("forwardScan asked for an unsupported closer")
	}
	if !slot.seen || offset < slot.asked || offset > slot.next {
		slot.seen, slot.asked = true, offset
		found := strings.IndexByte(s.value[offset:], b)
		if found < 0 {
			slot.next = len(s.value)
		} else {
			slot.next = offset + found
		}
		renderWork.Add(indexByteWork(len(s.value)-offset, found))
	}
	if slot.next == len(s.value) {
		return -1
	}
	return slot.next
}

func (s *forwardScan) delimiterBounds(offset int, b byte) (int, int) {
	var run *delimiterRun
	switch b {
	case '*':
		run = &s.delimiter[0]
	case '_':
		run = &s.delimiter[1]
	default:
		panic("forwardScan asked for an unsupported delimiter")
	}
	if !run.seen || offset < run.start || offset >= run.end {
		run.seen, run.start, run.end = true, offset, offset+1
		for run.start > 0 && s.value[run.start-1] == b {
			run.start--
		}
		for run.end < len(s.value) && s.value[run.end] == b {
			run.end++
		}
	}
	return run.start, run.end
}

func linkCloser(value string, offset int) bool {
	return offset+1 < len(value) && (value[offset+1] == '(' || value[offset+1] == ':')
}

type labelBrackets int

const (
	labelBracketsNone labelBrackets = iota
	labelBracketsWritten
	labelBracketsParagraph
	labelBracketsEscaped
)

func linkLabelBrackets(label string) labelBrackets {
	if bracketsBalance(label, false) {
		return labelBracketsWritten
	}
	if bracketsBalance(label, true) {
		return labelBracketsParagraph
	}
	return labelBracketsEscaped
}

func bracketsBalance(value string, paragraphRule bool) bool {
	depth := 0
	for offset := 0; offset < len(value); offset++ {
		switch value[offset] {
		case '[':
			depth++
		case paragraphEscapedBracket:
			if !paragraphRule {
				depth++
			}
		case ']':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

const paragraphEscapedBracket = '\x00'

func linkLabel(nodes []*Node, index int, link Mark) string {
	var label strings.Builder
	for _, node := range nodes[index:] {
		if node.Type != "text" {
			break
		}
		marks := visibleMarks(node.Marks)
		if len(marks) == 0 || !sameMark(marks[0], link) {
			break
		}
		if HasMark(node, "inlineCode") {
			continue
		}
		scan := newForwardScan(node.Text)
		for offset := 0; offset < len(node.Text); offset++ {
			if node.Text[offset] == '[' && linkOpener(node.Text, offset, scan) {
				label.WriteByte(paragraphEscapedBracket)
				continue
			}
			label.WriteByte(node.Text[offset])
		}
	}
	return label.String()
}

func opensAngleConstruct(char byte) bool {
	return isASCIIAlphaNumeric(char) || char == '/' || char == '!' || char == '?'
}

func angleConstruct(value string, offset int, scan *forwardScan) bool {
	if offset+1 >= len(value) || !opensAngleConstruct(value[offset+1]) {
		return false
	}
	return scan.indexFrom(offset+1, '>') >= 0
}

func entityReference(value string, offset int) bool {
	end := offset + 1
	for end < len(value) && (isASCIIAlphaNumeric(value[end]) || value[end] == '#') {
		end++
	}
	return end < len(value) && value[end] == ';'
}

func urlSchemeColon(value string, offset int) bool {
	return offset >= len("http") && strings.EqualFold(value[offset-len("http"):offset], "http") ||
		offset >= len("https") && strings.EqualFold(value[offset-len("https"):offset], "https")
}

func wwwDot(value string, offset int) bool {
	return offset >= len("www") && strings.EqualFold(value[offset-len("www"):offset], "www")
}

func isASCIIAlphaNumeric(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9'
}

func isASCIIPunctuation(value byte) bool {
	return value >= '!' && value <= '/' || value >= ':' && value <= '@' || value >= '[' && value <= '`' || value >= '{' && value <= '~'
}

func orderedListMarkerPunctuation(value string, offset int, lineStart int) bool {
	if !markerTerminator(value, offset+1) {
		return false
	}
	start := offset
	for start > 0 && value[start-1] >= '0' && value[start-1] <= '9' {
		start--
	}
	return start < offset && blockStart(value, lineStart, start)
}

func imageAlt(alt string, context inlineContext) string {
	if plainAlt(alt) {
		return strings.ReplaceAll(alt, "\r", "&#13;")
	}
	written := escapeTablePipes(strings.ReplaceAll(strings.ReplaceAll(alt, "]", "\\]"), "\r", "&#13;"), context.tableCell)
	writtenDepth := altReadsBack(written, alt, context)
	if writtenDepth == 2 {
		return written
	}
	var out strings.Builder
	for index := range len(alt) {
		switch {
		case alt[index] == '\n':
			out.WriteString("&#10;")
		case alt[index] == '\r':
			out.WriteString("&#13;")
		case isASCIIPunctuation(alt[index]) && (alt[index] != '|' || !context.tableCell):
			out.WriteString(escaped(rune(alt[index])))
		default:
			out.WriteByte(alt[index])
		}
	}
	fallback := escapeTablePipes(out.String(), context.tableCell)
	if altReadsBack(fallback, alt, context) > writtenDepth {
		return fallback
	}
	return written
}

func plainAlt(alt string) bool {
	for index := range len(alt) {
		if isASCIIPunctuation(alt[index]) || alt[index] == '\n' {
			return false
		}
	}
	return true
}

func altReadsBack(written, alt string, context inlineContext) int {
	image := "![" + written + "](u)"
	var markdown string
	switch {
	case context.tableCell:
		markdown = "| h |\n| - |\n| " + image + " |\n"
	case context.heading:
		markdown = "# " + image + "\n"
	default:
		markdown = image + "\n"
	}
	doc, err := Parse(markdown)
	if err != nil || len(doc.Children) != 1 {
		return 0
	}
	block := doc.Children[0]
	if context.tableCell {
		if block.Type != "table" || len(block.Children) != 2 {
			return 0
		}
		block = block.Children[1].Children[0].Children[0]
	}
	if !isAlt(block.Children, alt) {
		return 0
	}
	if nodes, err := readInline(image, storedMarkdown.run, parser.NewContext(), nil); err == nil && isAlt(nodes, alt) {
		return 2
	}
	return 1
}

func isAlt(nodes []*Node, alt string) bool {
	if len(nodes) != 1 || nodes[0].Type != "image" {
		return false
	}
	got := attrsOf[ImageAttrs](nodes[0].Attrs.Core).Alt.Value()
	return got == alt
}

func escapedByBackslashes[T string | []byte](value T, index int) bool {
	run := 0
	for run < index && value[index-1-run] == '\\' {
		run++
	}
	return run%2 == 1
}
