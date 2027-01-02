package pmdoc

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PieceForm says how ReadPiece and WritePiece take a piece of Markdown. Stored is a text that
// Dispatch stored before, and not one that somebody sends now. Whole is a whole document, and Opens
// a piece that starts at the first byte of one. Parent is the type of the block that the piece stands
// in, or empty. Footnotes are the labels that the document defines outside the piece, as they are read.
// How their definitions are written is not known, so a reference names one of them whatever escapes it
// is written with. In a whole document the two have to be written alike.
type PieceForm struct {
	Stored, Whole, Opens bool
	Parent               string
	Footnotes            []string
}

// PieceReading is what ReadPiece reads in a piece. Starts holds the byte of the given Markdown where
// each of Blocks starts, or -1 for a block that no byte stands for. Open says that the last construct
// is not closed in the piece, and Links that the piece held a link definition. In a text that is nested
// too deep to read, only front matter is Open. Elements, Nodes and Cells are what the size limits count.
// Broken lists each typed block whose content breaks the rule of its type, also where the piece is
// refused for it.
//
// A refused piece that Dispatch stored keeps the blocks that can be read without the refused ones,
// so that a caller can count the tasks of a document that the schema refuses. Each link that names a
// definition gets a copy of its address, so a short text can grow without a limit: where the copies
// would add more than MaxDocumentBytes, the piece keeps its lists alone, without text.
type PieceReading struct {
	Blocks                 []*Node
	Starts                 []int
	Open, Links            bool
	Elements, Nodes, Cells int
	Source                 []SourceBlock
	Broken                 []BrokenBlock
	Refused                error
}

// PieceWriting is what WritePiece writes. Starts holds the byte of Markdown where each block starts.
// Where Markdown reads back otherwise, or cannot be read back, Same is false and Refused says why
// (ErrMisreadRendering, ErrRenderingRefused), beside the text. Any other refusal has no text. Elements,
// Nodes and Cells are what the size limits count in Markdown, where it was read back.
type PieceWriting struct {
	Markdown               string
	Starts                 []int
	Offsets                []BlockOffset
	Elements, Nodes, Cells int
	Same                   bool
	Refused                error
}

// ReadPiece reads a piece of Markdown. A block has an id only where the Markdown carries one. It makes
// none of the checks that need the live document: whether an id stands there twice (RepeatedBlockID),
// and whether the write makes an element that this build may not create (RefuseUncreatable).
func ReadPiece(markdown string, form PieceForm) PieceReading {
	return form.read(markdown)
}

func documentOf(blocks []*Node) *Node { return &Node{Type: "doc", Children: blocks} }

func (form PieceForm) atDocumentStart() bool { return form.Whole || form.Opens }

func (form PieceForm) leading() leadingMark {
	if form.Whole || form.Stored && form.Opens {
		return dropLeadingMark
	}
	return keepLeadingMark
}

func (form PieceForm) budget() *WriteBudget {
	if form.Stored {
		return countingBudget()
	}
	return NewWriteBudget()
}

func (form PieceForm) read(markdown string) PieceReading {
	var read PieceReading
	var definitions linkDefinitions
	reader, given, budget := blockReader, markdown, form.budget()
	if !form.Stored {
		reader, given = writtenReader, LineFeeds(markdown)
		reader.definitions = &definitions
	}
	reader.outside = form.outside(markdown)
	doc, err := parseMarkdown(reader, given, fromStart, form.leading(), form.atDocumentStart(), form.Parent, budget,
		func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
			text := sourceText{markdown: markdown, root: root, source: source, rest: rest, stored: storedOffsets(markdown, given, rest, offsets)}
			read.Source, read.Broken = sourceBlocks(doc, text), text.brokenBlocks()
			for _, block := range read.Source {
				if !strings.Contains(block.Path, ".") {
					read.Starts = append(read.Starts, block.From)
				}
			}
			read.Open = form.reachesPast(root, rest == 0 && form.opensFrontmatter(source))
		})
	if err == nil && !form.Stored {
		if err = writtenContentError(doc); err == nil {
			doc = settledWithoutDefinitions(doc, definitions.found)
		}
	}
	counts := countsOf(budget)
	read.Elements, read.Nodes, read.Cells = counts.elements, counts.nodes, counts.cells
	read.Links = definitions.found
	if form.Stored && (err != nil || strings.Contains(markdown, "\r")) {
		read.Source = form.storedSource(markdown, reader.outside)
	}
	if err != nil {
		read.Refused, read.Starts = err, nil
		form.readRefused(markdown, reader.outside, &read)
		return read
	}
	read.Blocks = doc.Children
	return read
}

