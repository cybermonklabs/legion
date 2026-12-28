//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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
	Metrics *metrics.Registry
	Logger  *slog.Logger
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

// Run runs one loss pass before deadline: under a register of its refusals (githubreads.Stops)
// and its request budget, and, with a meter, only while the fence admits (RepairMeter.BeginPass).
// Every pass logs its line, its stops and each key's budget line, whether it read or not.
func (s *RepairStep) Run(ctx context.Context, deadline time.Time) {
	if s == nil || s.Pool == nil || s.Publisher == nil {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	began := time.Now()
	ctx, stops := githubreads.WithStops(ctx)
	ctx = githubreads.WithBudget(ctx, s.readsPerPass())
	p := s.newPass(stops)
	var fence *githubapp.RepairFence
	if s.Meter != nil {
		f := s.Meter.BeginPass(ctx)
		fence = &f
	}
	if fence == nil || fence.Closed == "" {
		if err := s.recoverLoss(ctx, p); err != nil {
			s.log().Error("dispatch ci loss recovery: pass failed", "error", err)
		}
	}
	s.logPass(ctx, p, began, fence)
}

// newPass is a pass's state over the register stops, which may be nil.
func (s *RepairStep) newPass(stops *githubreads.Stops) *lossPass {
	p := &lossPass{stops: stops, scanPath: scanPathPrefix, log: s.log(), metrics: repairMetricsFor(s.Metrics)}
	if s.Publisher.CopyStream() == bus.Stream {
		p.scanPath = scanPathLegacy
	}
	return p
}

func (s *RepairStep) readsPerPass() int {
	switch {
	case s.Shape.Reads > 0:
		return s.Shape.Reads
	case s.ReadsPerPass > 0:
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

func (s *RepairStep) scanPerPass() int {
	if s.Shape.Scan > 0 {
		return s.Shape.Scan
	}
	return CIRepairScanPerPass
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
