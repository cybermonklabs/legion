// Package lanestest gives a test the GitHub GraphQL lanes of one process (Lanes) and the rate-limit
// ledger that takes its slots through them (Limits). It is a package of its own because it imports
// ratelimit, whose own tests import ratelimittest.
package lanestest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Lanes are the GitHub GraphQL lanes of one process of a test, beside pool at production's sizes
// (ratelimit.NewGraphQLLanes), which the test's cleanup closes: each Store that process's GitHub
// clients obey takes its slots through them (ratelimit.New), as a server's do.
func Lanes(t testing.TB, pool *store.Pool) *ratelimit.GraphQLLanes {
	t.Helper()
	lanes := ratelimit.NewGraphQLLanes(pool, store.Budget{})
	t.Cleanup(lanes.Close)
	return lanes
}

// Limits is the rate-limit ledger of one process of a test on pool (ratelimit.New), which takes its
// GitHub GraphQL slots through that process's lanes beside the same pool (Lanes).
func Limits(t testing.TB, pool *store.Pool) *ratelimit.Store {
	t.Helper()
	return ratelimit.New(pool, Lanes(t, pool))
}
