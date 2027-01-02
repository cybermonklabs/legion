package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const maxReferenceLines = 1_024

var (
	longReferenceParagraphKey = parser.NewContextKey()
	misplacedLineKey          = parser.NewContextKey()
)

var titleLineIndent = regexp.MustCompile(`\n[ \t]+`)

var addressBehindLabel = regexp.MustCompile(`(?s)^\[(?:[^\]\\]|\\.)*\]:\s*(?:<(?:[^>\\]|\\.)*>|\S+)`)

type linkReferenceDefinitions struct{ parser.ParagraphTransformer }

func (t linkReferenceDefinitions) Transform(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	lines := node.Lines()
	first := lines.At(0)
	start, end := first.Start, lines.Len()
	if source := reader.Source(); source[first.TrimLeftSpace(source).Start] == '[' {
		if rows, table, _ := findTableRows(paragraphTableLines(node, source, pc), 1); table {
			end = rows.header
		}
	}
	if unclosed := t.firstUnclosedAddress(lines.Sliced(0, min(end, maxReferenceLines)), reader); unclosed >= 0 {
		end = unclosed
	}
	if end == 0 {
		return
	}
	long := end > maxReferenceLines
	end = min(end, maxReferenceLines)
	if end == lines.Len() {
		t.transformWhole(node, reader, pc)
		return
	}
	parent, previous, next := node.Parent(), node.PreviousSibling(), node.NextSibling()
	rest := lines.Sliced(end, lines.Len())
	head := gmtext.NewSegments()
	head.AppendAll(lines.Sliced(0, end))
	node.SetLines(head)
	t.transformWhole(node, reader, pc)
	took := node.Parent() == nil || node.PreviousSibling() != previous
	if long && took && pc.Get(longReferenceParagraphKey) == nil {
		pc.Set(longReferenceParagraphKey, start)
	}
	if node.Parent() == nil {
		node.SetLines(gmtext.NewSegments())
		if next != nil {
			parent.InsertBefore(parent, next, node)
		} else {
			parent.AppendChild(parent, node)
		}
	}
	kept := node.Lines()
	kept.AppendAll(rest)
	node.SetLines(kept)
}

func (t linkReferenceDefinitions) firstUnclosedAddress(lines []gmtext.Segment, reader gmtext.Reader) int {
	segments := gmtext.NewSegments()
	segments.AppendAll(lines)
	written := segmentsText(segments, reader.Source())
	if !strings.Contains(written, "]:") || !strings.Contains(written, "(") {
		return -1
	}
	parent, paragraph := ast.NewDocument(), ast.NewParagraph()
	paragraph.SetLines(segments)
	parent.AppendChild(parent, paragraph)
	t.ParagraphTransformer.Transform(paragraph, reader, parser.NewContext())
	for block := parent.FirstChild(); block != nil; block = block.NextSibling() {
		definition, ok := block.(*ast.LinkReferenceDefinition)
		if !ok || !leavesItsAddressOpen(definition, reader.Source()) {
			continue
		}
		start := definition.Lines().At(0).Start
		return slices.IndexFunc(lines, func(line gmtext.Segment) bool { return start < line.Stop })
	}
	return -1
}

func leavesItsAddressOpen(definition *ast.LinkReferenceDefinition, source []byte) bool {
	address := string(definition.Destination)
	written := addressBehindLabel.FindString(segmentsText(definition.Lines(), source))
	return strings.HasSuffix(written, address) && endsInsideParentheses(address)
}

func endsInsideParentheses(address string) bool {
	open := 0
	for index := 0; index < len(address); index++ {
		switch address[index] {
		case '\\':
			index++
		case '(':
			open++
		case ')':
			open--
		}
	}
	return open > 0
}

func (t linkReferenceDefinitions) transformWhole(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	parent, previous, next := node.Parent(), node.PreviousSibling(), node.NextSibling()
	written, whole := lineStarts(nil, node.Lines(), reader.Source()), gmtext.NewSegments()
	display := pc.Get(displayParseKey) != nil
	if display {
		whole.AppendAll(node.Lines().Sliced(0, node.Lines().Len()))
	}
	t.ParagraphTransformer.Transform(node, reader, pc)
	first := parent.FirstChild()
	if previous != nil {
		first = previous.NextSibling()
	}
	kept := make([]int, 0, len(written))
	for block := first; block != next; block = block.NextSibling() {
		kept = lineStarts(kept, block.Lines(), reader.Source())
		definition, ok := block.(*ast.LinkReferenceDefinition)
		if !ok {
			continue
		}
		text := segmentsText(definition.Lines(), reader.Source())
		address := addressBehindLabel.FindString(text)
		if address == "" {
			break
		}
		if address == text {
			definition.Title = nil
		}
		definition.Title = titleLineIndent.ReplaceAll(definition.Title, []byte("\n"))
	}
	for index, start := range written {
		if index < len(kept) && kept[index] == start {
			continue
		}
		if pc.Get(misplacedLineKey) == nil {
			pc.Set(misplacedLineKey, start)
		}
		if display {
			for first.NextSibling() != next {
				parent.RemoveChild(parent, first.NextSibling())
			}
			first.SetLines(whole)
		}
		return
	}
}

