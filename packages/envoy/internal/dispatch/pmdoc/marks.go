package pmdoc

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/yuin/goldmark/util"
)

func markAttributeKey(mark Mark) string {
	if !anchorMarkTypes[mark.Type] {
		return mark.Type
	}
	canonical, _ := json.Marshal(tokenMark{Type: mark.Type, Attrs: canonicalAttrs(mark.Attrs.asMap(mark.Type, false))})
	digest := sha256.Sum256(canonical)
	return mark.Type + "--" + base64.StdEncoding.EncodeToString(digest[:6])
}

func containsMark(marks []Mark, markType string) bool {
	for _, mark := range marks {
		if mark.Type == markType {
			return true
		}
	}
	return false
}

func withoutMark(marks []Mark, markType string) []Mark {
	out := marks[:0]
	for _, mark := range marks {
		if mark.Type != markType {
			out = append(out, mark)
		}
	}
	return out
}

func HasMark(node *Node, markType string) bool {
	for _, mark := range node.Marks {
		if mark.Type == markType {
			return true
		}
	}
	return false
}

var renderedMarkTypes = map[string]bool{
	"link": true, "strong": true, "emphasis": true, "strike_through": true, "inlineCode": true,
}

func sameWrittenMarks(left, right []Mark) bool {
	if len(left) != len(right) {
		return false
	}
	for index, mark := range left {
		other := right[index]
		if mark.Type != other.Type {
			return false
		}
		switch mark.Type {
		case "strong", "emphasis":
			if !sameAttrMap(mark.Attrs.carried, other.Attrs.carried, func(name string) bool { return name == "marker" }, sameCarriedValue) {
				return false
			}
		default:
			if !markAttrsEqual(mark.Attrs, other.Attrs) {
				return false
			}
		}
	}
	return true
}

var anchorMarkTypes = map[string]bool{"proofComment": true, "proofSuggestion": true, "dispatchAsk": true}

// AnchorsOnTextOf reads only the text of r that carries the mark of. It returns the comment, suggestion and ask marks that stand
// on all of that text, which include that mark itself.
func AnchorsOnTextOf(doc *Node, r Range, of MarkRef) []Mark {
	anchors, _ := marksCovering(r, walkOf(doc), func(node *Node) bool {
		return slices.ContainsFunc(node.Marks, func(mark Mark) bool { return mark.Type == of.Type && mark.Attrs.ID().Value() == of.ID })
	})
	return anchors
}

func MarksCovering(doc *Node, r Range) (anchors, spans []Mark) {
	return marksCovering(r, walkOf(doc), anyNode)
}

func (d ValidDocument) MarksCovering(r Range) (anchors, spans []Mark) {
	return marksCovering(r, d.near(r), anyNode)
}

func anyNode(*Node) bool { return true }

