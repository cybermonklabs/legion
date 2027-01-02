//go:build testhooks

package delivery

import "context"

// withFactsClock makes recordRepositoryNames, under ctx, read the database's time and the time a
// read of GitHub has taken from clock rather than from the database and Go's monotonic clock. Only
// a test gives one, to run the process's wall clock ahead of or behind the database's.
func withFactsClock(ctx context.Context, clock repositoryFactsClock) context.Context {
	return context.WithValue(ctx, factsClockKey{}, clock)
}
