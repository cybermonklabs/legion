//go:build testhooks

package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it swaps the default logger to observe the operator's repack warning.
func TestABM25RepackWarningSurvivesFailedFirstTryCleanup(t *testing.T) {
	ctx := testwait.Context(t)
	database := openTestStore(t)
	index := searchIndexNamed(t, "search_items_bm25_comment")
	otherTaskExec(t, database, "drop index "+index.Name)
	otherTaskExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', 'repack-cleanup', now(), 'comment', 'repack-cleanup', 'queued runners', to_tsvector('english', 'queued runners'))`)
	ranking, err := database.SearchRanking(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ranking.version = "1.5.1"
	database.ranking.Store(&ranking)
	otherTaskExec(t, database, `create function reject_first_try_cleanup() returns trigger language plpgsql as $$
		begin raise exception 'first-try cleanup refused' using errcode = 'insufficient_privilege'; end $$;
		create trigger reject_first_try_cleanup before delete on index_build_declarations
		for each row execute function reject_first_try_cleanup()`)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	built, err := database.buildSearchIndexes(ctx, []SearchIndex{index})
	if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !slices.Equal(built, []SearchIndexBuildResult{{Name: index.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("build = %v (%v), want the completed index and cleanup refusal", built, err)
	}
	if _, valid, found := indexValidity(t, database, index.Name); !found || !valid {
		t.Fatal("the completed build is not valid")
	}
	line := oneLine(t, records, searchIndexBM25RepackLine)
	if line.Level != slog.LevelError || loggedAttr(t, line, "index").String() != index.Name {
		t.Fatalf("repack warning = %v, want ERROR for %s", line, index.Name)
	}
}

func TestAMigrationRunPinsIdleExpiryOverDSNCaseVariants(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["IDLE_SESSION_TIMEOUT"] = "0"
		config.ConnConfig.RuntimeParams["Idle_Session_Timeout"] = "0"
	})
	guarded, finish := database.guardMigrationRun(ctx)
	defer finish()
	guard := guarded.Value(migrationRunGuardKey{}).(*migrationRunGuard)
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.conn == nil {
		t.Fatal("the migration run has no key session")
	}
	var idle string
	if err := guard.conn.QueryRow(ctx, "show idle_session_timeout").Scan(&idle); err != nil || idle != "1min" {
		t.Fatalf("idle timeout = %q (%v), want 1min", idle, err)
	}
	count := 0
	for name := range guard.conn.Config().RuntimeParams {
		if strings.EqualFold(name, "idle_session_timeout") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("startup sent %d case-insensitive idle timeout values, want exactly one", count)
	}
}

//nolint:paralleltest // it swaps the default logger to observe cancellation classification.
func TestAnOutlivedBuildThatGaveWayLogsNoFailure(t *testing.T) {
	database := openTestStore(t)
	slow := slowSearchIndex(t, database, false)
	release, _ := holdSnapshot(t, database)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	pid, _, err := stopBuild(t, database, slow, func() int32 {
		return awaitIndexBuildPhase(t, database, slow.Name, "waiting for old snapshots")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the stopped process = %v, want its context cancellation", err)
	}
	migrateBesideOtherTask(t, database, "alter table search_items add column outlived_give_way integer")
	testwait.Until(t, "the outlived build's give-way outcome to be logged", func() (bool, bool) {
		ended := false
		for _, line := range records.Records() {
			if logged := line.Message; logged == searchIndexOutlivedBuildFailedLine || logged == searchIndexOutlivedBuildUnreadLine {
				t.Fatalf("migration give-way logged a failure: %s", logged)
			}
			line.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "error" {
					if failure, ok := attr.Value.Any().(error); ok && errors.Is(failure, ErrIndexBuildGaveWay) {
						if line.Level != slog.LevelInfo {
							t.Errorf("give-way ending level = %s, want INFO", line.Level)
						}
						ended = true
					}
				}
				return true
			})
		}
		return ended, ended
	})
	waitForGoneBackend(t, database, pid, "the cancelled outlived build's backend stays open")
	if err := release(); err != nil {
		t.Fatal(err)
	}
}

func TestASearchPassInTheStepLeavesALeftoverToTheBackgroundPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := withoutSearchIndexes(t)
	name := searchIndexes[0].Name
	otherTaskExec(t, database, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', 'in-step-leftover', now(), 'comment', 'in-step-leftover', 'leftover', to_tsvector('english', 'leftover'))`)
	if _, err := database.Pool.Exec(ctx, "create index concurrently "+name+" on search_items ((length(id) / 0))"); err == nil {
		t.Fatal("the build meant to fail at its first row built the index")
	}
	leftover := waitForInvalidIndex(t, database, name)
	reading, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reading.Rollback(context.Background()) }()
	if _, err := reading.Exec(ctx, "select count(*) from search_items"); err != nil {
		t.Fatal(err)
	}
	database.locking.IndexBuildTimeout = 2 * time.Second
	built, err := database.BuildSearchIndexesInStep(ctx)
	if !errors.Is(err, ErrIndexBuildDeferred) || len(built) != 0 {
		t.Fatalf("the in-step pass beside an old reader = %+v, %v; want nothing built and ErrIndexBuildDeferred", built, err)
	}
	if oid, valid, found := indexValidity(t, database, name); !found || valid || oid != leftover {
		t.Fatalf("after the in-step pass %s is found %t, valid %t, oid %d; want the untouched INVALID leftover %d", name, found, valid, oid, leftover)
	}
	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	database.locking.IndexBuildTimeout = 0
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the background pass after the reader ended: %v", err)
	}
	if oid, valid, found := indexValidity(t, database, name); !found || !valid || oid == leftover {
		t.Fatalf("after the background pass %s is found %t, valid %t, oid %d; want a valid rebuild of leftover %d", name, found, valid, oid, leftover)
	}
}
