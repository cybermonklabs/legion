package pmdoc

import (
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/sjawhar/envoy/internal/dispatch/excerpt"
)

const decodedLabelAttr = "pmdocDecodedLabel"

func autolinkText(link *ast.AutoLink, source []byte) (label, href string) {
	label = string(link.Label(source))
	if decoded, ok := link.AttributeString(decodedLabelAttr); ok {
		label = decoded.(string)
	}
	switch {
	case link.AutoLinkType == ast.AutoLinkEmail:
		return label, emailHref(label)
	case link.Protocol != nil:
		return label, string(link.Protocol) + "://" + label
	}
	return label, label
}

func emailHref(address string) string {
	return "mailto:" + address
}

func linkTextAddresses(parent ast.Node, source []byte) {
	var run []ast.Node
	for node := parent; node != nil; {
		opaque := node != parent && node.Type() == ast.TypeBlock
		switch node.(type) {
		case *ast.Link, *ast.Image, *ast.CodeSpan, *ast.AutoLink:
			opaque = true
		}
		if !opaque && node.FirstChild() != nil {
			run = textRuns(node, source, false, run, linkRun)
			if holdsAutolink(node) {
				run = textRuns(node, source, true, run, keepAddressesWhole)
			}
			node = node.FirstChild()
			continue
		}
		for node != parent && node.NextSibling() == nil {
			node = node.Parent()
		}
		if node == parent {
			return
		}
		node = node.NextSibling()
	}
}

func holdsAutolink(container ast.Node) bool {
	for child := container.FirstChild(); child != nil; child = child.NextSibling() {
		if _, isLink := child.(*ast.AutoLink); isLink {
			return true
		}
	}
	return false
}

func textRuns(container ast.Node, source []byte, links bool, run []ast.Node, each func(run []ast.Node, source []byte)) []ast.Node {
	for child := container.FirstChild(); child != nil; {
		run = run[:0]
		for child != nil && inTextRun(child, source, links) {
			run = append(run, child)
			text, isText := child.(*ast.Text)
			child = child.NextSibling()
			if isText && readsAsHardBreak(text, source) {
				break
			}
		}
		if len(run) == 0 {
			child = child.NextSibling()
			continue
		}
		each(run, source)
	}
	return run
}

func inTextRun(node ast.Node, source []byte, links bool) bool {
	switch node := node.(type) {
	case *ast.Text, *ast.String:
		return true
	case *ast.AutoLink:
		return links && literalAutolink(node, source)
	}
	return false
}

func readsAsHardBreak(text *ast.Text, source []byte) bool {
	if !text.HardLineBreak() {
		return false
	}
	_, run, backslash := lineSuffix(text, source)
	return backslash || len(run) >= 2 && !strings.Contains(run, "\t")
}

type textPiece struct {
	node    ast.Node
	start   int
	value   string
	offsets []int32
}

type foundLink struct {
	start, end, after int
	kind              ast.AutoLinkType
	www               bool
}

func linkRun(run []ast.Node, source []byte) {
	holds := false
	for _, node := range run {
		holds = holds || mayHoldAddress(rawValue(node, source))
	}
	if !holds {
		return
	}
	value, pieces := runText(run, source, true)
	var found []foundLink
	from := 0
	for _, url := range findURLs(value) {
		found = findEmails(found, value, from, url.start)
		found = append(found, url)
		found = findEmails(found, value, url.end, url.after)
		from = url.after
	}
	found = findEmails(found, value, from, len(value))
	if len(found) != 0 {
		linkFound(pieces, found, value)
	}
}

func runText(run []ast.Node, source []byte, withOffsets bool) (string, []textPiece) {
	pieces := make([]textPiece, len(run))
	var value strings.Builder
	for index, node := range run {
		piece := textPiece{node: node, start: value.Len()}
		lineEnds := false
		switch node := node.(type) {
		case *ast.Text:
			piece.value, piece.offsets = decodeMarkdown(rawValue(node, source), withOffsets)
			lineEnds = node.SoftLineBreak() || node.HardLineBreak()
		case *ast.AutoLink:
			piece.value, _ = autolinkText(node, source)
		default:
			piece.value = decodeMarkdownText(rawValue(node, source))
		}
		pieces[index] = piece
		value.WriteString(piece.value)
		if lineEnds {
			value.WriteByte('\n')
		}
	}
	return value.String(), pieces
}

