package refs

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	// (versionTextsOf): a version whose write recorded no listing, an earlier build's. Its facts
	// are read once for the whole deployment: the first read that parses the version records them
	// in document_version_sums, and every later read takes them from there.
	factsStored factsKind = iota
	// factsWritten is the listing a version's own write recorded (carried false), with each
	// block's text sum.
	factsWritten
	// factsCarried is the listing the reconciliation recorded where it carried the index's rows
	// through a version with no listing (carried true): the blocks it carried, with no sums.
	factsCarried
)

// factsSource names where one version's facts are read from: its number, the kind of record, and
// for a listing the xmin of its row. A version's stored markdown never changes, so neither do its
// sums, and a listing row changes only by a write of it again, which gives the row another xmin,
// so the facts of a source never go stale: a version whose run of unlisted versions the
// reconciliation carries rows through takes a new source, and every other version keeps its own.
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

// storedSum is one block of a document_version_sums row: its id, its text's sum, and whether a
// sibling reads the same as it.
type storedSum struct {
	ID       string `json:"id"`
	Sum      string `json:"sum"`
	Repeated bool   `json:"repeated,omitempty"`
}

// encodeStoredFacts is the blocks column of the document_version_sums row of f, a stored version's
// facts.
func encodeStoredFacts(f *versionBlockFacts) ([]byte, error) {
	sums := make([]storedSum, len(f.blocks))
	for index, block := range f.blocks {
		sums[index] = storedSum{ID: block.id.Value(), Sum: hex.EncodeToString(block.sum[:]), Repeated: block.state == factRepeated}
	}
	return json.Marshal(sums)
}

// storedFactsFrom is the facts a document_version_sums row records (encodeStoredFacts). A block
// whose sum does not decode is held unsummed, so it holds no text.
func storedFactsFrom(encoded []byte) (*versionBlockFacts, error) {
	var sums []storedSum
	if err := json.Unmarshal(encoded, &sums); err != nil {
		return nil, err
	}
	facts := &versionBlockFacts{kind: factsStored, blocks: make([]blockFact, 0, len(sums))}
	for _, sum := range sums {
		fact := blockFact{id: unique.Make(sum.ID), state: factUnsummed}
		if len(sum.Sum) == hex.EncodedLen(sha256.Size) {
			if _, err := hex.Decode(fact.sum[:], []byte(sum.Sum)); err == nil {
				fact.state = factSummed
			}
		}
		if sum.Repeated {
			fact.state = factRepeated
		}
		facts.blocks = append(facts.blocks, fact)
	}
	sortFacts(facts)
	return facts, nil
}

// historyVersion is one version of an owed history and its facts.
type historyVersion struct {
	version int
	facts   *versionBlockFacts
}

// heldSourcesOf is the facts c holds of document artifactID, by source: its listings and the stored
// sums of its versions. A read passes their sources to its statement, which then sends no blocks
// of those records, and it keeps the facts themselves, so an eviction while it runs loses none.
func (c *VersionTexts) heldSourcesOf(artifactID string) map[factsSource]*versionBlockFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := make(map[factsSource]*versionBlockFacts, len(c.sourcesOf[artifactID]))
	for source := range c.sourcesOf[artifactID] {
		held[source] = c.facts[factsKey{artifactID: artifactID, source: source}].Value.(*factsEntry).facts
	}
	return held
}

// heldArrays is what a read's statement takes of held to send no blocks of the records c holds:
// the version numbers and row xmins of its listings, and the version numbers of its stored sums.
func heldArrays(held map[factsSource]*versionBlockFacts) (versions []int, xmins []string, stored []int) {
	versions, xmins, stored = make([]int, 0, len(held)), make([]string, 0, len(held)), make([]int, 0, len(held))
	for source := range held {
		if source.kind == factsStored {
			stored = append(stored, source.version)
			continue
		}
		versions, xmins = append(versions, source.version), append(xmins, source.xmin)
	}
	return versions, xmins, stored
}

// factsRow is one record of a version a read's statement listed: its version, the kind of record
// (written, carried or stored, factsKindNamed), its row's xmin for a listing, and its blocks, nil
// where the read holds that record already (heldArrays).
type factsRow struct {
	version int
	kind    string
	xmin    string
	blocks  []byte
}

// factsKindNamed is the factsKind of a record a statement names: "written" or "carried" for a
// listing as its carried flag says, "stored" for a document_version_sums row.
var factsKindNamed = map[string]factsKind{"written": factsWritten, "carried": factsCarried, "stored": factsStored}

