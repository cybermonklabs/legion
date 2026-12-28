// Package ratelimit is the GitHub rate limits every Dispatch process obeys together: one row of
// github_rate_limits (migration 0160) per scope, judged by the database's clock.
//
// GitHub budgets the App and each installation, not a process, and warns that requests sent while
// limited may get the integration banned. So a limit one process meets is recorded here, and every
// process reads it before it sends anything under that scope: githubapp.Client through the Limits
// it is given (Wait and Record; RecordRESTPrimary and SharedWait for a REST call's primary limit,
// which GitHub counts apart from GraphQL points; and Strike for a secondary limit, which GitHub
// shares between an installation's REST calls and its GraphQL queries), and the webhook redelivery
// sweep for its own doubling backoff (Strike, InForce, Get and Clear). The database's now() is the
// one clock both processes read, as embeddings_rate_limit's is (migration 0078), so they agree on
// when a limit ends whatever their hosts' clocks say.
//
// Each write says why the hold was set, which process set it and when it began: the row's
// cause (Cause: GitHub's primary limit, its secondary limit, the redelivery sweep's floor under
// the App's budget, or the sweep's own back-off), its set_by, the
// process (githubrate.ProcessName), and its started_at. A row holds two holds, the one a REST call
// waits for (until) and the one that holds every transport (shared_until). They are one hold but
// on a row a REST call's primary limit holds past the second (Limit.RESTOnly): the row's three then
// name the REST hold, and the hold of every transport is a secondary limit, the one limit that
// moves it on such a row, with its own start (shared_started_at). Each name their hold: a write
// that leaves an end already recorded later leaves them as they were, and a write that extends a
// live hold of the same cause keeps its start, so one continuous hold keeps one start whoever
// extends it. Record, RecordRESTPrimary and Strike return the hold they set or extended, and the
// writer that wrote it, and no other, hands it to its process's github_rate messages (HoldOf): a
// process that only reads a row reports nothing, and two processes that write one live row report
// one hold, since a hold's id is its scope and its start (githubrate.HoldID).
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

// Cause is why a hold was set, which every write records (githubrate.Cause): GitHub's primary
// limit (githubrate.CausePrimaryLimit), its secondary limit (CauseSecondaryLimit), the webhook
// redelivery sweep's floor under the App's budget (CauseBudgetFloor), or the sweep's own back-off
// after rate-limited answers in a row (CauseOwnBackoff).
type Cause = githubrate.Cause

// Store reads and writes github_rate_limits on a pool.
type Store struct {
	pool  *store.Pool
	setBy string
}

// Option configures a Store New builds.
type Option func(*Store)

// SetBy names the process a Store's writes record as the one that set each hold (set_by), in
// place of githubrate.ProcessName, for a test that runs two Dispatch processes in one binary.
func SetBy(name string) Option { return func(s *Store) { s.setBy = name } }

// New returns the store on pool, naming this process (githubrate.ProcessName) in each row it
// writes unless SetBy names another.
func New(pool *store.Pool, options ...Option) *Store {
	s := &Store{pool: pool, setBy: githubrate.ProcessName()}
	for _, option := range options {
		option(s)
	}
	return s
}

// Held is where a hold on one scope goes in the github_rate messages, and what it stops: the
// writer of the hold names it from the scope it wrote (githubapp.Client's heldScope, the redelivery
// sweep's own App).
type Held struct {
	Key       string
	Kind      githubrate.ScopeKind
	ID        string
	Stops     githubrate.Stops
	StopsName string
}

// HoldOf is the hold a write left in limit's row, as held names its scope, for the next
// github_rate message of held.Key (githubrate.Accumulator.AddHold), whatever has become of it by
// then, so a hold set and ended between two messages is in the second: its id is the row's scope
// and start, and it runs to the row's end, with its cause. struck is the run of strikes the write
// left (Limit.Strikes for a Strike), and zero for a Record.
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

// TakeGraphQLSlot acquires the installation's lane on the same pool all local clients share.
func (s *Store) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	return s.pool.TakeGraphQLSlot(ctx, installation, bulk)
}

