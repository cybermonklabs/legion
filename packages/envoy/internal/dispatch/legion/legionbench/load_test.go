package legionbench

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// firstIssueSessionsMigration is the first migration of the issue_sessions table and its fill,
// 20261204124950_issue_sessions.up.sql: a database migrated through the version before it is one
// `main`'s tip migrated, with no issue_sessions.
const firstIssueSessionsMigration = 20261204124950

// versionBeforeIssueSessions is the version of the migration that sorts immediately before
// firstIssueSessionsMigration.
func versionBeforeIssueSessions(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("..", "..", "store", "migrations"))
	if err != nil {
		t.Fatalf("read the migrations directory: %v", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
		if number < firstIssueSessionsMigration && number > before {
			before = number
		}
	}
	if before == 0 {
		t.Fatalf("no migration sorts before %d", firstIssueSessionsMigration)
	}
	return before
}

// openBeforeIssueSessions opens a test store this tree's runner migrated through the version before
// firstIssueSessionsMigration and no further: `main`'s schema, which Load must load as it loads
// this head's.
func openBeforeIssueSessions(t *testing.T) *store.Store {
	t.Helper()
	before := versionBeforeIssueSessions(t)
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openBeforeIssueSessions)", before), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, before)
	})
}

// smallLoad is Load of a history a pod writes in seconds: a thousandth of INFRA's, 13 issues and
// their events, and the runs of each day at their floor of one. The stand-in's URL is only written
// into INFRA's legion_settings row; nothing reads it here.
func smallLoad(t *testing.T, database *store.Store) Counts {
	t.Helper()
	counts, err := Load(t.Context(), database, Spec{
		Now:      time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
		Seed:     7766,
		Scale:    0.001,
		StateURL: "http://127.0.0.1:9/legion/state",
	}, t.Logf)
	if err != nil {
		t.Fatalf("load a thousandth of INFRA's history: %v", err)
	}
	return counts
}

// loadedPairs reads a loaded database: how many (issue, session) pairs main's group by answers over
// its events (legion's sessionWrote), how many rows issue_sessions holds that the group by does not
// and how many of the group by's it lacks, first times compared, and how many rows
// issue_sessions_fill holds.
const loadedPairs = `
	with stored as (select issue_key, session_id, first_at from issue_sessions),
	     logged as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at
	                  from events
	                 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
	                 group by 1, 2)
	select (select count(*) from logged),
	       (select count(*) from (select * from stored except all select * from logged) extra),
	       (select count(*) from (select * from logged except all select * from stored) missing),
	       (select count(*) from issue_sessions_fill)`

// checkLoadedPairs fails t where issue_sessions differs from main's group by over the events the
// load wrote, or holds no pair, where issue_sessions_fill holds a row, or where counts, the Counts
// Load answered, does not hold issue_sessions with the group by's number of pairs. Each failure is
// an Errorf, so a control's run of it can be held to failing it (explaintest.RequireControlFails).
func checkLoadedPairs(t testing.TB, database *store.Store, counts Counts) {
	t.Helper()
	var logged, extra, missing, owed int64
	if err := database.Pool.QueryRow(t.Context(), loadedPairs).Scan(&logged, &extra, &missing, &owed); err != nil {
		t.Fatalf("read the loaded pairs: %v", err)
	}
	if logged == 0 {
		t.Fatalf("the load wrote no session event of an issue, so main's group by names no pair to hold issue_sessions to")
	}
	if extra+missing > 0 {
		t.Errorf("issue_sessions differs from main's group by over the loaded events: it holds %d rows the group by does not, and lacks %d of the group by's %d",
			extra, missing, logged)
	}
	if owed != 0 {
		t.Errorf("issue_sessions_fill holds %d rows after the load, want none: a database the server migrated on an empty log owes no fill", owed)
	}
	if rows, held := counts["issue_sessions"]; !held {
		t.Errorf("the load's counts hold no issue_sessions: %v", counts.Lines())
	} else if rows != logged {
		t.Errorf("the load's counts hold issue_sessions=%d, want the loaded log's %d pairs", rows, logged)
	}
}

