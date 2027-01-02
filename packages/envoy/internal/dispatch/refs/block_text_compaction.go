package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const blockTextCompactionVersionAge = 12 * time.Hour

const blockTextCompactionIdle = 200 * time.Millisecond

const (
	changedBlockTextsPeriod = 6 * time.Hour
	changedBlockTextsRest   = time.Hour
	wholeBlockTextsPeriod   = 7 * 24 * time.Hour
)

const blockTextWriteLag = time.Hour

type blockTextCompactionLimits struct {
	rows, versions                            int
	versionBytes                              int64
	rebuild, loneRebuild, update, transaction time.Duration
}

var blockTextCompactionDefaults = blockTextCompactionLimits{
	rows: 512, versions: 512, versionBytes: 1 << 20,
	rebuild: 750 * time.Millisecond, loneRebuild: 5 * time.Second, update: 750 * time.Millisecond, transaction: 6 * time.Second,
}

// BlockTextCompactionCursor is what a process keeps of a pass between two batches: the last row the
// pass judged, and when it Began on the caller's clock, from which the time of the next pass of its
// kind counts. Where a pass over the changed documents takes longer than its period, the next one
// waits for changedBlockTextsRest after Now, the caller's clock at the batch that ends the pass: it
// would be due at once otherwise, and the pass over the whole table would get no batch.
// ChangedBlockTexts starts a pass over the changed documents. Every other cursor, the
// zero value included, is a pass over the whole table, whose batches go on after the row that
// document_block_text_compaction names and not after this one. A pass over the changed documents goes
// on after this cursor in its process, and in another one after the last document that it finished,
// since a document's rows are few beside those of all documents. The cursor also holds the versions of
// Artifact that could not be rebuilt: a version's rows lie apart in the table's key order, so the
// rebuild would fail again for each of its blocks.
type BlockTextCompactionCursor struct {
	Began, Now time.Time
	Artifact   string
	Block      string
	Version    int
	unbuilt    []int

	since     time.Time
	documents []string
	finished  string
}

func (c BlockTextCompactionCursor) whole() bool { return c.since.IsZero() }

func (c BlockTextCompactionCursor) at(artifact, block string, version int) BlockTextCompactionCursor {
	if artifact != c.Artifact {
		first, _ := slices.BinarySearch(c.documents, artifact)
		if first > 0 {
			c.finished = c.documents[first-1]
		}
		c.unbuilt, c.documents = nil, c.documents[first:]
	}
	c.Artifact, c.Block, c.Version = artifact, block, version
	return c
}

// BlockTextCompactionState is what document_block_text_compaction says of the two kinds of pass: the
// operator's pause, and when the next pass over the changed documents and over the whole table is
// due. WholeDue stays in the past until such a pass ends, and ChangedDue is zero until the first
// pass over the whole table has begun.
type BlockTextCompactionState struct {
	Paused               bool
	ChangedDue, WholeDue time.Time
}

// ReadBlockTextCompactionState reads the state that the batches of every process share.
func ReadBlockTextCompactionState(ctx context.Context, q store.Queryer) (BlockTextCompactionState, error) {
	var state BlockTextCompactionState
	var changed, whole *time.Time
	if err := q.QueryRow(ctx, `select paused, changed_due_at, whole_due_at from document_block_text_compaction where singleton`).
		Scan(&state.Paused, &changed, &whole); err != nil {
		return state, fmt.Errorf("read block text compaction's state: %w", err)
	}
	if changed != nil {
		state.ChangedDue = *changed
	}
	if whole != nil {
		state.WholeDue = *whole
	}
	return state, nil
}

// ChangedBlockTexts starts a pass over the documents that can hold a text that became past since the
// last such pass began, or goes on with the unfinished one after the last document that it finished.
// A document before that place that changes again belongs to the next pass, which counts from the
// beginning of this one. A text becomes past when a later version is indexed, when an indexing writes
// it at a version that is old already, or when its own version turns blockTextCompactionVersionAge
// old. Each of the three follows a write that document_block_versions.texts_written_at records, the
// last one by that age. The recorded time is the beginning of the writing transaction, and
// blockTextWriteLag is longer than such a transaction lasts.
func ChangedBlockTexts(ctx context.Context, q store.Queryer, began time.Time) (BlockTextCompactionCursor, error) {
	cursor := BlockTextCompactionCursor{Began: began}
	if err := q.QueryRow(ctx, `select coalesce(c.changed_began, statement_timestamp()), coalesce(c.changed_artifact::text, ''),
			array(select d.artifact_id::text from document_block_versions d
				where d.texts_written_at > coalesce(c.changed_since, statement_timestamp()) - $1::interval
					and (c.changed_artifact is null or d.artifact_id > c.changed_artifact)
				order by d.artifact_id)
		from document_block_text_compaction c where c.singleton`, blockTextCompactionVersionAge+blockTextWriteLag).
		Scan(&cursor.since, &cursor.finished, &cursor.documents); err != nil {
		return BlockTextCompactionCursor{}, fmt.Errorf("list the documents changed since the last block text compaction: %w", err)
	}
	return cursor, nil
}

