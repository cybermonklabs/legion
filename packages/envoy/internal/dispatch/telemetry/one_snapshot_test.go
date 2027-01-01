package telemetry_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const snapshotReadSleep = " SETTINGS merge_tree_storage_snapshot_sleep_ms = 1000"

type oneSnapshotRead struct {
	name, refresh, args string
	quiet, forced       int
}

// Each view of a stored snapshot table reads one snapshot, so a refresh that stores the next
// snapshot while a read runs does not empty the read's answer. Over a public project whose
// issues make a tree, first starts, blocker waits and blocked_by edges, refreshes of
// events.tree_fact_rows, events.issue_blocker_wait_rows and events.issue_blocked_by_edge_rows run
// one after the other, each in a loop, while each view is read with each of its table reads slowed
// by a second. Each old view must give its fixture rows without refreshes and zero rows with
// refreshes. Each current view must give its fixture rows in both cases. The server must log
// at least two completed snapshot writes inside each forced read and none inside any quiet read.
// With a stored table empty, a read through the analyzer, and a direct read of a view of one
// snapshot through either planner, fails with the error that names the missing snapshot, also
// where the reader's settings make an aggregate of no row NULL or no row, and before the error of
// a pattern with no '-'.
//
//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestTheStoredViewsReadOneSnapshotWhileARefreshStoresTheNext(t *testing.T) {
	store := migratedStore(t)
	holdTreeFactsRefresh(t, store)
	holdBlockerRefreshes(t, store)
	const t0, at = "2026-12-15 09:00:00", "2026-12-20 00:00:00"
	issue := func(parent, status, blocker string) string {
		blockers := "[]"
		if blocker != "" {
			blockers = `["` + blocker + `"]`
		}
		return fmt.Sprintf(`{"parent":"%s","status":"%s","labels":[],"blocked_by":%s}`, parent, status, blockers)
	}
	dispatchRow(t, store, liveEvents, 9900001, "project.created", "OS", "", t0, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9900010, "issue.created", "OS", "OS-1", t0, issue("", "in_progress", ""))
	dispatchRow(t, store, liveEvents, 9900011, "issue.created", "OS", "OS-2", t0, issue("OS-1", "todo", "OS-1"))
	dispatchRow(t, store, liveEvents, 9900012, "issue.created", "OS", "OS-3", t0, issue("OS-2", "in_progress", "OS-2"))
	dispatchRow(t, store, liveEvents, 9900013, "issue.created", "OS", "OS-4", t0, issue("OS-1", "in_progress", ""))
	refreshTreeFacts(t, store)
	refreshBlockers(t, store)

	store.CreateControlDatabase(t)
	admin := store.Client(telemetrytest.Admin)
	for file, views := range map[string][]string{
		"20261223065720_tree_facts_stored.up.sql":    {"issue_root_paths", "first_starts"},
		"20261229030000_public_views_derived.up.sql": {"first_starts_public", "issue_blocked_by_edges_public"},
		blockerWaitsStoredMigration:                  {"issue_blocker_waits", "issue_blocked_by_edges"},
	} {
		for _, view := range views {
			statement := strings.Replace(migrationStatement(t, file, "CREATE OR REPLACE VIEW events."+view+"\n"),
				"VIEW events."+view+"\n", "VIEW control."+view+"\n", 1)
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("make control.%s as %s wrote it: %v", view, file, err)
			}
		}
	}

	roots := fmt.Sprintf("(issues = 'OS-%%', at = '%s')", at)
	reads := []oneSnapshotRead{
		{"events.issue_roots", treeFactsRefresh, roots, 4, 4},
		{"events.issue_roots_public", treeFactsRefresh, roots, 4, 4},
		{"events.first_starts", treeFactsRefresh, "", 3, 3},
		{"events.first_starts_public", treeFactsRefresh, "", 3, 3},
		{"events.issue_blocker_waits", blockerWaitsRefresh, "(issues = 'OS-%')", 2, 2},
		{"events.issue_blocker_waits_public", blockerWaitsRefresh, "(issues = 'OS-%')", 2, 2},
		{"events.issue_blocked_by_edges", blockedByEdgesRefresh, "", 2, 2},
		{"events.issue_blocked_by_edges_public", blockedByEdgesRefresh, "", 2, 2},
		{"control.issue_root_paths", treeFactsRefresh, fmt.Sprintf("(scope = 'all', issues = 'OS-%%', at = '%s')", at), 4, 0},
		{"control.first_starts", treeFactsRefresh, "", 3, 0},
		{"control.first_starts_public", treeFactsRefresh, "", 3, 0},
		{"control.issue_blocker_waits", blockerWaitsRefresh, "(issues = 'OS-%')", 2, 0},
		{"control.issue_blocked_by_edges", blockedByEdgesRefresh, "", 2, 0},
		{"control.issue_blocked_by_edges_public", blockedByEdgesRefresh, "", 2, 0},
	}
	run := "one-snapshot-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	quiet := oneSnapshotReads(t, store, reads, run+"-quiet")
	for _, read := range reads {
		if answer := quiet[read.name]; answer.err != nil || answer.count != read.quiet {
			t.Fatalf("%s with no refresh running gave %d rows (%v), want %d", read.name, answer.count, answer.err, read.quiet)
		}
	}

	refreshes := refreshLoops(t, store, treeFactsRefresh, blockerWaitsRefresh, blockedByEdgesRefresh)
	forced := oneSnapshotReads(t, store, reads, run+"-forced")
	refreshes.stop(t)
	overlaps := oneSnapshotOverlaps(t, store, run)
	for _, read := range reads {
		if count, logged := overlaps[read.logComment(run+"-quiet")]; !logged || count != 0 {
			t.Errorf("UNKNOWN: quiet read of %s logged=%t, with %d completed writes by events.%s, want a logged read with no writes",
				read.name, logged, count, read.refresh)
		}
		answer := forced[read.name]
		count, logged := overlaps[read.logComment(run+"-forced")]
		t.Logf("%s under refreshes gave %d rows (%v) in %s. Server logged %d writes by events.%s during the read",
			read.name, answer.count, answer.err, answer.took.Round(time.Millisecond), count, read.refresh)
		if !logged || count < 2 {
			t.Errorf("UNKNOWN: forced read of %s logged=%t, with %d completed writes by events.%s, want a logged read with at least two writes",
				read.name, logged, count, read.refresh)
		}
		if answer.err != nil {
			t.Errorf("%s under refreshes: %v", read.name, answer.err)
			continue
		}
		if answer.count != read.forced {
			t.Errorf("%s under refreshes gave %d rows, want %d", read.name, answer.count, read.forced)
		}
	}
	checkSnapshotViewGrants(t, store, at)

	analyzer, both := []string{"1"}, []string{"1", "0"}
	for _, empty := range []struct {
		table, query string
		planners     []string
	}{
		{"tree_fact_rows", "SELECT count() FROM events.first_starts WHERE 0", analyzer},
		{"tree_fact_rows", fmt.Sprintf("SELECT count() FROM events.issue_roots%s WHERE 0", roots), analyzer},
		{"tree_fact_rows", "SELECT count() FROM events.first_starts_of_snapshot(snapshot = (toDateTime64(0, 3, 'UTC'), '')) WHERE 0", both},
		{"issue_blocker_wait_rows", "SELECT count() FROM events.issue_blocker_waits(issues = 'OS-%') WHERE 0", analyzer},
		{"issue_blocker_wait_rows", "SELECT count() FROM events.issue_blocker_waits(issues = 'OS') WHERE 0", analyzer},
		{"issue_blocked_by_edge_rows", "SELECT count() FROM events.issue_blocked_by_edges_public WHERE 0", analyzer},
	} {
		if err := admin.Exec(t.Context(), "TRUNCATE TABLE events."+empty.table); err != nil {
			t.Fatalf("empty events.%s: %v", empty.table, err)
		}
		missing := "events." + empty.table + " holds no whole snapshot: see events." + empty.table + "_refresh in system.view_refreshes"
		for _, planner := range empty.planners {
			for _, settings := range []string{"", ", aggregate_functions_null_for_empty = 1, empty_result_for_aggregation_by_empty_set = 1"} {
				query := empty.query + " SETTINGS enable_analyzer = " + planner + settings
				if _, err := admin.Query(t.Context(), query); !telemetry.IsCode(err, throwIfNonZero) || !strings.Contains(err.Error(), missing) {
					t.Errorf("with events.%s empty, %s: %v, want the error that names the missing snapshot", empty.table, query, err)
				}
			}
		}
	}
}

