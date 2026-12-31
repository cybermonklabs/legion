package store

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Open refuses a large-table bound and a small-build budget that are not positive, and extra
// migrations holding a file of a version the embedded set carries, a file of an embedded file's name
// among them: the runner records a migration by its version, so it would apply only one of the two.
// Each refusal comes before anything connects, so the URL names no server. The options it accepts
// reach the store: a positive bound, the extra files joined to the embedded set in version order, a
// positive budget, and the test's own retired indexes; a retired index not written
// schema.table.index is refused. A store opened without them, and a Store literal, read
// LargeTableBytes and the embedded set, with no budget and no retirement of their own.
func TestOpenRefusesABoundThatIsNotPositiveAndAMigrationNameInBothSets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const unreachable = "postgres://user@127.0.0.1:1/never-opened"
	for _, bad := range []int64{0, -1} {
		if _, err := Open(ctx, unreachable, WithLargeTableBytes(bad)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("store.WithLargeTableBytes(%d)", bad)) {
			t.Errorf("Open with WithLargeTableBytes(%d): %v; want the refusal naming the option and its bound", bad, err)
		}
	}
	for _, bad := range []time.Duration{0, -time.Second} {
		if _, err := Open(ctx, unreachable, WithIndexBuildBudget(bad)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("store.WithIndexBuildBudget(%s)", bad)) {
			t.Errorf("Open with WithIndexBuildBudget(%s): %v; want the refusal naming the option and its budget", bad, err)
		}
	}
	for _, bad := range []string{"public.extra_open_id", "extra_open_id", "public..extra_open_id", "public.extra_open.extra_open_id.x"} {
		if _, err := Open(ctx, unreachable, WithRetiredIndexes(bad)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("store.WithRetiredIndexes(%q)", bad)) {
			t.Errorf("Open with WithRetiredIndexes(%q): %v; want the refusal naming the option and the entry", bad, err)
		}
	}
	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	newest := embedded[len(embedded)-1]
	for _, row := range []struct{ what, name string }{
		{"the name of an embedded migration", newest.Name},
		{"another name for an embedded migration's version", fmt.Sprintf("%d_another_name.up.sql", newest.Version)},
	} {
		extra := fstest.MapFS{row.name: {Data: []byte("create table extra_refused (id integer)")}}
		_, err := Open(ctx, unreachable, WithExtraMigrations(extra))
		if err == nil || !strings.Contains(err.Error(), row.name) || !strings.Contains(err.Error(), newest.Name) {
			t.Errorf("Open with an extra migration of %s (%s): %v; want the refusal naming it and %s", row.what, row.name, err, newest.Name)
		}
	}

	gap := len(embedded) - 1
	for gap > 0 && embedded[gap].Version-embedded[gap-1].Version < 2 {
		gap--
	}
	if gap == 0 {
		t.Fatal("the embedded set leaves no version free between two of its migrations")
	}
	between := fmt.Sprintf("%d_extra_between.up.sql", embedded[gap].Version-1)
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	const added = "29991231000001_extra_open.up.sql"
	opened, err := Open(ctx, databaseURL, WithLargeTableBytes(1), WithIndexBuildBudget(6*time.Second),
		WithExtraMigrations(fstest.MapFS{
			added:   {Data: []byte("create table extra_open (id integer)")},
			between: {Data: []byte("create table extra_between (id integer)")},
		}),
		WithRetiredIndexes("public.extra_open.extra_open_id"), WithRetiredIndexes("public.extra_open.extra_open_note"))
	if err != nil {
		t.Fatalf("Open with a positive bound and an extra migration of its own version: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the opened store's pool to come back, so the pool closes", opened.Pool.Close)
	})
	const what = "a store opened with the options"
	if got := opened.LargeTableBytes(); got != 1 {
		t.Errorf("%s reads the bound %d; want 1", what, got)
	}
	if got := opened.IndexBuildBudget(); got != 6*time.Second {
		t.Errorf("%s has the budget %v; want 6s", what, got)
	}
	if want := append(RetiredIndexes(), "public.extra_open_id", "public.extra_open_note"); !slices.Equal(retiredNamesOf(opened), want) {
		t.Errorf("%s retires %q; want %q", what, retiredNamesOf(opened), want)
	}
	for _, index := range opened.retired {
		if index.table != "extra_open" {
			t.Errorf("%s retires %s on the table %s; want extra_open", what, index.name, index.table)
		}
	}
	set, err := opened.migrationSet()
	if err != nil {
		t.Fatalf("the set of %s: %v", what, err)
	}
	if len(set) != len(embedded)+2 || set[gap].Name != between || set[gap+1].Name != embedded[gap].Name || set[len(set)-1].Name != added {
		t.Fatalf("%s applies %d migrations, %s at %d and %s last; want the embedded set's %d with %s before %s, and %s last", what, len(set), set[gap].Name, gap, set[len(set)-1].Name, len(embedded), between, embedded[gap].Name, added)
	}
	if !slices.IsSortedFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) }) {
		t.Errorf("%s applies its set out of version order", what)
	}

	plain, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open with no option: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the plain store's pool to come back, so the pool closes", plain.Pool.Close)
	})
	for what, s := range map[string]*Store{"a store opened with no option": plain, "a Store literal": {}} {
		if got := s.LargeTableBytes(); got != LargeTableBytes {
			t.Errorf("%s reads the bound %d; want LargeTableBytes, %d", what, got, LargeTableBytes)
		}
		if s.IndexBuildBudget() != 0 || !slices.Equal(retiredNamesOf(s), RetiredIndexes()) {
			t.Errorf("%s has the budget %v and retires %q; want no budget and RetiredIndexes alone", what, s.IndexBuildBudget(), retiredNamesOf(s))
		}
		set, err := s.migrationSet()
		if err != nil || len(set) != len(embedded) || &set[0] != &embedded[0] {
			t.Errorf("%s applies %d migrations (%v); want the embedded set as embeddedMigrations loaded it, %d", what, len(set), err, len(embedded))
		}
	}
}

