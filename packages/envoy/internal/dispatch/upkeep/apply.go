package upkeep

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// issueApplied is a batch's application of its issues: the marks it applied, its queue writes'
// outcomes, its issue_text marks, and of those the ones a later mark of the same issue followed,
// with the markdown bytes read for them.
type issueApplied struct {
	ids                        []int64
	queued, satisfied, repairs int
	textMarks, superseded      int
	supersededBytes            int64
}

// applyIssues runs with the issues' owners and slots already locked. The first read
// happened before those locks; a fresh read includes every mark of the issues that
// committed before we took their slots, and later writers wait until this batch commits.
// One set of statements reads every issue, and one round trip sends every issue's queue
// writes, in key order and each issue's in the order PlanIssueQueue gives them.
func (r *runner) applyIssues(ctx context.Context, tx pgx.Tx, keys []string) (issueApplied, error) {
	var applied issueApplied
	states, err := ReadIssueTextStates(ctx, tx, keys, IssueTextReadOptions{
		Texts: true, Lock: true, includeItemMarks: true, afterMarks: r.afterIssueMarks,
	})
	if err != nil {
		return applied, fmt.Errorf("read the search upkeep issues: %w", err)
	}
	writes := &pgx.Batch{}
	var writers []string // the issue key of each queue write, in batch order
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
		for _, action := range actions {
			writers = append(writers, key)
			if action.Outcome == "clear" {
				writes.Queue(clearIssueQueue, key)
				continue
			}
			var body string
			var xid pgtype.Uint64
			var writtenAt *time.Time
			if action.Mark == nil {
				body = *state.CurrentText
				applied.repairs++
			} else {
				body, xid, writtenAt = *action.Mark.Text, action.Mark.XID, &action.Mark.WrittenAt
				if action.Satisfied {
					applied.satisfied++
				} else {
					applied.queued++
				}
			}
			writes.Queue(enqueueIssue, key, body, *action.Hash, writtenAt, xid, action.Outcome, action.Satisfied)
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

// enqueueIssue's queue transition and its witness commit together. The two modifying
// CTEs are mutually exclusive: a text already held by the vector needs no queue row.
const enqueueIssue = `with removed as (
	delete from embedding_queue where kind = 'issue' and id = $1 and $7
), queued as (
	insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, pending_since)
	select 'issue', $1, $2, $3, embeddings_owner_project_key('issue', $1), coalesce($4, now()) where not $7
	on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot,
	  content_hash = excluded.content_hash, project_key = excluded.project_key, pending_since = excluded.pending_since,
	  covers = null, attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(), dead = false, dead_model = null
)
insert into search_upkeep_enqueues (write_xid, written_at, kind, id, content_hash, outcome)
values ($5, coalesce($4, now()), 'issue', $1, $3, $6)`

const clearIssueQueue = `delete from embedding_queue where kind = 'issue' and id = $1`

// SaveIssueClasses removes missing issue rows and saves changed classes from the
// previous and current CTEs, in issue key order.
const SaveIssueClasses = `removed as (
	delete from search_upkeep_issues s using previous p where s.key = p.key
	and not exists (select from current c where c.key = p.key)
), saved as (
	insert into search_upkeep_issues as s (key, has_text, matched, model, dead, waited_since)
	select key, has_text, matched, model, dead, waited_since from current order by key
	on conflict (key) do update set has_text = excluded.has_text, matched = excluded.matched,
	  model = excluded.model, dead = excluded.dead, waited_since = excluded.waited_since
	where (s.has_text, s.matched, s.model, s.dead, s.waited_since) is distinct from
	  (excluded.has_text, excluded.matched, excluded.model, excluded.dead, excluded.waited_since)
)`

func applyIssueClasses(ctx context.Context, tx pgx.Tx, keys []string, deltas map[class]int64) error {
	rows, err := tx.Query(ctx, `with previous as materialized (
		select key, has_text, matched, model, dead from search_upkeep_issues
		where key = any($1) order by key for update
	), current as materialized (
		select * from search_upkeep_issue_classes($1)
	), `+SaveIssueClasses+`
	select model, matched, dead, sum(items)::bigint from (
		select model, matched, dead, -1 as items from previous where has_text
		union all select model, matched, dead, 1 from current where has_text
	) changes group by model, matched, dead having sum(items) <> 0`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		c := class{kind: "issue"}
		var n int64
		if err := rows.Scan(&c.model, &c.matched, &c.dead, &n); err != nil {
			return fmt.Errorf("read the issue class changes: %w", err)
		}
		deltas[c] += n
	}
	return rows.Err()
}
