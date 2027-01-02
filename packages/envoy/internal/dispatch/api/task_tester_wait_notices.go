package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

// testerWaitNoticeAfter is how long after its receipt a tester report may wait for its decision
// before Dispatch tells the issue's architect what is missing.
const testerWaitNoticeAfter = 10 * time.Minute

const (
	testerWaitNoticeInterval    = time.Minute
	testerWaitNoticePassTimeout = time.Minute
	// testerWaitNoticeIssueBound is how long one issue's part of a pass waits for its turn at the
	// issue's owner lock, so an issue whose lock another writer holds delays the others by no more.
	// Its notices are written under the pass's own deadline, so a slow write is no reason to wait
	// for the lock again.
	testerWaitNoticeIssueBound = 5 * time.Second
)

// testerWaitNoticeKeyPrefix begins the dedupe id of a report's notice, which is also the record
// that the notice was sent.
const testerWaitNoticeKeyPrefix = "task-tester-wait:"

// testerWaitsOwed holds the reports owed a notice at the cutoff $1: a stored waiting decision
// received at or before the cutoff, of the attempt that its open slot holds on an open issue, not
// fenced by a fold, from the attempt's latest launch, not retired, and no notice under its key
// yet. A reviewer's report also waits for checks, and an issue can lack a proven architect: the
// role and architect tests here keep a pass from locking such an issue each minute, and
// noticeTesterWaitsOf applies the whole rules (PlanTask.Testing, core.CurrentTaskArchitect).
const testerWaitsOwed = `
	from workflow_run_reports r
	join issues i on i.key = r.issue_key
	join workflow_task_slots s on s.issue_key = r.issue_key and s.attempt = r.run_id
	join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
	join workflow_run_launches l on l.issue_key = r.issue_key and l.run_id = r.run_id and l.launch = r.launch
	where r.task_decision = 'waiting' and r.state in ('accepted', 'applied') and r.received_at <= $1
		and i.closed_at is null
		and s.closed_at is null and not s.cancelled
		and a.task->'revoked_by_fold' is distinct from 'true'::jsonb
		and (a.task->>'role' = 'tester' or a.task->>'type' = 'testing')
		and not l.retired
		and not exists (
			select 1 from workflow_run_launches n
			where n.issue_key = r.issue_key and n.run_id = r.run_id and n.launch > r.launch)
		and exists (
			select 1 from issue_role_session_holders h
			where h.issue_key = r.issue_key and h.role = 'architect' and h.daemon_proven)
		and not exists (
			select 1 from delivery_intents d where d.dedupe_id = '` + testerWaitNoticeKeyPrefix + `' || r.id::text)`

var testerWaitsOwedIssues = `select array(select distinct r.issue_key ` + testerWaitsOwed + `)`

var testerWaitsOwedOf = `select coalesce(array_agg(r.id::text order by r.seq), '{}') ` + testerWaitsOwed + ` and r.issue_key = $2`

// RunTesterWaitNotices runs a pass of noticeTesterWaits every interval until ctx ends. It takes no
// lease: a pass writes each issue's notices under the issue's owner lock, after it reads there
// which notices are still owed, so the passes of two processes, a pass after a restart and a pass
// tried again send each notice once.
func RunTesterWaitNotices(ctx context.Context, deps core.Deps, interval time.Duration) {
	interval = cmp.Or(interval, testerWaitNoticeInterval)
	s := &server{Server: &core.Server{Deps: deps}}
	for ctx.Err() == nil {
		passCtx, cancel := s.Clock().WithTimeout(ctx, testerWaitNoticePassTimeout)
		sent, err := s.noticeTesterWaits(passCtx, s.Clock().Now(), testerWaitNoticeIssueBound)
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
// current launch that still waits for a decision testerWaitNoticeAfter after its receipt, at now.
// The notice names what the decision waits for and decides nothing: the task stays in testing
// until the check states settle the report. Each issue waits at most issueBound for its turn at its
// owner lock; the issues go in a new order each pass, so no issue stands behind the same busy one
// each time.
func (s *server) noticeTesterWaits(ctx context.Context, now time.Time, issueBound time.Duration) (int, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return 0, errors.New("tell architects of waiting tester reports: database unavailable")
	}
	ctx = s.Deps.WorkflowContext(store.WithBackgroundPass(poolguard.WithTransactionTracking(ctx)))
	cutoff := now.Add(-testerWaitNoticeAfter)
	var issues []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, testerWaitsOwedIssues, cutoff).Scan(&issues); err != nil {
		return 0, fmt.Errorf("list the issues whose tester reports are owed a wait notice: %w", err)
	}
	rand.Shuffle(len(issues), func(i, j int) { issues[i], issues[j] = issues[j], issues[i] })
	sent := 0
	var failures []error
	for _, issue := range issues {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		told, err := s.noticeTesterWaitsOf(ctx, issue, cutoff, issueBound)
		sent += told
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", issue, err))
		}
	}
	return sent, errors.Join(failures...)
}

