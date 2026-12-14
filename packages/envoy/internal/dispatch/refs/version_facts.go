package refs

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owedAnswersHeld is the most answers of owed reads a VersionTexts holds (owedKey), the least
// recently read leaving first. An answer held costs about 400 bytes of the heap with its key, its
// list element and its map entry, so the bound holds about 26 MB.
const owedAnswersHeld = 1 << 16

// factsKind is the record that tells what one version holds of a block.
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

// factsKindNamed is the factsKind of a record the owed read's statement names: "written" or
// "carried" for a listing as its carried flag says, "stored" for a version's recorded sums.
var factsKindNamed = map[string]factsKind{"written": factsWritten, "carried": factsCarried, "stored": factsStored}

// blockRecord is what one version records of the one block an owed read asks about: whether the
// version holds a block of that id, the first one, and that block's text sum where the record
// gives one that decodes, and whether a sibling reads the same as it.
type blockRecord struct {
	version  int
	kind     factsKind
	holds    bool
	summed   bool
	sum      [sha256.Size]byte
	repeated bool
}

// holdsUnchanged reports whether the version holds the block in bytes whose sum is sum, as the
// owed read of a block counts it (unchangedSince): a carried listing holds every block it lists,
// since the reconciliation carries a row only where its block reads the same in its place there,
// and a write's listing or a stored version holds a block whose sum it gives, once.
func (r blockRecord) holdsUnchanged(sum [sha256.Size]byte) bool {
	switch {
	case !r.holds:
		return false
	case r.kind == factsCarried:
		return true
	default:
		return r.summed && !r.repeated && r.sum == sum
	}
}

// decodeSum is the sum a record gives as hex, and false where it gives none or it does not decode.
func decodeSum(encoded string) ([sha256.Size]byte, bool) {
	var sum [sha256.Size]byte
	if len(encoded) != hex.EncodedLen(sha256.Size) {
		return sum, false
	}
	_, err := hex.Decode(sum[:], []byte(encoded))
	return sum, err == nil
}

// blockRecordsSQL is the SQL of what each version of document row.artifact_id after row.indexed
// up to the version the parameter numbered owed names records of the block the parameter
// numbered block names, in rows of version, kind, holds, sum and repeated: the block's entry in
// each listing, found inside the listing, and its row in each version's recorded sums
// (document_version_sums) where that version holds no listing and its sums are recorded. It
// reads no other block of any version. Every row stands where row.text_sha256 equals the parameter
// numbered sum, the one case the read compares.
func blockRecordsSQL(block, sum, owed int) string {
	return fmt.Sprintf(`
			select l.version, case when l.carried then 'carried' else 'written' end as kind,
			       entry.block is not null as holds, entry.block ->> 'sum' as sum, false as repeated
			from document_version_listings l
			cross join lateral (
				select jsonb_path_query_first(l.blocks, '$[*] ? (@.id == $id)', jsonb_build_object('id', $%[1]d::text)) as block
			) entry
			where row.text_sha256 = $%[2]d and l.artifact_id = row.artifact_id and l.version > row.indexed and l.version <= $%[3]d
			union all
			select s.version, 'stored', bool_or(s.block_id is not null), max(encode(s.sum, 'hex')), bool_or(s.repeated)
			from document_version_sums s
			where row.text_sha256 = $%[2]d and s.artifact_id = row.artifact_id and (s.block_id is null or s.block_id = $%[1]d)
			  and s.version > row.indexed and s.version <= $%[3]d
			  and not exists (select 1 from document_version_listings l where l.artifact_id = s.artifact_id and l.version = s.version)
			group by s.version
			having bool_or(s.block_id is null)`, block, sum, owed)
}

