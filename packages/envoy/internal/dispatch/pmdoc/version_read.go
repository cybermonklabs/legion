package pmdoc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/fnv"
	"slices"
	"strings"
	"unsafe"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// VersionRead is one stored version's markdown read whole, as ParseRendering reads it, with each
// block of the parse placed in those bytes. A block's reading is the tree the parse gives it, so
// two spellings of one tree read the same however their bytes differ, and the block index compares
// a block's readings at two versions (refs.PlanBlocks) rather than its bytes.
type VersionRead struct {
	// Markdown is the exact bytes read; every range of Blocks is into them.
	Markdown string
	// Blocks is every block a writer lists (RenderWithBlockOffsets), in document order, a block
	// ahead of the blocks it holds: no list item, no table row, cell or cell paragraph, and no empty
	// paragraph the writer writes nothing of. Every range equals the writer's listing,
	// including a quote's trailing marker-only lines.
	Blocks   []ReadBlock
	nodes    []*Node
	typedIDs map[int]string
	// contents is where each typed block holds its content, in document order (TypedBlockContents).
	contents []TypedBlockContent
}

// RetainedBytes counts the stored input, position metadata and the distinct top-level
// subtrees. A listed child is already charged with its listed parent.
func (r *VersionRead) RetainedBytes(treeBytes func(*Node) int64) int64 {
	weight := int64(unsafe.Sizeof(*r)) + int64(len(r.Markdown))
	weight += int64(cap(r.Blocks)) * int64(unsafe.Sizeof(ReadBlock{}))
	weight += int64(cap(r.nodes)) * int64(unsafe.Sizeof((*Node)(nil)))
	weight += int64(cap(r.contents)) * int64(unsafe.Sizeof(TypedBlockContent{}))
	weight += int64(len(r.typedIDs)) * int64(unsafe.Sizeof(0)+unsafe.Sizeof("")+1) * 16 / 7
	for i, block := range r.Blocks {
		if block.Parent < 0 {
			weight += treeBytes(r.nodes[i])
		}
	}
	return weight
}

// ForMarkdown prevents a cached parse of another spelling or line ending from being shared.
func (r *VersionRead) ForMarkdown(markdown string) *VersionRead {
	if r == nil || r.Markdown != markdown {
		return nil
	}
	return r
}

// TypedID returns the ID written in the stored Markdown, before any duplicate is renamed.
func (r *VersionRead) TypedID(index int) string {
	return r.typedIDs[index]
}

// ReadBlock is one block of a VersionRead: its node type, where it stands in the markdown read as
// a writer's block offsets cut a block (BlockOffset), and the index in Blocks of the nearest
// listed block holding it, -1 at the top level. From and To are -1 for a block the bytes hold
// none of: an empty paragraph the parse fills into an empty container.
type ReadBlock struct {
	Type     string
	From, To int
	Parent   int
}

// ReadVersion reads markdown, a stored version's bytes, whole: one parse, as a stored rendering
// is read back (ParseRendering), minting no block id. Each CR LF and lone carriage return ends a
// line, a byte order mark it starts with is dropped and each U+0000 reads as U+FFFD, and every
// range is mapped back to the bytes markdown holds (storedOffsets). Markdown the parser refuses is
// that refusal.
func ReadVersion(markdown string) (*VersionRead, error) {
	_, read, err := readVersion(markdown, LineFeeds(markdown))
	return read, err
}

// TypedBlockContent is where one typed block's content stands in the markdown read: Block is
// where the block starts, its opening line's fence, and From and To are its content.
type TypedBlockContent struct {
	Block    int
	From, To int
}

// TypedBlockContents is the content of every typed block of markdown, at every depth, in document
// order, as ReadVersion reads markdown and its fence lines: from the start of the line after the
// opening line to the end of the last line before the closing fence's line, the line feed before
// that fence left out, and empty where the fence follows the opening line. A typed block no fence
// of its own closes runs to the end the parse gives it. Every offset is into the bytes markdown
// holds, and markdown the parser refuses is that refusal.
func TypedBlockContents(markdown string) ([]TypedBlockContent, error) {
	read, err := ReadVersion(markdown)
	if err != nil {
		return nil, err
	}
	return read.contents, nil
}

