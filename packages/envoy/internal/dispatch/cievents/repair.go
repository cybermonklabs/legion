package cievents

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RepairCaller is the caller kind every GitHub call of the repair step counts under.
const RepairCaller = "ci_repair"

// CIRepairReadsPerPass bounds requests, including credentials and redirects, in one loss pass.
const CIRepairReadsPerPass = 100

// RepairStep consumes receipts for prefixes that the CI intake proved lost. The
// delivery reconcile runs it under its existing lease; no proved range means no broker
// query or GitHub read. The step publishes answers for the CI intake to apply.
type RepairStep struct {
	Pool      *store.Pool
	Publisher *lanerepair.Publisher
	// ReadsPerPass is the maximum GitHub requests a pass sends. Zero uses CIRepairReadsPerPass.
	ReadsPerPass int
	Logger       *slog.Logger
}

func NewRepairStep(pool *store.Pool, publisher *lanerepair.Publisher, logger *slog.Logger) *RepairStep {
	return &RepairStep{Pool: pool, Publisher: publisher, Logger: logger}
}

func (s *RepairStep) log() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := s.recoverLoss(githubreads.WithBudget(ctx, s.readsPerPass())); err != nil {
		s.log().Error("dispatch ci loss recovery: pass failed", "error", err)
	}
}

func (s *RepairStep) readsPerPass() int {
	if s.ReadsPerPass > 0 {
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

// oweHead owes the check states of every pull request whose head or former head sha is in repo,
// so their settles read the head's record again.
func oweHead(ctx context.Context, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, repo, sha string) error {
	_, err := pool.Exec(ctx, `select check_states_owe_pull_request(p.repo, p.number) from (
		select h.repo, h.number from pull_request_heads h where lower(h.repo) = lower($1) and h.head_sha = $2
		union
		select f.repo, f.number from pull_request_former_heads f where lower(f.repo) = lower($1) and f.head_sha = $2
	) p`, repo, sha)
	if err != nil {
		return fmt.Errorf("cievents: owe the check states at %s %s: %w", repo, sha, err)
	}
	return nil
}

var repairAnswers sync.Map

// RepairAnswers is the intake's count of applied repair answers by need and result.
func RepairAnswers(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := repairAnswers.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		return registry.NewCounter("envoy_dispatch_ci_repair_answers_total",
			"Repair answers the CI intake applied, by the need that read them and their result.")
	}))
	return counter.(func() *metrics.Counter)()
}

// CountRepairAnswer also accepts legacy listing answers that remain on the lane
// during rollout. A replay, a backfill and a refused or parked message count nothing.
func CountRepairAnswer(counter *metrics.Counter, result Result) {
	answer := result.Repair
	if counter == nil || answer == nil || !answer.IsRead() || answer.Need == "" || result.Refused != "" || result.Parked != "" {
		return
	}
	need := [2]string{"need", answer.Need}
	if answer.Need == "3" {
		if answer.Kind == contracts.GithubCheckRun && answer.Status == http.StatusOK {
			counter.Inc(need, [2]string{"result", "listed"})
		}
		if answer.ListingLast && answer.ListingResult != "" {
			counter.Inc(need, [2]string{"result", answer.ListingResult})
		}
		return
	}
	outcome := contracts.ListingNothingNew
	switch {
	case answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken:
		outcome = contracts.ListingFailed
	case slices.ContainsFunc(result.Applied, func(a Applied) bool { return a.Changed }):
		outcome = contracts.ListingChanged
	}
	counter.Inc(need, [2]string{"result", outcome})
}
