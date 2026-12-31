package pmdoc

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type linkify struct{}

func (linkify) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithInlineParsers(linkifyParsers()...))
}

func linkifyParsers() []util.PrioritizedValue {
	return []util.PrioritizedValue{util.Prioritized(linkifyGuard{}, 999), util.Prioritized(underscoreEmail{}, 450)}
}

type linkifyGuard struct{}

var linkifyTriggers = func() []byte {
	triggers := []byte{' '}
	for c := byte('!'); c <= '~'; c++ {
		if util.IsPunct(c) {
			triggers = append(triggers, c)
		}
	}
	return triggers
}()

func (linkifyGuard) Trigger() []byte { return linkifyTriggers }

var (
	linkifyBlockKey  = parser.NewContextKey()
	literalDomainKey = parser.NewContextKey()
)

type linkifyBlock struct {
	parent                                       ast.Node
	asked                                        int
	head                                         int
	cut, cutHead                                 int
	literalStart, literalStop, lastLiteralMarker int
}

func linkifyBlockOf(pc parser.Context, parent ast.Node) *linkifyBlock {
	state, _ := pc.Get(linkifyBlockKey).(*linkifyBlock)
	if state == nil || state.parent != parent {
		state = &linkifyBlock{parent: parent, asked: -1, cut: -1}
		pc.Set(linkifyBlockKey, state)
	}
	return state
}

func (linkifyGuard) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	_, segment := block.PeekLine()
	state := linkifyBlockOf(pc, parent)
	state.settle()
	at := segment.Start
	last, isText := parent.LastChild().(*ast.Text)
	ended := isText && last.Segment.Stop == at && last.Segment.Start <= state.asked
	state.asked, state.cut = at, -1
	if !pc.IsInLinkLabel() && state.mayReadLiteralAddress(block.Source(), segment) {
		if link := readLiteralAddress(parent, block, pc, segment); link != nil {
			return link
		}
	}
	asked := byte(' ')
	if segment.Padding == 0 {
		asked = block.Source()[at]
	}
	if !ended || util.IsSpace(asked) || bytes.IndexByte(inlineTriggers, asked) >= 0 {
		state.head = at
		return nil
	}
	state.cut, state.cutHead = at, state.head
	return nil
}

// A direct literal address needs an @, a scheme colon, or the dot in www.
// Search for that bound once per source line segment, including when the parser
// moves back before the start of the previous search.
func (state *linkifyBlock) mayReadLiteralAddress(source []byte, segment text.Segment) bool {
	if state.literalStop != segment.Stop || state.literalStart > segment.Start {
		state.literalStart, state.literalStop = segment.Start, segment.Stop
		state.lastLiteralMarker = segment.Start + lastLiteralMarker(source[segment.Start:segment.Stop])
	}
	return segment.Start <= state.lastLiteralMarker
}

func lastLiteralMarker(line []byte) int {
	last := max(bytes.LastIndexByte(line, '@'), bytes.LastIndexByte(line, ':'))
	for end := len(line); end > last+1; {
		dot := bytes.LastIndexByte(line[last+1:end], '.')
		if dot < 0 {
			break
		}
		dot += last + 1
		if dot >= 3 && literalURLPrefix(line[dot-3:dot+1]) {
			return dot
		}
		end = dot
	}
	return last
}

func (state *linkifyBlock) settle() {
	if state.cut < 0 {
		return
	}
	after, ok := state.parent.LastChild().(*ast.Text)
	for ok && after.Segment.IsEmpty() {
		after, ok = after.PreviousSibling().(*ast.Text)
	}
	if !ok || after.Segment.Start != state.cut {
		return
	}
	before, ok := after.PreviousSibling().(*ast.Text)
	if !ok || before.Segment.Stop != state.cut || before.SoftLineBreak() || before.HardLineBreak() {
		return
	}
	state.cut = -1
	if head := state.cutHead; head > before.Segment.Start {
		before.Segment = before.Segment.WithStop(head)
		after.Segment = text.NewSegment(head, after.Segment.Stop)
		return
	}
	before.Segment = before.Segment.WithStop(after.Segment.Stop)
	before.SetSoftLineBreak(after.SoftLineBreak())
	before.SetHardLineBreak(after.HardLineBreak())
	state.parent.RemoveChild(state.parent, after)
}

func settleCut(pc parser.Context, parent ast.Node) {
	if state, _ := pc.Get(linkifyBlockKey).(*linkifyBlock); state != nil && state.parent == parent {
		state.settle()
	}
}

func (linkifyGuard) CloseBlock(parent ast.Node, block text.Reader, pc parser.Context) {
	settleCut(pc, parent)
	pc.Set(linkifyBlockKey, nil)
	if count := countedElements(pc); count == nil || !count.passed() {
		linkTextAddresses(parent, block.Source())
	}
}

