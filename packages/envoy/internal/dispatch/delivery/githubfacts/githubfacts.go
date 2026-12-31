// Package githubfacts reads, for Dispatch's GitHub proxy (githubapi.Facts), what Dispatch stores
// from GitHub's events: a pull request's head row, which the delivery intake writes from each
// pull_request event (delivery.UpsertPullRequestHead), and a head's CI record, which the CI intake
// writes from the CI lane's deliveries (cievents). It sits beside the packages that write those
// tables, and only cmd/dispatch imports it, so the proxy depends on neither.
package githubfacts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store reads the facts from DB, on every call: no answer outlives the write of the event after it.
type Store struct {
	DB store.Queryer
	CI cievents.StoreReader

	servingCI func(context.Context) (bool, error)
}

var _ githubapi.Facts = Store{}

// pullRequestHead reads a pull request's head row where the write that last carried its facts
// also made its last read time (facts_at = checked_at). A row whose read time is null holds facts no
// complete write stamped, among them an envelope that did not state the pull request's state, two
// copies of one second that disagree on its head, its state or its issue, and a push that says the
// pull request may have closed (delivery.UpsertPullRequestHead lists them all). A row whose read time
// is later than its facts was last stamped by a read that brought no facts: the repository
// unreadable, the pull request gone (delivery.MarkPullRequestHeadChecked) or its name taken by
// another repository (delivery.ListStalePullRequestHeads), or a write of a release before facts_at.
// Neither is an answer: the proxy asks GitHub until a head write stamps the row again. Two copies of
// one second that name one issue and differ in the title alone keep the title written last until the
// next event, as the row does for every other reader.
const pullRequestHead = `select head_sha, state, title from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and facts_at = checked_at
	order by repo limit 1`

// PullRequest is the stored head row of repository#number: its head commit, its state (a merged
// row is GitHub's closed and merged) and its title.
func (s Store) PullRequest(ctx context.Context, repository string, number int) (githubapi.PullRequest, bool, error) {
	if number <= 0 || number > math.MaxInt32 {
		return githubapi.PullRequest{}, false, nil
	}
	var pull githubapi.PullRequest
	var state string
	err := s.DB.QueryRow(ctx, pullRequestHead, repository, number).Scan(&pull.Head.SHA, &state, &pull.Title)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return githubapi.PullRequest{}, false, nil
	case err != nil:
		return githubapi.PullRequest{}, false, fmt.Errorf("githubfacts: read the head of %s#%d: %w", repository, number, err)
	}
	pull.State, pull.Merged = "open", state == "merged"
	if state != "open" {
		pull.State = "closed"
	}
	return pull, true, nil
}

// PrepareHead checks receipt coverage before the proxy makes any GitHub request. It leaves the
// repository's stored head unread until the proxy validates the installation's permissions.
func (s Store) PrepareHead(ctx context.Context) (githubapi.Facts, error) {
	serving, modeErr := cievents.Serving(ctx, s.DB)
	s.servingCI = func(context.Context) (bool, error) { return serving, modeErr }
	if modeErr != nil || !serving {
		return s, nil
	}
	reader, covered, err := s.CI.AtReceiptBoundary(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", githubapi.ErrStoredCIUnavailable, err)
	}
	if !covered {
		return nil, githubapi.ErrStoredCIUnavailable
	}
	s.CI = reader
	return s, nil
}

// Head is the CI record's head of repository at sha as the results routes read it
// (cievents.Head.Checks), listed as GitHub lists a commit's check runs by default (filter=latest):
// each check run the record holds, by id, but for a GitHub Actions suite re-run past attempt 1 only
// the runs the record places in the suite's newest attempt (cievents.Head.Placed), and the workflow
// file and event of each check suite the record holds a workflow run of, by suite id, so the
// dashboard can join every run listed to its workflow. It answers only once the operator has
// switched Dispatch's CI readers to the record (`envoy-dispatch ci-lane serve`, cievents.Serving),
// and only for a head the record knows and reads whole. A whole head holds every run of each suite's
// newest attempt placed (its suite reads short otherwise), so the runs left out are earlier
// attempts', which GitHub's default listing leaves out too. A head short of whole (a suite still
// running, a delivery the lane may have lost) is no answer, and nor is a commit named by an
// abbreviated SHA, since the record keys a head by its full SHA.
func (s Store) Head(ctx context.Context, repository, sha string) (githubapi.Head, bool, error) {
	sha = strings.ToLower(sha)
	if !commitid.Valid(sha) {
		return githubapi.Head{}, false, nil
	}
	readMode := s.servingCI
	if readMode == nil {
		readMode = func(ctx context.Context) (bool, error) { return cievents.Serving(ctx, s.DB) }
	}
	serving, err := readMode(ctx)
	if err != nil {
		return githubapi.Head{}, false, fmt.Errorf("githubfacts: read whether the CI record serves: %w", err)
	}
	if !serving {
		return githubapi.Head{}, false, nil
	}
	record, err := s.CI.Read(ctx, repository, sha)
	if errors.Is(err, cievents.ErrReceiptCoverage) {
		return githubapi.Head{}, false, fmt.Errorf("%w: %w", githubapi.ErrStoredCIUnavailable, err)
	}
	if slices.ContainsFunc(record.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapCIReceiptsUnprocessed
	}) {
		return githubapi.Head{}, false, githubapi.ErrStoredCIUnavailable
	}
	if err != nil {
		return githubapi.Head{}, false, err
	}
	view := record.Checks()
	if !view.Known || !view.Whole() {
		return githubapi.Head{}, false, nil
	}
	head := githubapi.Head{
		CheckRuns:    make([]githubapi.CheckRun, 0, len(view.Runs)),
		WorkflowRuns: make([]githubapi.WorkflowRun, 0, len(view.Suites)),
	}
	rerun := map[int64]int{}
	for _, suite := range view.Suites {
		if suite.Workflow != nil && suite.NewestAttempt > 1 {
			rerun[suite.ID] = suite.NewestAttempt
		}
	}
	for _, run := range view.Runs {
		if newest, ok := rerun[run.CheckSuiteID]; ok && view.Placed[run.ID] != newest {
			continue
		}
		answer := githubapi.CheckRun{ID: run.ID, Name: run.Name, Status: string(run.Status)}
		if run.Conclusion != "" {
			answer.Conclusion = new(string(run.Conclusion))
		}
		if run.AppID != 0 {
			answer.App = &githubapi.GitHubID{ID: run.AppID}
		}
		if run.CheckSuiteID != 0 {
			answer.CheckSuite = &githubapi.GitHubID{ID: run.CheckSuiteID}
		}
		head.CheckRuns = append(head.CheckRuns, answer)
	}
	for _, suite := range view.Suites {
		if suite.Workflow != nil {
			head.WorkflowRuns = append(head.WorkflowRuns, githubapi.WorkflowRun{CheckSuiteID: suite.ID, Event: suite.Workflow.Event, Path: suite.Workflow.Path})
		}
	}
	return head, true, nil
}
