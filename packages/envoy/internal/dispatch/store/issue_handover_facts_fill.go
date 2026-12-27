package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// IssueHandoverFactsFillBatch is how many issues one batch of the handover facts fill locks and
// fills.
const IssueHandoverFactsFillBatch = 500

const issueHandoverFactsFillRetry = 10 * time.Millisecond

// lockIssueHandoverFactsFillBatch locks the next batch of issues after the cursor, in key order,
// as a write of each takes it (FOR NO KEY UPDATE, the lock events/broker.go's lockEventOwner and
// the append's own update of last_seq take). It waits for each write already holding one, so the
// statement after it, under a new snapshot, reads every event committed on these issues, and no
// event is appended on them until the batch commits.
const lockIssueHandoverFactsFillBatch = `
	select key from issues
	 where $1::text is null or key > $1
	 order by key
	 limit $2
	   for no key update`

// fillIssueHandoverFactsBatch fills the facts of the locked issues from their issue.created,
// issue.updated and issue.closed events, the events whose payload holds the issue as a write left
// it, the rule 20261227215723_issues_handover_facts's trigger keeps for later events.
//
// A fact is filled only where the history is whole: the issue's first such event is its
// issue.created at seq 1, every such event's payload holds a readable status (for status_seq) or
// labels (for the label facts), and the newest one agrees with the row, the status as the row
// holds it, the legion label on the row or off it. Any other history leaves the fact null,
// unknown, which no reader takes for a person. status_seq is the newest event whose status
// differs from the event before it, or the issue.created; legion_label_seq the newest event whose
// labels carry legion where the event before it carried none, or the issue.created carrying it;
// legion_label_by that event's actor kind.
//
// A fact the trigger already wrote, after the migration and before this batch, is never replaced:
// status_seq where it is set, and the label pair where either half is set.
const fillIssueHandoverFactsBatch = `
	with states as (
		select e.issue_key, e.seq, e.type, e.actor ->> 'kind' as kind, e.payload ->> 'status' as status,
		       coalesce(jsonb_typeof(e.payload -> 'status') = 'string', false) as status_readable,
		       coalesce(jsonb_typeof(e.payload -> 'labels') in ('array', 'null'), false) as labels_readable,
		       issue_payload_carries_legion(e.payload -> 'labels') as carries
		  from events e
		 where e.issue_key = any($1::text[])
		   and e.type in ('issue.created', 'issue.updated', 'issue.closed')
	), ordered as (
		select s.*,
		       row_number() over w as n,
		       lag(s.status) over w as previous_status,
		       lag(s.carries) over w as previous_carries
		  from states s
		window w as (partition by s.issue_key order by s.seq)
	), history as (
		select o.issue_key,
		       bool_or(o.n = 1 and o.type = 'issue.created' and o.seq = 1) as from_creation,
		       bool_and(o.status_readable) as status_readable,
		       bool_and(o.labels_readable) as labels_readable,
		       max(o.seq) filter (where o.n = 1 or o.status is distinct from o.previous_status) as status_seq,
		       max(o.seq) filter (where o.carries and (o.n = 1 or not o.previous_carries)) as label_seq,
		       (array_agg(o.kind order by o.seq desc) filter (where o.carries and (o.n = 1 or not o.previous_carries)))[1] as label_by,
		       (array_agg(o.status order by o.seq desc))[1] as newest_status,
		       (array_agg(o.carries order by o.seq desc))[1] as newest_carries
		  from ordered o
		 group by o.issue_key
	), facts as (
		select i.key,
		       case when h.from_creation and h.status_readable and h.newest_status = i.status then h.status_seq end as status_seq,
		       h.from_creation and h.labels_readable and h.newest_carries
		         and exists (select from unnest(i.labels) as label where lower(label collate "C") = 'legion') as label_whole,
		       h.label_seq, h.label_by
		  from issues i
		  join history h on h.issue_key = i.key
	), filled as (
		update issues i
		   set status_seq = coalesce(i.status_seq, f.status_seq),
		       legion_label_seq = case when i.legion_label_seq is null and i.legion_label_by is null and f.label_whole
		                               then f.label_seq else i.legion_label_seq end,
		       legion_label_by = case when i.legion_label_seq is null and i.legion_label_by is null and f.label_whole
		                              then f.label_by else i.legion_label_by end
		  from facts f
		 where i.key = f.key
		   and ((i.status_seq is null and f.status_seq is not null)
		        or (i.legion_label_seq is null and i.legion_label_by is null and f.label_whole and f.label_seq is not null))
		returning 1
	)
	select count(*) from filled`

