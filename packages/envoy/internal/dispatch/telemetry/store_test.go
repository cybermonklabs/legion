package telemetry_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var sharedStore telemetrytest.SharedStore

func TestMain(m *testing.M) {
	status := testwait.Run(m)
	if err := sharedStore.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "remove the shared event store:", err)
		status = 1
	}
	os.Exit(status)
}

func diagnosticTest(t *testing.T) bool {
	return t.Name() == "TestTimelineCheckAttempts" || strings.HasPrefix(t.Name(), "TestTimelineCheckAttempts/") ||
		t.Name() == "TestTheStoredBlockerWaitsEqualTheLiveViews"
}

func diagnosticPhase(t *testing.T, name string) func() {
	t.Helper()
	if !diagnosticTest(t) {
		return func() {}
	}
	started := time.Now()
	fmt.Fprintf(os.Stderr, "DIAG_PHASE_START test=%q phase=%q at=%s\n", t.Name(), name, started.UTC().Format(time.RFC3339Nano))
	return func() {
		ended := time.Now()
		fmt.Fprintf(os.Stderr, "DIAG_PHASE_END test=%q phase=%q at=%s elapsed=%s\n",
			t.Name(), name, ended.UTC().Format(time.RFC3339Nano), ended.Sub(started))
	}
}

func attachQueryDiagnostics(t *testing.T, started time.Time) {
	t.Helper()
	if !diagnosticTest(t) {
		return
	}
	const marker = "/* telemetry diagnostics */ "
	telemetry.DiagnosticFirstClient.Store(nil)
	queryLog := fmt.Sprintf("SELECT query_start_time_microseconds, query_id, initial_query_id, user, query_kind, tables, type, exception_code, "+
		"query_duration_ms, read_rows, read_bytes, written_rows, written_bytes, result_rows, memory_usage, "+
		"ProfileEvents['RealTimeMicroseconds'] AS real_us, ProfileEvents['UserTimeMicroseconds'] AS user_us, "+
		"ProfileEvents['SystemTimeMicroseconds'] AS system_us, ProfileEvents['OSCPUWaitMicroseconds'] AS cpu_wait_us, "+
		"ProfileEvents['OSIOWaitMicroseconds'] AS io_wait_us, ProfileEvents['QueryAnalysisMicroseconds'] AS analysis_us, "+
		"ProfileEvents['QueryPlanOptimizeMicroseconds'] AS plan_optimize_us "+
		"FROM system.query_log WHERE event_date >= toDate('%s') "+
		"AND query_start_time_microseconds >= toDateTime64('%s', 6, 'UTC') "+
		"AND NOT startsWith(query, '/* telemetry diagnostics */') AND type != 'QueryStart' "+
		"ORDER BY query_duration_ms DESC LIMIT 40 FORMAT TabSeparatedWithNames",
		started.UTC().Format("2006-01-02"), started.UTC().Format("2006-01-02 15:04:05.000000"))
	dumpQueryLog := func(ctx context.Context, reason string) {
		admin := telemetry.DiagnosticFirstClient.Load()
		if admin == nil {
			fmt.Fprintf(os.Stderr, "DIAG_QUERY_LOG test=%q reason=%s unavailable=no_client\n", t.Name(), reason)
			return
		}
		flushErr := admin.Exec(ctx, marker+"SYSTEM FLUSH LOGS")
		out, err := admin.Query(ctx, marker+queryLog)
		fmt.Fprintf(os.Stderr, "DIAG_QUERY_LOG test=%q reason=%s at=%s flush_err=%v err=%v\n%s",
			t.Name(), reason, time.Now().UTC().Format(time.RFC3339Nano), flushErr, err, out)
	}
	snapshotAt := started.Add(35 * time.Second)
	if deadline, ok := testwait.MainDeadline(); ok && deadline.Add(-15*time.Second).Before(snapshotAt) {
		snapshotAt = deadline.Add(-15 * time.Second)
	}
	if deadline, ok := t.Deadline(); ok && deadline.Add(-15*time.Second).Before(snapshotAt) {
		snapshotAt = deadline.Add(-15 * time.Second)
	}
	snapshotCtx, cancelSnapshot := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		timer := time.NewTimer(time.Until(snapshotAt))
		defer timer.Stop()
		select {
		case <-snapshotCtx.Done():
			return
		case <-timer.C:
			ctx, cancel := context.WithTimeout(snapshotCtx, 5*time.Second)
			defer cancel()
			fmt.Fprintf(os.Stderr, "DIAG_SNAPSHOT_START test=%q at=%s scheduled=%s\n",
				t.Name(), time.Now().UTC().Format(time.RFC3339Nano), snapshotAt.UTC().Format(time.RFC3339Nano))
			admin := telemetry.DiagnosticFirstClient.Load()
			if admin == nil {
				fmt.Fprintf(os.Stderr, "DIAG_SNAPSHOT_UNAVAILABLE test=%q reason=no_client\n", t.Name())
				return
			}
			procs, err := admin.Query(ctx, marker+"SELECT query_id, initial_query_id, user, round(elapsed, 3) AS elapsed_seconds, "+
				"memory_usage, read_rows, read_bytes, ProfileEvents['UserTimeMicroseconds'] AS user_us, "+
				"ProfileEvents['SystemTimeMicroseconds'] AS system_us, ProfileEvents['OSCPUWaitMicroseconds'] AS cpu_wait_us, "+
				"ProfileEvents['OSIOWaitMicroseconds'] AS io_wait_us FROM system.processes "+
				"WHERE NOT startsWith(query, '/* telemetry diagnostics */') ORDER BY elapsed DESC FORMAT TabSeparatedWithNames")
			fmt.Fprintf(os.Stderr, "DIAG_PROCESSES test=%q at=%s err=%v\n%s",
				t.Name(), time.Now().UTC().Format(time.RFC3339Nano), err, procs)
			views, err := admin.Query(ctx, marker+"SELECT view, status, last_success_time, last_refresh_time, last_refresh_replica, "+
				"next_refresh_time, read_rows, read_bytes, written_rows, written_bytes, total_rows, progress, "+
				"length(exception) AS exception_bytes FROM system.view_refreshes WHERE database = 'events' FORMAT TabSeparatedWithNames")
			fmt.Fprintf(os.Stderr, "DIAG_VIEWS test=%q at=%s err=%v\n%s",
				t.Name(), time.Now().UTC().Format(time.RFC3339Nano), err, views)
			logCtx, cancelLog := context.WithTimeout(snapshotCtx, 5*time.Second)
			defer cancelLog()
			dumpQueryLog(logCtx, "pre_deadline")
		}
	}()
	t.Cleanup(func() {
		cancelSnapshot()
		<-finished
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		dumpQueryLog(ctx, "cleanup")
	})
}

func migratedStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	finishSetup := diagnosticPhase(t, "store setup")
	defer finishSetup()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

func migratedStoreNoReader(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.Migrate(t.Context(), store.Client(telemetrytest.Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	store.GrantReaders(t)
	return store
}

func migratedStoreWith(t *testing.T, options telemetrytest.Options) *telemetrytest.Store {
	t.Helper()
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

func TestStoreFixtureResetsTheDatabaseAndStreams(t *testing.T) {
	options := telemetrytest.EnvOptions()
	probe := func(t *testing.T, store *telemetrytest.Store) (string, uint64, bool) {
		t.Helper()
		tables := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE (database, name) IN (('events', 'fixture_probe'), ('control', 'fixture_probe'))")
		notifications, err := store.JS.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.JS.StreamInfo(testnatsstream.CIStream)
		if err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatal(err)
		}
		return tables, notifications.State.Msgs, err == nil
	}
	var clickHouseURL, natsURL string
	if !t.Run("dirty", func(t *testing.T) {
		store := sharedStore.Start(t, options)
		clickHouseURL, natsURL = store.URL, store.NATSURL
		store.CreateControlDatabase(t)
		for _, sql := range []string{
			"CREATE TABLE events.fixture_probe (n UInt8) ENGINE = Memory",
			"CREATE TABLE control.fixture_probe (n UInt8) ENGINE = Memory",
		} {
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.JS.Publish("notifications.legion.fixture-probe.state", []byte("fixture probe")); err != nil {
			t.Fatal(err)
		}
		if tables, messages, ci := probe(t, store); tables != "2" || messages != 1 || !ci {
			t.Fatalf("control did not see the planted state: %s tables, %d messages, CI stream present: %t", tables, messages, ci)
		}
		t.Log("control saw both planted tables, one retained notification and the CI stream")
	}) {
		t.Fatal("the dirty lease did not establish the control")
	}
	t.Run("clean", func(t *testing.T) {
		options.WithoutCI = true
		store := sharedStore.Start(t, options)
		if store.URL != clickHouseURL || store.NATSURL != natsURL {
			t.Fatal("the new lease started different servers instead of resetting the existing ones")
		}
		if tables, messages, ci := probe(t, store); tables != "0" || messages != 0 || ci {
			t.Errorf("new lease retained %s tables, %d messages, CI stream present: %t", tables, messages, ci)
		}
	})
}

func reaches(store *telemetrytest.Store, lane string) bool {
	return lane == testnatsstream.CIFilter || slices.Contains(store.Carried, lane)
}

func TestOneRecord(t *testing.T) {
	const refusedLane = "notifications.envoy.refused_message_end.>"
	options := telemetrytest.EnvOptions()
	options.NotificationLanes = []string{refusedLane}
	store := sharedStore.Start(t, options)
	store.Migrate(t)
	store.GrantReaders(t)
	counts := map[string]telemetrytest.CaseCounts{}
	dirs := append(caseDirs(t), absolute(t, filepath.Join("testdata", "refused-message-end")))
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			loaded, err := telemetrytest.LoadCase(dir)
			if err != nil {
				t.Fatal(err)
			}
			counts[dir] = loaded.DeliverTwice(t, store, telemetrytest.Direct)
		})
	}
	state := caseCount(t, counts, "daemon-state", "legion_state_events")
	if state.Envelope != 2*state.Owners {
		t.Errorf("control: the daemon's events keyed on the envelope's event_id count %d, want twice the %d owner ids: each publish carries a new event_id", state.Envelope, state.Owners)
	}
	if state.Content == 0 || state.Content >= state.Owners {
		t.Errorf("control: the daemon's events keyed on their content count %d, want more than none and fewer than the %d owner ids: the case holds two events of one content", state.Content, state.Owners)
	}
	dispatch := caseCount(t, counts, "dispatch-event", "dispatch_events")
	if dispatch.Content == 0 || dispatch.Content >= dispatch.Owners {
		t.Errorf("control: Dispatch's events keyed on their content count %d, want more than none and fewer than the %d owner ids: the case holds two events of one content", dispatch.Content, dispatch.Owners)
	}
	reached := map[string]bool{}
	for _, tables := range counts {
		for table := range tables {
			reached[table] = true
		}
	}
	for _, table := range slices.Sorted(maps.Keys(telemetrytest.TypedTables)) {
		switch lane := telemetrytest.TypedTables[table].Lane; {
		case !reaches(store, lane):
			t.Errorf("events.%s: the test stream does not capture %s", table, lane)
		case !reached[table]:
			t.Errorf("events.%s: no case reaches it, so its check reads nothing", table)
		}
	}
	for _, name := range []string{"dispatch_history", "dispatch_history_by_issue", "observation_matches", "gaps", "writer_checkpoint"} {
		if found := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+name+"'"); found != "0" {
			t.Errorf("the migrations make events.%s, which the store must not hold", name)
		}
	}
}

func caseCount(t *testing.T, counts map[string]telemetrytest.CaseCounts, name, table string) telemetrytest.TableCounts {
	t.Helper()
	n, ok := counts[absolute(t, filepath.Join("testdata", "one-record", name))][table]
	if !ok || n.Owners == 0 {
		t.Errorf("the %s case answered no count of events.%s: its subtest stopped before its controls, or its messages reach no row there", name, table)
	}
	return n
}

func caseDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("testdata", "one-record"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, absolute(t, filepath.Join("testdata", "one-record", entry.Name())))
		}
	}
	if len(dirs) == 0 {
		t.Fatal("testdata/one-record holds no case; the test would pass on nothing")
	}
	if named := os.Getenv("TELEMETRY_RIG_EVENTS"); named != "" {
		if !filepath.IsAbs(named) {
			t.Fatalf("TELEMETRY_RIG_EVENTS=%s is not an absolute path, and go test runs in the package's directory", named)
		}
		if named = filepath.Clean(named); !slices.ContainsFunc(dirs, func(dir string) bool { return telemetrytest.SameCase(dir, named) }) {
			dirs = append(dirs, named)
		}
	}
	return dirs
}

func absolute(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func count(t *testing.T, store *telemetrytest.Store, query string) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}
