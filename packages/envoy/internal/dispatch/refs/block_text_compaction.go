package refs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	BlockTextCompactionVersionBytes        = 1 << 20
	BlockTextCompactionStatementTime       = 750 * time.Millisecond
	blockTextCompactionRows                = 2048
	BlockTextCompactionAdvisoryKey   int64 = 728803
)

type BlockTextCompactionCursor struct {
	Artifact string
	Block    string
	Version  int
}

type BlockTextCompactionBatch struct {
	Next         BlockTextCompactionCursor
	Scanned      int
	Shortened    int64
	VersionBytes int64
	WALBytes     int64
	Done         bool
	Paused       bool
	Busy         bool
}

type blockTextCompactionPool interface {
	Pool
	duty.Writer
}

func CompactBlockTextsBatch(ctx context.Context, pool blockTextCompactionPool, after BlockTextCompactionCursor) (BlockTextCompactionBatch, error) {
	result := BlockTextCompactionBatch{Next: after}
	var walStart string
	if err := pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&walStart); err != nil {
		return result, fmt.Errorf("read WAL before block text compaction: %w", err)
	}
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `set local statement_timeout = '750ms'; set local lock_timeout = '50ms';
		set local transaction_timeout = '900ms'; set local idle_in_transaction_session_timeout = '100ms'`); err != nil {
		return result, err
	}
	var held bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, BlockTextCompactionAdvisoryKey).Scan(&held); err != nil {
		return result, err
	}
	if !held {
		result.Busy = true
		return result, nil
	}
	if err := tx.QueryRow(ctx, `select paused from document_block_text_compaction where singleton`).Scan(&result.Paused); err != nil {
		return result, fmt.Errorf("read block text compaction pause: %w", err)
	}
	if result.Paused {
		return result, nil
	}
	rows, err := tx.Query(ctx, `with scanned as materialized (
		select b.artifact_id, b.block_id, b.version, b.kept_text, b.shortened_version
		from document_block_texts b
		where ($1 = '' or (b.artifact_id, b.block_id, b.version) > (nullif($1, '')::uuid, $2, $3))
		order by b.artifact_id, b.block_id, b.version limit $4
	)
	select b.artifact_id::text, b.block_id, b.version,
		case when b.shortened_version is null and octet_length(b.kept_text) >= 4096
			and (b.kept_text !~ '^ *:{3,}[a-z][a-z_]*' or b.kept_text ~ '^ *:{3,}plan_task([ {\r\n]|$)')
			and exists (select from document_block_texts later where later.artifact_id = b.artifact_id
				and later.block_id = b.block_id and later.version > b.version)
		then (select `+versions.DocumentSizeOf("v")+` from artifact_versions v
			where v.artifact_id = b.artifact_id and v.number = b.version) end
	from scanned b order by b.artifact_id, b.block_id, b.version`, after.Artifact, after.Block, after.Version, blockTextCompactionRows)
	if err != nil {
		return result, fmt.Errorf("scan block texts for compaction: %w", err)
	}
	type candidate struct {
		key   BlockTextCompactionCursor
		bytes *int64
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.key.Artifact, &c.key.Block, &c.key.Version, &c.bytes)
		return c, err
	})
	if err != nil {
		return result, err
	}
	type versionKey struct {
		artifact string
		version  int
	}
	versionIndexes := map[versionKey]int{}
	var artifacts []string
	var numbers []int
	var blocks []string
	var blockArtifacts []string
	var blockVersions []int
	for _, c := range candidates {
		if c.bytes != nil {
			key := versionKey{c.key.Artifact, c.key.Version}
			if _, seen := versionIndexes[key]; !seen {
				if result.VersionBytes+*c.bytes > BlockTextCompactionVersionBytes {
					break
				}
				versionIndexes[key] = len(artifacts)
				artifacts = append(artifacts, key.artifact)
				numbers = append(numbers, key.version)
				result.VersionBytes += *c.bytes
			}
			blocks = append(blocks, c.key.Block)
			blockArtifacts = append(blockArtifacts, c.key.Artifact)
			blockVersions = append(blockVersions, c.key.Version)
		}
		result.Next = c.key
		result.Scanned++
	}
	result.Done = len(candidates) < blockTextCompactionRows && result.Scanned == len(candidates)
	if len(blocks) > 0 {
		tag, err := tx.Exec(ctx, compactBlockTexts, artifacts, numbers, blockArtifacts, blocks, blockVersions)
		if err != nil {
			return BlockTextCompactionBatch{Next: after}, fmt.Errorf("shorten past block texts: %w", err)
		}
		result.Shortened = tag.RowsAffected()
	}
	if err := tx.Commit(ctx); err != nil {
		return BlockTextCompactionBatch{Next: after}, fmt.Errorf("commit block text compaction: %w", err)
	}
	if err := pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, walStart).Scan(&result.WALBytes); err != nil {
		return result, fmt.Errorf("read WAL after block text compaction: %w", err)
	}
	return result, nil
}

// Version text is immutable. The target row's kept_text stays in the UPDATE's own expressions so
// PostgreSQL rechecks its current bytes after waiting for a concurrent save, including its range.
const compactBlockTexts = `with markdown as materialized (
	select v.artifact, v.number, convert_to(artifact_version_text(v.artifact, v.number), 'UTF8') as bytes
	from unnest($1::uuid[], $2::int[]) v(artifact, number)
)
update document_block_texts b set
	shortened_offset = position(convert_to(b.kept_text, 'UTF8') in m.bytes),
	shortened_length = octet_length(b.kept_text),
	shortened_sha256 = encode(sha256(convert_to(b.kept_text, 'UTF8')), 'hex'),
	shortened_opening = left(b.kept_text, 300), shortened_version = b.version, kept_text = null
from markdown m, unnest($3::uuid[], $4::text[], $5::int[]) chosen(artifact, block, version)
where b.artifact_id = chosen.artifact and b.block_id = chosen.block and b.version = chosen.version
	and m.artifact = b.artifact_id and m.number = b.version
	and b.shortened_offset is null and b.shortened_length is null and b.shortened_sha256 is null
	and b.shortened_opening is null and b.shortened_version is null
	and octet_length(b.kept_text) >= 4096
	and (b.kept_text !~ '^ *:{3,}[a-z][a-z_]*' or b.kept_text ~ '^ *:{3,}plan_task([ {\r\n]|$)')
	and exists (select from document_block_texts later where later.artifact_id = b.artifact_id
		and later.block_id = b.block_id and later.version > b.version)
	and position(convert_to(b.kept_text, 'UTF8') in m.bytes) > 0`
