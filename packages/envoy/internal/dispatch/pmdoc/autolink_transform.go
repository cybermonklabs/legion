package pmdoc

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// This file is the second of the engine's two readers of bare addresses that linkifyGuard
// describes: mdast-util-gfm-autolink-literal's transform, which links the addresses it finds in
// each run of a block's text nodes, decoded, at the block's close (linkTextAddresses). linkify.go
// holds the first, the tokenizer. Last comes Dispatch's own rule for the email links both made
// (wholeEmailLinks).

// decodedLabelAttr is the attribute holding the decoded text of an autolink the transform made
// (linkTextAddresses) or the rule moved (wholeEmailLinks), which its source spells with escapes
// and references; a tokenizer's autolink shows its source as written.
const decodedLabelAttr = "pmdocDecodedLabel"

// autolinkText is the text an autolink shows and the href it links to: an email's mailto: URL
// (emailHref), and a URL's text, `http://` before a www URL's.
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

// emailHref is the href an email address links to, as the engine links it: its mailto: URL.
func emailHref(address string) string {
	return "mailto:" + address
}

// linkTextAddresses links what mdast-util-gfm-autolink-literal's transform links in parent's
// text: each run of goldmark's text nodes between other nodes, outside a link, an image, a code
// span or an autolink, is one of the engine's text nodes (textRuns, linkRun). Then it puts back as
// text each literal autolink either reader started inside a `dispatch://` address
// (keepAddressesWhole), over each run of those texts and the literal autolinks between them, and,
// where rule is set, holds each email link a reader made there to Dispatch's rule
// (wholeEmailLinks), over the same runs as keepAddressesWhole left them. A block inside parent is
// left to its own CloseBlock, which goldmark calls on every block after its children's: the engine
// searches each text once, and a second search would read the text beside a link it made alone.
// moved reports whether the rule moved or dropped a link.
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

// textRuns calls each with each run of container's children that stand in a run of text
// (inTextRun): its texts and strings, which are one of the engine's text nodes, and with links the
// literal autolinks between them too. A hard break ends a run, as the engine's break node ends its
// text. each may change the run's nodes, never the node after it; run is scratch space, returned
// for reuse.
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

// inTextRun reports whether node stands in a run of text: a text or a string, and with links a
// literal autolink (literalAutolink), never an angle autolink.
func inTextRun(node ast.Node, source []byte, links bool) bool {
	switch node := node.(type) {
	case *ast.Text, *ast.String:
		return true
	case *ast.AutoLink:
		return links && literalAutolink(node, source)
	}
	return false
}

// readsAsHardBreak reports whether text ends in a line break the engine reads as hard: a backslash,
// or two spaces or more and no tab, as parseInlineMarks reads it.
func readsAsHardBreak(text *ast.Text, source []byte) bool {
	if !text.HardLineBreak() {
		return false
	}
	_, run, backslash := lineSuffix(text, source)
	return backslash || len(run) >= 2 && !strings.Contains(run, "\t")
}

// textPiece is one node of a run, the text it shows (runText) starting at start in the run's; a
// text's offsets, where runText was asked for them, map each offset of value, and its end, to the
// offset in the text's raw value (rawValue) it begins at (decodeMarkdown).
type textPiece struct {
	node    ast.Node
	start   int
	value   string
	offsets []int32
}

// foundLink is an address of kind the transform found in a run's decoded text, at [start, end);
// after is where its pattern's match ended, which a URL's trail runs to.
type foundLink struct {
	start, end, after int
	kind              ast.AutoLinkType
	www               bool
}

// linkRun links the addresses the transform finds in the decoded text of run, one of the engine's
// text nodes: its URLs (findURLs), then the emails in the text they leave (findEmails), the text
// around each split where the source decodes to its edges (linkFound).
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

