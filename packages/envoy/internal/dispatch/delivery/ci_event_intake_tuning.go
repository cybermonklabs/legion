package delivery

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	ciFetchMax           = 400
	ciFetchWait          = 5 * time.Second
	ciRetryLaterDelay    = time.Minute
	ciRepeatedDeliveries = 5
	ciConflictParkAge    = time.Hour
	ciFailureBackoff     = time.Second
	ciFailureBackoffCap  = 30 * time.Second
	ciReplayRetryPause   = 30 * time.Second
)

type ciIntakeTuning struct {
	ciIntakeHooks

	fetchWait, bindEvery            time.Duration
	retryLaterDelay, failureBackoff time.Duration
	replayRetryPause                time.Duration
	log                             *slog.Logger
}

func newCIIntakeTuning() *ciIntakeTuning {
	return &ciIntakeTuning{
		fetchWait: ciFetchWait, bindEvery: durableBindInterval,
		retryLaterDelay: ciRetryLaterDelay, failureBackoff: ciFailureBackoff,
		replayRetryPause: ciReplayRetryPause, log: slog.Default(),
	}
}

func (t *ciIntakeTuning) now() time.Time { return t.afterClockRead(time.Now()) }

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
	oneByOne      *metrics.Counter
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

func registerCIIntakeMetrics(registry *metrics.Registry, attempts func() map[string]int) *ciIntakeMetrics {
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
		oneByOne: registry.NewCounter("envoy_dispatch_ci_intake_one_by_one_batches_total",
			"Batches of CI-lane messages that went back to their savepoint, by reason (refused or overtaken). A batch of up to 100 messages is then applied one message at a time, and a larger one in pieces of 100"),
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
	case n < 100:
		return "50-99"
	case n == 100:
		return "100"
	case n < ciFetchMax:
		return "101-399"
	default:
		return "400"
	}
}