const dotlessI = "\u0131"

type contextOfPageNames struct{ parser.Context }

func (c contextOfPageNames) AddReference(reference parser.Reference) {
	if name := string(reference.Label()); strings.Contains(name, dotlessI) {
		reference = parser.NewReference([]byte(strings.ReplaceAll(name, dotlessI, "i")), reference.Destination(), reference.Title())
	}
	c.Context.AddReference(reference)
}

func (c contextOfPageNames) Reference(name string) (parser.Reference, bool) {
	return c.Context.Reference(strings.ReplaceAll(name, dotlessI, "i"))
}

func referenceName(label []byte) string {
	return strings.ReplaceAll(util.ToLinkReference(label), dotlessI, "i")
}

func lineStarts(starts []int, lines *gmtext.Segments, source []byte) []int {
	for index := range lines.Len() {
		line := lines.At(index)
		line = line.TrimLeftSpace(source)
		starts = append(starts, line.Start)
	}
	return starts
}

type linkDefinitions struct {
	found bool
	left  []byte
}

func opensHTMLBeforeDefinitions(root ast.Node, source []byte, firstLine int) bool {
	htmlFlow := htmlFlowLines(root)
	for node := root; node != nil; node = nextInTree(root, node) {
		if _, definition := node.(*ast.LinkReferenceDefinition); definition {
			return false
		}
		if errors.Is(blockRefusal(node, source, firstLine, htmlFlow), ErrBlockHTML) {
			return true
		}
	}
	return false
}

func readLinkDefinitions(root ast.Node, source []byte, pc parser.Context, budget *WriteBudget, at origin) (linkDefinitions, error) {
	if len(pc.References()) == 0 || opensHTMLBeforeDefinitions(root, source, at.line) {
		return linkDefinitions{}, nil
	}
	read := linkDefinitions{found: true}
	budget.definitions = true
	lineOf := func(offset int) int {
		return at.line + bytes.Count(source[:min(offset, len(source))], []byte("\n"))
	}
	if start, long := pc.Get(longReferenceParagraphKey).(int); long {
		return read, fmt.Errorf("%w: line %d opens a paragraph of more than %d lines holding link reference definitions; put a blank line between definitions and the prose after them, or write the links inline",
			ErrSchema, lineOf(start), maxReferenceLines)
	}
	if start, misplaced := pc.Get(misplacedLineKey).(int); misplaced {
		return read, fmt.Errorf("%w: line %d stands among link reference definitions in one paragraph, and would be lost or moved; put a blank line around the definitions, or write the links inline",
			ErrSchema, lineOf(start))
	}
	for node := root; node != nil; node = nextInTree(root, node) {
		use, ok := referenceUseOf(node)
		if !ok {
			continue
		}
		budget.inlinedBytes += len(use.destination) + len(use.title)
		if budget.inlinedBytes > MaxDocumentBytes {
			return read, fmt.Errorf("%w: spelling this write's reference-style links inline adds more than %d bytes, passing that at line %d; shorten the destinations or titles, or split the document",
				ErrTooManyElements, MaxDocumentBytes, lineOf(nodeOffset(node)))
		}
	}
	uses := definitionUsesIn(root, source)
	for _, use := range uses.empty {
		if !uses.labels[use.label] {
			return read, fmt.Errorf("%w: line %d links no text to %q, and a link without text is stored as nothing, so its address would be lost; write the text between its first brackets",
				ErrSchema, lineOf(nodeOffset(use.node)), use.destination)
		}
	}
	from := 0
	spelled := uses.spelledInline()
	for _, definition := range uses.definitions {
		if !spelled[definition] {
			continue
		}
		lines := definition.Lines()
		read.left = append(read.left, source[from:lineStart(source, lines.At(0).Start)]...)
		from = lines.At(lines.Len() - 1).Stop
		if end := bytes.IndexByte(source[from:], '\n'); end >= 0 {
			from += end + 1
		} else {
			from = len(source)
		}
	}
	read.left = append(read.left, source[from:]...)
	if err := refuseListEndedByDefinition(root, source, spelled); err != nil {
		return read, err
	}
	root.SetAttribute(linesAfterTextAttr, linesAfterText(uses.definitions, source))
	settleDefinitions(root, uses.definitions, source, func(definition *ast.LinkReferenceDefinition) bool { return spelled[definition] })
	return read, nil
}