// A write's read-back shares its positioned read with the block plan. parsed has that reader's
// line-ending policy already applied, so sharing does not change how it reads the rendering.
func readVersion(markdown, parsed string) (*Node, *VersionRead, error) {
	read := &VersionRead{Markdown: markdown}
	doc, err := parseMarkdown(
		blockReader,
		parsed,
		fromStart,
		dropLeadingMark,
		true,
		"",
		readBackBudget(),
		read.placing(parsed),
	)
	if err != nil {
		return nil, nil, err
	}
	return doc, read, nil
}

func (r *VersionRead) placing(parsed string) func(*Node, ast.Node, []byte, int, markdownOffsets) {
	return func(doc *Node, root ast.Node, source []byte, rest int, offsets markdownOffsets) {
		placer := blockPlacer{source: source, read: r, stored: storedOffsets(r.Markdown, parsed, rest, offsets)}
		front := 0
		if rest > 0 {
			unmarked, _ := text.WithoutLeadingMark(parsed)
			matter := nulAsReplacement(unmarked)[:rest]
			front = len(strings.TrimRight(matter, "\n")) - rest
		}
		placer.document(doc, root, rest, front)
	}
}

// SameReading reports whether r's block i and other's block j read as one subtree, wherever each
// stands: the same node types, the same text, the same attributes the markdown writes (a typed
// block's server-owned ones included, such as an ask's state, which its opening line spells), and
// the same written marks on the same text (sameWrittenMarks, which leaves out the delimiter a
// strong or emphasis mark was spelled with), and the same children. A typed block's id is read from
// its opening line, so it counts; no other block's id is written, and none counts.
func (r *VersionRead) SameReading(i int, other *VersionRead, j int) bool {
	return sameBlockReading(r.nodes[i], other.nodes[j])
}

// ReadingDigests groups blocks cheaply before an exact comparison with SameReading.
func (r *VersionRead) ReadingDigests() []uint64 {
	memo := make(map[*Node]uint64, len(r.nodes))
	digests := make([]uint64, len(r.nodes))
	for index, node := range r.nodes {
		digests[index] = readingDigest(node, memo)
	}
	return digests
}

// readingDigest visits each node once, even when its reading contributes to several blocks.
func readingDigest(node *Node, memo map[*Node]uint64) uint64 {
	if digest, done := memo[node]; done {
		return digest
	}
	hash := fnv.New64a()
	field := func(value string) {
		hash.Write([]byte(value))
		hash.Write([]byte{0})
	}
	field(node.Type)
	field(node.Text)
	if IsTypedBlock(node.Type) {
		field(node.ID())
	}
	attributes := node.Attrs.asMap(node.Type, false)
	delete(attributes, BlockIDAttr)
	if len(attributes) != 0 {
		encoded, _ := json.Marshal(jsonSafeAttrs(attributes))
		field(string(encoded))
	}
	for _, mark := range sortedMarks(node.Marks) {
		field(mark.Type)
		attributes := mark.Attrs.asMap(mark.Type, false)
		if mark.Type == "strong" || mark.Type == "emphasis" {
			delete(attributes, "marker")
		}
		if len(attributes) != 0 {
			encoded, _ := json.Marshal(jsonSafeAttrs(attributes))
			field(string(encoded))
		}
	}
	var child [8]byte
	for _, each := range node.Children {
		binary.LittleEndian.PutUint64(child[:], readingDigest(each, memo))
		hash.Write(child[:])
	}
	digest := hash.Sum64()
	memo[node] = digest
	return digest
}

// PlacedIn is blocks, this writer's listing of rendering (RenderWithBlockOffsets), each placed in
// markdown, another writer's spelling of the same tree: each block keeps its id and takes the
// range of the block markdown's read lists at its place. It answers false unless blocks is
// rendering's listing, each of its type and range, and markdown's read lists as many blocks, each
// of the same type under the same parent, placed in markdown and reading the same as the block at
// its place in rendering (SameReading).
func PlacedIn(markdown, rendering string, blocks []model.ArtifactBlock) ([]model.ArtifactBlock, bool) {
	written, err := ReadVersion(rendering)
	if err != nil || len(written.Blocks) != len(blocks) {
		return nil, false
	}
	stored, err := ReadVersion(markdown)
	if err != nil || len(stored.Blocks) != len(blocks) {
		return nil, false
	}
	placed := slices.Clone(blocks)
	for index, block := range blocks {
		at, there := written.Blocks[index], stored.Blocks[index]
		if block.Type != at.Type || block.From != at.From || block.To != at.To || there.Type != at.Type ||
			there.Parent != at.Parent || there.From < 0 || !written.SameReading(index, stored, index) {
			return nil, false
		}
		placed[index].From, placed[index].To = there.From, there.To
	}
	return placed, true
}

