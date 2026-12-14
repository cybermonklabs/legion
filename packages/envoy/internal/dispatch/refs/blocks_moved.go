package refs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SourceSyntax is the syntax tree a caller already read of a version's markdown, beside the exact
// Markdown it read, under the policy a write reads its stored rendering by
// (pmdoc.ParseRenderingWithSyntax). PlanBlocks takes the tree only where Markdown is the version's
// markdown byte for byte, and never changes it.
type SourceSyntax struct {
	Markdown string
	Tree     *pmdoc.SyntaxNode
}

// ReadingCounts is how the plan answered the blocks whose reading in place it compared: Same and
// Different are comparisons made, Unknown is a block it could not place or read in place, which
// keeps the byte rule, and Ambiguous is a placement its parents left on more than one node.
type ReadingCounts struct {
	Same, Different, Unknown, Ambiguous int
}

// ReadingCounts is how the plan answered the readings it compared (ReadingCounts).
func (b BlockIndexing) ReadingCounts() ReadingCounts {
	return b.readings
}

// indexedSource is what an indexing read of the version it indexed: its markdown, its whole
// syntax tree where it had one, and each top-level block it read alone by id. The next indexing
// of the document in the same transaction reads its earlier version from it (BlockIndex.source).
// definitions says the markdown may define a link (`]:`), which a bracketed text read alone
// would lose (readsAloneAsInPlace).
type indexedSource struct {
	version     int
	markdown    string
	syntax      *pmdoc.SyntaxNode
	definitions bool
	alone       map[string]aloneRead
}

// newIndexedSource is the source an indexing of version number, markdown, reads: with current's
// tree only where current was read of exactly these bytes.
func newIndexedSource(number int, markdown string, current *SourceSyntax) *indexedSource {
	source := &indexedSource{version: number, markdown: markdown, definitions: strings.Contains(markdown, "]:"), alone: map[string]aloneRead{}}
	if current != nil && current.Tree != nil && current.Markdown == markdown {
		source.syntax = current.Tree
	}
	return source
}

// aloneRead is a top-level block's text read alone (readAlone): source, the text after the blank
// line it is read after, the sum of the text, the syntax tree of source, and whether nothing of
// its reading depends on what stands outside it (readsAloneAsInPlace).
type aloneRead struct {
	source, sum string
	tree        *pmdoc.SyntaxNode
	safe        bool
}

type movedBlock struct {
	position int
	previous storedBlock
}

type blockReading uint8

const (
	readingUnknown blockReading = iota
	readingSame
	readingDifferent
)

// movedReadings answers, for each of moved, whether the block reads the same in its place now as
// it read in its place at the version the index stands at. A block's bytes hold the prefix its
// containers write on its later lines, so the same bytes in another container can split that
// prefix otherwise, and other bytes can spell the same tree.
//
// The earlier block is placed by identity: down its row's parents from the top-level block that
// holds it, each step the one node under the step above whose bytes are the row's. A step its
// bytes leave on nodes that read apart decides nothing. Its reading comes from the earlier
// version's syntax tree that an indexing before this one in the transaction kept, else from that
// top-level block's recorded text read alone, which is its slice of the version only where the
// sum of the text is its row's. The block's reading now is the node spanning its bytes in this
// version's syntax tree, the caller's (current) where it is of these bytes, else in its top-level
// block's slice read alone. A text read alone counts only where nothing outside it bears on its
// reading (readsAloneAsInPlace).
//
// Each block whose reading cannot be had keeps the byte rule and is counted Unknown: a pass that
// covers a version no pass indexed, whose block no reading of the indexed version can stand for; a
// row with no node or a broken chain of parents; a recorded text that is not the indexed slice; a
// text the parser refuses; no node spanning the bytes. An engine failure is the error.
func (b *BlockIndexing) movedReadings(ctx context.Context, q store.Queryer, index BlockIndex, source *indexedSource,
	nodes []model.ArtifactBlock, parents []int, moved []movedBlock) ([]blockReading, error) {
	answers := make([]blockReading, len(moved))
	if index.stand.latestIndexed == nil || *index.stand.latestIndexed != b.version-1 {
		b.readings.Unknown += len(moved)
		return answers, nil
	}
	held := index.source
	if held != nil && held.version != b.version-1 {
		held = nil
	}
	chains := make([][]string, len(moved))
	var cold []string
	for at, block := range moved {
		chain, ok := rowChain(index.blocks, nodes[block.position].ID)
		if !ok {
			continue
		}
		chains[at] = chain
		top := chain[0]
		if held != nil && (held.syntax != nil || held.alone[top].sum == index.blocks[top].sum) {
			continue
		}
		if !slices.Contains(cold, top) {
			cold = append(cold, top)
		}
	}
	recorded, err := newestTexts(ctx, q, b.artifactID, cold)
	if err != nil {
		return nil, err
	}
	var earlierMarkdown string
	if len(cold) > 0 {
		if held != nil {
			earlierMarkdown = held.markdown
		} else if earlierMarkdown, err = versionMarkdown(ctx, q, b.artifactID, b.version-1); err != nil {
			return nil, err
		}
	}
	earlier := map[string]aloneRead{}
	definitions := strings.Contains(earlierMarkdown, "]:")
	for _, top := range cold {
		text, found := recorded[top]
		if !found || BlockTextSum(text) != index.blocks[top].sum || !standsAloneWherever(earlierMarkdown, text) {
			continue
		}
		read, err := readAlone(text, definitions)
		if err != nil {
			return nil, err
		}
		earlier[top] = read
	}
	for at, block := range moved {
		var then, now *pmdoc.SyntaxNode
		if chains[at] != nil {
			var ambiguous bool
			then, ambiguous = placeEarlier(held, earlier, index.blocks, chains[at])
			if ambiguous {
				b.readings.Ambiguous++
			}
		}
		if then != nil {
			now, err = readNow(source, nodes, parents, block.position)
			if err != nil {
				return nil, err
			}
		}
		switch {
		case then == nil || now == nil:
			b.readings.Unknown++
		case sameReading(then, now):
			answers[at] = readingSame
			b.readings.Same++
		default:
			answers[at] = readingDifferent
			b.readings.Different++
		}
	}
	return answers, nil
}

