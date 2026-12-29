package api

import (
	"context"
	"log/slog"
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
	answersRereadMu        sync.Mutex
	answersRereadAt        time.Time
}

// answersRereadCheckEvery is how often one process offers the backstop a turn. The turn itself
// runs at most once an hour across processes (delivery.RereadOldestCommitPullAnswers).
const answersRereadCheckEvery = 10 * time.Minute

func (s *server) rereadOldestAnswers(ctx context.Context) {
	now := s.resultsNow()
	s.answersRereadMu.Lock()
	due := s.answersRereadAt.IsZero() || !now.Before(s.answersRereadAt.Add(answersRereadCheckEvery))
	if due {
		s.answersRereadAt = now
	}
	s.answersRereadMu.Unlock()
	if !due {
		return
	}
	if _, err := delivery.RereadOldestCommitPullAnswers(ctx, s.deps.Store.Pool, now, delivery.CommitPullRereadsPerHour); err != nil {
		slog.Warn("dispatch: release the oldest stored answers of result commits for a new read", "error", err)
	}
}

// rereadStoredAnswers is one turn of the backstop, at most perAccount answers of each account.
func (s *server) rereadStoredAnswers(ctx context.Context, perAccount int) {
	if _, err := delivery.RereadOldestCommitPullAnswers(ctx, s.deps.Store.Pool, s.resultsNow(), perAccount); err != nil {
		slog.Warn("dispatch: release the oldest stored answers of result commits for a new read", "error", err)
	}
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

func (s *server) storedHeadsReadOn(ctx context.Context, repo, sha string) context.Context {
	if s.storedHeadsReadContext == nil {
		return ctx
	}
	return s.storedHeadsReadContext(ctx, repo, sha)
}