func sameBlockReading(a, b *Node) bool {
	if a.Type != b.Type || a.Text != b.Text {
		return false
	}
	if IsTypedBlock(a.Type) && a.ID() != b.ID() {
		return false
	}
	if !attrsEqualButBlockID(a.Attrs, b.Attrs) || !sameWrittenMarks(sortedMarks(a.Marks), sortedMarks(b.Marks)) {
		return false
	}
	return slices.EqualFunc(a.Children, b.Children, sameBlockReading)
}

// blockPlacer lists a parse's blocks into read, each placed by the goldmark block it was
// converted from (convert). Every range is first an offset into source, the text the parse read
// past its front matter, and stored maps it to the markdown read.
type blockPlacer struct {
	source []byte
	read   *VersionRead
	stored func(int) int
	// item is the list item the blocks being placed stand in with no quote between, nil where
	// none does (the writer's itemBelowQuotes).
	item *Node
}

// document places doc's blocks. Its first child is the front matter where the parse read rest
// bytes of one, which no goldmark block holds and which ends at front, an offset into source
// counted back from its start. A document of no block holds one empty paragraph, which the writer
// lists where front matter stands before it, at its start, and lists nowhere in an empty document.
func (p *blockPlacer) document(doc *Node, root ast.Node, rest, front int) {
	children := doc.Children
	if rest > 0 && len(children) > 0 {
		index := p.add(children[0], -1)
		p.read.Blocks[index].From, p.read.Blocks[index].To = p.stored(-rest), p.stored(front)
		children = children[1:]
	}
	if root.FirstChild() == nil {
		if rest > 0 {
			for _, child := range children {
				p.place(p.add(child, -1), 0, 0)
			}
		}
		return
	}
	p.children(nil, children, root, -1, -1)
}

// children places blocks, the children of a node converted from container (or of the document
// where parent is nil), under the listed block at index above, and answers where the last of them
// ends in source. The conversion makes one block of each of container's blocks, and a container
// whose content needs one gets an empty paragraph it holds no bytes of ahead of them
// (emptyParagraphFirst). The writer writes that paragraph where its container's content would
// start, after any space its marker line holds (emptyAt). enclosing is where the typed block
// holding them ends, -1 where none does: a typed block no line of its own closes ends there.
func (p *blockPlacer) children(parent *Node, blocks []*Node, container ast.Node, above, enclosing int) int {
	to := -1
	written := blocks
	if len(blocks) == blockCount(container)+1 {
		written = blocks[1:]
		if p.listed(parent, blocks[0], 0) {
			at := p.emptyAt(container)
			p.place(p.add(blocks[0], above), at, at)
			to = at
		}
	}
	child := container.FirstChild()
	for index, block := range written {
		if child == nil {
			break
		}
		if end := p.block(parent, block, len(blocks)-len(written)+index, child, above, enclosing); end > to {
			to = end
		}
		child = child.NextSibling()
	}
	return to
}

// blockCount is how many blocks container holds. Goldmark's ChildCount can count a child twice
// (splitAtEvenEscapedPipes), so the children are counted one by one.
func blockCount(container ast.Node) int {
	count := 0
	for child := container.FirstChild(); child != nil; child = child.NextSibling() {
		count++
	}
	return count
}

