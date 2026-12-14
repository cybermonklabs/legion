package refs

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unique"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// versionFactsHeld is the most block facts a VersionTexts holds across the versions whose facts it
// read (versionBlockFacts), the least recently read version leaving first. A fact is one block id of
// one version and its text's sha256, 48 bytes, since a block id's bytes are held once however many
// versions name it (unique.Handle), so the bound holds about 50 MB: the 645,000 facts of 300
// versions of a document of 2,150 blocks fit. A read whose history holds more facts than the bound
// still answers from every version, reading again the ones that left.
const versionFactsHeld = 1 << 20

// factsKind is the record one version's facts are read from.
type factsKind uint8

const (
	// factsStored is a version's stored markdown, cut as the block index's renderer cuts it
	// (versionTextsOf): a version whose write recorded no listing, an earlier build's.
	factsStored factsKind = iota
	// factsWritten is the listing a version's own write recorded (carried false), with each
	// block's text sum.
	factsWritten
	// factsCarried is the listing the reconciliation recorded where it carried the index's rows
	// through a version with no listing (carried true): the blocks it carried, with no sums.
	factsCarried
)

// factsSource names where one version's facts are read from: its number, the kind of record, and
// for a listing the xmin of its row. A version's stored markdown never changes, and a listing
// row changes only by a write of it again, which gives the row another xmin, so the facts of a
// source never go stale: a version whose run of unlisted versions the reconciliation carries rows
// through takes a new source, and every other version keeps its own.
type factsSource struct {
	version int
	kind    factsKind
	xmin    string
}

// factsKey names one version's facts: its document and its source.
type factsKey struct {
	artifactID string
	source     factsSource
}

// factState is what a version's facts know of one block id beside its listing.
type factState uint8

const (
	// factSummed is a block with its text's sum.
	factSummed factState = iota
	// factUnsummed is a block listed with no sum: each block of a carried listing, and a block of
	// a write's listing whose sum does not decode.
	factUnsummed
	// factRepeated is a typed block that a sibling reads the same as in a version's stored
	// markdown, a paste of the block beside itself, whose history no one text stands for.
	factRepeated
)

// blockFact is what one version holds of one block id: the first block of that id.
type blockFact struct {
	id    unique.Handle[string]
	sum   [sha256.Size]byte
	state factState
}

// versionBlockFacts is what one version holds of each block id, sorted by id, read from the source its
// kind names.
type versionBlockFacts struct {
	kind   factsKind
	blocks []blockFact
}

// factsEntry is one version's facts a VersionTexts holds, with its key, so an eviction drops the
// map's entry from the list's own element.
type factsEntry struct {
	key   factsKey
	facts *versionBlockFacts
}

// find is what f holds of block id, and found false where the version holds no block of that id.
func (f *versionBlockFacts) find(id string) (blockFact, bool) {
	index, found := slices.BinarySearchFunc(f.blocks, id, func(block blockFact, id string) int { return strings.Compare(block.id.Value(), id) })
	if !found {
		return blockFact{}, false
	}
	return f.blocks[index], true
}

// holdsUnchanged reports whether the version holds block id in bytes whose sum is sum, as the
// owed read of a block counts it (unchangedSince): a carried listing holds every block it lists,
// since the reconciliation carries a row only where its block reads the same in its place there,
// and a write's listing or a stored version holds a block whose sum it gives, once.
func (f *versionBlockFacts) holdsUnchanged(id string, sum [sha256.Size]byte) bool {
	block, found := f.find(id)
	switch {
	case !found:
		return false
	case f.kind == factsCarried:
		return true
	default:
		return block.state == factSummed && block.sum == sum
	}
}

// listingFacts is the facts of a recorded listing, the first block of each id: its sum where a
// write recorded the listing (kind factsWritten) and that sum decodes.
func listingFacts(kind factsKind, encoded []byte) (*versionBlockFacts, error) {
	var listing []struct {
		ID  string `json:"id"`
		Sum string `json:"sum"`
	}
	if err := json.Unmarshal(encoded, &listing); err != nil {
		return nil, err
	}
	facts := &versionBlockFacts{kind: kind, blocks: make([]blockFact, 0, len(listing))}
	seen := make(map[string]struct{}, len(listing))
	for _, block := range listing {
		if _, repeated := seen[block.ID]; repeated {
			continue
		}
		seen[block.ID] = struct{}{}
		fact := blockFact{id: unique.Make(block.ID), state: factUnsummed}
		if kind == factsWritten && len(block.Sum) == hex.EncodedLen(sha256.Size) {
			if _, err := hex.Decode(fact.sum[:], []byte(block.Sum)); err == nil {
				fact.state = factSummed
			}
		}
		facts.blocks = append(facts.blocks, fact)
	}
	sortFacts(facts)
	return facts, nil
}