// scanBlockRecords reads the record columns of each row of rows, a statement that answers one row
// for each record (blockRecordsSQL), its columns after the leading ones its caller scans into
// leading, each null on the one row of a statement that lists none. It answers false where rows
// held no row at all.
func scanBlockRecords(rows pgx.Rows, leading ...any) ([]blockRecord, bool, error) {
	defer rows.Close()
	var records []blockRecord
	found := false
	for rows.Next() {
		found = true
		var version *int
		var kind, sum *string
		var holds, repeated *bool
		if err := rows.Scan(append(leading, &version, &kind, &holds, &sum, &repeated)...); err != nil {
			return nil, false, err
		}
		if version == nil {
			continue
		}
		named, known := factsKindNamed[*kind]
		if !known {
			return nil, false, fmt.Errorf("version %d came as a record of kind %q", *version, *kind)
		}
		record := blockRecord{version: *version, kind: named, holds: *holds, repeated: repeated != nil && *repeated}
		if sum != nil {
			record.sum, record.summed = decodeSum(*sum)
		}
		records = append(records, record)
	}
	return records, found, rows.Err()
}

// blockSum is what a version's stored markdown holds of one block id: the sum of the first
// block's text, and whether a typed sibling reads the same as it.
type blockSum struct {
	sum      [sha256.Size]byte
	repeated bool
}

// versionSums is what a version's stored markdown holds of each block id.
type versionSums map[string]blockSum

// storedFactsOf is the sums of a version's stored markdown, as versionTextsOf read it (blocks).
func storedFactsOf(blocks versionBlocks) versionSums {
	sums := make(versionSums, len(blocks.texts))
	for id, text := range blocks.texts {
		_, repeated := blocks.repeated[id]
		sums[id] = blockSum{sum: sha256.Sum256([]byte(text)), repeated: repeated}
	}
	return sums
}

// record is what s, version's sums, holds of block blockID.
func (s versionSums) record(version int, blockID string) blockRecord {
	block, holds := s[blockID]
	return blockRecord{version: version, kind: factsStored, holds: holds, summed: holds, sum: block.sum, repeated: block.repeated}
}

