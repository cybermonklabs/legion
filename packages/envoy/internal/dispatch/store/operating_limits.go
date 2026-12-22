package store

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("SharedPoolSize", SharedPoolSize, "Maximum number of connections one Dispatch process opens in the shared Postgres pool that serves requests."),
	oplimit.Count("2 * githubGraphQLLanePoolSize", 2*githubGraphQLLanePoolSize, "Combined number of Postgres connections reserved for GitHub GraphQL slots. Bulk and targeted reads have separate pools of equal size."),
)
