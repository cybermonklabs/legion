package telemetry_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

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

func migratedStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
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
