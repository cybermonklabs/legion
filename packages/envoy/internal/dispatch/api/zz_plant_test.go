//go:build testhooks

package api

// SCRATCH PLANTS FOR INFRA-9347 tour-setup. NOT FOR MERGE.

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var plantedWrite, plantedReplay atomic.Bool

func plantedNone() bool { return false }

func plantedCode(refusal tourRefusal) apicode.Code {
	if refusal.Name == "a name that is no chunk's map" {
		return apicode.InvalidQuery
	}
	switch refusal.Name {
	case "a variant without its experiment", "a key that is no project key", "If-Match: *":
		return apicode.IssueNotFound
	}
	return refusal.Code
}

var plantedEmptyWrite atomic.Bool

func plantedEmptyTableWrite(t *testing.T, tour *routeTour) {
	var size int64
	if err := tour.database.Pool.QueryRow(t.Context(), `select pg_relation_size('public.event_horizon'::regclass)`).Scan(&size); err != nil {
		t.Fatalf("P8 plant: %v", err)
	}
	t.Logf("P8 plant: event_horizon holds %d bytes before the planted row", size)
	if _, err := tour.database.Pool.Exec(t.Context(), `insert into event_horizon (id, safe, safe_at) values (1, 0, now())`); err != nil {
		t.Fatalf("P8 plant: %v", err)
	}
}

func plantedSettle(t *testing.T) time.Duration {
	if t.Name() == "TestV2RouteTourPart1/undeclared-members" {
		return time.Hour
	}
	return 0
}
