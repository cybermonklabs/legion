package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadingCounts is how an indexing answered the blocks it compared in place (movedReadings): the
// same reading, a different one, Unknown (no placement or no reading) and Ambiguous (a same-sum
// group whose count or readings disagree). Unknown and Ambiguous are disjoint, and neither is
// equality.
type ReadingCounts struct {
	Same, Different, Unknown, Ambiguous int
}

// Add is the sum of c and other.
func (c ReadingCounts) Add(other ReadingCounts) ReadingCounts {
	return ReadingCounts{Same: c.Same + other.Same, Different: c.Different + other.Different,
		Unknown: c.Unknown + other.Unknown, Ambiguous: c.Ambiguous + other.Ambiguous}
}

// Readings is how the indexing answered the blocks it compared in place.
func (b BlockIndexing) Readings() ReadingCounts {
	return b.readings
}

// IndexedThrough reports whether the index already holds version-1 or a later version, or holds
// none: a version indexed now then compares with the version before it. An index that stands at
// an older version would skip the versions between, which the block-index reconciliation indexes
// in order instead.
func (i BlockIndex) IndexedThrough(version int) bool {
	return i.stand.latestIndexed == nil || *i.stand.latestIndexed >= version-1
}

// IndexedThrough is BlockIndex.IndexedThrough over the versions document_indexed_versions holds
// for artifactID, read in q.
func IndexedThrough(ctx context.Context, q store.Queryer, artifactID string, version int) (bool, error) {
	var latest *int
	if err := q.QueryRow(ctx, `select max(version) from document_indexed_versions where artifact_id = $1`, artifactID).Scan(&latest); err != nil {
		return false, fmt.Errorf("read the latest indexed version of %s: %w", artifactID, err)
	}
	return latest == nil || *latest >= version-1, nil
}

// StoredVersionBlocks keeps an owed version's index in the bytes that were stored when they
// read as the supplied rendering. Its next version can then place those rows in the earlier
// stored text. A version that cannot be placed keeps the supplied rendering and byte fallback.
func StoredVersionBlocks(stored, rendering string, blocks []model.ArtifactBlock) (string, []model.ArtifactBlock) {
	if rendering != stored && len(blocks) > 0 {
		if placed, ok := pmdoc.PlacedIn(stored, rendering, blocks); ok {
			return stored, placed
		}
	}
	return rendering, blocks
}

// indexedSource is what an indexing read of the version it indexed: its markdown and, once a plan
// needed it, the whole read of it (pmdoc.ReadVersion). The next indexing of the document in the
// same transaction reads its earlier version from it (BlockIndex.source) rather than again.
type indexedSource struct {
	version  int
	markdown string
	read     *pmdoc.VersionRead
	refused  bool
	sums     []string
	children map[earlierPlace]earlierChildren
	// visits counts the blocks childrenOf reads and the places it looks up, so a test can hold
	// placement to work linear in the sibling count without timing it.
	visits int
}

// A read belongs to its exact bytes, so a read of other bytes is not shared, even where those
// bytes read the same. newIndexedSource takes supplied only where it read markdown.
func newIndexedSource(number int, markdown string, supplied *pmdoc.VersionRead) *indexedSource {
	return &indexedSource{version: number, markdown: markdown, read: supplied.ForMarkdown(markdown)}
}

// whole is source's whole read, made on the first call, nil where the parser refuses the
// markdown, and whether this call parsed it.
func (s *indexedSource) whole() (*pmdoc.VersionRead, bool) {
	if s.read != nil || s.refused {
		return s.read, false
	}
	read, err := pmdoc.ReadVersion(s.markdown)
	if err != nil || read == nil {
		s.refused = true
		return nil, true
	}
	s.read = read
	return read, true
}

// read is source's whole read (indexedSource.whole), counting in b's parses a parse it made.
func (b *BlockIndexing) read(source *indexedSource) *pmdoc.VersionRead {
	read, parsed := source.whole()
	if parsed {
		b.parses++
	}
	return read
}

// sum is the hex sum of block index of source's read's slice (BlockTextSum).
func (s *indexedSource) sum(index int) string {
	if s.sums == nil {
		s.sums = make([]string, len(s.read.Blocks))
	}
	if s.sums[index] == "" {
		block := s.read.Blocks[index]
		s.sums[index] = BlockTextSum(s.markdown[block.From:block.To])
	}
	return s.sums[index]
}

type earlierPlace struct {
	parent int
	sum    string
}

type earlierChildren struct {
	first, count int
	same         bool
}

