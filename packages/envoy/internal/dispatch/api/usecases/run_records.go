package usecases

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

// RunRecordsLease is the lease of the boot repair that runs SendRunRecords.
const RunRecordsLease = "run-records"

var issuesOwingRunRecords = `
	select a.issue_key
	from workflow_task_attempts a
	join issues i on i.key = a.issue_key
	cross join lateral (select ` + legionkit.NewestRunRecord("a.id::text") + ` as payload) newest
	where ` + workflowstore.AttemptStarted("a.issue_key", "a.id") + `
	  and (newest.payload is null or i.closed_at is null or newest.payload ->> 'ended_at' is null)
	group by a.issue_key
	order by bool_or(newest.payload is null) desc, a.issue_key`

const runRecordPause = 100 * time.Millisecond

// SendRunRecords appends the step.recorded that runs of tasks still lack, one issue at a time. After each
// issue it waits 100 ms for each event that it sent, so the readers of the events get at most the runs of one
// issue at once. An error means that some are left. A later call goes on with those.
func SendRunRecords(ctx context.Context, deps core.Deps) error {
	s := &Server{Server: &core.Server{Deps: deps}}
	defer s.Detached.Close()
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	ctx = store.WithBackgroundPass(poolguard.WithTransactionTracking(ctx))
	rows, err := pool.Query(ctx, issuesOwingRunRecords)
	if err != nil {
		return fmt.Errorf("list the issues whose runs lack a record: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the issues whose runs lack a record: %w", err)
	}
	sent, done := 0, 0
	var failures []error
	for _, issue := range issues {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		records, err := s.sendRunRecordsOf(ctx, issue)
		if err != nil {
			s.Log().Error("dispatch: send the records of the runs of an issue", "issue", issue, "error", docs.LoggedError(err))
			failures = append(failures, fmt.Errorf("%s: %w", issue, err))
			continue
		}
		sent, done = sent+len(records), done+1
		_ = s.Clock().Sleep(ctx, time.Duration(len(records))*runRecordPause)
	}
	s.Log().Info("dispatch: sent the records that runs of tasks lacked", "records", sent, "issues", done, "left", len(issues)-done)
	return errors.Join(failures...)
}

func (s *Server) sendRunRecordsOf(ctx context.Context, issue string) ([]model.Event, error) {
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	records, err := legionkit.AppendRunRecords(ctx, tx, s.Deps.Events, issue, legionkit.LaunchExecutionActor)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.Publish(ctx, records...)
	return records, nil
}
