package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cireport"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// testReportOpenHeadIssues are the issues of the open pull request whose current head a
// pull_request report is bound to.
const testReportOpenHeadIssues = `select distinct h.issue_key from pull_request_heads h
	where lower(h.repo) = lower($1) and h.number = $2 and h.head_sha = $3 and h.state = 'open' and h.issue_key is not null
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
		issues, err := issueKeys(ctx, tx, testReportOpenHeadIssues, source.run.Repository, source.pullRequest, source.commit)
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
// report is bound to (testReportEventIssues), the head's evidence as one comparable string. Other
// reports have none.
func (s *server) openHeadEvidence(ctx context.Context, tx pgx.Tx, source testReportSource, issues []string) (map[string]string, error) {
	if source.kind != testReportPullRequest {
		return nil, nil
	}
	basis := cireport.PullRequestHead(source.run.Repository, source.pullRequest, source.commit).WithProject(source.project)
	evidence := make(map[string]string, len(issues))
	for _, issue := range issues {
		declared, err := cireport.SelectDeclarations(ctx, tx, issue, []cireport.Basis{basis})
		if err != nil {
			return nil, err
		}
		checks, err := s.testReportChecksOf(ctx, tx, source.project, issue)
		if err != nil {
			return nil, err
		}
		held := headEvidence{Declared: declared, Deciding: make(map[string]decidingEvidence, len(declared))}
		for block := range declared {
			answer, err := cireport.Decide(ctx, tx, issue, block, checks[block].Version, basis)
			if err != nil {
				return nil, err
			}
			held.Deciding[block] = decidingEvidence{Workflow: answer.Workflow, RunID: answer.RunID, RunAttempt: answer.RunAttempt, Tests: answer.Tests}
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
// each, since each one's pull request merged at the tested commit.
func (s *server) appendTestReportRecorded(ctx context.Context, tx pgx.Tx, actor model.Actor, source testReportSource,
	report cireport.Report, id int64, issues []string, before map[string]string,
) error {
	if source.kind == testReportPullRequest {
		after, err := s.openHeadEvidence(ctx, tx, source, issues)
		if err != nil {
			return err
		}
		issues = slices.DeleteFunc(slices.Clone(issues), func(issue string) bool { return before[issue] == after[issue] })
	}
	for _, issue := range issues {
		if _, err := s.AppendEvent(ctx, tx, model.TestReportRecorded.New(core.IssueOwner(issue).Event("", actor, nil), actor, model.TestReportRecordedEventPayload{
			ReportID: id, Repository: report.Repository, RunKind: report.RunKind, RunID: report.RunID, RunAttempt: report.RunAttempt,
			CommitSHA: source.commit, PullRequest: source.pullRequest,
		})); err != nil {
			return fmt.Errorf("append test_report.recorded on %s: %w", issue, err)
		}
	}
	return nil
}

func issueKeys(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