// DocumentVersion names one version of a document.
type DocumentVersion struct {
	Artifact string
	Number   int
}

// SkippedBlockTexts is what a batch left whole and went past: every text of a version that could not
// be rebuilt or, where Block is set, only the text of that block, whose update ran out of time.
// Damage is the server's error where the version's stored form is damaged, and nil where time ran out.
type SkippedBlockTexts struct {
	DocumentVersion
	Block  string
	Damage error
}

// BlockTextCompactionBatch is what one batch did. Unmeasured is why WALBytes is not known of a batch
// that is committed.
type BlockTextCompactionBatch struct {
	Next         BlockTextCompactionCursor
	Scanned      int
	Shortened    int64
	Skipped      *SkippedBlockTexts
	SkippedRows  int
	VersionBytes int64
	WALBytes     int64
	Unmeasured   error
	Done         bool
	Paused       bool
	Busy         bool

	step     blockTextCompactionStep
	versions []DocumentVersion
	chosen   blockTextKeys
	read     time.Time
}

type blockTextCompactionStep int

const (
	scansBlockTexts blockTextCompactionStep = iota
	rebuildsVersions
	updatesBlockTexts
)

func (batch *BlockTextCompactionBatch) goesPast(err error) bool {
	state := store.ReadSQLState(err)
	return state.HitTimeLimit() || state.Is(pgerrcode.IdleInTransactionSessionTimeout) ||
		batch.step == rebuildsVersions && isDamage(err)
}

func isDamage(err error) bool {
	state := store.ReadSQLState(err)
	return state.DataException() || state.Is(pgerrcode.InternalError, pgerrcode.DataCorrupted, pgerrcode.IndexCorrupted)
}

func (batch *BlockTextCompactionBatch) skip(err error) {
	skipped := SkippedBlockTexts{DocumentVersion: batch.versions[0]}
	switch {
	case batch.step == updatesBlockTexts:
		skipped.Block = batch.chosen.blocks[0]
	case batch.Next.Artifact == skipped.Artifact:
		batch.Next.unbuilt = append(slices.Clone(batch.Next.unbuilt), skipped.Number)
	}
	if isDamage(err) {
		skipped.Damage = err
	}
	batch.Skipped, batch.Shortened = &skipped, 0
	batch.SkippedRows += len(batch.chosen.blocks)
}

type blockTextCompactionPool interface {
	Pool
	duty.Writer
}

// CompactBlockTextsBatch shortens the next past texts of the cursor's pass in one transaction, which
// also keeps the place of a pass over the whole table and the end of either kind of pass. A batch
// takes its first version whatever its size, so a large version cannot stop a pass.
//
// A save waits only for the row locks of the batch's update, and the time limits of the update and
// of an idle transaction keep that wait under a second. The update also checks the key to
// artifact_versions: a commit that checked it would wait, with those locks, for whoever holds the
// version's row, and no statement limit bounds a commit. The rebuild before it holds no lock that a
// read or a save waits for, so a batch of one version, which no smaller batch could replace, has
// seconds for it. The operator's pause waits for the whole batch.
//
// A version that cannot be rebuilt in that time, or whose stored form is damaged, keeps its texts
// whole and the pass goes on after it. Where the update of a single text runs out of time, another
// transaction holds its row, and the pass goes past that text alone. A cancel by a person says nothing
// about the version, so it goes back to the caller. An idle transaction that the
// server ended says that this process stood still, and nothing about the version, so a batch of one
// version is tried once more before the pass goes past it. Every other error goes back to the caller,
// and the next call starts at the same place.
//
// The update asks again whether the row still holds the text that found the range: after a wait for a
// save PostgreSQL judges the update on the row as the save left it, but writes the range that was
// found before.
func CompactBlockTextsBatch(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
	return compactBlockTextsWithin(ctx, pool, after, blockTextCompactionDefaults)
}

