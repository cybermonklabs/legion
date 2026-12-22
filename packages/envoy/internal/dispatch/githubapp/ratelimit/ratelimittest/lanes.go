package ratelimittest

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
