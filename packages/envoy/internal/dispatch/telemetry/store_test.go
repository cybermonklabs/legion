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
	"testing"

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

// migratedStore is a store with every migration applied, its reader running and a user of each
// reader role, on the servers the environment names (telemetrytest.EnvOptions).
func migratedStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

// migratedStoreNoReader is migratedStore with no reader running: for a test that writes its rows
// as the admin login and publishes nothing on the bus.
func migratedStoreNoReader(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.Migrate(t.Context(), store.Client(telemetrytest.Schema), func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the event store's migrations: %v", err)
	}
	store.GrantReaders(t)
	return store
}

// migratedStoreWith is migratedStore on servers of its own, which telemetrytest.Start makes with
// options: for a test whose store needs another size than the shared servers'
// (telemetrytest.Options.ClickHouseMemory).
func migratedStoreWith(t *testing.T, options telemetrytest.Options) *telemetrytest.Store {
	t.Helper()
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

// The dirty lease is the control: the probe must see both tables, a retained
// notification and the CI stream before the next lease removes that state.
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

// reaches reports whether the test store's stream and durable accept a publish on the lane.
func reaches(store *telemetrytest.Store, lane string) bool {
	return lane == testnatsstream.CIFilter || slices.Contains(store.Carried, lane)
}

// c-one-record, on one store: each case is delivered twice through the direct sender, in a subtest
// of its own (telemetrytest.Case.DeliverTwice says what each way asserts, and the controls each
// case fails on). Then, from the counts the subtests answer: the daemon's events keyed on the
// envelope's event_id count twice their owner ids, since each publish carries a new one, and keyed
// on their content count fewer, since the case holds two events of one content; Dispatch's events
// keyed on their content count fewer than their owner ids; every typed table is reached by
// some case; and the store holds none of the copy and match tables. A count that is missing
// or zero fails: a subtest that stopped early answers none. The test stream adds the refused
// delivery lane; it does not change what the listener's own stream captures.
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

// caseCount is the counts of table that the case testdata/one-record/<name> answered, failing t
// where it answered none, or no owner id there.
func caseCount(t *testing.T, counts map[string]telemetrytest.CaseCounts, name, table string) telemetrytest.TableCounts {
	t.Helper()
	n, ok := counts[absolute(t, filepath.Join("testdata", "one-record", name))][table]
	if !ok || n.Owners == 0 {
		t.Errorf("the %s case answered no count of events.%s: its subtest stopped before its controls, or its messages reach no row there", name, table)
	}
	return n
}

// caseDirs are the cases under testdata/one-record and the one TELEMETRY_RIG_EVENTS names
// (packages/envoy/scripts/telemetry-rig.sh sets it), each once, as absolute paths: the named case
// is one of those where it holds the same files (telemetrytest.SameCase), as a case under Bazel's
// runfiles does the checkout's.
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

// absolute is path made absolute.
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
