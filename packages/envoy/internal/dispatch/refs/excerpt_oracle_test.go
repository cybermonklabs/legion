package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file keeps main's excerpt statements, the writes and reads of the excerpt columns of refs
// (excerpt_version, excerpt_block_id, excerpt_text) as refs/excerpts.go held them at commit
// 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1, the base of dispatch://INFRA-7790: RecordExcerpts,
// QueueRecordExcerpts, ExcerptsMoved, StoredExcerpts, driftedExcerptsAtQuery with the
// DriftedExcerptsAt that runs it, ClearExcerpts and MarkStaleExcerpts, each under the name main
// plus its own, with excerptColumns, which they bind their excerpts with. The bodies are copied as
// they were, so a twin document or database written through these alone is what the previous
// build alone writes and answers: the oracle this build's excerpt writers are held to, during a
// roll in which both builds write one database and after a rollback. Change none of them with
// this build's writers: they are main's, and an oracle that moved with the code it judges would
// judge nothing. They read no table this build added (reference_excerpt_freshness), as main reads
// none.

// mainRecordExcerpts is main's RecordExcerpts: it writes every mention of fromID whose excerpt is
// owed (excerpt_version null) or older than version, the reconciliation's guard, and returns the
// targets whose served answer it moved.
func mainRecordExcerpts(ctx context.Context, q Queryer, fromID string, version int, excerpts map[Target]model.GraphExcerpt) ([]Target, error) {
	kinds, ids, blockIDs, texts := mainExcerptColumns(excerpts)
	// The target's excerpt is one row-valued subquery, so a mention whose target excerpts lacks
	// (no block holds it) is still updated, with no excerpt, and leaves the drift index. Every
	// part of the statement reads the one snapshot, so prior holds each row as it was.
	moved, err := scanTargets(q.Query(ctx, `
		with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[])),
		prior as (
			select to_kind, to_id,
			       case when excerpt_version is not null then excerpt_text end as served_text,
			       case when excerpt_version is not null and excerpt_text is not null then coalesce(excerpt_block_id, '') end as served_block
			from refs
			where from_kind = 'artifact' and from_id = $1 and (excerpt_version is null or excerpt_version < $2)
		),
		written as (
			update refs r
			set excerpt_version = $2,
			    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
			where r.from_kind = 'artifact' and r.from_id = $1
			  and (r.excerpt_version is null or r.excerpt_version < $2)
			returning r.to_kind, r.to_id, r.excerpt_text as served_text,
			          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		)
		select w.to_kind, w.to_id from written w join prior p on p.to_kind = w.to_kind and p.to_id = w.to_id
		where (p.served_block, p.served_text) is distinct from (w.served_block, w.served_text)
		order by w.to_kind, w.to_id
	`, fromID, version, kinds, ids, blockIDs, texts))
	if err != nil {
		return nil, fmt.Errorf("record reference excerpts of %s: %w", fromID, err)
	}
	return moved, nil
}

// mainQueueRecordExcerpts is main's QueueRecordExcerpts: mainRecordExcerpts' update on a write
// phase's batch, every owed row and every row older than version written, whatever it holds.
func mainQueueRecordExcerpts(b *store.WriteBatch, fromID string, version int, excerpts map[Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := mainExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, `
		with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[]))
		update refs r
		set excerpt_version = $2,
		    (excerpt_block_id, excerpt_text) = (select e.block_id, e.text from e where e.kind = r.to_kind and e.id = r.to_id)
		where r.from_kind = 'artifact' and r.from_id = $1
		  and (r.excerpt_version is null or r.excerpt_version < $2)
	`, fromID, version, kinds, ids, blockIDs, texts)
}

