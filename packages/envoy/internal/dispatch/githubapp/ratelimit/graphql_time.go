package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// GraphQLBudget is how much response time Dispatch reserves for an App's GraphQL queries during
// GraphQLWindow. Dispatch applies GitHub's documented 60-second GraphQL CPU limit per App and
// leaves 10 seconds for differences between GitHub's processing time and measured response time.
// https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#secondary-rate-limits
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

// A stopped reader leaves its place only until one second after its next scheduled retry.
const graphQLWaitGrace = time.Second

// TakeGraphQLTime either reserves room for a query (wait is zero) or returns the reader's place
// in line and when to retry (wait is positive). Pass zero for a new query and the returned id
// when retrying. Only the oldest live waiter can reserve room. An unclaimed place expires after
// the next retry plus graphQLWaitGrace. Cancellation can release it sooner (CancelGraphQLWait).
//
// A sent query counts in the trailing GraphQLWindow. One in flight counts at GraphQLQueryMost
// until SettleGraphQLTime records its own time. The lock orders takes for this scope across
// processes. Read committed lets a take see what the previous holder committed.
func (s *Store) TakeGraphQLTime(ctx context.Context, scope string, now time.Time, ticket int64) (id int64, wait time.Duration, err error) {
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('github_graphql_time:' || $1, 0))`, scope); err != nil {
			return err
		}
		var first int64
		var expires time.Time
		read := tx.QueryRow(ctx, `with pruned as (
			delete from github_graphql_time where scope = $1
				and ((waiting_until is null and sent_at <= $2) or waiting_until <= $3)
		) select id, waiting_until from github_graphql_time
			where scope = $1 and waiting_until > $3 order by id limit 1`, scope, now.Add(-GraphQLWindow), now)
		if err := read.Scan(&first, &expires); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if first != 0 && first != ticket {
			wait = min(graphQLWaitLeast, expires.Sub(now))
		} else {
			var err error
			wait, err = graphQLBudgetWait(ctx, tx, scope, now)
			if err != nil {
				return err
			}
		}
		if wait > 0 {
			until := now.Add(wait + graphQLWaitGrace)
			if ticket != 0 {
				err := tx.QueryRow(ctx, `update github_graphql_time set waiting_until = $1
					where id = $2 and scope = $3 and waiting_until is not null returning id`, until, ticket, scope).Scan(&id)
				if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			return tx.QueryRow(ctx, `insert into github_graphql_time (scope, sent_at, waiting_until)
				values ($1, $2, $3) returning id`, scope, now, until).Scan(&id)
		}
		if first != 0 {
			return tx.QueryRow(ctx, `update github_graphql_time set sent_at = $1, waiting_until = null
				where id = $2 returning id`, now, first).Scan(&id)
		}
		return tx.QueryRow(ctx, `insert into github_graphql_time (scope, sent_at) values ($1, $2) returning id`, scope, now).Scan(&id)
	})
	if err != nil {
		return 0, 0, fmt.Errorf("take GitHub GraphQL time under %s: %w", scope, err)
	}
	return id, wait, nil
}

// graphQLBudgetWait computes when the first reader can retry: when enough sent queries leave the
// window, or when the oldest in-flight query could have settled, whichever is sooner.
func graphQLBudgetWait(ctx context.Context, tx pgx.Tx, scope string, now time.Time) (time.Duration, error) {
	rows, err := tx.Query(ctx, `select sent_at, coalesce(took, $2), took is null from github_graphql_time
		where scope = $1 and waiting_until is null order by sent_at, id`, scope, GraphQLQueryMost)
	if err != nil {
		return 0, err
	}
	type sent struct {
		at   time.Time
		took time.Duration
	}
	var window []sent
	var spent time.Duration
	var oldestInFlight time.Time
	var inFlightCount int
	var at time.Time
	var took time.Duration
	var inFlight bool
	if _, err := pgx.ForEachRow(rows, []any{&at, &took, &inFlight}, func() error {
		window = append(window, sent{at, took})
		spent += took
		if inFlight {
			inFlightCount++
			if oldestInFlight.IsZero() {
				oldestInFlight = at
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if spent+GraphQLQueryMost <= GraphQLBudget {
		return 0, nil
	}
	// When one query's settlement can free room, check sooner. The next reader has the turn,
	// so sleeping to the full in-flight bound here can leave available room idle.
	oneSettlementCanFreeRoom := inFlightCount == 1 && spent < GraphQLBudget
	var wait time.Duration
	for _, q := range window {
		spent -= q.took
		wait = max(q.at.Add(GraphQLWindow).Sub(now), time.Nanosecond)
		if spent+GraphQLQueryMost <= GraphQLBudget {
			break
		}
	}
	if !oldestInFlight.IsZero() {
		retry := max(oldestInFlight.Add(GraphQLQueryMost).Sub(now), graphQLWaitLeast)
		if oneSettlementCanFreeRoom {
			retry = graphQLWaitLeast
		}
		wait = min(wait, retry)
	}
	return wait, nil
}

// CancelGraphQLWait releases a waiting reader's place. It cannot release a sent query.
func (s *Store) CancelGraphQLWait(ctx context.Context, id int64) error {
	if _, err := s.pool.Exec(ctx, `delete from github_graphql_time where id = $1 and waiting_until is not null`, id); err != nil {
		return fmt.Errorf("cancel GitHub GraphQL wait %d: %w", id, err)
	}
	return nil
}

// SettleGraphQLTime records took, the time GitHub took to answer the query TakeGraphQLTime
// answered id for, which until then is in flight and counted at GraphQLQueryMost.
func (s *Store) SettleGraphQLTime(ctx context.Context, id int64, took time.Duration) error {
	if _, err := s.pool.Exec(ctx, `update github_graphql_time set took = $2 where id = $1 and waiting_until is null`, id, took); err != nil {
		return fmt.Errorf("settle GitHub GraphQL time of query %d: %w", id, err)
	}
	return nil
}
