package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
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
}

// commitPullBackstopEvery is how often one process offers the backstop a turn. The turn itself
// runs at most once an hour across processes (delivery.TakeCommitPullRereads).
const commitPullBackstopEvery = 10 * time.Minute

// commitPullBackstopBound bounds one turn's reads of GitHub.
const commitPullBackstopBound = 10 * time.Minute

// runCommitPullBackstop offers the backstop a turn every commitPullBackstopEvery until ctx ends,
// each of up to delivery.CommitPullRereadsPerHour answers of each account (rereadStoredAnswers). A
// server with no GitHub App for the results read has nothing to read and returns at once.
func (s *server) runCommitPullBackstop(ctx context.Context) {
	if s.deps.resultsGitHub() == nil || s.deps.Store == nil {
		return
	}
	ticks := clock.NewTicker(s.clock(), commitPullBackstopEvery, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			ticks.Took()
			s.rereadStoredAnswers(ctx, delivery.CommitPullRereadsPerHour)
			ticks.Next()
		}
	}
}

// rereadStoredAnswers is one turn of the backstop: it takes up to perAccount stored answers of
// each account, each account's oldest first (delivery.TakeCommitPullRereads), and reads each from
// GitHub again under a claim of its own, as a writer's results read would, storing what GitHub
// names and holding the answer again from then. It marks each answer as it begins to read it
// (delivery.MarkCommitPullReread), so a read that fails or is paced puts the answer behind the
// others at the next turn, and an answer the turn did not reach before its bound keeps its place.
// Each read takes its permits from the installation's commit-pulls budget; a paced read leaves the
// answer as it was. An answer whose claim another read holds is that read's to store.
func (s *server) rereadStoredAnswers(ctx context.Context, perAccount int) {
	if s.deps.resultsGitHub() == nil || s.deps.Store == nil {
		return
	}
	ctx, cancel := s.clock().WithTimeout(ctx, commitPullBackstopBound)
	defer cancel()
	picks, err := delivery.TakeCommitPullRereads(ctx, s.deps.Store.Pool, perAccount)
	if err != nil {
		slog.Warn("dispatch: take the oldest stored answers of result commits to read again", "error", err)
		return
	}
	if len(picks) == 0 {
		return
	}
	for _, pick := range picks {
		_ = delivery.MarkCommitPullReread(ctx, s.deps.Store.Pool, pick.Repo, pick.SHA)
	}
	reader := newComparisonReader(s, noCommitNamed, false, map[string]repositoryAnswer{})
	for _, pick := range picks {
		if ctx.Err() != nil {
			return
		}
		claimed := s.resultsNow()
		if !s.commitPulls.Claim(pick.Repo, pick.SHA, claimed) {
			continue
		}
		if err := delivery.MarkCommitPullReread(ctx, s.deps.Store.Pool, pick.Repo, pick.SHA); err != nil {
			slog.Warn("dispatch: mark a stored answer the backstop reads again", "repo", pick.Repo, "commit", pick.SHA, "error", err)
		}
		if reader.storeClaimed(ctx, nil, pick.Repo, pick.SHA, pick.Issue, claimed, commitPullRead{}).cancelled {
			return
		}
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

func registerCheckStatesState(s *server) {
	s.checkStatesSchedule = checkStatesProduction
}

func registerResultsMetrics(s *server, deps Deps) {
	s.resultRolesNamed = registerResultRolesNamed(deps.Metrics)
}
