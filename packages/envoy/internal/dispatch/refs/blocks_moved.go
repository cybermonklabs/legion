package refs

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"reflect"
	"slices"
	"strings"
	"time"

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
// keeps the byte rule, or takes the version where the pass crosses versions no pass indexed
// (gapReadings), and Ambiguous is a placement its parents, or a group of siblings that read
// alike, left on more than one node.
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

// blockReading is how the plan answered one block's reading in place. readingUnproved is a block
// whose reading a pass over versions no pass indexed could not carry to this version
// (gapReadings): it takes this version even where its bytes are its row's, since a version in
// between may have changed them and another restored them.
type blockReading uint8

const (
	readingUnknown blockReading = iota
	readingSame
	readingDifferent
	readingUnproved
)

// historicalRead is what one parse of a stored version gives the reads that cross versions no
// pass indexed: the version's source with its syntax tree (nil where the parser refuses it), the
// text of each block as the renderer cuts it by block id, the first block of each id, the set of
// every block's text, and each typed block its markdown names by its saved id, nil for an id it
// names twice. A typed block's id is the only identity a stored version names, so it is the only
// one these reads take from it. Nothing changes a historicalRead once it is made: VersionTexts
// shares one among concurrent requests.
type historicalRead struct {
	source *indexedSource
	texts  map[string]string
	bodies map[string]struct{}
	native map[string]*pmdoc.SyntaxNode
}

// historicalSyntax is source's read with only its syntax tree and the typed blocks it names.
func historicalSyntax(source *indexedSource) *historicalRead {
	read := &historicalRead{source: source, native: map[string]*pmdoc.SyntaxNode{}}
	if source.syntax != nil {
		pmdoc.WalkSyntax(source.syntax, func(node *pmdoc.SyntaxNode) bool {
			if node.Type == "containerDirective" {
				if id := node.Attributes["id"]; id != nil && *id != "" {
					if _, repeated := read.native[*id]; repeated {
						read.native[*id] = nil
					} else {
						read.native[*id] = node
					}
				}
			}
			return true
		})
	}
	return read
}