func compactBlockTextsWithin(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor, limits blockTextCompactionLimits) (BlockTextCompactionBatch, error) {
	walStart, err := store.WALPosition(ctx, pool)
	if err != nil {
		return BlockTextCompactionBatch{Next: after}, fmt.Errorf("read WAL before block text compaction: %w", err)
	}
	batch, err := tryCompactBlockTexts(ctx, pool, after, limits)
	triedAgain := false
	for err != nil && ctx.Err() == nil && batch.goesPast(err) {
		switch {
		case len(batch.versions) > 1:
			limits.versions = 1
		case len(batch.versions) == 1 && batch.step == updatesBlockTexts && len(batch.chosen.blocks) > 1:
			limits.rows = max(1, batch.Scanned/2)
		case len(batch.versions) == 1 && !triedAgain && store.ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout):
			triedAgain = true
		case len(batch.versions) == 1:
			batch.skip(err)
			err = nil
			continue
		case limits.rows > 1:
			limits.rows = 1
		default:
			return BlockTextCompactionBatch{Next: after}, err
		}
		batch, err = tryCompactBlockTexts(ctx, pool, after, limits)
	}
	if err == nil && batch.Skipped != nil {
		err = batch.keepPastSkipped(ctx, pool, limits)
	}
	if err != nil {
		return BlockTextCompactionBatch{Next: after}, err
	}
	if batch.WALBytes, err = store.WALSince(ctx, pool, walStart); err != nil {
		return batch, fmt.Errorf("read WAL after block text compaction: %w", err)
	}
	return batch, nil
}

func tryCompactBlockTexts(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor, limits blockTextCompactionLimits) (BlockTextCompactionBatch, error) {
	batch := BlockTextCompactionBatch{Next: after}
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return batch, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := limits.bound(ctx, tx, limits.rebuild); err != nil {
		return batch, err
	}
	var artifact, block string
	var version int
	err = tx.QueryRow(ctx, `select paused, statement_timestamp(), coalesce(whole_artifact::text, ''), coalesce(whole_block, ''), coalesce(whole_version, 0)
		from document_block_text_compaction where singleton for update skip locked`).
		Scan(&batch.Paused, &batch.read, &artifact, &block, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		batch.Busy = true
		return batch, nil
	}
	if err != nil {
		return batch, fmt.Errorf("read block text compaction's pause and place: %w", err)
	}
	if after.whole() {
		batch.Next = after.at(artifact, block, version)
	}
	if batch.Paused {
		return batch, nil
	}
	if err := batch.plan(ctx, tx, limits); err != nil {
		return batch, err
	}
	batch.step = rebuildsVersions
	ranges, err := batch.findRanges(ctx, tx, limits)
	if err != nil {
		return batch, err
	}
	batch.step = updatesBlockTexts
	if err := batch.keepPlace(ctx, tx); err != nil {
		return batch, err
	}
	if len(ranges.blocks) > 0 {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(limits.update)); err != nil {
			return batch, fmt.Errorf("bound the update of block texts: %w", err)
		}
		if _, err := tx.Exec(ctx, checkShortenedVersionsInTheUpdate); err != nil {
			return batch, fmt.Errorf("check the versions of shortened texts in their update: %w", err)
		}
		tag, err := tx.Exec(ctx, shortenBlockTexts, ranges.artifacts, ranges.blocks, ranges.versions,
			ranges.places, ranges.lengths, ranges.sums, ranges.texts, blockTextCompactionVersionAge)
		if err != nil {
			return batch, fmt.Errorf("shorten past block texts: %w", err)
		}
		batch.Shortened = tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return batch, fmt.Errorf("commit block text compaction: %w", err)
	}
	return batch, nil
}