// readNow is the node spanning the block at position in this version: in the caller's syntax
// tree where it is of these bytes, else in its top-level block's slice read alone, nil where no
// node spans it, the slice does not stand alone in place (standsAlone) or it does not read alone
// as in place.
func readNow(source *indexedSource, nodes []model.ArtifactBlock, parents []int, position int) (*pmdoc.SyntaxNode, error) {
	block := nodes[position]
	if source.syntax != nil {
		return spanningNode(source.syntax, source.markdown, block.From, block.To), nil
	}
	top := position
	for parents[top] >= 0 {
		top = parents[top]
	}
	container := nodes[top]
	read, found := source.alone[container.ID]
	if !found {
		text := source.markdown[container.From:container.To]
		read = aloneRead{sum: BlockTextSum(text)}
		if standsAlone(source.markdown, container.From) {
			var err error
			if read, err = readAlone(text, source.definitions); err != nil {
				return nil, err
			}
		}
		source.alone[container.ID] = read
	}
	if !read.safe {
		return nil, nil
	}
	return spanningNode(read.tree, read.source, block.From-container.From+1, block.To-container.From+1), nil
}

// placeEarlier places the earlier block chain names, its top-level block first, in the indexed
// version: in held's whole syntax tree where it kept one, else in the top-level block's text read
// alone (held's, or earlier's), the top-level block standing for the whole of that text. It
// answers nil where any step finds no node, the text does not read alone as in place, or a step's
// nodes read apart, which ambiguous then reports.
func placeEarlier(held *indexedSource, earlier map[string]aloneRead, rows map[string]storedBlock, chain []string) (*pmdoc.SyntaxNode, bool) {
	top := chain[0]
	var text string
	var node *pmdoc.SyntaxNode
	switch read, alone := held.aloneOf(top, rows[top].sum); {
	case held != nil && held.syntax != nil:
		text, node = held.markdown, held.syntax
	case alone:
		if !read.safe {
			return nil, false
		}
		text, node = read.source, spanningNode(read.tree, read.source, 1, len(read.source))
		chain = chain[1:]
	default:
		read, found := earlier[top]
		if !found || !read.safe {
			return nil, false
		}
		text, node = read.source, spanningNode(read.tree, read.source, 1, len(read.source))
		chain = chain[1:]
	}
	for _, id := range chain {
		if node == nil {
			return nil, false
		}
		matches := nodesHolding(node, text, rows[id].sum, node.Type == "root")
		switch {
		case len(matches) == 0:
			return nil, false
		case len(matches) > 1:
			for _, match := range matches[1:] {
				if !sameReading(matches[0], match) {
					return nil, true
				}
			}
		}
		node = matches[0]
	}
	return node, false
}

