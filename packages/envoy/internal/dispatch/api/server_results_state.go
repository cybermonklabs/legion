package api

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverResultsState holds what the check and results routes keep across requests: their
// process-scoped GitHub caches, the counter of result writes that named a role, and the clock and
// live-window overrides and the hooks a test sets.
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
	// resultsPrefetched is called by each results read once its speculative reads of commits' pull
	// requests have all returned and before its serial walk applies any of them
	// (comparisonReader.learn); nil, which every server the deployment builds leaves it, calls
	// nothing. Only a test sets it, to hold a read between the two while it moves resultsClock.
	resultsPrefetched func()
	// resultsReadingThrough, resultsClaiming and resultsClaimed are called by a results read at
	// three points of its read-through of one commit's pull requests (comparisonReader.readThroughHead),
	// each given the read's own context, the repository and the commit: before the read asks whether
	// a head Dispatch stores is that commit (headStoredAt); before it takes the commit's claim, or, a
	// read-only caller's, before it reads what holds the claim (Claim, Held); and, a writer's alone,
	// once its claim is granted and before it applies or stores GitHub's answer. Each is nil, which
	// calls nothing, in every server the deployment builds. Only a test sets them, to hold one of two
	// reads of the results at one of those points while the other goes on.
	resultsReadingThrough func(ctx context.Context, repo, sha string)
	resultsClaiming       func(ctx context.Context, repo, sha string)
	resultsClaimed        func(ctx context.Context, repo, sha string)
	// storedHeadsReadContext is the context a results read reads the stored pull request heads of
	// one repository at one commit on, before it asks GitHub about that commit
	// (storedHeadsReadOn: comparisonReader.headStoredAt and prefetchCommitPulls), given the read's
	// own; nil, which every server the deployment builds leaves it, reads each on the read's own.
	// Only a test sets it, to make the read of one commit fail as a database read that does not
	// answer fails, while every other read of the results goes on.
	storedHeadsReadContext func(ctx context.Context, repo, sha string) context.Context
	// branches is what the results reads last learned about each repository's default branch
	// (delivery.Branches), held across requests so the Verification tab's refetch on every
	// result.recorded does not spend one GET /repos/{owner}/{repo} apiece. It answers about
	// every branch a check is compared with, and caches the default branch alone, since what
	// a named branch holds of a commit is kept in the database (branch_commits). The policy is
	// delivery's; the server holds the one cache the process shares.
	branches delivery.Branches
	// commitPulls holds what holds each repository and commit, and until when
	// (delivery.CommitPullReads, comparisonReader.readThroughHead). Claim grants one writer
	// permission to ask GitHub and apply its answer, and holds later reads for
	// CommitPullReadStaleAfter, in flight until the writer completes, fails or releases it.
	// Settle extends that hold to CommitPullSettledFor when GitHub puts the head elsewhere.
	// Speculative reads planned before a claim can each fetch the pair from GitHub.
	// A read-only caller takes no claim and stores no answer. It reads what holds the pair
	// (Held, Refuses), so its request leaves this process's claims unchanged.
	commitPulls delivery.CommitPullReads
	// retractionBeforeLock runs in a retraction between its first read of the result and the
	// check issue's owner lock (retractCheckResultAs); nil, which every server the deployment
	// builds leaves it, runs nothing. Only a test sets it, to hold a retraction there while the
	// check-result archive moves the result's physical row under that lock.
	retractionBeforeLock func()
	// retentionTestBounds overrides the bounds of one archival pass (retentionBounds,
	// results_retention.go); a zero field, as every server the deployment builds leaves each one,
	// means the package's constant. Only a test sets it, so a full batch seeds a few rows.
	retentionTestBounds retentionBounds
	// retentionDeletesMergedHeads makes the archive delete each result it moved whose commit is a
	// merged pull request's head instead of keeping it cold, which the rule never does. Only a test
	// sets it: it is the negative control of TestEveryKeptResultAnswersTheSameAfterTheRetentionAndARestore.
	retentionDeletesMergedHeads bool
	// retentionBeforeJudge lets a test record a result between the pass's first read and its
	// locked read. It is nil on a deployed server.
	retentionBeforeJudge func()
	// retentionBeforeCommit runs in the archive's transaction just before its commit, and its
	// error stands in for the transaction failing; nil, which every server the deployment builds
	// leaves it, runs nothing. Only a test sets it.
	retentionBeforeCommit func(context.Context, pgx.Tx) error
	// resultsReads holds the GitHub-capable results computations of this process to
	// resultsComputationConcurrency (8). Each computation fans out at most resultsReadConcurrency
	// (8, shared with ciHeadReadConcurrency) reads at once, so results account for at most 64
	// concurrent GitHub calls. The job intake's eight and reconcile's eight bring these components
	// to 80, below GitHub's documented limit of 100.
	// The first read creates the channel, including on servers constructed directly in tests.
	resultsReads     chan struct{}
	resultsReadsOnce sync.Once
}

// resultsReadConcurrency bounds the concurrent GitHub reads one results computation starts at once,
// matching CI's head-read bound (ciHeadReadConcurrency).
const resultsReadConcurrency = ciHeadReadConcurrency

// resultsComputationConcurrency bounds how many GitHub-capable results computations run at once in
// one Dispatch process.
const resultsComputationConcurrency = 8

// takeResultsRead waits without holding a pooled connection. A cancelled waiter takes no slot;
// cancellation racing a successful send returns that slot before answering.
func (s *server) takeResultsRead(ctx context.Context) error {
	s.resultsReadsOnce.Do(func() {
		s.resultsReads = make(chan struct{}, resultsComputationConcurrency)
	})
	select {
	case s.resultsReads <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-s.resultsReads
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// storedHeadsReadOn is the context the stored pull request heads of repo at sha are read on for a
// results read whose context is ctx: ctx itself, or what storedHeadsReadContext gives where a test
// set one.
func (s *server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.storedHeadsReadContext == nil {
		return ctx
	}
	return s.storedHeadsReadContext(ctx, repo, sha)
}
