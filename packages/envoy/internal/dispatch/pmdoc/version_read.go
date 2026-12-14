package pmdoc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/fnv"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	Blocks []ReadBlock
	nodes  []*Node
}

// ForMarkdown prevents a cached parse of another spelling or line ending from being shared.
func (r *VersionRead) ForMarkdown(markdown string) *VersionRead {
	if r == nil || r.Markdown != markdown {
		return nil
	}
	return r
}

// ReadBlock is one block of a VersionRead: its node type, where it stands in the markdown read as
// a writer's block offsets cut a block (BlockOffset), and the index in Blocks of the nearest
// listed block holding it, -1 at the top level. From and To are -1 for a block the bytes hold
// none of.
type ReadBlock struct {
	Type     string
	From, To int
	Parent   int
}

// ReadVersion reads markdown, a stored version's bytes, whole: one read, as a stored rendering is
// read back (ParseRendering), minting no block id. Every range is a byte offset into markdown,
// its line endings and the byte order mark it may start with included. Markdown the parser
// refuses is that refusal.
func ReadVersion(markdown string) (*VersionRead, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: readBackBudget(), at: fromStart})
	if err != nil {
		return nil, err
	}
	return placeVersion(markdown, reading), nil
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

// ReadsAs reports whether r's block i reads as node, as SameReading compares two blocks.
func (r *VersionRead) ReadsAs(i int, node *Node) bool { return sameBlockReading(r.nodes[i], node) }

// ReadingDigests is a digest of each block's reading, by its index in Blocks. Two blocks that read
// the same (SameReading) have one digest, so a caller can group blocks by digest before it
// compares readings. Blocks of one digest can still read otherwise: the digest leaves out every
// node attribute but a typed block's id, and the attributes of strong and emphasis marks, so only
// SameReading decides.
func (r *VersionRead) ReadingDigests() []uint64 {
	memo := make(map[*Node]uint64, len(r.nodes))
	digests := make([]uint64, len(r.nodes))
	for index, node := range r.nodes {
		digests[index] = readingDigest(node, memo)
	}
	return digests
}