// block places node, the child at position of parent, converted from goldmark block g, and every
// block it holds, and answers where node ends in source.
func (p *blockPlacer) block(parent, node *Node, position int, g ast.Node, above, enclosing int) int {
	listed := p.listed(parent, node, position)
	index, holder := -1, above
	if listed {
		index = p.add(node, above)
		holder = index
	}
	from, to := -1, -1
	switch g := g.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		from, to = p.paragraph(g)
	case *ast.Heading:
		from, to = p.heading(g)
	case *ast.ThematicBreak:
		from = g.Pos()
		to = p.lineContentEnd(from)
	case *ast.FencedCodeBlock:
		from, to = p.fencedCode(g)
	case *ast.CodeBlock:
		from, to = p.lines(g)
	case *typedDirective:
		from, to = g.opener, g.endWithin(enclosing)
		if listed && from >= 0 && to >= from {
			p.read.contents = append(p.read.contents, p.typedContent(g, from, to))
		}
		p.children(node, node.Children, g, holder, to)
	case *ast.Blockquote:
		item := p.item
		p.item = nil
		from = p.quoteStart(g.Pos())
		to = p.quoteMarkerLines(from, max(p.children(node, node.Children, g, holder, -1), p.lineContentEnd(from)))
		p.item = item
	case *extensionast.Footnote:
		from = g.Pos()
		to = max(p.children(node, node.Children, g, holder, -1), p.lineContentEnd(from))
	case *ast.List:
		from = g.Pos()
		item := g.FirstChild()
		for itemIndex, child := range node.Children {
			if item == nil {
				break
			}
			if end := p.block(node, child, itemIndex, item, holder, -1); end > to {
				to = end
			}
			item = item.NextSibling()
		}
	case *ast.ListItem:
		item := p.item
		p.item = node
		from = g.Pos()
		to = max(p.children(node, node.Children, g, holder, -1), p.lineContentEnd(from))
		p.item = item
	case *extensionast.Table:
		from = p.tableStart(g)
		to = p.table(node, g, from)
	}
	if listed {
		p.place(index, from, to)
	}
	return to
}

// listed reports whether node, the child at position of parent, is a block a writer lists: no
// list item, and no empty paragraph a list item or a typed block opens with that the writer
// writes nothing of (opensWithUnwrittenParagraph, holdsOnlyAnEmptyParagraph), as the writer
// leaves both out of its block offsets.
func (p *blockPlacer) listed(parent, node *Node, position int) bool {
	if node.Type == "list_item" {
		return false
	}
	if parent == nil || position != 0 || node.Type != "paragraph" || len(node.Children) > 0 {
		return true
	}
	switch {
	case parent.Type == "list_item":
		return len(parent.Children) == 1
	case IsTypedBlock(parent.Type) && len(parent.Children) > 1:
		return !opensWithAParagraph(parent.Type)
	case IsTypedBlock(parent.Type):
		return p.item == nil || itemWritesOnly(p.item, parent)
	}
	return true
}

// add appends node to the listing, placed nowhere until place places it, under the block at index
// above, and answers its index.
func (p *blockPlacer) add(node *Node, above int) int {
	if IsTypedBlock(node.Type) && node.ID() != "" {
		if p.read.typedIDs == nil {
			p.read.typedIDs = make(map[int]string)
		}
		p.read.typedIDs[len(p.read.Blocks)] = node.ID()
	}
	p.read.Blocks = append(p.read.Blocks, ReadBlock{Type: node.Type, From: -1, To: -1, Parent: above})
	p.read.nodes = append(p.read.nodes, node)
	return len(p.read.Blocks) - 1
}

// typedContent is where typed block g, standing from from to to in source, holds its content:
// from the start of the line after its opening line to the end of the last line before the line
// of its closing fence, without that line feed, or to to where no fence closes it.
func (p *blockPlacer) typedContent(g *typedDirective, from, to int) TypedBlockContent {
	content := min(p.nextLine(from), to)
	end := to
	if g.Closed && g.closer > from && g.closer <= len(p.source) {
		content = p.nextLine(from)
		end = max(content, bytes.LastIndexByte(p.source[:g.closer], '\n'))
	}
	return TypedBlockContent{Block: p.stored(from), From: p.stored(content), To: p.stored(end)}
}

// place sets the range of the listed block at index, from and to offsets into source, as offsets
// into the markdown read; a block placed nowhere keeps -1.
func (p *blockPlacer) place(index, from, to int) {
	if from < 0 || to < from {
		return
	}
	p.read.Blocks[index].From, p.read.Blocks[index].To = p.stored(from), p.stored(to)
}

