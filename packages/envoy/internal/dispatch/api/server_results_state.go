package api

import (
	"context"
	"errors"
	"sync"
	"time"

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
	resultsReadingThrough  func(ctx context.Context, repo, sha string)
	resultsClaiming        func(ctx context.Context, repo, sha string)
	resultsClaimed         func(ctx context.Context, repo, sha string)
	resultsStored          func(ctx context.Context, repo, sha string)
	storedHeadsReadContext func(ctx context.Context, repo, sha string) context.Context
	branches               delivery.Branches
	commitPulls            delivery.CommitPullReads
	checkStatesSchedule    checkStatesSchedule
	checkStatesHooks       checkStatesHooks
	resultsReads           chan struct{}
	resultsReadsOnce       sync.Once
	ownResultsCalls        chan struct{}
	ownResultsCallsOnce    sync.Once
}

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

const resultsReadCallCap = 32

const resultsCallPoolSize = 64

const resultsHistoryTimeout = 40 * time.Second

var errResultsHistoryDeadline = errors.New("the results read's history deadline passed")

func (s *server) resultsCalls() chan struct{} {
	if s.deps.resultsCalls != nil {
		return s.deps.resultsCalls
	}
	s.ownResultsCallsOnce.Do(func() { s.ownResultsCalls = make(chan struct{}, resultsCallPoolSize) })
	return s.ownResultsCalls
}

func (s *server) resultsHistoryRead(ctx context.Context) (context.Context, context.CancelFunc) {
	stop, cancel := s.clock().WithTimeoutCause(context.WithoutCancel(ctx), resultsHistoryTimeout, errResultsHistoryDeadline)
	return delivery.WithHistoryDeadline(ctx, stop, nil), cancel
}

func (s *server) startResultsComputation(ctx context.Context) (context.Context, func(), error) {
	read, cancel := s.resultsHistoryRead(ctx)
	if err := s.takeResultsRead(ctx); err != nil {
		cancel()
		return nil, nil, err
	}
	return delivery.WithCallSlots(read, s.resultsCalls(), resultsReadCallCap), func() {
		<-s.resultsReads
		cancel()
	}, nil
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

func registerCheckStatesState(s *server) {
	s.checkStatesSchedule = checkStatesProduction
}

func registerResultsMetrics(s *server, deps Deps) {
	s.resultRolesNamed = registerResultRolesNamed(deps.Metrics)
}
