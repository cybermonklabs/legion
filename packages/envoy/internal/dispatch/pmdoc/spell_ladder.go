package pmdoc

import (
	"iter"
	"slices"
	"strings"

	"github.com/yuin/goldmark/parser"
)

type rung uint8

const (
	rungAsWritten rung = iota
	rungReferences
	rungDelimiter
	rungHeadingForm
	rungNearest
	rungFallback
	rungRemoval
	rungSpace
)

type sourceRungs struct {
	code, title rung
}

type ladderKind uint8

const (
	ladderLinkTitle ladderKind = iota
	ladderImageTitle
	ladderCode
	ladderHTML
	ladderLanguage
	ladderFrontmatter
)

func (k ladderKind) writer() string {
	switch k {
	case ladderLinkTitle, ladderImageTitle:
		return WriterTitle
	case ladderCode:
		return WriterCode
	case ladderHTML:
		return WriterHTML
	case ladderLanguage:
		return WriterLanguage
	}
	return WriterFrontmatter
}

func (k ladderKind) fallbackShape() string {
	switch k {
	case ladderLinkTitle, ladderImageTitle, ladderCode:
		return "line-break"
	case ladderLanguage:
		return "escaped-character"
	}
	return "paragraph-text"
}

type ladderNode struct {
	kind                ladderKind
	blockID             string
	path                []int
	from, to            int
	written, spelled    []*Node
	texts               []string
	returns             bool
	nearest             []string
	delimiter           string
	ladder              []rung
	at                  int
	first               int
	bound, cutWhenBound bool
	untried             bool
	trimmed             bool
	upper               int
}

func (n *ladderNode) startAt(r rung) {
	if at := slices.Index(n.ladder, r); at > 0 {
		n.at, n.first = at, at
	}
}

func startShared(nodes []*ladderNode) {
	starts := map[string]rung{}
	shared := map[string]bool{}
	for _, n := range nodes {
		for _, key := range n.rungKeys() {
			if at, seen := starts[key]; seen && at != n.rung() {
				shared[key] = true
			}
			starts[key] = n.rung()
		}
	}
	if len(shared) == 0 {
		return
	}
	for _, n := range nodes {
		if n.first > 0 && slices.ContainsFunc(n.rungKeys(), func(key string) bool { return shared[key] }) {
			n.at, n.first = 0, 0
		}
	}
}

func (n *ladderNode) rungKeys() []string {
	var keys []string
	switch {
	case n.untried:
	case n.kind == ladderLinkTitle || n.kind == ladderImageTitle:
		for title := range n.keyedTitles() {
			keys = append(keys, `"`+title)
		}
	case n.kind == ladderCode:
		keys = append(keys, "`"+n.codeKey(false))
	}
	return keys
}

func (n *ladderNode) keyedTitles() iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, title := range n.titles() {
			if title != "" && !yield(title) {
				return
			}
		}
	}
}

func (n *ladderNode) startUntried(untried bool) {
	if n.untried = untried; untried {
		n.at = slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest })
	}
}

func oneHTMLConstruct(value string, u *spellBudget) bool {
	if !u.judges() {
		return false
	}
	spellScanWork.Add(2 * uint64(len(value)))
	if strings.ContainsAny(value, "\r\x00") {
		return true
	}
	source := "x " + value
	spellCopyWork.Add(uint64(len(source)))
	nodes, err := readInline(source, inlineMarkdown.run, withSpelling(parser.NewContext(), u), nil)
	return err != nil || len(nodes) == 2 && nodes[1].Type == "html" && attrsOf[HTMLAttrs](nodes[1].Attrs.Core).Value.Value() == value
}

type breakLinePlace int

const (
	offBreakLine breakLinePlace = iota
	onBreakLine
	eitherBreakLine
)