func (s *indexedSource) childrenOf(above int, sum string) earlierChildren {
	if s.children == nil {
		s.children = make(map[earlierPlace]earlierChildren, len(s.read.Blocks))
		parents := readParents(s.read)
		for index, block := range s.read.Blocks {
			s.visits++
			if block.From < 0 {
				continue
			}
			place := earlierPlace{parent: parents[index], sum: s.sum(index)}
			children := s.children[place]
			if children.count == 0 {
				children.first, children.same = index, true
			} else if children.same && !s.read.SameReading(children.first, s.read, index) {
				children.same = false
			}
			children.count++
			s.children[place] = children
		}
	}
	s.visits++
	return s.children[earlierPlace{parent: above, sum: sum}]
}

// readParents is, for each block of read, the block holding it as a row's parent column names it:
// by the ranges the writer listed (blockParents), as the index wrote that column, rather than by
// the read's own nesting (pmdoc.ReadBlock.Parent). The two differ for an empty paragraph standing
// at the very end of the block around it, such as an empty last item's paragraph, whose zero-width
// range blockParents places outside that block; placed by the read's nesting, its row would match
// no block.
func readParents(read *pmdoc.VersionRead) []int {
	blocks := make([]model.ArtifactBlock, len(read.Blocks))
	for index, block := range read.Blocks {
		blocks[index] = model.ArtifactBlock{From: block.From, To: block.To}
	}
	return blockParents(blocks)
}

type blockReading uint8

const (
	readingUnknown blockReading = iota
	readingSame
	readingDifferent
)

type plannedReadings struct {
	readings   []blockReading
	sums       []blockSumHex
	containers []string
	source     *indexedSource
}

func (b *BlockIndexing) planReadings(ctx context.Context, q store.Queryer, index BlockIndex, markdown string, supplied *pmdoc.VersionRead,
	carried *CarriedRows, nodes []model.ArtifactBlock, fits []bool) (plannedReadings, error) {
	plan := plannedReadings{
		readings: make([]blockReading, len(nodes)), sums: make([]blockSumHex, len(nodes)),
		containers: make([]string, len(nodes)), source: newIndexedSource(b.version, markdown, supplied),
	}
	// Over a version the index does not hold, the rows stand where the reconciliation carried
	// them (CarryRows). A row it could not carry is no evidence of an unchanged block, so it takes
	// this version even where its bytes are the row's again: a change and its revert both inside
	// the versions the index did not read are still a change.
	carry, overCarried := carriedBefore(carried, index, b.version)
	// A slice omits its first line's container prefix. Another renderer can change that
	// indentation without changing the slice, so its multi-line blocks still need comparison, and
	// so do those of a version the index did not read, whose writer it does not know.
	otherBefore := overCarried || index.stand.latestOther && index.stand.latestIndexed != nil && *index.stand.latestIndexed == b.version-1
	parents := blockParents(nodes)
	changedContexts := make([]bool, len(nodes))
	var moved []int
	for at, block := range nodes {
		body := markdown[block.From:block.To]
		blockTextSum(&plan.sums[at], body)
		previous, kept := index.blocks[block.ID]
		if above := parents[at]; above >= 0 {
			ancestor, known := index.blocks[nodes[above].ID]
			changedContexts[at] = changedContexts[above] || !known || ancestor.sum != string(plan.sums[above][:])
		}
		if above := placedParent(parents, fits, at); above >= 0 {
			plan.containers[at] = nodes[above].ID
		}
		changedContexts[at] = changedContexts[at] || !kept || previous.parent != plan.containers[at]
		if _, held := carry.held(block.ID); kept && overCarried && !held {
			plan.readings[at] = readingDifferent
			b.readings.Different++
			continue
		}
		if kept && fits[at] && previous.node != "" &&
			(previous.sum != string(plan.sums[at][:]) || (changedContexts[at] || otherBefore) && strings.Contains(body, "\n")) {
			moved = append(moved, at)
		}
	}
	switch {
	case len(moved) == 0:
	case overCarried:
		b.carriedReadings(carry, plan.source, nodes, moved, plan.readings)
	default:
		if err := b.movedReadings(ctx, q, index, plan.source, nodes, moved, plan.readings); err != nil {
			return plannedReadings{}, err
		}
	}
	return plan, nil
}