func (form PieceForm) storedSource(markdown string, outside *outsideFootnotes) []SourceBlock {
	reader, normalized := storedVersionReader, LineFeeds(markdown)
	reader.outside = outside
	var blocks []SourceBlock
	_, err := parseMarkdown(reader, normalized, fromStart, form.leading(), form.atDocumentStart(), form.Parent, readBackBudget(),
		func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
			blocks = sourceBlocks(doc, sourceText{markdown: markdown, root: root, source: source, rest: rest, stored: storedOffsets(markdown, normalized, rest, offsets)})
		})
	if err != nil {
		return nil
	}
	return blocks
}

func pieceStart(block ast.Node, source []byte) int {
	table, ok := block.(*extensionast.Table)
	if !ok {
		return sourceStart(block)
	}
	start := table.FirstChild().Pos()
	return start + len(source[start:]) - len(bytes.TrimLeft(source[start:], " \t"))
}

func (form PieceForm) opensFrontmatter(source []byte) bool {
	if !form.atDocumentStart() {
		return false
	}
	_, _, unclosed := parseFrontmatterBlock(source)
	return unclosed
}

func (form PieceForm) reachesPast(root ast.Node, frontmatter bool) bool {
	if form.Whole {
		return false
	}
	if frontmatter {
		return true
	}
	for block := root.LastChild(); block != nil && block.Type() == ast.TypeBlock; block = block.LastChild() {
		switch block := block.(type) {
		case *typedDirective:
			if block.Closed {
				return false
			}
			return true
		case *ast.FencedCodeBlock:
			_, closed := block.Attribute(fenceClosedAttr)
			return !closed
		}
	}
	return false
}

func (form PieceForm) readRefused(markdown string, outside *outsideFootnotes, read *PieceReading) {
	normalized := LineFeeds(markdown)
	unmarked, mark := normalized, 0
	if form.leading() == dropLeadingMark {
		unmarked, mark = text.WithoutLeadingMark(normalized)
	}
	source := []byte(nulAsReplacement(unmarked))
	loneCRsAsLineFeeds(source)
	var front *Node
	rest, unclosed := 0, false
	if form.atDocumentStart() {
		front, rest, unclosed = parseFrontmatterBlock(source)
	}
	reader := blockReader
	reader.outside = outside
	root, err := refusedBlocksOf(reader, source[rest:], unclosed, form.budget())
	if err != nil {
		read.Open = !form.Whole && unclosed
		return
	}
	read.Open = form.reachesPast(root, unclosed)
	at := storedOffsets(markdown, normalized, rest, markdownOffsets{mark: mark, nuls: replacementsIn(unmarked)})
	addresses := 0
	for node := root; node != nil && addresses <= MaxDocumentBytes; node = nextInTree(root, node) {
		use, _ := referenceUseOf(node)
		addresses += len(use.destination) + len(use.title)
	}
	var blocks []*Node
	var starts []int
	if front != nil {
		blocks, starts = append(blocks, front), append(starts, mark)
	}
	kept := readableText{source: source[rest:], labels: outside.with(footnoteLabels(root)), listsOnly: addresses > MaxDocumentBytes}
	for block := root.FirstChild(); block != nil; block = block.NextSibling() {
		for _, readable := range kept.blocks(block) {
			start := readable.start
			if start >= 0 {
				start = at(start)
			}
			blocks, starts = append(blocks, readable.node), append(starts, start)
		}
	}
	read.Broken = sourceText{markdown: markdown, root: root, source: source[rest:], rest: rest, stored: at}.brokenBlocks()
	if form.Stored {
		read.Blocks, read.Starts, read.Links = blocks, starts, definesLink(root)
	}
}

func definesLink(root ast.Node) bool {
	for node := root; node != nil; node = nextInTree(root, node) {
		if node.Kind() == ast.KindLinkReferenceDefinition {
			return true
		}
	}
	return false
}

func refusedBlocksOf(reader markdownReader, source []byte, unclosedFrontmatter bool, budget *WriteBudget) (root ast.Node, err error) {
	defer recoverPanic(&root, &err, "reading the blocks of a refused text")
	root, _, _, err = reader.read(source, unclosedFrontmatter, budget, 0)
	return root, err
}

type readableText struct {
	source    []byte
	labels    map[int]string
	listsOnly bool
}

type readableNode struct {
	node  *Node
	start int
}