// storedFact is what version of document artifactID, which holds no listing and whose sums the
// deployment has not recorded, holds of block blockID, read from its stored markdown: from the
// texts c holds of the version where it holds them (BlockText), else read and parsed. Reads that
// miss one version at the same moment share one parse, and each reads the markdown on its own
// context, so no read's end fails another's parse. The sums of every block of the version are
// recorded in document_version_sums (RecordVersionSums), so no read in any process parses the
// version again, and a read stopped part way keeps each version it recorded. The parse's sums are
// not held: a walk of many versions holds one version's text and sums at a time.
func (c *VersionTexts) storedFact(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (blockRecord, error) {
	if blocks, found := c.get(versionKey{artifactID: artifactID, version: version}); found {
		sums := storedFactsOf(blocks)
		recordVersionSums(ctx, q, artifactID, version, sums)
		return sums.record(version, blockID), nil
	}
	markdown, err := storedMarkdown(ctx, q, artifactID, version)
	if err != nil {
		return blockRecord{}, err
	}
	read, _, _ := c.parsing.Do("facts "+artifactID+"@"+strconv.Itoa(version), func() (any, error) {
		c.parses.Add(1)
		sums := storedFactsOf(versionTextsOf(markdown))
		recordVersionSums(ctx, q, artifactID, version, sums)
		return sums, nil
	})
	return read.(versionSums).record(version, blockID), nil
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

// recordVersionSums records sums, what version of document artifactID holds of each block read
// from its stored markdown (insertVersionSums). A failure is logged and fails no read: the sums
// are the same whoever records them, and a read that finds no row parses the version.
func recordVersionSums(ctx context.Context, q store.Queryer, artifactID string, version int, sums versionSums) {
	if err := insertVersionSums(ctx, q, artifactID, version, sums); err != nil {
		slog.Warn("dispatch: could not record the block sums of a stored version; a later read parses it again",
			"artifact", artifactID, "version", version, "error", err)
	}
}

// insertVersionSums records sums, what version of document artifactID holds of each block read
// from its stored markdown, in document_version_sums, in a statement of its own: a row for each
// block and the version's row with no block, which says its sums are recorded, all or none, where
// no row of that version stands yet and the document still does.
func insertVersionSums(ctx context.Context, q store.Queryer, artifactID string, version int, sums versionSums) error {
	ids, digests, repeated := make([]string, 0, len(sums)), make([][]byte, 0, len(sums)), make([]bool, 0, len(sums))
	for id, block := range sums {
		ids, digests, repeated = append(ids, id), append(digests, block.sum[:]), append(repeated, block.repeated)
	}
	var recorded bool
	err := q.QueryRow(ctx, `
		insert into document_version_sums (artifact_id, version, block_id, sum, repeated)
		select $1::uuid, $2, block.id, block.sum, block.repeated
		from (
			select null::text as id, null::bytea as sum, false as repeated
			union all
			select * from unnest($3::text[], $4::bytea[], $5::boolean[])
		) block
		where exists (select 1 from artifacts where id = $1::uuid)
		on conflict do nothing
		returning true`, artifactID, version, ids, digests, repeated).Scan(&recorded)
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
	  and not exists (select 1 from document_version_sums s where s.artifact_id = v.artifact_id and s.block_id is null and s.version = v.number)`

// OwedUnsummedDocuments is the SQL of the number of documents whose block index is owed and whose
// owed range holds a version that a read of one of their blocks would parse (owedUnsummedVersions),
// retired documents included: once it is zero, no read walks the stored text of a version with
// neither a listing nor recorded sums.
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

// owedKey names the answer of one owed read of block blockID of document artifactID: for
// LatestHolder (holder true), the version the block index holds and the owed version; for
// KeepUnchangedVersion, those, the owed text's sum, and carried, the latest version the
// reconciliation carried the document's rows through (0 for none).
//
// Those name every fact either answer reads, so a held answer is the answer the read would make
// again. Each version's stored markdown, so its parse and its recorded sums, never changes. A
// write's listing is recorded in its version's own write and deleted only once the index holds
// that version, so the index's version and the owed one name the written listings between them.
// The reconciliation takes the versions after the index's in order (docs' nextOwedVersion): a
// carry through a version records its carried listing, deletes those below it and leaves the
// index's version alone, so above the index's version stands one carried listing at most, at
// carried, which takes no other blocks while the index's version stands. The index's version only
// grows (document_indexed_versions takes inserts alone), and so does carried while it stands, so
// neither names an earlier state again. A later carry, a write the index takes, and a write that
// moves the block's owed version each name another key.
type owedKey struct {
	holder     bool
	artifactID string
	blockID    string
	sum        [sha256.Size]byte
	indexed    int
	carried    int
	owed       int
}

// owedAnswer is what an owed read answers: KeepUnchangedVersion's unchanged, or LatestHolder's
// holder and removed.
type owedAnswer struct {
	unchanged       bool
	holder, removed int
}

// owedEntry is one answer a VersionTexts holds, with its key, so an eviction drops the map's entry
// from the list's own element.
type owedEntry struct {
	key    owedKey
	answer owedAnswer
}

// heldAnswer is the answer c holds of key, marked the most recently read, and found false where it
// holds none.
func (c *VersionTexts) heldAnswer(key owedKey) (owedAnswer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.answers[key]
	if !found {
		return owedAnswer{}, false
	}
	c.answersOrder.MoveToFront(element)
	return element.Value.(*owedEntry).answer, true
}

// holdAnswer holds answer as key's, the most recently read, dropping the least recently read
// answer once c holds more than owedAnswersHeld. Two reads that miss one key at the same moment
// make the same answer, and the later one is kept.
func (c *VersionTexts) holdAnswer(key owedKey, answer owedAnswer) {
	c.answered.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, found := c.answers[key]; found {
		element.Value.(*owedEntry).answer = answer
		c.answersOrder.MoveToFront(element)
		return
	}
	if c.answers == nil {
		c.answers = make(map[owedKey]*list.Element)
	}
	c.answers[key] = c.answersOrder.PushFront(&owedEntry{key: key, answer: answer})
	if c.answersOrder.Len() > owedAnswersHeld {
		oldest := c.answersOrder.Remove(c.answersOrder.Back()).(*owedEntry)
		delete(c.answers, oldest.key)
	}
}

// Answered is how many owed answers c has made rather than read from those it holds, which a test
// reads to tell a read that walked a history from one a held answer served.
func (c *VersionTexts) Answered() uint64 {
	return c.answered.Load()
}
