package refs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// versionTextsHeld is the most stored versions a VersionTexts holds. A server process holds one
// VersionTexts, which every request shares (server_questions_state.go). An entry keeps what one
// parse of its version's stored markdown gave (readHistoricalVersion): that markdown, its syntax
// tree, the typed blocks it names by their saved ids, and its rendering, which each block text is a
// slice of. The syntax tree outweighs the markdown several times over, so an entry costs a multiple
// of its markdown; the bound, not the entry size, keeps the cache's footprint fixed. When another
// version would exceed the bound, the least recently read entry leaves, and everything one parse
// gave leaves with it.
const versionTextsHeld = 32

// RequestHistoryBytes is the most bytes of stored versions one request parses to follow blocks
// through versions no pass indexed: the most one markdown document may hold
// (contracts.MarkdownDocumentMaxBytes), so a request parses at most one more largest document's
// worth of history than the version it writes or reads. A version a cache already holds costs
// nothing; the reconciliation, out of any request, has no such bound.
const RequestHistoryBytes = contracts.MarkdownDocumentMaxBytes

// ErrHistoryPastBudget is the answer of a request's read that would cross more of a document's
// history than one request reads, before it reads any: PlanBlocks', where the versions no pass
// indexed hold more than VersionBlocks.HistoryBudget bytes to parse, and KeepUnchangedVersion's,
// where the versions it needs and its cache does not hold hold more than RequestHistoryBytes, or
// need more entries than its cache holds (the version the index stands at, each skipped one and the
// owed one), so that each would evict another before a read came back to it. A write leaves its
// blocks to the reconciliation and the owed read answers the block owed; the reconciliation reads
// that history once, out of the request.
var ErrHistoryPastBudget = errors.New("refs: the versions no pass indexed are more than one request reads")

// versionKey names one stored version: the artifacts row of its document and its number.
type versionKey struct {
	artifactID string
	version    int
}

// versionEntry is one version a VersionTexts holds: its key, so an eviction drops the map's entry
// from the list's own element, and what the one parse of its stored markdown gave.
type versionEntry struct {
	key  versionKey
	read *historicalRead
}

// VersionTexts holds the stored versions that the reads of a block of a document whose block
// index is owed parse, by (artifact_id, version): the owed version's block texts (BlockText) and,
// where the index skipped versions, each skipped version's reading of the block
// (KeepUnchangedVersion), both from one parse of each version. It holds at most versionTextsHeld
// versions, the least recently read leaving first. Dispatch writes a version's markdown once, with
// its artifact_versions row, and deletes that row only with its whole document (artifact removal),
// whose uuid no later document takes, so an entry never goes stale. Nothing a reader is handed is
// changed after the parse. Its zero value holds nothing. Every method is safe to call from
// concurrent requests. A server holds one for its process, every request shares it, and each test's
// server holds its own.
type VersionTexts struct {
	mu sync.Mutex
	// entries finds each held version's element of order, which lists the held versions most
	// recently read first.
	entries map[versionKey]*list.Element
	order   list.List
	// parsing parses each version once however many reads miss it at the same moment.
	parsing singleflight.Group
	parses  atomic.Uint64
}

// BlockText is the text of block blockID in version of document artifactID, as the block index's
// renderer cuts that version's stored markdown, the first block of each id, and held false where
// the version holds no such block or its markdown does not read back. A version held answers from
// memory, and nothing is read or parsed. Any other version's markdown is read from
// artifact_versions and parsed once (parse), and the version is held from then on. A version with
// no row or no markdown, and an engine that is not serving (parse), are errors.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	read, err := c.read(ctx, q, artifactID, version)
	if err != nil {
		return "", false, err
	}
	text, held = read.texts[blockID]
	return text, held, nil
}

// unchangedThrough decides block id of artifactID across first, the latest version its index
// holds, through owed-1, as the reconciliation's pass at owed decides a typed block that version
// does not move (BlockIndexing.gapReadings): its row's text, whose sha256 is sum, stands where
// first names the id, and every later version names it once, reading as it read before. Where that
// fails it also answers the version the pass dates text, the block's text at owed, from: the start
// of the run of versions, ending with the newest that holds markdown, whose rendering holds a block
// of that text, else owed. A version with no row or no markdown breaks the reading and is skipped
// by the date.
func (c *VersionTexts) unchangedThrough(ctx context.Context, q store.Queryer, artifactID, id, sum, text string, first, owed int) (bool, int, error) {
	continuous := true
	var previous *pmdoc.SyntaxNode
	since, last, lastText := owed, 0, 0
	for number := first; number < owed; number++ {
		read, err := c.read(ctx, q, artifactID, number)
		if errors.Is(err, errVersionUnstored) {
			continuous, previous = false, nil
			continue
		}
		if err != nil {
			return false, 0, err
		}
		node := read.native[id]
		switch {
		case node == nil:
			continuous = false
		case number == first:
			continuous = syntaxHolds(node, read.source.markdown, sum)
		default:
			continuous = continuous && previous != nil && sameReading(previous, node)
		}
		previous = node
		if number > first {
			if _, present := read.bodies[text]; present {
				if last == 0 || last != lastText {
					since = number
				}
				last = number
			}
			lastText = number
		}
	}
	if last == 0 || last != lastText {
		since = owed
	}
	return continuous, since, nil
}

