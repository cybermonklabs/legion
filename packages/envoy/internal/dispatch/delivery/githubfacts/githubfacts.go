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
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store reads the facts from DB, on every call: no answer outlives the write of the event after it.
// DB is the request pool, and each read is one repeatable-read transaction of it, so the content is
// read as the caller whose viewer the context carries and at the grants of its own snapshot. What
// only the server may read, whether the CI record serves, whether it is whole and what a renamed
// repository is called now, is read there as the tables' owner and answers no content
// (OwnerReadsGitHubFactSettings, OwnerReadsGitHubFactIntegrity, OwnerReadsCILaneEvidence,
// OwnerReadsRepositoryReferences).
type Store struct {
	DB *store.Pool
}

type snapshot struct{ tx pgx.Tx }

var _ githubapi.Facts = Store{}

// RepositoryName is the name that GitHub's last stored rename event gave the repository.
func (s Store) RepositoryName(ctx context.Context, id int64) (name string, ok bool, err error) {
	tx, err := s.snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(ctx)
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsRepositoryReferences, func(q store.Queryer) error {
		var err error
		name, ok, err = store.RepositoryNameNow(ctx, q, id)
		return err
	})
	return name, ok, err
}

// pullRequestHead reads a pull request's head row where the write that last carried its facts
// also made its last read time (facts_at = checked_at). A row whose read time is null holds facts no
// complete write stamped, among them an envelope that did not state the pull request's state, two
// copies of one second that disagree on its head or state, and a push that says the pull request may
// have closed (delivery.UpsertPullRequestHead lists them all). A row whose read time is later than
// its facts was last stamped by a read that brought no facts: the repository unreadable, or the pull
// request gone (delivery.MarkPullRequestHeadChecked), or a write of a release before facts_at.
// Neither is an answer: the proxy asks GitHub until a head write stamps the row again. Two copies of
// one second that differ in the title alone keep the title written last until the next event, as
// the row does for every other reader.
const pullRequestHead = `select head_sha, state, title from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and facts_at = checked_at
	order by repo limit 1`

// PullRequest is the stored head row of repository#number: its head commit, its state (a merged
// row is GitHub's closed and merged) and its title.
func (s Store) PullRequest(ctx context.Context, repository string, number int) (githubapi.PullRequest, bool, error) {
	tx, err := s.snapshot(ctx)
	if err != nil {
		return githubapi.PullRequest{}, false, err
	}
	defer tx.Rollback(ctx)
	return snapshot{tx}.pullRequest(ctx, repository, number)
}

func (s snapshot) pullRequest(ctx context.Context, repository string, number int) (githubapi.PullRequest, bool, error) {
	if number <= 0 || number > math.MaxInt32 {
		return githubapi.PullRequest{}, false, nil
	}
	var pull githubapi.PullRequest
	var state string
	err := s.tx.QueryRow(ctx, pullRequestHead, repository, number).Scan(&pull.Head.SHA, &state, &pull.Title)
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
	tx, err := s.snapshot(ctx)
	if err != nil {
		return githubapi.Head{}, false, err
	}
	defer tx.Rollback(ctx)
	return snapshot{tx}.head(ctx, repository, sha)
}

func (s snapshot) head(ctx context.Context, repository, sha string) (githubapi.Head, bool, error) {
	if len(sha) != 40 && len(sha) != 64 {
		return githubapi.Head{}, false, nil
	}
	var serving bool
	err := store.AsOwnerIn(ctx, s.tx, store.OwnerReadsGitHubFactSettings, func(q store.Queryer) error {
		var err error
		serving, err = cievents.Serving(ctx, q)
		return err
	})
	if err != nil {
		return githubapi.Head{}, false, fmt.Errorf("githubfacts: read whether the CI record serves: %w", err)
	}
	if !serving {
		return githubapi.Head{}, false, nil
	}
	view, err := cievents.ReadWholeChecks(ctx, s.tx, repository, strings.ToLower(sha))
	if err != nil {
		return githubapi.Head{}, false, err
	}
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

func (s Store) snapshot(ctx context.Context) (pgx.Tx, error) {
	return s.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
}