// aloneOf is the top-level block id held read alone, where it is held and its text's sum is sum.
func (s *indexedSource) aloneOf(id, sum string) (aloneRead, bool) {
	if s == nil {
		return aloneRead{}, false
	}
	read, found := s.alone[id]
	return read, found && read.sum == sum
}

// nodesHolding is each node under root, root itself aside, whose bytes in text, or its own bytes
// (ownEnd), have the sum sum, the outermost of those that share their bytes, and only root's own
// children where children is true. A list item is no block of the index, so a list is the node
// its bytes name.
func nodesHolding(root *pmdoc.SyntaxNode, text, sum string, children bool) []*pmdoc.SyntaxNode {
	var matches []*pmdoc.SyntaxNode
	var hex blockSumHex
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		if node == root {
			return true
		}
		if node.Type != "listItem" && node.From >= 0 && node.From <= node.To && node.To <= len(text) {
			blockTextSum(&hex, text[node.From:node.To])
			held := string(hex[:]) == sum
			if end := ownEnd(text, node.From, node.To); !held && end < node.To {
				blockTextSum(&hex, text[node.From:end])
				held = string(hex[:]) == sum
			}
			if held {
				matches = append(matches, node)
				return false
			}
		}
		return !children
	})
	return matches
}

// rowChain is the ids from the top-level block that holds block down to block, by the parents the
// index's rows name, and false where a row is missing, names no node, or the chain goes round.
func rowChain(rows map[string]storedBlock, block string) ([]string, bool) {
	chain := []string{block}
	for id := block; ; {
		row, found := rows[id]
		if !found || row.node == "" || len(chain) > len(rows) {
			return nil, false
		}
		if row.parent == "" {
			break
		}
		chain = append(chain, row.parent)
		id = row.parent
	}
	slices.Reverse(chain)
	return chain, true
}

// newestTexts is the newest text document_block_texts records of each of blocks of artifactID, by
// id; a block whose newest row deletes it has none.
func newestTexts(ctx context.Context, q store.Queryer, artifactID string, blocks []string) (map[string]string, error) {
	texts := make(map[string]string, len(blocks))
	if len(blocks) == 0 {
		return texts, nil
	}
	rows, err := q.Query(ctx, `
		select distinct on (t.block_id) t.block_id, t.text from document_block_texts t
		where t.artifact_id = $1 and t.block_id = any($2::text[])
		order by t.block_id, t.version desc
	`, artifactID, blocks)
	if err != nil {
		return nil, fmt.Errorf("read the recorded texts of blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var text *string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, fmt.Errorf("read a recorded text of a block of %s: %w", artifactID, err)
		}
		if text != nil {
			texts[id] = *text
		}
	}
	return texts, rows.Err()
}

// versionMarkdown is the stored markdown of version number of artifactID, "" where the version
// is absent or holds none.
func versionMarkdown(ctx context.Context, q store.Queryer, artifactID string, number int) (string, error) {
	var markdown *string
	err := q.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, number).Scan(&markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the markdown of version %d of %s: %w", number, artifactID, err)
	}
	if markdown == nil {
		return "", nil
	}
	return *markdown, nil
}

// standsAlone reports whether a top-level block starting at offset at of markdown starts its line
// at the document's start, or after a blank line where the last non-blank line before it is
// indented less than four columns, in a document that opens no front matter. Only there does it
// read as it reads alone after a blank line (readAlone): its line's indentation sets its content
// columns, fence indentation and tab stops; a line right before it can take it as its own; after
// indented code, even past blank lines, the engine reads an ordered list from 2 or an empty item
// as a paragraph's text (the corpus files lists-after-code-after-a-quote.md and
// empty-items-in-a-quote-after-indented-code.md);
// and a `---` opening the document reads the whole document otherwise.
func standsAlone(markdown string, at int) bool {
	if strings.HasPrefix(strings.TrimPrefix(markdown, "\ufeff"), "---") {
		return false
	}
	if at == 0 {
		return true
	}
	if markdown[at-1] != '\n' {
		return false
	}
	before := markdown[:at-1]
	if strings.TrimRight(before[strings.LastIndexByte(before, '\n')+1:], " \t\r") != "" {
		return false
	}
	before = strings.TrimRight(before, " \t\r\n")
	column := 0
	for _, c := range []byte(before[strings.LastIndexByte(before, '\n')+1:]) {
		switch c {
		case ' ':
			column++
		case '\t':
			column += 4 - column%4
		default:
			return true
		}
		if column >= 4 {
			return false
		}
	}
	return true
}

