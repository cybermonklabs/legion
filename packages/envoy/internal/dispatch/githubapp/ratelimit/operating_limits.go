package ratelimit

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("2 * GraphQLLanePoolSize", 2*GraphQLLanePoolSize, "Combined number of Postgres connections reserved for GitHub GraphQL slots. Bulk and targeted reads have separate pools of equal size."),
)
