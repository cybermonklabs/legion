package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverResultsState holds what the check and results routes keep across requests: their
// process-scoped GitHub caches, the counter of result writes that named a role, and the clock and
// live-window overrides a test sets.
type serverResultsState struct {
	// specReads keeps the check runs, the spec files and the jobs of the workflow files the
	// results route (spec_results.go) reads of GitHub for the life of the process
	// (specresults.Reads).
	specReads specresults.Reads
	// resultRolesNamed counts the result writes whose body named a role (noteResultRoleNamed); nil,
	// which counts nothing, where Deps.Metrics is nil.
	resultRolesNamed *metrics.Counter
	// processLiveWindow overrides the live window the CI reconcile passes routes judge a pass's
	// process by (ciPassLiveWindow); zero, which every server the deployment builds leaves it,
	// means processes.LiveWindow. Only a test sets it (testServerOptions' processLiveWindow): a
	// case that reads a pass as running gives it a window past any run, and a case that reads a
	// killed process's pass a window shorter than that process's heartbeat's age. A test that
	// wrote processes.LiveWindow instead would change the window under every test beside it.
	processLiveWindow time.Duration
	// resultsClock replaces the clock a results read (GET /api/v1/issues/{key}/results, GET
	// /api/v2/issues/{key}/checks) reads each moment from (resultsNow); nil, which every server
	// the deployment builds leaves it, means time.Now. Only a test sets it, so a read past the span
	// an answer is believed for is the test's choice rather than a wait of that span on the wall
	// clock.
	resultsClock func() time.Time
	// branches is what the results reads last learned about each repository's default branch
	// (delivery.Branches), held across requests so the Verification tab's refetch on every
	// result.recorded does not spend one GET /repos/{owner}/{repo} apiece. It answers about
	// every branch a check is compared with, and caches the default branch alone, since what
	// a named branch holds of a commit is kept in the database (branch_commits). The policy is
	// delivery's; the server holds the one cache the process shares.
	branches delivery.Branches
	// commitPulls is the moment before which the results read will not read GitHub again for the
	// pull requests of a commit it could answer for no other way (delivery.CommitPullReads,
	// comparisonReader.readThroughHead), held across requests so one commit costs at most one such
	// read per delivery.CommitPullReadStaleAfter however often the tab refetches, and one per
	// delivery.CommitPullSettledFor once GitHub has put that pull request's head elsewhere. The
	// policy is delivery's; the server holds the one cache the process shares. A read-only
	// caller's results read takes no claim here and only reads the writers' (Refuses), so it asks
	// GitHub where a writer's read at that moment would and leaves the claims as it found them.
	commitPulls delivery.CommitPullReads
	// retractionBeforeLock runs in a retraction between its first read of the result and the
	// check issue's owner lock (retractCheckResultAs); nil, which every server the deployment
	// builds leaves it, runs nothing. Only a test sets it, to hold a retraction there while the
	// check-result retention deletes the result under that lock, so the order of the two is the
	// test's choice rather than a race (TestARetractionRacingTheRetentionAnswersEitherRetractedOrNotFound).
	retractionBeforeLock func()
	// retentionTestBounds overrides the bounds of one pass of the check-result retention
	// (retentionBounds, results_retention.go). Only a test sets it, so a row that proves what a
	// full batch, a full held budget or a full read budget leaves to the next pass seeds a few rows
	// rather than a thousand; a zero field, as every server the deployment builds leaves each one,
	// means the package's constant (retentionBatch and its siblings).
	retentionTestBounds retentionBounds
	// retentionDeletesMergedHeads makes the check-result retention take a result at a merged
	// pull request's head as at no head, which its rule never does. Only a test sets it: it is
	// the negative control of the test that an old merged head still answers its result
	// (TestEveryKeptResultAnswersTheSameAfterTheRetentionAndARestore).
	retentionDeletesMergedHeads bool
	// retentionBeforeJudge lets a test record a result between the pass's first read and its
	// locked read. It is nil on a deployed server.
	retentionBeforeJudge func()
	// retentionBeforeCommit runs in the check-result retention's transaction just before its
	// commit, and its error stands in for the transaction failing; nil, which every server the
	// deployment builds leaves it, runs nothing. Only a test sets it, to show that a pass whose
	// transaction fails deletes, holds, moves and logs nothing.
	retentionBeforeCommit func(context.Context, pgx.Tx) error
}
