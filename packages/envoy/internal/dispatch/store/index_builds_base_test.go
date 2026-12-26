package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Open refuses a large-table bound and a small-build budget that are not positive, and extra
// migrations holding a file of a version the embedded set carries, a file of an embedded file's name
// among them: the runner records a migration by its version, so it would apply only one of the two.
// Each refusal comes before anything connects, so the URL names no server. The options it accepts
// reach the store: a positive bound, the extra files joined to the embedded set in version order,
// a positive budget, and the names no longer owed; a store opened without them, and a Store
// literal, read LargeTableBytes and the embedded set, with no budget.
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
		WithNoLongerOwedIndexes("public.extra_open_id"), WithNoLongerOwedIndexes("public.extra_open_note"))
	if err != nil {
		t.Fatalf("Open with a positive bound and an extra migration of its own version: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the opened store's pool to come back, so the pool closes", opened.Pool.Close)
	})
	if got := opened.LargeTableBytes(); got != 1 {
		t.Errorf("a store opened with WithLargeTableBytes(1) reads the bound %d; want 1", got)
	}
	if got := opened.IndexBuildBudget(); got != 6*time.Second {
		t.Errorf("a store opened with WithIndexBuildBudget(6s) has the budget %v; want 6s", got)
	}
	if want := []string{"public.extra_open_id", "public.extra_open_note"}; !slices.Equal(opened.noLongerOwed, want) {
		t.Errorf("a store opened with WithNoLongerOwedIndexes lists %q as no longer owed; want %q", opened.noLongerOwed, want)
	}
	set, err := opened.migrationSet()
	if err != nil {
		t.Fatalf("the set of a store opened with WithExtraMigrations: %v", err)
	}
	if len(set) != len(embedded)+2 || set[gap].Name != between || set[gap+1].Name != embedded[gap].Name || set[len(set)-1].Name != added {
		t.Fatalf("a store opened with WithExtraMigrations applies %d migrations, %s at %d and %s last; want the embedded set's %d with %s before %s, and %s last", len(set), set[gap].Name, gap, set[len(set)-1].Name, len(embedded), between, embedded[gap].Name, added)
	}
	if !slices.IsSortedFunc(set, func(a, b pgmigrate.Migration) int { return cmp.Compare(a.Version, b.Version) }) {
		t.Error("a store opened with WithExtraMigrations applies its set out of version order")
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
		if s.IndexBuildBudget() != 0 || s.noLongerOwed != nil {
			t.Errorf("%s has the budget %v and lists %q as no longer owed; want no budget and none", what, s.IndexBuildBudget(), s.noLongerOwed)
		}
		set, err := s.migrationSet()
		if err != nil || len(set) != len(embedded) || &set[0] != &embedded[0] {
			t.Errorf("%s applies %d migrations (%v); want the embedded set as embeddedMigrations loaded it, %d", what, len(set), err, len(embedded))
		}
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

// tableSize reads a partitioned table, relkind p, as the sum of pg_total_relation_size over its
// partitions at every level, where pg_total_relation_size of the partitioned table itself reads 0:
// so does a partition that is partitioned in turn, over its own; a leaf partition reads as an
// ordinary table, relkind r.
func TestTableSizeSumsAPartitionedTablesPartitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	for _, statement := range []string{
		"create table measured (id integer not null, note text) partition by range (id)",
		"create table measured_low partition of measured for values from (0) to (1000)",
		"create table measured_high partition of measured for values from (1000) to (3000) partition by range (id)",
		"create table measured_high_a partition of measured_high for values from (1000) to (2000)",
		"create table measured_high_b partition of measured_high for values from (2000) to (3000)",
		"create index measured_note on measured (note)",
		"insert into measured select i, repeat('x', 200) from generate_series(0, 2999) i",
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	size := func(leaves ...string) int64 {
		t.Helper()
		var bytes int64
		if err := s.Pool.QueryRow(ctx, "select coalesce(sum(pg_total_relation_size(name::regclass)), 0)::bigint from unnest($1::text[]) name", leaves).Scan(&bytes); err != nil {
			t.Fatalf("read the size of %v: %v", leaves, err)
		}
		return bytes
	}
	if parent := size("measured"); parent != 0 {
		t.Fatalf("pg_total_relation_size(measured) = %d; want 0, a partitioned table having no storage of its own", parent)
	}
	low, highA, highB := size("measured_low"), size("measured_high_a"), size("measured_high_b")
	if low == 0 || highA == 0 || highB == 0 {
		t.Fatalf("the leaves read %d, %d and %d bytes; want each filled", low, highA, highB)
	}
	for _, row := range []struct {
		table string
		want  int64
		kind  string
	}{
		{"measured", low + highA + highB, "p"},
		{"public.measured", low + highA + highB, "p"},
		{"measured_high", highA + highB, "p"},
		{"measured_low", low, "r"},
	} {
		if got, kind, err := tableSize(ctx, s.Pool, row.table); err != nil || got != row.want || kind != row.kind {
			t.Errorf("tableSize(%s) = %d, %q, %v; want %d and %s", row.table, got, kind, err, row.want, row.kind)
		}
	}
}

// A baseline is the schema of the migrations it covers, not a later change: a drop index its text
// holds leaves an earlier marked build owed, where a later migration's drop of the index takes it
// out of the owed set.
func TestABaselinesDropIndexLeavesAnEarlierMarkedBuildOwed(t *testing.T) {
	t.Parallel()
	build := pgmigrate.Migration{Version: 1, Name: "0001_build.up.sql", NonTransactional: true, SQL: string(markedBuildText("ib_owed", "things (n)"))}
	const drop = "drop index if exists ib_owed"
	for _, row := range []struct {
		name  string
		later pgmigrate.Migration
		owed  bool
	}{
		{"a baseline whose text drops the index", pgmigrate.Migration{Version: 2, Name: "0002_baseline.up.sql", SQL: drop, Baseline: &pgmigrate.Baseline{}}, true},
		{"control: a later migration that drops the index", pgmigrate.Migration{Version: 2, Name: "0002_drop.up.sql", SQL: drop}, false},
	} {
		if _, owed := owableAt(&setTexts{set: []pgmigrate.Migration{build, row.later}}, 0, nil); owed != row.owed {
			t.Errorf("%s: the marked build of ib_owed is owed: %v, want %v", row.name, owed, row.owed)
		}
	}
}

func TestTheOwableReadsFilterFindsEachDropTheFullParseFinds(t *testing.T) {
	t.Parallel()
	full := func(sql string, index pgmigrate.RelationName) bool {
		return slices.ContainsFunc(readIndexes(sql).drops, index.Same)
	}
	for _, row := range []struct {
		later string
		index string
		drops bool
	}{
		{later: "drop index ib_spelled", drops: true},
		{later: "DROP INDEX IB_SPELLED", drops: true},
		{later: `drop index "ib_spelled"`, drops: true},
		{later: `drop index U&"ib\005Fspelled"`, drops: true},
		{later: "drop /* the build of an earlier release */ index ib_spelled", drops: true},
		{later: "drop -- the build of an earlier release\nindex ib_spelled", drops: true},
		{later: "drop index concurrently if exists ib_spelled", drops: true},
		{later: "drop index if exists public.ib_spelled", drops: true},
		{later: "drop index if exists ib_other, ib_spelled", drops: true},
		{later: "do $body$ begin drop index if exists ib_spelled; end $body$", drops: true},
		{later: "do $$ begin execute E'drop index ib_spelled'; end $$"},
		{later: "select 'drop index ib_spelled'"},
		{later: "-- drop index ib_spelled\nselect 1"},
		{later: "drop table things"},
		{later: "drop table things cascade"},
		{later: "drop schema public cascade"},
		{later: "alter index ib_spelled rename to ib_renamed"},
		{later: "alter table things rename to things_old"},
		{later: "alter index ib_spelled set schema other"},
		{later: "drop index ib_spelled_other"},
		{later: `drop index "ib""quoted"`, index: `ib"quoted`, drops: true},
		{later: `DROP INDEX IF EXISTS "ib""quoted"`, index: `ib"quoted`, drops: true},
		{later: `drop index "Ib""Quoted"`, index: `Ib"Quoted`, drops: true},
		{later: `drop index "ib""quoted"`, index: `Ib"Quoted`},
		{later: `drop index if exists public."ib""quoted"`, index: `ib"quoted`, drops: true},
		{later: `drop index if exists "public"."ib""quoted"`, index: `ib"quoted`, drops: true},
		{later: `drop index if exists ib_other, "ib""quoted"`, index: `ib"quoted`, drops: true},
		{later: `drop index U&"ib\0022quoted"`, index: `ib"quoted`, drops: true},
		{later: `drop index if exists "ib""quoted_other"`, index: `ib"quoted`},
		{later: `drop index if exists "ib""other"`, index: `ib"quoted`},
		{later: `drop index if exists other."ib""quoted"`, index: `ib"quoted`},
		{later: `drop index "Ib_Spelled"`, index: "Ib_Spelled", drops: true},
		{later: "drop index ib_spelled", index: "Ib_Spelled"},
		{later: `select 'drop index "ib""quoted"'`, index: `ib"quoted`},
	} {
		index := pgmigrate.RelationName{Name: cmp.Or(row.index, "ib_spelled")}
		texts := &setTexts{set: []pgmigrate.Migration{{Version: 1, SQL: row.later}}}
		if got, want := texts.dropsIndex(0, index), full(row.later, index); got != want || want != row.drops {
			t.Errorf("%q: the owable read finds a drop of %q: %v, the full parse: %v, want %v", row.later, index.Name, got, want, row.drops)
		}
	}
	set, err := EmbeddedVersions()
	if err != nil {
		t.Fatal(err)
	}
	texts := &setTexts{set: set}
	var builds, pairs int
	for i, migration := range set {
		built, ok := indexBuildOf(migration)
		if !ok {
			continue
		}
		builds++
		build := pgmigrate.RelationName{Schema: indexReadings.get(migration.SQL, readIndexes).build.Table.Schema, Name: built.Index}
		for later := i + 1; later < len(set); later++ {
			if set[later].Baseline != nil {
				continue
			}
			pairs++
			if got, want := texts.dropsIndex(later, build), slices.ContainsFunc(indexReadings.get(set[later].SQL, readIndexes).drops, build.Same); got != want {
				t.Errorf("%s after the marked build of %s: the owable read finds a drop: %v, the full parse: %v", set[later].Name, built.Index, got, want)
			}
		}
	}
	if builds == 0 || pairs == 0 {
		t.Errorf("the embedded set gave %d marked builds and %d later migrations to compare, want some of each", builds, pairs)
	}
}