func holdsUnkeptLine(text string, code bool, place breakLinePlace, context blockContext) bool {
	lines := strings.Split(LineFeeds(text), "\n")
	spellScanWork.Add(uint64(2 * len(text)))
	if len(lines) < 2 {
		return false
	}
	later := lines[1 : len(lines)-1 : len(lines)-1]
	if code {
		closer := "`"
		if inlineCodePadding(text) {
			closer = " `"
		}
		later = append(later, lines[len(lines)-1]+closer)
	}
	lazy := context.inList || context.inQuote || context.inFootnote
	unkeptOff := func(line string) bool {
		for _, before := range []string{"x", "x|x"} {
			if codeLineReadsOn(func() string { return before }, line, context) ||
				lazy && codeLineReadsOn(func() string { return "> " + before }, line, context) {
				return false
			}
		}
		return true
	}
	unkeptOn := func(line string) bool {
		trimmed := strings.Trim(line, " \t")
		_, refused := browserLineReason(trimmed)
		return trimmed == "" || paragraphTypedOpening.MatchString(trimmed) || refused && !context.inQuote
	}
	switch {
	case code || place == offBreakLine:
		return slices.ContainsFunc(later, unkeptOff)
	case place == onBreakLine:
		return slices.ContainsFunc(later, unkeptOn)
	}
	return slices.ContainsFunc(later, unkeptOn) && slices.ContainsFunc(later, unkeptOff)
}

func (n *ladderNode) rung() rung { return n.ladder[n.at] }

func (n *ladderNode) faithful() bool { return n.rung() < rungNearest }

func (n *ladderNode) removal() int {
	if index := slices.Index(n.ladder, rungRemoval); index >= 0 {
		return index
	}
	return len(n.ladder) - 1
}

func (n *ladderNode) shapes() []string {
	switch {
	case n.removes() && n.trimmed:
		return []string{"removed", "whitespace"}
	case n.removes() || n.rung() == rungSpace:
		return []string{"removed"}
	case n.rung() == rungFallback:
		return []string{n.kind.fallbackShape()}
	case n.rung() == rungNearest:
		return n.nearest
	}
	if n.returns {
		return []string{"carriage-return"}
	}
	return nil
}

func (n *ladderNode) nearestLossy() int {
	return slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest })
}

func (n *ladderNode) fallback() int {
	if index := slices.Index(n.ladder, rungFallback); index >= 0 {
		return index
	}
	return slices.Index(n.ladder, rungRemoval)
}

func (n *ladderNode) movesToFallback() bool { return n.at < n.fallback() }

func (n *ladderNode) toFallback() bool {
	moves := n.movesToFallback()
	if moves {
		n.at = n.fallback()
	}
	return moves
}

func (n *ladderNode) movesPastFallback() bool {
	fallback := n.fallback()
	return fallback >= 0 && n.at >= fallback && n.at < len(n.ladder)-1
}

func (n *ladderNode) removes() bool {
	return n.rung() == rungRemoval || n.kind == ladderHTML && n.rung() == rungFallback && plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value()) == ""
}

func (n *ladderNode) bytesAt(at int) string {
	held := n.at
	n.at = at
	defer func() { n.at = held }()
	if n.removes() {
		return ""
	}
	switch r := n.rung(); {
	case r == rungSpace:
		return " "
	case n.kind == ladderHTML:
		switch r {
		case rungNearest:
			if node := n.spelled[0]; node.Type != "html" {
				return node.Text
			}
			return attrsOf[HTMLAttrs](n.spelled[0].Attrs.Core).Value.Value()
		case rungFallback:
			return plainText(attrsOf[HTMLAttrs](n.written[0].Attrs.Core).Value.Value())
		}
		return attrsOf[HTMLAttrs](n.asRead(n.written[0]).Attrs.Core).Value.Value()
	case n.kind == ladderCode:
		var text strings.Builder
		for offset, node := range n.spelled {
			switch r {
			case rungNearest:
				text.WriteString(node.Text)
			case rungFallback:
				text.WriteString(lineBreaksAsSpaces(n.texts[offset]))
			default:
				text.WriteString(n.texts[offset])
			}
		}
		delimiter := n.delimiter
		if r != rungDelimiter {
			delimiter = strings.Repeat("`", longestRun(text.String(), '`')+1)
			spellScanWork.Add(uint64(text.Len()))
			spellCopyWork.Add(uint64(len(delimiter)))
		}
		spellCopyWork.Add(uint64(2*len(delimiter) + 2*text.Len()))
		return delimiter + text.String() + delimiter
	case n.kind == ladderLinkTitle:
		link, _ := titledLinkBreak(n.written[0])
		attrs := attrsOf[LinkAttrs](link.Attrs.Core)
		var label strings.Builder
		for _, node := range n.written {
			label.WriteString(node.Text)
		}
		spellCopyWork.Add(uint64(label.Len()))
		written := "[" + label.String() + "](" + attrs.Href.Value() + n.titleAt(attrs.Title.Value()) + ")"
		spellCopyWork.Add(uint64(len(written)))
		return written
	case n.kind == ladderImageTitle:
		image := attrsOf[ImageAttrs](n.written[0].Attrs.Core)
		written := "![" + image.Alt.Value() + "](" + image.Src.Value() + n.titleAt(image.Title.Value()) + ")"
		spellCopyWork.Add(uint64(len(written)))
		if image.Link.Value() != "" {
			written = "[" + written + "](" + image.Link.Value() + n.titleAt(image.LinkTitle.Value()) + ")"
			spellCopyWork.Add(uint64(len(written)))
		}
		return written
	}
	return ""
}

