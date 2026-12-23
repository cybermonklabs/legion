package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	// resultsPrefetched is called by each results read at the present time that names no commit,
	// once its planning has ended and its fetches of commits' pull requests, if any, have started,
	// and before its walk applies any of them (comparisonReader.learn); nil, which every server the
	// deployment builds leaves it, calls nothing. Only a test sets it, to hold a read between the
	// two while it moves resultsClock or changes what the walk will find.
	resultsPrefetched func()
	// resultsFetchRefused is asked by each fetch of a commit's pull requests a results read planned
	// (prefetchCommitPulls), at the fetch's start and before the pool guard, with the repository and
	// the commit: true refuses the fetch as the pool guard refuses one, so it lands unfetched.
	// resultsFetched is called by each such fetch that asked GitHub itself once its read has
	// returned, whatever it answered, before the walk, or a read that joined it, can apply it.
	// resultsJoined is called by each such fetch that joins another read's flight of its pair, before
	// it waits on it (comparisonReader.fetchPair). Each is nil, which refuses nothing and calls
	// nothing, in every server the deployment builds. Only a test sets them, to refuse a fetch, to see
	// one start, join or land, or to hold one that landed.
	resultsFetchRefused func(repo, sha string) bool
	resultsFetched      func(repo, sha string)
	resultsJoined       func(repo, sha string)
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
	// (storedHeadsReadOn, through comparisonReader.headStoredAt: the walk's read of each commit and
	// keepFetched's), given the read's own; nil, which every server the deployment builds leaves
	// it, reads each on the read's own. The planning pass reads many commits at once and takes no
	// such context (plannedHeads). Only a test sets it, to make the read of one commit fail as a
	// database read that does not answer fails, while every other read of the results goes on.
	storedHeadsReadContext func(ctx context.Context, repo, sha string) context.Context
	// resultsReadContext is the context a results read makes its read of one dependency on
	// (resultsReadOn), given the read's own and the dependency (a dependency* name of
	// results_causes.go); nil, which every server the deployment builds leaves it, reads each on the
	// read's own. Only a test sets it, to make the read of one dependency fail as a read that does
	// not answer fails, while every other read goes on.
	resultsReadContext func(ctx context.Context, dependency string) context.Context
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
	// A writer's fetch of a pair, once started, is joined by the server's later reads
	// (commitPullFlights), and reads of separate processes can each fetch the pair from GitHub.
	// A read-only caller takes no claim and stores no answer. It reads what holds the pair
	// (Held, Refuses), so its request leaves this process's claims unchanged.
	commitPulls delivery.CommitPullReads
	// commitPullFlights is each fetch of a commit's pull requests a writer's results read of this
	// server started, from its start until that read's learn returns, which a later read of the
	// server joins rather than ask GitHub for the pair again (results_fetch_join.go).
	commitPullFlights commitPullFlights
	// checkStatesSchedule is the check states settler's timing (check_states.go): the loop this
	// process runs (runCheckStates) takes it. register sets production's; a test shortens it.
	checkStatesSchedule checkStatesSchedule
	// checkStatesHooks hold the settler of the loop this process runs at fixed points in a test;
	// nil in production.
	checkStatesHooks checkStatesHooks
	// resultsReads holds the GitHub-capable results computations of this server to
	// resultsComputationConcurrency (8). Their delivery reads and their check-run reads take calls of
	// the process's one pool of results calls (resultsCalls, resultsCallPoolSize: 64), one
	// computation's delivery reads at most callSlots (resultsReadCallCap: 32) of them at once.
	// The first read creates the channel, including on servers constructed directly in tests.
	resultsReads     chan struct{}
	resultsReadsOnce sync.Once
	// resultsCallSlots is the cap of the process's results calls one results computation's
	// delivery reads keep in flight (callSlots), beside which its check-run read takes up to
	// ciHeadReadConcurrency of the pool; zero, which every server the deployment builds leaves it,
	// means resultsReadCallCap. Only a test sets it (testServerOptions' resultsCallSlots): to show
	// what a computation of one call leaves of its side-by-side reads, or to hold a read to the
	// eight calls a row counts.
	resultsCallSlots int
	// resultsGitHubDeadline is how long a results read waits on GitHub from the moment it starts
	// to wait for its results slot, and a recorded result's read-through from once it has read the
	// stored heads (gitHubDeadline): each GitHub call of its own is cut there; zero, which every
	// server the deployment builds leaves it, as NewGateReader's bare server does, means
	// resultsGitHubTimeout. Only a test sets it (testServerOptions' resultsGitHubDeadline), to stop
	// a read it holds without waiting 40 s.
	resultsGitHubDeadline time.Duration
	// ownResultsCalls is the pool of results calls of a server whose Deps hold none
	// (server.resultsCalls), made once at its first use.
	ownResultsCalls     *resultsCallPool
	ownResultsCallsOnce sync.Once
	// loads is what the server gives the loads of histories at GitHub's cap its results reads
	// start (historyLoads), made once at its first use.
	loads     *delivery.HistoryLoads
	loadsOnce sync.Once
}