func retiredNamesOf(s *Store) []string {
	var names []string
	for _, index := range s.retiredIndexes() {
		names = append(names, index.schema+"."+index.name)
	}
	return names
}

// onBounds gives its copy on other bounds, which MigrateOn, MigrateSetOn, RetireIndexesOn and
// BuildSearchIndexesOn run, the store's pool, its search ranking, the one place that holds since
// when each search index is missing, and each of its settings (storeSettings), and changes only
// the bounds it sets on locking. The store the test copies sets every setting, and the test
// refuses one it leaves zero, so a setting added later is checked too. It refuses a field of
// Store other than the pool, the settings, the ranking, those times, the owable set, the search
// items worker's batch size and the catch-up pass's state, which each store reads for itself. The
// control is a copy that drops one setting, which the test names.
func TestOnBoundsCarriesEverySetting(t *testing.T) {
	t.Parallel()
	hook := func(context.Context) error { return nil }
	s := &Store{Pool: &Pool{}, system: &Store{}, storeSettings: storeSettings{
		TextVersionsReachMargin:        time.Millisecond,
		SearchItemsWorkerIdle:          4 * time.Second,
		FileSearch:                     FileSearchAll,
		searchIndexStepTimeout:         5 * time.Second,
		searchIndexStepLockTimeout:     6 * time.Second,
		searchIndexStepIdleTimeout:     7 * time.Second,
		beforeSearchIndexStepCommit:    func(context.Context, pgx.Tx) error { return nil },
		afterNonTransactionalStatement: func(context.Context, *pgx.Conn) error { return nil },
		beforeBaseline:                 hook,
		readRoleName:                   "dispatch_reader_copied",
		inBaseline:                     hook,
		retirementHooks:                retirementHooks{afterDrop: func(context.Context, string) {}},
		searchIndexHooks:               searchIndexHooks{afterStatement: func(context.Context, string) error { return nil }},
		locking:                        pgmigrate.Locking{GiveWayTo: IndexBuildApplication},
		largeTableBytes:                1,
		budget:                         time.Second,
		retired:                        []retiredIndex{{schema: "public", table: "t", name: "t_k"}},
		markedBuildBytes:               tableBytes,
		migrations:                     []pgmigrate.Migration{{Version: 1, Name: "1_t.up.sql"}},
		owedIndexBuildTimeout:          2 * time.Second,
		owedIndexDropTimeout:           3 * time.Second,
		afterOwedBuildFailure:          func(context.Context, IndexName) {},
	}}
	ranking := &SearchRanking{}
	s.ranking.Store(ranking)
	c := clock.Real()
	on := s.onBounds(c, time.Minute, 2*time.Minute)
	if on.Pool != s.Pool || on.system != s.system || on.ranking.Load() != ranking {
		t.Errorf("the copy holds the pool %p, the system store %p and the ranking %p; want the store's, %p, %p and %p", on.Pool, on.system, on.ranking.Load(), s.Pool, s.system, ranking)
	}
	if times := on.searchIndexesMissing.Load(); times == nil || times != s.searchIndexesMissing.Load() {
		t.Error("the copy holds the times of the missing search indexes in a place of its own, want the store's")
	}
	fields := reflect.TypeFor[Store]()
	for i := range fields.NumField() {
		if name := fields.Field(i).Name; !slices.Contains([]string{"Pool", "storeSettings", "system", "ranking", "searchIndexesMissing", "owable", "searchItemsQueueRows", "searchItemsQueueFiles", "searchItemsQueueFilesFirst", "recipientsCatchUp", "processNamed", "processName"}, name) {
			t.Errorf("Store holds %s, which onBounds does not carry: put it in storeSettings, or carry it in onBounds and check it here", name)
		}
	}
	want := s.storeSettings
	want.locking.Clock, want.locking.Timeout, want.locking.IndexBuildTimeout = c, time.Minute, time.Minute
	want.locking.StatementTimeout, want.locking.RetryBudget = 2*time.Minute, time.Minute
	settings := reflect.TypeFor[storeSettings]()
	set, got, wanted := reflect.ValueOf(s.storeSettings), reflect.ValueOf(on.storeSettings), reflect.ValueOf(want)
	for i := range settings.NumField() {
		name := settings.Field(i).Name
		if set.Field(i).IsZero() {
			t.Errorf("the store the test copies leaves %s zero, so a copy that drops it would pass; set it", name)
		}
		if !sameSetting(got.Field(i), wanted.Field(i)) {
			t.Errorf("the copy holds %s %v; want %v", name, got.Field(i), wanted.Field(i))
		}
	}
}