func (n *ladderNode) titleAt(title string) string {
	switch r := n.rung(); {
	case title == "" || r >= rungRemoval:
		return ""
	case r == rungReferences:
		spellScanWork.Add(uint64(len(title)))
		title = strings.NewReplacer("\n", "&#10;", "\r", "&#13;").Replace(title)
		spellCopyWork.Add(uint64(len(title)))
	case r >= rungFallback:
		title = lineBreaksAsSpaces(title)
	}
	spellCopyWork.Add(uint64(len(title) + len(` ""`)))
	return ` "` + title + `"`
}

func (n *ladderNode) savedBy(at int) int {
	return len(n.bytesAt(n.at)) - len(n.bytesAt(at))
}

func (n *ladderNode) titles() []string {
	if n.kind == ladderLinkTitle {
		link, _ := titledLinkBreak(n.written[0])
		return []string{attrsOf[LinkAttrs](link.Attrs.Core).Title.Value()}
	}
	image := attrsOf[ImageAttrs](n.written[0].Attrs.Core)
	return []string{image.Title.Value(), image.LinkTitle.Value()}
}

func (n *ladderNode) codeKey(asGiven bool) string {
	if !asGiven {
		text := strings.Join(n.texts, "")
		spellCopyWork.Add(uint64(len(text)))
		return text
	}
	var text strings.Builder
	for _, node := range n.written {
		text.WriteString(node.Text)
	}
	spellCopyWork.Add(uint64(text.Len()))
	return text.String()
}

func ladderNodes(spelled *Node, w *spellWalk) []*ladderNode {
	var nodes []*ladderNode
	writtenOf := func(node *Node) *Node {
		if written := w.origin[node]; written != nil {
			return written
		}
		return node
	}
	var visit func(node *Node, path []int, blockID string, prefix int, context blockContext)
	visit = func(node *Node, path []int, blockID string, prefix int, context blockContext) {
		if id := node.ID(); id != "" {
			blockID = id
		}
		at := slices.Clone(path)
		switch node.Type {
		case "frontmatter":
			nodes = append(nodes, frontmatterLadder(writtenOf(node), node, at, blockID, w))
			return
		case "code_block":
			if written := writtenOf(node); written.Type == "frontmatter" {
				nodes = append(nodes, frontmatterLadder(written, node, at, blockID, w))
			} else if languageCandidate(attrsOf[CodeBlockAttrs](node.Attrs.Core).Language.Value()) {
				nodes = append(nodes, languageLadder(node, at, blockID))
			}
			return
		case "paragraph", "heading":
			nodes = append(nodes, inlineLadders(node, at, blockID, prefix, context, writtenOf, w)...)
			return
		case "blockquote":
			prefix += len("> ")
		case "list_item":
			prefix += len("999999999. ")
		case "footnote_definition":
			prefix += len(definitionIndent)
		}
		context = context.within(node)
		for index, child := range node.Children {
			visit(child, append(at, index), blockID, prefix, context)
		}
	}
	visit(spelled, nil, "", 0, blockContext{spelling: w.spelling})
	return nodes
}

