package delivery

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The CI intake's production timings (newCIIntakeTuning).
const (
	// ciFetchMax is how many messages one fetch takes, a batch (D6).
	ciFetchMax = 100
	// ciFetchWait is how long one fetch waits for a message before it returns empty: the most the
	// intake's own loop is away from its hold's loss and its stop, and the longest an idle intake
	// goes between two gap checks, which run after each fetch (D6).
	ciFetchWait = 5 * time.Second
	// ciRetryLaterDelay is the delay a message is handed back with when its handler answered
	// RetryLater, past MaxHeld held messages (D6).
	ciRetryLaterDelay = time.Minute
	// ciRepeatedDeliveries is the delivery count at which a message is applied alone, after its
	// batch, and parked poison on any error (D6).
	ciRepeatedDeliveries = 5
	// ciFailureBackoff is the first wait after a batch handed back whole, doubling to
	// ciFailureBackoffCap, so an outage of Postgres costs no tight loop of fetches.
	ciFailureBackoff    = time.Second
	ciFailureBackoffCap = 30 * time.Second
)

// ciIntakeTuning is what one CI intake times its work by, the logger it writes to, and the steps a
// test reaches into it at, as intakeTuning is for the delivery intakes: newCIIntakeTuning gives
// production's. Its durations and maxHeld are read once the intake runs, so a test sets them before
// it starts the intake; the hooks and the clock's offset are atomic.
type ciIntakeTuning struct {
	fetchWait, bindEvery                        time.Duration
	retryLaterDelay, failureBackoff, stopBudget time.Duration
	maxHeld                                     int
	log                                         *slog.Logger
	// offset is added to the wall clock where the intake reads now for the parked rows' due times
	// (cievents.Replayer), in nanoseconds: a test moves it to pass a backoff without waiting, and so
	// shows that no timer of the intake replays a row or checks the stream.
	offset atomic.Int64
	// beforeCommit, when set, runs in each batch's transaction once every message applied and
	// before the position's write and the commit; an error it answers fails the batch as a commit
	// that failed does, and a wait in it is a slow commit. Nil outside tests.
	beforeCommit atomic.Pointer[func() error]
	// beforeFetchRecord, when set, runs before each fetch's record of its messages as open
	// (recordCIFetch); an error it answers is the record's, as a write that failed. Nil outside tests.
	beforeFetchRecord atomic.Pointer[func() error]
	// afterFetch, when set, runs as each fetch returns, told the delivery's context, how many
	// messages the fetch brought and its error, before the intake reads whether the delivery has
	// ended: a wait in it holds the fetched batch. Nil outside tests.
	afterFetch atomic.Pointer[func(ctx context.Context, n int, err error)]
	// fetched, when set, runs after each fetch, told how many messages it brought, once the batch
	// and the replay that follows it are done. Nil outside tests.
	fetched atomic.Pointer[func(n int)]
	// watched, when set, runs after each gap and lag watch. Nil outside tests.
	watched atomic.Pointer[func()]
	// beforePublish, when set, runs before each replay message's publish; an error it answers is
	// the publish's, as a stream that does not acknowledge it. Nil outside tests.
	beforePublish atomic.Pointer[func() error]
	// beforeCreate, when set, runs before the bind's create of a missing durable; an error it
	// answers is the create's, as a server that refuses it. Nil outside tests.
	beforeCreate atomic.Pointer[func() error]
}

// newCIIntakeTuning is production's tuning, logging to the default logger as it is now.
func newCIIntakeTuning() *ciIntakeTuning {
	return &ciIntakeTuning{
		fetchWait: ciFetchWait, bindEvery: durableBindInterval,
		retryLaterDelay: ciRetryLaterDelay, failureBackoff: ciFailureBackoff, stopBudget: intakeStopBudget,
		maxHeld: cievents.MaxHeld, log: slog.Default(),
	}
}

// now is the wall clock moved by the tuning's offset.
func (t *ciIntakeTuning) now() time.Time { return time.Now().Add(time.Duration(t.offset.Load())) }

// ciIntakeMetrics are the CI intake's series (D6) on the server's registry.
type ciIntakeMetrics struct {
	applySeconds  *metrics.Histogram
	lag           *metrics.Gauge
	oldestPending *metrics.Gauge
	bound         *metrics.Gauge
	gapMessages   *metrics.Counter
	applied       *metrics.Counter
	parked        *metrics.Counter
	replayed      *metrics.Counter
	refused       *metrics.Counter
}

// ciApplyBuckets are the bounds, in seconds, of a batch's apply and commit.
var ciApplyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// registerCIIntakeMetrics adds the CI intake's series to registry: the apply time of each batch by
// its size class, the lag in messages and the oldest pending message's age, the gap counter, the
// parked counter by kind and reason, the refused counter by reason, the held messages, the replayed
// counter by kind, and the most RetryLater attempts of a waiting parked row by kind
// (cievents.Replayer.Attempts).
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
		gapMessages: registry.NewCounter("envoy_dispatch_ci_intake_gap_messages_total",
			"CI gaps, 1 for each ci_event_gaps row whoever wrote it, counted once, and 1 for each changed durable or re-created stream that extends an open row"),
		parked: registry.NewCounter("envoy_dispatch_ci_intake_parked_total",
			"CI-lane messages the CI intake parked, by kind and reason (undecodable, no_handler, poison)"),
		applied: registry.NewCounter("envoy_dispatch_ci_intake_applied_total",
			"Messages applied by the CI intake, by kind"),
		replayed: registry.NewCounter("envoy_dispatch_ci_intake_replayed_total",
			"Replay messages (parked messages published again) the CI intake applied, by kind"),
		refused: registry.NewCounter("envoy_dispatch_ci_intake_refused_total",
			"CI messages acknowledged and refused by the intake, by reason (subject or duplicate)"),
	}
}

// ciBatchSize is the size class a batch's apply time is counted under.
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
