package store

import (
	"cmp"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/metrics"
)

// PoolAcquireMetric is the histogram of every wait for a connection of a Dispatch pool, by the name
// the pool's connection gauges carry (Pool.Stats, and registry for the process registry's pool).
const PoolAcquireMetric = "envoy_dispatch_db_pool_acquire_seconds"

// WithAcquireWaits registers PoolAcquireMetric in registry and observes in it each acquire from the
// store's pools, those opened later and one opened from Pool.ConfigNamed included.
func WithAcquireWaits(registry *metrics.Registry) OpenOption {
	waits := registry.NewHistogram(PoolAcquireMetric,
		"Time a caller waited for a connection of each Postgres pool, from the start of its acquire to the connection or the error, by pool. A new connection's dial counts.",
		metrics.LimitBuckets)
	return func(options *openOptions) { options.acquireWaits = waits }
}

var poolLabels = map[string]string{
	poolTable[sharedPool].Name:                "requests",
	requestPoolName:                           "requests",
	poolTable[documentChecksPool].Name:        "document-checks",
	poolTable[roomAppendsPool].Name:           "room-appends",
	listenerPoolName:                          "listen",
	poolTable[leasesPool].Name:                "leases",
	poolTable[horizonPool].Name:               "horizon",
	poolTable[eventWakesPool].Name:            "event-wakes",
	poolTable[relayPool].Name:                 "relay",
	poolTable[textTreesPool].Name:             "text-trees",
	poolTable[indexBuildsPool].Name:           "index-builds",
	poolTable[githubGraphQLBulkPool].Name:     "github-graphql-bulk",
	poolTable[githubGraphQLTargetedPool].Name: "github-graphql-targeted",
}

func poolLabel(pool string, besideRequests bool) string {
	if besideRequests && pool == poolTable[sharedPool].Name {
		return "system"
	}
	return cmp.Or(poolLabels[pool], pool)
}

type poolTracing struct {
	base   pgx.QueryTracer
	waits  *metrics.Histogram
	shared *atomic.Pointer[metrics.HistogramSeries]
}

func (t *poolTracing) series(pool string, besideRequests bool) *metrics.HistogramSeries {
	return t.waits.Series([2]string{"pool", poolLabel(pool, besideRequests)})
}

func (t *poolTracing) named(pool string) pgx.QueryTracer {
	timer := requestTimer{}
	if t.waits != nil {
		timer.waits = &atomic.Pointer[metrics.HistogramSeries]{}
		timer.waits.Store(t.series(pool, false))
		if pool == poolTable[sharedPool].Name {
			t.shared = timer.waits
		}
	}
	return multitracer.New(withFailedPreparationCleanup(withArgumentRelease(withRequestTime(t.base, timer))), searchWriteStamps{})
}

func (t *poolTracing) openedRequests() {
	if t.shared != nil {
		t.shared.Store(t.series(poolTable[sharedPool].Name, true))
	}
}
