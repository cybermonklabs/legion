package delivery

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	ciFetchMax           = 100
	ciFetchWait          = 5 * time.Second
	ciRetryLaterDelay    = time.Minute
	ciRepeatedDeliveries = 5
	ciConflictParkAge    = time.Hour
	ciFailureBackoff     = time.Second
	ciFailureBackoffCap  = 30 * time.Second
	// ciReplayRetryPause is the least time between a replay batch that failed and the next try.
	ciReplayRetryPause = 30 * time.Second
)

type ciIntakeTuning struct {
	fetchWait, bindEvery                        time.Duration
	retryLaterDelay, failureBackoff, stopBudget time.Duration
	replayRetryPause                            time.Duration
	maxHeld                                     int
	log                                         *slog.Logger
	offset                                      atomic.Int64
	beforeCommit                                atomic.Pointer[func() error]
	beforeFetchRecord                           atomic.Pointer[func() error]
	afterFetch                                  atomic.Pointer[func(ctx context.Context, n int, err error)]
	fetched                                     atomic.Pointer[func(n int)]
	watched                                     atomic.Pointer[func()]
	beforePublish                               atomic.Pointer[func() error]
	beforeCreate                                atomic.Pointer[func() error]
	streamFirst                                 atomic.Pointer[func(seq uint64) uint64]
	beforeRead                                  atomic.Pointer[func(batch int)]
	beforeClock                                 atomic.Pointer[func(consumerCreated int64) error]
}

func newCIIntakeTuning() *ciIntakeTuning {
	return &ciIntakeTuning{
		fetchWait: ciFetchWait, bindEvery: durableBindInterval,
		retryLaterDelay: ciRetryLaterDelay, failureBackoff: ciFailureBackoff, stopBudget: intakeStopBudget,
		replayRetryPause: ciReplayRetryPause,
		maxHeld:          cievents.MaxHeld, log: slog.Default(),
	}
}

func (t *ciIntakeTuning) now() time.Time { return time.Now().Add(time.Duration(t.offset.Load())) }

type ciIntakeMetrics struct {
	applySeconds  *metrics.Histogram
	lag           *metrics.Gauge
	oldestPending *metrics.Gauge
	bound         *metrics.Gauge
	gapCopies     *metrics.Counter
	gapUnknown    *metrics.Counter
	gapUnproved   *metrics.Counter
	unprovedOpen  *ciUnprovedOpen
	applied       *metrics.Counter
	parked        *metrics.Counter
	replayed      *metrics.Counter
	refused       *metrics.Counter
	repairAnswers *metrics.Counter
}

// ciUnprovedOpen holds the gauge's series: one for each durable and cause of a jump this process
// could not attribute since it bound that durable. A cause once seen keeps its series, at 0 once
// the lane clears it, so an alert on the series does not lose its subject when the jump stops.
type ciUnprovedOpen struct {
	mu   sync.Mutex
	open map[[2]string]bool
}

func (u *ciUnprovedOpen) mark(durable, reason string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.open[[2]string{durable, reason}] = true
}

func (u *ciUnprovedOpen) clear(durable string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for key := range u.open {
		if key[0] == durable {
			u.open[key] = false
		}
	}
}

func (u *ciUnprovedOpen) samples() []metrics.GaugeSample {
	u.mu.Lock()
	defer u.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(u.open))
	for key, open := range u.open {
		value := int64(0)
		if open {
			value = 1
		}
		samples = append(samples, metrics.GaugeSample{
			Labels: [][2]string{{"durable", key[0]}, {"reason", key[1]}}, Value: value,
		})
	}
	slices.SortFunc(samples, func(a, b metrics.GaugeSample) int {
		return cmp.Or(cmp.Compare(a.Labels[0][1], b.Labels[0][1]), cmp.Compare(a.Labels[1][1], b.Labels[1][1]))
	})
	return samples
}