// FillIssueHandoverFacts fills status_seq, legion_label_seq and legion_label_by on the issues
// stored before 20261227215723_issues_handover_facts, in committed batches of locked issues that a
// later run resumes from the cursor in issue_handover_facts_fill, and deletes that row once every
// issue is filled. It returns the number of issues it wrote. A database that owes no fill (no row)
// returns at once.
func (s *Store) FillIssueHandoverFacts(ctx context.Context) (int64, error) {
	var owed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from issue_handover_facts_fill)`).Scan(&owed); err != nil {
		return 0, fmt.Errorf("read whether the issue handover facts fill is owed: %w", err)
	}
	if !owed {
		return 0, nil
	}
	batchSize := s.IssueHandoverFactsFillRows
	if batchSize <= 0 {
		batchSize = IssueHandoverFactsFillBatch
	}
	started := time.Now()
	var written, batches int64
	for {
		rows, finished, err := s.fillIssueHandoverFactsBatchRetried(ctx, batchSize)
		if err != nil {
			return written, err
		}
		written += rows
		if finished {
			slog.Info("dispatch: issue handover facts fill finished", "issues", written, "batches", batches, "duration", time.Since(started))
			return written, nil
		}
		batches++
	}
}

func (s *Store) fillIssueHandoverFactsBatchRetried(ctx context.Context, batchSize int) (int64, bool, error) {
	for {
		rows, finished, err := s.fillIssueHandoverFactsBatch(ctx, batchSize)
		state := ReadSQLState(err)
		if err == nil || !(state.Is(pgerrcode.DeadlockDetected) || state.Is(pgerrcode.LockNotAvailable)) {
			return rows, finished, err
		}
		slog.Info("dispatch: the issue handover facts fill tries its batch again after a lock conflict", "error", err)
		if err := s.clk().Sleep(ctx, issueHandoverFactsFillRetry); err != nil {
			return 0, false, err
		}
	}
}

func (s *Store) fillIssueHandoverFactsBatch(ctx context.Context, batchSize int) (int64, bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin an issue handover facts fill batch: %w", err)
	}
	defer tx.Rollback(ctx)

	var cursor *string
	if err := tx.QueryRow(ctx, `select issue_key from issue_handover_facts_fill for update`).Scan(&cursor); errors.Is(err, pgx.ErrNoRows) {
		return 0, true, nil
	} else if err != nil {
		return 0, false, fmt.Errorf("read the issue handover facts fill's cursor: %w", err)
	}
	rows, err := tx.Query(ctx, lockIssueHandoverFactsFillBatch, cursor, batchSize)
	if err != nil {
		return 0, false, fmt.Errorf("lock a batch of issues for the handover facts fill: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("lock a batch of issues for the handover facts fill: %w", err)
	}
	if len(keys) == 0 {
		if _, err := tx.Exec(ctx, `delete from issue_handover_facts_fill`); err != nil {
			return 0, false, fmt.Errorf("finish the issue handover facts fill: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return 0, false, fmt.Errorf("commit the end of the issue handover facts fill: %w", err)
		}
		return 0, true, nil
	}
	var written int64
	if err := tx.QueryRow(ctx, fillIssueHandoverFactsBatch, keys).Scan(&written); err != nil {
		return 0, false, fmt.Errorf("fill the handover facts of %d issues from %s: %w", len(keys), keys[0], err)
	}
	if _, err := tx.Exec(ctx, `update issue_handover_facts_fill set issue_key = $1`, keys[len(keys)-1]); err != nil {
		return 0, false, fmt.Errorf("move the issue handover facts fill's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit an issue handover facts fill batch: %w", err)
	}
	return written, false, nil
}
