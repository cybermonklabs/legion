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

const IssueSessionsFillBatch = 5000

const (
	issueSessionsFillLockRetry       = 10 * time.Millisecond
	issueSessionsFillWaitLogInterval = time.Second
	issueSessionsFillWaitLogLine     = "dispatch: the issue_sessions fill waits for the table lock"
)

const fillIssueSessionsCursorQuery = `select issue_key, seq from issue_sessions_fill`

const fillIssueSessionsFirstWindow = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where issue_key is not null
		 order by issue_key, seq
		 limit $1
	), `

const fillIssueSessionsNextWindow = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where (issue_key, seq) > ($1, $2)
		 order by issue_key, seq
		 limit $3
	), `

const fillIssueSessionsFirstBatchQuery = fillIssueSessionsFirstWindow + fillIssueSessionsBatchTail
const fillIssueSessionsNextBatchQuery = fillIssueSessionsNextWindow + fillIssueSessionsBatchTail

const fillIssueSessionsPairs = `pairs as (
		select issue_key, actor->>'id' as session_id, min(created_at) as first_at
		  from batch
		 where actor->>'kind' = 'session' and actor->>'id' is not null
		 group by issue_key, actor->>'id'
	), last_row as (
		select issue_key, seq
		  from batch
		 order by issue_key desc, seq desc
		 limit 1
	)`

const fillIssueSessionsOwnersTail = fillIssueSessionsPairs + `
	select array(select distinct issue_key from pairs),
	       (select issue_key from last_row),
	       (select seq from last_row)`

const fillIssueSessionsFirstOwners = `select * from (` + fillIssueSessionsFirstWindow + fillIssueSessionsOwnersTail + `) owner_batch`
const fillIssueSessionsNextOwners = `select * from (` + fillIssueSessionsNextWindow + fillIssueSessionsOwnersTail + `) owner_batch`

const fillIssueSessionsBatchTail = fillIssueSessionsPairs + `, parents as materialized (
		select issue.key
		  from public.issues issue
		 where issue.key in (select issue_key from pairs)
		 order by issue.key
	), filled as (
		insert into issue_sessions (issue_key, session_id, first_at)
		select pairs.issue_key, pairs.session_id, pairs.first_at
		  from pairs join parents on parents.key = pairs.issue_key
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < issue_sessions.first_at
		returning 1
	)
	select (select count(*) from filled),
	       (select issue_key from last_row),
	       (select seq from last_row)
`

