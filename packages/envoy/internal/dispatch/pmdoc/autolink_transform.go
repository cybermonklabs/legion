package pmdoc

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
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

func linkTextAddresses(parent ast.Node, source []byte, rule bool) (moved bool) {
	var run []ast.Node
	whole := func(run []ast.Node, source []byte) {
		moved = wholeEmailLinks(run, source) || moved
	}
	for node := parent; node != nil; {
		opaque := node != parent && node.Type() == ast.TypeBlock
		switch node.(type) {
		case *ast.Link, *ast.Image, *ast.CodeSpan, *ast.AutoLink:
			opaque = true
		}
		if !opaque && node.FirstChild() != nil {
			run = textRuns(node, source, false, run, linkRun)
			run = textRuns(node, source, true, run, keepAddressesWhole)
			if rule {
				run = textRuns(node, source, true, run, whole)
			}
			node = node.FirstChild()
			continue
		}
		for node != parent && node.NextSibling() == nil {
			node = node.Parent()
		}
		if node == parent {
			return moved
		}
		node = node.NextSibling()
	}
	return moved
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
		piece := runPiece(node, source, withOffsets)
		piece.start = value.Len()
		pieces[index] = piece
		value.WriteString(piece.value)
		if endsLine(node) {
			value.WriteByte('\n')
		}
	}
	return value.String(), pieces
}

func endsLine(node ast.Node) bool {
	text, ok := node.(*ast.Text)
	return ok && (text.SoftLineBreak() || text.HardLineBreak())
}

func runPiece(node ast.Node, source []byte, withOffsets bool) textPiece {
	piece := textPiece{node: node}
	switch node := node.(type) {
	case *ast.Text:
		if node.IsRaw() {
			piece.value = string(rawValue(node, source))
		} else {
			piece.value, piece.offsets = decodeMarkdown(rawValue(node, source), withOffsets)
		}
	case *ast.AutoLink:
		piece.value, _ = autolinkText(node, source)
	default:
		piece.value = decodeMarkdownText(rawValue(node, source))
	}
	return piece
}

func rawValue(node ast.Node, source []byte) []byte {
	if text, ok := node.(*ast.Text); ok {
		return text.Segment.Value(source)
	}
	return node.(*ast.String).Value
}

