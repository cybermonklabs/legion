package ratelimit

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CallerBudget is one caller kind's budget of GitHub REST calls on each installation: one row of
// github_caller_budgets per installation scope, judged by the database's clock, so every process
// spends from the one budget GitHub's own limit is shared by.
//
// It is a token bucket. It holds at most burst calls, a tenth of perHour, and refills at perHour
// less burst an hour, so any sixty minutes hold at most perHour calls: the burst taken at their
// start and the hour's refill.
type CallerBudget struct {
	pool          *store.Pool
	caller        string
	burst, refill float64
}

// NewCallerBudget is caller's budget of perHour REST calls in any sixty minutes on each
// installation, kept on pool.
func NewCallerBudget(pool *store.Pool, caller string, perHour int) *CallerBudget {
	burst := max(perHour/10, 1)
	return &CallerBudget{pool: pool, caller: caller, burst: float64(burst), refill: float64(perHour-burst) / 3600}
}

// takeCall refills scope's bucket for the seconds since its last write, up to the burst, and
// spends one call where the refilled bucket holds one, or always where $5 says the call is a
// write, which may leave the bucket below zero. A row it writes for the first time starts full. It
// answers no row where a read finds less than one call. The time since the last write is never
// less than zero: a statement that started before another's write, and waited on its row lock,
// refills nothing.
const takeCall = `
	insert into github_caller_budgets as b (caller, scope, calls, at)
	values ($1, $2, $3::float8 - 1, statement_timestamp())
	on conflict (caller, scope) do update
	set calls = least($3::float8, b.calls + $4::float8 * greatest(0, extract(epoch from statement_timestamp() - b.at)::float8)) - 1,
		at = greatest(b.at, statement_timestamp())
	where $5::boolean
		or least($3::float8, b.calls + $4::float8 * greatest(0, extract(epoch from statement_timestamp() - b.at)::float8)) >= 1
	returning calls`

// Take spends one call of the budget on scope. A read answers false when the budget holds none; a
// write always spends one, past an empty budget too, and answers true.
func (b *CallerBudget) Take(ctx context.Context, scope string, write bool) (bool, error) {
	var left float64
	err := b.pool.QueryRow(ctx, takeCall, b.caller, scope, b.burst, b.refill, false && write).Scan(&left)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
