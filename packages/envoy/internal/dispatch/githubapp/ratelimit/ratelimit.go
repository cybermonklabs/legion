package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Cause = githubrate.Cause

type Store struct {
	pool  *store.Pool
	setBy string
}

type Option func(*Store)

func SetBy(name string) Option { return func(s *Store) { s.setBy = name } }

func New(pool *store.Pool, options ...Option) *Store {
	s := &Store{pool: pool, setBy: githubrate.ProcessName()}
	for _, option := range options {
		option(s)
	}
	return s
}

type Held struct {
	Key       string
	Kind      githubrate.ScopeKind
	ID        string
	Stops     githubrate.Stops
	StopsName string
}

func HoldOf(limit Limit, held Held, struck int) githubrate.Hold {
	return githubrate.Hold{
		HoldID: githubrate.HoldID(limit.Scope, limit.StartedAt), ScopeKind: held.Kind, ScopeID: held.ID,
		Stops: held.Stops, StopsName: held.StopsName, StartedAt: limit.StartedAt, Until: limit.Until,
		Cause: limit.Cause, Detail: detail(limit.Cause, struck),
	}
}

func detail(cause Cause, struck int) string {
	switch cause {
	case githubrate.CausePrimaryLimit:
		return "GitHub answered that no request is left until its limit resets"
	case githubrate.CauseSecondaryLimit:
		if struck > 1 {
			return fmt.Sprintf("GitHub answered with its secondary rate limit, %d times in a row", struck)
		}
		return "GitHub answered with its secondary rate limit"
	case githubrate.CauseBudgetFloor:
		return "the App's budget is under its floor until it resets"
	case githubrate.CauseOwnBackoff:
		if struck > 1 {
			return fmt.Sprintf("backing off after %d rate-limited answers in a row", struck)
		}
		return "backing off after a rate-limited answer"
	}
	return ""
}

func (s *Store) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	return s.pool.TakeGraphQLSlot(ctx, installation, bulk)
}

type Limit struct {
	Scope     string
	Until     time.Time
	Wait      time.Duration
	Strikes   int
	Cause     Cause
	StartedAt time.Time
	RESTOnly  bool
	updatedAt time.Time
	revision  int64
}

const columns = `scope, until, extract(epoch from until - now()), strikes, coalesce(cause, ''), started_at, updated_at, coalesce(revision, 0), ` + restOnly

const sharedEnd = `coalesce(shared_until, until)`

const restOnly = `until > ` + sharedEnd

const (
	sharedCause   = `case when ` + restOnly + ` then '` + string(githubrate.CauseSecondaryLimit) + `' else cause end`
	sharedStarted = `case when ` + restOnly + ` then shared_started_at else started_at end`
)

const sharedColumns = `scope, ` + sharedEnd + `, extract(epoch from ` + sharedEnd + ` - now()), strikes, coalesce(` + sharedCause + `, ''), ` +
	sharedStarted + `, updated_at, coalesce(revision, 0), false`

func scan(row pgx.Row) (Limit, error) {
	var limit Limit
	var seconds float64
	var started *time.Time
	err := row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &limit.Cause, &started, &limit.updatedAt, &limit.revision, &limit.RESTOnly)
	nanos := seconds * float64(time.Second)
	switch {
	case nanos >= math.MaxInt64:
		limit.Wait = math.MaxInt64
	case nanos <= math.MinInt64:
		limit.Wait = math.MinInt64
	default:
		limit.Wait = time.Duration(nanos)
	}
	if started != nil {
		limit.StartedAt = *started
	}
	return limit, err
}

func (s *Store) Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.InForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

func (s *Store) SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.SharedInForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

func (s *Store) InForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	return s.inForce(ctx, columns, `until`, scopes)
}

func (s *Store) SharedInForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	return s.inForce(ctx, sharedColumns, sharedEnd, scopes)
}

func (s *Store) inForce(ctx context.Context, columns, end string, scopes []string) (limit Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `
		select `+columns+` from github_rate_limits
		where scope = any($1) and `+end+` > now()
		order by `+end+` desc
		limit 1
	`, scopes))
	if errors.Is(err, pgx.ErrNoRows) {
		return Limit{}, false, nil
	}
	if err != nil {
		return Limit{}, false, fmt.Errorf("read the GitHub rate limit of %v: %w", scopes, err)
	}
	return limit, true, nil
}