// Limit is one scope's row as it was read or written.
type Limit struct {
	Scope string
	Until time.Time
	Wait  time.Duration
	// Strikes counts the limits Strike recorded with no Clear and no StrikeReset of quiet in
	// between: the run the doubling wait is taken from.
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

// Wait is how long the limit in force on scope has left, zero when none is, and when it was last
// recorded. It is the read githubapp.Client makes before every REST call it sends, and before
// every query on a GraphQL scope. recorded is the row's last write by any process, so it names one
// limit: time passing leaves it alone, while a limit recorded again (a new one, or one extended)
// changes it.
func (s *Store) Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.InForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

// SharedWait is Wait for a GraphQL query: SharedInForce's limit on scope.
func (s *Store) SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.SharedInForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

// InForce returns, of the limits in force on scopes, the one that ends last; found is false when
// none is.
func (s *Store) InForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	return s.inForce(ctx, columns, `until`, scopes)
}

// SharedInForce is InForce for a GraphQL query, which GitHub counts against a primary limit apart
// from the REST calls of the same token: it reads the end of the part of each hold that holds
// every transport (sharedEnd), which a REST primary limit (RecordRESTPrimary) does not move.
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

// Get returns scope's row whether or not its limit is still in force; found is false when scope
// has none.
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

// Record records that GitHub asked for wait before the next request under scope, from every
// transport, for cause. The limit ends at the later of now() plus wait and a limit already
// recorded: two processes meeting one limit moments apart never shorten it. It writes in a
// transaction of its own, as every write a keyed request makes is: a request whose GitHub call
// meets a limit is one, and the transaction's commit step marks that request's Idempotency-Key
// committed with the write. It returns the hold that holds every transport, the one it set or
// extended, with the write's cause, process and start where it sets that end (heldBy), whose hold
// its caller reports (HoldOf).
//
// Record, RecordRESTPrimary and Strike each add one to shared_until_writes. Migration
// 20261222194400's trigger makes a write that does not, one of an earlier release that knows
// nothing of the limit's kind, hold every transport for the whole hold.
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

// RecordRESTPrimary is Record for the primary limit of a REST call, which GitHub counts apart from
// GraphQL points: it holds the scope's REST calls (Wait) and leaves the part of the hold that holds
// every transport (SharedWait) where it was. It returns the REST hold, whose RESTOnly says whether
// it holds past that part.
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

// StrikeReset is how long a scope must go without a strike before its count starts again at one.
//
// The doubling is for a request that keeps failing on one secondary limit: GitHub asks a client
// that meets one to back off further each time, and the sweep's waits run one, two, four minutes
// and so on to a ceiling of 64. It is not a record of the scope's whole history. Without a reset
// the count only ever rose, since Clear is reached solely by a sweep that found GitHub willing
// again within the one pass that was already backing off, so a scope struck six times over a
// month met its next limit, unrelated to any of them, with a 64-minute wait: an hour of webhook
// redeliveries not made because of a limit six weeks old. After an hour with no strike,
// the next strike starts at one minute again without shortening any hold GitHub named.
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

// Strike records a limit GitHub answered with under scope, for cause, whose wait doubles with
// every limit met before a Clear or before StrikeReset of quiet, as GitHub asks of a request that
// keeps failing on a secondary limit. It returns the row it wrote, with the end that holds every
// transport, whose hold its caller reports (HoldOf, with the row's Strikes).
func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration, cause Cause) (Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.setBy))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// PreviewStrike returns the row Strike would write, and writes nothing: Strike's own statement in
// a transaction it rolls back, so the two never differ.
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

// Clear deletes limit's row only if nothing has written it since it was read: a limit another
// process recorded meanwhile stands. It matches the row's revision, which every write of any
// release moves, and not updated_at, which two writes can share.
func (s *Store) Clear(ctx context.Context, limit Limit) error {
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where scope = $1 and coalesce(revision, 0) = $2`, limit.Scope, limit.revision); err != nil {
		return fmt.Errorf("clear the GitHub rate limit of %s: %w", limit.Scope, err)
	}
	return nil
}
