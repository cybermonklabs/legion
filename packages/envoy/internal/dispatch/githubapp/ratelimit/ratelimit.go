// Package ratelimit is the GitHub rate limits every Dispatch process obeys together: one row of
// github_rate_limits (migration 0160) per scope, judged by the database's clock.
//
// GitHub budgets the App and each installation, not a process, and warns that requests sent while
// limited may get the integration banned. So a limit one process meets is recorded here, and every
// process reads it before it sends anything under that scope: githubapp.Client through the Limits
// it is given (Held, InForce, Record, and Strike for a secondary limit shared by REST and GraphQL).
// Dispatch also transfers the earlier sweeper's backoff to and from the listener (InForce and
// Carry under RedeliveryScope). The database clock determines when a stored limit ends.
//
// A primary refusal of an installation's REST call that names its window (X-RateLimit-Resource and
// X-RateLimit-Reset) is a row of its own scope, the installation's scope followed by the window's
// resource and reset (githubapp.WindowScope, installation:<id>/<resource>/<reset epoch>): GitHub
// keeps several windows of one installation's counter at once, so such a refusal holds only the
// calls whose route last answered on that window. Held reads a scope's row and its windows' rows
// together; Record then deletes the window rows that ended a day ago.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store reads and writes github_rate_limits on a pool.
type Store struct {
	pool *store.Pool
}

// New returns the store on pool.
func New(pool *store.Pool) *Store { return &Store{pool: pool} }

// TakeGraphQLSlot acquires the installation's lane on the same pool all local clients share.
func (s *Store) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	return s.pool.TakeGraphQLSlot(ctx, installation, bulk)
}

// Limit is one scope's row as it was read or written.
type Limit struct {
	Scope string
	// Until is when a request under Scope may be sent again, by the database's clock.
	Until time.Time
	// Wait is Until less the database's now() when the row was read or written: how long the limit
	// had left then, zero or less once it has passed.
	Wait time.Duration
	// Strikes counts the limits Strike recorded with no Clear and no StrikeReset of quiet in
	// between: the run the doubling wait is taken from.
	Strikes int
	// StruckAt is struck_at, when Strike last struck the row or Carry carried a strike into it,
	// zero where nothing has.
	StruckAt time.Time
	// updatedAt is the database's now() at the row's last write (every Record and Strike, and every
	// Carry that changed the row), which Clear matches so it deletes only the row as read, and which
	// Wait answers as the limit's identity.
	updatedAt time.Time
}

// Recorded is the database's now() at the row's last write: the limit's identity, the time a held
// call's error names (githubapp.RateLimitError.Recorded).
func (l Limit) Recorded() time.Time { return l.updatedAt }

// columns is what every read and write returns, in Limit's order.
const columns = `scope, until, extract(epoch from until - now()), strikes, struck_at, updated_at`

func scan(row pgx.Row) (Limit, error) {
	var limit Limit
	var seconds float64
	var struckAt *time.Time
	err := row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &struckAt, &limit.updatedAt)
	if struckAt != nil {
		limit.StruckAt = *struckAt
	}
	// At the duration limit, rounding the database's seconds to float64 can push
	// the nanoseconds just past MaxInt64. Saturate before converting to Duration.
	nanos := seconds * float64(time.Second)
	switch {
	case nanos >= math.MaxInt64:
		limit.Wait = math.MaxInt64
	case nanos <= math.MinInt64:
		limit.Wait = math.MinInt64
	default:
		limit.Wait = time.Duration(nanos)
	}
	return limit, err
}

// Wait is how long the limit in force on scope has left, zero when none is, and when the row
// was last written. Time passing leaves that identity alone; recording a limit changes it.
func (s *Store) Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error) {
	limit, found, err := s.InForce(ctx, scope)
	if err != nil || !found {
		return 0, time.Time{}, err
	}
	return limit.Wait, limit.updatedAt, nil
}

