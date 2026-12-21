package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// GraphQLBudget is the GraphQL processing time every Dispatch process's queries under one App may
// take together in any GraphQLWindow: 50 s of the 60 s of CPU time a minute that GitHub's secondary
// limit allows an App's GraphQL queries
// (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#secondary-rate-limits),
// which Dispatch estimates by each query's response time. The 10 s left absorb the difference
// between that estimate and what GitHub counts.
const GraphQLBudget = 50 * time.Second

// GraphQLWindow is the trailing window GraphQLBudget is counted over.
const GraphQLWindow = time.Minute

// GraphQLQueryMost is the most GraphQL processing time one query can take: GitHub ends a query
// after ten seconds of processing
// (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#timeouts).
// A query in flight, recorded with no time of its own, is counted at it until SettleGraphQLTime
// records its own time, so the queries in flight together never take the budget past its end,
// however long each takes.
const GraphQLQueryMost = 10 * time.Second

// graphQLWaitLeast is the wait of a reader refused behind a query in flight that has had
// GraphQLQueryMost and is still not settled, as one whose process stopped before it recorded its
// time: short, so a late settle frees the room soon, and still a wait, so the reader sends nothing
// before it takes again.
const graphQLWaitLeast = time.Second

// TakeGraphQLTime takes room under scope, an App's, for one query sent at now: the queries
// recorded under scope in the GraphQLWindow before now, those still in flight among them, took
// together at most GraphQLBudget less GraphQLQueryMost, which the new query is taken to take until
// SettleGraphQLTime records its own time. Then it records the query as sent at now and in flight,
// and answers its id and no wait. Else it records nothing and answers the wait until enough of those
// queries leave the window or, where one is in flight, until the oldest one in flight can have
// settled, whichever is sooner: a query in flight usually settles far below GraphQLQueryMost, and
// the room it frees then is room the reader would otherwise sleep through. One advisory lock a
// scope makes every process's reads and records of a scope one at a time, so two readers never take
// the same room. Moments are the caller's clock's, which every process reads the same within the
// error of its host's clock, far below the window.
func (s *Store) TakeGraphQLTime(ctx context.Context, scope string, now time.Time) (id int64, wait time.Duration, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('github_graphql_time:' || $1, 0))`, scope); err != nil {
			return err
		}
		since := now.Add(-GraphQLWindow)
		if _, err := tx.Exec(ctx, `delete from github_graphql_time where scope = $1 and sent_at <= $2`, scope, since); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select sent_at, coalesce(took, $2), took is null from github_graphql_time where scope = $1 order by sent_at, id`,
			scope, GraphQLQueryMost)
		if err != nil {
			return err
		}
		type sent struct {
			at   time.Time
			took time.Duration
		}
		var window []sent
		var spent time.Duration
		var oldestInFlight time.Time
		var at time.Time
		var took time.Duration
		var inFlight bool
		if _, err := pgx.ForEachRow(rows, []any{&at, &took, &inFlight}, func() error {
			window = append(window, sent{at, took})
			spent += took
			if inFlight && oldestInFlight.IsZero() {
				oldestInFlight = at
			}
			return nil
		}); err != nil {
			return err
		}
		if spent+GraphQLQueryMost <= GraphQLBudget {
			return tx.QueryRow(ctx, `insert into github_graphql_time (scope, sent_at) values ($1, $2) returning id`, scope, now).Scan(&id)
		}
		// The oldest queries leave the window first; the wait ends when enough of them have left,
		// at the latest when the last has.
		for _, q := range window {
			spent -= q.took
			wait = max(q.at.Add(GraphQLWindow).Sub(now), time.Nanosecond)
			if spent+GraphQLQueryMost <= GraphQLBudget {
				break
			}
		}
		if !oldestInFlight.IsZero() {
			wait = min(wait, max(oldestInFlight.Add(GraphQLQueryMost).Sub(now), graphQLWaitLeast))
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("take GitHub GraphQL time under %s: %w", scope, err)
	}
	return id, wait, nil
}

// SettleGraphQLTime records took, the time GitHub took to answer the query TakeGraphQLTime
// answered id for, which until then is in flight and counted at GraphQLQueryMost.
func (s *Store) SettleGraphQLTime(ctx context.Context, id int64, took time.Duration) error {
	if _, err := s.pool.Exec(ctx, `update github_graphql_time set took = $2 where id = $1`, id, took); err != nil {
		return fmt.Errorf("settle GitHub GraphQL time of query %d: %w", id, err)
	}
	return nil
}