func mayHoldAddress(raw []byte) bool {
	if bytes.ContainsAny(raw, "@:&") {
		return true
	}
	for at := range len(raw) - 2 {
		if raw[at]|0x20 == 'w' && raw[at+1]|0x20 == 'w' && raw[at+2]|0x20 == 'w' {
			return true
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
	return literalEnd(char) || literalPunctuation(char)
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

func wholeEmailLinks(run []ast.Node, source []byte) (moved bool) {
	for _, node := range run {
		if link, ok := node.(*ast.AutoLink); ok && link.AutoLinkType == ast.AutoLinkEmail {
			moved = wholeEmailLink(link, source) || moved
		}
	}
	return moved
}

func wholeEmailLink(link *ast.AutoLink, source []byte) bool {
	var held [4]textPiece
	pieces, from, length, linked, crossed := held[:0], 0, 0, true, false
walk:
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		var piece textPiece
		through := false
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			if endsLine(node) {
				break walk
			}
			piece = runPiece(node, source, true)
			pieces = append(pieces, piece)
		default:
			if autolink, ok := node.(*ast.AutoLink); ok && literalAutolink(autolink, source) {
				piece = runPiece(autolink, source, false)
				through = !readsOnInto(autolink, piece.value, source) && !writtenExplicitOnly(autolink, piece.value, source)
			}
			if !through {
				if endsInRunCharacter(node, source) {
					return false
				}
				break walk
			}
		}
		value := piece.value
		end := len(value)
		for end > 0 && rfcAtext(value[end-1]) {
			end--
			linked = linked && gfmAtext(value[end])
		}
		length += len(value) - end
		if through {
			crossed = crossed || end < len(value)
		} else {
			from = end
		}
		if end > 0 {
			break
		}
	}
	if length == 0 || linked && crossed {
		return false
	}
	parent := link.Parent()
	if !linked {
		if webAddressReachesInto(link, source) {
			return false
		}
		parent.ReplaceChild(parent, link, unlinkedText(link, source))
		return true
	}
	first := pieces[len(pieces)-1]
	firstText, start, ok := first.sourceAt(from)
	if !ok {
		return false
	}
	label, _ := autolinkText(link, source)
	var whole strings.Builder
	whole.Grow(length + len(label))
	whole.WriteString(first.value[from:])
	for index := len(pieces) - 2; index >= 0; index-- {
		whole.WriteString(pieces[index].value)
		parent.RemoveChild(parent, pieces[index].node)
	}
	whole.WriteString(label)
	if start > firstText.Segment.Start || firstText.Segment.Padding != 0 {
		firstText.Segment = firstText.Segment.WithStop(start)
	} else {
		parent.RemoveChild(parent, firstText)
	}
	moved := bareAutolink(ast.AutoLinkEmail, false, start, link.Pos()+len(link.Label(source)))
	moved.SetAttributeString(decodedLabelAttr, whole.String())
	parent.ReplaceChild(parent, link, moved)
	return true
}

func readsOnInto(link *ast.AutoLink, label string, source []byte) bool {
	email := link.AutoLinkType == ast.AutoLinkEmail
	var joined strings.Builder
	joined.WriteString(label)
follow:
	for node := link.NextSibling(); node != nil && !(email && joined.Len() >= len(label)+2); node = node.NextSibling() {
		from := joined.Len()
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			joined.WriteString(runPiece(node, source, false).value)
			if endsLine(node) {
				joined.WriteByte('\n')
				break follow
			}
		case *ast.AutoLink:
			if !literalAutolink(node, source) {
				break follow
			}
			text, _ := autolinkText(node, source)
			joined.WriteString(text)
		default:
			break follow
		}
		if !email && strings.ContainsAny(joined.String()[from:], " \t\r\n") {
			break
		}
	}
	value := joined.String()
	if email {
		next := value[len(label):]
		return next != "" && (emailDomainCharacter(next[0]) || next[0] == '.' && len(next) > 1 && emailDomainCharacter(next[1]))
	}
	urls := findURLs(value)
	return len(urls) == 0 || urls[0].start != 0 || urls[0].end != len(label)
}

func writtenExplicitOnly(link *ast.AutoLink, label string, source []byte) bool {
	if len(label) >= len("_www.") && strings.EqualFold(label[:len("_www.")], "_www.") {
		return true
	}
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		var value string
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			if endsLine(node) {
				return false
			}
			value = runPiece(node, source, false).value
		case *ast.Link:
			return mailtoHref(string(node.Destination))
		case *ast.AutoLink:
			if literalAutolink(node, source) {
				return false
			}
			_, href := autolinkText(node, source)
			return mailtoHref(href)
		default:
			return false
		}
		for index := range len(value) {
			if !rfcAtext(value[index]) {
				return false
			}
		}
	}
	return false
}

func mailtoHref(href string) bool {
	return len(href) >= len("mailto:") && strings.EqualFold(href[:len("mailto:")], "mailto:")
}

func webAddressReachesInto(link *ast.AutoLink, source []byte) bool {
	var held [4]string
	before := held[:0]
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		_, isText := node.(*ast.Text)
		if _, isString := node.(*ast.String); !isText && !isString || endsLine(node) {
			break
		}
		value := runPiece(node, source, false).value
		if at := strings.LastIndexAny(value, " \t\r\n"); at >= 0 {
			before = append(before, value[at+1:])
			break
		}
		before = append(before, value)
	}
	var joined strings.Builder
	for index := len(before) - 1; index >= 0; index-- {
		joined.WriteString(before[index])
	}
	label, _ := autolinkText(link, source)
	start := joined.Len()
	joined.WriteString(label)
	end := joined.Len()
	for node := link.NextSibling(); node != nil; node = node.NextSibling() {
		_, isText := node.(*ast.Text)
		if _, isString := node.(*ast.String); !isText && !isString {
			break
		}
		value := runPiece(node, source, false).value
		joined.WriteString(value)
		if endsLine(node) || strings.ContainsAny(value, " \t\r\n") {
			break
		}
	}
	return slices.ContainsFunc(findURLs(joined.String()), func(url foundLink) bool {
		return url.start < end && url.end > start
	})
}