// standsAloneWherever reports whether text stands in markdown and stands alone there (standsAlone)
// wherever it stands, so that a block of those bytes stood alone wherever in markdown it stood.
func standsAloneWherever(markdown, text string) bool {
	found := false
	for at := 0; text != "" && at < len(markdown); {
		index := strings.Index(markdown[at:], text)
		if index < 0 {
			break
		}
		if !standsAlone(markdown, at+index) {
			return false
		}
		found, at = true, at+index+1
	}
	return found
}

// readAlone reads text, a top-level block's bytes, alone after a blank line, under the policy the
// write reads its stored rendering by (pmdoc.ParseRenderingWithSyntax), the one its syntax tree
// was read under: after a blank line, as it stands in place (standsAlone), a thematic break `---`
// reads as one rather than as front matter. definitions says its document may define a link. A
// text the parser refuses reads as no tree; an engine failure is the error.
func readAlone(text string, definitions bool) (aloneRead, error) {
	read := aloneRead{source: "\n" + text, sum: BlockTextSum(text)}
	_, tree, err := pmdoc.ParseRenderingWithSyntax(read.source)
	if err != nil {
		if pmdoc.EngineFailed(err) {
			return aloneRead{}, err
		}
		return read, nil
	}
	read.tree, read.safe = tree, readsAloneAsInPlace(text, tree, definitions)
	return read, nil
}

// readsAloneAsInPlace reports whether a top-level block's text read alone, tree, reads as it does
// in its document, which may define a link where definitions is true. A footnote call reads as a
// reference only beside its definition, and a reference link or picture only beside its link's;
// either reads as text alone. So a text that holds a footnote's `[^`, or brackets in a document
// that may define a link, reads alone as no evidence.
func readsAloneAsInPlace(text string, tree *pmdoc.SyntaxNode, definitions bool) bool {
	if tree == nil || strings.Contains(text, "[^") {
		return false
	}
	safe := true
	pmdoc.WalkSyntax(tree, func(node *pmdoc.SyntaxNode) bool {
		switch node.Type {
		case "definition", "linkReference", "imageReference", "footnoteReference", "footnoteDefinition", "yaml":
			safe = false
		case "text":
			if definitions && node.Value != nil && strings.Contains(*node.Value, "[") && strings.Contains(*node.Value, "]") {
				safe = false
			}
		}
		return safe
	})
	return safe
}

// spanningNode is the outermost node below tree's root that spans from to to in text exactly, or
// whose own bytes do (ownEnd), nil for none: a list of one item spans the bytes its item does,
// and the list is the block.
func spanningNode(tree *pmdoc.SyntaxNode, text string, from, to int) *pmdoc.SyntaxNode {
	if tree == nil {
		return nil
	}
	var found *pmdoc.SyntaxNode
	pmdoc.WalkSyntax(tree, func(node *pmdoc.SyntaxNode) bool {
		if found != nil || node.From > to || node.To >= 0 && node.To < from {
			return false
		}
		if node != tree && node.From == from &&
			(node.To == to || node.To > to && node.To <= len(text) && ownEnd(text, node.From, node.To) == to) {
			found = node
			return false
		}
		return true
	})
	return found
}

// ownEnd is where the bytes from from to to in text end once the lines closing them that hold
// nothing but container markers and spaces are left out. The parser ends a list in a quote that
// another block follows on the `>` of the blank line between the two, a line no block holds,
// where the index's offsets end the list at its last item.
func ownEnd(text string, from, to int) int {
	for to > from {
		line := strings.LastIndexByte(text[from:to], '\n')
		if line < 0 || strings.TrimLeft(text[from+line+1:to], "> \t") != "" {
			break
		}
		to = from + line
		if to > from && text[to-1] == '\r' {
			to--
		}
	}
	return to
}

// sameReading reports whether two syntax nodes read as one tree: the same node with the same
// fields and the same children, all the way down, wherever each stands.
func sameReading(a, b *pmdoc.SyntaxNode) bool {
	x, y := *a, *b
	x.From, x.To, x.Data, x.Children = 0, 0, nil, nil
	y.From, y.To, y.Data, y.Children = 0, 0, nil, nil
	return reflect.DeepEqual(x, y) && slices.EqualFunc(a.Children, b.Children, func(c, d pmdoc.SyntaxNode) bool {
		return sameReading(&c, &d)
	})
}