// paragraph is where a paragraph's text stands: from its first line's first character past a
// task item's box, which the writer writes as its item's marker, to the end of its last line's
// text.
func (p *blockPlacer) paragraph(g ast.Node) (int, int) {
	lines := g.Lines()
	if lines.Len() == 0 {
		return -1, -1
	}
	from := p.skipBlanks(lines.At(0).Start, lines.At(0).Stop)
	if _, task := g.FirstChild().(*extensionast.TaskCheckBox); task && from+3 <= len(p.source) && p.source[from] == '[' {
		from = p.skipBlanks(from+3, lines.At(0).Stop)
	}
	return from, p.trimEnd(lines.At(lines.Len()-1).Stop, from)
}

// heading is where a heading stands: from its first `#`, or a setext heading's first line, to the
// end of its line, or of a setext heading's underline.
func (p *blockPlacer) heading(g *ast.Heading) (int, int) {
	from := g.Pos()
	if from < 0 || from >= len(p.source) {
		return p.lines(g)
	}
	if p.source[from] == '#' {
		return from, p.lineContentEnd(from)
	}
	lines := g.Lines()
	if lines.Len() == 0 {
		return from, p.lineContentEnd(from)
	}
	underline := p.nextLine(lines.At(lines.Len() - 1).Start)
	return from, p.lineContentEnd(underline)
}

// fencedCode is where a fenced code block stands: from its opening fence to the end of its
// closing fence's line, or of its last line where no fence closes it.
func (p *blockPlacer) fencedCode(g *ast.FencedCodeBlock) (int, int) {
	from := g.Pos()
	if from < 0 || from >= len(p.source) {
		return -1, -1
	}
	lines := g.Lines()
	last := p.lineContentEnd(from)
	next := p.nextLine(from)
	if lines.Len() > 0 {
		last = p.trimEnd(lines.At(lines.Len()-1).Stop, from)
		next = p.nextLine(lines.At(lines.Len() - 1).Start)
	}
	if next >= len(p.source) {
		return from, last
	}
	fence := p.source[from]
	at := next
	for at < len(p.source) && (p.source[at] == ' ' || p.source[at] == '\t' || p.source[at] == '>') {
		at++
	}
	if at < len(p.source) && p.source[at] == fence {
		return from, p.lineContentEnd(at)
	}
	return from, last
}

// lines is where a block of lines stands: from its first line's first character to its last
// line's end.
func (p *blockPlacer) lines(g ast.Node) (int, int) {
	lines := g.Lines()
	if lines.Len() == 0 {
		return -1, -1
	}
	from := p.skipBlanks(lines.At(0).Start, lines.At(0).Stop)
	return from, p.trimEnd(lines.At(lines.Len()-1).Stop, from)
}

// table answers where a table ends: its last row's line's end, and at least its delimiter row's,
// which follows the header row. The writer lists none of its rows, cells or cells' paragraphs.
// Both the delimiter row and a row that records no position of its own are found from start, the
// table's own first row (tableStart), not from g.Pos(): for a table on a later line of a list item
// g.Pos() stands on the item's first line, and a header-only table there would end at its header
// (testdata/corpus/task-form-checked-table.md holds a body row, which hid this).
func (p *blockPlacer) table(node *Node, g *extensionast.Table, start int) int {
	if start < 0 {
		start = g.Pos()
	}
	to := p.lineContentEnd(p.nextLine(start))
	row := g.FirstChild()
	for range node.Children {
		if row == nil {
			break
		}
		at := row.Pos()
		if _, header := row.(*extensionast.TableHeader); header || at < 0 {
			at = start
		}
		if end := p.lineContentEnd(at); end > to {
			to = end
		}
		row = row.NextSibling()
	}
	return to
}