// InForce returns, of the limits in force on scopes, the one that ends last; found is false when
// none is.
func (s *Store) InForce(ctx context.Context, scopes ...string) (limit Limit, found bool, err error) {
	limit, err = scan(s.pool.QueryRow(ctx, `
		select `+columns+` from github_rate_limits
		where scope = any($1) and until > now()
		order by until desc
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

// Held returns every limit in force on scope or on one of its windows (a scope that is scope
// followed by "/", githubapp.WindowScope), the latest-ending first, none when none is. It is the
// read githubapp.Client's REST transport makes before every request it sends. The prefix carries
// its "/" so that one scope's windows are never another scope's: app holds
// none of app:<id>'s, and installation:7 none of installation:77's.
func (s *Store) Held(ctx context.Context, scope string) ([]Limit, error) {
	rows, err := s.pool.Query(ctx, `
		select `+columns+` from github_rate_limits
		where (scope = $1 or starts_with(scope, $1 || '/')) and until > now()
		order by until desc
	`, scope)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub rate limits of %s and its windows: %w", scope, err)
	}
	limits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Limit, error) { return scan(row) })
	if err != nil {
		return nil, fmt.Errorf("read the GitHub rate limits of %s and its windows: %w", scope, err)
	}
	return limits, nil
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

// Record records that GitHub asked for wait before the next request under scope. The limit ends
// at the later of now() plus wait and a limit already recorded: two processes meeting one limit
// moments apart never shorten it. Record returns the row that was committed, with Wait measured
// at the database's now() of the write, or the zero Limit on error. The write uses its own
// transaction: when a keyed request meets a limit, the commit step marks that request's
// Idempotency-Key committed with the write. Once that commits it
// deletes every window row (a scope holding "/", githubapp.WindowScope) that ended a day ago: each
// refused window of each installation makes a row of its own, a few a day, which no later refusal
// writes again once its window has reset, and a day keeps each one readable for the day it was
// met. No other row is deleted: an App's or an installation's row is written again by its next
// limit, and the redelivery sweep reads its strikes back. The deletion is no part of the record:
// if it fails, the failure is logged and a later record can retry the cleanup.
func (s *Store) Record(ctx context.Context, scope string, wait time.Duration) (Limit, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, `
		insert into github_rate_limits as l (scope, until, updated_at)
		values ($1, now() + make_interval(secs => $2), now())
		on conflict (scope) do update set until = greatest(l.until, excluded.until), updated_at = now()
		returning `+columns+`
	`, scope, wait.Seconds()))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where position('/' in scope) > 0 and until < now() - interval '1 day'`); err != nil {
		slog.Warn("dispatch ratelimit: the GitHub rate limit was recorded, and the window rows that ended a day ago were not deleted; the next record deletes them",
			"scope", scope, "error", err)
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

// strike is Strike's statement: one more strike, and the latest of now() plus GitHub's wait, one
// minute doubled for each strike before this one (up to 64 minutes), and a limit already recorded.
//
// A scope whose last strike is older than StrikeReset starts again: its count goes to one and
// its wait to a minute, exactly as the insert writes a scope that has no row at all. The clock
// is struck_at (migration 20261110132532), which Strike alone writes, rather than updated_at,
// which every write of the row moves. The two part on a scope that is both struck and recorded:
// an installation's scope holds the secondary limits its queries meet, which are struck because
// GitHub shares them with that installation's REST calls (githubapp.Client.recordGraphQLLimit),
// and every REST limit of that installation that names no window, which Record writes (a primary
// limit that names its window is a row of its own scope, githubapp.WindowScope). Read from
// updated_at, a busy installation's REST limits would hold its run of strikes open for ever, and a
// secondary limit days after the one before it would wait the full 64 minutes for limits unrelated
// to it.
// The reset is an hour with no strike, which is what StrikeReset says it is.
//
// A null struck_at is a scope no strike has been recorded for: every row Record created and
// nothing has struck -- an installation's scope that has met the ordinary REST limits alone --
// and every row struck before the migration added the column, which nothing backfilled. The
// first strike of such a scope begins its run at one minute, which is what '-infinity' says in
// the reset condition below: a scope never struck is further back than any hour, so the one
// condition reads the same in both the places it appears. For a row struck by the release
// before the column, that costs one shorter wait, which the strike after it doubles again.
const strike = `
	insert into github_rate_limits as l (scope, until, strikes, struck_at, updated_at)
	values ($1, now() + greatest(make_interval(secs => $2), interval '1 minute'), 1, now(), now())
	on conflict (scope) do update set
		strikes = case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 1 else l.strikes + 1 end,
		until = greatest(l.until, now() + greatest(make_interval(secs => $2),
			interval '1 minute' * power(2, case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 0 else least(l.strikes, 6) end))),
		struck_at = now(),
		updated_at = now()
	returning ` + columns

// Strike records a limit GitHub answered with under scope, whose wait doubles with every limit met
// before a Clear or before StrikeReset of quiet, as GitHub asks of a request that keeps failing on
// a secondary limit. It returns the committed row so callers keep the database's deadline and
// record identity.
func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration) (Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds()))
	if err != nil {
		return Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	return limit, nil
}

// Clear deletes limit's row only if nothing has written it since it was read: a limit another
// process recorded meanwhile stands.
func (s *Store) Clear(ctx context.Context, limit Limit) error {
	if _, err := s.pool.Exec(ctx, `delete from github_rate_limits where scope = $1 and updated_at = $2`, limit.Scope, limit.updatedAt); err != nil {
		return fmt.Errorf("clear the GitHub rate limit of %s: %w", limit.Scope, err)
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

// carry is Carry's statement. The insert's select yields no row for an until already past, so a
// past hold neither creates nor changes a row; the update's where leaves a row that the hold is
// later than in neither until nor struck_at as it is, updated_at included. A null struck_at, a hold
// no strike set, is later than nothing and leaves strikes and struck_at as they are.
const carry = `
	insert into github_rate_limits as l (scope, until, strikes, struck_at, updated_at)
	select $1::text, $2::timestamptz, $3::integer, $4::timestamptz, now()
	where $2::timestamptz > now()
	on conflict (scope) do update set
		until = greatest(l.until, excluded.until),
		strikes = case when excluded.struck_at > coalesce(l.struck_at, '-infinity') then excluded.strikes else l.strikes end,
		struck_at = greatest(l.struck_at, excluded.struck_at),
		updated_at = now()
	where excluded.until > l.until or excluded.struck_at > coalesce(l.struck_at, '-infinity')`

// Carry carries a hold another store keeps into scope's row: the later until of the two, so it
// never shortens a limit, and the strikes and struck_at of the later strike, so it never takes a
// run of strikes back to an older one, whose doubling a Strike after it then continues. A hold
// whose until is past by the database's clock carries nothing, and so does one later in neither.
// It answers whether it wrote the row; a carry that writes nothing leaves updated_at as it was, so
// a Clear of the row as read before it still deletes it.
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
