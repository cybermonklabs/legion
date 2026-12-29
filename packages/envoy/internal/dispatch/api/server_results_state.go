package api

import (
	"context"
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
	resultsLearningMu      sync.Mutex
	resultsLearning        map[string]chan struct{}
	resultsLearningWait    func(context.Context, string)
}

const resultsReadConcurrency = ciHeadReadConcurrency

const resultsComputationConcurrency = 8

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

// The commit-pull prefetch runs before discoveries are stored. Let the next writer
// of this issue start with the stored answers, without sharing a reader or a response.
func (s *server) takeResultsLearning(ctx context.Context, issue string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.resultsLearningMu.Lock()
		learning := s.resultsLearning[issue]
		if learning == nil {
			if s.resultsLearning == nil {
				s.resultsLearning = make(map[string]chan struct{})
			}
			done := make(chan struct{})
			s.resultsLearning[issue] = done
			s.resultsLearningMu.Unlock()
			return sync.OnceFunc(func() {
				s.resultsLearningMu.Lock()
				delete(s.resultsLearning, issue)
				close(done)
				s.resultsLearningMu.Unlock()
			}), nil
		}
		s.resultsLearningMu.Unlock()
		if s.resultsLearningWait != nil {
			s.resultsLearningWait(ctx, issue)
		}
		select {
		case <-learning:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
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