// movedReadings answers, for the block at each position of moved among nodes, whether it reads
// the same in its place now as it read in its place at the version the index stands at. A block's
// bytes hold the prefix its containers write on its later lines, so the same bytes in another
// container can read otherwise, and other bytes - another writer's spelling - can read as the
// same tree.
//
// Each version is read whole, once (pmdoc.ReadVersion): the earlier one from the indexing before
// this one in the transaction where it kept its read, else from its stored bytes; this one from
// the read a write handed the plan of its exact bytes (VersionBlocks.Read), else from markdown.
// The earlier block is placed down its row's parents from the top-level block that holds it. At
// each step the candidates under that parent whose slices have the row's sum must account for all
// claiming rows and read alike. Their first reading stands for each of them, without assigning an
// order to the rows. The answer comes from the two readings alone (SameReading), never from the
// sums. The block now is the block this version's read lists at the block's own type and range.
//
// A missing or refused reading is Unknown. Candidate groups with the wrong multiplicity or
// differing readings are Ambiguous. Neither is equality; an eligible block can still be tried by
// KeepRespelled.
func (b *BlockIndexing) movedReadings(ctx context.Context, q store.Queryer, index BlockIndex, source *indexedSource,
	nodes []model.ArtifactBlock, moved []int, answers []blockReading) error {
	if index.stand.latestIndexed == nil || *index.stand.latestIndexed != b.version-1 {
		b.readings.Unknown += len(moved)
		return nil
	}
	earlier := index.source
	if earlier == nil || earlier.version != b.version-1 {
		markdown, err := versionMarkdown(ctx, q, b.artifactID, b.version-1)
		if err != nil {
			return err
		}
		earlier = newIndexedSource(b.version-1, markdown, nil)
	}
	then, now := b.read(earlier), b.read(source)
	if then == nil || now == nil {
		b.readings.Unknown += len(moved)
		return nil
	}
	placedNow := blocksByPlace(now)
	claims := rowClaims(index.blocks)
	for _, position := range moved {
		node := nodes[position]
		current, placed := placedNow[readPlace{typ: node.Type, from: node.From, to: node.To}]
		if !placed || current < 0 {
			b.readings.Unknown++
			continue
		}
		chain, ok := rowChain(index.blocks, node.ID)
		if !ok {
			b.readings.Unknown++
			continue
		}
		previous, ambiguous := placeEarlier(earlier, index.blocks, claims, chain)
		switch {
		case ambiguous:
			b.readings.Ambiguous++
		case previous < 0:
			b.readings.Unknown++
		case then.SameReading(previous, now, current):
			answers[position] = readingSame
			b.readings.Same++
		default:
			answers[position] = readingDifferent
			b.readings.Different++
		}
	}
	return nil
}

// readPlace is a block's type and range in a version's markdown.
type readPlace struct {
	typ      string
	from, to int
}

// blocksByPlace is each block of read by its type and range, -1 for a place two blocks share,
// which names neither.
func blocksByPlace(read *pmdoc.VersionRead) map[readPlace]int {
	places := make(map[readPlace]int, len(read.Blocks))
	for index, block := range read.Blocks {
		if block.From < 0 {
			continue
		}
		place := readPlace{typ: block.Type, from: block.From, to: block.To}
		if _, taken := places[place]; taken {
			places[place] = -1
			continue
		}
		places[place] = index
	}
	return places
}

// rowPlace is where a row says its block stood at the version it holds: under the block its parent
// column names, with its slice's sum.
type rowPlace struct {
	parent, sum string
}

// A backfilled row with no parent can claim a top-level block's place too, so the count must
// account for every row before any candidate reading can stand for them.
func rowClaims(rows map[string]storedBlock) map[rowPlace]int {
	claims := make(map[rowPlace]int, len(rows))
	for _, row := range rows {
		claims[rowPlace{parent: row.parent, sum: row.sum}]++
	}
	return claims
}

// Equal candidate readings need no identity or row order; unequal ones cannot stand for one another.
func placeEarlier(source *indexedSource, rows map[string]storedBlock, claims map[rowPlace]int, chain []string) (int, bool) {
	above := -1
	for _, id := range chain {
		row := rows[id]
		children := source.childrenOf(above, row.sum)
		if children.count != claims[rowPlace{parent: row.parent, sum: row.sum}] {
			return -1, children.count > 0
		}
		if children.count == 0 {
			return -1, false
		}
		if !children.same {
			return -1, true
		}
		above = children.first
	}
	return above, false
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
	for left, right := 0, len(chain)-1; left < right; left, right = left+1, right-1 {
		chain[left], chain[right] = chain[right], chain[left]
	}
	return chain, true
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