func (s *server) noticeTesterWaitsOf(ctx context.Context, issue string, cutoff time.Time, turnWait time.Duration) (int, error) {
	var receipts []string
	var told int
	var events []model.Event
	err := s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "tester-wait-notices", Subject: issue, Wait: turnWait,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			receipts = nil
			if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issue), testerWaitsOwedOf, []any{cutoff, issue}, &receipts); err != nil {
				return fmt.Errorf("read the tester reports owed a wait notice: %w", err)
			}
			return nil
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if len(receipts) > 0 {
				told, events, err = s.appendTesterWaitNotices(ctx, tx, issue, receipts)
			}
			return err
		},
	})
	if err != nil {
		return 0, err
	}
	s.Publish(ctx, events...)
	return told, nil
}

func (s *server) appendTesterWaitNotices(ctx context.Context, tx pgx.Tx, issue string, receipts []string) (int, []model.Event, error) {
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return 0, nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return 0, nil, err
	}
	sight, err := legionkit.ReadNoticeSight(ctx, tx, workflow)()
	if err != nil {
		return 0, nil, err
	}
	var notices []legionkit.TaskNoticeMessage
	for index := range workflow.Attempts {
		a := &workflow.Attempts[index]
		latest := a.LatestLaunch()
		if a.Report == nil || !slices.Contains(receipts, a.Report.ID) || !workflowstore.PlanTask(a.Definition).Testing() ||
			latest == nil || latest.Placement == nil {
			continue
		}
		notices = append(notices, legionkit.TaskNoticeMessage{
			Session: architect, Body: testerWaitNoticeBody(workflow, a, latest.Placement, sight),
			DedupeID: testerWaitNoticeKeyPrefix + a.Report.ID,
		})
	}
	events, err := legionkit.AppendTaskNotices(ctx, tx, s.Deps.Events, issue, legionkit.TaskWorkflowActor, notices)
	return len(notices), events, err
}

func testerWaitNoticeBody(workflow *workflowstore.TaskWorkflow, a *workflowstore.TaskAttempt, placement *report.Placement, sight legionkit.NoticeSight) string {
	wait := workflow.TestingWaitOf(a, placement)
	var missing []string
	switch {
	case wait.Head == "":
		missing = append(missing, "the report and its launch name no tested revision")
	case !wait.Bound:
		missing = append(missing, fmt.Sprintf("Dispatch cannot yet tell which pull requests the work tested%s belongs to", sight.Revision(wait.Head)))
	}
	// A tester whose launch names a pull request checks that one alone, and an attested input at
	// another revision is none of its targets (visitTestingCheckTargets), so only an attested input
	// at the tested revision holds the tester back by the pull requests that it cannot choose among.
	for _, edge := range a.Inputs {
		input := workflow.Attempt(edge.Attempt)
		if placement.PullRequest > 0 || !edge.Attests || input == nil || input.Report == nil || input.Report.Commit != wait.Head {
			continue
		}
		if choices := workflow.BranchPullChoices(input); len(choices) > 1 {
			named := make([]string, 0, len(choices))
			for _, pull := range choices {
				named = append(named, fmt.Sprintf("%s#%d", pull.Repository, pull.Number))
			}
			missing = append(missing, fmt.Sprintf("the report of task `%s` (attempt `%s`) names no pull request, and the task's branch holds "+
				"more than one%s, so Dispatch takes none of them for it%s", input.Task, input.ID, sight.Revision(input.Report.Commit), sight.Pulls(": ", named)))
		}
	}
	switch {
	case len(wait.Undecided) > 0 && sight.Knows(wait.Head):
		missing = append(missing, fmt.Sprintf("the applicable checks at revision `%s` with no decisive state are %s", wait.Head, testerWaitCodes(wait.Undecided)))
	case len(wait.Undecided) > 0:
		missing = append(missing, "some of the applicable checks have no decisive state")
	}
	if len(wait.Unscoped) > 0 {
		missing = append(missing, fmt.Sprintf("no current check set%s names the applicable checks%s", sight.Revision(wait.Head), sight.Pulls(" of ", wait.Unscoped)))
	}
	if len(missing) == 0 {
		missing = append(missing, fmt.Sprintf("each applicable check%s has a decisive state, and Dispatch has not yet settled the report against them", sight.Revision(wait.Head)))
	}
	return fmt.Sprintf("Tester report `%s` for task `%s` (attempt `%s`) still has no decision ten minutes after Dispatch received it: %s. "+
		"The task stays in testing until the checks give a decision.", a.Report.ID, a.Task, a.ID, strings.Join(missing, "; "))
}

func testerWaitCodes(items []string) string {
	return "`" + strings.Join(items, "`, `") + "`"
}