// resultsGitHubTimeout is a results read's GitHub deadline, from the moment the read starts to
// wait for its results slot (startResultsComputation): each GitHub call of its own is cut 40 s
// after it, its history reads and its check runs' read among them. Its database reads and writes
// go on past it. A recorded result's read-through takes the same bound for each GitHub call of its
// own, from once it has read the stored heads (readThroughPullRequests).
const resultsGitHubTimeout = 40 * time.Second

// errResultsGitHubDeadline is the cause of each GitHub call a results read's GitHub deadline ended
// (resultsGitHubTimeout), a history read's and a recorded result's read-through's among them.
var errResultsGitHubDeadline = errors.New("the results read's GitHub deadline passed")

// errHistoryLoadDeadline is the cause a load of a history at GitHub's cap ends with where its own
// GitHub deadline passes (historyLoads).
var errHistoryLoadDeadline = errors.New("the load's GitHub deadline passed")

// historyStopMessage is the line a history read the results read's GitHub deadline stopped writes
// (startResultsComputation).
const historyStopMessage = "dispatch: a results read's history read stopped at the results history deadline"

// callSlots is how many of the process's results calls one results computation's delivery reads
// keep in flight at most (resultsCallSlots), and the width of its side-by-side fetches
// (fetchSideBySide).
func (s *server) callSlots() int {
	return cmp.Or(s.resultsCallSlots, resultsReadCallCap)
}

// gitHubDeadline is a results read's GitHub deadline, and a recorded result's read-through's
// (resultsGitHubDeadline).
func (s *server) gitHubDeadline() time.Duration {
	return cmp.Or(s.resultsGitHubDeadline, resultsGitHubTimeout)
}

// resultsLog is a results read of ctx under its id, the read's log_id: its request's
// (accesslog.LogID), or, where ctx carries no request, as the merge bot gate's reads do not, an id
// of the read's own. It answers ctx carrying the id (delivery.WithReadID) and the server's logger
// naming it.
func (s *server) resultsLog(ctx context.Context) (context.Context, *slog.Logger) {
	id := accesslog.LogID(ctx)
	if id == "" {
		id = uuid.NewString()
	}
	return delivery.WithReadID(ctx, id), s.log().With("log_id", id)
}

// startResultsComputation takes a results slot for one GitHub-capable results computation of
// issueKey (takeResultsRead) and answers ctx made the computation's, with the release of both: its
// call slots, a cap of callSlots over the process's pool of results calls (resultsCalls,
// delivery.WithCallSlots), and its GitHub deadline (gitHubDeadline), armed on the server's clock
// before the wait for the slot, so the time the read waits for one comes out of it. ctx carries the
// deadline twice: as the stop of each GitHub call of the computation's own, cut with
// errResultsGitHubDeadline (delivery.WithGitHubDeadline), and as the stop of its history reads
// (delivery.WithHistoryDeadline), each of which writes historyStopMessage through log where the
// stop ends it, with what the history read had made (delivery.HistoryStop), the load of a history
// at GitHub's cap it was waiting on where it was, and the time the read waited for its results
// slot; the computation's reads join that load, or start it (historyLoads). The computation's
// context does not end at the stop, and the stop does not end with ctx: it ends at the deadline or
// at the release, so a fetch that runs on past the caller on the computation's values
// (prefetchCommitPulls) is still cut at the deadline, with its cause. Each call on ctx itself still
// ends with ctx (delivery.GitHubCall).
func (s *server) startResultsComputation(ctx context.Context, issueKey string, log *slog.Logger) (context.Context, func(), error) {
	waitedFrom := s.clock().Now()
	stop, release := s.clock().WithTimeoutCause(context.WithoutCancel(ctx), s.gitHubDeadline(), errResultsGitHubDeadline)
	if err := s.takeResultsRead(ctx); err != nil {
		release()
		return nil, nil, err
	}
	slotWait := s.clock().Now().Sub(waitedFrom)
	stopped := func(read delivery.HistoryStop) {
		attrs := []any{"dependency", dependencyHistory, "issue", issueKey, "repo", read.Repo, "number", read.Number, "head", read.Head,
			"calls", read.Calls, "pages_left", read.PagesLeft,
			"github_wait_ms", read.GitHubWait.Milliseconds(), "results_slot_wait_ms", slotWait.Milliseconds(),
			"error", errResultsGitHubDeadline}
		if read.Load != "" {
			attrs = append(attrs, "load_id", read.Load)
		}
		log.Info(historyStopMessage, attrs...)
	}
	computation := delivery.WithHistoryDeadline(delivery.WithCallSlots(ctx, s.resultsCalls().calls, s.callSlots()), stop, s.historyLoads(), stopped)
	return delivery.WithGitHubDeadline(computation, stop), func() {
		<-s.resultsReads
		release()
	}, nil
}

