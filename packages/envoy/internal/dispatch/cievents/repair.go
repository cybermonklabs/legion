package cievents

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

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

// CIRepairClaimLease is how long a receipt's claim holds its object for a read the repair has not
// ended: the claim commits before the object request goes out, and a process that stops between
// the two, or before it publishes the answer, ends nothing. Each pass first looks for the answer of
// each claim older than this whose read did not end, and releases the claim where the broker holds
// none, so its receipts are owed again. A read ends when the repair releases its claim, or when the
// broker has stored GitHub's answer, other than a server error, so an object GitHub answers with 404
// is not read again every lease; a read whose answer proves neither its boundary nor its object, or
// is a server error, does not end, so its object is read again once the claim lapses.
const CIRepairClaimLease = 30 * time.Minute

// RepairStep reads the objects named by unapplied receipts only when their raw
// copies are proved lost. Delivery reconciliation runs it under its existing
// lease; the CI intake applies the answers.
type RepairStep struct {
	Pool         *store.Pool
	Publisher    *lanerepair.Publisher
	ReadsPerPass int
	// ClaimLease, where positive, replaces CIRepairClaimLease.
	ClaimLease time.Duration
	// AnswerClockSkew, where positive, replaces receiptAnswerClockSkew.
	AnswerClockSkew time.Duration
	Logger          *slog.Logger

	mu sync.Mutex
	// searches is where each lapsed claim's answer search goes on in the next pass (searchStoredAnswer).
	searches map[answerSearchKey]answerSearch
	// stopAfterStore, set by a test alone, is asked after the broker stored a read's answer: where it
	// answers true, the read ends there and does nothing more, as a process that stops then would.
	stopAfterStore func() bool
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

// Run runs one pass, whose reads end at deadline. The pass first releases the claims whose lease
// lapsed and whose read's answer the broker does not hold (releaseLapsedClaims), then reads under
// CIRepairReadsPerPass requests, token requests and redirects included.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := s.releaseLapsedClaims(ctx); err != nil {
		s.log().Error("dispatch ci loss recovery: release lapsed claims", "error", err)
	}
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
