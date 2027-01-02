package cievents

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OpeningPassEvery is the shortest time between two passes that TakeOpeningPass takes, so openings get
// at most 5 of the CIRepairPassesPerHour.
const OpeningPassEvery = 15 * time.Minute

var openingPassShare = githubsend.Share{Key: "ci-repair-passes:openings", Limit: 1, Window: OpeningPassEvery}

// TakeOpeningPass takes one of the CI repair's passes (CIRepairPassesPerHour) for reads of commits that
// pull requests opened with, and reports whether it got one. The pass may send CIRepairReadsPerPass
// requests, and they count in the same bound as the repair's own.
func TakeOpeningPass(ctx context.Context, pool *store.Pool) (taken bool, err error) {
	err = duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := githubsend.Lock(ctx, tx, openingPassShare.Key, passShare.Key); err != nil {
			return err
		}
		minute, err := githubsend.Minute(ctx, tx)
		if err != nil {
			return err
		}
		refused, err := githubsend.Take(ctx, tx, minute, openingPassShare, passShare)
		taken = err == nil && len(refused) == 0
		return err
	})
	return taken && err == nil, err
}

// WorkflowRun is one workflow run of a commit at the newest attempt that the record holds. Began is the
// start of its oldest held attempt.
type WorkflowRun struct {
	ID, SuiteID         int64
	Event, Path, Status string
	Attempt             int
	Began, StartedAt    time.Time
	UpdatedAt           time.Time
}

// OpenedCommit is what the record holds of a commit that a pull request opened with.
type OpenedCommit struct {
	SHA string
	Head
	Workflows []WorkflowRun
	laneStart time.Time
	covered   bool
	behind    bool
}

// openingsDoubted is how long after the lane's start an opened pull request may still bring a commit
// that was pushed before it.
const openingsDoubted = 7 * 24 * time.Hour

const openedWorkflows = `select ` + attemptSelect + ` from ci_workflow_runs
	where lower(repo) = lower($1) and head_sha = $2 and not stub order by run_id, run_attempt`

const laneBehind = `select exists (select 1 from ci_event_positions where durable = $1 and worker = 0 and behind_since < $2)`

// ReadOpened is the record of repo (owner/name) at the commit sha, which a pull request opened with at
// opening.
func ReadOpened(ctx context.Context, pool *store.Pool, repo, sha string, opening time.Time) (OpenedCommit, error) {
	commit := OpenedCommit{SHA: sha}
	err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		asked := []HeadRef{{Repo: repo, SHA: sha}}
		heads, err := ReadHeads(ctx, tx, asked)
		if err != nil {
			return err
		}
		commit.Head = heads[0]
		lanes, err := lanesOf(ctx, tx, askHeads(asked))
		if err != nil {
			return err
		}
		start, uncovered := lanes[0].cutoff()
		commit.laneStart, commit.covered = start, !uncovered
		attempts, err := collect(ctx, tx, openedWorkflows, (*attemptRow).scanTargets, repo, sha)
		if err != nil {
			return err
		}
		commit.addWorkflows(attempts)
		return tx.QueryRow(ctx, laneBehind, bus.DispatchCICopiesPosition, opening).Scan(&commit.behind)
	})
	if err != nil {
		return OpenedCommit{}, fmt.Errorf("cievents: read what the record holds of %s@%s, which a pull request opened with: %w", repo, sha, err)
	}
	return commit, nil
}

func (c *OpenedCommit) addWorkflows(attempts []attemptRow) {
	for _, a := range attempts {
		run := WorkflowRun{
			ID: a.RunID, SuiteID: a.CheckSuiteID, Event: a.Event, Path: a.Path, Status: a.Status, Attempt: int(a.Attempt),
			Began: utc(a.RunStartedAt), StartedAt: utc(a.RunStartedAt), UpdatedAt: a.UpdatedAt.UTC(),
		}
		if last := len(c.Workflows) - 1; last >= 0 && c.Workflows[last].ID == run.ID {
			run.Began = c.Workflows[last].Began
			c.Workflows[last] = run
			continue
		}
		c.Workflows = append(c.Workflows, run)
	}
}

// HoldsEverySoFar reports whether the record holds all that the lane carried of the commit's CI up to
// its opening, and no gap but the rest of the suites that still run. A suite that waits for approval and
// listed no pull request is such a gap: GitHub may list one now, and then the wait holds nothing.
func (c OpenedCommit) HoldsEverySoFar(opening time.Time) bool {
	return c.Known && (!c.behind || c.holdsSince(opening)) &&
		!slices.ContainsFunc(c.Missing, func(gap Gap) bool { return gap.Reason != GapSuiteRunning }) &&
		!slices.ContainsFunc(c.Suites, func(suite Suite) bool { return suite.Conclusion == "action_required" && !suite.ListsPullRequest })
}

// MayPredateLane reports whether the commit can be older than the lane's start. The record then shows no
// gap for a run from before the start. A run of a push begins with the push, so one that began after the
// start shows that the commit is not older.
func (c OpenedCommit) MayPredateLane(opening time.Time, reopened bool) bool {
	return !c.covered && (reopened || opening.Before(c.laneStart.Add(openingsDoubted))) &&
		!slices.ContainsFunc(c.Workflows, func(run WorkflowRun) bool { return run.Event == "push" && run.Began.After(c.laneStart) })
}

func (c OpenedCommit) holdsSince(opening time.Time) bool {
	for _, run := range c.Runs {
		if !run.StartedAt.Before(opening) || !run.CompletedAt.Before(opening) {
			return true
		}
	}
	return slices.ContainsFunc(c.Workflows, func(run WorkflowRun) bool { return !run.StartedAt.Before(opening) })
}
