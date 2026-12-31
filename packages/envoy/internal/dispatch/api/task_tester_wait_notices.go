package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

// TesterWaitNoticeAfter is how long after its receipt a tester report may wait for its decision
// before Dispatch tells the issue's architect what is missing.
const TesterWaitNoticeAfter = 10 * time.Minute

// TesterWaitNoticeInterval is the time between two passes of RunTesterWaitNotices.
const TesterWaitNoticeInterval = time.Minute

const testerWaitNoticePassTimeout = time.Minute

// testerWaitNoticeKeyPrefix begins the dedupe id of a report's notice, which is also the record
// that the notice was sent.
const testerWaitNoticeKeyPrefix = "task-tester-wait:"

// testerWaitsOwed holds the reports owed a notice at the cutoff $1: a stored waiting decision of
// the attempt that its open slot holds, from the attempt's latest launch, not retired, received
// (its acceptance event) at or before the cutoff, and no notice under its key yet. A
// reviewer's report also waits for checks; the role test here keeps a pass from locking its issue
// each minute, and noticeTesterWaitsOf applies the whole rule (PlanTask.Testing).
const testerWaitsOwed = `
	from workflow_run_reports r
	join workflow_task_slots s on s.issue_key = r.issue_key and s.attempt = r.run_id
	join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
	join workflow_run_launches l on l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch
	where r.task_decision = 'waiting' and r.state in ('accepted', 'applied')
		and s.closed_at is null and not s.cancelled
		and (a.task->>'role' = 'tester' or a.task->>'type' = 'testing')
		and not l.retired
		and not exists (
			select 1 from workflow_run_launches n
			where n.issue_key = r.issue_key and n.run_id = r.run_id and n.launch > r.launch)
		and exists (
			select 1 from events e
			where e.issue_key = r.issue_key and e.type = '` + report.Event + `'
				and e.payload->>'receipt' = r.id::text and e.created_at <= $1)
		and not exists (
			select 1 from delivery_intents i where i.dedupe_id = '` + testerWaitNoticeKeyPrefix + `' || r.id::text)`

var testerWaitsOwedIssues = `select array(select distinct r.issue_key ` + testerWaitsOwed + ` order by 1)`

var testerWaitsOwedOf = `select coalesce(array_agg(r.id::text order by r.seq), '{}') ` + testerWaitsOwed + ` and r.issue_key = $2`

// RunTesterWaitNotices runs a pass of noticeTesterWaits every interval until ctx ends. It takes no
// lease: a pass writes each issue's notices under the issue's owner lock, after it reads there
// which notices are still owed, so the passes of two processes, a pass after a restart and a pass
// tried again send each notice once.
func RunTesterWaitNotices(ctx context.Context, deps core.Deps, interval time.Duration) {
	interval = cmp.Or(interval, TesterWaitNoticeInterval)
	s := &server{Server: &core.Server{Deps: deps}}
	for ctx.Err() == nil {
		passCtx, cancel := s.Clock().WithTimeout(ctx, testerWaitNoticePassTimeout)
		sent, err := s.noticeTesterWaits(passCtx, s.Clock().Now())
		cancel()
		if err != nil && ctx.Err() == nil {
			s.Log().Error("dispatch: tell architects of tester reports that still wait for a decision", "sent", sent, "error", docs.LoggedFault(err))
		} else if sent > 0 {
			s.Log().Info("dispatch: told architects of tester reports that still wait for a decision", "sent", sent)
		}
		if s.Clock().Sleep(ctx, duty.Jittered(interval)) != nil {
			return
		}
	}
}

// noticeTesterWaits tells each issue's current architect once about each tester report of a
// current launch that still waits for a decision TesterWaitNoticeAfter after its receipt, at now.
// The notice names the checks the decision waits for and decides nothing: the task stays in
// testing until the check states settle the report.
func (s *server) noticeTesterWaits(ctx context.Context, now time.Time) (int, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return 0, errors.New("tell architects of waiting tester reports: database unavailable")
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	cutoff := now.Add(-TesterWaitNoticeAfter)
	var issues []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, testerWaitsOwedIssues, cutoff).Scan(&issues); err != nil {
		return 0, fmt.Errorf("list the issues whose tester reports are owed a wait notice: %w", err)
	}
	sent := 0
	var failures []error
	for _, issue := range issues {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		told, err := s.noticeTesterWaitsOf(ctx, issue, cutoff)
		sent += told
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", issue, err))
		}
	}
	return sent, errors.Join(failures...)
}

func (s *server) noticeTesterWaitsOf(ctx context.Context, issue string, cutoff time.Time) (int, error) {
	var receipts []string
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		receipts = nil
		if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue), testerWaitsOwedOf, []any{cutoff, issue}, &receipts); err != nil {
			return fmt.Errorf("read the tester reports owed a wait notice: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if len(receipts) == 0 {
		return 0, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return 0, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return 0, err
	}
	var notices []taskNoticeMessage
	for index := range workflow.Attempts {
		a := &workflow.Attempts[index]
		latest := a.LatestLaunch()
		if a.Report == nil || !slices.Contains(receipts, a.Report.ID) || !workflowstore.PlanTask(a.Definition).Testing() ||
			latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch {
			continue
		}
		notices = append(notices, taskNoticeMessage{
			session: architect, body: testerWaitNoticeBody(workflow, a, latest.Placement),
			dedupeID: testerWaitNoticeKeyPrefix + a.Report.ID,
		})
	}
	events, err := appendTaskNotices(ctx, tx, s.Deps.Events, issue, notices)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	s.Publish(ctx, events...)
	return len(notices), nil
}

func testerWaitNoticeBody(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement) string {
	head, undecided, known := workflow.TestingUndecided(a, placement, a.Report.Commit)
	var missing string
	switch {
	case head == "":
		missing = "the report and its launch name no tested revision"
	case !known:
		missing = fmt.Sprintf("no current check set at revision `%s` names the applicable checks yet", head)
	case len(undecided) == 0:
		missing = fmt.Sprintf("each applicable check at revision `%s` has a decisive state, and Dispatch has not yet settled the report against them", head)
	default:
		missing = fmt.Sprintf("the applicable checks at revision `%s` with no decisive state are `%s`", head, strings.Join(undecided, "`, `"))
	}
	return fmt.Sprintf("Tester report `%s` for task `%s` (attempt `%s`) still has no decision ten minutes after Dispatch received it: %s. "+
		"The task stays in testing until the checks give a decision.", a.Report.ID, a.Task, a.ID, missing)
}
