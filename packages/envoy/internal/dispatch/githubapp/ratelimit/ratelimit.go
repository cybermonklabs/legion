// Package ratelimit is the GitHub rate limits every Dispatch process obeys together: one row of
// github_rate_limits (migration 0160) per scope, judged by the database's clock.
//
// GitHub budgets the App and each installation, not a process, and warns that requests sent while
// limited may get the integration banned. So a limit one process meets is recorded here, and every
// process reads it before it sends anything under that scope: githubapp.Client through the Limits
// it is given. A REST primary refusal holds REST alone (RecordRESTPrimary); a secondary refusal
// holds both REST and GraphQL (Record and Strike). Dispatch transfers the webhook sweep's backoff
// to and from the listener (InForce and Carry under RedeliveryScope). The database clock decides
// when a stored limit ends.
//
// A primary refusal of an installation's REST call that names its window (X-RateLimit-Resource and
// X-RateLimit-Reset) has its own scope (githubapp.WindowScope, installation:<id>/<resource>/<reset epoch>).
// Held reads the installation's row and its windows' rows together. A window's row holds only the
// calls whose route last answered on that window. A record deletes window rows that ended a day ago.
// A primary refusal without a named window holds REST calls on the installation's scope.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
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

// Row is the full REST hold and its database revision. Only this receipt can clear the row.
type Row struct {
	limitstate.Limit
	// The revision is zero for a row untouched since migration 20261222194400.
	revision int64
}

const stateColumns = `strikes, struck_at, updated_at`
const columns = `scope, until, extract(epoch from until - now()), ` + stateColumns
const revisionColumn = `, coalesce(revision, 0)`

// sharedEnd is the end of the part of a hold that holds every transport. A null shared_until
// means the row's full hold applies to every transport.
const sharedEnd = `coalesce(shared_until, until)`
const sharedColumns = `scope, ` + sharedEnd + `, extract(epoch from ` + sharedEnd + ` - now()), ` + stateColumns

func scan(row pgx.Row, revision *int64) (limitstate.Limit, error) {
	var limit limitstate.Limit
	var seconds float64
	var struckAt *time.Time
	var recorded time.Time
	var err error
	if revision == nil {
		err = row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &struckAt, &recorded)
	} else {
		err = row.Scan(&limit.Scope, &limit.Until, &seconds, &limit.Strikes, &struckAt, &recorded, revision)
	}
	if struckAt != nil {
		limit.StruckAt = *struckAt
	}
	limit.Wait = waitDuration(seconds)
	limit.SetRecorded(recorded)
	return limit, err
}

func waitDuration(seconds float64) time.Duration {
	// At the duration limit, rounding the database's seconds to float64 can push
	// the nanoseconds just past MaxInt64. Saturate before converting to Duration.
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

// Held returns every limit in force on scope or on one of its windows (a scope that is scope
// followed by "/", githubapp.WindowScope), the latest-ending first, none when none is. It is the
// read githubapp.Client's REST transport makes before every request it sends. The prefix carries
// its "/" so that one scope's windows are never another scope's: app holds
// none of app:<id>'s, and installation:7 none of installation:77's.
func (s *Store) Held(ctx context.Context, scope string) ([]limitstate.Limit, error) {
	rows, err := s.pool.Query(ctx, `
		select `+columns+` from github_rate_limits
		where (scope = $1 or starts_with(scope, $1 || '/')) and until > now()
		order by until desc
	`, scope)
	if err != nil {
		return nil, fmt.Errorf("read the GitHub rate limits of %s and its windows: %w", scope, err)
	}
	limits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (limitstate.Limit, error) { return scan(row, nil) })
	if err != nil {
		return nil, fmt.Errorf("read the GitHub rate limits of %s and its windows: %w", scope, err)
	}
	return limits, nil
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

// Record holds every transport on scope and returns the committed row, including any longer hold
// already there. The row's Wait is measured at the database's clock when the write ran. The
// transaction's commit step marks a keyed request's Idempotency-Key committed with the write.
//
// New writes advance shared_until_writes. The database trigger treats an update that does not
// advance it as an older release's write and makes its full hold apply to every transport.
func (s *Store) Record(ctx context.Context, scope string, wait time.Duration) (limitstate.Limit, error) {
	return s.record(ctx, scope, wait, `
		insert into github_rate_limits as l (scope, until, shared_until_writes, updated_at)
		values ($1, now() + make_interval(secs => $2), 1, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = greatest(coalesce(l.shared_until, l.until), excluded.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			updated_at = now()
	`)
}

// RecordRESTPrimary is Record for the primary limit of a REST call, which GitHub counts apart from
// GraphQL points: it holds the scope's REST calls (Wait) and leaves the part of the hold that holds
// every transport (SharedWait) where it was.
func (s *Store) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration) (limitstate.Limit, error) {
	return s.record(ctx, scope, wait, `
		insert into github_rate_limits as l (scope, until, shared_until, shared_until_writes, updated_at)
		values ($1, now() + make_interval(secs => $2), now(), 1, now())
		on conflict (scope) do update set
			until = greatest(l.until, excluded.until),
			shared_until = coalesce(l.shared_until, l.until),
			shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
			updated_at = now()
	`)
}