// readingDigest digests what sameBlockReading compares of node, less node attributes and the
// attributes of strong and emphasis marks, its children through their own digests, each node once
// (memo), so the digests of every block of a read cost one pass over its tree.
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
	for _, mark := range sortedMarks(node.Marks) {
		field(mark.Type)
		if mark.Type != "strong" && mark.Type != "emphasis" {
			encoded, _ := json.Marshal(jsonSafeAttrs(mark.Attrs.asMap(mark.Type, false)))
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

// placeVersion lists reading's blocks as the writer lists them (engineBlockOffsets), each placed
// in markdown, the bytes read.
func placeVersion(markdown string, reading engineReading) *VersionRead {
	read := &VersionRead{Markdown: markdown}
	spans := make(map[string]mdengine.BlockSpan, len(reading.spans))
	for _, span := range reading.spans {
		spans[pathKey(span.Path)] = span
	}
	placer := versionPlacer{source: []byte(markdown), spans: spans, read: read}
	placer.children(reading.doc, nil, -1, -1, nil)
	return read
}

func pathKey(path []int) string {
	var key []byte
	for index, step := range path {
		if index > 0 {
			key = append(key, '.')
		}
		key = strconv.AppendInt(key, int64(step), 10)
	}
	return string(key)
}

// versionPlacer lists a read's blocks into read, each placed where the writer places the block it
// writes: the parser's place of the syntax node the block was read from (the engine's block
// spans), but for the places a writer and the parser put otherwise. A quote starts on its first
// line holding more than its marker; a task item's first paragraph starts past its box, where the
// parser leaves it on the box when the paragraph opens with a hard break; and a list, a list item
// or a footnote definition ends where its last block ends: the parser runs such a container on
// over the marker lines and blank lines after its last block, which the writer writes as the
// space between its container's blocks. A quote's own marker lines after its last block are its
// own, and the writer ends the quote after them, as the parser does, but before the line ending
// the parser can take into the quote where a container around it goes on.
type versionPlacer struct {
	source []byte
	spans  map[string]mdengine.BlockSpan
	read   *VersionRead
}

// children places parent's blocks, at path, under the listed block at index above, and answers
// where the last of them ends, -1 where none is placed. parentFrom is where parent starts, -1 for
// the document; item is the list item they stand in with no quote between, nil where none does.
func (p *versionPlacer) children(parent *Node, path []int, above, parentFrom int, item *Node) int {
	to := -1
	for index, child := range parent.Children {
		if isInlineNodeType(child.Type) {
			continue
		}
		childPath := append(path[:len(path):len(path)], index)
		if end := p.block(parent, child, index, childPath, above, parentFrom, item); end > to {
			to = end
		}
	}
	return to
}

// block places node, the child at index of parent, and every block it holds, and answers where
// node ends.
func (p *versionPlacer) block(parent, node *Node, index int, path []int, above, parentFrom int, item *Node) int {
	listed := node.Type != "list_item" && !writesNothingOf(parent, node, index, item)
	at, holder := -1, above
	if listed {
		at = len(p.read.Blocks)
		p.read.Blocks = append(p.read.Blocks, ReadBlock{Type: node.Type, From: -1, To: -1, Parent: above})
		p.read.nodes = append(p.read.nodes, node)
		holder = at
	}
	from, to := -1, -1
	if span, placed := p.spans[pathKey(path)]; placed {
		from, to = span.From, span.To
	}
	switch node.Type {
	case "table", "paragraph", "heading", "code_block", "hr", "frontmatter":
	default:
		inner := item
		switch node.Type {
		case "blockquote":
			inner = nil
		case "list_item":
			inner = node
		}
		end := p.children(node, path, holder, from, inner)
		if node.Type != "blockquote" && !IsTypedBlock(node.Type) && end >= 0 {
			to = end
		}
		if node.Type == "blockquote" && from >= 0 {
			from = p.quoteStart(from)
			for to > from && (p.source[to-1] == '\n' || p.source[to-1] == '\r') {
				to--
			}
		}
	}
	if node.Type == "paragraph" && index == 0 && parent.Type == "list_item" && from >= 0 {
		if _, task := attrsOf[ListItemAttrs](parent.Attrs.Core).Checked.Get(); task {
			from = p.pastTaskBox(from)
		}
	}
	if from < 0 && node.Type == "paragraph" && len(node.Children) == 0 && parentFrom >= 0 {
		from = p.emptyAt(parent, parentFrom)
		to = from
	}
	if listed {
		p.read.Blocks[at].From, p.read.Blocks[at].To = from, to
	}
	return to
}

// writesNothingOf reports whether node, the child at index of parent, is an empty paragraph the
// writer writes nothing of and lists nowhere: a document's only block, one a list item of more
// blocks opens with, or one a typed block opens with whose writing leaves it out
// (engineBlockOffsets).
func writesNothingOf(parent, node *Node, index int, item *Node) bool {
	if index != 0 || node.Type != "paragraph" || len(node.Children) != 0 {
		return false
	}
	if parent.Type == "doc" {
		return len(parent.Children) == 1
	}
	return parent.Type == "list_item" && len(parent.Children) > 1 ||
		IsTypedBlock(parent.Type) && (len(parent.Children) > 1 && opensWithAParagraph(parent.Type) ||
			len(parent.Children) == 1 && item != nil && !itemWritesOnly(item, parent))
}

// pastTaskBox is where a task item's first paragraph starts in the writer's listing, where the
// read placed it at from: past the box `[ ]`, `[x]` or `[X]` and the space after it, where it
// stands there.
func (p *versionPlacer) pastTaskBox(from int) int {
	box := p.source[from:min(from+4, len(p.source))]
	if len(box) == 4 && box[0] == '[' && box[2] == ']' && box[3] == ' ' && (box[1] == ' ' || box[1] == 'x' || box[1] == 'X') {
		return from + 4
	}
	return from
}

// quoteStart is where the writer starts the quote whose marker stands at from: on the first of its
// lines holding more than the marker, at that line's marker. A quote whose lines all hold only the
// marker starts at its first.
func (p *versionPlacer) quoteStart(from int) int {
	column := from - p.lineStart(from)
	at := from
	for p.markerOnly(at) {
		next := p.lineEnd(at) + 1
		if next+column >= len(p.source) || p.source[next+column] != '>' ||
			len(bytes.Trim(p.source[next:next+column], " \t>")) > 0 {
			return from
		}
		at = next + column
	}
	return at
}

// markerOnly reports whether the line of the quote marker at at holds nothing after the marker.
func (p *versionPlacer) markerOnly(at int) bool {
	return len(bytes.TrimRight(p.source[at+1:p.lineEnd(at)], " \t\r")) == 0
}

// emptyAt is where the writer writes the empty paragraph parent, which starts at from, holds alone:
// at the end of a typed block's next line, and at the end of any other container's first line.
func (p *versionPlacer) emptyAt(parent *Node, from int) int {
	end := p.lineEnd(from)
	if IsTypedBlock(parent.Type) && end < len(p.source) {
		end = p.lineEnd(end + 1)
	}
	if end > from && p.source[end-1] == '\r' {
		end--
	}
	return end
}

// lineStart is where the line offset stands on starts.
func (p *versionPlacer) lineStart(offset int) int {
	for offset > 0 && p.source[offset-1] != '\n' {
		offset--
	}
	return offset
}

// lineEnd is where the line offset stands on ends: its line feed, or the source's end.
func (p *versionPlacer) lineEnd(offset int) int {
	for offset < len(p.source) && p.source[offset] != '\n' {
		offset++
	}
	return offset
}
