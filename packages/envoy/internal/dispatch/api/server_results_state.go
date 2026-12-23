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

type serverResultsState struct {
	specReads              specresults.Reads
	resultRolesNamed       *metrics.Counter
	processLiveWindow      time.Duration
	resultsClock           func() time.Time
	ciReadHold             func(ctx context.Context) (context.Context, context.CancelFunc)
	resultsPrefetched      func()
	resultsFetchRefused    func(repo, sha string) bool
	resultsFetched         func(repo, sha string)
	resultsJoined          func(repo, sha string)
	resultsReadingThrough  func(ctx context.Context, repo, sha string)
	resultsClaiming        func(ctx context.Context, repo, sha string)
	resultsClaimed         func(ctx context.Context, repo, sha string)
	resultsStored          func(ctx context.Context, repo, sha string)
	storedHeadsReadContext func(ctx context.Context, repo, sha string) context.Context
	resultsReadContext     func(ctx context.Context, dependency string) context.Context
	branches               delivery.Branches
	commitPulls            delivery.CommitPullReads
	commitPullFlights      commitPullFlights
	checkStatesSchedule    checkStatesSchedule
	checkStatesHooks       checkStatesHooks
	resultsReads           chan struct{}
	resultsReadsOnce       sync.Once
	resultsCallSlots       int
	resultsGitHubDeadline  time.Duration
	ownResultsCalls        *resultsCallPool
	ownResultsCallsOnce    sync.Once
	loads                  *delivery.HistoryLoads
	loadsOnce              sync.Once
}

const resultsGitHubTimeout = 40 * time.Second

var errResultsGitHubDeadline = errors.New("the results read's GitHub deadline passed")

var errHistoryLoadDeadline = errors.New("the load's GitHub deadline passed")

const historyStopMessage = "dispatch: a results read's history read stopped at the results history deadline"

func (s *server) callSlots() int {
	return cmp.Or(s.resultsCallSlots, resultsReadCallCap)
}

func (s *server) gitHubDeadline() time.Duration {
	return cmp.Or(s.resultsGitHubDeadline, resultsGitHubTimeout)
}

func (s *server) resultsLog(ctx context.Context) (context.Context, *slog.Logger) {
	id := accesslog.LogID(ctx)
	if id == "" {
		id = uuid.NewString()
	}
	return delivery.WithReadID(ctx, id), s.log().With("log_id", id)
}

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

// historyLoads answers nil on a server register did not build, such as the merge bot's gate reader
// (NewGateReader): it has no lifetime to run a load on, so its reads join the API's loads and start
// none. A load takes none of the server's results slots (takeResultsRead), so readers waiting on it
// in every slot still leave it to run.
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

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

const resultsReadCallCap = 32

const resultsCallPoolSize = resultsComputationConcurrency * resultsReadConcurrency

type resultsCallPool struct {
	calls chan struct{}
}

func newResultsCallPool() *resultsCallPool {
	return &resultsCallPool{calls: make(chan struct{}, resultsCallPoolSize)}
}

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

func (s *server) resultsCalls() *resultsCallPool {
	if s.deps.resultsCalls != nil {
		return s.deps.resultsCalls
	}
	s.ownResultsCallsOnce.Do(func() { s.ownResultsCalls = newResultsCallPool() })
	return s.ownResultsCalls
}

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

func (s *server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.storedHeadsReadContext == nil {
		return ctx
	}
	return s.storedHeadsReadContext(ctx, repo, sha)
}

func (s *server) resultsReadOn(ctx context.Context, dependency string) context.Context {
	if s.resultsReadContext == nil {
		return ctx
	}
	return s.resultsReadContext(ctx, dependency)
}