func (s *Store) record(ctx context.Context, scope string, wait time.Duration, statement string) (limitstate.Limit, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	defer tx.Rollback(ctx)
	limit, err := scan(tx.QueryRow(ctx, statement+` returning `+columns, scope, wait.Seconds()), nil)
	if err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return limitstate.Limit{}, fmt.Errorf("record the GitHub rate limit of %s: %w", scope, err)
	}
	// Refused windows get distinct rows that are never written again after they reset.
	// Keep them readable for one day; a cleanup failure does not invalidate the committed hold.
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
// and REST limits that name no window. Reading updated_at instead would let routine REST limits
// keep a run of strikes open indefinitely.
//
// A null struck_at is a scope no strike has been recorded for: every row Record or
// RecordRESTPrimary created and nothing has struck -- an installation's scope that has met the
// ordinary REST limits alone -- and every row struck before the migration added the column, which
// nothing backfilled. The first strike of such a scope begins its run at one minute, which is what
// '-infinity' says in the reset condition below: a scope never struck is further back than any
// hour, so the one condition reads the same in both the places it appears. For a row struck by the
// release before the column, that costs one shorter wait, which the strike after it doubles again.
//
// A strike is a secondary limit, which holds every transport for at least its own wait
// (strikeEnd): shared_until and until each move to it, or stay at a later end already recorded.
// It answers the shared end.
const strike = `
	insert into github_rate_limits as l (scope, until, shared_until_writes, strikes, struck_at, updated_at)
	values ($1, now() + greatest(make_interval(secs => $2), interval '1 minute'), 1, 1, now(), now())
	on conflict (scope) do update set
		strikes = case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 1 else l.strikes + 1 end,
		until = greatest(l.until, ` + strikeEnd + `),
		shared_until = greatest(coalesce(l.shared_until, l.until), ` + strikeEnd + `),
		shared_until_writes = coalesce(l.shared_until_writes, 0) + 1,
		struck_at = now(),
		updated_at = now()
	returning ` + sharedColumns

// strikeEnd is a strike's own end: now() plus GitHub's wait, or one minute doubled for each strike
// before this one, up to 64 minutes, whichever is later.
const strikeEnd = `now() + greatest(make_interval(secs => $2),
			interval '1 minute' * power(2, case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 0 else least(l.strikes, 6) end))`

// Strike records a limit GitHub answered with under scope, whose wait doubles with every limit met
// before a Clear or before StrikeReset of quiet, as GitHub asks of a request that keeps failing on
// a secondary limit. It returns the committed row with the end that holds every transport.
func (s *Store) Strike(ctx context.Context, scope string, wait time.Duration) (limitstate.Limit, error) {
	limit, err := scan(s.pool.QueryRow(ctx, strike, scope, wait.Seconds(), StrikeReset.Seconds()), nil)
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

// carry is Carry's statement. The insert's select yields no row for an until already past, so a
// past hold neither creates nor changes a row; the update's where leaves a row that the hold is
// later than in neither until nor struck_at as it is, updated_at included. A null struck_at, a hold
// no strike set, is later than nothing and leaves strikes and struck_at as they are.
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