// readHistoricalVersion parses version number's stored markdown once, under the policy a write
// reads its stored rendering by (pmdoc.ParseRenderingWithSyntax), and renders that same tree with
// its block offsets, as the block index cuts a version (versionBlockOffsets). A version the parser
// or the renderer refuses reads as no syntax tree and no block; an engine failure is the error.
func readHistoricalVersion(number int, markdown string) (*historicalRead, error) {
	doc, syntax, err := pmdoc.ParseRenderingWithSyntax(markdown)
	if err != nil {
		if pmdoc.EngineFailed(err) {
			return nil, err
		}
		return historicalSyntax(newIndexedSource(number, markdown, nil)), nil
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(doc)
	if err != nil {
		if pmdoc.EngineFailed(err) {
			return nil, err
		}
		return historicalSyntax(newIndexedSource(number, markdown, nil)), nil
	}
	source := newIndexedSource(number, markdown, nil)
	source.syntax = syntax
	read := historicalSyntax(source)
	read.texts = make(map[string]string, len(offsets))
	read.bodies = make(map[string]struct{}, len(offsets))
	for _, block := range offsets {
		body := rendered[block.From:block.To]
		if _, found := read.texts[block.ID]; !found {
			read.texts[block.ID] = body
		}
		read.bodies[body] = struct{}{}
	}
	return read, nil
}

// historicalBodies is the text of every block of a version's stored markdown, as
// versionBlockTexts cuts it, nil for a version the parser or the renderer refuses, with an engine
// failure the error rather than a version that holds no block: a pass that reads a version only to
// date texts fails and is retried rather than dating past it.
func historicalBodies(markdown string) (map[string]struct{}, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err == nil {
		var rendered string
		var offsets []pmdoc.BlockOffset
		if rendered, offsets, err = pmdoc.RenderWithBlockOffsets(tree); err == nil {
			bodies := make(map[string]struct{}, len(offsets))
			for _, offset := range offsets {
				bodies[rendered[offset.From:offset.To]] = struct{}{}
			}
			return bodies, nil
		}
	}
	if pmdoc.EngineFailed(err) {
		return nil, err
	}
	return nil, nil
}

// blockDate is, for one text of this version, the version that text stands since (textSince's
// rule) and that version's time, with last the newest version found holding it so far.
type blockDate struct {
	version, last int
	at            time.Time
}

// gapFrom is the version i stands at where a pass at version crosses versions no pass indexed and i
// holds rows to carry across them (gapReadings), and false otherwise: an index one version behind
// is compared as movedReadings compares it, and one that recorded no indexing, or stands at or past
// version, keeps the byte rule.
func (i BlockIndex) gapFrom(version int) (int, bool) {
	if i.stand.latestIndexed == nil || *i.stand.latestIndexed >= version-1 || len(i.blocks) == 0 {
		return 0, false
	}
	return *i.stand.latestIndexed, true
}

// historyBytes is how many bytes of stored markdown a pass at version over the versions from first
// parses (gapReadings): each version's markdown, but for one that repeats the version right before
// it, whose parse the pass takes again. It reads only their lengths.
func historyBytes(ctx context.Context, q store.Queryer, artifactID string, first, version int) (int64, error) {
	var bytes int64
	if err := q.QueryRow(ctx, `
		select coalesce(sum(octet_length(markdown)), 0) from (
			select number, markdown, lag(number) over byNumber as before, lag(markdown) over byNumber as previous
			from artifact_versions where artifact_id = $1::uuid and number >= $2 and number < $3
			window byNumber as (order by number)
		) history
		where markdown is not null and (previous is null or number <> before + 1 or markdown <> previous)
	`, artifactID, first, version).Scan(&bytes); err != nil {
		return 0, fmt.Errorf("read the size of the versions of %s no pass indexed before %d: %w", artifactID, version, err)
	}
	return bytes, nil
}

// gapReadings answers every block of this version that the index holds a row of, for a pass over
// versions no pass indexed (the index stands at latestIndexed, below the version before this one):
// a version that changed a block and one that restored its bytes leave the row's sum as it was, so
// neither the sum nor a comparison with the indexed version alone says the block went unchanged.
// Each row is placed at the indexed version as movedReadings places it, down its parents by the
// sums the rows hold, a typed block by its saved id too, and then carried through each later
// version in turn: a typed block to the one node there naming its id, where that node reads as it
// read before; any other block to a child of its parent's place reading as it read, where its
// parent was carried and as many children of the parent read that way as before, so identical
// siblings stand for one another as a group and none is placed by its order. A block whose bytes
// moved (moved) is then compared in its place now with where it was carried, as movedReadings
// compares it, and counted; any other block carried to the version before this one keeps its row.
// A block that is not carried that far - a version absent, holding no markdown or refused, a place
// its parent or a group leaves open, a reading that changed - is unproved and takes this version
// as a changed block does, and among moved blocks it counts Unknown, and Ambiguous too where a
// group or a step of its parents left more than one node.
//
// The same read dates each text this version holds by the versions it crossed (gapDates,
// planTextSince), so no version is parsed twice: a version is parsed with its syntax tree while some
// row is still carried and without it once none is. Only the version before and the version being
// read stay in memory. An engine failure on any version is the error, so the reconciliation tries
// the pass again rather than taking that version as one that proves nothing. A writer's own request
// runs this pass only over history within its budget (VersionBlocks.HistoryBudget, historyBytes),
// which PlanBlocks checks before any of it is read.
func (b *BlockIndexing) gapReadings(ctx context.Context, q store.Queryer, index BlockIndex, source *indexedSource,
	nodes []model.ArtifactBlock, parents []int, moved []movedBlock) ([]blockReading, error) {
	first := *index.stand.latestIndexed
	b.gapDates = make(map[string]blockDate, len(nodes))
	for _, block := range nodes {
		b.gapDates[source.markdown[block.From:block.To]] = blockDate{version: b.version, at: b.versionAt}
	}
	rows, err := q.Query(ctx, `
		select number, markdown, created_at from artifact_versions
		where artifact_id = $1 and number >= $2 and number < $3 order by number
	`, b.artifactID, first, b.version)
	if err != nil {
		return nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", b.artifactID, b.version, err)
	}
	defer rows.Close()
	var previous *historicalRead
	var previousGroups *historyGroups
	var previousBodies map[string]struct{}
	var previousMarkdown *string
	var places map[string]*pmdoc.SyntaxNode
	ambiguous := map[string]bool{}
	numberBefore, lastTextVersion := first-1, 0
	for rows.Next() {
		var number int
		var markdown *string
		var created time.Time
		if err := rows.Scan(&number, &markdown, &created); err != nil {
			return nil, fmt.Errorf("read a version of %s no pass indexed: %w", b.artifactID, err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		consecutive := number == numberBefore+1
		numberBefore = number
		if number == first && index.source != nil && index.source.version == first {
			markdown = &index.source.markdown
		}
		// The parse of identical bytes is identical, so a repeated version moves no place.
		repeated := consecutive && markdown != nil && previousMarkdown != nil && *markdown == *previousMarkdown
		read, bodies := previous, previousBodies
		switch {
		case repeated:
		case markdown == nil:
			read, bodies = nil, nil
		case consecutive && (number == first || places != nil):
			if read, err = readHistoricalVersion(number, *markdown); err != nil {
				return nil, err
			}
			bodies = read.bodies
		default:
			read = nil
			if bodies, err = historicalBodies(*markdown); err != nil {
				return nil, err
			}
		}
		if number > first && markdown != nil {
			for body, date := range b.gapDates {
				if _, present := bodies[body]; present {
					if date.last == 0 || date.last != lastTextVersion {
						date.version, date.at = number, created
					}
					date.last = number
					b.gapDates[body] = date
				}
			}
			lastTextVersion = number
		}
		groups := previousGroups
		switch {
		case repeated:
		case read == nil || read.source.syntax == nil || !consecutive:
			places, groups = nil, nil
		case number == first:
			places, ambiguous = historyPlaces(read, index.blocks)
			groups = newHistoryGroups(read.source.syntax)
		case places != nil:
			groups = newHistoryGroups(read.source.syntax)
			places, ambiguous = carryHistoryRows(index.blocks, places, ambiguous, previous, read, previousGroups, groups)
		default:
			groups = nil
		}
		if !anyPlaced(places) {
			places = nil
		}
		previous, previousGroups, previousBodies, previousMarkdown = read, groups, bodies, markdown
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the versions of %s no pass indexed before %d: %w", b.artifactID, b.version, err)
	}
	rows.Close()
	if numberBefore != b.version-1 {
		places = nil
	}
	for body, date := range b.gapDates {
		if date.last != 0 && date.last == lastTextVersion {
			date.last = b.version - 1
			b.gapDates[body] = date
		}
	}
	compared := make([]bool, len(nodes))
	for _, block := range moved {
		compared[block.position] = true
	}
	answers := make([]blockReading, len(nodes))
	for position, block := range nodes {
		if _, held := index.blocks[block.ID]; !held {
			continue
		}
		answers[position] = readingUnproved
		then := places[block.ID]
		if !compared[position] {
			if then != nil {
				answers[position] = readingSame
			}
			continue
		}
		var now *pmdoc.SyntaxNode
		if then != nil {
			if now, err = readNow(source, nodes, parents, position); err != nil {
				return nil, err
			}
		}
		switch {
		case then == nil || now == nil:
			b.readings.Unknown++
			if ambiguous[block.ID] {
				b.readings.Ambiguous++
			}
		case sameReading(then, now):
			answers[position] = readingSame
			b.readings.Same++
		default:
			answers[position] = readingDifferent
			b.readings.Different++
		}
	}
	return answers, nil
}

// historyPlaces places each row at read, the version the index stands at, as placeEarlier
// places one in a whole syntax tree: a typed block at the one node naming its saved id, whose
// bytes hold its row's sum, and any other block below its parent's place, at the outermost node
// holding its row's sum, where every such node reads alike. A row that names no node is not
// placed, as rowChain refuses it. ambiguous names each row a step of its parents left on nodes
// that read apart, or whose saved id the version names twice.
func historyPlaces(read *historicalRead, rows map[string]storedBlock) (map[string]*pmdoc.SyntaxNode, map[string]bool) {
	places := make(map[string]*pmdoc.SyntaxNode, len(rows))
	ambiguous := map[string]bool{}
	claims := map[*pmdoc.SyntaxNode]map[string][]*pmdoc.SyntaxNode{}
	var place func(string) *pmdoc.SyntaxNode
	place = func(id string) *pmdoc.SyntaxNode {
		if node, done := places[id]; done {
			return node
		}
		places[id] = nil
		row, held := rows[id]
		if !held || row.node == "" {
			return nil
		}
		if node, native := read.native[id]; native {
			if node == nil {
				ambiguous[id] = true
				return nil
			}
			if syntaxHolds(node, read.source.markdown, row.sum) {
				places[id] = node
			}
			return places[id]
		}
		parent := read.source.syntax
		if row.parent != "" {
			parent = place(row.parent)
		}
		if parent == nil {
			ambiguous[id] = ambiguous[row.parent]
			return nil
		}
		bySum, built := claims[parent]
		if !built {
			bySum = historyClaims(parent, read.source.markdown)
			claims[parent] = bySum
		}
		matches := bySum[row.sum]
		if len(matches) == 0 {
			return nil
		}
		for _, match := range matches[1:] {
			if !sameReading(matches[0], match) {
				ambiguous[id] = true
				return nil
			}
		}
		places[id] = matches[0]
		return matches[0]
	}
	for id := range rows {
		place(id)
	}
	return places, ambiguous
}

// syntaxHolds reports whether node's bytes in markdown, or its own bytes (ownEnd), have the sum
// sum.
func syntaxHolds(node *pmdoc.SyntaxNode, markdown, sum string) bool {
	return node.From >= 0 && node.To >= node.From && node.To <= len(markdown) &&
		(BlockTextSum(markdown[node.From:node.To]) == sum || BlockTextSum(markdown[node.From:ownEnd(node)]) == sum)
}

// historyClaims is, by sum, each node below parent whose bytes in markdown or own bytes (ownEnd)
// have that sum, the outermost of those that share a sum, and only parent's own children where
// parent is the root: nodesHolding's answer for every sum at once, so placing every row of a
// parent walks it once.
func historyClaims(parent *pmdoc.SyntaxNode, markdown string) map[string][]*pmdoc.SyntaxNode {
	claims := map[string][]*pmdoc.SyntaxNode{}
	active := map[string]int{}
	var walk func(*pmdoc.SyntaxNode)
	walk = func(node *pmdoc.SyntaxNode) {
		var sums []string
		if node.Type != "listItem" && node.From >= 0 && node.To >= node.From && node.To <= len(markdown) {
			sums = append(sums, BlockTextSum(markdown[node.From:node.To]))
			if end := ownEnd(node); end < node.To {
				sums = append(sums, BlockTextSum(markdown[node.From:end]))
			}
			for _, sum := range sums {
				if active[sum] == 0 {
					claims[sum] = append(claims[sum], node)
				}
				active[sum]++
			}
		}
		if parent.Type != "root" {
			for at := range node.Children {
				walk(&node.Children[at])
			}
		}
		for _, sum := range sums {
			active[sum]--
		}
	}
	for at := range parent.Children {
		walk(&parent.Children[at])
	}
	return claims
}

// historyGroup is the children of one parent node of a version that share a reading digest.
type historyGroup struct {
	parent *pmdoc.SyntaxNode
	digest uint64
}

// historyClass is the children of one historyGroup that read the same (sameReading): the first
// of them and how many there are.
type historyClass struct {
	first *pmdoc.SyntaxNode
	count int
}

// historyGroups is one version's syntax tree read for carrying rows into or out of it: each
// node's reading digest, the block above it (a list item is no block, so a list's items' blocks
// stand under the list), each parent's children by digest, and those children's classes, split on
// first use.
type historyGroups struct {
	digests map[*pmdoc.SyntaxNode]uint64
	parents map[*pmdoc.SyntaxNode]*pmdoc.SyntaxNode
	members map[historyGroup][]*pmdoc.SyntaxNode
	classes map[historyGroup][]historyClass
}

var historySeed = maphash.MakeSeed()

// newHistoryGroups reads root, a version's syntax tree, into its groups. A digest only narrows
// the children a reading is compared with: it hashes no field sameReading leaves out, so two
// nodes that read the same share it, and the comparison itself decides every class.
func newHistoryGroups(root *pmdoc.SyntaxNode) *historyGroups {
	groups := &historyGroups{
		digests: map[*pmdoc.SyntaxNode]uint64{}, parents: map[*pmdoc.SyntaxNode]*pmdoc.SyntaxNode{},
		members: map[historyGroup][]*pmdoc.SyntaxNode{}, classes: map[historyGroup][]historyClass{},
	}
	var digest func(*pmdoc.SyntaxNode) uint64
	digest = func(node *pmdoc.SyntaxNode) uint64 {
		value := maphash.String(historySeed, node.Type)
		for _, field := range []*string{node.Value, node.Name, node.URL, node.Identifier, node.Label, node.Alt, node.Title, node.Lang, node.Meta} {
			if field != nil {
				value = value*1099511628211 ^ maphash.String(historySeed, *field)
			}
		}
		for key, field := range node.Attributes {
			part := maphash.String(historySeed, key)
			if field != nil {
				part ^= maphash.String(historySeed, *field)
			}
			value ^= part
		}
		for at := range node.Children {
			value = value*1099511628211 ^ digest(&node.Children[at])
		}
		groups.digests[node] = value
		return value
	}
	digest(root)
	var walk func(*pmdoc.SyntaxNode, *pmdoc.SyntaxNode)
	walk = func(node, parent *pmdoc.SyntaxNode) {
		if node.Type != "listItem" {
			groups.parents[node] = parent
			key := historyGroup{parent: parent, digest: groups.digests[node]}
			groups.members[key] = append(groups.members[key], node)
			parent = node
		}
		for at := range node.Children {
			walk(&node.Children[at], parent)
		}
	}
	walk(root, nil)
	return groups
}

// readingAs is how many children of parent read as node, whose digest is digest, and the first of
// them, nil where none does.
func (g *historyGroups) readingAs(parent, node *pmdoc.SyntaxNode, digest uint64) (int, *pmdoc.SyntaxNode) {
	key := historyGroup{parent: parent, digest: digest}
	classes, built := g.classes[key]
	if !built {
		for _, member := range g.members[key] {
			at := slices.IndexFunc(classes, func(class historyClass) bool { return sameReading(class.first, member) })
			if at < 0 {
				classes = append(classes, historyClass{first: member})
				at = len(classes) - 1
			}
			classes[at].count++
		}
		g.classes[key] = classes
	}
	for _, class := range classes {
		if sameReading(node, class.first) {
			return class.count, class.first
		}
	}
	return 0, nil
}

// carryHistoryRows carries the rows placed at previous (places) into current, the next version
// (gapReadings): a typed block to the one node current names its saved id at, where that node
// reads as the block's place did; any other block to the first child of its parent's carried place
// that reads as its place did, where its place stood right under its parent's and the children so
// reading are as many in current as in previous. ambiguous, carried forward, names each row a
// group, a doubly named id or a step of its parents left on more than one node.
func carryHistoryRows(rows map[string]storedBlock, places map[string]*pmdoc.SyntaxNode, ambiguous map[string]bool,
	previous, current *historicalRead, thenGroups, nowGroups *historyGroups) (map[string]*pmdoc.SyntaxNode, map[string]bool) {
	next := make(map[string]*pmdoc.SyntaxNode, len(places))
	nextAmbiguous := map[string]bool{}
	var carry func(string) *pmdoc.SyntaxNode
	carry = func(id string) *pmdoc.SyntaxNode {
		if node, done := next[id]; done {
			return node
		}
		next[id] = nil
		before := places[id]
		if before == nil {
			nextAmbiguous[id] = ambiguous[id]
			return nil
		}
		if _, native := previous.native[id]; native {
			now, present := current.native[id]
			if present && now == nil {
				nextAmbiguous[id] = true
			} else if now != nil && sameReading(before, now) {
				next[id] = now
			}
			return next[id]
		}
		thenParent, nowParent := previous.source.syntax, current.source.syntax
		if parent := rows[id].parent; parent != "" {
			thenParent, nowParent = places[parent], carry(parent)
			if nowParent == nil {
				nextAmbiguous[id] = nextAmbiguous[parent]
			}
		}
		if thenParent == nil || nowParent == nil || thenGroups.parents[before] != thenParent {
			return nil
		}
		digest := thenGroups.digests[before]
		count, _ := thenGroups.readingAs(thenParent, before, digest)
		nowCount, first := nowGroups.readingAs(nowParent, before, digest)
		if count == 0 || count != nowCount {
			nextAmbiguous[id] = nowCount > 0
			return nil
		}
		next[id] = first
		return first
	}
	for id := range rows {
		carry(id)
	}
	return next, nextAmbiguous
}

// anyPlaced reports whether places holds a row placed at a node.
func anyPlaced(places map[string]*pmdoc.SyntaxNode) bool {
	for _, node := range places {
		if node != nil {
			return true
		}
	}
	return false
}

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
// Each block whose reading cannot be had keeps the byte rule and is counted Unknown: a pass at no
// version right after the indexed one that is no pass over versions no pass indexed (gapReadings)
// - a document no release recorded indexing, a pass at or below the version indexed; a row with no
// node or a broken chain of parents; a recorded text that is not the indexed slice; a text the
// parser refuses; no node spanning the bytes. An engine failure is the error.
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
		return spanningNode(source.syntax, block.From, block.To), nil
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
	return spanningNode(read.tree, block.From-container.From+1, block.To-container.From+1), nil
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
		text, node = read.source, spanningNode(read.tree, 1, len(read.source))
		chain = chain[1:]
	default:
		read, found := earlier[top]
		if !found || !read.safe {
			return nil, false
		}
		text, node = read.source, spanningNode(read.tree, 1, len(read.source))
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
			if !held {
				if end := ownEnd(node); end < node.To {
					blockTextSum(&hex, text[node.From:end])
					held = string(hex[:]) == sum
				}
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

// spanningNode is the outermost node below tree's root that spans from to to exactly, or whose
// own bytes do (ownEnd), nil for none: a list of one item spans the bytes its item does, and the
// list is the block.
func spanningNode(tree *pmdoc.SyntaxNode, from, to int) *pmdoc.SyntaxNode {
	if tree == nil {
		return nil
	}
	var found *pmdoc.SyntaxNode
	pmdoc.WalkSyntax(tree, func(node *pmdoc.SyntaxNode) bool {
		if found != nil || node.From > to || node.To >= 0 && node.To < from {
			return false
		}
		if node != tree && node.From == from &&
			(node.To == to || node.To > to && ownEnd(node) == to) {
			found = node
			return false
		}
		return true
	})
	return found
}

// ownEnd leaves out a list's closing tail beyond its last item's end. In a quote, the parser
// ends a list that another block follows on the `>` of the blank line between them, where the
// index ends the list at its last item. Code content, including literal `>` lines, belongs to
// its code node and to the list item enclosing it, so no byte spelling decides where to stop.
func ownEnd(node *pmdoc.SyntaxNode) int {
	if node.Type == "list" && len(node.Children) > 0 {
		if end := node.Children[len(node.Children)-1].To; end >= node.From && end < node.To {
			return end
		}
	}
	return node.To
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