// sortFacts sorts f's blocks by id, the order find searches.
func sortFacts(f *versionBlockFacts) {
	slices.SortFunc(f.blocks, func(a, b blockFact) int { return strings.Compare(a.id.Value(), b.id.Value()) })
}

// storedFactsOf is the facts of a version's stored markdown, as versionTextsOf read it (blocks):
// the sum of each block's text, and each repeated typed block marked so.
func storedFactsOf(blocks versionBlocks) *versionBlockFacts {
	facts := &versionBlockFacts{kind: factsStored, blocks: make([]blockFact, 0, len(blocks.texts))}
	for id, text := range blocks.texts {
		fact := blockFact{id: unique.Make(id), sum: sha256.Sum256([]byte(text))}
		if _, repeated := blocks.repeated[id]; repeated {
			fact.state = factRepeated
		}
		facts.blocks = append(facts.blocks, fact)
	}
	sortFacts(facts)
	return facts
}

// historyVersion is one version of an owed history and its facts.
type historyVersion struct {
	version int
	facts   *versionBlockFacts
}

// heldListings is the listing facts c holds of document artifactID, by source. A read passes their
// sources to its statement, which then sends no blocks of those listings, and it keeps the facts
// themselves, so an eviction while it runs loses none.
func (c *VersionTexts) heldListings(artifactID string) map[factsSource]*versionBlockFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := make(map[factsSource]*versionBlockFacts, len(c.listingsOf[artifactID]))
	for source := range c.listingsOf[artifactID] {
		held[source] = c.facts[factsKey{artifactID: artifactID, source: source}].Value.(*factsEntry).facts
	}
	return held
}

// heldSources is the version numbers and row xmins of held, the arrays a read's statement takes
// to send no blocks of the listings c holds.
func heldSources(held map[factsSource]*versionBlockFacts) ([]int, []string) {
	versions, xmins := make([]int, 0, len(held)), make([]string, 0, len(held))
	for source := range held {
		versions, xmins = append(versions, source.version), append(xmins, source.xmin)
	}
	return versions, xmins
}

// listingRow is one listing a read's statement listed: its version, whether the reconciliation
// carried rows through it, its row's xmin, and its blocks, nil where the read holds that listing
// already (listingBlocksUnlessHeld).
type listingRow struct {
	version int
	carried bool
	xmin    string
	blocks  []byte
}

// listedFacts is the facts of each listing a read's statement listed (rows) after indexed, the
// version document artifactID's block index holds, in version order. A listing the statement sent
// is read once and held from then on, and a held one is marked the most recently read. The
// listings c holds of versions up to indexed leave, since the reconciliation deleted their rows
// when the index took those versions, and the index holds no earlier version again.
func (c *VersionTexts) listedFacts(artifactID string, indexed int, rows []listingRow, held map[factsSource]*versionBlockFacts) ([]historyVersion, error) {
	c.forgetListingsThrough(artifactID, indexed)
	listed := make([]historyVersion, 0, len(rows))
	for _, row := range rows {
		source := factsSource{version: row.version, kind: factsWritten, xmin: row.xmin}
		if row.carried {
			source.kind = factsCarried
		}
		key := factsKey{artifactID: artifactID, source: source}
		facts, found := held[source]
		if found {
			c.heldFacts(key)
		}
		if row.blocks != nil {
			read, err := listingFacts(source.kind, row.blocks)
			if err != nil {
				return nil, fmt.Errorf("decode the listing of %s version %d: %w", artifactID, source.version, err)
			}
			facts, found = c.holdFacts(key, read), true
		}
		if !found {
			return nil, fmt.Errorf("the listing of %s version %d came with no blocks, and the read holds none of it", artifactID, source.version)
		}
		listed = append(listed, historyVersion{version: source.version, facts: facts})
	}
	return listed, nil
}