func sameSetting(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Func, reflect.Map:
		return a.Pointer() == b.Pointer()
	case reflect.Slice:
		return a.Pointer() == b.Pointer() && a.Len() == b.Len()
	case reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return a.Elem().Type() == b.Elem().Type() && sameSetting(a.Elem(), b.Elem())
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameSetting(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	}
	return a.Equal(b)
}

// CheckRetiredIndexes refuses what WithRetiredIndexes' Open refuses, an entry not written
// schema.table.index, naming it, and takes entries written so, and none. The control is a check
// that takes every entry, which the bad rows fail.
func TestCheckRetiredIndexesRefusesWhatOpenRefuses(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"public.extra_open_id", "extra_open_id", "public..extra_open_id", "public.extra_open.extra_open_id.x"} {
		if err := CheckRetiredIndexes("public.extra_open.extra_open_note", bad); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", bad)) {
			t.Errorf("CheckRetiredIndexes(%q): %v; want the refusal naming the entry", bad, err)
		}
	}
	if err := CheckRetiredIndexes("public.extra_open.extra_open_id", "other.extra_open.extra_open_note"); err != nil {
		t.Errorf("CheckRetiredIndexes of two entries written schema.table.index: %v; want nil", err)
	}
	if err := CheckRetiredIndexes(); err != nil {
		t.Errorf("CheckRetiredIndexes of no entry: %v; want nil", err)
	}
}