func (s *Store) FillIssueSessions(ctx context.Context) (int64, error) {
	var owed bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from issue_sessions_fill)`).Scan(&owed); err != nil {
		return 0, fmt.Errorf("read whether the issue_sessions fill is owed: %w", err)
	}
	if !owed {
		return 0, nil
	}
	batchSize := s.IssueSessionsFillRows
	if batchSize <= 0 {
		batchSize = IssueSessionsFillBatch
	}
	started := time.Now()
	var written, batches int64
	for {
		batchStart := time.Now()
		rows, finished, retries, err := s.fillIssueSessionsBatch(ctx, batchSize)
		if err != nil {
			return written, err
		}
		written += rows
		if finished {
			if batches > 0 {
				slog.Info("dispatch: issue_sessions fill finished",
					"rows", written, "batches", batches, "retries", retries, "duration", time.Since(started))
			}
			return written, nil
		}
		batches++
		slog.Info("dispatch: issue_sessions fill committed a batch",
			"rows", rows, "written", written, "batches", batches, "retries", retries, "duration", time.Since(batchStart))
	}
}

func (s *Store) fillIssueSessionsBatch(ctx context.Context, batchSize int) (int64, bool, int, error) {
	var retries int
	var lastWaitLog time.Time
	for {
		rows, finished, locked, err := s.tryFillIssueSessionsBatch(ctx, batchSize)
		if err != nil {
			return 0, false, retries, err
		}
		if locked {
			return rows, finished, retries, nil
		}
		retries++
		now := time.Now()
		if retries == 1 || now.Sub(lastWaitLog) >= issueSessionsFillWaitLogInterval {
			lastWaitLog = now
			slog.Info(issueSessionsFillWaitLogLine, "retries", retries)
		}
		if err := s.clk().Sleep(ctx, issueSessionsFillLockRetry); err != nil {
			return 0, false, retries, err
		}
	}
}

func (s *Store) tryFillIssueSessionsBatch(ctx context.Context, batchSize int) (rows int64, finished, locked bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, false, fmt.Errorf("begin an issue_sessions fill batch: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `lock table events in access share mode nowait`); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return 0, false, false, nil
		}
		return 0, false, false, fmt.Errorf("lock events for an issue_sessions fill batch: %w", err)
	}
	if _, err := tx.Exec(ctx, `lock table issue_sessions in exclusive mode nowait`); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return 0, false, false, nil
		}
		return 0, false, false, fmt.Errorf("lock issue_sessions for a fill batch: %w", err)
	}

	var cursorIssueKey *string
	var cursorSeq *int32
	if err := tx.QueryRow(ctx, fillIssueSessionsCursorQuery).Scan(&cursorIssueKey, &cursorSeq); errors.Is(err, pgx.ErrNoRows) {
		return 0, true, true, nil
	} else if err != nil {
		return 0, false, true, fmt.Errorf("read the issue_sessions fill's progress: %w", err)
	}

	var ownersQuery, fillQuery string
	var args []any
	switch {
	case cursorIssueKey == nil && cursorSeq == nil:
		ownersQuery, fillQuery, args = fillIssueSessionsFirstOwners, fillIssueSessionsFirstBatchQuery, []any{batchSize}
	case cursorIssueKey != nil && cursorSeq != nil:
		ownersQuery, fillQuery, args = fillIssueSessionsNextOwners, fillIssueSessionsNextBatchQuery, []any{*cursorIssueKey, *cursorSeq, batchSize}
	default:
		return 0, false, true, fmt.Errorf("corrupt issue_sessions_fill cursor: issue_key nil=%t, seq nil=%t", cursorIssueKey == nil, cursorSeq == nil)
	}
	var issueKeys []string
	var nextIssue *string
	var nextSeq *int32
	if err := tx.QueryRow(ctx, ownersQuery, args...).Scan(&issueKeys, &nextIssue, &nextSeq); err != nil {
		return 0, false, true, fmt.Errorf("read the owners of an issue_sessions fill batch: %w", err)
	}
	// A progress-row holder must not keep a route waiting for an owner's lock.
	if nextIssue == nil {
		if _, err := tx.Exec(ctx, `delete from issue_sessions_fill`); err != nil {
			return 0, false, true, fmt.Errorf("finish the issue_sessions fill: %w", err)
		}
	} else if _, err := tx.Exec(ctx, `update issue_sessions_fill set issue_key = $1, seq = $2`, *nextIssue, *nextSeq); err != nil {
		return 0, false, true, fmt.Errorf("move the issue_sessions fill's cursor: %w", err)
	}
	owners := make([]Owner, len(issueKeys))
	for index, key := range issueKeys {
		owners[index] = IssueOwner(key)
	}
	held, err := TryLockOwners(ctx, tx, owners...)
	if err != nil {
		return 0, false, true, fmt.Errorf("try the owners of an issue_sessions fill batch: %w", err)
	}
	if len(held) != len(owners) {
		return 0, false, false, nil
	}
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return 0, false, true, fmt.Errorf("bound an issue_sessions fill batch's wait for a parent: %w", err)
	}
	var written int64
	var lastIssueKey *string
	var lastSeq *int32
	if err := tx.QueryRow(ctx, fillQuery, args...).Scan(&written, &lastIssueKey, &lastSeq); err != nil {
		if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return 0, false, false, nil
		}
		return 0, false, true, fmt.Errorf("fill a batch of issue_sessions: %w", err)
	}
	// Non-session events can shift a LIMIT without waiting for the pair table.
	if (nextIssue == nil) != (lastIssueKey == nil) || (nextIssue != nil && (*nextIssue != *lastIssueKey || *nextSeq != *lastSeq)) {
		return 0, false, false, nil
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, false, true, fmt.Errorf("commit an issue_sessions fill batch: %w", err)
	}
	return written, lastIssueKey == nil, true, nil
}