// errVersionUnstored is a version with no artifact_versions row or no markdown in it.
var errVersionUnstored = errors.New("the version holds no stored markdown")

// uncachedBytes is how many bytes of stored markdown the versions first through owed-1 of
// artifactID hold that c does not hold now: what reading them through c would parse. It reads
// only their lengths.
func (c *VersionTexts) uncachedBytes(ctx context.Context, q store.Queryer, artifactID string, first, owed int) (int64, error) {
	var numbers []int
	c.mu.Lock()
	for number := first; number < owed; number++ {
		if _, held := c.entries[versionKey{artifactID: artifactID, version: number}]; !held {
			numbers = append(numbers, number)
		}
	}
	c.mu.Unlock()
	if len(numbers) == 0 {
		return 0, nil
	}
	var bytes int64
	if err := q.QueryRow(ctx, `
		select coalesce(sum(octet_length(markdown)), 0) from artifact_versions
		where artifact_id = $1::uuid and number = any($2::integer[])
	`, artifactID, numbers).Scan(&bytes); err != nil {
		return 0, fmt.Errorf("read the size of the versions of %s before %d: %w", artifactID, owed, err)
	}
	return bytes, nil
}

// read is what the one parse of version of artifactID gave, held or parsed now (parse).
func (c *VersionTexts) read(ctx context.Context, q store.Queryer, artifactID string, version int) (*historicalRead, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := versionKey{artifactID: artifactID, version: version}
	if read, found := c.get(key); found {
		return read, nil
	}
	var markdown *string
	err := q.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, version).Scan(&markdown)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && markdown == nil) {
		return nil, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, errVersionUnstored)
	}
	if err != nil {
		return nil, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
	}
	return c.parse(key, *markdown)
}

// Parses is how many versions c has parsed (parse): one for each version a read found unheld,
// which a test reads to tell a read that parsed from one the cache answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// parse is what parsing key's stored markdown gives (readHistoricalVersion), held from then on.
// Reads that miss one version at the same moment share one parse, and a read whose miss came
// before another read's parse of the version ended finds the version held and parses nothing. Each
// read has read the markdown on its own context, so no read's end fails another's parse. A parse
// past the engine's CPU time or heap limit, or one its script throws on, answers so again for the
// same bytes, so it is held as a version that reads back nothing - no syntax tree, no block - as
// the block index's cut of such a version holds no block (versionBlockOffsets), and the owed read
// answers its blocks owed rather than failing; only an engine that is not serving (a build without
// cgo, a closed engine) is an error, held by no one, so a later read parses again.
func (c *VersionTexts) parse(key versionKey, markdown string) (*historicalRead, error) {
	parsed, err, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version), func() (any, error) {
		if read, found := c.get(key); found {
			return read, nil
		}
		read, err := readHistoricalVersion(key.version, markdown)
		c.parses.Add(1)
		if errors.Is(err, mdengine.ErrUnavailable) || errors.Is(err, mdengine.ErrClosed) {
			return nil, err
		}
		if err != nil {
			read = historicalSyntax(newIndexedSource(key.version, markdown, nil))
		}
		c.put(key, read)
		return read, nil
	})
	if err != nil {
		return nil, err
	}
	return parsed.(*historicalRead), nil
}

// get is what c holds of key, which it marks the most recently read, and found false where it
// holds nothing.
func (c *VersionTexts) get(key versionKey) (*historicalRead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return nil, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).read, true
}

// put holds read as key's, the most recently read, and drops the least recently read version
// once c holds more than versionTextsHeld. key must not be held: parse, the one caller, reads get
// inside that version's singleflight call first. A second put of a held key would overwrite
// entries[key] and leave the old element in order, and evicting that element later would delete
// the live entry's slot.
func (c *VersionTexts) put(key versionKey, read *historicalRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, read: read})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}