func marksCovering(r Range, walk treeWalk, reads func(*Node) bool) (anchors, spans []Mark) {
	var covering []Mark
	first := true
	walk(func(node *Node, _ []int, pos, end int) bool {
		if pos >= r.To {
			return false
		}
		if node.Type != "text" || end <= r.From || !reads(node) {
			return true
		}
		if first {
			first = false
			for _, mark := range node.Marks {
				if anchorMarkTypes[mark.Type] || renderedMarkTypes[mark.Type] {
					covering = append(covering, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
				}
			}
			return len(covering) > 0
		}
		kept := covering[:0]
		for _, mark := range covering {
			if containsSameMark(node.Marks, mark) {
				kept = append(kept, mark)
			}
		}
		covering = kept
		return len(covering) > 0
	})
	for _, mark := range covering {
		if anchorMarkTypes[mark.Type] {
			anchors = append(anchors, mark)
		} else {
			spans = append(spans, mark)
		}
	}
	return anchors, spans
}

func AddMarks(node *Node, marks []Mark) {
	addMarks(node, marks, false)
}

func AddSpanMarks(node *Node, spans []Mark) {
	addMarks(node, spans, true)
}

func addMarks(node *Node, marks []Mark, skip bool) {
	if len(marks) == 0 {
		return
	}
	if node.Type == "text" {
		added := false
		for _, mark := range marks {
			if skip && containsMark(node.Marks, mark.Type) {
				continue
			}
			node.Marks = append(node.Marks, Mark{Type: mark.Type, Attrs: cloneMarkAttrs(mark.Attrs)})
			added = true
		}
		if added {
			sortMarks(node.Marks)
		}
		return
	}
	for _, child := range node.Children {
		addMarks(child, marks, skip)
	}
}

type Span struct {
	Mark  Mark
	Text  string
	Range Range
}

type Crossing uint8

const (
	CrossesNoSpan Crossing = iota
	CrossesEdge
	LeavesEdgeOnSpace
	SplitsOnSpace
	SpellsAnotherLink
	SpellsAnotherLinkAlone
	RemovesAnotherLink
	CutsLinkWrittenAsItsText
)

type Written struct {
	First, Last []Mark
	Empty       bool
	Blocks      bool
	Removed     Range
}

func BlocksOver(removed Range) Written {
	return Written{Blocks: true, Removed: removed}
}

func (at TextblockAt) WrittenBy(inline []*Node) Written {
	if len(inline) == 0 {
		return Written{Empty: true}
	}
	return Written{First: at.writtenMarks(inline[0]), Last: at.writtenMarks(inline[len(inline)-1])}
}

func (at TextblockAt) writtenMarks(node *Node) []Mark {
	cell := len(at.Ancestors) > 0 && (at.Ancestors[0].Type == "table_cell" || at.Ancestors[0].Type == "table_header")
	return writtenMarks(node, cell, true)
}

func joinsSpan(mark Mark, written, kept []Mark) bool {
	rank := renderMarkRank(mark.Type)
	return containsSameMark(written, mark) && carriesOutside(kept, written, rank) && carriesOutside(written, kept, rank)
}

func carriesOutside(to, from []Mark, rank int) bool {
	for _, mark := range from {
		if renderMarkRank(mark.Type) < rank && !containsSameMark(to, mark) {
			return false
		}
	}
	return true
}

func (at TextblockAt) CrossedSpan(r, removed Range, spelled Spelling, written *Written) (span Span, crossing Crossing) {
	overwrites := written != nil
	type open struct {
		mark        Mark
		first, from int
	}
	var openSpans [5]open
	opened := openSpans[:0]
	children := at.Node.Children
	pos := at.Content.From
	for index := 0; index <= len(children); index++ {
		var child *Node
		if index < len(children) {
			child = children[index]
		}
		kept := opened[:0]
		for _, o := range opened {
			if child != nil && containsSameMark(child.Marks, o.mark) {
				kept = append(kept, o)
				continue
			}
			if o.from >= r.To || pos <= r.From {
				continue
			}
			inside := o.from <= r.From && r.To <= pos
			covers := r.From <= o.from && pos <= r.To
			removesWhole := removed.From <= o.from && pos <= removed.To
			spanRange := Range{From: o.from, To: pos}
			runs := children[o.first:index]
			if !removesWhole && writtenAsItsText(o.mark, runs) {
				return newSpan(o.mark, runs, spanRange), CutsLinkWrittenAsItsText
			}
			markup, own := spelled.writes(o.mark, o.from, pos)
			anotherLink := !own && removesWhole
			leavesSpace := false
			if !anotherLink && (!overwrites || inside || markup) {
				if !overwrites || (inside && !markup) || at.KeptOnSpace(o.mark, spanRange, r, *written) == nil {
					continue
				}
				leavesSpace = true
			}
			if !anotherLink && covers && writtenAsItsText(o.mark, runs) {
				continue
			}
			found := newSpan(o.mark, runs, spanRange)
			switch {
			case leavesSpace && inside:
				return found, SplitsOnSpace
			case leavesSpace:
				return found, LeavesEdgeOnSpace
			case !anotherLink:
				return found, CrossesEdge
			case !covers:
				return found, RemovesAnotherLink
			case inside:
				return found, SpellsAnotherLinkAlone
			}
			return found, SpellsAnotherLink
		}
		opened = kept
		if child == nil || (pos >= r.To && len(opened) == 0) {
			break
		}
		if pos < r.To {
			for _, mark := range child.Marks {
				if renderedMarkTypes[mark.Type] && !slices.ContainsFunc(opened, func(o open) bool { return sameMark(o.mark, mark) }) {
					opened = append(opened, open{mark: mark, first: index, from: pos})
				}
			}
		}
		pos += nodeSize(child)
	}
	return Span{}, CrossesNoSpan
}

func newSpan(mark Mark, runs []*Node, r Range) Span {
	return Span{Mark: mark, Text: TextContent(&Node{Type: "paragraph", Children: runs}), Range: r}
}

func (at TextblockAt) CutLinksWrittenAsItsText(r, removed Range) []Span {
	var cut []Span
	at.eachLink(r, func(link Mark, runs []*Node, span Range) bool {
		if (span.From < removed.From || removed.To < span.To) && writtenAsItsText(link, runs) {
			cut = append(cut, newSpan(link, runs, span))
		}
		return true
	})
	return cut
}

func (at TextblockAt) CutLinkWrittenAsItsText(r Range) (cut Span, found bool) {
	links := at.CutLinksWrittenAsItsText(r, r)
	if len(links) == 0 {
		return Span{}, false
	}
	return links[0], true
}

func (at TextblockAt) AnotherLink(r, removed Range, spelled Spelling) (link Span, found bool) {
	at.eachLink(r, func(mark Mark, runs []*Node, span Range) bool {
		if _, own := spelled.writes(mark, span.From, span.To); !own && removed.From <= span.From && span.To <= removed.To {
			link, found = newSpan(mark, runs, span), true
		}
		return !found
	})
	return link, found
}

// InlineElement is a part of a line that holds no text of its own, so that a quote of the text on both sides of it matches across it.
type InlineElement struct {
	Type, Markdown string
	withoutLink    string
}

func inlineElement(node *Node) (element InlineElement, ok bool) {
	switch node.Type {
	case "image", "footnote_reference":
		bare := &Node{Type: node.Type, Attrs: node.Attrs}
		element = InlineElement{Type: node.Type, Markdown: lineMarkdown(&Node{Type: "paragraph", Children: []*Node{bare}})}
	case "html":
		element = InlineElement{Type: node.Type, Markdown: attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()}
	default:
		return InlineElement{}, false
	}
	element.withoutLink = element.Markdown
	if _, _, linked := imageLink(node); linked {
		image := attrsOf[ImageAttrs](node.Attrs.Core)
		image.Link, image.LinkTitle = Attr[string]{}, Attr[string]{}
		unlinked, _ := inlineElement(&Node{Type: node.Type, Attrs: Attrs{Core: image}})
		element.withoutLink = unlinked.Markdown
	}
	return element, true
}

func inlineElementsWithin(doc *Node, r Range) []InlineElement {
	var elements []InlineElement
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if r.From <= pos && end <= r.To {
			if element, ok := inlineElement(node); ok {
				elements = append(elements, element)
			}
		}
		return pos < r.To
	})
	return elements
}