func (limits blockTextCompactionLimits) bound(ctx context.Context, tx pgx.Tx, statement time.Duration) error {
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true), set_config('transaction_timeout', $2, true),
		set_config('idle_in_transaction_session_timeout', $3, true), set_config('plan_cache_mode', 'force_custom_plan', true)`,
		milliseconds(statement), milliseconds(limits.transaction), milliseconds(blockTextCompactionIdle)); err != nil {
		return fmt.Errorf("bound block text compaction: %w", err)
	}
	return nil
}

func (batch *BlockTextCompactionBatch) keepPlace(ctx context.Context, tx pgx.Tx) error {
	next := batch.Next
	var err error
	switch {
	case !next.whole() && batch.Done:
		due, rested := next.Began.Add(changedBlockTextsPeriod), next.Now.Add(changedBlockTextsRest)
		if due.Before(rested) {
			due = next.Began.Add(changedBlockTextsPeriod)
		}
		_, err = tx.Exec(ctx, `update document_block_text_compaction set changed_since = $1, changed_due_at = $2,
			changed_began = null, changed_artifact = null where singleton`,
			next.since, due)
	case !next.whole() && next.finished == "":
		return nil
	case !next.whole():
		_, err = tx.Exec(ctx, `update document_block_text_compaction set changed_began = $1, changed_artifact = $2::uuid
			where singleton and changed_artifact is distinct from $2::uuid`, next.since, next.finished)
	default:
		var artifact, block *string
		var version *int
		var due *time.Time
		if batch.Done {
			due = new(next.Began.Add(wholeBlockTextsPeriod))
		} else {
			artifact, block, version = &next.Artifact, &next.Block, &next.Version
		}
		_, err = tx.Exec(ctx, `update document_block_text_compaction set whole_artifact = $1, whole_block = $2, whole_version = $3,
			whole_due_at = coalesce($4, whole_due_at), changed_since = coalesce(changed_since, $5),
			changed_due_at = coalesce(changed_due_at, $6) where singleton`,
			artifact, block, version, due, batch.read, next.Began.Add(changedBlockTextsPeriod))
	}
	if err != nil {
		return fmt.Errorf("keep the place of block text compaction: %w", err)
	}
	return nil
}

func (batch *BlockTextCompactionBatch) keepPastSkipped(ctx context.Context, pool blockTextCompactionPool, limits blockTextCompactionLimits) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := limits.bound(ctx, tx, limits.update); err != nil {
		return err
	}
	if err := batch.keepPlace(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the place past a skipped version: %w", err)
	}
	return nil
}

func milliseconds(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }

type blockTextKeys struct {
	artifacts, blocks []string
	versions          []int
}

func (k *blockTextKeys) add(artifact, block string, version int) {
	k.artifacts, k.blocks, k.versions = append(k.artifacts, artifact), append(k.blocks, block), append(k.versions, version)
}

type blockTextRanges struct {
	blockTextKeys
	places, lengths []int
	sums, texts     []string
}

func (batch *BlockTextCompactionBatch) plan(ctx context.Context, tx pgx.Tx, limits blockTextCompactionLimits) error {
	after := batch.Next
	window := after.documents[:min(limits.rows, len(after.documents))]
	rows, err := tx.Query(ctx, scanCompactionBlockTexts, after.Artifact, after.Block, after.Version, limits.rows,
		blockTextCompactionVersionAge, after.whole(), window)
	if err != nil {
		return fmt.Errorf("scan block texts for compaction: %w", err)
	}
	type scannedRow struct {
		artifact, block string
		version         int
		versionBytes    *int64
	}
	scanned, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scannedRow, error) {
		var r scannedRow
		err := row.Scan(&r.artifact, &r.block, &r.version, &r.versionBytes)
		return r, err
	})
	if err != nil {
		return fmt.Errorf("scan block texts for compaction: %w", err)
	}
	for _, r := range scanned {
		unbuilt := r.artifact == after.Artifact && slices.Contains(after.unbuilt, r.version)
		if unbuilt && r.versionBytes != nil {
			batch.SkippedRows++
		}
		if r.versionBytes != nil && !unbuilt {
			version := DocumentVersion{r.artifact, r.version}
			if !slices.Contains(batch.versions, version) {
				if len(batch.versions) > 0 && (len(batch.versions) == limits.versions ||
					batch.VersionBytes+*r.versionBytes > limits.versionBytes) {
					return nil
				}
				batch.versions = append(batch.versions, version)
				batch.VersionBytes += *r.versionBytes
			}
			batch.chosen.add(r.artifact, r.block, r.version)
		}
		batch.Next = batch.Next.at(r.artifact, r.block, r.version)
		batch.Scanned++
	}
	if len(scanned) < limits.rows {
		batch.Next.documents = after.documents[len(window):]
		batch.Done = len(batch.Next.documents) == 0
		if len(window) > 0 {
			batch.Next.finished = window[len(window)-1]
		}
	}
	return nil
}

func (batch *BlockTextCompactionBatch) findRanges(ctx context.Context, tx pgx.Tx, limits blockTextCompactionLimits) (blockTextRanges, error) {
	var ranges blockTextRanges
	switch len(batch.versions) {
	case 0:
		return ranges, nil
	case 1:
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(limits.loneRebuild)); err != nil {
			return ranges, fmt.Errorf("bound the rebuild of one version: %w", err)
		}
	}
	artifacts, numbers := make([]string, len(batch.versions)), make([]int, len(batch.versions))
	for i, version := range batch.versions {
		artifacts[i], numbers[i] = version.Artifact, version.Number
	}
	rows, err := tx.Query(ctx, findBlockTextRanges, artifacts, numbers, batch.chosen.artifacts, batch.chosen.blocks, batch.chosen.versions)
	if err != nil {
		return ranges, fmt.Errorf("find block texts in their versions: %w", err)
	}
	var artifact, block, sum, text string
	var version, place, length int
	if _, err := pgx.ForEachRow(rows, []any{&artifact, &block, &version, &place, &length, &sum, &text}, func() error {
		if place > 0 {
			ranges.add(artifact, block, version)
			ranges.places, ranges.lengths, ranges.sums = append(ranges.places, place), append(ranges.lengths, length), append(ranges.sums, sum)
			ranges.texts = append(ranges.texts, text)
		}
		return nil
	}); err != nil {
		return ranges, fmt.Errorf("find block texts in their versions: %w", err)
	}
	return ranges, nil
}

const compactableBlockText = `octet_length(b.kept_text) >= 4096
	and (b.kept_text !~ '^ *:{3,}[a-z][a-z_]*' or b.kept_text ~ '^ *:{3,}plan_task([ {\r\n]|$)')`

func isPastBlockText(age string) string {
	return `exists (select from document_block_texts later where later.artifact_id = b.artifact_id
		and later.block_id = b.block_id and later.version > b.version)
	and exists (select from artifact_versions v where v.artifact_id = b.artifact_id and v.number = b.version
		and v.created_at <= statement_timestamp() - ` + age + `::interval)`
}

var scanCompactionBlockTexts = `with scanned as materialized (
	select b.artifact_id, b.block_id, b.version, b.kept_text
	from document_block_texts b
	where ($1 = '' or (b.artifact_id, b.block_id, b.version) > (nullif($1, '')::uuid, $2, $3))
		and ($6 or b.artifact_id = any($7::uuid[]))
	order by b.artifact_id, b.block_id, b.version limit $4
)
select b.artifact_id::text, b.block_id, b.version,
	case when ` + compactableBlockText + ` and ` + isPastBlockText("$5") + `
	then (select ` + versions.DocumentSizeOf("v") + ` from artifact_versions v
		where v.artifact_id = b.artifact_id and v.number = b.version) end
