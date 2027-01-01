// Package ratelimit is the GitHub rate limits every Dispatch process obeys together: one row of
// github_rate_limits (migration 0160) per scope, judged by the database's clock.
//
// GitHub budgets the App and each installation, not a process, and warns that requests sent while
// limited may get the integration banned. So a limit one process meets is recorded here, and every
// process reads it before it sends anything under that scope: githubapp.Client through the Limits
// it is given. RecordRESTPrimary holds REST alone; Record and Strike can hold both REST and
// GraphQL. Carry transfers the listener's webhook sweep hold.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store reads and writes github_rate_limits on a pool. SetBy is the process each row it writes names
// as the one that set its hold (set_by), githubrate.ProcessName from New.
type Store struct {
	SetBy string
	pool  *store.Pool
}

// New returns the store on pool, naming this process (githubrate.ProcessName) in each row it writes.
func New(pool *store.Pool) *Store {
	return &Store{SetBy: githubrate.ProcessName(), pool: pool}
}

// TakeGraphQLSlot acquires the installation's lane on the same pool all local clients share.
func (s *Store) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	return s.pool.TakeGraphQLSlot(ctx, installation, bulk)
}

// Cause, Limit and Held are the limit values package limitstate shares with the Envoy listener,
// which links no store.
type (
	Cause = githubrate.Cause
	Limit = limitstate.Limit
	Held  = limitstate.Held
)

type Row struct {
	limitstate.Limit
	revision int64
}

const columns = `scope, until, extract(epoch from until - now()), strikes, struck_at, updated_at, coalesce(cause, ''), started_at, ` + restOnly
const revisionColumn = `, coalesce(revision, 0)`

const sharedEnd = `coalesce(shared_until, until)`
const restOnly = `until > ` + sharedEnd

const (
	sharedCause   = `case when ` + restOnly + ` then '` + string(githubrate.CauseSecondaryLimit) + `' else cause end`
	sharedStarted = `case when ` + restOnly + ` then shared_started_at else started_at end`
	sharedColumns = `scope, ` + sharedEnd + `, extract(epoch from ` + sharedEnd + ` - now()), strikes, struck_at, updated_at, coalesce(` + sharedCause + `, ''), ` + sharedStarted + `, false`
)

func scan(row pgx.Row, revision *int64) (limitstate.Limit, error) {
	var limit limitstate.Limit
	var seconds float64
	var recorded time.Time
	var struckAt, startedAt *time.Time
	var err error
	if revision == nil {
		err = row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &struckAt, &recorded, &limit.Cause, &startedAt, &limit.RESTOnly)
	} else {
		err = row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &struckAt, &recorded, &limit.Cause, &startedAt, &limit.RESTOnly, revision)
	}
	if struckAt != nil {
		limit.StruckAt = *struckAt
	}
	if startedAt != nil {
		limit.StartedAt = *startedAt
	}
	limit.Wait = waitDuration(seconds)
	limit.SetRecorded(recorded)
	return limit, err
}

func waitDuration(seconds float64) time.Duration {
	nanos := seconds * float64(time.Second)
	switch {
	case nanos >= math.MaxInt64:
		return math.MaxInt64
	case nanos <= math.MinInt64:
		return math.MinInt64
	default:
		return time.Duration(nanos)
	}
}

// Wait returns the time left on the active hold for scope, zero if none, and when the row was
// last written. Time passing leaves that identity alone; recording a limit changes it.
func (s *Store) Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.InForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.Recorded(), nil
}

// SharedWait is Wait for a GraphQL query: SharedInForce's limit on scope.
func (s *Store) SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.SharedInForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.Recorded(), nil
}

// WaitEnd is Wait for one scope that also answers the end of scope's hold on the database's clock,
// end: while the hold holds, and once it has passed for as long as it ended less than within ago,
// judged on the database's clock in the same read; zero where the hold ended longer ago than that,
// or scope has no row. So a reader learns that a hold ended lately, as well as that one holds, from
// one read. wait and recorded are Wait's while the hold holds; for a hold that ended within, wait
// is how long ago it ended on the database's clock, as a negative wait, and recorded is zero.
func (s *Store) WaitEnd(ctx context.Context, scope string, within time.Duration) (wait time.Duration, recorded, end time.Time, err error) {
	var seconds float64
	var lately bool
	err = s.pool.QueryRow(ctx, `
		select until, extract(epoch from until - now()), updated_at, until > now() - make_interval(secs => $2)
		from github_rate_limits where scope = $1
	`, scope, within.Seconds()).Scan(&end, &seconds, &recorded, &lately)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, time.Time{}, fmt.Errorf("read the GitHub rate limit of %s: %w", scope, err)
	}
	if wait = waitDuration(seconds); wait <= 0 {
		if !lately {
			return 0, time.Time{}, time.Time{}, nil
		}
		return wait, time.Time{}, end, nil
	}
	return wait, recorded, end, nil
}

// InForce returns, of the limits in force on scopes, the one that ends last; found is false when
// none is.
func (s *Store) InForce(ctx context.Context, scopes ...string) (limit limitstate.Limit, found bool, err error) {
	return s.inForce(ctx, columns, `until`, scopes)
}

