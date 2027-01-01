package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// testReportOpenHeadIssues are the issues of the report's project of the open pull request whose
// current head a pull_request report is bound to: the issue of its row and each issue that holds it
// by a link alone (check_states_pull_request_issues), whose checks the settler decides at its heads
// too. Only those of the report's project, for the reason testReportMergedIssues gives.
const testReportOpenHeadIssues = `select distinct owed.issue_key from (
		select h.issue_key from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.head_sha = $3 and h.state = 'open'
		union
		select linked from check_states_pull_request_issues($1, $2::integer) linked
		where exists (select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and h.head_sha = $3 and h.state = 'open')
	) owed(issue_key) join issues i on i.key = owed.issue_key
	where i.project_key = $4
	order by 1`

// testReportMergedIssues are the issues of the report's project of each pull request whose
// recorded merge commit a main report tested. A report binds only checks of its own project, so an
// issue of another project has no evidence of it, and its event would name another project's report.
const testReportMergedIssues = `select distinct h.issue_key from pull_request_heads h join issues i on i.key = h.issue_key
	where lower(h.repo) = lower($1) and h.merge_commit_sha = $2 and i.project_key = $3
	order by 1`

// headEvidence is what a pull request head's decision reads from its reports for one issue: the
// declaration list, and the run, attempt and tests that decide each declared check.
type headEvidence struct {
	Declared map[string][]string         `json:"declared"`
	Deciding map[string]decidingEvidence `json:"deciding"`
}

type decidingEvidence struct {
	State      string          `json:"state"`
	Workflow   string          `json:"workflow"`
	RunID      int64           `json:"run_id"`
	RunAttempt int             `json:"run_attempt"`
	Tests      []cireport.Test `json:"tests"`
}

// testReportEventIssues answers each issue a report can append test_report.recorded on, which the
// report's write locks as its transaction opens: for a pull_request report, the issues of the open
// pull request head it is bound to, and for a main report, the issues of its project whose pull
// request merged at the commit it tested. Other reports append no event.
func testReportEventIssues(ctx context.Context, tx pgx.Tx, source testReportSource) ([]string, error) {
	switch source.kind {
	case testReportPullRequest:
		issues, err := issueKeys(ctx, tx, testReportOpenHeadIssues, source.run.Repository, source.pullRequest, source.commit, source.project)
		if err != nil {
			return nil, fmt.Errorf("read the issues of pull request %d's head: %w", source.pullRequest, err)
		}
		return issues, nil
	case testReportMain:
		issues, err := issueKeys(ctx, tx, testReportMergedIssues, source.run.Repository, source.commit, source.project)
		if err != nil {
			return nil, fmt.Errorf("read the issues merged at %s: %w", source.commit, err)
		}
		return issues, nil
	}
	return nil, nil
}

// openHeadEvidence answers, for each of issues of the open pull request head that a pull_request
// report is bound to (testReportEventIssues), the head's evidence as one comparable string: the
// declaration list that holds at the head, folded over its pull request's heads, and each declared
// check's answer at it, as the settler and the results read decide them (checkkit.TestReports),
// each of the checks that apply to the pull request. So a report that changes the list at a new
// head, an older head's list included, changes the evidence. No report and an accepted list that
// declares nothing are the same evidence. Other reports have none.
func (s *server) openHeadEvidence(ctx context.Context, tx pgx.Tx, source testReportSource, issues []string) (map[string]string, error) {
	if source.kind != testReportPullRequest {
		return nil, nil
	}
	head := checkkit.TestReportHead{Repo: source.run.Repository, Number: int(source.pullRequest), Commit: source.commit, Current: true,
		ScopeRepo: source.run.Repository, Branch: source.branch}
	reports := checkkit.NewTestReports(tx)
	evidence := make(map[string]string, len(issues))
	for _, issue := range issues {
		declared, err := reports.Declarations(ctx, issue, head)
		if err != nil {
			return nil, err
		}
		held := headEvidence{Deciding: map[string]decidingEvidence{}}
		if len(declared) != 0 {
			checks, err := s.testReportChecksOf(ctx, tx, source.project, issue)
			if err != nil {
				return nil, err
			}
			reports.Learn(issue, checks.doc())
			for block, tests := range declared {
				if len(tests) == 0 {
					continue
				}
				deciding, err := reports.Evidence(ctx, issue, block, checks[block].Version, head)
				if err != nil {
					return nil, err
				}
				if deciding == nil {
					continue
				}
				if held.Declared == nil {
					held.Declared = map[string][]string{}
				}
				held.Declared[block] = tests
				answer := deciding.Answer
				held.Deciding[block] = decidingEvidence{State: answer.State, Workflow: answer.Workflow, RunID: answer.RunID,
					RunAttempt: answer.RunAttempt, Tests: answer.Tests}
			}
		}
		raw, err := json.Marshal(held)
		if err != nil {
			return nil, err
		}
		evidence[issue] = string(raw)
	}
	return evidence, nil
}

// appendTestReportRecorded appends test_report.recorded on each of issues, the issues the write
// locked (testReportEventIssues): for a pull_request report, on each whose open head's evidence the
// stored report changed (before is openHeadEvidence before the insert), and for a main report, on
// each, since each one's pull request merged at the tested commit. It answers the appended events,
// which the caller publishes once its transaction commits.
func (s *server) appendTestReportRecorded(ctx context.Context, tx pgx.Tx, actor model.Actor, source testReportSource,
	report cireport.Report, id int64, issues []string, before map[string]string,
) ([]model.Event, error) {
	if source.kind == testReportPullRequest {
		after, err := s.openHeadEvidence(ctx, tx, source, issues)
		if err != nil {
			return nil, err
		}
		issues = slices.DeleteFunc(slices.Clone(issues), func(issue string) bool { return before[issue] == after[issue] })
	}
	appended := make([]model.Event, 0, len(issues))
	for _, issue := range issues {
		event, err := s.AppendEvent(ctx, tx, model.TestReportRecorded.New(core.IssueOwner(issue).Event(actor), actor, model.TestReportRecordedEventPayload{
			ReportID: id, Repository: report.Repository, RunKind: report.RunKind, RunID: report.RunID, RunAttempt: report.RunAttempt,
			CommitSHA: source.commit, PullRequest: source.pullRequest,
		}))
		if err != nil {
			return nil, fmt.Errorf("append test_report.recorded on %s: %w", issue, err)
		}
		appended = append(appended, event)
	}
	return appended, nil
}

func issueKeys(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
