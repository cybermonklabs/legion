package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	latestOther   bool
}

// IndexedThrough reports whether a write can compare with the index without skipping a version.
func (i BlockIndex) IndexedThrough(number int) bool {
	return i.IndexedVersion() >= number-1
}

// IndexedVersion is the last published block index, or zero before the first index.
func (i BlockIndex) IndexedVersion() int {
	if i.stand.latestIndexed == nil {
		return 0
	}
	return *i.stand.latestIndexed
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
	var renderer *int
	if err := q.QueryRow(ctx, `
		select v.artifact_id is not null, v.version, v.store_version, v.store_owed_at is not null,
		       coalesce(v.store_owed_rule, 1),
		       latest.version, written.renderer_version
		from (select $1::uuid as id) d
		left join document_block_versions v on v.artifact_id = d.id
		left join lateral (
			select max(i.version) as version from document_indexed_versions i where i.artifact_id = d.id
		) latest on true
		left join artifact_versions written on written.artifact_id = d.id and written.number = latest.version
	`, artifactID).Scan(&stand.held, &stand.version, &stand.storeVersion, &stand.owed, &stand.owedRule, &stand.latestIndexed, &renderer); err != nil {
		return blockStand{}, fmt.Errorf("read the version the blocks of %s stand at: %w", artifactID, err)
	}
	stand.latestOther = stand.latestIndexed != nil && pmdoc.OtherRenderer(renderer)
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

func owedColumn(row, column string) string {
	if row == "" {
		return column
	}
	return row + "." + column
}

func OwedBlockIndexDebtsOver(markRule, retirements bool, form versions.Form) string {
	owed := `b.version is null`
	if markRule {
		owed = `(` + owed + ` or ` + OwedMarkListed("b", "$1::integer") + `)`
	}
	debts := owedBlockIndexDebtsFrom(form) + `
		where ` + owed
	if retirements {
		debts += `
		  and not ` + DocumentRetired("b.artifact_id")
	}
	return debts
}

var OwedBlockIndexDebts = OwedBlockIndexDebtsOver(true, true, versions.HeadForm)

func owedBlockIndexDebtsFrom(form versions.Form) string {
	return `
		select coalesce(
		         (select v.created_at from artifact_versions v
		          where v.artifact_id = b.artifact_id and ` + form.IsDocument("v") + `
		          order by v.number desc limit 1),
		         a.created_at) as owed_at
		from document_block_versions b
		left join artifacts a on a.id = b.artifact_id`
}

func OwedTimeText(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}