var linesAfterTextAttr = []byte("pmdoc-lines-after-text")

func linesAfterText(definitions []*ast.LinkReferenceDefinition, source []byte) []int {
	var starts []int
	for _, definition := range definitions {
		lines := definition.Lines()
		for index := 1; index < lines.Len(); index++ {
			starts = append(starts, lines.At(index).Start)
		}
		next := definition.NextSibling()
		if next == nil || !continuesText(next) {
			continue
		}
		start, end := lineStart(source, startOf(next)), lines.At(lines.Len()-1).Start
		if start > end && bytes.Count(source[end:start], []byte("\n")) == 1 {
			starts = append(starts, start)
		}
	}
	return starts
}

type definitionUses struct {
	definitions []*ast.LinkReferenceDefinition
	labels      map[string]bool
	empty       []referenceUse
}

func definitionUsesIn(root ast.Node, source []byte) definitionUses {
	uses := definitionUses{labels: map[string]bool{}}
	for node := root; node != nil; node = nextInTree(root, node) {
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok {
			uses.definitions = append(uses.definitions, definition)
			continue
		}
		use, ok := referenceUseOf(node)
		if !ok || insideImage(node) {
			continue
		}
		switch {
		case use.keepsImage || holdsText(node, source):
			uses.labels[use.label] = true
		case node.FirstChild() == nil:
			uses.empty = append(uses.empty, use)
		}
	}
	slices.SortFunc(uses.definitions, func(a, b *ast.LinkReferenceDefinition) int { return a.Pos() - b.Pos() })
	return uses
}

func (u definitionUses) spelledInline() map[*ast.LinkReferenceDefinition]bool {
	spelled, taken := map[*ast.LinkReferenceDefinition]bool{}, map[string]bool{}
	for _, definition := range u.definitions {
		if label := referenceName(definition.Label); u.labels[label] && !taken[label] {
			spelled[definition], taken[label] = true, true
		}
	}
	return spelled
}

func settleDefinitions(root ast.Node, definitions []*ast.LinkReferenceDefinition, source []byte, spelled func(*ast.LinkReferenceDefinition) bool) {
	if len(definitions) > 0 {
		settleOpenFences(root, source)
	}
	for _, definition := range definitions {
		if spelled(definition) {
			definition.Parent().RemoveChild(definition.Parent(), definition)
		} else {
			writeAsText(definition, source)
		}
	}
}

func writeAsText(definition *ast.LinkReferenceDefinition, source []byte) {
	lines, paragraph := definition.Lines(), ast.NewParagraph()
	paragraph.SetLines(lines)
	paragraph.SetBlankPreviousLines(definition.HasBlankPreviousLines())
	for index := range lines.Len() {
		line := lines.At(index)
		line = line.TrimLeftSpace(source)
		text := ast.NewTextSegment(line.TrimRightSpace(source))
		text.SetSoftLineBreak(index+1 < lines.Len())
		paragraph.AppendChild(paragraph, text)
	}
	definition.Parent().ReplaceChild(definition.Parent(), definition, paragraph)
	linkTextAddresses(paragraph, source)
}

// WithoutLinkDefinitions is markdown without the lines of each link reference definition that a write
// spells inline.
func WithoutLinkDefinitions(markdown string) string {
	if !strings.Contains(markdown, "]:") {
		return markdown
	}
	_, read, err := parseWrite(markdown, keepLeadingMark, false, "", NewWriteBudget())
	if err != nil || !read.found {
		return markdown
	}
	return string(read.left)
}

type referenceUse struct {
	node               ast.Node
	destination, title []byte
	label              string
	keepsImage         bool
}

func referenceUseOf(node ast.Node) (referenceUse, bool) {
	switch link := node.(type) {
	case *ast.Link:
		if link.Reference != nil {
			_, whole := wholeImage(link)
			return referenceUse{node, link.Destination, link.Title, referenceName(link.Reference.Value), whole}, true
		}
	case *ast.Image:
		if link.Reference != nil {
			return referenceUse{node, link.Destination, link.Title, referenceName(link.Reference.Value), true}, true
		}
	}
	return referenceUse{}, false
}

func holdsText(parent ast.Node, source []byte) bool {
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		switch child := child.(type) {
		case *ast.Image:
			continue
		case *ast.Text:
			if !util.IsBlank(child.Segment.Value(source)) {
				return true
			}
		default:
			if holdsText(child, source) {
				return true
			}
		}
	}
	return false
}