// tableStart is where the writer lists a table: the leading pipe of its first row. g.Pos() is the
// content column of the container the table stands in, which for a table on a later line of a list
// item is on the item's own first line, past its marker, and not on the table at all
// (testdata/corpus/task-form-checked-table.md). Walking back from the first cell that holds a line
// to the pipe before it keeps the markers of the containers around it out, a quote's among them.
// A table whose first row holds no line keeps g.Pos().
func (p *blockPlacer) tableStart(g *extensionast.Table) int {
	row := g.FirstChild()
	if row == nil {
		return g.Pos()
	}
	for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
		lines := cell.Lines()
		if lines.Len() == 0 {
			continue
		}
		at := lines.At(0).Start
		back := at
		for back > 0 && (p.source[back-1] == ' ' || p.source[back-1] == '\t') {
			back--
		}
		if back > 0 && p.source[back-1] == '|' {
			return back - 1
		}
		return at
	}
	return g.Pos()
}

// emptyAt is where the writer writes the empty paragraph a container's content opens with: at the
// end of a typed block's next line where that line holds only its containers' prefix (else at
// that line's start), and at the end of any other container's first line, past the spaces after
// its marker. A container placed nowhere answers -1.
func (p *blockPlacer) emptyAt(container ast.Node) int {
	if directive, typed := container.(*typedDirective); typed {
		next := p.nextLine(directive.opener)
		if end := p.lineEnd(next); len(bytes.Trim(p.source[next:end], " \t>")) == 0 {
			return end
		}
		return next
	}
	if container.Pos() < 0 {
		return -1
	}
	return p.lineEnd(container.Pos())
}

// quoteStart is where the writer starts the quote whose marker stands at from: at its marker on
// the first of its lines holding more than the marker. A quote's marker-only lines ahead of its
// content are written before the writer records its start.
func (p *blockPlacer) quoteStart(from int) int {
	column := from - lineStart(p.source, from)
	for from+1 < len(p.source) && len(bytes.TrimRight(p.source[from+1:p.lineEnd(from)], " \t")) == 0 {
		next := p.nextLine(from)
		if next <= from || next+column >= len(p.source) || p.source[next+column] != '>' ||
			len(bytes.Trim(p.source[next:next+column], " \t>")) > 0 {
			break
		}
		from = next + column
	}
	return from
}

// lineEnd is where the line offset stands on ends: its line feed, or the source's end.
func (p *blockPlacer) lineEnd(offset int) int {
	for offset < len(p.source) && p.source[offset] != '\n' {
		offset++
	}
	return offset
}

// quoteMarkerLines is to, the end of the quote starting at from, moved past the lines right after
// it that hold only that quote's marker, behind the prefix its first line has before the marker
// (each container's marker kept, every other byte a space): those blank lines are the quote's, and
// the writer ends the quote after the last of them.
func (p *blockPlacer) quoteMarkerLines(from, to int) int {
	start := lineStart(p.source, from)
	prefix := make([]byte, from-start)
	for index, char := range p.source[start:from] {
		prefix[index] = ' '
		if char == '>' {
			prefix[index] = '>'
		}
	}
	for at := p.nextLine(to); at > to && at < len(p.source); at = p.nextLine(at) {
		end := p.lineEnd(at)
		line := p.source[at:end]
		if !bytes.HasPrefix(line, prefix) || len(line) == len(prefix) || line[len(prefix)] != '>' ||
			len(bytes.TrimRight(line[len(prefix)+1:], " \t")) > 0 {
			break
		}
		to = at + len(prefix) + 1
	}
	return to
}

// lineContentEnd is where the line at offset ends, before its line feed and the spaces, tabs and
// carriage returns before it.
func (p *blockPlacer) lineContentEnd(offset int) int {
	if offset < 0 {
		return -1
	}
	end := p.lineEnd(offset)
	return p.trimEnd(end, offset)
}

// nextLine is where the line after the one offset stands on starts, len(source) where none does.
func (p *blockPlacer) nextLine(offset int) int {
	return min(p.lineEnd(offset)+1, len(p.source))
}

// trimEnd is end moved back over line feeds, carriage returns, spaces and tabs, not past floor.
func (p *blockPlacer) trimEnd(end, floor int) int {
	for end > floor && (p.source[end-1] == '\n' || p.source[end-1] == '\r' || p.source[end-1] == ' ' || p.source[end-1] == '\t') {
		end--
	}
	return end
}

// skipBlanks is from moved on over spaces and tabs, not past limit.
func (p *blockPlacer) skipBlanks(from, limit int) int {
	for from < limit && (p.source[from] == ' ' || p.source[from] == '\t') {
		from++
	}
	return from
}