func frontmatterLadder(written, spelled *Node, path []int, blockID string, w *spellWalk) *ladderNode {
	text := literalText(written)
	n := &ladderNode{kind: ladderFrontmatter, blockID: blockID, path: path, from: -1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(text), nearest: w.shapes[spelled], upper: len(text) + len("```\n\n```")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	if len(path) == 0 {
		n.ladder = append(n.ladder, rungRemoval)
	}
	return n
}

func languageLadder(block *Node, path []int, blockID string) *ladderNode {
	language := attrsOf[CodeBlockAttrs](block.Attrs.Core).Language.Value()
	n := &ladderNode{kind: ladderLanguage, blockID: blockID, path: path, from: -1, written: []*Node{block}, spelled: []*Node{block},
		upper: 5*len(language) + 2*len(codeBlockFence(block))}
	n.ladder = []rung{rungAsWritten}
	if attrsOf[CodeBlockAttrs](languageFallback(block).Attrs.Core).Language.Value() != language {
		n.ladder = append(n.ladder, rungFallback)
	}
	n.ladder = append(n.ladder, rungRemoval)
	return n
}

func inlineLadders(textblock *Node, path []int, blockID string, prefix int, context blockContext, writtenOf func(*Node) *Node, w *spellWalk) []*ladderNode {
	children := textblock.Children
	var nodes []*ladderNode
	plain := func(index int) bool {
		return index >= 0 && index < len(children) && children[index].Type == "text" && !isCodeText(children[index])
	}
	add := func(n *ladderNode, join bool) {
		n.blockID, n.path = blockID, path
		n.ladder = append(n.ladder, rungRemoval)
		if join && plain(n.from-1) && plain(n.to) {
			n.ladder = append(n.ladder, rungSpace)
		}
		nodes = append(nodes, n)
	}
	places := make([]breakLinePlace, len(children))
	if !context.inTable && (textblock.Type == "paragraph" || HeadingLevel(textblock) <= 2) {
		plainLineEnd := func(node *Node) bool {
			return node.Type == "text" && !isCodeText(node) && writtenOf(node).Type == "text" && writtenLineEnd(node)
		}
		walkBreakLines(children, plainLineEnd, func(index int, open bool) {
			if open {
				places[index] = eitherBreakLine
			}
		})
		walkBreakLines(children, func(node *Node) bool { return writtenLineEnd(writtenOf(node)) }, func(index int, open bool) {
			if open {
				places[index] = onBreakLine
			}
		})
	}
	for index, node := range children {
		written := writtenOf(node)
		switch node.Type {
		case "image":
			image := attrsOf[ImageAttrs](node.Attrs.Core)
			title, linkTitle := image.Title.Value(), image.LinkTitle.Value()
			switch {
			case holdsLineBreak(title) || holdsLineBreak(linkTitle):
				n := &ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title) + titleUpper(linkTitle)}
				n.startAt(node.source.title)
				add(n, false)
			case unlinkedTitle(image):
				add(&ladderNode{kind: ladderImageTitle, from: index, to: index + 1, written: []*Node{node}, spelled: []*Node{node},
					ladder: []rung{rungAsWritten}, upper: len(linkTitle) + len(` ""`)}, false)
			}
		case "html":
			add(htmlLadder(written, node, index, prefix, places[index], context, w), true)
		case "text":
			if written != node && written.Type == "html" {
				add(htmlLadder(written, node, index, prefix, places[index], context, w), true)
			}
		}
		if node.Type != "text" {
			continue
		}
		if link, titled := titledLinkBreak(node); titled && (index == 0 || !sameLinkTitle(children[index-1], link)) {
			end := index + 1
			for end < len(children) && sameLinkTitle(children[end], link) {
				end++
			}
			title := attrsOf[LinkAttrs](link.Attrs.Core).Title.Value()
			n := &ladderNode{kind: ladderLinkTitle, from: index, to: end, written: children[index:end:end], spelled: children[index:end:end],
				ladder: []rung{rungAsWritten, rungReferences, rungFallback}, upper: titleUpper(title)}
			n.startAt(node.source.title)
			add(n, false)
		}
		if isCodeText(node) && (index == 0 || !isCodeText(children[index-1])) {
			if n := codeLadder(textblock, index, prefix, context, writtenOf, w); n != nil {
				add(n, true)
			}
		}
	}
	slices.SortStableFunc(nodes, func(left, right *ladderNode) int { return left.from - right.from })
	return nodes
}

func htmlLadder(written, spelled *Node, index, prefix int, place breakLinePlace, context blockContext, w *spellWalk) *ladderNode {
	value := attrsOf[HTMLAttrs](written.Attrs.Core).Value.Value()
	spellScanWork.Add(uint64(len(value)))
	n := &ladderNode{kind: ladderHTML, from: index, to: index + 1, written: []*Node{written}, spelled: []*Node{spelled},
		returns: HoldsALoneCR(value), nearest: w.shapes[spelled], upper: 5*len(value) + (prefix+2)*strings.Count(value, "\n")}
	n.ladder = []rung{rungAsWritten}
	if spelled != written {
		n.ladder = append(n.ladder, rungNearest)
	}
	n.ladder = append(n.ladder, rungFallback)
	n.startUntried(spelled != written && (holdsUnkeptLine(value, false, place, context) || !oneHTMLConstruct(value, context.spelling)))
	return n
}

