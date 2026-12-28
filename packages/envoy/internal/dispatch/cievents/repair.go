package cievents

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RepairCaller is the caller kind every GitHub call of the repair step counts under.
const RepairCaller = "ci_repair"

// CIRepairReadsPerPass bounds requests, including credentials and redirects, in one loss pass.
const CIRepairReadsPerPass = 100

// CIRepairClaimLease is how long a claim of a receipt read stops a second read of its object, where
// RepairStep.ClaimLease is 0. A read whose answer is lost is read again once it ends.
const CIRepairClaimLease = 30 * time.Minute

// CIRepairStoredAnswerLease is how long a claim lasts once the broker stored its read's covering
// answer, so an answer the CI intake has not applied yet costs at most one more read per object a
// day (envoy_dispatch_ci_repair_rereads_total, reason stored_answer).
const CIRepairStoredAnswerLease = 24 * time.Hour

// CIRepairUnprovedReads is how many reads of one receipt version whose answers do not show that
// version the repair makes before it ends reads of it, leaving the receipt uncovered.
const CIRepairUnprovedReads = 3

// PassShape is one pass's bounds: Reads, the requests the pass may send, credentials and
// redirects included, and Scan, the receipts it may take from the database. A zero field is the
// release's own value (CIRepairReadsPerPass, or ReadsPerPass where set, and 128).
type PassShape struct {
	Reads int
	Scan  int
}

// RepairStep reads the objects named by unapplied receipts only when their raw
// copies are proved lost. Delivery reconciliation runs it under its existing
// lease; the CI intake applies the answers.
type RepairStep struct {
	Pool         *store.Pool
	Publisher    *lanerepair.Publisher
	ReadsPerPass int
	// Shape is the pass's bounds; its Reads, where set, wins over ReadsPerPass.
	Shape PassShape
	// Meter is the count every request of the pass's GitHub client goes through
	// (githubapp.WithRepairMeter), read here for the pass's log; nil where the client has none.
	Meter *githubapp.RepairMeter
	// Metrics, where set, takes the pass's counts and its duration.
	Metrics    *metrics.Registry
	Logger     *slog.Logger
	ClaimLease time.Duration
	Rereads    *metrics.Counter

	stopAfterStore    func() bool
	afterClaim        func()
	beforeClaimCommit func()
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

// Run runs one loss pass until deadline. It does nothing while a process of the release before
// this one serves (ci_receipt_repair_drained): that release marks receipt rows by a rule whose
// provenance this one cannot prove, and the receipt coverage reads that release's rule until it has
// gone, so this release claims and reads nothing on top of it.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var drained bool
	if err := s.Pool.QueryRow(ctx, `select public.ci_receipt_repair_drained()`).Scan(&drained); err != nil {
		s.log().Error("dispatch ci loss recovery: read whether the release before has drained", "error", err)
		return
	}
	if !drained {
		s.log().Info("dispatch ci loss recovery: a process of the release before serves; the pass waits for it to drain")
		return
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

var repairRereads sync.Map

// RepairRereads is the repair's count of reads of an object whose earlier claim lapsed, by reason:
// stored_answer where the broker had stored the earlier read's answer, which no intake applied
// within CIRepairStoredAnswerLease, and lease where the earlier read's answer was lost.
func RepairRereads(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := repairRereads.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		return registry.NewCounter("envoy_dispatch_ci_repair_rereads_total",
			"Reads of a CI receipt's object whose earlier claim lapsed, by reason (stored_answer, lease).")
	}))
	return counter.(func() *metrics.Counter)()
}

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