// SharedInForce is InForce for a GraphQL query, which GitHub counts against a primary limit apart
// from the REST calls of the same token: it reads the end of the part of each hold that holds
// every transport (sharedEnd), which a REST primary limit (RecordRESTPrimary) does not move.
func (s *Store) SharedInForce(ctx context.Context, scopes ...string) (limit limitstate.Limit, found bool, err error) {
	return s.inForce(ctx, sharedColumns, sharedEnd, scopes)
}

func (s *Store) inForce(ctx context.Context, columns, end string, scopes []string) (limit limitstate.Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `
		select `+columns+` from github_rate_limits
		where scope = any($1) and `+end+` > now()
		order by `+end+` desc
		limit 1
	`, scopes), nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return limitstate.Limit{}, false, nil
	}
	if err != nil {
		return limitstate.Limit{}, false, fmt.Errorf("read the GitHub rate limit of %v: %w", scopes, err)
	}
	return limit, true, nil
}

// Get returns scope's raw row whether or not its limit is still in force; found is false when
// scope has none. Its receipt includes the revision that Clear compares.
func (s *Store) Get(ctx context.Context, scope string) (row Row, found bool, err error) {
	row.Limit, err = scan(s.pool.QueryRow(ctx, `select `+columns+revisionColumn+` from github_rate_limits where scope = $1`, scope), &row.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, fmt.Errorf("read the GitHub rate limit of %s: %w", scope, err)
	}
	return row, true, nil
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
// transaction of its own that takes none of the checks and commit steps of the request whose GitHub
// call met the limit, but the Legion fence's: that request can still be refused and store nothing,
// and its Idempotency-Key must then stay free for a repeat. It returns the hold that holds every
// transport, the one it set or extended, with the write's cause, process and start where it sets
// that end (heldBy), whose hold its caller reports (HoldOf).
//
// Record, RecordRESTPrimary and Strike each add one to shared_until_writes. Migration
// 20261222194400's trigger makes a write that does not, one of an earlier release that knows
// nothing of the limit's kind, hold every transport for the whole hold.
func (s *Store) Record(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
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

func (s *Store) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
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

// record runs statement, one write of a limit that returns its row, for Record and
// RecordRESTPrimary. The rate limit is no part of the request's own change, so its transaction takes
// neither the check of the request's writes nor the step that marks the request's key committed
// (store.AsideFromRequest): a repeat under a marked key is told that the write landed, though the
// limit stopped it. A repeat that meets the limit again records it again, and never shortens it.
func (s *Store) record(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause, statement string) (limitstate.Limit, error) {
	ctx = store.AsideFromRequest(ctx)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, statement, scope, wait.Seconds(), cause, s.SetBy), nil)
	if err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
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

// Strike records a shared hold with doubling backoff and returns its committed deadline.
func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds(), cause, s.SetBy), nil)
	if err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// Clear deletes limit's row only if nothing has written it since it was read: a limit another
// process recorded meanwhile stands. It matches the row's revision, which every write of any
// release moves, and not updated_at, which two writes can share.
func (s *Store) Clear(ctx context.Context, row Row) error {
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where scope = $1 and coalesce(revision, 0) = $2`, row.Scope, row.revision); err != nil {
		return fmt.Errorf("clear the GitHub rate limit of %s: %w", row.Scope, err)
	}
	return nil
}

// RedeliveryScope is the scope a build of Dispatch that swept the App webhook's failed deliveries
// itself kept its sweep's doubling backoff under, and read, with the App's own scope, before every
// request of that sweep: "redelivery" for the App hook (hook ""), and "redelivery.<hook>" for any
// other. That sweep runs in the Envoy listener now (internal/redeliver), and Dispatch carries its
// hold to and from this scope (cmd/dispatch, redelivery_hold.go).
func RedeliveryScope(hook string) string {
	if hook == "" {
		return "redelivery"
	}
	return "redelivery." + hook
}

const carry = `
	insert into github_rate_limits as l (scope, until, shared_until_writes, strikes, struck_at, updated_at)
	select $1::text, $2::timestamptz, 1, $3::integer, $4::timestamptz, now()
	where $2::timestamptz > now()
	on conflict (scope) do update set
		until = greatest(l.until, excluded.until),
		shared_until = greatest(coalesce(l.shared_until, l.until), excluded.until),
		shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
		strikes = case when excluded.struck_at > coalesce(l.struck_at, '-infinity') then excluded.strikes else l.strikes end,
		struck_at = greatest(l.struck_at, excluded.struck_at),
		updated_at = now()
	where excluded.until > coalesce(l.shared_until, l.until) or excluded.struck_at > coalesce(l.struck_at, '-infinity')`

// Carry carries a hold another store keeps into scope's row: the later until of the two, so it
// never shortens a limit, and the strikes and struck_at of the later strike, so it never takes a
// run of strikes back to an older one, whose doubling a Strike after it then continues. A hold
// whose until is past by the database's clock carries nothing, and so does one later in neither.
// It answers whether it wrote the row; a carry that writes nothing leaves its revision unchanged,
// so a Clear of the row read before it still deletes it.
func (s *Store) Carry(ctx context.Context, scope string, until time.Time, strikes int, struckAt time.Time) (bool, error) {
	var struck *time.Time
	if !struckAt.IsZero() {
		struck = &struckAt
	}
	tag, err := s.pool.Exec(ctx, carry, scope, until, strikes, struck)
	if err != nil {
		return false, fmt.Errorf("carry a hold into the GitHub rate limit of %s: %w", scope, err)
	}
	return tag.RowsAffected() > 0, nil
}
