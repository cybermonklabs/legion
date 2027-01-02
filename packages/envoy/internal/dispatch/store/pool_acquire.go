package store

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	requestPoolName:                           "request-role",
	poolTable[sharedPool].Name:                "requests",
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

var sharedPartOf = map[string]accesslog.PoolPart{
	requestPoolName:            accesslog.RequestPart,
	poolTable[sharedPool].Name: accesslog.SystemPart,
}

type poolTracing struct {
	base  pgx.QueryTracer
	waits *metrics.Histogram
}

func (t poolTracing) named(pool string) pgx.QueryTracer {
	timer := requestTimer{part: sharedPartOf[pool]}
	if t.waits != nil {
		label, renamed := poolLabels[pool]
		if !renamed {
			label = pool
		}
		timer.waits = t.waits.Series([2]string{"pool", label})
		t.waits.Declare([2]string{"pool", label})
	}
	return multitracer.New(withFailedPreparationCleanup(withArgumentRelease(withRequestTime(t.base, timer))), searchWriteStamps{})
}