func rfcAtext(c byte) bool {
	return gfmAtext(c) || strings.IndexByte("!#$%&'*/=?^`{|}~", c) >= 0
}

func endsInRunCharacter(node ast.Node, source []byte) bool {
	var value []byte
	switch node := node.(type) {
	case *ast.Image:
		return false
	case *ast.Text, *ast.String:
		if endsLine(node) {
			return false
		}
		value := runPiece(node, source, false).value
		return value != "" && rfcAtext(value[len(value)-1])
	case *ast.CodeSpan:
		if last := node.LastChild(); last != nil {
			value = rawValue(last, source)
		}
	case *ast.RawHTML:
		if count := node.Segments.Len(); count != 0 {
			last := node.Segments.At(count - 1)
			value = last.Value(source)
		}
	case *ast.AutoLink:
		label, _ := autolinkText(node, source)
		return label != "" && rfcAtext(label[len(label)-1])
	default:
		last := node.LastChild()
		return last != nil && endsInRunCharacter(last, source)
	}
	return len(value) != 0 && rfcAtext(value[len(value)-1])
}

type EmailLink struct {
	From, To int
	Href     string
	Whole    bool
}

func EmailLinksInText(textblock *Node) []EmailLink {
	if !isTextblock(textblock.Type) || !TextHoldsAt(textblock) {
		return nil
	}
	back, err := ReadBack(&Node{Type: "doc", Children: []*Node{textblock}})
	if err != nil || len(back.Children) != 1 || back.Children[0].Type != textblock.Type {
		return nil
	}
	return emailLinksRead(textblock, back.Children[0])
}

func emailLinksRead(textblock, back *Node) []EmailLink {
	var links []EmailLink
	tree, read := textblock.Children, back.Children
	base := 0
	for t, r := 0, 0; ; {
		tEnd, rEnd := textRunEnd(tree, t), textRunEnd(read, r)
		var length int
		links, length = stretchEmailLinks(links, tree[t:tEnd], read[r:rEnd], base)
		base += length
		if tEnd == len(tree) || rEnd == len(read) || tree[tEnd].Type != read[rEnd].Type {
			break
		}
		base += len(objectReplacement)
		t, r = tEnd+1, rEnd+1
	}
	if len(links) > 0 {
		text := inlineText(tree)
		for index := range links {
			links[index].Whole = links[index].From == 0 || !rfcAtext(text[links[index].From-1])
		}
	}
	return links
}

func stretchEmailLinks(links []EmailLink, tree, read []*Node, base int) ([]EmailLink, int) {
	treeText := stretchText(tree)
	align := alignRun(treeText, stretchText(read))
	eachLinkRun(read, func(start, end int, href string, _ []*Node) {
		if !mailtoHref(href) {
			return
		}
		from, to := align.treeOffset(start), align.treeEnd(end)
		if from >= 0 && to > from && !holdsLinkWithin(tree, from, to) {
			links = append(links, EmailLink{From: base + from, To: base + to, Href: href})
		}
	})
	return links, len(treeText)
}

func holdsLinkWithin(nodes []*Node, from, to int) bool {
	offset := 0
	for _, node := range nodes {
		end := offset + inlineLength(node)
		if end > from && offset < to && linkMarkOf(node) != nil {
			return true
		}
		offset = end
	}
	return false
}

const objectReplacement = "\uFFFC"

func inlineText(nodes []*Node) string {
	var text strings.Builder
	for _, node := range nodes {
		if node.Type == "text" {
			text.WriteString(node.Text)
		} else {
			text.WriteString(objectReplacement)
		}
	}
	return text.String()
}
