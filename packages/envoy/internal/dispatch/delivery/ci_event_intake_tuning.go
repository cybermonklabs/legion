package delivery

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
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
	lag           *ciLag
	oldestPending *metrics.Gauge
	bound         *metrics.Gauge
	gapMessages   *metrics.Counter
	applied       *metrics.Counter
	parked        *metrics.Counter
	replayed      *metrics.Counter
	refused       *metrics.Counter
	repairAnswers *metrics.Counter
}

type ciLag struct {
	messages atomic.Int64
	counting atomic.Bool
}

func (l *ciLag) set(consumer bus.CIConsumerState) {
	l.counting.Store(consumer.Counting)
	l.messages.Store(int64(consumer.NumPending))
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
	lag := &ciLag{}
	registry.NewOptionalGaugeFunc("envoy_dispatch_ci_intake_lag_messages",
		"CI-lane messages the dispatch-ci durable has not delivered yet (its num_pending); no value while the server still counts them",
		func() (int64, bool) { return lag.messages.Load(), !lag.counting.Load() })
	return &ciIntakeMetrics{
		lag: lag,
		applySeconds: registry.NewHistogram("envoy_dispatch_ci_intake_apply_seconds",
			"Seconds one batch of CI-lane messages took to apply and commit, by the batch's size", ciApplyBuckets),
		oldestPending: registry.NewGauge("envoy_dispatch_ci_intake_oldest_pending_seconds",
			"Age in seconds of the oldest uncommitted CI message; 0 while the intake is quiet"),
		bound: registry.NewGauge("envoy_dispatch_ci_intake_bound",
			"1 while this process holds the CI intake's hold and is bound to its durable dispatch-ci, else 0"),
		gapMessages: registry.NewCounter("envoy_dispatch_ci_intake_gap_messages_total",
			"CI gaps, 1 for each ci_event_gaps row whoever wrote it, counted once, and 1 for each changed durable or re-created stream that extends an open row"),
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