// scanListingRows reads the listing columns of each row of rows, a statement that answers one row
// for each listing, its columns after the leading ones its caller scans into leading: the
// listing's version, its carried flag, its row's xmin as text and its blocks, each null on the
// one row of a statement that lists none. It answers false where rows held no row at all.
func scanListingRows(rows pgx.Rows, leading ...any) ([]listingRow, bool, error) {
	defer rows.Close()
	var listed []listingRow
	found := false
	for rows.Next() {
		found = true
		var version *int
		var carried *bool
		var xmin *string
		var blocks []byte
		if err := rows.Scan(append(leading, &version, &carried, &xmin, &blocks)...); err != nil {
			return nil, false, err
		}
		if version != nil {
			listed = append(listed, listingRow{version: *version, carried: carried != nil && *carried, xmin: *xmin, blocks: blocks})
		}
	}
	return listed, found, rows.Err()
}

// storedFacts is the facts of version of document artifactID read from its stored markdown, read
// and parsed where c holds neither them nor the version's texts (BlockText) yet, and held from
// then on. Reads that miss one version at the same moment share one parse; each reads the markdown
// on its own context, so no read's end fails another's parse.
func (c *VersionTexts) storedFacts(ctx context.Context, q store.Queryer, artifactID string, version int) (*versionBlockFacts, error) {
	key := factsKey{artifactID: artifactID, source: factsSource{version: version, kind: factsStored}}
	if facts, found := c.heldFacts(key); found {
		return facts, nil
	}
	if blocks, found := c.get(versionKey{artifactID: artifactID, version: version}); found {
		return c.holdFacts(key, storedFactsOf(blocks)), nil
	}
	var markdown string
	if err := q.QueryRow(ctx, `select coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, version).Scan(&markdown); err != nil {
		return nil, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
	}
	read, _, _ := c.parsing.Do("facts "+artifactID+"@"+strconv.Itoa(version), func() (any, error) {
		if facts, found := c.heldFacts(key); found {
			return facts, nil
		}
		c.parses.Add(1)
		return c.holdFacts(key, storedFactsOf(versionTextsOf(markdown))), nil
	})
	return read.(*versionBlockFacts), nil
}

// heldFacts is the facts c holds of key, marked the most recently read, and found false where it
// holds none.
func (c *VersionTexts) heldFacts(key factsKey) (*versionBlockFacts, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.facts[key]
	if !found {
		return nil, false
	}
	c.factsOrder.MoveToFront(element)
	return element.Value.(*factsEntry).facts, true
}

// holdFacts holds facts as key's, the most recently read, and answers the facts c holds of key:
// these, or the ones another read held first, which are the same. It drops the least recently read
// versions while c holds more than versionFactsHeld facts and another version besides this one.
func (c *VersionTexts) holdFacts(key factsKey, facts *versionBlockFacts) *versionBlockFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, found := c.facts[key]; found {
		c.factsOrder.MoveToFront(element)
		return element.Value.(*factsEntry).facts
	}
	if c.facts == nil {
		c.facts = make(map[factsKey]*list.Element)
		c.listingsOf = make(map[string]map[factsSource]struct{})
	}
	c.facts[key] = c.factsOrder.PushFront(&factsEntry{key: key, facts: facts})
	if key.source.kind != factsStored {
		if c.listingsOf[key.artifactID] == nil {
			c.listingsOf[key.artifactID] = make(map[factsSource]struct{})
		}
		c.listingsOf[key.artifactID][key.source] = struct{}{}
	}
	c.factsHeld += facts.weight()
	for c.factsHeld > versionFactsHeld && c.factsOrder.Len() > 1 {
		c.forget(c.factsOrder.Back())
	}
	return facts
}

// forgetListingsThrough drops the listing facts c holds of document artifactID's versions up to
// indexed.
func (c *VersionTexts) forgetListingsThrough(artifactID string, indexed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for source := range c.listingsOf[artifactID] {
		if source.version <= indexed {
			c.forget(c.facts[factsKey{artifactID: artifactID, source: source}])
		}
	}
}

// forget drops one held version's facts, element, from c. The caller holds c.mu.
func (c *VersionTexts) forget(element *list.Element) {
	entry := c.factsOrder.Remove(element).(*factsEntry)
	delete(c.facts, entry.key)
	if listings := c.listingsOf[entry.key.artifactID]; listings != nil {
		delete(listings, entry.key.source)
		if len(listings) == 0 {
			delete(c.listingsOf, entry.key.artifactID)
		}
	}
	c.factsHeld -= entry.facts.weight()
}

// weight is what f counts against versionFactsHeld: its facts, and one for a version that holds
// no block, so a bound of facts also bounds how many versions c holds.
func (f *versionBlockFacts) weight() int {
	return max(len(f.blocks), 1)
}