// InlineElementsWithin returns the inline elements of the textblock that lie inside r.
func (at TextblockAt) InlineElementsWithin(r Range) []InlineElement {
	before := at.Content.From - boundaryTokens(at.Node.Type)/2
	return inlineElementsWithin(at.Node, Range{From: r.From - before, To: r.To - before})
}

// LostElements returns the elements of held that neither the quote names nor the text written in the quote's place
// holds, each as often as it is missing. A written image that is the held one with a link around it holds it.
func LostElements(held []InlineElement, quoted Spelling, written *Node) []InlineElement {
	named, kept := countElements(quoted.elements), countElements(inlineElements(written))
	lost := make([]InlineElement, 0, len(held))
	for _, element := range held {
		if !takeOne(named, element) && !takeOne(kept, element) {
			lost = append(lost, element)
		}
	}
	unlinked := make(map[string]int, len(kept))
	for element, count := range kept {
		unlinked[element.withoutLink] += count
	}
	return slices.DeleteFunc(lost, func(element InlineElement) bool { return takeOne(unlinked, element.Markdown) })
}

func countElements(elements []InlineElement) map[InlineElement]int {
	counts := make(map[InlineElement]int, len(elements))
	for _, element := range elements {
		counts[element]++
	}
	return counts
}

func takeOne[K comparable](counts map[K]int, key K) bool {
	if counts[key] == 0 {
		return false
	}
	counts[key]--
	return true
}

func inlineElements(doc *Node) []InlineElement {
	return inlineElementsWithin(doc, Range{To: math.MaxInt})
}

func WithoutWholeLinkWrittenAsItsText(doc *Node, spans []Mark, r Range) []Mark {
	return withoutWholeLinkWrittenAsItsText(spans, r, walkOf(doc))
}

func (d ValidDocument) WithoutWholeLinkWrittenAsItsText(spans []Mark, r Range) []Mark {
	return withoutWholeLinkWrittenAsItsText(spans, r, d.near(r))
}

