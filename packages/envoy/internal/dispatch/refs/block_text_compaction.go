package refs

import (
	"context"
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

// The nightly export copies artifact_versions and document_block_texts up to its time limit of
// 7 h 50 min apart, and a shortened text whose version the export lacks makes the foreign key refuse
// the load of the table.
const blockTextCompactionVersionAge = 12 * time.Hour

const blockTextCompactionAdvisoryKey int64 = 728803

const blockTextCompactionIdle = 200 * time.Millisecond

type blockTextCompactionLimits struct {
	rows, versions               int
	versionBytes                 int64
	rebuild, update, transaction time.Duration
}

// A save waits only for the update's row locks, so update and blockTextCompactionIdle together stay
// under a second. The rebuild before it holds no lock that a read or a save waits for.
var blockTextCompactionDefaults = blockTextCompactionLimits{
	rows: 512, versions: 512, versionBytes: 1 << 20,
	rebuild: 750 * time.Millisecond, update: 750 * time.Millisecond, transaction: 900 * time.Millisecond,
}

// BlockTextCompactionCursor is the last row a pass has judged. Its zero value starts a pass.
type BlockTextCompactionCursor struct {
	Artifact string
	Block    string
	Version  int
	// The versions of Artifact that ran out of time. A version's rows lie apart in the table's key
	// order, so without them each of its blocks would run out of time again.
	slow []int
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
}

type blockTextCompactionPool interface {
	Pool
	duty.Writer
}

// CompactBlockTextsBatch shortens the next past texts after the cursor in one transaction. A batch
// takes its first version whatever its size, so a large version cannot stop a pass.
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
	if err != nil {
		return BlockTextCompactionBatch{Next: after}, err
	}
	if err := pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, walStart).Scan(&batch.WALBytes); err != nil {
		return batch, fmt.Errorf("read WAL after block text compaction: %w", err)
	}
	return batch, nil
}

// PostgreSQL's transaction_timeout, which also closes the connection. pgerrcode has no name for it.
const transactionTimeout = "25P04"

func tryCompactBlockTexts(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor, limits blockTextCompactionLimits) (BlockTextCompactionBatch, error) {
	batch := BlockTextCompactionBatch{Next: after}
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return batch, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true), set_config('transaction_timeout', $2, true),
		set_config('idle_in_transaction_session_timeout', $3, true)`,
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
	if err := tx.QueryRow(ctx, `select paused from document_block_text_compaction where singleton`).Scan(&batch.Paused); err != nil {
		return batch, fmt.Errorf("read block text compaction's pause: %w", err)
	}
	if batch.Paused {
		return batch, nil
	}
	chosen, err := batch.plan(ctx, tx, limits)
	if err != nil {
		return batch, err
	}
	ranges, err := batch.findRanges(ctx, tx, chosen)
	if err != nil {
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
	rows, err := tx.Query(ctx, scanCompactionBlockTexts, after.Artifact, after.Block, after.Version, limits.rows,
		blockTextCompactionVersionAge)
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
		next := BlockTextCompactionCursor{Artifact: r.artifact, Block: r.block, Version: r.version}
		if r.artifact == batch.Next.Artifact {
			next.slow = batch.Next.slow
		}
		batch.Next = next
		batch.Scanned++
	}
	batch.Done = len(scanned) < limits.rows
	return chosen, nil
}

func (batch *BlockTextCompactionBatch) findRanges(ctx context.Context, tx pgx.Tx, chosen blockTextKeys) (blockTextRanges, error) {
	var ranges blockTextRanges
	if len(batch.versions) == 0 {
		return ranges, nil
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

// A save can replace a text between the scan and the range's read, so both ask this of the text.
const compactableBlockText = `octet_length(b.kept_text) >= 4096
	and (b.kept_text !~ '^ *:{3,}[a-z][a-z_]*' or b.kept_text ~ '^ *:{3,}plan_task([ {\r\n]|$)')`

var scanCompactionBlockTexts = `with scanned as materialized (
	select b.artifact_id, b.block_id, b.version, b.kept_text
	from document_block_texts b
	where $1 = '' or (b.artifact_id, b.block_id, b.version) > (nullif($1, '')::uuid, $2, $3)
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

// After a wait for a save, PostgreSQL judges the update's conditions on the row as the save left it,
// but keeps the values of r. Equality with the text used to find the range prevents a stale mark.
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
