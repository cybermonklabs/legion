package api

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serverResultsState holds what the check and results routes keep across requests: their
// process-scoped GitHub caches, the counter of result writes that named a role, and the clock and
// live-window overrides and the hooks a test sets. It also holds the check states settler's
// timing and its test hooks, which the settler's loop and the handoff routes' wait for the settler
// read.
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
	// ciReadHold replaces the bound of each read of GitHub a results read makes (ciReadBound);
	// nil, which every server the deployment builds leaves it, bounds each read by ciReadDeadline
	// on the server's clock. Only a test sets it (holdCIReadBounds), to end a read's bound on an
	// event of its own once the reads it waits for have ended, never on a clock a stopped
	// scheduler runs past, on that test's server alone.
	ciReadHold func(ctx context.Context) (context.Context, context.CancelFunc)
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
	// resultsStored is called by a writer's results read once StoreCommitPulls succeeded and
	// before it completes the claim and records the shared answer, with the read's own context,
	// repository and commit. It is nil in every server the deployment builds. Only a test sets it,
	// to end the request between the completed store and its shared record.
	resultsStored func(ctx context.Context, repo, sha string)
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
	// Settle extends that hold to CommitPullSettledFor when GitHub puts the head elsewhere and
	// Dispatch may hear of no event that moves it. A held answer, one Dispatch holds until a head
	// is written at the commit, completes with the claim's span here: its shared hold is the
	// pair's commit_pull_reads row (delivery.CommitPullHeldUntil, comparisonReader.storeClaimed).
	// Speculative reads planned before a claim can each fetch the pair from GitHub.
	// A read-only caller takes no claim and stores no answer. It reads what holds the pair
	// (Held, Refuses), so its request leaves this process's claims unchanged.
	commitPulls delivery.CommitPullReads
	// checkStatesSchedule is the check states settler's timing (check_states.go): the loop this
	// process runs (runCheckStates) takes it. register sets production's; a test shortens it.
	checkStatesSchedule checkStatesSchedule
	// checkStatesHooks hold the settler of the loop this process runs at fixed points in a test;
	// nil in production.
	checkStatesHooks checkStatesHooks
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