func (r readableText) blocks(block ast.Node) []readableNode {
	if !r.listsOnly {
		if node := readableBlock(block, r.source, r.labels); node != nil {
			return []readableNode{{node, pieceStart(block, r.source)}}
		}
	}
	var inside []readableNode
	switch block.(type) {
	case *ast.List, *ast.ListItem, *ast.Blockquote, *extensionast.Footnote, *typedDirective:
		for child := block.FirstChild(); child != nil; child = child.NextSibling() {
			inside = append(inside, r.blocks(child)...)
		}
	}
	shell := &Node{Type: blockType(block)}
	switch block := block.(type) {
	case *ast.List:
	case *ast.Blockquote:
		if r.listsOnly || len(inside) == 0 {
			return inside
		}
	case *extensionast.Footnote:
		if r.listsOnly || len(inside) == 0 {
			return inside
		}
		shell.Attrs.Core = FootnoteAttrs{Label: Some(decodeMarkdownText(block.Ref))}
	case *ast.ListItem:
		attrs := tightListItemCore
		if checkbox := taskCheckbox(block); checkbox != nil {
			attrs.Checked = Some(checkbox.IsChecked)
		}
		shell.Attrs.Core = attrs
	default:
		return inside
	}
	for _, child := range inside {
		shell.Children = append(shell.Children, child.node)
	}
	return []readableNode{{shell, pieceStart(block, r.source)}}
}

func readableBlock(block ast.Node, source []byte, labels map[int]string) (node *Node) {
	var err error
	defer func() {
		if err != nil {
			node = nil
		}
	}()
	defer recoverPanic(&node, &err, "reading a block of a refused text")
	if node, err = convert(block, source, 1, labels); err != nil {
		return nil
	}
	sortNodeMarks(node)
	err = validateNode(node, 1)
	return node
}

// WritePiece writes blocks as form says. before holds the lists right before blocks, with the
// paragraphs between them that write nothing. They decide the marker of a list that blocks start with,
// and are not written. An empty paragraph alone has no text. A rule that a piece opens the
// document with is written as ***: what follows the piece can hold a ---, and the text up to there
// would read as front matter.
func WritePiece(blocks, before []*Node, form PieceForm) PieceWriting {
	doc := documentOf(blocks)
	if !form.Whole && len(blocks) == 0 {
		return PieceWriting{Same: true}
	}
	if err := validateWithin(doc, form.Parent); err != nil {
		return PieceWriting{Refused: err}
	}
	if !form.Whole && len(blocks) == 1 && writtenClass(blocks[0]) == blockEmptyParagraph {
		writing := PieceWriting{Starts: []int{0}, Same: true}
		if id := blocks[0].ID(); id != "" {
			writing.Offsets = []BlockOffset{{ID: id, Type: blocks[0].Type}}
		}
		return writing
	}
	lead, err := form.standInsBefore(before)
	if err != nil {
		return PieceWriting{Refused: err}
	}
	around := slices.Concat(lead, blocks, form.standInDefinitions(blocks))
	r, err := renderDocument(documentOf(around), maxSpanCells, false, true)
	if err != nil {
		return PieceWriting{Refused: err}
	}
	written := r.b.String()
	from := r.layout.start(len(lead))
	markdown := written[from:min(int(r.layout.ends[len(lead)+len(blocks)-1])+1, len(written))]
	if form.Opens && blocks[0].Type == "hr" {
		markdown = "***" + markdown[len("---"):]
	}
	writing := PieceWriting{Markdown: markdown, Starts: make([]int, len(blocks)), Offsets: r.blockOffsets}
	for index := range blocks {
		writing.Starts[index] = r.layout.start(len(lead)+index) - from
	}
	for index := range writing.Offsets {
		writing.Offsets[index].From -= from
		writing.Offsets[index].To -= from
	}
	writing.Offsets = withUnwritten(doc, markdown, writing.Offsets)
	counts, err := form.readBack(doc, markdown)
	writing.Elements, writing.Nodes, writing.Cells = counts.elements, counts.nodes, counts.cells
	writing.Same, writing.Refused = err == nil, err
	return writing
}

func (form PieceForm) readBack(doc *Node, markdown string) (textCounts, error) {
	var kept *WrittenReadBack
	var counts textCounts
	if !form.Whole {
		form.Stored = true
		back := ReadPiece(markdown, form)
		counts = textCounts{elements: back.Elements, nodes: back.Nodes, cells: back.Cells}
		kept = &WrittenReadBack{Markdown: markdown, Tree: documentOf(back.Blocks), refused: back.Refused, schema: ServedSchema()}
	}
	reading, refused, err := storedMisread(doc, markdown, kept)
	switch {
	case err != nil:
		return textCounts{}, err
	case refused != nil:
		return textCounts{}, fmt.Errorf("%w: %w", ErrRenderingRefused, refused)
	}
	if form.Whole {
		counts = reading.read.reading.counts
	}
	if found := reading.misread(); found.reason != "" {
		return counts, fmt.Errorf("%w (%s)", ErrMisreadRendering, found.reason)
	}
	return counts, nil
}