func rawValue(node ast.Node, source []byte) []byte {
	if text, ok := node.(*ast.Text); ok {
		return text.Segment.Value(source)
	}
	return node.(*ast.String).Value
}

func mayHoldAddress(raw []byte) bool {
	for at, c := range raw {
		if !addressBytes[c] {
			continue
		}
		switch c {
		case '@', '&':
			return true
		case ':':
			if at+1 == len(raw) || raw[at+1] == '/' || raw[at+1] == '\\' {
				return true
			}
		case 'w', 'W':
			if at+2 < len(raw) && raw[at+1]|0x20 == 'w' && raw[at+2]|0x20 == 'w' {
				return true
			}
		}
	}
	return false
}

func findURLs(value string) []foundLink {
	var found []foundLink
	var domain urlDomain
	for at := 0; at < len(value); {
		start, domainStart := nextURLPattern(value, at)
		if start < 0 {
			break
		}
		at = start + 1
		if !transformPrevious(value, start, false) {
			continue
		}
		end := domain.read(value, domainStart)
		if !domain.correct(value, domainStart) {
			continue
		}
		after := end
		for after < len(value) && strings.IndexByte(" \t\r\n", value[after]) < 0 {
			after++
		}
		if end = splitURL(value, domainStart, after); end == domainStart {
			continue
		}
		found = append(found, foundLink{start: start, end: end, after: after, kind: ast.AutoLinkURL, www: value[start]|0x20 == 'w'})
		at = after
	}
	return found
}

func nextURLPattern(value string, at int) (start, domain int) {
	for ; at < len(value); at++ {
		switch value[at] | 0x20 {
		case 'h':
			for _, protocol := range []string{"https://", "http://"} {
				if end := at + len(protocol); end < len(value) && strings.EqualFold(value[at:end], protocol) && urlWordCharacter(value[end]) {
					return at, end
				}
			}
		case 'w':
			if at+4 <= len(value) && strings.EqualFold(value[at:at+4], "www.") {
				return at, at
			}
		}
	}
	return -1, -1
}

func urlWordCharacter(c byte) bool {
	return c == '.' || emailDomainCharacter(c)
}

type urlDomain struct {
	from, end            int
	lastDot, dotBefore   int
	lastOK, beforeLastOK bool
}

func (d *urlDomain) read(value string, start int) int {
	if start >= d.from && start < d.end {
		return d.end
	}
	d.from, d.end, d.lastDot, d.dotBefore = start, start, -1, -1
	for d.end < len(value) && urlWordCharacter(value[d.end]) {
		if value[d.end] == '.' {
			d.dotBefore, d.lastDot = d.lastDot, d.end
		}
		d.end++
	}
	if d.lastDot >= 0 {
		d.lastOK = domainPart(value[d.lastDot+1 : d.end])
	}
	if d.dotBefore >= 0 {
		d.beforeLastOK = domainPart(value[d.dotBefore+1 : d.lastDot])
	}
	return d.end
}

func (d *urlDomain) correct(value string, start int) bool {
	switch {
	case d.lastDot < start:
		return false
	case d.dotBefore < start:
		return d.lastOK && domainPart(value[start:d.lastDot])
	}
	return d.lastOK && d.beforeLastOK
}

func domainPart(part string) bool {
	if part == "" {
		return true
	}
	if strings.IndexByte(part, '_') >= 0 {
		return false
	}
	for index := range len(part) {
		if isASCIIAlphaNumeric(part[index]) {
			return true
		}
	}
	return false
}

func splitURL(value string, start, after int) int {
	end := after
	for end > start && strings.IndexByte(`!"&'),.:;<>?]}`, value[end-1]) >= 0 {
		end--
	}
	opening, closing := strings.Count(value[start:end], "("), strings.Count(value[start:end], ")")
	for ; opening > closing; closing++ {
		next := strings.IndexByte(value[end:after], ')')
		if next < 0 {
			break
		}
		end += next + 1
	}
	return end
}