// runText is the text run shows, as the engine's text node or run of text nodes and literal links
// shows it, and each node's piece of it (runPiece), with a line feed after a text a line break
// ends. A text's piece maps its offsets to its raw value's where withOffsets asks for them.
func runText(run []ast.Node, source []byte, withOffsets bool) (string, []textPiece) {
	pieces := make([]textPiece, len(run))
	var value strings.Builder
	for index, node := range run {
		piece := runPiece(node, source, withOffsets)
		piece.start = value.Len()
		pieces[index] = piece
		value.WriteString(piece.value)
		if text, isText := node.(*ast.Text); isText && (text.SoftLineBreak() || text.HardLineBreak()) {
			value.WriteByte('\n')
		}
	}
	return value.String(), pieces
}

// runPiece is node's piece of the text a run shows (runText), its start left at 0: a text
// decoded, and a raw text, a tokenizer's autolink put back as the text it showed (unlinkedText),
// as written, as the tree reads it (parseTextValue) and as it showed linked; a string decoded; an
// autolink's label (autolinkText). A decoded text's piece maps its offsets to its raw value's
// where withOffsets asks for them; a raw text's offsets are its own.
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

// rawValue is node's text as the source spells it: a text's segment, its padding included, or a
// string's value.
func rawValue(node ast.Node, source []byte) []byte {
	if text, ok := node.(*ast.Text); ok {
		return text.Segment.Value(source)
	}
	return node.(*ast.String).Value
}

// mayHoldAddress reports whether raw holds what an address needs once decoded: an `@`, a `:`, a
// `www`, or a character reference, which may spell either.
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

// findURLs is the URLs the transform's URL pattern, `(https?://|www(?=\.))([-.\w]+)([^ \t\r\n]*)`
// in any case, links in value (findUrl): a match after the value's start, whitespace or
// punctuation (transformPrevious), whose domain is a correct one, less its trail (splitURL). A
// refused match is searched again one character after where it began, a taken one after its end.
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

// nextURLPattern is where the URL pattern next matches in value from at, and where its domain
// begins (a www URL's `www` among it), or -1.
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

// urlWordCharacter reports whether c is one of the URL pattern's domain characters, `[-.\w]`.
func urlWordCharacter(c byte) bool {
	return c == '.' || emailDomainCharacter(c)
}

// urlDomain is the run of the URL pattern's domain characters last read, from where a domain began
// in it to its end, with its last two dots and whether the dot-separated parts after each are
// correct: every domain beginning inside the run ends where it does, so a run is read once.
type urlDomain struct {
	from, end            int
	lastDot, dotBefore   int // -1 where there is none
	lastOK, beforeLastOK bool
}

// read reads the run from start, a domain's start, unless the last run read holds it, and returns
// where the run ends.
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

// correct reports whether the domain from start to the run's end is one the transform takes
// (isCorrectDomain): two dot-separated parts or more, neither of its last two holding an
// underscore or lacking a letter or digit, unless it is empty.
func (d *urlDomain) correct(value string, start int) bool {
	switch {
	case d.lastDot < start:
		return false
	case d.dotBefore < start:
		return d.lastOK && domainPart(value[start:d.lastDot])
	}
	return d.lastOK && d.beforeLastOK
}

// domainPart reports whether part is a correct last or next-to-last part of a domain: empty, or
// holding a letter or digit and no underscore.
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

// splitURL is where the URL whose domain begins at start and whose match ends at after ends
// (splitUrl): before its trail, a run of `!"&'),.:;<>?]}` ending it, but through each `)` of the
// trail that closes a `(` the URL left open.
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

// transformPrevious reports whether the transform takes a match at value[at] for what comes
// before it (previous): nothing or a transformBoundary; an email takes no `/` before it either.
func transformPrevious(value string, at int, email bool) bool {
	if at == 0 {
		return true
	}
	char, _ := utf8.DecodeLastRuneInString(value[:at])
	return !(email && char == '/') && transformBoundary(char)
}

// transformBoundary reports whether char is one the transform takes a match after: whitespace, or
// punctuation or a symbol, judged by one UTF-16 code unit, so a character outside the Basic
// Multilingual Plane is neither.
func transformBoundary(char rune) bool {
	return literalEnd(char) || literalPunctuation(char)
}

