package upkeep

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type issueApplied struct {
	ids                        []int64
	queued, satisfied, repairs int
	textMarks, superseded      int
	supersededBytes            int64
}

func (r *runner) applyIssues(ctx context.Context, tx pgx.Tx, keys []string) (issueApplied, error) {
	var applied issueApplied
	states, err := ReadIssueTextStates(ctx, tx, keys, IssueTextReadOptions{
		Lock: true, includeItemMarks: true, hooks: r.runnerHooks,
	})
	if err != nil {
		return applied, fmt.Errorf("read the search upkeep issues: %w", err)
	}
	writes := &pgx.Batch{}
	var writers []string
	notify := false
	for _, key := range keys {
		state := states[key]
		applied.ids = append(applied.ids, state.markIDs...)
		applied.textMarks += len(state.Marks)
		if n := len(state.Marks); n > 1 {
			applied.superseded += n - 1
			for _, mark := range state.Marks[:n-1] {
				applied.supersededBytes += mark.MarkdownBytes
			}
		}
		actions, _ := PlanIssueQueue(state.Start, state.Marks, state.CurrentHash)
		for i, action := range actions {
			writers = append(writers, key)
			if action.Outcome == "clear" {
				writes.Queue(clearIssueQueue, key)
				continue
			}
			var markID *int64
			var xid pgtype.Uint64
			var writtenAt *time.Time
			if action.Mark == nil {
				applied.repairs++
			} else {
				markID, xid, writtenAt = &action.Mark.ID, action.Mark.XID, &action.Mark.WrittenAt
				if action.Satisfied {
					applied.satisfied++
				} else {
					applied.queued++
				}
			}
			restore := action.Satisfied && i == len(actions)-1 && state.CurrentHash != nil && *action.Hash == *state.CurrentHash
			writes.Queue(enqueueIssue, key, markID, *action.Hash, writtenAt, xid, action.Outcome, action.Satisfied, restore)
			notify = notify || !action.Satisfied
		}
	}
	if writes.Len() == 0 {
		return applied, nil
	}
	if notify {
		writes.Queue(`select pg_notify('dispatch_embeddings', '')`)
	}
	results := tx.SendBatch(ctx, writes)
	for _, key := range writers {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return applied, fmt.Errorf("apply search upkeep for %s: %w", key, err)
		}
	}
	return applied, results.Close()
}

var enqueueIssue = `with body as materialized (
	select issue_embedding_text((select i.title from issues i where i.key = $1), case when t.mark_id is not null then t.markdown else ` + versions.TextOf("v") + ` end) as text
	from search_upkeep_marks m
	left join search_upkeep_mark_texts t on t.mark_id = m.id
	left join artifact_versions v on v.id = m.version_id
	where m.id = $2::bigint
	union all
	select issue_embedding_text(i.title, issue_embedding_spec(i.key)) from issues i where i.key = $1 and $2::bigint is null
), removed as (
	delete from embedding_queue where kind = 'issue' and id = $1 and $7
), restored as (
	update embeddings set text_snapshot = body.text, content_hash = $3, covers = null,
	  project_key = embeddings_owner_project_key('issue', $1), pending_since = coalesce($4, now())
	from body where kind = 'issue' and id = $1 and $8
	  and (text_snapshot, content_hash, covers) is distinct from (body.text, $3::text, null::text[])
), queued as (
	insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, pending_since)
	select 'issue', $1, body.text, $3, embeddings_owner_project_key('issue', $1), coalesce($4, now()) from body where not $7
	on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot,
	  content_hash = excluded.content_hash, project_key = excluded.project_key, pending_since = excluded.pending_since,
	  covers = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(), dead = false, dead_model = null
)
insert into search_upkeep_enqueues (write_xid, written_at, kind, id, content_hash, outcome)
values ($5, coalesce($4, now()), 'issue', $1, $3, $6)`

const clearIssueQueue = `delete from embedding_queue where kind = 'issue' and id = $1`

func applyIssueClasses(ctx context.Context, tx pgx.Tx, keys []string, deltas map[Class]int64) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `with previous as materialized (
		select key, has_text, matched, model, dead from search_upkeep_issues
		where key = any($1) order by key for update
	), current as materialized (
		select * from search_upkeep_issue_classes($1)
	), removed as (
		delete from search_upkeep_issues s using previous p where s.key = p.key
		and not exists (select from current c where c.key = p.key)
	), saved as (
		insert into search_upkeep_issues as s (key, has_text, matched, model, dead, waited_since)
		select key, has_text, matched, model, dead, waited_since from current order by key
		on conflict (key) do update set has_text = excluded.has_text, matched = excluded.matched,
		  model = excluded.model, dead = excluded.dead, waited_since = excluded.waited_since
		where (s.has_text, s.matched, s.model, s.dead, s.waited_since) is distinct from
		  (excluded.has_text, excluded.matched, excluded.model, excluded.dead, excluded.waited_since)
	)
	select model, matched, dead, sum(items)::bigint from (
		select model, matched, dead, -1 as items from previous where has_text
		union all select model, matched, dead, 1 from current where has_text
	) changes group by model, matched, dead having sum(items) <> 0`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		c := Class{Kind: "issue"}
		var n int64
		if err := rows.Scan(&c.Model, &c.Matched, &c.Dead, &n); err != nil {
			return fmt.Errorf("read the issue class changes: %w", err)
		}
		deltas[c] += n
	}
	return rows.Err()
}

const unmarkedIssues = `select key from unnest($1::text[]) k(key) where not exists (
	select from search_upkeep_marks where source = any($2::text[])
	and source in ('issue_text', 'issue_item') and search_upkeep_marks.key = k.key
)`

func RepairIssueClasses(ctx context.Context, tx pgx.Tx, keys []string) error {
	rows, err := tx.Query(ctx, unmarkedIssues, keys, OwnSources)
	if err != nil {
		return err
	}
	unmarked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	deltas := make(map[Class]int64)
	if err := applyIssueClasses(ctx, tx, unmarked, deltas); err != nil {
		return err
	}
	return AddCounts(ctx, tx, deltas)
}