// checkLoadedDeploys fails t where the load recorded no deploy, or other than one for each deploy
// run on main whose production job passed, as a deploy pass records it: naming its run's URL, which
// the row linearhistory.ShipLinearly writes for an apply no pass recorded leaves empty.
func checkLoadedDeploys(t *testing.T, database *store.Store) {
	t.Helper()
	var deploys, shipped int64
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from deploys d join delivery_runs r on r.run_id = d.run_id
			where d.source = 'delivery_run' and d.url = r.url),
		(select count(distinct j.run_id) from delivery_run_jobs j
			join delivery_runs r on r.repo = j.repo and r.run_id = j.run_id
			where r.kind = 'deploy' and r.head_branch = 'main' and j.name = $1 and j.conclusion = $2 and j.completed_at is not null)`,
		productionJob, string(delivery.DeliveryJobConclusionSuccess)).Scan(&deploys, &shipped); err != nil {
		t.Fatalf("read the loaded deploys: %v", err)
	}
	if shipped == 0 {
		t.Fatalf("the load wrote no deploy run whose production job passed, so no deploy to hold the load to")
	}
	if deploys != shipped {
		t.Errorf("a deploy pass recorded %d deploys of the load, want one for each of the %d deploy runs on main whose production job passed", deploys, shipped)
	}
}

// TestLoadWritesThePairsTheEventsHold loads a small history (smallLoad) twice: (i) into a database
// migrated to this head on an empty log, as an arm's server leaves it (r8.sh migrates each arm's
// database by booting its server on it), so issue_sessions_fill holds no row and the load's COPY
// of events writes every (issue, session) pair through 20261204124951's insert trigger; and (ii)
// into a database `main`'s tip migrated, through the version before firstIssueSessionsMigration,
// which Load must load as before (count reads only the tables the database holds).
//
// (i) holds issue_sessions to main's group by over the loaded events, with more than 0 pairs,
// issue_sessions_fill to no row, and the Counts Load answered to issue_sessions with that number
// of pairs. Two controls must fail that check: a load into a database whose
// events_issue_sessions_inserted is disabled, which writes no pair, and the Counts Load answered
// with issue_sessions deleted, which name no issue_sessions. It also holds the deploys to one for
// each deploy run on main whose production job passed (checkLoadedDeploys), so that the deploy pass
// after the load records none.
// (ii) requires Load to return with no error, its Counts to hold no issue_sessions, and the same
// deploys, which the deploy pass of a build before this tree's job observations records.
func TestLoadWritesThePairsTheEventsHold(t *testing.T) {
	t.Parallel()
	t.Run("(i) a database migrated to this head on an empty log", func(t *testing.T) {
		t.Parallel()
		database, control := storetest.Open(t), storetest.Open(t)
		if _, err := control.Pool.Exec(t.Context(), `alter table events disable trigger events_issue_sessions_inserted`); err != nil {
			t.Fatalf("disable events_issue_sessions_inserted on the control's database: %v", err)
		}
		counts := smallLoad(t, database)
		controlCounts := smallLoad(t, control)
		t.Logf("the load's counts: %v", counts.Lines())

		checkLoadedPairs(t, database, counts)
		checkLoadedDeploys(t, database)
		if recorded, err := delivery.RecordProductionDeploys(t.Context(), database.Pool, events.NewBroker(), Settings()); err != nil || recorded != 0 {
			t.Errorf("the first deploy pass after the load recorded %d deploys, %v, want none: the load recorded the history's", recorded, err)
		}
		explaintest.RequireControlFails(t, "a load with events_issue_sessions_inserted disabled", "the control",
			"a load whose COPY writes the pairs through the trigger from one that writes none", nil,
			func(tb testing.TB) { checkLoadedPairs(tb, control, controlCounts) })

		without := maps.Clone(counts)
		delete(without, "issue_sessions")
		explaintest.RequireControlFails(t, "the counts without issue_sessions", "the control",
			"counts that name the table from counts that do not", nil,
			func(tb testing.TB) { checkLoadedPairs(tb, database, without) })
	})
	t.Run("(ii) main's schema", func(t *testing.T) {
		t.Parallel()
		database := openBeforeIssueSessions(t)
		var present bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass('issue_sessions') is not null`).Scan(&present); err != nil {
			t.Fatalf("look for issue_sessions: %v", err)
		}
		if present {
			t.Fatalf("the database migrated through %d holds issue_sessions, so it is not main's schema", versionBeforeIssueSessions(t))
		}
		counts := smallLoad(t, database)
		if rows, held := counts["issue_sessions"]; held {
			t.Errorf("a load of main's schema counts issue_sessions=%d, want no such key: the database holds no such table", rows)
		}
		checkLoadedDeploys(t, database)
		t.Logf("the load of main's schema counts: %v", counts.Lines())
	})
}