from scanned b order by b.artifact_id, b.block_id, b.version`

const findBlockTextRanges = `with markdown as materialized (
	select v.artifact, v.number, convert_to(artifact_version_text(v.artifact, v.number), 'UTF8') as bytes
	from unnest($1::uuid[], $2::int[]) v(artifact, number)
), texts as materialized (
	select b.artifact_id, b.block_id, b.version, b.kept_text, convert_to(b.kept_text, 'UTF8') as bytes
	from unnest($3::uuid[], $4::text[], $5::int[]) chosen(artifact, block, version)
	join document_block_texts b on b.artifact_id = chosen.artifact and b.block_id = chosen.block and b.version = chosen.version
	where ` + compactableBlockText + `
)
select t.artifact_id::text, t.block_id, t.version, coalesce(position(t.bytes in m.bytes), 0),
	octet_length(t.bytes), encode(sha256(t.bytes), 'hex'), t.kept_text
from texts t join markdown m on m.artifact = t.artifact_id and m.number = t.version`

const checkShortenedVersionsInTheUpdate = `set constraints document_block_texts_shortened_version_fkey immediate`

var shortenBlockTexts = `update document_block_texts b set
	shortened_offset = r.place, shortened_length = r.length, shortened_sha256 = r.sum,
	shortened_opening = left(b.kept_text, 300), shortened_version = b.version, kept_text = null
from unnest($1::uuid[], $2::text[], $3::int[], $4::int[], $5::int[], $6::text[], $7::text[]) r(artifact, block, version, place, length, sum, text)
where b.artifact_id = r.artifact and b.block_id = r.block and b.version = r.version
	and b.kept_text = r.text
	and ` + isPastBlockText("$8")