// historyFacts is the facts of each record a read's statement listed (rows) after indexed, the
// version document artifactID's block index holds, in version order: listed, each listing, and
// stored, the sums the deployment recorded of versions with no listing, by version. A record the
// statement sent is read once and held from then on, and a held one is marked the most recently
// read. The records c holds of versions up to indexed leave, since the reconciliation deleted
// their rows when the index took those versions, and the index holds no earlier version again.
func (c *VersionTexts) historyFacts(artifactID string, indexed int, rows []factsRow, held map[factsSource]*versionBlockFacts) (listed []historyVersion, stored map[int]*versionBlockFacts, err error) {
	c.forgetThrough(artifactID, indexed)
	stored = make(map[int]*versionBlockFacts)
	for _, row := range rows {
		kind, known := factsKindNamed[row.kind]
		if !known {
			return nil, nil, fmt.Errorf("version %d of %s came as a record of kind %q", row.version, artifactID, row.kind)
		}
		source := factsSource{version: row.version, kind: kind, xmin: row.xmin}
		key := factsKey{artifactID: artifactID, source: source}
		facts, found := held[source]
		if found {
			c.heldFacts(key)
		}
		if row.blocks != nil {
			read, err := readFactsRow(kind, row.blocks)
			if err != nil {
				return nil, nil, fmt.Errorf("decode the %s record of %s version %d: %w", row.kind, artifactID, row.version, err)
			}
			facts, found = c.holdFacts(key, read), true
		}
		if !found {
			return nil, nil, fmt.Errorf("the %s record of %s version %d came with no blocks, and the read holds none of it", row.kind, artifactID, row.version)
		}
		if kind == factsStored {
			stored[row.version] = facts
			continue
		}
		listed = append(listed, historyVersion{version: row.version, facts: facts})
	}
	return listed, stored, nil
}

// readFactsRow decodes the blocks of a record of kind.
func readFactsRow(kind factsKind, blocks []byte) (*versionBlockFacts, error) {
	if kind == factsStored {
		return storedFactsFrom(blocks)
	}
	return listingFacts(kind, blocks)
}

// scanFactsRows reads the record columns of each row of rows, a statement that answers one row
// for each record, its columns after the leading ones its caller scans into leading: the record's
// version, its kind, its row's xmin as text and its blocks, each null on the one row of a
// statement that lists none. It answers false where rows held no row at all.
func scanFactsRows(rows pgx.Rows, leading ...any) ([]factsRow, bool, error) {
	defer rows.Close()
	var records []factsRow
	found := false
	for rows.Next() {
		found = true
		var version *int
		var kind, xmin *string
		var blocks []byte
		if err := rows.Scan(append(leading, &version, &kind, &xmin, &blocks)...); err != nil {
			return nil, false, err
		}
		if version != nil {
			records = append(records, factsRow{version: *version, kind: *kind, xmin: *xmin, blocks: blocks})
		}
	}
	return records, found, rows.Err()
}

// storedFacts is the facts of version of document artifactID read from its stored markdown, read
// and parsed where c holds neither them nor the version's texts (BlockText) yet, and held from
// then on. Reads that miss one version at the same moment share one parse; each reads the markdown
// on its own context, so no read's end fails another's parse. A version it parses has its facts
// recorded in document_version_sums (RecordVersionSums), so no other process parses it again.
func (c *VersionTexts) storedFacts(ctx context.Context, q store.Queryer, artifactID string, version int) (*versionBlockFacts, error) {
	key := factsKey{artifactID: artifactID, source: factsSource{version: version, kind: factsStored}}
	if facts, found := c.heldFacts(key); found {
		return facts, nil
	}
	if blocks, found := c.get(versionKey{artifactID: artifactID, version: version}); found {
		facts := storedFactsOf(blocks)
		recordVersionSums(ctx, q, artifactID, version, facts)
		return c.holdFacts(key, facts), nil
	}
	markdown, err := storedMarkdown(ctx, q, artifactID, version)
	if err != nil {
		return nil, err
	}
	read, _, _ := c.parsing.Do("facts "+artifactID+"@"+strconv.Itoa(version), func() (any, error) {
		if facts, found := c.heldFacts(key); found {
			return facts, nil
		}
		c.parses.Add(1)
		facts := storedFactsOf(versionTextsOf(markdown))
		recordVersionSums(ctx, q, artifactID, version, facts)
		return c.holdFacts(key, facts), nil
	})
	return read.(*versionBlockFacts), nil
}