func withoutWholeLinkWrittenAsItsText(spans []Mark, r Range, walk treeWalk) []Mark {
	index := slices.IndexFunc(spans, func(mark Mark) bool { return mark.Type == "link" })
	if index < 0 {
		return spans
	}
	link := spans[index]
	whole, reached := true, false
	walk(func(node *Node, _ []int, pos, end int) bool {
		if pos >= r.To {
			return false
		}
		if !isTextblock(node.Type) || end <= r.From {
			return true
		}
		at := TextblockAt{Node: node, Content: Range{From: pos + 1, To: end - 1}}
		at.eachLink(r, func(mark Mark, runs []*Node, span Range) bool {
			if sameMark(mark, link) {
				reached = true
				whole = r.From <= span.From && span.To <= r.To && writtenAsItsText(mark, runs)
			}
			return whole
		})
		return whole
	})
	if !reached || !whole {
		return spans
	}
	return slices.Delete(spans, index, index+1)
}

func (at TextblockAt) eachLink(r Range, visit func(link Mark, runs []*Node, span Range) bool) {
	children := at.Node.Children
	pos := at.Content.From
	for index := 0; index < len(children) && pos < r.To; {
		first, from := index, pos
		var link Mark
		for _, mark := range children[index].Marks {
			if mark.Type == "link" {
				link = mark
				break
			}
		}
		pos += nodeSize(children[index])
		index++
		if link.Type == "" {
			continue
		}
		for index < len(children) && containsSameMark(children[index].Marks, link) {
			pos += nodeSize(children[index])
			index++
		}
		if span := (Range{From: from, To: pos}); r.From < span.To && span.From < r.To && !visit(link, children[first:index], span) {
			return
		}
	}
}

func (at TextblockAt) FindOver(mark Mark, r, quoted Range, spelled Spelling) (string, error) {
	if markTypeMarkup(mark.Type) == 0 {
		return "", nil
	}
	runs, err := inlineRange(at.Node, at.Content.From-1, r.From, r.To)
	if err != nil {
		return "", err
	}
	for _, markType := range [...]string{"strong", "emphasis"} {
		if markup, _ := spelled.writes(Mark{Type: markType}, quoted.From, quoted.To); markup {
			continue
		}
		if slices.ContainsFunc(runs, func(run *Node) bool { return run.Type == "text" && !containsMark(run.Marks, markType) }) {
			continue
		}
		for _, run := range runs {
			run.Marks = withoutMark(run.Marks, markType)
		}
	}
	return lineMarkdown(&Node{Type: "paragraph", Children: runs}), nil
}

func (at TextblockAt) KeptOnSpace(mark Mark, span, r Range, written Written) []string {
	if (mark.Type != "strong" && mark.Type != "emphasis") || written.Empty {
		return nil
	}
	if written.Blocks {
		r = written.Removed
	}
	var kept []string
	if span.From < r.From && r.From < span.To {
		if runs, err := inlineRange(at.Node, at.Content.From-1, span.From, r.From); err == nil && len(runs) > 0 {
			text := TextContent(&Node{Type: "paragraph", Children: runs})
			if edge, _ := utf8.DecodeLastRuneInString(text); unicode.IsSpace(edge) && !joinsSpan(mark, written.First, at.writtenMarks(runs[len(runs)-1])) {
				kept = append(kept, text)
			}
		}
	}
	if span.From < r.To && r.To < span.To {
		if runs, err := inlineRange(at.Node, at.Content.From-1, r.To, span.To); err == nil && len(runs) > 0 {
			text := TextContent(&Node{Type: "paragraph", Children: runs})
			if edge, _ := utf8.DecodeRuneInString(text); unicode.IsSpace(edge) && !joinsSpan(mark, written.Last, at.writtenMarks(runs[0])) {
				kept = append(kept, text)
			}
		}
	}
	return kept
}

func (at TextblockAt) TextOver(r Range) (string, error) {
	runs, err := inlineRange(at.Node, at.Content.From-1, r.From, r.To)
	if err != nil {
		return "", err
	}
	return TextContent(&Node{Type: "paragraph", Children: runs}), nil
}

func (at TextblockAt) SpaceBeside(r Range, space string) (Range, error) {
	beside := r
	if r.From > at.Content.From {
		before, err := inlineRange(at.Node, at.Content.From-1, at.Content.From, r.From)
		if err != nil {
			return Range{}, err
		}
		for index := len(before) - 1; index >= 0; index-- {
			run := before[index]
			if run.Type != "text" {
				break
			}
			trimmed := strings.TrimRight(run.Text, space)
			beside.From -= text.Units16(run.Text[len(trimmed):])
			if trimmed != "" {
				break
			}
		}
	}
	if r.To < at.Content.To {
		after, err := inlineRange(at.Node, at.Content.From-1, r.To, at.Content.To)
		if err != nil {
			return Range{}, err
		}
		for _, run := range after {
			if run.Type != "text" {
				break
			}
			trimmed := strings.TrimLeft(run.Text, space)
			beside.To += text.Units16(run.Text[:len(run.Text)-len(trimmed)])
			if trimmed != "" {
				break
			}
		}
	}
	return beside, nil
}

