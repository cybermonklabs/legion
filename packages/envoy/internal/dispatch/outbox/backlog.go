package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// UnsentMetric is the gauge of how many events the outbox still owes a destination of each kind,
// UnsentAgeMetric the gauge of the age, in seconds and their fraction, of the oldest of them as the
// read behind them started, and UnsentReadAtMetric the gauge of that start. The three come from one
// read and are absent together. UnsentReadFailuresMetric is the counter of the reads that answered
// nothing. The process that holds the publisher hold alone serves the gauges.
const (
	UnsentMetric             = "envoy_dispatch_outbox_unsent"
	UnsentAgeMetric          = "envoy_dispatch_outbox_unsent_age_seconds"
	UnsentReadAtMetric       = "envoy_dispatch_outbox_unsent_read_timestamp_seconds"
	UnsentReadFailuresMetric = "envoy_dispatch_outbox_unsent_read_failures_total"
)

const owedReadPage = 1000

var destinationKinds = []string{sendOwnerTopic, sendSession, sendTaskDependency, sendRoleForward, sendRoleKept, sendIntent}

type unsentKind struct {
	count int64
	since time.Time
}

func (k unsentKind) with(count int64, since time.Time) unsentKind {
	if k.count == 0 || since.Before(k.since) {
		k.since = since
	}
	k.count += count
	return k
}

var owedRowsSQL = `
	select '` + sendIntent + `', count(distinct coalesce(d.event_id::text, d.id::text)), min(d.created_at)
	from delivery_intents d where d.state = 'pending' and not ` + model.LaterReleaseIntentSQL("d") + `
	union all
	select '` + sendRoleKept + `', count(distinct event_id), min(received_at)
	from outbox_role_copy_expiries where settled_at is null
`

func (r *owedReader) kinds(ctx context.Context) (map[string]unsentKind, error) {
	r.counting = true
	kinds, err := r.eventKinds(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.addPendingKinds(ctx, kinds); err != nil {
		return nil, err
	}
	return kinds, nil
}

func (r *owedReader) eventKinds(ctx context.Context) (map[string]unsentKind, error) {
	kinds := map[string]unsentKind{}
	if err := r.each(ctx, owedReadPage, func(owed owedEvent) bool {
		var counted []string
		for _, to := range owed.destinations {
			if !slices.Contains(counted, to.Kind) {
				counted = append(counted, to.Kind)
				kinds[to.Kind] = kinds[to.Kind].with(1, owed.event.event.CreatedAt)
			}
		}
		return true
	}); err != nil {
		return nil, err
	}
	return kinds, nil
}

func (r *owedReader) addPendingKinds(ctx context.Context, kinds map[string]unsentKind) error {
	rows, err := r.tx.Query(ctx, owedRowsSQL)
	if err != nil {
		return fmt.Errorf("count the pending deliveries and expired role copies: %w", err)
	}
	var kind string
	var count int64
	var since *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&kind, &count, &since}, func() error {
		if since != nil {
			kinds[kind] = kinds[kind].with(count, *since)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("count the pending deliveries and expired role copies: %w", err)
	}
	return nil
}

type backlog struct {
	clock    clock.Clock
	budget   time.Duration
	failures *metrics.FixedCounter
	mu       sync.Mutex
	read     time.Time
	kinds    map[string]unsentKind
}

func newBacklog(c clock.Clock) *backlog {
	return &backlog{clock: c, budget: owedCountBudget}
}

func (b *backlog) register(registry *metrics.Registry, publishing func() bool) {
	b.failures = registry.NewFixedCounter(UnsentReadFailuresMetric,
		"Reads of "+UnsentMetric+" that failed, could not resolve an event's destinations or ran out of time. After one, "+UnsentMetric+", its ages and its timestamp have no sample until a read answers.")
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: UnsentMetric, Help: "Events the outbox still owes a destination, by the destination's kind: owner_topic, session, task_dependency, role_forward (a role's route, held or vacant), role_kept (a role's expired copy to keep again), delivery_intent (a delivery not yet settled) or other (an event whose destinations cannot all be named). An event counts once under each kind it owes, before its first try as after it. Served by the process that holds the publisher hold alone, with no sample when its last read failed or is older than 30 s."},
		{Name: UnsentAgeMetric, Help: "The age in seconds and their fraction, at " + UnsentReadAtMetric + ", of the oldest event " + UnsentMetric + " counts under each destination kind, 0 where it counts none."},
		{Name: UnsentReadAtMetric, Help: "The Unix time at which the read behind " + UnsentMetric + " and " + UnsentAgeMetric + " started: two scrapes with one value saw one read."},
	}, func() [][]metrics.GaugeSample {
		if !publishing() {
			return nil
		}
		return b.samples()
	})
}

func (b *backlog) samples() [][]metrics.GaugeSample {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.read.IsZero() || b.clock.Now().Sub(b.read) > oldestUnsentStale {
		return nil
	}
	counts, ages := []metrics.GaugeSample{}, []metrics.GaugeSample{}
	for _, name := range append([]string{metrics.Other}, destinationKinds...) {
		kind, labels := b.kinds[name], [][2]string{{"destination", name}}
		var age float64
		if kind.count > 0 {
			age = max(b.read.Sub(kind.since), 0).Seconds()
		}
		counts = append(counts, metrics.GaugeSample{Labels: labels, Value: kind.count})
		ages = append(ages, metrics.GaugeSample{Labels: labels, FloatValue: age})
	}
	return [][]metrics.GaugeSample{counts, ages, {{FloatValue: float64(b.read.UnixMilli()) / 1000}}}
}

func (b *backlog) set(at time.Time, kinds map[string]unsentKind) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.read, b.kinds = at, kinds
}

func (b *backlog) readAt(ctx context.Context, deps Deps, at time.Time) {
	var kinds map[string]unsentKind
	err := readOwed(ctx, deps, b.budget, func(ctx context.Context, reader *owedReader) error {
		var err error
		kinds, err = reader.kinds(ctx)
		return err
	})
	if err == nil {
		b.set(at, kinds)
		return
	}
	b.set(time.Time{}, nil)
	b.failures.Inc()
	if ctx.Err() == nil {
		slog.Warn("dispatch outbox: read the unsent events by destination", "error", err)
	}
}

func (b *backlog) readEvery(ctx context.Context, deps Deps) {
	defer b.set(time.Time{}, nil)
	for ctx.Err() == nil {
		b.readAt(ctx, deps, b.clock.Now())
		if b.clock.Sleep(ctx, owedCountRest) != nil {
			return
		}
	}
}