// storedMarkdown is the markdown of version of document artifactID, "" where it holds none, read
// in a statement of its own.
func storedMarkdown(ctx context.Context, q store.Queryer, artifactID string, version int) (string, error) {
	var markdown string
	if err := q.QueryRow(ctx, `select coalesce(markdown, '') from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, version).Scan(&markdown); err != nil {
		return "", fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
	}
	return markdown, nil
}

// recordVersionSums records facts, what version of document artifactID holds of each block read
// from its stored markdown (insertVersionSums). A failure is logged and fails no read: the facts
// are the same whoever records them, and a read that finds no row parses the version.
func recordVersionSums(ctx context.Context, q store.Queryer, artifactID string, version int, facts *versionBlockFacts) {
	if err := insertVersionSums(ctx, q, artifactID, version, facts); err != nil {
		slog.Warn("dispatch: could not record the block sums of a stored version; a later read parses it again",
			"artifact", artifactID, "version", version, "error", err)
	}
}

// insertVersionSums records facts, what version of document artifactID holds of each block read
// from its stored markdown, in document_version_sums, in a statement of its own, where no row of
// that version stands yet and the document still does.
func insertVersionSums(ctx context.Context, q store.Queryer, artifactID string, version int, facts *versionBlockFacts) error {
	encoded, err := encodeStoredFacts(facts)
	if err != nil {
		return fmt.Errorf("encode the block sums of version %d of %s: %w", version, artifactID, err)
	}
	var recorded bool
	err = q.QueryRow(ctx, `
		insert into document_version_sums (artifact_id, version, blocks)
		select $1::uuid, $2, $3 where exists (select 1 from artifacts where id = $1::uuid)
		on conflict (artifact_id, version) do nothing
		returning true`, artifactID, version, encoded).Scan(&recorded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("record the block sums of version %d of %s: %w", version, artifactID, err)
	}
	return nil
}

// UnsummedVersion is one version of a document whose block index owes it, which holds no listing
// and whose block sums are not recorded (document_version_sums): a version a read of one of the
// document's blocks would parse.
type UnsummedVersion struct {
	ArtifactID string
	Version    int
}

// owedUnsummedVersions is the SQL of the versions of the document whose block_versions row is n,
// an owed mark (version null), after the version its block index holds, with neither a listing
// nor recorded sums: each one a read of a block of that document would parse (unchangedSince).
const owedUnsummedVersions = `
	select v.number from artifact_versions v
	where v.artifact_id = n.artifact_id
	  and v.number > (select max(i.version) from document_indexed_versions i where i.artifact_id = n.artifact_id)
	  and not exists (select 1 from document_version_listings l where l.artifact_id = v.artifact_id and l.version = v.number)
	  and not exists (select 1 from document_version_sums s where s.artifact_id = v.artifact_id and s.version = v.number)`

// OwedUnsummedDocuments is the SQL of the number of documents whose block index is owed and whose
// owed range holds a version that a read of one of their blocks would parse (owedUnsummedVersions),
// retired documents included: once it is zero, no read parses a stored version again.
const OwedUnsummedDocuments = `select count(*) from document_block_versions n
	where n.version is null and exists (` + owedUnsummedVersions + `)`

// RetiredUnsummedVersions is at most limit versions of retired documents (artifact_retirements)
// that a read of one of their blocks would parse (owedUnsummedVersions), in document and version
// order. The block-index reconciliation indexes no retired document, so it records their sums
// instead (RecordVersionSums), which closes their reads' parses as its index passes close every
// other document's.
func RetiredUnsummedVersions(ctx context.Context, q store.Queryer, limit int) ([]UnsummedVersion, error) {
	rows, err := q.Query(ctx, `
		select n.artifact_id::text, owed.number
		from document_block_versions n
		cross join lateral (`+owedUnsummedVersions+`) owed
		where n.version is null and `+DocumentRetired("n.artifact_id")+`
		order by n.artifact_id, owed.number
		limit $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list the unsummed owed versions of retired documents: %w", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UnsummedVersion])
	if err != nil {
		return nil, fmt.Errorf("list the unsummed owed versions of retired documents: %w", err)
	}
	return versions, nil
}

// RecordVersionSums records the block sums of version of document artifactID in
// document_version_sums: it reads the version's stored markdown in a statement of its own, parses
// it outside any transaction, and inserts its sums in another, holding that one version's text.
func RecordVersionSums(ctx context.Context, q store.Queryer, artifactID string, version int) error {
	markdown, err := storedMarkdown(ctx, q, artifactID, version)
	if err != nil {
		return err
	}
	return insertVersionSums(ctx, q, artifactID, version, storedFactsOf(versionTextsOf(markdown)))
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
		c.sourcesOf = make(map[string]map[factsSource]struct{})
	}
	c.facts[key] = c.factsOrder.PushFront(&factsEntry{key: key, facts: facts})
	if c.sourcesOf[key.artifactID] == nil {
		c.sourcesOf[key.artifactID] = make(map[factsSource]struct{})
	}
	c.sourcesOf[key.artifactID][key.source] = struct{}{}
	c.factsHeld += facts.weight()
	for c.factsHeld > versionFactsHeld && c.factsOrder.Len() > 1 {
		c.forget(c.factsOrder.Back())
	}
	return facts
}

// forgetThrough drops the facts c holds of document artifactID's listings and stored sums of
// versions up to indexed.
func (c *VersionTexts) forgetThrough(artifactID string, indexed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for source := range c.sourcesOf[artifactID] {
		if source.version <= indexed {
			c.forget(c.facts[factsKey{artifactID: artifactID, source: source}])
		}
	}
}

// forget drops one held version's facts, element, from c. The caller holds c.mu.
func (c *VersionTexts) forget(element *list.Element) {
	entry := c.factsOrder.Remove(element).(*factsEntry)
	delete(c.facts, entry.key)
	if sources := c.sourcesOf[entry.key.artifactID]; sources != nil {
		delete(sources, entry.key.source)
		if len(sources) == 0 {
			delete(c.sourcesOf, entry.key.artifactID)
		}
	}
	c.factsHeld -= entry.facts.weight()
}

// weight is what f counts against versionFactsHeld: its facts, and one for a version that holds
// no block, so a bound of facts also bounds how many versions c holds.
func (f *versionBlockFacts) weight() int {
	return max(len(f.blocks), 1)
}