func readLiteralAddress(parent ast.Node, block text.Reader, pc parser.Context, segment text.Segment) ast.Node {
	source, stop := block.Source(), segment.Stop
	asked, previous := segment.Start, ' '
	if segment.Padding != 0 {
		asked = -1
	} else {
		previous = previousCharacter(parent, block, segment.Start)
	}
	for at := segment.Start; at < stop; {
		c := source[at]
		if at != asked && (util.IsPunct(c) || util.IsSpace(c)) {
			return nil
		}
		if c == '\\' && at+1 < stop && util.IsPunct(source[at+1]) {
			previous = rune(source[at+1])
			at += 2
			continue
		}
		if length, kind, www := literalAddress(source[at:stop], previous, pc, at); length != 0 {
			if at > segment.Start || segment.Padding != 0 {
				ast.MergeOrAppendTextSegment(parent, segment.WithStop(at))
			}
			block.Advance(segment.Padding + at - segment.Start + length)
			return bareAutolink(kind, www, at, at+length)
		}
		char, width := utf8.DecodeRune(source[at:stop])
		previous = char
		at += width
	}
	return nil
}

func bareAutolink(kind ast.AutoLinkType, www bool, start, end int) *ast.AutoLink {
	link := ast.NewAutoLink(kind, ast.NewTextSegment(text.NewSegment(start, end)))
	link.SetPos(start)
	if www {
		link.Protocol = []byte("http")
	}
	return link
}

func literalAddress(text []byte, previous rune, pc parser.Context, at int) (int, ast.AutoLinkType, bool) {
	c := text[0]
	if gfmAtext(c) && previousEmail(previous) {
		if length := literalEmail(text); length != 0 {
			return length, ast.AutoLinkEmail, false
		}
	}
	if (c == 'h' || c == 'H') && literalURLFollows(previous, false) || (c == 'w' || c == 'W') && literalURLFollows(previous, true) {
		if length, www := literalURL(text, literalDomainsOf(pc, at, at+len(text))); length != 0 {
			return length, ast.AutoLinkURL, www
		}
	}
	return 0, ast.AutoLinkURL, false
}

func previousCharacter(parent ast.Node, block text.Reader, at int) rune {
	if line, _ := block.Position(); line < parent.Lines().Len() && parent.Lines().At(line).Start == at {
		return '\n'
	}
	return block.PrecendingCharacter()
}

type underscoreEmail struct{}

func (underscoreEmail) Trigger() []byte { return []byte{'_'} }

func (underscoreEmail) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	_, segment := block.PeekLine()
	if pc.IsInLinkLabel() || !previousEmail(previousCharacter(parent, block, segment.Start)) {
		return nil
	}
	length := literalEmail(block.Source()[segment.Start:segment.Stop])
	if length == 0 {
		return nil
	}
	block.Advance(length)
	return bareAutolink(ast.AutoLinkEmail, false, segment.Start, segment.Start+length)
}

func gfmAtext(c byte) bool {
	return c == '+' || c == '-' || c == '.' || c == '_' || isASCIIAlphaNumeric(c)
}

func previousEmail(previous rune) bool {
	return previous != '/' && (previous >= utf8.RuneSelf || !gfmAtext(byte(previous)))
}

func literalEmail(text []byte) int {
	at := 0
	for at < len(text) && gfmAtext(text[at]) {
		at++
	}
	if at == 0 || at == len(text) || text[at] != '@' {
		return 0
	}
	data, dot := false, false
	var last byte
	for at++; at < len(text); at++ {
		c := text[at]
		if c == '.' && at+1 < len(text) && isASCIIAlphaNumeric(text[at+1]) {
			dot = true
		} else if emailDomainCharacter(c) {
			data = true
		} else {
			break
		}
		last = c
	}
	if !data || !dot || !isASCIILetter(last) {
		return 0
	}
	return at
}

func emailDomainCharacter(c byte) bool {
	return c == '-' || c == '_' || isASCIIAlphaNumeric(c)
}

func literalURLFollows(previous rune, www bool) bool {
	if !www {
		return previous >= utf8.RuneSelf || !isASCIILetter(byte(previous))
	}
	return strings.ContainsRune(" \t\n\r(*_[]~", previous)
}

func literalURLPrefix(text []byte) bool {
	return len(text) >= 4 && bytes.EqualFold(text[:4], []byte("www.")) ||
		len(text) >= 5 && bytes.EqualFold(text[:5], []byte("http:")) ||
		len(text) >= 6 && bytes.EqualFold(text[:6], []byte("https:"))
}