func newCIUnprovedOpen(registry *metrics.Registry) *ciUnprovedOpen {
	open := &ciUnprovedOpen{open: map[[2]string]bool{}}
	registry.NewGaugeSetFunc("envoy_dispatch_ci_intake_gap_unproved_open",
		"1 while this process has seen a jump in a CI durable's stream sequences it could not attribute since it bound that durable, by durable and cause, else 0",
		open.samples)
	return open
}

var ciApplyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

func registerCIIntakeMetrics(registry *metrics.Registry, held func() int, attempts func() map[string]int) *ciIntakeMetrics {
	registry.NewGaugeFunc("envoy_dispatch_ci_intake_held_messages",
		"CI-lane messages a handler holds, which the CI intake neither acknowledges nor hands back", func() int64 { return int64(held()) })
	registry.NewGaugeSetFunc("envoy_dispatch_ci_parked_retry_attempts",
		"The most RetryLater attempts of any parked CI-lane message of each kind that waits for its replay",
		func() []metrics.GaugeSample {
			var samples []metrics.GaugeSample
			for kind, most := range attempts() {
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"kind", kind}}, Value: int64(most)})
			}
			return samples
		})
	return &ciIntakeMetrics{
		applySeconds: registry.NewHistogram("envoy_dispatch_ci_intake_apply_seconds",
			"Seconds one batch of CI-lane messages took to apply and commit, by the batch's size", ciApplyBuckets),
		lag: registry.NewGauge("envoy_dispatch_ci_intake_lag_messages",
			"CI-lane messages the dispatch-ci durable has not delivered yet (its num_pending)"),
		oldestPending: registry.NewGauge("envoy_dispatch_ci_intake_oldest_pending_seconds",
			"Age in seconds of the oldest uncommitted CI message; 0 while the intake is quiet"),
		bound: registry.NewGauge("envoy_dispatch_ci_intake_bound",
			"1 while this process holds the CI intake's hold and is bound to its durable dispatch-ci, else 0"),
		gapCopies: registry.NewCounter("envoy_dispatch_ci_intake_gap_copies_total",
			"copies the CI lane may have lost: each copy a counted ci_event_gaps row names that no earlier counted row of its stream epoch named, whoever wrote the row; possible loss, not proved loss"),
		gapUnknown: registry.NewCounter("envoy_dispatch_ci_intake_gap_unknown_extent_total",
			"CI gap observations whose copies are unknown, 1 for each counted ci_event_gaps row that names no copy extent (an age alarm, a replaced durable, a re-created stream), whoever wrote it"),
		gapUnproved: registry.NewCounter("envoy_dispatch_ci_intake_gap_unproved_total",
			"Jumps in the copy durable's stream sequences this process could not attribute, because the deliveries before them went to another holder or the durable passes over stored copies; each may hide lost copies the lane did not record yet"),
		unprovedOpen: newCIUnprovedOpen(registry),
		parked: registry.NewCounter("envoy_dispatch_ci_intake_parked_total",
			"CI-lane messages the CI intake parked, by kind and reason (undecodable, no_handler, poison, lock_conflict)"),
		applied: registry.NewCounter("envoy_dispatch_ci_intake_applied_total",
			"Messages applied by the CI intake, by kind"),
		replayed: registry.NewCounter("envoy_dispatch_ci_intake_replayed_total",
			"Replay messages (parked messages published again) the CI intake applied, by kind"),
		refused: registry.NewCounter("envoy_dispatch_ci_intake_refused_total",
			"CI messages acknowledged and refused by the intake, by reason (subject or duplicate)"),
		repairAnswers: cievents.RepairAnswers(registry),
	}
}

func ciBatchSize(n int) string {
	switch {
	case n <= 1:
		return "1"
	case n < 10:
		return "2-9"
	case n < 50:
		return "10-49"
	case n < ciFetchMax:
		return "50-99"
	default:
		return "100"
	}
}