// Open refuses a connection config that sends IndexBuildApplication as application_name, which
// only the background job's own session may carry, before it connects: where a URL key names
// application_name in any letter case, where PGAPPNAME sets it, and where the URL's options or
// PGOPTIONS sets it with -c or --, an attached -c and a name written with dashes among them, as
// PostgreSQL splits options at each space no backslash escapes and reads each switch. The refusal
// names application_name and the reserved name, though the URL names no server. A config that sets
// another application_name, by a URL key or by options, opens, and so does one whose other setting
// holds the reserved name in its value: a startup parameter's, or an options setting's whose
// escaped space keeps a -capplication_name switch inside that value. The control is an Open that
// reads only the exact key application_name, under which every refused row but the URL's lower-case
// key and PGAPPNAME answers the unreachable server's connect error; a split of options at every
// space, escaped or not, refuses the escaped-space row instead.
func TestOpenRefusesTheIndexBuildsApplicationName(t *testing.T) {
	// Not parallel: t.Setenv sets PGAPPNAME and PGOPTIONS, which pgx reads as it parses a config.
	ctx := context.Background()
	const unreachable = "postgres://user@127.0.0.1:1/never-opened"
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "application_name") || !strings.Contains(err.Error(), IndexBuildApplication) {
			t.Errorf("Open with %s: %v; want the refusal naming application_name and %s", what, err, IndexBuildApplication)
		}
	}
	options := strings.NewReplacer(" ", "%20", "=", "%3D", `\`, "%5C").Replace
	for _, setting := range []string{
		"application_name=" + IndexBuildApplication,
		"APPLICATION_NAME=" + IndexBuildApplication,
		"options=" + options("-c application_name="+IndexBuildApplication),
		"options=" + options("--application_name="+IndexBuildApplication),
		"options=" + options("-c search_path=public -capplication-name="+IndexBuildApplication),
	} {
		_, err := Open(ctx, unreachable+"?"+setting)
		refused("the URL's "+setting, err)
	}
	admin := adminDatabaseURL(t)
	for _, setting := range []string{
		"application_name=dispatch-test-other",
		"options=" + options("-c application_name=dispatch-test-other"),
		"dispatch_test.note=" + IndexBuildApplication,
		"options=" + options(`-c dispatch_test.note=other\ -capplication_name=`+IndexBuildApplication),
	} {
		other, err := Open(ctx, testdb.DatabaseOn(t, admin.String(), "", "dispatch_test", setting))
		if err != nil {
			t.Fatalf("Open with the URL's %s: %v", setting, err)
		}
		t.Cleanup(func() {
			testwait.Returns(t, "every connection of the other store's pool to come back, so the pool closes", other.Pool.Close)
		})
	}
	for _, env := range []struct{ name, value string }{
		{"PGAPPNAME", IndexBuildApplication},
		{"PGOPTIONS", "-c application_name=" + IndexBuildApplication},
	} {
		t.Setenv(env.name, env.value)
		_, err := Open(ctx, unreachable)
		refused(env.name, err)
		t.Setenv(env.name, "")
	}
}

func TestOpenRefusesAnExtraBaselineThatOmitsTheEmbeddedBaselinesCoverage(t *testing.T) {
	t.Parallel()
	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	var older *pgmigrate.Migration
	for i := len(embedded) - 1; i >= 0; i-- {
		if embedded[i].Baseline != nil {
			older = &embedded[i]
			break
		}
	}
	if older == nil {
		t.Fatal("the embedded set holds no baseline")
	}
	const ordinaryName = "29991231000001_extra_covered.up.sql"
	ordinary := fstest.MapFS{ordinaryName: {Data: []byte("select 1;\n")}}
	loaded, err := pgmigrate.LoadBuilt(ordinary, ".")
	if err != nil {
		t.Fatalf("the ordinary extra migration: %v", err)
	}
	const baselineName = "29991231000002_extra_baseline.up.sql"
	extra := fstest.MapFS{
		ordinaryName: ordinary[ordinaryName],
		baselineName: {Data: []byte(baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(loaded[0])}, "select 1;\n"))},
	}
	if _, err := pgmigrate.LoadBuilt(extra, "."); err != nil {
		t.Fatalf("the extra set on its own: %v", err)
	}
	const unreachable = "postgres://user@127.0.0.1:1/never-opened"
	_, err = Open(context.Background(), unreachable, WithExtraMigrations(extra))
	want := fmt.Sprintf("baseline %s does not cover %s as the older baseline %s does", baselineName, older.Baseline.Covers[0].Line(), older.Name)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Open with an individually valid extra baseline: %v; want the combined-set refusal %q before connecting", err, want)
	}
	combined, err := extendedMigrations(ordinary)
	if err != nil {
		t.Fatalf("the ordinary extra migration with the embedded set: %v", err)
	}
	if len(combined) != len(embedded)+1 || combined[len(combined)-1].Name != ordinaryName {
		t.Fatalf("the combined set holds %d migrations; want %d with %s last", len(combined), len(embedded)+1, ordinaryName)
	}
	for i := range embedded {
		if combined[i].AppliedAs != embedded[i].AppliedAs {
			t.Errorf("the combined set records applied text %q for %s; want the embedded set's %q", combined[i].AppliedAs, embedded[i].Name, embedded[i].AppliedAs)
		}
	}
}

// Migrate and MigrateThrough apply the store's own set (migrationSet), which Open loads once for the
// store: MigrateThrough of its first version applies that migration alone, and Migrate the rest.
// The test gives an empty database's store a set of two migrations, so neither applies the
// embedded set.
func TestMigrateAndMigrateThroughApplyTheStoresOwnSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	set, err := pgmigrate.LoadBuilt(fstest.MapFS{
		"1_own_first.up.sql":  {Data: []byte("create table own_first (id integer)")},
		"2_own_second.up.sql": {Data: []byte("create table own_second (id integer)")},
	}, ".")
	if err != nil {
		t.Fatalf("load the store's set: %v", err)
	}
	s.migrations = set
	if err := s.MigrateThrough(ctx, 1); err != nil {
		t.Fatalf("MigrateThrough(1): %v", err)
	}
	if left := existingTables(t, s, "own_first", "own_second"); !slices.Equal(left, []string{"own_first"}) {
		t.Fatalf("MigrateThrough(1) of the store's set left %v; want own_first alone", left)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if left := existingTables(t, s, "own_first", "own_second"); !slices.Equal(left, []string{"own_first", "own_second"}) {
		t.Fatalf("Migrate of the store's set left %v; want own_first and own_second", left)
	}
}

func tableBytes(ctx context.Context, q pgmigrate.Querier, table string) (int64, error) {
	bytes, _, err := tableSize(ctx, q, table)
	return bytes, err
}

// tableSize reads an ordinary table as pg_total_relation_size does, its indexes counted, with its
// relkind r, by its name as a migration writes it, qualified or not, and as pgx.Identifier writes
// it; a name that resolves to no relation reads 0 and no relkind.
func TestTableSizeReadsAnOrdinaryTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	for _, statement := range []string{
		"create table measured_plain (id integer primary key, note text)",
		"create index measured_plain_note on measured_plain (note)",
		"insert into measured_plain select i, repeat('x', 200) from generate_series(1, 2000) i",
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var want, heap int64
	if err := s.Pool.QueryRow(ctx, "select pg_total_relation_size('measured_plain'), pg_relation_size('measured_plain')").Scan(&want, &heap); err != nil {
		t.Fatalf("read the size of measured_plain: %v", err)
	}
	if want <= heap {
		t.Fatalf("measured_plain's total size %d is not past its heap's %d; want its indexes counted", want, heap)
	}
	for _, name := range []string{"measured_plain", "public.measured_plain", pgx.Identifier{"public", "measured_plain"}.Sanitize()} {
		if got, kind, err := tableSize(ctx, s.Pool, name); err != nil || got != want || kind != "r" {
			t.Errorf("tableSize(%s) = %d, %q, %v; want pg_total_relation_size's %d and r", name, got, kind, err, want)
		}
	}
	if got, kind, err := tableSize(ctx, s.Pool, "no_such_table"); err != nil || got != 0 || kind != "" {
		t.Errorf("tableSize(no_such_table) = %d, %q, %v; want 0 and no relkind", got, kind, err)
	}
}

// tableSize reads a partitioned table, relkind p, as 0, since the step refuses a marked build of it
// before it reads a size (PartitionedIndexBuildError); a leaf partition reads as an ordinary table,
// relkind r.
func TestTableSizeReadsAPartitionedTableAsPartitioned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	for _, statement := range []string{
		"create table measured (id integer not null, note text) partition by range (id)",
		"create table measured_low partition of measured for values from (0) to (1000)",
		"insert into measured select i, repeat('x', 200) from generate_series(0, 999) i",
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var low int64
	if err := s.Pool.QueryRow(ctx, "select pg_total_relation_size('measured_low')").Scan(&low); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		table string
		want  int64
		kind  string
	}{
		{"measured", 0, "p"},
		{"measured_low", low, "r"},
	} {
		if got, kind, err := tableSize(ctx, s.Pool, row.table); err != nil || got != row.want || kind != row.kind {
			t.Errorf("tableSize(%s) = %d, %q, %v; want %d and %s", row.table, got, kind, err, row.want, row.kind)
		}
	}
}