func unwrittenParagraphs(doc *Node) map[*Node]*Node {
	if holdsOnlyAnEmptyParagraph(doc) {
		return map[*Node]*Node{doc.Children[0]: nil}
	}
	unwritten := map[*Node]*Node{}
	var under func(node, item *Node)
	under = func(node, item *Node) {
		switch {
		case (node.Type == "list_item" || opensWithAParagraph(node.Type)) && opensWithUnwrittenParagraph(node):
			unwritten[node.Children[0]] = node.Children[1]
		case item != nil && IsTypedBlock(node.Type) && holdsOnlyAnEmptyParagraph(node) && !itemWritesOnly(item, node):
			unwritten[node.Children[0]] = node
		}
		switch node.Type {
		case "blockquote":
			item = nil
		case "list_item":
			item = node
		}
		for _, child := range node.Children {
			if !isInlineNodeType(child.Type) {
				under(child, item)
			}
		}
	}
	under(doc, nil)
	return unwritten
}

func withUnwritten(doc *Node, markdown string, offsets []BlockOffset) []BlockOffset {
	before, inside := map[string]*Node{}, map[string]*Node{}
	for paragraph, beside := range unwrittenParagraphs(doc) {
		switch {
		case paragraph.ID() == "":
		case beside == nil:
			return []BlockOffset{{ID: paragraph.ID(), Type: paragraph.Type}}
		case len(beside.Children) > 0 && beside.Children[0] == paragraph:
			inside[beside.ID()] = paragraph
		default:
			before[beside.ID()] = paragraph
		}
	}
	if len(before)+len(inside) == 0 {
		return offsets
	}
	all := make([]BlockOffset, 0, len(offsets)+len(before)+len(inside))
	for _, offset := range offsets {
		if paragraph := before[offset.ID]; paragraph != nil {
			all = append(all, BlockOffset{ID: paragraph.ID(), Type: paragraph.Type, From: offset.From, To: offset.From})
		}
		all = append(all, offset)
		if paragraph := inside[offset.ID]; paragraph != nil {
			fence := len(strings.TrimRight(markdown[:offset.To], ":"))
			all = append(all, BlockOffset{ID: paragraph.ID(), Type: paragraph.Type, From: fence, To: fence})
		}
	}
	return all
}

// UnderPaths is a copy of blocks in which each block without an id has its path for one, with a slash
// before it, such as /2.0.1. The numbers are those of SourceBlock.Path.
func UnderPaths(blocks []*Node) []*Node { return underPaths(blocks, "/") }

// IsPath says whether id is a path that UnderPaths gave to a block without an id.
func IsPath(id string) bool { return strings.HasPrefix(id, "/") }

func underPaths(blocks []*Node, above string) []*Node {
	named := make([]*Node, len(blocks))
	for index, block := range blocks {
		named[index] = block
		if isInlineNodeType(block.Type) {
			continue
		}
		path := above + strconv.Itoa(index)
		named[index] = shallowCopy(block)
		if block.ID() == "" {
			named[index].SetID(path)
		}
		named[index].Children = underPaths(block.Children, path+".")
	}
	return named
}

func standInParagraph() *Node {
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: standInDefinitionText}}}
}

func (form PieceForm) standInsBefore(before []*Node) ([]*Node, error) {
	if form.atDocumentStart() {
		return nil, nil
	}
	stands := []*Node{standInParagraph()}
	for _, block := range before {
		stand := standInParagraph()
		if isList(block) {
			item := &Node{Type: "list_item", Attrs: Attrs{Core: tightListItemCore}, Children: []*Node{stand}}
			stand = &Node{Type: block.Type, Attrs: Attrs{Core: block.Attrs.Core}, Children: []*Node{item}}
		} else if err := validateNode(block, 1); err != nil {
			return nil, err
		} else if writtenClass(block) == blockEmptyParagraph {
			stand = &Node{Type: "paragraph"}
		}
		stands = append(stands, stand)
	}
	return stands, nil
}

func (form PieceForm) standInDefinitions(blocks []*Node) []*Node {
	if len(form.Footnotes) == 0 || !strings.Contains(referenceText(blocks), "^") {
		return nil
	}
	held := map[string]bool{}
	for _, label := range FootnoteDefinitionLabels(documentOf(blocks)) {
		held[FootnoteLabelKey(label)] = true
	}
	var stands []*Node
	for _, label := range form.Footnotes {
		if key := FootnoteLabelKey(label); !held[key] {
			held[key] = true
			stands = append(stands, &Node{
				Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}, Children: []*Node{standInParagraph()},
			})
		}
	}
	return stands
}
