package ratelimittest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// PassLimits moves the end of every recorded rate limit (github_rate_limits.until) into the past,
// as waiting out GitHub's wait would; the rows stay, strikes and all.
func PassLimits(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
		t.Fatalf("move the recorded rate limits back: %v", err)
	}
}

// ShortenLimits moves the end of every recorded rate limit passed earlier, as that much of GitHub's
// wait going by would; the rows stay, strikes and all.
func ShortenLimits(t testing.TB, database *store.Store, passed time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update github_rate_limits set until = until - make_interval(secs => $1)`, passed.Seconds()); err != nil {
		t.Fatalf("move the recorded rate limits %v earlier: %v", passed, err)
	}
}

// ClearLimits deletes every recorded rate limit, strikes and all, so the next one starts afresh.
func ClearLimits(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from github_rate_limits`); err != nil {
		t.Fatalf("clear the recorded rate limits: %v", err)
	}
}

// HoldLimits moves the end of each named scope's recorded rate limit (github_rate_limits.until),
// or of every recorded limit when it names none, ahead past the database's clock, for a row that
// reads a request made inside a limit a slow row may outlast before it gets there: GitHub's
// minute where its answer names no wait, or a sweep's own doubled backoff. ahead is the row's
// staged state for the database's clock, which judges the limit, and not a wait: the caller's
// package names it and says why it outlasts any run of the package. The rows stay, strikes and
// all, and each then holds every transport (migration 20261222194400's trigger). A named scope
// with no recorded limit, or no recorded limit at all when none is named, fails the test. The row
// reads the wait a limit was recorded with (RecordedWait) before this moves its end.
func HoldLimits(t testing.TB, database *store.Store, ahead time.Duration, scopes ...string) {
	t.Helper()
	statement, arguments := `update github_rate_limits set until = now() + make_interval(secs => $1)`, []any{ahead.Seconds()}
	if len(scopes) > 0 {
		statement, arguments = statement+` where scope = any($2)`, append(arguments, scopes)
	}
	tag, err := database.Pool.Exec(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("hold the recorded rate limits %v on: %v", ahead, err)
	}
	switch held := tag.RowsAffected(); {
	case len(scopes) == 0 && held == 0:
		t.Fatalf("github_rate_limits holds no recorded rate limit to hold %v on", ahead)
	case len(scopes) > 0 && held != int64(len(scopes)):
		t.Fatalf("held %d recorded rate limits %v on, want one under each of %v: a scope holds none", held, ahead, scopes)
	}
}

// Execer runs a statement: a store's pool, or a transaction whose writes share one now().
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// RecordAsTheEarlierRelease records a limit of wait under scope with the statement the release
// before migration 20261222194400 (main at 854c264e) records each limit with, which says nothing
// of the limit's kind: a row a reader must hold every transport on.
func RecordAsTheEarlierRelease(t testing.TB, database Execer, scope string, wait time.Duration) {
	t.Helper()
	if _, err := database.Exec(context.Background(), `
		insert into github_rate_limits as l (scope, until, updated_at)
		values ($1, now() + make_interval(secs => $2), now())
		on conflict (scope) do update set until = greatest(l.until, excluded.until), updated_at = now()
	`, scope, wait.Seconds()); err != nil {
		t.Fatalf("record the limit of %s as the earlier release does: %v", scope, err)
	}
}

// StrikeAsTheEarlierRelease strikes scope with wait as the release before migration
// 20261222194400 (main at 854c264e) strikes it: that release's Strike statement word for word,
// with its StrikeReset of an hour, which says nothing of the limit's kind. The hour is written
// here rather than read from ratelimit.StrikeReset, which ratelimit's own tests could not import
// through this package.
func StrikeAsTheEarlierRelease(t testing.TB, database Execer, scope string, wait time.Duration) {
	t.Helper()
	if _, err := database.Exec(context.Background(), `
	insert into github_rate_limits as l (scope, until, strikes, struck_at, updated_at)
	values ($1, now() + greatest(make_interval(secs => $2), interval '1 minute'), 1, now(), now())
	on conflict (scope) do update set
		strikes = case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 1 else l.strikes + 1 end,
		until = greatest(l.until, now() + greatest(make_interval(secs => $2),
			interval '1 minute' * power(2, case when coalesce(l.struck_at, '-infinity') < now() - make_interval(secs => $3) then 0 else least(l.strikes, 6) end))),
		struck_at = now(),
		updated_at = now()
	returning scope, until, extract(epoch from until - now()), strikes, updated_at`,
		scope, wait.Seconds(), time.Hour.Seconds()); err != nil {
		t.Fatalf("strike %s as the earlier release does: %v", scope, err)
	}
}

// WaitAsTheEarlierRelease is the wait the release before migration 20261222194400 (main at
// 854c264e) reads on scope before its REST calls and its queries (its Store.Wait): that release's
// InForce statement word for word, which reads until alone. Zero is no limit in force.
func WaitAsTheEarlierRelease(t testing.TB, database *store.Store, scope string) time.Duration {
	t.Helper()
	var (
		read, until, updatedAt any
		seconds                float64
		strikes                int
	)
	err := database.Pool.QueryRow(context.Background(), `
		select scope, until, extract(epoch from until - now()), strikes, updated_at from github_rate_limits
		where scope = any($1) and until > now()
		order by until desc
		limit 1
	`, []string{scope}).Scan(&read, &until, &seconds, &strikes, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the limit of %s as the earlier release does: %v", scope, err)
	}
	return time.Duration(seconds * float64(time.Second))
}

// RecordedWait is scope's recorded end (until) less the database's now() at the row's last write
// (updated_at), which neither the moment of this read nor the time since moves: the wait the last
// write gave, where that write set the end (ratelimit.Store's Record, RecordRESTPrimary and
// Strike, and the earlier release's statements above). A write that left a later end in place,
// or HoldLimits, which moves the end alone, leaves a value no write gave. A scope with no recorded
// limit fails the test.
func RecordedWait(t testing.TB, database *store.Store, scope string) time.Duration {
	t.Helper()
	return recordedWait(t, database, scope, `until`)
}

// RecordedSharedWait is RecordedWait of the end a GraphQL query waits for: shared_until, or until
// where no write set it (migration 20261222194400).
func RecordedSharedWait(t testing.TB, database *store.Store, scope string) time.Duration {
	t.Helper()
	return recordedWait(t, database, scope, `coalesce(shared_until, until)`)
}

func recordedWait(t testing.TB, database *store.Store, scope, end string) time.Duration {
	t.Helper()
	var micros int64
	err := database.Pool.QueryRow(context.Background(), `
		select (extract(epoch from `+end+` - updated_at) * 1000000)::bigint from github_rate_limits where scope = $1
	`, scope).Scan(&micros)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("github_rate_limits holds no recorded rate limit under %s", scope)
	}
	if err != nil {
		t.Fatalf("read the wait the rate limit under %s was recorded with: %v", scope, err)
	}
	return time.Duration(micros) * time.Microsecond
}

// RecordedHold is scope's hold as its row has it: its end, its start, its cause and the process
// that set it. The cause and the process are nil in a row where no write recorded them. A scope
// with no recorded limit fails the test.
func RecordedHold(t testing.TB, database *store.Store, scope string) (until, started time.Time, cause, setBy *string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, scope).
		Scan(&until, &started, &cause, &setBy); err != nil {
		t.Fatalf("read the row of %s: %v", scope, err)
	}
	return until, started, cause, setBy
}
