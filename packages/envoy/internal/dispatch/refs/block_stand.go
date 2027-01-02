package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type blockStand struct {
	held          bool
	version       *int
	storeVersion  *int
	owed          bool
	owedRule      int
	latestIndexed *int
}

func (s blockStand) admits(version, rule int) bool {
	return !s.held || s.version == nil || *s.version < version ||
		*s.version == version && s.owed && (s.owedRule <= rule || s.storeVersion == nil || *s.storeVersion < version)
}

func (s blockStand) stale() bool {
	if s.storeVersion == nil || s.latestIndexed == nil {
		return s.storeVersion != nil || s.latestIndexed != nil
	}
	return *s.storeVersion != *s.latestIndexed
}

func (s blockStand) projectsTheStore() bool {
	return s.version != nil && s.storeVersion != nil && *s.version == *s.storeVersion && !s.owed && !s.stale()
}

func (s blockStand) indexedAt(version, rule int) blockStand {
	latest := version
	if s.latestIndexed != nil && *s.latestIndexed > latest {
		latest = *s.latestIndexed
	}
	stand := blockStand{held: true, version: &version, storeVersion: &version, latestIndexed: &latest}
	if s.owed && s.owedRule > rule {
		stand.owed, stand.owedRule = true, s.owedRule
	}
	return stand
}

func readBlockStand(ctx context.Context, q store.Queryer, artifactID string) (blockStand, error) {
	var stand blockStand
	if err := q.QueryRow(ctx, `
		select v.artifact_id is not null, v.version, v.store_version, v.store_owed_at is not null,
		       coalesce(v.store_owed_rule, 1),
		       (select max(i.version) from document_indexed_versions i where i.artifact_id = d.id)
		from (select $1::uuid as id) d
		left join document_block_versions v on v.artifact_id = d.id
	`, artifactID).Scan(&stand.held, &stand.version, &stand.storeVersion, &stand.owed, &stand.owedRule, &stand.latestIndexed); err != nil {
		return blockStand{}, fmt.Errorf("read the version the blocks of %s stand at: %w", artifactID, err)
	}
	return stand, nil
}

func (b BlockIndexing) queueStand(batch *store.WriteBatch) {
	batch.Queue(fmt.Sprintf("record the blocks of %s indexed at version %d", b.artifactID, b.version),
		RevisionFenceStatement, b.artifactID, b.version, b.rule).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(nil); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return fmt.Errorf("the revision fence refused the block index of %s at version %d: its document_block_versions row moved after the pass read it, and the pass commits nothing",
			b.artifactID, b.version)
	})
}

const RevisionFenceLock = `select 1 from document_block_versions where artifact_id = $1 for no key update`

var RevisionFenceStatement = `
		insert into document_block_versions (artifact_id, version, store_version, windows_owed_at) values ($1, $2, $2, now())
		on conflict (artifact_id) do update set version = excluded.version, store_version = excluded.store_version,
			store_owed_at = case when document_block_versions.store_owed_rule <= $3 then null
				else document_block_versions.store_owed_at end,
			windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at)
		where document_block_versions.version is null or document_block_versions.version < excluded.version
		   or document_block_versions.version = excluded.version and ` + OwedMarkListed("document_block_versions", "$3") + `
		returning 1
	`

const BlockIndexMarkingRule = 2

func OwedMarkListed(row, rule string) string {
	return row + `.store_owed_at is not null and (` + row + `.store_owed_rule <= ` + rule +
		` or ` + row + `.store_version is null or ` + row + `.store_version < ` + row + `.version)`
}

func OwedRuleKept(row, rule string) string {
	return `case when ` + owedColumn(row, "store_owed_at") + ` is null then ` + rule +
		` else greatest(` + owedColumn(row, "store_owed_rule") + `, ` + rule + `) end`
}

func OwedMarkAbsent(row, rule string) string {
	return `(` + owedColumn(row, "store_owed_at") + ` is null or ` + owedColumn(row, "store_owed_rule") + ` < ` + rule + `)`
}

// MarkVersionedDocuments owes an index to those of the documents $1 whose version their blocks do not stand at.
var MarkVersionedDocuments = `
	with held as (
		select b.artifact_id from document_block_versions b
		where b.artifact_id = any($1::uuid[])
		  and ` + OwedMarkAbsent("b", "$2::integer") + `
		  and not coalesce(b.store_version = b.version, false)
		order by b.artifact_id
		for no key update of b
	),
	marked as (
		update document_block_versions b set store_owed_at = coalesce(b.store_owed_at, now()), store_owed_rule = $2::integer
		from held
		where b.artifact_id = held.artifact_id and ` + OwedMarkAbsent("b", "$2::integer") + `
		returning b.artifact_id
	)
	select count(*) from marked`

func owedColumn(row, column string) string {
	if row == "" {
		return column
	}
	return row + "." + column
}

var OwedBlockIndexDebts = `
		select coalesce(
		         (select v.created_at from artifact_versions v
		          where v.artifact_id = b.artifact_id and ` + versions.HeadForm.IsDocument("v") + `
		          order by v.number desc limit 1),
		         a.created_at) as owed_at
		from document_block_versions b
		left join artifacts a on a.id = b.artifact_id
		where (b.version is null or ` + OwedMarkListed("b", "$1::integer") + `)
		  and ` + DocumentNotRetired("b.artifact_id")

func OwedTimeText(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}