func (s *Store) Get(ctx context.Context, scope string) (limit Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `select `+columns+` from github_rate_limits where scope = $1`, scope))
	if errors.Is(err, pgx.ErrNoRows) {
		return Limit{}, false, nil
	}
	if err != nil {
		return Limit{}, false, fmt.Errorf("read the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, true, nil
}

func setsEnd(newUntil string) string { return newUntil + ` >= l.until or l.cause is null` }

const (
	oldRESTOnly      = `l.until > coalesce(l.shared_until, l.until)`
	oldSharedEnd     = `coalesce(l.shared_until, l.until)`
	oldSharedCause   = `case when ` + oldRESTOnly + ` then '` + string(githubrate.CauseSecondaryLimit) + `' else l.cause end`
	oldSharedStarted = `case when ` + oldRESTOnly + ` then l.shared_started_at else l.started_at end`
)

func sharedStart(newEnd string) string {
	return `case when (` + newEnd + ` >= ` + oldSharedEnd + ` or (` + oldSharedCause + `) is null)
			and not (` + oldSharedEnd + ` > now() and (` + oldSharedCause + `) is not distinct from excluded.cause)
			then now() else coalesce(` + oldSharedStarted + `, now()) end`
}

func heldBy(newEnd string) string {
	start := sharedStart(newEnd)
	return `cause = case when ` + setsEnd(newEnd) + ` then excluded.cause else l.cause end,
		set_by = case when ` + setsEnd(newEnd) + ` then excluded.set_by else l.set_by end,
		started_at = case when ` + setsEnd(newEnd) + ` then ` + start + ` else coalesce(l.started_at, now()) end,
		shared_started_at = case when l.until > greatest(` + oldSharedEnd + `, ` + newEnd + `) then ` + start + ` end`
}

func heldByREST(newUntil string) string {
	return `cause = case when ` + setsEnd(newUntil) + ` then excluded.cause else l.cause end,
		set_by = case when ` + setsEnd(newUntil) + ` then excluded.set_by else l.set_by end,
		started_at = case when (` + setsEnd(newUntil) + `) and not (l.until > now() and l.cause is not distinct from excluded.cause)
			then now() else coalesce(l.started_at, now()) end,
		shared_started_at = case when greatest(l.until, ` + newUntil + `) > ` + oldSharedEnd + ` then ` + oldSharedStarted + ` end`
}

func (s *Store) Record(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	return s.record(ctx, scope, wait, cause, `
		insert into github_rate_limits as l (scope, until, shared_until_writes, updated_at, cause, set_by, started_at)
		values ($1, now() + make_interval(secs => $2), 1, now(), $3, $4, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = greatest(coalesce(l.shared_until, l.until), excluded.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			`+heldBy(`excluded.until`)+`,
			updated_at = now()
		returning `+sharedColumns)
}

func (s *Store) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	return s.record(ctx, scope, wait, cause, `
		insert into github_rate_limits as l (scope, until, shared_until, shared_until_writes, updated_at, cause, set_by, started_at)
		values ($1, now() + make_interval(secs => $2), now(), 1, now(), $3, $4, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = coalesce(l.shared_until, l.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			`+heldByREST(`excluded.until`)+`,
			updated_at = now()
		returning `+columns)
}

func (s *Store) record(ctx context.Context, scope string, wait time.Duration, cause Cause, statement string) (Limit, error) {
	ctx = store.WithoutRequestWriteCommit(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, statement, scope, wait.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

const StrikeReset = time.Hour

var strike = `
	insert into github_rate_limits as l (scope, until, shared_until_writes, strikes, struck_at, updated_at, cause, set_by, started_at)
	values ($1, now() + greatest(make_interval(secs => $2), interval '1 minute'), 1, 1, now(), now(), $4, $5, now())
	on conflict (scope) do update set
		strikes = case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 1 else l.strikes + 1 end,
		until = greatest(l.until, ` + strikeEnd + `),
		shared_until = greatest(coalesce(l.shared_until, l.until), ` + strikeEnd + `),
		shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
		` + heldBy(strikeEnd) + `,
		struck_at = now(),
		updated_at = now()
	returning ` + sharedColumns

const strikeEnd = `now() + greatest(make_interval(secs => $2),
			interval '1 minute' * power(2, case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 0 else least(l.strikes, 6) end))`

func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

func (s *Store) PreviewStrike(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Limit{}, fmt.Errorf("preview the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("preview the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

func (s *Store) Clear(ctx context.Context, limit Limit) error {
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where scope = $1 and coalesce(revision, 0) = $2`, limit.Scope, limit.revision); err != nil {
		return fmt.Errorf("clear the GitHub rate limit of %s: %w", limit.Scope, err)
	}
	return nil
}
