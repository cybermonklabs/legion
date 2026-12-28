package telemetry_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var sharedStore telemetrytest.SharedStore

func TestMain(m *testing.M) {
	os.Exit(testwait.Run(m))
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

func migrateThrough(t *testing.T, store *telemetrytest.Store, version int) []int {
	t.Helper()
	applied, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), version+1)
	if err != nil {
		t.Fatalf("apply the migrations through %d: %v", version, err)
	}
	return applied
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

var oneRecordParts = [4]map[string][]string{
	{
		"ci-job":                  {"ci_jobs", "ci_markers"},
		"ci-run":                  {"ci_runs"},
		"github-delivery":         {"github_deliveries"},
		"github-merge-state-copy": {"github_deliveries"},
		"github-rate":             {"github_rate"},
		"github-review-body":      {"github_deliveries"},
	},
	{
		"dispatch-event":      {"dispatch_events"},
		"refused-message-end": {"envoy_delivery_ends"},
	},
	{
		"daemon-state":    {"legion_state_events"},
		"dispatch-record": {"dispatch_records"},
	},
	{
		"design-gate":   {"legion_state_events"},
		"worker-events": {"legion_worker_events"},
		"worker-lane":   {"legion_worker_events"},
	},
}

var oneRecordControls = map[string]func(*testing.T, telemetrytest.CaseCounts){
	"daemon-state": func(t *testing.T, counts telemetrytest.CaseCounts) {
		state := caseCount(t, counts, "daemon-state", "legion_state_events")
		if state.Envelope != 2*state.Owners {
			t.Errorf("control: the daemon's events keyed on the envelope's event_id count %d, want twice the %d owner ids: each publish carries a new event_id", state.Envelope, state.Owners)
		}
		if state.Content == 0 || state.Content >= state.Owners {
			t.Errorf("control: the daemon's events keyed on their content count %d, want more than none and fewer than the %d owner ids: the case holds two events of one content", state.Content, state.Owners)
		}
	},
	"dispatch-event": func(t *testing.T, counts telemetrytest.CaseCounts) {
		dispatch := caseCount(t, counts, "dispatch-event", "dispatch_events")
		if dispatch.Content == 0 || dispatch.Content >= dispatch.Owners {
			t.Errorf("control: Dispatch's events keyed on their content count %d, want more than none and fewer than the %d owner ids: the case holds two events of one content", dispatch.Content, dispatch.Owners)
		}
	},
}

func TestOneRecord(t *testing.T) {
	oneRecord(t, 0)
}

func TestOneRecordPart2(t *testing.T) {
	oneRecord(t, 1)
}

func TestOneRecordPart3(t *testing.T) {
	oneRecord(t, 2)
}

func TestOneRecordPart4(t *testing.T) {
	oneRecord(t, 3)
}

func oneRecord(t *testing.T, part int) {
	t.Helper()
	const refusedLane = "notifications.envoy.refused_message_end.>"
	dirs := oneRecordDirs(t, part)
	options := telemetrytest.EnvOptions()
	options.NotificationLanes = []string{refusedLane}
	options.KeepSchema = true
	store := sharedStore.Start(t, options)
	for what, query := range map[string]string{
		"filled":  "SELECT arrayStringConcat(arraySort(groupUniqArray(table)), ' ') FROM system.parts WHERE active AND database = 'events' AND table != 'legion_schema_versions'",
		"control": "SELECT count() FROM system.databases WHERE name = 'control'",
		"view":    "SELECT cityHash64(as_select) FROM system.tables WHERE database = 'events' AND name = 'github_rate_mv'",
	} {
		t.Logf("PROBE part %d %s [%s]", part+1, what, strings.TrimSpace(store.Query(t, telemetrytest.Admin, query)))
	}
	store.Migrate(t)
	store.GrantReaders(t)
	for _, dir := range dirs {
		name, ran := filepath.Base(dir), false
		stored := strings.HasPrefix(dir, absolute(t, "testdata")+string(filepath.Separator))
		var counts telemetrytest.CaseCounts
		t.Run(name, func(t *testing.T) {
			ran = true
			loaded, err := telemetrytest.LoadCase(dir)
			if err != nil {
				t.Fatal(err)
			}
			counts = loaded.DeliverTwice(t, store, telemetrytest.Direct)
			want := oneRecordParts[part][name]
			if got := slices.Sorted(maps.Keys(counts)); stored && !slices.Equal(got, want) {
				t.Errorf("the case %s reaches the tables %v of events, and oneRecordParts names %v for it", name, got, want)
			}
		})
		if !ran {
			t.Errorf("part %d did not run its case %s: check the -test.run and -test.skip filters", part+1, name)
		}
		if control := oneRecordControls[name]; control != nil && stored {
			control(t, counts)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(telemetrytest.TypedTables)) {
		if lane := telemetrytest.TypedTables[table].Lane; !reaches(store, lane) {
			t.Errorf("events.%s: the test stream does not capture %s", table, lane)
		}
	}
	for _, name := range []string{"dispatch_history", "dispatch_history_by_issue", "observation_matches", "gaps", "writer_checkpoint"} {
		if found := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+name+"'"); found != "0" {
			t.Errorf("the migrations make events.%s, which the store must not hold", name)
		}
	}
}

func oneRecordDirs(t *testing.T, part int) []string {
	t.Helper()
	partOf, tables := map[string]int{}, map[string]bool{}
	for index, cases := range oneRecordParts {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			if other, twice := partOf[name]; twice {
				t.Fatalf("parts %d and %d both name the case %s", other+1, index+1, name)
			}
			partOf[name] = index
			for _, table := range cases[name] {
				tables[table] = true
			}
		}
	}
	for _, table := range slices.Sorted(maps.Keys(telemetrytest.TypedTables)) {
		if !tables[table] {
			t.Errorf("events.%s: no case names it, so none has to reach it", table)
		}
	}
	var selected []string
	found := map[string]bool{}
	for _, dir := range append(caseDirs(t), absolute(t, filepath.Join("testdata", "refused-message-end"))) {
		name := filepath.Base(dir)
		found[name] = true
		index, named := partOf[name]
		if !named {
			index = len(oneRecordParts) - 1
		}
		if index == part {
			selected = append(selected, dir)
		}
	}
	for _, name := range slices.Concat(slices.Sorted(maps.Keys(partOf)), slices.Sorted(maps.Keys(oneRecordControls))) {
		if !found[name] {
			t.Errorf("a part or a control names the case %s, which testdata does not hold", name)
		}
	}
	return selected
}

func caseCount(t *testing.T, counts telemetrytest.CaseCounts, name, table string) telemetrytest.TableCounts {
	t.Helper()
	n, ok := counts[table]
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