// findEmails is found with the emails the transform's email pattern,
// `([-.\w+]+)@([-\w]+(?:\.[-\w]+)+)` after the text's start, whitespace, punctuation or a symbol,
// links in value[from:to], one of the text nodes the URLs left (findEmail): its previous character
// no `/`, its domain ending in no `-`, digit or `_`. A refused match is searched again one
// character after where it began. That is remark-gfm's reading and no longer Dispatch's where the
// match starts after a character RFC 5322 allows in a local part: there the match names another
// address than the one written (`agent-hosts@…` read after a `/` links `hosts@…`), so the rule
// that follows both readers moves the link to the start of that run of characters where GFM links
// each of them in a local part, or drops it where it does not, as at the `/` (wholeEmailLinks), as
// the engine does too.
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

// emailRun is the run of local-part characters last read, and the email domain after its `@`:
// every match beginning inside the run reaches the same `@` and domain, so a run is read once.
type emailRun struct {
	from, end, domainEnd int
}

// read is where the email pattern's match beginning at at, inside value[:to], ends, or 0 where it
// does not match: a run of local-part characters to an `@`, then a domain of `[-\w]` parts, two or
// more, separated by single dots.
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

// linkFound replaces the text of pieces, which decode to value, where each link found stands with
// an autolink holding its decoded text, splitting the text nodes around it at the source offsets
// that decode to its edges. A link whose edge falls inside what one escape or character reference
// decodes to, or that would split a string, which no source spells, is left as text.
func linkFound(pieces []textPiece, found []foundLink, value string) {
	type placed struct {
		first, last *ast.Text
		start, end  int // source offsets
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

// sourceAt is the text piece is, and the source offset that decodes to offset in its decoded text,
// or false for a string or an offset inside what one escape or reference decodes to.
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

// wholeEmailLinks holds each email link a reader made from a bare address in run, a run of text
// nodes and the literal autolinks between them (textRuns, literalAutolink), to Dispatch's rule,
// once both readers have linked them and keepAddressesWhole has put back as text each one inside a
// `dispatch://` address (linkTextAddresses), where either reader can start the link inside the
// address the writer wrote (INFRA-4224). The engine applies the same rule in both of its pipelines
// (remarkWholeEmailLinks, packages/proof-editor/src/whole-email-links.ts, after
// remarkKeepAddressesWhole), so the two still agree. The rule reads the run of characters that
// RFC 5322 allows in a local part (rfcAtext) in the text just before the link: the run ends at the
// link's own local part, so with it, it ends at the `@`. The walk back stops at the first
// character outside that set (whitespace, a line break, a letter outside ASCII, any other
// character). A link a reader made from bare text is no markup, so the walk goes on through its
// text as through text, except where that link, written bare, would read on into the character
// after it (readsOnInto): an email link where that character continues its domain,
// a web link where the URL pattern would run on past it. There it ends the run as the writer's
// markup does, and so does any other node: the run continues into the node only when the node's
// text ends in a character of the set (endsInRunCharacter), and then markup or that link splits
// the address, as in `*agent*-hosts@example.com`, `www\.a'b@c.test` or
// `x@y.co&#45;%hosts@example.com`; the run is not one run, and the link stays as the reader made
// it. After code ending in `:`, after `<br>`, after a line break or at the start of the block the
// run starts there. Otherwise, when every character of the run before the link's own text is one
// GFM links in a local part (gfmAtext), the link takes the run, unless the run reaches into a link
// a reader made, when both links stay, since one link never takes another's text
// (`a@b.co+c@d.co`); when one is not, as the `/` of a resource path, the `%` of
// `a.b+c_d%e-f@example.com`, the `&` of `agent&amp;hosts@example.com` or the `/` of
// `alice@example.com/bob-smith@example.com`, the link goes, and its text joins the text around it,
// while a link a reader made that the run reaches into stays. Except: where that run holds such a
// character and a web address that GFM links in the joined text (one starting www., http:// or
// https://) reaches into the address, the email link stays as the reader made it, and no
// web-address link is made (webAddressReachesInto): `q/&#45;www.a.bhosts@example.com` keeps its
// link to `www.a.bhosts@example.com`, since both readers link the web address in
// `q/-www.a.bhosts@example.com`, however its dots are spelled. A second exception, because the
// renderer cannot write that earlier link bare there: where the earlier link the reader made stands
// next to an email link the writer wrote (`[…](mailto:…)` or `<…@…>`), or its text starts `_www.`,
// the email link stays as the reader made it (writtenExplicitOnly): the earlier link ends the run
// as the writer's markup does. With no run before the link nothing changes:
// `xé-agent@example.com` keeps `-agent@example.com`, since `é` ends the walk. A link the writer
// wrote, `[…](mailto:…)`, `[…][label]` or `<…>`, is never changed. The text just before a link is
// the engine's one text node there: the text and string nodes before it, back to another node or
// to a text a hard break ends (textRuns), each read as runText reads it (runPiece), so a character
// reference or an escape in the run counts as its character and a raw text as it is written. A
// run's links are read in order, so the text a link that went has joined is the text before the
// next one. moved reports whether the rule moved or dropped a link, without which the base's
// reading (baseEmailsKey) is the block's as it stands.
func wholeEmailLinks(run []ast.Node, source []byte) (moved bool) {
	for _, node := range run {
		if link, ok := node.(*ast.AutoLink); ok && link.AutoLinkType == ast.AutoLinkEmail {
			moved = wholeEmailLink(link, source) || moved
		}
	}
	return moved
}

// wholeEmailLink holds link, an email autolink a reader made from a bare address, to the rule
// (wholeEmailLinks). A link that goes leaves the text it showed between the nodes around it
// (unlinkedText), which the tree reads as one text with the texts there. A moved link spans the
// source from the run's first character and shows the run's text before its own
// (decodedLabelAttr), and the text nodes before it lose the run. A run that starts in a string,
// which no source spells, leaves the link as it is, as linkFound leaves such an address text. No
// run starts inside what one character reference decodes to, since none decodes to a character of
// the run after one that is none. It reports whether the link moved or went.
func wholeEmailLink(link *ast.AutoLink, source []byte) bool {
	// The text pieces the run lies in, from the link back, and where it starts in the last of
	// them; the run's length, whether GFM links each of its characters in a local part, and
	// whether it reaches into a link a reader made.
	var held [4]textPiece
	pieces, from, length, linked, crossed := held[:0], 0, 0, true, false
walk:
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		var piece textPiece
		// through is whether node is a link a reader made that the walk reads through, whose text
		// is then the piece's.
		through := false
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			if text, ok := node.(*ast.Text); ok && (text.SoftLineBreak() || text.HardLineBreak()) {
				// A line break holds no text, so the run starts at the start of the line, as the
				// engine's break node or the line ending its text holds ends it.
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
					// Markup, or a link a reader made that would read on into the text after it or
					// that the renderer writes explicit only, splits the address: the link stays as
					// the reader made it.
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

// readsOnInto reports whether link, an autolink a reader made from bare text whose text is label,
// would read on into the text after it were it written bare, so that it ends an email's run as the
// writer's markup does (wholeEmailLinks): an email link where the character after it continues
// the email pattern's domain, a `-`, `_`, letter or digit, or a `.` before one; a web link where
// the transform's URL pattern (findURLs), searched over its text and the text after it, links no
// address that starts and ends where the link does. The text after it is the text and string
// nodes, as runText reads them (runPiece), and the text of the links a reader made, up to another
// node or through the text that ends its line, and no further than the answer reads: for an email,
// two characters past it; for a web link, through the first node whose text holds a space, a tab
// or a line ending, which no URL holds, so a URL found from the link's start ends before it.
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
			if text, ok := node.(*ast.Text); ok && (text.SoftLineBreak() || text.HardLineBreak()) {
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

// writtenExplicitOnly reports whether link, an autolink a reader made from bare text whose text is
// label, is one the renderer cannot write bare, so that it ends an email's run as the writer's
// markup does (wholeEmailLinks), decided from the tree: it stands next to an email link the writer
// wrote, the node before it, past text and string nodes made only of a run's characters (rfcAtext)
// on its line, being a link or an autolink the writer wrote whose href is a mailto: URL; or its
// text starts `_` and goes on `www.`, in any case. Beside the writer's email link the renderer
// writes both explicit or both bare, and either reads back otherwise; and it escapes the `_`,
// after which both readers read the text from `www.` as a web address.
func writtenExplicitOnly(link *ast.AutoLink, label string, source []byte) bool {
	if len(label) >= len("_www.") && strings.EqualFold(label[:len("_www.")], "_www.") {
		return true
	}
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		var value string
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			if text, ok := node.(*ast.Text); ok && (text.SoftLineBreak() || text.HardLineBreak()) {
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

// mailtoHref reports whether href is a mailto: URL, its scheme in any case.
func mailtoHref(href string) bool {
	return len(href) >= len("mailto:") && strings.EqualFold(href[:len("mailto:")], "mailto:")
}

// webAddressReachesInto reports whether the text link would join if it went holds a web address
// the transform links (findURLs) that reaches into link's text, so that the link stays
// (wholeEmailLinks): a fresh read of that text would link the web address, which no spelling of
// it stops, since both readers search the decoded text. The joined text is the engine's one text
// node there on link's line: the text and string nodes before link, as runText reads them
// (runPiece), back to another node or to a text that ends the line before, link's own text, and
// those after it, up to another node or through the text that ends its line. A web address does
// not run over a line's end, and after one it starts as at the text's start.
func webAddressReachesInto(link *ast.AutoLink, source []byte) bool {
	first := ast.Node(link)
	for node := link.PreviousSibling(); node != nil; node = node.PreviousSibling() {
		text, isText := node.(*ast.Text)
		if _, isString := node.(*ast.String); !isText && !isString || isText && (text.SoftLineBreak() || text.HardLineBreak()) {
			break
		}
		first = node
	}
	var joined strings.Builder
	start, end := 0, 0
join:
	for node := first; node != nil; node = node.NextSibling() {
		switch node := node.(type) {
		case *ast.Text, *ast.String:
			joined.WriteString(runPiece(node, source, false).value)
			if text, ok := node.(*ast.Text); ok && (text.SoftLineBreak() || text.HardLineBreak()) {
				break join
			}
		default:
			if node != ast.Node(link) {
				break join
			}
			label, _ := autolinkText(link, source)
			start = joined.Len()
			joined.WriteString(label)
			end = joined.Len()
		}
	}
	return slices.ContainsFunc(findURLs(joined.String()), func(url foundLink) bool {
		return url.start < end && url.end > start
	})
}

// rfcAtext reports whether c is a character RFC 5322 allows in an email's local part: its atext,
// an ASCII letter or digit, a backtick or one of `!#$%&'*+-/=?^_{|}~`, or `.` (wholeEmailLinks).
func rfcAtext(c byte) bool {
	return gfmAtext(c) || strings.IndexByte("!#$%&'*/=?^`{|}~", c) >= 0
}

// endsInRunCharacter reports whether the text node shows ends in a character of an email's run
// (rfcAtext), as the engine reads the node beside a run (wholeEmailLinks): a text's or a string's
// value as runText reads it (runPiece), a code span's children, raw HTML's segments and an
// autolink's label end in their own last character, and a node holding inline children
// (emphasis, a link, strikethrough) in its last child's. An image holds no text a reader sees
// beside the address, and neither does a node with no children, as a footnote reference.
func endsInRunCharacter(node ast.Node, source []byte) bool {
	var value []byte
	switch node := node.(type) {
	case *ast.Image:
		return false
	case *ast.Text, *ast.String:
		if text, ok := node.(*ast.Text); ok && (text.SoftLineBreak() || text.HardLineBreak()) {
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

// EmailLink is an email link R1's rule makes in a textblock's text where the textblock holds no
// link (EmailLinksInText): its text runs from From to To, byte offsets into the textblock's inline
// text (inlineText), and Href is its mailto: URL. Whole reports whether it links the whole run of
// the address that holds it, as R1 reads the run: no character of an email's run (rfcAtext) stands
// right before it in the textblock's text, whatever node or mark holds that character, so the run
// of local-part characters that ends at its `@` starts where the link does. The browser editor
// links such a run itself once the person ends it, so the live repair adds no link there
// (fallBackLive). A link that is not whole is one the rule keeps as a reader made it on part of a
// run that markup or another link splits, as on `smith@example.com` after the explicit link of
// `b-_www.@example.com./bob-smith@example.com`, or on `-hosts@example.com` after `*agent*`, which
// the live repair still adds.
type EmailLink struct {
	From, To int
	Href     string
	Whole    bool
}

// EmailLinksInText is the email links R1's rule, its two exceptions included, makes in
// textblock's text outside textblock's own links, reading the block as Go reads the room's
// rendering: the renderer writes textblock, each of its link marks a link the writer wrote, and
// the reader reads that back, its transform holding each email link a reader made to the rule over
// #3125's runs of text (linkTextAddresses, textRuns, runText, wholeEmailLinks). The rendering
// writes the textblock's marks, so a mark's boundary inside an address keeps the base's reading
// (`*agent*-hosts@example.com`), while a mark no rendering writes, a comment's anchor, splits no
// address. A room holds decoded text, which the renderer spells in its own way, so a character
// reference or an escape the writer used is not read here. Its offsets index the textblock's
// inline text (inlineText); an email link the reading places otherwise than the textblock's text,
// where that reads back otherwise, is left out (emailLinksRead). It is nil for a textblock whose
// text holds no `@` and for one whose rendering reads back as no textblock. The browser editor's
// engine reads a person's transaction by the same rule (emailLinksInText,
// packages/proof-editor/src/whole-email-links.ts), and TestLinkifyReadsWhatTheEngineReads holds
// the two to the same rows.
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

// emailLinksRead is EmailLinksInText of textblock, whose rendering, written with the rest of its
// document, reads back as back: each email link back holds on text textblock holds with no link.
// The two are read stretch by stretch, each stretch of text nodes taken with the stretch of
// back's between the same inline nodes and its text placed against back's (alignRun), and none
// is read past a stretch where the two hold other inline nodes.
func emailLinksRead(textblock, back *Node) []EmailLink {
	var links []EmailLink
	tree, read := textblock.Children, back.Children
	base := 0
	for t, r := 0, 0; ; {
		tEnd, rEnd := textRunEnd(tree, t), textRunEnd(read, r)
		links = stretchEmailLinks(links, tree[t:tEnd], read[r:rEnd], base)
		base += len(stretchText(tree[t:tEnd]))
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

// stretchEmailLinks adds to links each email link read, a stretch of text nodes of a textblock's
// read-back, holds on text tree, the textblock's stretch there, holds with no link, at base in the
// textblock's inline text. A link with an end inside the middle of the two texts (runAlignment),
// which no offset of the tree's maps to, is left out.
func stretchEmailLinks(links []EmailLink, tree, read []*Node, base int) []EmailLink {
	treeText := stretchText(tree)
	align := alignRun(treeText, stretchText(read))
	start := 0
	for index := 0; index < len(read); {
		link := linkOf(read[index])
		end, next := start+len(read[index].Text), index+1
		for link != nil && next < len(read) && sameLink(link, linkOf(read[next])) {
			end += len(read[next].Text)
			next++
		}
		if isEmailLink(link) {
			from, to := align.treeOffset(start), align.treeEnd(end)
			if from >= 0 && to > from && !holdsLinkWithin(tree, from, to) {
				href, _ := link.Attrs["href"].(string)
				links = append(links, EmailLink{From: base + from, To: base + to, Href: href})
			}
		}
		start, index = end, next
	}
	return links
}

// holdsLinkWithin reports whether a node of nodes, a textblock's inline nodes or a stretch of its
// text nodes, holds a link over any of their inline text (inlineText) from from to to.
func holdsLinkWithin(nodes []*Node, from, to int) bool {
	offset := 0
	for _, node := range nodes {
		end := offset + inlineLength(node)
		if end > from && offset < to && linkOf(node) != nil {
			return true
		}
		offset = end
	}
	return false
}

// objectReplacement stands for an inline node that is no text in a textblock's inline text
// (inlineText): U+FFFC, a character no address holds.
const objectReplacement = "\uFFFC"

// inlineText is the text of nodes, a textblock's inline nodes: each text node's text, and for
// each node that is no text objectReplacement.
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