func checkSnapshotViewGrants(t *testing.T, store *telemetrytest.Store, at string) {
	t.Helper()
	type innerView struct{ name, args, want string }
	for _, table := range []struct {
		name  string
		views []innerView
	}{
		{"tree_fact_rows", []innerView{
			{"issue_root_paths", fmt.Sprintf(", scope = 'all', issues = 'OS-%%', at = '%s'", at), "4"},
			{"first_starts", "", "3"},
			{"first_starts_public", "", "3"},
		}},
		{"issue_blocker_wait_rows", []innerView{
			{"issue_blocker_waits", ", issues = 'OS-%'", "2"},
		}},
		{"issue_blocked_by_edge_rows", []innerView{
			{"issue_blocked_by_edges", "", "2"},
			{"issue_blocked_by_edges_public", "", "2"},
		}},
	} {
		key := store.Query(t, telemetrytest.Admin,
			"SELECT toUnixTimestamp64Milli(snapshot_at), hex(snapshot_id) FROM events."+table.name+
				" WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY"+
				" GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows) ORDER BY snapshot_at DESC, snapshot_id DESC LIMIT 1")
		ms, id, ok := strings.Cut(key, "\t")
		if !ok || ms == "" || id == "" {
			t.Fatalf("UNKNOWN: no whole snapshot of events.%s for a direct view read", table.name)
		}
		for _, view := range table.views {
			query := fmt.Sprintf("SELECT count() FROM events.%s_of_snapshot(snapshot = (fromUnixTimestamp64Milli(%s, 'UTC'), unhex('%s'))%s)",
				view.name, ms, id, view.args)
			for _, planner := range []struct {
				login    telemetry.Login
				settings string
			}{
				{telemetrytest.Reader, ""},
				{telemetrytest.ReaderPlans, " SETTINGS enable_analyzer = 0"},
			} {
				if got := store.Query(t, telemetrytest.DispatchReader, query+planner.settings); got != view.want {
					t.Errorf("%s as DispatchReader%s gave %s rows, want %s", query, planner.settings, got, view.want)
				}
				got, err := store.Client(planner.login).Query(t.Context(), query+planner.settings)
				if !telemetry.IsCode(err, accessDenied) {
					t.Errorf("%s as %s%s gave %q (%v), want access denied", query, planner.login.User, planner.settings, got, err)
				}
			}
		}
	}
}

