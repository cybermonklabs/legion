package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestReplicasWrittenAtOnceAreThoseWrittenInTurn copies two twins of one source at multiple 5, one replica
// after another and three at once. The second copy stops at its -end-by after the first replica, with the
// next ones under way, and goes on from there. Every table then holds the same rows in both, but for the
// columns that hold a time, a transaction or a number drawn at the write.
func TestReplicasWrittenAtOnceAreThoseWrittenInTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	inTurn := storetest.Open(t)
	writeResumeCopySource(t, inTurn)
	atOnce := storetest.Twin(t, inTurn)
	options := func() copyOptions {
		return copyOptions{CopyID: "sets", Multiple: 5, PrivateProjects: []string{}, SkipMigrate: true, StoredKeys: copyStoredKeysCarry, RowShardBlocks: 1, RecoveryPoint: time.Now().UTC()}
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, inTurn), options()); err != nil {
		t.Fatalf("the copy that writes one replica after another: %v", err)
	}

	opts := options()
	opts.SetsAtOnce, opts.EndBy = 3, opts.RecoveryPoint.Add(-time.Minute)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, atOnce), opts); err == nil || !strings.Contains(err.Error(), "after -end-by") {
		t.Fatalf("the copy that writes three at once, past its -end-by, ended with %v, want it stopped there", err)
	}
	if begun := copyLines(t, ctx, atOnce, `select replica || ' ' || bool_or(step = 'rooms') from public.loadtest_copy_progress
		where replica > 0 and step in ('replicate', 'rooms') and table_name <> 'agent_sessions' group by replica order by replica`); !slices.Equal(begun, []string{"1 true", "2 false", "3 false"}) {
		t.Fatalf("the stopped copy has begun the replicas, and ended them, as %q, want the first ended and the next two begun", begun)
	}
	opts.EndBy = time.Time{}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, atOnce), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}

	for _, table := range copyLines(t, ctx, inTurn, `select relname::text from pg_class
		where relnamespace = 'public'::regnamespace and relkind = 'r' and relname <> 'loadtest_copy_progress' order by 1`) {
		drawn := strings.Join(copyLines(t, ctx, inTurn, `select attname::text from pg_attribute where attrelid = ('public.' || quote_ident($1))::regclass and attnum > 0 and not attisdropped
			and (atttypid in ('timestamptz'::regtype, 'xid'::regtype, 'xid8'::regtype, 'pg_snapshot'::regtype)
				or ($1, attname::text) in (('search_coverage_deltas', 'id'), ('search_coverage_issues', 'inputs')))`, table), ",")
		rows := `select (to_jsonb(t) - '{` + drawn + `}'::text[])::text from public.` + quoteIdent(table) + ` t order by 1`
		want, got := copyLines(t, ctx, inTurn, rows), copyLines(t, ctx, atOnce, rows)
		if slices.Equal(got, want) {
			continue
		}
		t.Errorf("%s holds %d rows where three replicas were written at once, %d where they were written in turn, and they differ", table, len(got), len(want))
		for _, column := range copyLines(t, ctx, inTurn, `select attname::text from pg_attribute where attrelid = ('public.' || quote_ident($1))::regclass and attnum > 0 and not attisdropped`, table) {
			values := `select coalesce((to_jsonb(t) -> '` + column + `')::text, '') from public.` + quoteIdent(table) + ` t order by 1`
			if !slices.Equal(copyLines(t, ctx, inTurn, values), copyLines(t, ctx, atOnce, values)) {
				t.Logf("%s.%s differs", table, column)
			}
		}
	}
}

func copyLines(t *testing.T, ctx context.Context, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return lines
}

// TestOnlyAShardWaitsForAWriter holds the one writer that the replicas share: a table of one piece is
// written all the same, and a shard waits until its context ends.
func TestOnlyAShardWaitsForAWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "writers"}, writers: make(chan struct{}, 1)}
	if err := mp.progress.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	mp.writers <- struct{}{}
	write := func(ctx context.Context, step string) (bool, error) {
		return mp.runStep(ctx, step, "comments", 1, func(pgx.Tx) error { return nil })
	}
	if written, err := write(t.Context(), copyStepReplicate); err != nil || !written {
		t.Errorf("with each writer taken, a table of one piece is written: %t, %v, want it written", written, err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if written, err := write(ctx, copyStepReplicate+" shard"); !errors.Is(err, context.DeadlineExceeded) || written {
		t.Errorf("with each writer taken, a shard is written: %t, %v, want it to wait", written, err)
	}
}

// TestTheReplicasUnderWayAreForecastFromWhatIsWritten forecasts after 3 hours in which three replicas have
// ended 6 hours of steps together: one step of 1 hour and two of 4 hours are left, 9 hours of steps.
func TestTheReplicasUnderWayAreForecastFromWhatIsWritten(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	pace := newSetPace(began, 3, 2)
	pace.ended(0, time.Hour)
	pace.ended(0, time.Hour)
	pace.ended(1, 4*time.Hour)
	if rest := pace.rest(began.Add(3 * time.Hour)); rest != 4*time.Hour+30*time.Minute {
		t.Errorf("the replicas left take %s, want 4h30m0s", rest)
	}
}
