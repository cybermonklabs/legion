package storetest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const coverageClockPath = "public,test_coverage_clock,pg_catalog"

var coverageComparisonTables = []string{
	"artifact_version_forms", "artifact_versions", "artifacts", "check_results", "components",
	"embeddings", "handoffs", "issues", "route_roster", "search_upkeep_state",
	"server_process_excerpts_owed_by_document", "server_process_keyword_spec_vectors",
	"server_process_search_upkeep", "server_processes",
}

var keptCoverageComparisonTables = []string{
	"embedding_issue_sources", "search_coverage_counts", "search_coverage_deltas",
	"search_coverage_issues",
}

var upkeepCoverageComparisonTables = []string{
	"embedding_queue", "search_upkeep_counts", "search_upkeep_issues", "search_upkeep_mark_texts",
	"search_upkeep_marks", "search_upkeep_window_ages",
}

// CoverageComparisonTables names the tables WithCoverageComparison holds for upkeep's
// source or the kept counts' source.
func CoverageComparisonTables(upkeep bool) []string {
	selected := append([]string(nil), coverageComparisonTables...)
	if upkeep {
		return append(selected, upkeepCoverageComparisonTables...)
	}
	return append(selected, keptCoverageComparisonTables...)
}

// WithCoverageClock opens fresh connections whose now() reads the committed comparison epoch,
// or PostgreSQL's transaction time outside a comparison. Public remains the current schema.
func WithCoverageClock(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	if database.Pool.Config().ConnConfig.RuntimeParams["search_path"] == coverageClockPath {
		return database
	}
	if _, err := database.Pool.Exec(testwait.Context(t), `
		create schema test_coverage_clock;
		create table test_coverage_clock.epoch (id boolean primary key check (id), at timestamptz);
		insert into test_coverage_clock.epoch values (true, null);
		create function test_coverage_clock.now() returns timestamptz language sql stable as $$
			select coalesce(at, pg_catalog.now()) from test_coverage_clock.epoch where id
		$$`); err != nil {
		t.Fatalf("create the coverage comparison clock: %v", err)
	}
	return Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = coverageClockPath
	})
}

// CoverageClockDSN includes the clock's search_path in the connection string passed to a child.
// Changing a pool's RuntimeParams alone does not change its original connection string.
func CoverageClockDSN(t testing.TB, database *store.Store) string {
	t.Helper()
	if database.Pool.Config().ConnConfig.RuntimeParams["search_path"] != coverageClockPath {
		t.Fatal("the coverage comparison store has no configured clock")
	}
	dsn := database.Pool.Config().ConnString()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("parse the coverage comparison database URL")
		}
		params := parsed.Query()
		params.Set("search_path", coverageClockPath)
		parsed.RawQuery = params.Encode()
		return parsed.String()
	}
	return dsn + " search_path='" + coverageClockPath + "'"
}

// WithCoverageComparison holds the source, maintained counts, ages and gate rows still while
// read compares real routes with their oracle. The callback's epoch is committed before it runs.
// A failed nonblocking lock attempt releases its partial set before trying the complete set again.
func WithCoverageComparison(t testing.TB, database *store.Store, upkeep bool, read func(time.Time)) {
	t.Helper()
	if database.Pool.Config().ConnConfig.RuntimeParams["search_path"] != coverageClockPath {
		t.Fatal("configure the coverage clock before constructing the server's dependencies")
	}
	ctx := testwait.Context(t)
	selected := CoverageComparisonTables(upkeep)
	var tables []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(format('public.%I', name) order by name)
		from unnest($1::text[]) as names(name)`, selected).Scan(&tables); err != nil {
		t.Fatalf("read the coverage comparison's tables: %v", err)
	}
	var hold pgx.Tx
	testwait.Until(t, "the complete coverage table set to admit reader-compatible holds", func() (error, bool) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the coverage comparison hold: %v", err)
		}
		if _, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share mode nowait"); err != nil {
			_ = tx.Rollback(context.Background())
			if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("hold the coverage comparison's complete table set: %v", err)
			}
			return err, false
		}
		hold = tx
		return nil, true
	})
	var epoch time.Time
	release := sync.OnceFunc(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer func() {
			rollback, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			if err := hold.Rollback(rollback); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("release the coverage comparison's table holds: %v", err)
			}
		}()
		if _, err := database.Pool.Exec(cleanup, `update test_coverage_clock.epoch set at = null where id`); err != nil {
			t.Errorf("return the coverage clock to PostgreSQL time: %v", err)
		}
	})
	t.Cleanup(release)
	defer release()
	clock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the coverage comparison epoch write: %v", err)
	}
	defer func() { _ = clock.Rollback(context.Background()) }()
	if err := clock.QueryRow(ctx, `update test_coverage_clock.epoch set at = pg_catalog.clock_timestamp()
		where id and at is null returning at`).Scan(&epoch); err != nil {
		t.Fatalf("write the coverage comparison epoch: %v", err)
	}
	if err := clock.Commit(ctx); err != nil {
		t.Fatalf("commit the coverage comparison epoch: %v", err)
	}
	read(epoch)
}

// QueuePendingEmbeddings gives each row of embeddings that holds no vector of its own text a row of
// embedding_queue with that text and its failures, as the older search upkeep keeps the two tables.
// A row already queued at the same text stays as it is.
func QueuePendingEmbeddings(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into embedding_queue as q (kind,id,text_snapshot,content_hash,covers,project_key,
		attempt_count,confirmed_failures,next_attempt_at,dead,dead_model,pending_since)
		select kind,id,text_snapshot,content_hash,covers,project_key,attempt_count,confirmed_failures,
			next_attempt_at,dead,dead_model,pending_since from embeddings
		where embedded_hash is distinct from content_hash
		on conflict (kind,id) do update set text_snapshot=excluded.text_snapshot,content_hash=excluded.content_hash,
			covers=excluded.covers,project_key=excluded.project_key,attempt_count=excluded.attempt_count,
			confirmed_failures=excluded.confirmed_failures,next_attempt_at=excluded.next_attempt_at,
			dead=excluded.dead,dead_model=excluded.dead_model,pending_since=excluded.pending_since
		where public.search_upkeep_kept_triggers_stand() and q.content_hash is distinct from excluded.content_hash`); err != nil {
		t.Fatalf("queue the pending rows of embeddings: %v", err)
	}
}
