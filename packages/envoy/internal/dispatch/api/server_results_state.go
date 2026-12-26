package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverResultsState struct {
	specReads             specresults.Reads
	resultRolesNamed      *metrics.Counter
	processLiveWindow     time.Duration
	resultsClock          func() time.Time
	ciReadHold            func(ctx context.Context) (context.Context, context.CancelFunc)
	resultsReadContext    func(ctx context.Context, dependency string) context.Context
	checkStatesSchedule   checkStatesSchedule
	checkStatesHooks      checkStatesHooks
	resultsReads          chan struct{}
	resultsReadsOnce      sync.Once
	resultsCallSlots      int
	resultsGitHubDeadline time.Duration
	ownResultsCalls       *resultsCallPool
	ownResultsCallsOnce   sync.Once
	ownHoldMisses         *delivery.CommitHoldMisses
	ownHoldMissesOnce     sync.Once
	resultDefaultBranches singleflight.Group
}

const resultsGitHubTimeout = 40 * time.Second

var errResultsGitHubDeadline = errors.New("the results read's GitHub deadline passed")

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

func (s *server) startResultsComputation(ctx context.Context) (context.Context, func(), error) {
	stop, release := s.clock().WithTimeoutCause(context.WithoutCancel(ctx), s.gitHubDeadline(), errResultsGitHubDeadline)
	if err := s.takeResultsRead(ctx); err != nil {
		release()
		return nil, nil, err
	}
	computation := delivery.WithCallSlots(ctx, s.resultsCalls().calls, s.callSlots())
	return delivery.WithGitHubDeadline(computation, stop), func() {
		<-s.resultsReads
		release()
	}, nil
}

func (s *server) holdMisses() *delivery.CommitHoldMisses {
	s.ownHoldMissesOnce.Do(func() {
		pool := s.deps.Store.Pool
		share := &delivery.SendAllowance{Pool: pool, Name: delivery.ResultsComparisonAllowance, PerHour: delivery.ResultsComparisonSendsPerHour}
		s.ownHoldMisses = &delivery.CommitHoldMisses{
			Pool: pool, GitHub: s.deps.resultsGitHub(),
			Permit: resultsMissPermit(share.Permit),
		}
	})
	return s.ownHoldMisses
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

func (s *server) resultsReadOn(ctx context.Context, dependency string) context.Context {
	if s.resultsReadContext == nil {
		return ctx
	}
	return s.resultsReadContext(ctx, dependency)
}