func transformPrevious(value string, at int, email bool) bool {
	if at == 0 {
		return true
	}
	char, _ := utf8.DecodeLastRuneInString(value[:at])
	return !(email && char == '/') && transformBoundary(char)
}

func transformBoundary(char rune) bool {
	return excerpt.LiteralEnd(char) || literalPunctuation(char)
}

func findEmails(found []foundLink, value string, from, to int) []foundLink {
	var local emailRun
	for at := from; at < to; at++ {
		if !gfmAtext(value[at]) || at > from && !transformPrevious(value, at, true) {
			continue
		}
		end := local.read(value, at, to)
		if end == 0 || strings.IndexByte("-_0123456789", value[end-1]) >= 0 {
			continue
		}
		found = append(found, foundLink{start: at, end: end, after: end, kind: ast.AutoLinkEmail})
		at = end - 1
	}
	return found
}

type emailRun struct {
	from, end, domainEnd int
}

func (r *emailRun) read(value string, at, to int) int {
	if at >= r.from && at < r.end {
		return r.domainEnd
	}
	r.from, r.end, r.domainEnd = at, at, 0
	for r.end < to && gfmAtext(value[r.end]) {
		r.end++
	}
	if r.end == to || value[r.end] != '@' {
		return 0
	}
	part := func(at int) int {
		for at < to && emailDomainCharacter(value[at]) {
			at++
		}
		return at
	}
	end := part(r.end + 1)
	if end == r.end+1 {
		return 0
	}
	parts := 1
	for end+1 < to && value[end] == '.' {
		next := part(end + 1)
		if next == end+1 {
			break
		}
		end, parts = next, parts+1
	}
	if parts > 1 {
		r.domainEnd = end
	}
	return r.domainEnd
}

func linkFound(pieces []textPiece, found []foundLink, value string) {
	type placed struct {
		first, last *ast.Text
		start, end  int
		label       string
		kind        ast.AutoLinkType
		www         bool
	}
	links := make([]placed, 0, len(found))
	index := 0
	for _, link := range found {
		for index < len(pieces) && pieces[index].start+len(pieces[index].value) <= link.start {
			index++
		}
		first, start, ok := pieces[index].sourceAt(link.start - pieces[index].start)
		last := index
		for pieces[last].start+len(pieces[last].value) < link.end {
			if _, isText := pieces[last].node.(*ast.Text); !isText {
				ok = false
			}
			last++
		}
		lastText, end, endOK := pieces[last].sourceAt(link.end - pieces[last].start)
		if ok && endOK {
			links = append(links, placed{first: first, last: lastText, start: start, end: end, label: value[link.start:link.end], kind: link.kind, www: link.www})
		}
		index = last
	}
	for _, link := range links {
		parent := link.first.Parent()
		if link.start > link.first.Segment.Start || link.first.Segment.Padding != 0 {
			parent.InsertBefore(parent, link.first, ast.NewTextSegment(link.first.Segment.WithStop(link.start)))
			link.first.Segment = text.NewSegment(link.start, link.first.Segment.Stop)
		}
		autolink := bareAutolink(link.kind, link.www, link.start, link.end)
		autolink.SetAttributeString(decodedLabelAttr, link.label)
		parent.InsertBefore(parent, link.first, autolink)
		for node := ast.Node(link.first); node != link.last; {
			next := node.NextSibling()
			parent.RemoveChild(parent, node)
			node = next
		}
		link.last.Segment = text.NewSegment(link.end, link.last.Segment.Stop)
		if link.last.Segment.IsEmpty() && !link.last.SoftLineBreak() && !link.last.HardLineBreak() {
			parent.RemoveChild(parent, link.last)
		}
	}
}

func (piece textPiece) sourceAt(offset int) (*ast.Text, int, bool) {
	text, ok := piece.node.(*ast.Text)
	if !ok {
		return nil, 0, false
	}
	raw := offset
	if piece.offsets != nil {
		raw = int(piece.offsets[offset])
	}
	if raw < 0 {
		return nil, 0, false
	}
	return text, text.Segment.Start + max(0, raw-text.Segment.Padding), true
}
