package refs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadingCounts is how the plan answered the blocks whose reading in place it compared: Same and
// Different are comparisons made, Unknown is a block it could not place or read, which keeps the
// byte rule, and Ambiguous is a placement that found more than one block of the row's sum.
type ReadingCounts struct {
	Same, Different, Unknown, Ambiguous int
}

// ReadingCounts is how the plan answered the readings it compared (ReadingCounts).
func (b BlockIndexing) ReadingCounts() ReadingCounts {
	return b.readings
}

// indexedSource is what an indexing read of the version it indexed: its markdown and, once a plan
// needed it, the whole read of it (pmdoc.ReadVersion). The next indexing of the document in the
// same transaction reads its earlier version from it (BlockIndex.source) rather than again.
type indexedSource struct {
	version  int
	markdown string
	read     *pmdoc.VersionRead
	refused  bool
	// sums is the hex sum of each block of read's slice, and children each block's children by
	// the index of the block holding them, -1 for the top level, filled as placement asks for
	// them.
	sums     []string
	children map[int][]int
}

// The write's read-back belongs to its exact rendering, so a read of other bytes is not shared,
// even where those bytes read the same.
func newIndexedSource(number int, markdown string, supplied *pmdoc.VersionRead) *indexedSource {
	source := &indexedSource{version: number, markdown: markdown}
	if supplied != nil && supplied.Markdown == markdown {
		source.read = supplied
	}
	return source
}

// whole is source's whole read, made on the first call, nil where the parser refuses the
// markdown. An engine failure is the error.
func (s *indexedSource) whole() (*pmdoc.VersionRead, error) {
	if s.read == nil && !s.refused {
		read, err := pmdoc.ReadVersion(s.markdown)
		if err != nil {
			if pmdoc.EngineFailed(err) {
				return nil, err
			}
			s.refused = true
			return nil, nil
		}
		if read == nil {
			s.refused = true
			return nil, nil
		}
		s.read = read
	}
	return s.read, nil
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

// childrenOf is the blocks of source's read that block above holds, -1 for the top level, each
// that the bytes hold.
func (s *indexedSource) childrenOf(above int) []int {
	if s.children == nil {
		s.children = make(map[int][]int)
		for index, block := range s.read.Blocks {
			if block.From >= 0 {
				s.children[block.Parent] = append(s.children[block.Parent], index)
			}
		}
	}
	return s.children[above]
}

type blockReading uint8

const (
	readingUnknown blockReading = iota
	readingSame
	readingDifferent
)

// movedReadings answers, for the block at each position of moved among nodes, whether it reads
// the same in its place now as it read in its place at the version the index stands at. A block's
// bytes hold the prefix its containers write on its later lines, so the same bytes in another
// container can read otherwise, and other bytes - another writer's spelling - can read as the
// same tree.
//
// Each version is read whole, once (pmdoc.ReadVersion): the earlier one from the indexing before
// this one in the transaction where it kept its read, else from the version's stored markdown;
// this one from markdown. The earlier block is placed by identity: down its row's parents from the
// top-level block that holds it, each step the one block under the step above whose slice of the
// earlier version's markdown has the row's sum, which locates the row's own bytes. The answer
// comes from the two readings alone (SameReading), never from the sums. The block now is the
// block this version's read lists at the block's own type and range.
//
// Each block whose reading cannot be had keeps the byte rule and is counted Unknown: a pass that
// covers a version no pass indexed, whose block no read of the indexed version can stand for; a
// row with no node or a broken chain of parents; a version the parser refuses; a step that finds
// no block of the row's sum, or more than one, or whose row shares its parent and sum with another
// row (both also counted Ambiguous); no block of the block's range now. An engine failure is the
// error.
func (b *BlockIndexing) movedReadings(ctx context.Context, q store.Queryer, index BlockIndex, source *indexedSource,
	nodes []model.ArtifactBlock, moved []int) ([]blockReading, error) {
	answers := make([]blockReading, len(moved))
	if index.stand.latestIndexed == nil || *index.stand.latestIndexed != b.version-1 {
		b.readings.Unknown += len(moved)
		return answers, nil
	}
	earlier := index.source
	if earlier == nil || earlier.version != b.version-1 {
		markdown, err := versionMarkdown(ctx, q, b.artifactID, b.version-1)
		if err != nil {
			return nil, err
		}
		earlier = &indexedSource{version: b.version - 1, markdown: markdown}
	}
	then, err := earlier.whole()
	if err != nil {
		return nil, err
	}
	now, err := source.whole()
	if err != nil {
		return nil, err
	}
	if then == nil || now == nil {
		b.readings.Unknown += len(moved)
		return answers, nil
	}
	placedNow := blocksByPlace(now)
	claims := rowClaims(index.blocks)
	for at, position := range moved {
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
			b.readings.Unknown++
		case previous < 0:
			b.readings.Unknown++
		case then.SameReading(previous, now, current):
			answers[at] = readingSame
			b.readings.Same++
		default:
			answers[at] = readingDifferent
			b.readings.Different++
		}
	}
	return answers, nil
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

// rowClaims counts the index's rows at each place. Where two rows claim one place, a step cannot
// tell which slice is whose; that includes a row whose parent column the graph backfill left empty
// while a top-level block holds the same bytes.
func rowClaims(rows map[string]storedBlock) map[rowPlace]int {
	claims := make(map[rowPlace]int, len(rows))
	for _, row := range rows {
		claims[rowPlace{parent: row.parent, sum: row.sum}]++
	}
	return claims
}

// placeEarlier is the index in source's read of the block chain names, its top-level block first,
// each step the one block under the step above whose slice has the row's sum (rows), -1 where a
// step finds none; ambiguous reports a step that found more than one, or whose row shares its
// place with another row (claims).
func placeEarlier(source *indexedSource, rows map[string]storedBlock, claims map[rowPlace]int, chain []string) (int, bool) {
	above := -1
	for _, id := range chain {
		row := rows[id]
		if claims[rowPlace{parent: row.parent, sum: row.sum}] > 1 {
			return -1, true
		}
		found := -1
		for _, index := range source.childrenOf(above) {
			if source.sum(index) != row.sum {
				continue
			}
			if found >= 0 {
				return -1, true
			}
			found = index
		}
		if found < 0 {
			return -1, false
		}
		above = found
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