// historyLoads is what s gives the loads of histories at GitHub's cap that its results reads start
// (delivery.HistoryLoads): its lifetime, which ends each at shutdown, its detached work, which its
// close waits for (waitBackground), a GitHub deadline of gitHubDeadline on its clock from each
// load's turn, cut with errHistoryLoadDeadline, its results clock, callSlots of its pool of results
// calls at once, and its logger. A load holds the process's one turn of such loads
// (delivery.CommitHistories) and none of the server's results slots (takeResultsRead), so readers
// waiting on it in every slot still leave it to run. A server register did not build, such as the
// merge bot's gate reader (NewGateReader), has no lifetime to run a load on: it answers nil, and
// its reads join the loads of the API's reads and start none.
func (s *server) historyLoads() *delivery.HistoryLoads {
	s.loadsOnce.Do(func() {
		if s.lifetime == nil {
			return
		}
		s.loads = &delivery.HistoryLoads{
			Lifetime: s.lifetime,
			Go:       func(load func()) { s.detached.Go(load) },
			Deadline: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return s.clock().WithTimeoutCause(ctx, s.gitHubDeadline(), errHistoryLoadDeadline)
			},
			Now:   s.resultsNow,
			Calls: s.resultsCalls().calls,
			Width: s.callSlots(),
			Log:   s.log(),
		}
	})
	return s.loads
}

// resultsReadConcurrency is the width the pool of results calls is sized by
// (resultsCallPoolSize). It matches CI's head-read bound (ciHeadReadConcurrency).
const resultsReadConcurrency = ciHeadReadConcurrency

// resultsComputationConcurrency bounds how many GitHub-capable results computations run at once on
// one server (takeResultsRead).
const resultsComputationConcurrency = 8

// resultsReadCallCap is how many of the process's results calls (resultsCallPool) one results
// computation's delivery reads keep in flight at most: half the pool, so a lone read runs its
// fetches and histories that wide, and still never holds every call of the process.
const resultsReadCallCap = 32

// resultsCallPoolSize is how many calls the process's pool of results calls holds
// (resultsCallPool).
const resultsCallPoolSize = resultsComputationConcurrency * resultsReadConcurrency

// resultsCallPool is the process's pool of results calls, resultsCallPoolSize of them. Only
// newResultsCallPool builds one, and copies of the Deps that hold it share it through its pointer.
type resultsCallPool struct {
	calls chan struct{}
}

// newResultsCallPool is a pool of resultsCallPoolSize calls, none taken.
func newResultsCallPool() *resultsCallPool {
	return &resultsCallPool{calls: make(chan struct{}, resultsCallPoolSize)}
}

// take takes one of p's calls, waiting while every one is taken, and answers its release. A wait
// whose ctx ends takes none and answers ctx's cause, and a call taken as ctx ends is given back
// before it answers.
func (p *resultsCallPool) take(ctx context.Context) (func(), error) {
	select {
	case p.calls <- struct{}{}:
		if ctx.Err() != nil {
			<-p.calls
			return nil, context.Cause(ctx)
		}
		return func() { <-p.calls }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// resultsCalls is s's pool of results calls: the process's, which NewDeps made for s's Deps, or,
// for a server whose Deps did not come from NewDeps, one of its own, made at its first use.
func (s *server) resultsCalls() *resultsCallPool {
	if s.deps.resultsCalls != nil {
		return s.deps.resultsCalls
	}
	s.ownResultsCallsOnce.Do(func() { s.ownResultsCalls = newResultsCallPool() })
	return s.ownResultsCalls
}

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

// resultsReadOn is the context a results read whose context is ctx reads dependency on: ctx
// itself, or what resultsReadContext gives where a test set one.
func (s *server) resultsReadOn(ctx context.Context, dependency string) context.Context {
	if s.resultsReadContext == nil {
		return ctx
	}
	return s.resultsReadContext(ctx, dependency)
}