// mainExcerptsMoved is main's ExcerptsMoved: what mainRecordExcerpts would return, worked out in
// a writer's read phase from the rows q holds and held, the targets the document cites once its
// reconciliation is written.
func mainExcerptsMoved(ctx context.Context, q Queryer, fromID string, version int, held []Target, excerpts map[Target]model.GraphExcerpt) ([]Target, error) {
	type storedExcerpt struct {
		version     *int
		block, text *string
	}
	rows, err := q.Query(ctx, `
		select to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text
		from refs
		where from_kind = 'artifact' and from_id = $1
	`, fromID)
	if err != nil {
		return nil, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
	}
	defer rows.Close()
	stored := make(map[Target]storedExcerpt)
	for rows.Next() {
		var target Target
		var row storedExcerpt
		if err := rows.Scan(&target.Kind, &target.ID, &row.version, &row.block, &row.text); err != nil {
			return nil, fmt.Errorf("scan a reference excerpt of %s: %w", fromID, err)
		}
		stored[target] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
	}
	moved := []Target{}
	seen := make(map[Target]struct{}, len(held))
	for _, target := range held {
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		row := stored[target]
		if row.version != nil && *row.version >= version {
			continue
		}
		servedBefore := row.version != nil && row.text != nil
		var blockBefore, textBefore string
		if servedBefore {
			textBefore = *row.text
			if row.block != nil {
				blockBefore = *row.block
			}
		}
		after, servedAfter := excerpts[target]
		if servedBefore != servedAfter || (servedAfter && (blockBefore != after.BlockID || textBefore != after.Text)) {
			moved = append(moved, target)
		}
	}
	slices.SortFunc(moved, func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	return moved, nil
}

// mainExcerptColumns is main's excerptColumns: excerpts as the four parallel arrays the record
// statements unnest.
func mainExcerptColumns(excerpts map[Target]model.GraphExcerpt) (kinds, ids, blockIDs, texts []string) {
	kinds = make([]string, 0, len(excerpts))
	ids = make([]string, 0, len(excerpts))
	blockIDs = make([]string, 0, len(excerpts))
	texts = make([]string, 0, len(excerpts))
	for target, excerpt := range excerpts {
		kinds = append(kinds, target.Kind)
		ids = append(ids, target.ID)
		blockIDs = append(blockIDs, excerpt.BlockID)
		texts = append(texts, excerpt.Text)
	}
	return kinds, ids, blockIDs, texts
}

// mainStoredExcerpts is main's StoredExcerpts: by citing document, the excerpt each mention of
// (toKind, toID) serves who, a mention that is owed or holds no text being absent.
func mainStoredExcerpts(ctx context.Context, q Queryer, who model.Actor, toKind, toID string) (map[string]model.GraphExcerpt, error) {
	rows, err := q.Query(ctx, `
		select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r
		join artifacts a on a.id = r.from_id::uuid
		where r.to_kind = $1 and r.to_id = $2 and r.from_kind = 'artifact'
		  and r.excerpt_text is not null and r.excerpt_version is not null
		  and `+VisibleKind("artifact", "a.ref_key", "$3")+`
		  and `+VisibleKind("block", `a.ref_key || '#' || r.excerpt_block_id`, "$3")+`
	`, toKind, toID, VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	defer rows.Close()
	excerpts := make(map[string]model.GraphExcerpt)
	for rows.Next() {
		var fromID string
		var excerpt model.GraphExcerpt
		if err := rows.Scan(&fromID, &excerpt.BlockID, &excerpt.Text); err != nil {
			return nil, fmt.Errorf("scan reference excerpt: %w", err)
		}
		excerpts[fromID] = excerpt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	return excerpts, nil
}

// mainDriftedExcerptsAtQuery is main's driftedExcerptsAtQuery: in id order and at most $1, the
// documents some of whose mentions are owed, through refs_excerpt_drift, less those waiting out a
// backoff of their latest version that is not due by $2 (the database's now() where null).
const mainDriftedExcerptsAtQuery = `
	select d.from_id,
	       (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = d.from_id::uuid),
	       exists (select 1 from reference_excerpt_backoff b where b.artifact_id = d.from_id::uuid)
	from (
		select distinct r.from_id from refs r
		where r.from_kind = 'artifact' and r.excerpt_version is null
		  and not exists (
			select 1 from reference_excerpt_backoff b
			where b.artifact_id = r.from_id::uuid and b.next_attempt_at > coalesce($2::timestamptz, now())
			  and b.version = (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = b.artifact_id)
		  )
		order by r.from_id
		limit $1
	) d
	order by d.from_id`

// mainDriftedExcerptsAt is main's DriftedExcerptsAt, which runs mainDriftedExcerptsAtQuery.
func mainDriftedExcerptsAt(ctx context.Context, q Queryer, limit int, at *time.Time) ([]ExcerptDrift, error) {
	rows, err := q.Query(ctx, mainDriftedExcerptsAtQuery, limit, at)
	if err != nil {
		return nil, fmt.Errorf("list drifted reference excerpts: %w", err)
	}
	defer rows.Close()
	drifted := []ExcerptDrift{}
	for rows.Next() {
		var document ExcerptDrift
		if err := rows.Scan(&document.FromID, &document.Version, &document.BackedOff); err != nil {
			return nil, fmt.Errorf("scan drifted reference excerpt: %w", err)
		}
		drifted = append(drifted, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list drifted reference excerpts: %w", err)
	}
	return drifted, nil
}

// mainClearExcerpts is main's ClearExcerpts: on a write phase's batch, every mention of fromID set
// owed, those owed already among them, its payload kept.
func mainClearExcerpts(b *store.WriteBatch, fromID string) {
	b.Queue("mark the reference excerpts of "+fromID+" owed", `
		update refs set excerpt_version = null where from_kind = 'artifact' and from_id = $1
	`, fromID)
}

// mainMarkStaleExcerpts is main's MarkStaleExcerpts: every artifact mention whose excerpt is older
// than its document's latest version set owed, in one statement over every mention holding one,
// and how many it set.
func mainMarkStaleExcerpts(ctx context.Context, q Execer) (int64, error) {
	tag, err := q.Exec(ctx, `
		update refs r set excerpt_version = null
		where r.from_kind = 'artifact' and r.excerpt_version is not null
		  and r.excerpt_version < (
		    select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = r.from_id::uuid
		  )
	`)
	if err != nil {
		return 0, fmt.Errorf("mark stale reference excerpts: %w", err)
	}
	return tag.RowsAffected(), nil
}
