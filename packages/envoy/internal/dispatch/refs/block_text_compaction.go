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

const blockTextCompactionAdvisoryKey int64 = 728803

const blockTextCompactionIdle = 200 * time.Millisecond

const (
	changedBlockTextsPeriod = 6 * time.Hour
	wholeBlockTextsPeriod   = 7 * 24 * time.Hour
	changedDocumentsTimeout = 2 * time.Minute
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
// kind counts. ChangedBlockTexts starts a pass over the changed documents. Every other cursor, the
// zero value included, is a pass over the whole table, whose batches go on after the row that
// document_block_text_compaction names and not after this one. A pass over the changed documents goes
// on after this cursor in its process, and in another one after the last document that it finished,
// since a document's rows are few beside those of all documents. The cursor also holds the versions of
// Artifact that ran out of time: a version's rows lie apart in the table's key order, so each of its
// blocks would run out of time again.
type BlockTextCompactionCursor struct {
	Began    time.Time
	Artifact string
	Block    string
	Version  int
	slow     []int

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
		c.slow, c.documents = nil, c.documents[first:]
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
// beginning of this one. A text becomes one when a later version arrives or when its own version turns
// old enough, so its document has a version created after that time less blockTextCompactionVersionAge.
// It also becomes one when an indexing writes it, or a later text of its block, at a version that is
// old already, which document_block_versions.texts_written_at records. That is the time at which the
// indexing's transaction began, and blockTextWriteLag is longer than such a transaction lasts.
// It reads the whole of artifact_versions, which has no index on created_at, so a pass reads it once.
func ChangedBlockTexts(ctx context.Context, pool blockTextCompactionPool, began time.Time) (BlockTextCompactionCursor, error) {
	cursor := BlockTextCompactionCursor{Began: began}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(changedDocumentsTimeout)); err != nil {
			return err
		}
		var last time.Time
		if err := tx.QueryRow(ctx, `select coalesce(changed_began, statement_timestamp()), coalesce(changed_since, statement_timestamp()),
				coalesce(changed_artifact::text, '')
			from document_block_text_compaction where singleton`).Scan(&cursor.since, &last, &cursor.finished); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select changed.artifact_id::text from (
				select artifact_id from artifact_versions where created_at > $1::timestamptz - $2::interval
				union select artifact_id from document_block_versions where texts_written_at > $1::timestamptz - $3::interval
			) changed where $4 = '' or changed.artifact_id > nullif($4, '')::uuid
			order by changed.artifact_id`, last, blockTextCompactionVersionAge, blockTextWriteLag, cursor.finished)
		if err != nil {
			return err
		}
		cursor.documents, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return BlockTextCompactionCursor{}, fmt.Errorf("list the documents changed since the last block text compaction: %w", err)
	}
	return cursor, nil
}

// DocumentVersion names one version of a document.
type DocumentVersion struct {
	Artifact string
	Number   int
}

// BlockTextCompactionBatch is what one batch did. Skipped is the version whose texts stay whole
// because its rebuild or their update ran out of time.
type BlockTextCompactionBatch struct {
	Next         BlockTextCompactionCursor
	Scanned      int
	Shortened    int64
	Skipped      *DocumentVersion
	SkippedRows  int
	VersionBytes int64
	WALBytes     int64
	Done         bool
	Paused       bool
	Busy         bool

	versions []DocumentVersion
	selected int
	read     time.Time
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
// of an idle transaction keep that wait under a second. The rebuild before it holds no lock that a
// read or a save waits for, so a batch of one version, which no smaller batch could replace, has
// seconds for it. The operator's pause waits for the whole batch.
//
// The update asks again whether the row still holds the text that found the range: after a wait for a
// save PostgreSQL judges the update on the row as the save left it, but writes the range that was
// found before.
func CompactBlockTextsBatch(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
	return compactBlockTextsWithin(ctx, pool, after, blockTextCompactionDefaults)
}

func compactBlockTextsWithin(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor, limits blockTextCompactionLimits) (BlockTextCompactionBatch, error) {
	var walStart string
	if err := pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&walStart); err != nil {
		return BlockTextCompactionBatch{Next: after}, fmt.Errorf("read WAL before block text compaction: %w", err)
	}
	batch, err := tryCompactBlockTexts(ctx, pool, after, limits)
	for err != nil && ctx.Err() == nil && store.ReadSQLState(err).Is(pgerrcode.QueryCanceled, pgerrcode.IdleInTransactionSessionTimeout, transactionTimeout) {
		switch {
		case len(batch.versions) == 1 && batch.selected > 1:
			limits.rows = max(1, batch.Scanned/2)
		case len(batch.versions) == 1:
			skipped := batch.versions[0]
			batch.Skipped, batch.Shortened, err = &skipped, 0, nil
			batch.SkippedRows += batch.selected
			if batch.Next.Artifact == skipped.Artifact {
				batch.Next.slow = append(slices.Clone(batch.Next.slow), skipped.Number)
			}
			continue
		case len(batch.versions) > 1:
			limits.versions = 1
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
	if err := pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, walStart).Scan(&batch.WALBytes); err != nil {
		return batch, fmt.Errorf("read WAL after block text compaction: %w", err)
	}
	return batch, nil
}

const transactionTimeout = "25P04"

func tryCompactBlockTexts(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor, limits blockTextCompactionLimits) (BlockTextCompactionBatch, error) {
	batch := BlockTextCompactionBatch{Next: after}
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return batch, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true), set_config('transaction_timeout', $2, true),
		set_config('idle_in_transaction_session_timeout', $3, true), set_config('plan_cache_mode', 'force_custom_plan', true)`,
		milliseconds(limits.rebuild), milliseconds(limits.transaction), milliseconds(blockTextCompactionIdle)); err != nil {
		return batch, fmt.Errorf("bound block text compaction: %w", err)
	}
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, blockTextCompactionAdvisoryKey).Scan(&held); err != nil {
		return batch, fmt.Errorf("try for block text compaction's key: %w", err)
	}
	if !held {
		batch.Busy = true
		return batch, nil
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
	chosen, err := batch.plan(ctx, tx, limits)
	if err != nil {
		return batch, err
	}
	ranges, err := batch.findRanges(ctx, tx, chosen, limits)
	if err != nil {
		return batch, err
	}
	if err := batch.keepPlace(ctx, tx); err != nil {
		return batch, err
	}
	if len(ranges.blocks) > 0 {
		if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(limits.update)); err != nil {
			return batch, fmt.Errorf("bound the update of block texts: %w", err)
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

func (batch *BlockTextCompactionBatch) keepPlace(ctx context.Context, tx pgx.Tx) error {
	next := batch.Next
	var err error
	switch {
	case !next.whole() && batch.Done:
		_, err = tx.Exec(ctx, `update document_block_text_compaction set changed_since = $1, changed_due_at = $2,
			changed_began = null, changed_artifact = null where singleton`,
			next.since, next.Began.Add(changedBlockTextsPeriod))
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
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(limits.update)); err != nil {
		return fmt.Errorf("bound the place past a skipped version: %w", err)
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

func (batch *BlockTextCompactionBatch) plan(ctx context.Context, tx pgx.Tx, limits blockTextCompactionLimits) (blockTextKeys, error) {
	var chosen blockTextKeys
	after := batch.Next
	window := after.documents[:min(limits.rows, len(after.documents))]
	rows, err := tx.Query(ctx, scanCompactionBlockTexts, after.Artifact, after.Block, after.Version, limits.rows,
		blockTextCompactionVersionAge, after.whole(), window)
	if err != nil {
		return chosen, fmt.Errorf("scan block texts for compaction: %w", err)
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
		return chosen, fmt.Errorf("scan block texts for compaction: %w", err)
	}
	for _, r := range scanned {
		slow := r.artifact == after.Artifact && slices.Contains(after.slow, r.version)
		if slow && r.versionBytes != nil {
			batch.SkippedRows++
		}
		if r.versionBytes != nil && !slow {
			version := DocumentVersion{r.artifact, r.version}
			if !slices.Contains(batch.versions, version) {
				if len(batch.versions) > 0 && (len(batch.versions) == limits.versions ||
					batch.VersionBytes+*r.versionBytes > limits.versionBytes) {
					return chosen, nil
				}
				batch.versions = append(batch.versions, version)
				batch.VersionBytes += *r.versionBytes
			}
			chosen.add(r.artifact, r.block, r.version)
			batch.selected++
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
	return chosen, nil
}

func (batch *BlockTextCompactionBatch) findRanges(ctx context.Context, tx pgx.Tx, chosen blockTextKeys, limits blockTextCompactionLimits) (blockTextRanges, error) {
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
	rows, err := tx.Query(ctx, findBlockTextRanges, artifacts, numbers, chosen.artifacts, chosen.blocks, chosen.versions)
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

var scanCompactionBlockTexts = `with scanned as materialized (
	select b.artifact_id, b.block_id, b.version, b.kept_text
	from document_block_texts b
	where ($1 = '' or (b.artifact_id, b.block_id, b.version) > (nullif($1, '')::uuid, $2, $3))
		and ($6 or b.artifact_id = any($7::uuid[]))
	order by b.artifact_id, b.block_id, b.version limit $4
)
select b.artifact_id::text, b.block_id, b.version,
	case when ` + compactableBlockText + `
		and exists (select from document_block_texts later where later.artifact_id = b.artifact_id
			and later.block_id = b.block_id and later.version > b.version)
	then (select ` + versions.DocumentSizeOf("v") + ` from artifact_versions v
		where v.artifact_id = b.artifact_id and v.number = b.version
		and v.created_at <= statement_timestamp() - $5::interval) end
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

const shortenBlockTexts = `update document_block_texts b set
	shortened_offset = r.place, shortened_length = r.length, shortened_sha256 = r.sum,
	shortened_opening = left(b.kept_text, 300), shortened_version = b.version, kept_text = null
from unnest($1::uuid[], $2::text[], $3::int[], $4::int[], $5::int[], $6::text[], $7::text[]) r(artifact, block, version, place, length, sum, text)
where b.artifact_id = r.artifact and b.block_id = r.block and b.version = r.version
	and b.kept_text = r.text
	and exists (select from document_block_texts later where later.artifact_id = b.artifact_id
		and later.block_id = b.block_id and later.version > b.version)
	and exists (select from artifact_versions v where v.artifact_id = b.artifact_id and v.number = b.version
		and v.created_at <= statement_timestamp() - $8::interval)`
