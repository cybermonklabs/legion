package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// RequireWaitBesideFullPlaces takes the locks of hold in another pool, as another process does. It
// starts the writes of first, each of which stands in line for one of those locks with a connection,
// so that they fill the places a process has for such writes. Then it starts the writes of later. It
// fails t unless all of these wait in memory while the pool uses no more connections than first does.
// Once the locks are free, each write must end without an error.
func RequireWaitBesideFullPlaces(t testing.TB, database *store.Store, hold func(ctx context.Context, tx pgx.Tx) error, first, later func(pool *store.Pool) []func(ctx context.Context) error) {
	t.Helper()
	const application = "writers-beside-full-places"
	pool := Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 24
		config.ConnConfig.RuntimeParams["application_name"] = application
	}).Pool
	limits := pool.TurnLimits()
	limits.GiveWay, limits.Round, limits.Partial, limits.Hold = 0, time.Hour, time.Hour, time.Hour
	pool.SetTurnLimitsForTest(limits)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other process's transaction: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := hold(ctx, holder); err != nil {
		t.Fatalf("take the locks in the other process: %v", err)
	}
	ended := make(chan error)
	start := func(writes []func(ctx context.Context) error) int {
		for _, write := range writes {
			go func() {
				select {
				case ended <- write(ctx):
				case <-ctx.Done():
				}
			}()
		}
		return len(writes)
	}
	require := func(what string, places, inMemory int) {
		t.Helper()
		testwait.Until(t, what, func() (string, bool) {
			select {
			case err := <-ended:
				t.Fatalf("a write ended while another process had its lock: %v", err)
			default:
			}
			standing, err := LockWaitersFrom(testwait.ReadingContext(t), holder, application)
			if err != nil {
				t.Fatal(err)
			}
			waiting, connections := pool.WritersInMemoryForTest(), int(pool.Stat().AcquiredConns())
			return fmt.Sprintf("%d writes stand in line, %d wait in memory, and the pool uses %d connections", standing, waiting, connections),
				standing == places && connections == places && waiting == inMemory
		})
	}
	places := start(first(pool))
	if places != limits.Places {
		t.Fatalf("%d writes start first, want one for each of the %d places", places, limits.Places)
	}
	require("the first writes to stand in line, and to use every place", places, 0)
	waiting := start(later(pool))
	require("the later writes to wait in memory with no connection", places, waiting)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("give the locks back in the other process: %v", err)
	}
	var failed error
	for range places + waiting {
		failed = errors.Join(failed, testwait.Receive(t, "each write to end once the locks are free", ended))
	}
	if failed != nil {
		t.Fatal(failed)
	}
}

// SeedIssues stores count issues of project, whose repository is repo, and answers their keys.
func SeedIssues(t testing.TB, pool *store.Pool, project, repo string, count int) []string {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', lower($2))
		on conflict (key) do nothing`, project, repo); err != nil {
		t.Fatalf("seed the project %s: %v", project, err)
	}
	keys := make([]string, count)
	for index := range keys {
		keys[index] = fmt.Sprintf("%s-%d", project, index+1)
		if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)`, keys[index], project, index+1); err != nil {
			t.Fatalf("seed the issue %s: %v", keys[index], err)
		}
	}
	return keys
}