func writtenAsItsText(mark Mark, runs []*Node) bool {
	if mark.Type != "link" {
		return false
	}
	link, _ := mark.Attrs.Core.(LinkAttrs)
	if link.Title.Value() != "" {
		return false
	}
	text := ""
	for _, run := range runs {
		if run.Type != "text" {
			return false
		}
		text += run.Text
	}
	if text == "" {
		return false
	}
	href := link.Href.Value()
	if href == text {
		return util.FindURLIndex([]byte(text)) == len(text)
	}
	if address, ok := strings.CutPrefix(href, "http://"); ok && address == text {
		return len(text) > len("www.") && strings.EqualFold(text[:len("www.")], "www.")
	}
	if address, ok := strings.CutPrefix(href, "mailto:"); ok && address == text {
		if util.FindEmailIndex([]byte(text)) == len(text) {
			return true
		}
		found := findEmails(nil, text, 0, len(text))
		return len(found) == 1 && found[0].start == 0 && found[0].end == len(text)
	}
	return false
}

func lineMarkdown(paragraph *Node) string {
	markdown, err := Render(&Node{Type: "doc", Children: []*Node{paragraph}})
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(markdown, "\n")
}

func writtenMarks(node *Node, escapePipes, wwwBare bool) []Mark {
	if node.Type != "text" {
		return nil
	}
	marks := visibleMarks(node.Marks)
	if isBareURLLink(node, marks, escapePipes) || isAngleURLLink(node, marks, escapePipes) || wwwBare && isBareWWWLink(node, marks, escapePipes) {
		marks = withoutMark(marks, "link")
	}
	return marks
}

func adjacentDelimiter(marks []Mark) byte {
	if len(marks) == 0 {
		return 0
	}
	return markDelimiter(marks[len(marks)-1])
}

func markDelimiter(mark Mark) byte {
	switch mark.Type {
	case "strong", "emphasis":
		return '*'
	case "strike_through":
		return '~'
	}
	return 0
}

func visibleMarks(marks []Mark) []Mark {
	out, kept := renderedMarks(marks)
	if len(out) == 0 {
		return nil
	}
	if kept {
		out = slices.Clone(out)
	}
	sortMarks(out)
	orderByRank(out)
	return out
}

func sharedMarks(left, right []Mark) int {
	limit := len(left)
	if len(right) < limit {
		limit = len(right)
	}
	for i := range limit {
		if !sameMark(left[i], right[i]) {
			return i
		}
	}
	return limit
}

func sameMark(left, right Mark) bool {
	return left.Type == right.Type && markAttrsEqual(left.Attrs, right.Attrs)
}

func containsSameMark(marks []Mark, mark Mark) bool {
	for _, other := range marks {
		if sameMark(other, mark) {
			return true
		}
	}
	return false
}

// The ranks renderMarkRank gives, outermost first, and markRanks, how many there are.
const (
	linkRank = iota
	strongRank
	emphasisRank
	strikeThroughRank
	codeRank
	otherRank
	markRanks
)

func renderMarkRank(markType string) int {
	switch markType {
	case "link":
		return linkRank
	case "strong":
		return strongRank
	case "emphasis":
		return emphasisRank
	case "strike_through":
		return strikeThroughRank
	case "inlineCode":
		return codeRank
	default:
		return otherRank
	}
}

func openMark(mark Mark) string {
	switch mark.Type {
	case "link":
		return "["
	case "strong":
		return "**"
	case "emphasis":
		return "*"
	case "strike_through":
		return "~~"
	case "inlineCode":
		return "`"
	default:
		return ""
	}
}

func closeMark(mark Mark, escapePipes bool) string {
	if mark.Type == "link" {
		link := attrsOf[LinkAttrs](mark.Attrs.Core)
		return "](" + escapeLinkDestination(link.Href.Value(), escapePipes) + titleSuffix(link.Title.Value(), escapePipes) + ")"
	}
	return openMark(mark)
}
func withoutSameMark(marks []Mark, mark Mark) []Mark {
	out := make([]Mark, 0, len(marks))
	for _, other := range marks {
		if !sameMark(other, mark) {
			out = append(out, other)
		}
	}
	return out
}