func (read oneSnapshotRead) logComment(batch string) string {
	return batch + " " + read.refresh + " " + read.name
}

type oneSnapshotAnswer struct {
	count int
	err   error
	took  time.Duration
}

func oneSnapshotReads(t *testing.T, store *telemetrytest.Store, reads []oneSnapshotRead, batch string) map[string]oneSnapshotAnswer {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	byIndex := make([]oneSnapshotAnswer, len(reads))
	var wg sync.WaitGroup
	for i, read := range reads {
		wg.Go(func() {
			started := time.Now()
			text, err := admin.Query(t.Context(), "SELECT count() FROM "+read.name+read.args+snapshotReadSleep+
				", log_comment = '"+read.logComment(batch)+"' FORMAT TabSeparated")
			answer := oneSnapshotAnswer{err: err, took: time.Since(started)}
			if err == nil {
				answer.count, answer.err = strconv.Atoi(strings.TrimSpace(text))
			}
			byIndex[i] = answer
		})
	}
	wg.Wait()
	answers := make(map[string]oneSnapshotAnswer, len(reads))
	for i, read := range reads {
		answers[read.name] = byIndex[i]
	}
	return answers
}

func oneSnapshotOverlaps(t *testing.T, store *telemetrytest.Store, run string) map[string]int {
	t.Helper()
	store.FlushLogs(t)
	rows := store.Query(t, telemetrytest.Admin, `
SELECT reads.log_comment, uniqExactIf(writes.query_id, writes.began > reads.began AND writes.ended < reads.ended)
FROM (
    SELECT log_comment, splitByChar(' ', log_comment)[2] AS refresh, query_start_time_microseconds AS began, event_time_microseconds AS ended
    FROM system.query_log
    WHERE is_initial_query AND type = 'QueryFinish' AND startsWith(log_comment, '`+run+`-')
) AS reads
LEFT JOIN (
    SELECT query_id, extract(log_comment, '^refresh of events[.]([a-z_]+)') AS refresh,
        query_start_time_microseconds AS began, event_time_microseconds AS ended
    FROM system.query_log
    WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND written_rows > 0 AND startsWith(log_comment, 'refresh of events.')
) AS writes ON reads.refresh = writes.refresh
GROUP BY reads.log_comment`)
	overlaps := make(map[string]int)
	for line := range strings.Lines(rows) {
		comment, count, _ := strings.Cut(strings.TrimSpace(line), "\t")
		n, err := strconv.Atoi(count)
		if err != nil {
			t.Fatalf("invalid query log overlap row %q: %v", line, err)
		}
		overlaps[comment] = n
	}
	return overlaps
}

type refreshLoop struct {
	done     map[string]*atomic.Int64
	stopping atomic.Bool
	wg       sync.WaitGroup
	mu       sync.Mutex
	failures []error
}

func refreshLoops(t *testing.T, store *telemetrytest.Store, views ...string) *refreshLoop {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	loops := &refreshLoop{done: map[string]*atomic.Int64{}}
	for _, view := range views {
		ended := &atomic.Int64{}
		loops.done[view] = ended
		loops.wg.Go(func() {
			for !loops.stopping.Load() {
				for _, statement := range []string{"SYSTEM REFRESH VIEW events." + view, "SYSTEM WAIT VIEW events." + view} {
					if err := admin.Exec(t.Context(), statement); err != nil {
						loops.mu.Lock()
						loops.failures = append(loops.failures, fmt.Errorf("%s: %w", statement, err))
						loops.mu.Unlock()
						return
					}
				}
				ended.Add(1)
			}
		})
	}
	t.Cleanup(loops.halt)
	testwait.Eventually(t, "each refresh loop to end its first refresh, or one to fail", func() bool {
		if len(loops.failed()) > 0 {
			return true
		}
		for _, ended := range loops.done {
			if ended.Load() == 0 {
				return false
			}
		}
		return true
	})
	if failures := loops.failed(); len(failures) > 0 {
		t.Fatal(errors.Join(failures...))
	}
	return loops
}

func (l *refreshLoop) failed() []error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.failures)
}

func (l *refreshLoop) halt() {
	l.stopping.Store(true)
	l.wg.Wait()
}

func (l *refreshLoop) stop(t *testing.T) {
	t.Helper()
	l.halt()
	for _, err := range l.failed() {
		t.Error(err)
	}
}