func codeLadder(textblock *Node, index, prefix int, context blockContext, writtenOf func(*Node) *Node, w *spellWalk) *ladderNode {
	children := textblock.Children
	end := index
	for end < len(children) && isCodeText(children[end]) {
		end++
	}
	written := make([]*Node, 0, end-index)
	var nearest []string
	breaks := 0
	for _, node := range children[index:end] {
		original := writtenOf(node)
		if original != node && nearest == nil {
			nearest = w.shapes[node]
		}
		written = append(written, original)
		breaks += strings.Count(original.Text, "\n") + strings.Count(original.Text, "\r")
		spellScanWork.Add(2 * uint64(len(original.Text)))
	}
	span := codeSpans(written)[0]
	text := strings.Join(span.texts, "")
	spellCopyWork.Add(uint64(len(text)))
	if breaks == 0 && longestRun(text, '`') < 2 {
		return nil
	}
	n := &ladderNode{kind: ladderCode, from: index, to: end, written: written, spelled: children[index:end:end], texts: span.texts,
		returns: span.returns, nearest: nearest, upper: (prefix+1)*breaks + len("\n===")}
	n.ladder = []rung{rungAsWritten}
	if n.delimiter = shortDelimiter(text, nil); n.delimiter != "" {
		n.ladder = append(n.ladder, rungDelimiter)
	}
	if textblock.Type == "heading" && HeadingLevel(textblock) <= 2 && !holdsHardBreak(children) && !holdsTitleLineBreak(children) {
		feeds := false
		for _, node := range children {
			feeds = feeds || isCodeText(node) && holdsLineBreak(writtenOf(node).Text)
		}
		if !feeds {
			n.ladder = append(n.ladder, rungHeadingForm)
		}
	}
	for at, node := range children[index:end] {
		if node.Text != span.texts[at] {
			n.ladder = append(n.ladder, rungNearest)
			break
		}
	}
	if breaks > 0 {
		n.ladder = append(n.ladder, rungFallback)
	}
	if len(written) == 1 {
		n.startAt(written[0].source.code)
	}
	n.startUntried(holdsUnkeptLine(text, true, offBreakLine, context))
	return n
}

func codeSourceRung(text string, fence int, setext bool, tally *parseTally) rung {
	switch {
	case fence == longestRun(text, '`')+1:
		if setext {
			return rungHeadingForm
		}
	case fence == 1 || fence == 2:
		if fence == len(shortDelimiter(text, tally)) {
			return rungDelimiter
		}
	}
	return rungAsWritten
}

func shortDelimiter(text string, tally *parseTally) string {
	if longestRun(text, '`') < 2 {
		return ""
	}
	runs := map[int]bool{}
	scanned := len(text)
	for index := 0; index < len(text); {
		if text[index] != '`' {
			index++
			continue
		}
		end := index
		for end < len(text) && text[end] == '`' {
			end++
		}
		scanned += min(end+1, len(text)) - index
		runs[end-index] = true
		index = end
	}
	spellScanWork.Add(uint64(scanned))
	tally.spellScan(uint64(scanned))
	for _, size := range []int{1, 2} {
		if !runs[size] {
			spellCopyWork.Add(uint64(size))
			tally.spellCopy(uint64(size))
			return strings.Repeat("`", size)
		}
	}
	return ""
}

func titledLinkBreak(node *Node) (Mark, bool) {
	mark, _, titled := linkTitled(node, holdsLineBreak)
	return mark, titled
}

func linkTitled(node *Node, holds func(title string) bool) (Mark, int, bool) {
	read := 0
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			title := attrsOf[LinkAttrs](mark.Attrs.Core).Title.Value()
			if read += len(title); holds(title) {
				return mark, read, true
			}
		}
	}
	return Mark{}, read, false
}

func literalText(block *Node) string {
	var text strings.Builder
	for _, child := range block.Children {
		text.WriteString(child.Text)
	}
	spellCopyWork.Add(uint64(text.Len()))
	return text.String()
}