func literalURL(text []byte, domains *literalDomains) (length int, www bool) {
	if !literalURLPrefix(text) {
		return 0, false
	}
	www = text[3] == '.'
	at := 0
	if !www {
		at = bytes.IndexByte(text, ':') + 1
		if !bytes.HasPrefix(text[at:], []byte("//")) {
			return 0, false
		}
		at += 2
		if at == len(text) {
			return 0, false
		}
		if char, _ := utf8.DecodeRune(text[at:]); char < ' ' || char == 0x7f || literalEnd(char) || literalPunctuation(char) {
			return 0, false
		}
	} else if len(text) == len("www.") {
		return 0, false
	}
	trail := literalTrail{text: text}
	end, ok := domains.read(text, at, &trail)
	if !ok {
		return 0, false
	}
	return literalPath(text, end, &trail), www
}

type literalDomains struct {
	stop       int
	base       int
	from, end  int
	lastDot    int
	dotBefore  int
	underscore [2]int
	plain      int
}

func literalDomainsOf(pc parser.Context, start, stop int) *literalDomains {
	domains, ok := pc.Get(literalDomainKey).(*literalDomains)
	if !ok || domains.stop != stop {
		domains = &literalDomains{stop: stop, from: -1, end: -1}
		pc.Set(literalDomainKey, domains)
	}
	domains.base = start
	return domains
}

func (d *literalDomains) read(text []byte, at int, trail *literalTrail) (int, bool) {
	from := d.base + at
	if d.from < 0 || from < d.from || from >= d.end {
		d.from, d.lastDot, d.dotBefore, d.plain = from, -1, -1, -1
		d.underscore = [2]int{-1, -1}
		i := at
		for i < len(text) {
			char, width := utf8.DecodeRune(text[i:])
			if char == '.' || char == '_' {
				if trail.ends(i) {
					break
				}
				if char == '_' {
					d.underscore[0] = d.base + i
				} else {
					d.dotBefore, d.lastDot = d.lastDot, d.base+i
					d.underscore[1], d.underscore[0] = d.underscore[0], -1
				}
				i++
				continue
			}
			if literalEnd(char) || char != '-' && literalPunctuation(char) {
				break
			}
			d.plain = d.base + i
			i += width
		}
		d.end = d.base + i
	}
	underscoreLast := d.underscore[0] >= max(from, d.lastDot+1)
	underscoreBefore := d.lastDot >= from && d.underscore[1] >= max(from, d.dotBefore+1)
	if underscoreLast || underscoreBefore || d.plain < from {
		return 0, false
	}
	return d.end - d.base, true
}

func literalPath(text []byte, at int, trail *literalTrail) int {
	opened, closed := 0, 0
	i := at
	for i < len(text) {
		char, width := utf8.DecodeRune(text[i:])
		switch {
		case char == '(':
			opened++
		case char == ')' && closed < opened:
			closed++
		case literalPathPunctuation(char):
			if trail.ends(i) {
				return i
			}
			if char == ')' {
				closed++
			}
		case literalEnd(char):
			return i
		}
		i += width
	}
	return i
}

type literalTrail struct {
	text       []byte
	runStart   int
	runDecided int
}

func (t *literalTrail) ends(at int) bool {
	if at >= t.runStart && at < t.runDecided {
		return false
	}
	text := t.text
	i := at
	for i < len(text) {
		switch char, _ := utf8.DecodeRune(text[i:]); {
		case literalTrailPunctuation(char):
			i++
		case char == '&':
			j := i + 1
			for j < len(text) && isASCIILetter(text[j]) {
				j++
			}
			if j == i+1 || j == len(text) || text[j] != ';' {
				t.runStart, t.runDecided = at, i+1
				return false
			}
			i = j + 1
		case char == ']':
			i++
			if i == len(text) || text[i] == '(' || text[i] == '[' {
				return true
			}
			if next, _ := utf8.DecodeRune(text[i:]); literalEnd(next) {
				return true
			}
		case char == '<' || literalEnd(char):
			return true
		default:
			t.runStart, t.runDecided = at, i
			return false
		}
	}
	return true
}

func literalTrailPunctuation(char rune) bool {
	return char < utf8.RuneSelf && bytes.IndexByte([]byte(`!"')*,.:;?_~`), byte(char)) >= 0
}

func literalPathPunctuation(char rune) bool {
	return char < utf8.RuneSelf && bytes.IndexByte([]byte(`!"&')*,.:;<?]_~`), byte(char)) >= 0
}

func literalEnd(char rune) bool {
	switch char {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return 0x2000 <= char && char <= 0x200a
}

func literalPunctuation(char rune) bool {
	return char <= 0xffff && (unicode.IsPunct(char) || unicode.IsSymbol(char))
}

func isASCIILetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
