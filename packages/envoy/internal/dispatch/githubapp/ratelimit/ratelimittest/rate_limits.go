package ratelimittest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PassLimits(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update github_rate_limits set until = now() - interval '1 second'`); err != nil {
		t.Fatalf("move the recorded rate limits back: %v", err)
	}
}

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

type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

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

func RecordedWait(t testing.TB, database *store.Store, scope string) time.Duration {
	t.Helper()
	return recordedWait(t, database, scope, `until`)
}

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
