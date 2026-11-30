package githubapp

import (
	"math"
	"math/bits"
	"time"
)

// GraphQLWait is the wait that follows a GraphQL query that took took, for a reader allowed budget
// of GitHub's 60 seconds of GraphQL processing time a minute for the whole App
// (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api):
// took × (60 s − budget) / budget, rounded down to the nanosecond, so the reader's queries take at
// most budget of any minute. Every reader of the App's GraphQL budget waits by it: the CI reconcile
// (cireconcile.GraphQLTimePerMinute) and the merge window reconcile
// (delivery.WindowGraphQLTimePerMinute). The product is taken in 128 bits, so no query overflows
// it, and a wait past the longest time.Duration is that longest one. A query that took no time,
// and a budget of the whole minute or more, waits nothing; a budget of zero or less is no budget,
// and waits the longest time.
func GraphQLWait(took, budget time.Duration) time.Duration {
	if took <= 0 || budget >= time.Minute {
		return 0
	}
	if budget <= 0 {
		return time.Duration(math.MaxInt64)
	}
	high, low := bits.Mul64(uint64(took), uint64(time.Minute-budget))
	if high >= uint64(budget) {
		return time.Duration(math.MaxInt64)
	}
	wait, _ := bits.Div64(high, low, uint64(budget))
	if wait > math.MaxInt64 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(wait)
}
