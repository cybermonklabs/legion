package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const maxReferenceLines = 1_024

var (
	longReferenceParagraphKey = parser.NewContextKey()
	misplacedLineKey          = parser.NewContextKey()
)

var addressBehindLabel = regexp.MustCompile(`(?s)^\[(?:[^\]\\]|\\.)*\]:\s*\S`)

type linkReferenceDefinitions struct{ parser.ParagraphTransformer }

func (t linkReferenceDefinitions) Transform(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	lines := node.Lines()
	if lines.Len() <= maxReferenceLines {
		if pc.Get(writtenTextKey) != nil {
			t.transformWhole(node, reader, pc)
		} else {
			t.ParagraphTransformer.Transform(node, reader, pc)
		}
		return
	}
	start := lines.At(0).Start
	parent, previous, next := node.Parent(), node.PreviousSibling(), node.NextSibling()
	rest := lines.Sliced(maxReferenceLines, lines.Len())
	head := gmtext.NewSegments()
	head.AppendAll(lines.Sliced(0, maxReferenceLines))
	node.SetLines(head)
	t.ParagraphTransformer.Transform(node, reader, pc)
	took := node.Parent() == nil || node.PreviousSibling() != previous
	if took && pc.Get(longReferenceParagraphKey) == nil {
		pc.Set(longReferenceParagraphKey, start)
	}
	if node.Parent() == nil {
		node = ast.NewParagraph()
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

func (t linkReferenceDefinitions) transformWhole(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	parent, previous, next := node.Parent(), node.PreviousSibling(), node.NextSibling()
	written := lineStarts(nil, node.Lines(), reader.Source())
	t.ParagraphTransformer.Transform(node, reader, pc)
	block := parent.FirstChild()
	if previous != nil {
		block = previous.NextSibling()
	}
	kept := make([]int, 0, len(written))
	for ; block != next; block = block.NextSibling() {
		kept = lineStarts(kept, block.Lines(), reader.Source())
		if definition, ok := block.(*ast.LinkReferenceDefinition); ok && !holdsItsAddress(definition, reader.Source()) {
			break
		}
	}
	for index, start := range written {
		if (index >= len(kept) || kept[index] != start) && pc.Get(misplacedLineKey) == nil {
			pc.Set(misplacedLineKey, start)
		}
	}
}

func holdsItsAddress(definition *ast.LinkReferenceDefinition, source []byte) bool {
	return addressBehindLabel.MatchString(segmentsText(definition.Lines(), source))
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
	var definitions []*ast.LinkReferenceDefinition
	var empty []referenceUse
	var broken referenceUse
	used := map[string]bool{}
	for node := root; node != nil; node = nextInTree(root, node) {
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok {
			definitions = append(definitions, definition)
			continue
		}
		use, ok := referenceUseOf(node)
		if !ok {
			continue
		}
		budget.inlinedBytes += len(use.destination) + len(use.title)
		if budget.inlinedBytes > MaxDocumentBytes {
			return read, fmt.Errorf("%w: spelling this write's reference-style links inline adds more than %d bytes, passing that at line %d; shorten the destinations or titles, or split the document",
				ErrTooManyElements, MaxDocumentBytes, lineOf(nodeOffset(node)))
		}
		if insideImage(node) {
			continue
		}
		switch {
		case use.keepsImage || holdsText(node, source):
			used[use.label] = true
			if broken.node == nil && use.breaksItsLine() {
				broken = use
			}
		case node.FirstChild() == nil:
			empty = append(empty, use)
		}
	}
	for _, use := range empty {
		if !used[use.label] {
			return read, fmt.Errorf("%w: line %d links no text to %q, and a link without text is stored as nothing, so its address would be lost; write the text between its first brackets",
				ErrSchema, lineOf(nodeOffset(use.node)), use.destination)
		}
	}
	slices.SortFunc(definitions, func(a, b *ast.LinkReferenceDefinition) int { return a.Pos() - b.Pos() })
	from := 0
	for _, definition := range definitions {
		label := util.ToLinkReference(definition.Label)
		if !used[label] {
			writeAsText(definition, source)
			continue
		}
		used[label] = false
		if broken.node != nil && label == broken.label {
			return read, fmt.Errorf("%w: line %d defines a link whose title holds a line break, and line %d uses it in a heading or a table cell, which is written on one line; write the title on one line",
				ErrSchema, lineOf(definition.Pos()), lineOf(nodeOffset(broken.node)))
		}
		lines := definition.Lines()
		read.left = append(read.left, source[from:lineStart(source, lines.At(0).Start)]...)
		from = lines.At(lines.Len() - 1).Stop
		if end := bytes.IndexByte(source[from:], '\n'); end >= 0 {
			from += end + 1
		} else {
			from = len(source)
		}
		definition.Parent().RemoveChild(definition.Parent(), definition)
	}
	read.left = append(read.left, source[from:]...)
	return read, nil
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
			return referenceUse{node, link.Destination, link.Title, util.ToLinkReference(link.Reference.Value), whole && len(link.Destination) > 0}, true
		}
	case *ast.Image:
		if link.Reference != nil {
			return referenceUse{node, link.Destination, link.Title, util.ToLinkReference(link.Reference.Value), true}, true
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

func (use referenceUse) breaksItsLine() bool {
	_, heading := ancestor[*ast.Heading](use.node)
	_, cell := ancestor[*extensionast.TableCell](use.node)
	return (heading || cell) && strings.Contains(titleOrNil(use.title).Value(), "\n")
}
