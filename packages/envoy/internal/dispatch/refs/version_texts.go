package refs

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// versionTextsHeld is the most stored versions a VersionTexts holds the block texts of. A server
// process holds one VersionTexts, which every request shares (server_questions_state.go). An
// entry keeps its version's whole rendering alive, about the size of its markdown, since each of
// its texts is a slice of that one rendering (versionTextsOf). A version is read here only while
// its document's block index is owed, so few versions are asked for at once. 32 entries of the
// 848 kB document whose pmdoc.ParseRendering took 224 ms (pmdoc.QuestionBlocks) hold about 27 MB.
// When another version would exceed the bound, the least recently read entry leaves.
const versionTextsHeld = 32

// versionKey names one stored version: the artifacts row of its document and its number.
type versionKey struct {
	artifactID string
	version    int
}

// versionEntry is one version a VersionTexts holds: its key, so an eviction drops the map's entry
// from the list's own element, and what versionTextsOf read of its stored markdown. The markdown
// itself is not held.
type versionEntry struct {
	key    versionKey
	blocks versionBlocks
}

// versionBlocks is the text of each block of a version's stored markdown by block id, the first
// block of each id, and the ids of the typed blocks a sibling reads the same as, as a paste of a
// block beside itself leaves them (versionTextsOf).
type versionBlocks struct {
	texts    map[string]string
	repeated map[string]struct{}
}

// VersionTexts holds the block texts of the stored versions that the references reads of a block
// of a document whose block index is owed read (BlockText), by (artifact_id, version): at most
// versionTextsHeld of them, the least recently read leaving first. Dispatch writes a version's
// markdown once, with its artifact_versions row, and deletes that row only with its whole document
// (artifact removal), whose uuid no later document takes, so an entry never goes stale. It also
// holds what each version between an owed document's indexed version and its owed one holds of
// each block (versionBlockFacts), at most versionFactsHeld facts, so the reads of a document's
// blocks read each listing and parse each earlier build's version once in a process. Its zero
// value holds nothing. Every method is safe to call from concurrent requests. A server holds one
// for its process, every request shares it, and each test's server holds its own.
type VersionTexts struct {
	mu sync.Mutex
	// entries finds each held version's element of order, which lists the held versions most
	// recently read first.
	entries map[versionKey]*list.Element
	order   list.List
	// parsing parses each version once however many reads miss it at the same moment, for its
	// texts (parse) and for its facts (storedFacts).
	parsing singleflight.Group
	parses  atomic.Uint64
	// facts finds each held version's facts' element of factsOrder, the most recently read first,
	// factsHeld is how many facts they hold together, and listingsOf names the listing sources
	// held of each document (heldListings).
	facts      map[factsKey]*list.Element
	factsOrder list.List
	factsHeld  int
	listingsOf map[string]map[factsSource]struct{}
}

// BlockText is the text of block blockID in version of document artifactID, as the block index's
// renderer cuts that version's stored markdown (versionTextsOf), the first block of that id, and
// held false where the version holds no such block, holds no markdown, or its markdown does not
// read back. A version held answers from memory, and nothing is read or parsed. Any other
// version's markdown is read from artifact_versions and parsed once (parse), and the version is
// held from then on: the first read of each version in a process pays that parse.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	blocks, err := c.versionBlocks(ctx, q, artifactID, version)
	text, held = blocks.texts[blockID]
	return text, held, err
}

// versionBlocks is what c holds of version of document artifactID, read and parsed where it holds
// nothing yet.
func (c *VersionTexts) versionBlocks(ctx context.Context, q store.Queryer, artifactID string, version int) (versionBlocks, error) {
	key := versionKey{artifactID: artifactID, version: version}
	if blocks, found := c.get(key); found {
		return blocks, nil
	}
	var markdown string
	if err := q.QueryRow(ctx, `select coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, version).Scan(&markdown); err != nil {
		return versionBlocks{}, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
	}
	return c.parse(key, markdown), nil
}

// Parses is how many versions c has parsed, for their texts (parse) or their facts (storedFacts):
// one for each version a read found unheld, which a test reads to tell a read that parsed from one
// the cache answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// parse is what versionTextsOf reads of key's stored markdown, held from then on. Reads that miss
// one version at the same moment share one parse, and a read whose miss came before another
// read's parse of the version ended finds the version held and parses nothing. Each read has read
// the markdown on its own context, so no read's end fails another's parse.
func (c *VersionTexts) parse(key versionKey, markdown string) versionBlocks {
	parsed, _, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version), func() (any, error) {
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
		blocks := versionTextsOf(markdown)
		c.parses.Add(1)
		c.put(key, blocks)
		return blocks, nil
	})
	return parsed.(versionBlocks)
}

// get is what c holds of key, which it marks the most recently read, and found false where it
// holds nothing.
func (c *VersionTexts) get(key versionKey) (versionBlocks, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return versionBlocks{}, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).blocks, true
}

// put holds blocks as key's, the most recently read, and drops the least recently read version
// once c holds more than versionTextsHeld. key must not be held: parse, the one caller, reads get
// inside that version's singleflight call first. A second put of a held key would overwrite
// entries[key] and leave the old element in order, and evicting that element later would delete
// the live entry's slot.
func (c *VersionTexts) put(key versionKey, blocks versionBlocks) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, blocks: blocks})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

// versionTextsOf is the text of each block of a version's stored markdown by its block id, as the
// renderer cuts it for the block index (versionBlockOffsets), the first block of each id: the
// texts a pass indexing that version from its stored markdown records. Each text is a slice of
// the one rendering. That parse mints a new id for each later holder of an id, so the stored
// markdown is read again whole, minting none (pmdoc.ReadVersion), and a typed block that a sibling
// under its parent reads the same as is repeated: a typed block's reading counts its id, so that
// sibling is a paste of the block beside itself, and the reconciliation carries no row through a
// version where a group of identical siblings changed its count (CarryRows). A version that does
// not read back, or whose two reads list different blocks, holds no block.
func versionTextsOf(markdown string) versionBlocks {
	rendered, offsets, read := versionBlockOffsets(markdown)
	if !read {
		return versionBlocks{}
	}
	stored, err := pmdoc.ReadVersion(markdown)
	if err != nil || stored == nil || len(stored.Blocks) != len(offsets) {
		return versionBlocks{}
	}
	digests := stored.ReadingDigests()
	type sibling struct {
		parent int
		digest uint64
	}
	siblings := make(map[sibling][]int)
	for index, block := range stored.Blocks {
		if block.Type != offsets[index].Type {
			return versionBlocks{}
		}
		if pmdoc.IsTypedBlock(block.Type) {
			key := sibling{block.Parent, digests[index]}
			siblings[key] = append(siblings[key], index)
		}
	}
	blocks := versionBlocks{texts: make(map[string]string, len(offsets))}
	for index, offset := range offsets {
		if _, seen := blocks.texts[offset.ID]; !seen {
			blocks.texts[offset.ID] = rendered[offset.From:offset.To]
		}
		for _, other := range siblings[sibling{stored.Blocks[index].Parent, digests[index]}] {
			if other != index && stored.SameReading(index, stored, other) {
				if blocks.repeated == nil {
					blocks.repeated = map[string]struct{}{}
				}
				blocks.repeated[offset.ID] = struct{}{}
				break
			}
		}
	}
	return blocks
}
