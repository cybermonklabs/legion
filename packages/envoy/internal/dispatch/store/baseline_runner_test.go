package store

import (
	"context"
	"errors"
	"fmt"
	"math"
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

// The crafted set of the runner's baseline tests: ordinary files 10, 20, 30, 50, 60 and 80, a file
// 25 merged after both cuts with a lower version, and two baselines, 40 covering 10, 20 and 30, and
// 70 covering 10, 20, 30, 50 and 60. Each ordinary file creates a table of its own and inserts one
// row; each baseline creates the tables of the files it covers with their rows, and a table named
// for itself, so which baseline ran, and how often, is in the schema. File 20 was edited after the
// baselines pinned it, by a comment and a replaces line naming the text they pinned, so what a
// runner records of the file now differs from the pinned record in its applied text.
var (
	baselineRunnerOrdinary = []int{10, 20, 25, 30, 50, 60, 80}
	baselineRunnerCovers   = map[int][]int{40: {10, 20, 30}, 70: {10, 20, 30, 50, 60}}
)

func baselineRunnerTable(version int) string { return fmt.Sprintf("bl_f%d", version) }

func baselineRunnerCheckpoint(version int) string { return fmt.Sprintf("checkpoint_ran_%d", version) }

func baselineRunnerFileSQL(version int) string {
	table := baselineRunnerTable(version)
	return fmt.Sprintf("create table %s (id integer primary key);\ninsert into %s (id) values (1);\n", table, table)
}

func baselineRunnerName(version int) string { return fmt.Sprintf("%04d_f.up.sql", version) }

// baselineRunnerOrdinarySet is the crafted set's ordinary files, file 20 as edited where edited is
// true and as first written where it is false.
func baselineRunnerOrdinarySet(edited bool) fstest.MapFS {
	set := fstest.MapFS{}
	for _, v := range baselineRunnerOrdinary {
		text := baselineRunnerFileSQL(v)
		if v == 20 && edited {
			text = "-- replaces: " + baselineRunnerName(v) + " sha256:" + pgmigrate.Checksum([]byte(text)) + "\n" + text + "-- an edit of a comment\n"
		}
		set["migrations/"+baselineRunnerName(v)] = &fstest.MapFile{Data: []byte(text)}
	}
	return set
}

// baselineText is a baseline's text: its marker, two commits, a covers line for each of covers,
// then body.
func baselineText(covers []pgmigrate.Covered, body string) string {
	var text strings.Builder
	text.WriteString("-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) + "\n-- pgmigrate:release " + strings.Repeat("b", 40) + "\n")
	for _, c := range covers {
		text.WriteString(c.Line() + "\n")
	}
	text.WriteString(body)
	return text.String()
}

// baselineRunnerSet is the crafted set, its baselines among it, and the record each covers line
// pins, by version.
func baselineRunnerSet(t *testing.T) (fstest.MapFS, map[int]pgmigrate.Covered) {
	t.Helper()
	ordinary, err := pgmigrate.LoadBuilt(baselineRunnerOrdinarySet(false), "migrations")
	if err != nil {
		t.Fatalf("load the crafted ordinary files: %v", err)
	}
	pinned := map[int]pgmigrate.Covered{}
	for _, m := range ordinary {
		pinned[m.Version] = pgmigrate.CoveredRecord(m)
	}
	set := baselineRunnerOrdinarySet(true)
	for version, covered := range baselineRunnerCovers {
		var covers []pgmigrate.Covered
		var body strings.Builder
		for _, v := range covered {
			covers = append(covers, pinned[v])
			body.WriteString(baselineRunnerFileSQL(v))
		}
		body.WriteString("create table " + baselineRunnerCheckpoint(version) + " ();\n")
		set[fmt.Sprintf("migrations/%04d_baseline.up.sql", version)] = &fstest.MapFile{Data: []byte(baselineText(covers, body.String()))}
	}
	return set, pinned
}

type versionRow struct {
	Version  int64
	Name     *string
	Checksum *string
	Applied  *string
	At       time.Time
}

func readVersionRows(t *testing.T, store *Store) []versionRow {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), "select version, name, checksum, applied_checksum, applied_at from schema_migrations order by version")
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (versionRow, error) {
		var r versionRow
		err := row.Scan(&r.Version, &r.Name, &r.Checksum, &r.Applied, &r.At)
		return r, err
	})
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return read
}

func versionsOfRows(rows []versionRow) []int64 {
	versions := []int64{}
	for _, r := range rows {
		versions = append(versions, r.Version)
	}
	return versions
}

// checkpointsRan answers each baseline whose table the schema holds.
func checkpointsRan(t *testing.T, store *Store) []int {
	t.Helper()
	ran := []int{}
	for version := range baselineRunnerCovers {
		var exists bool
		if err := store.Pool.QueryRow(context.Background(), "select to_regclass($1) is not null", baselineRunnerCheckpoint(version)).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			ran = append(ran, version)
		}
	}
	slices.Sort(ran)
	return ran
}

// requireEveryFileOnce holds each ordinary file of versions to its table and its one row: applied
// once, by itself or by the baseline that covers it.
func requireEveryFileOnce(t *testing.T, store *Store, versions ...int) {
	t.Helper()
	for _, v := range versions {
		var count int
		if err := store.Pool.QueryRow(context.Background(), "select count(*) from "+baselineRunnerTable(v)).Scan(&count); err != nil {
			t.Errorf("file %d: %v", v, err)
			continue
		}
		if count != 1 {
			t.Errorf("file %d left %d rows, want 1", v, count)
		}
	}
}

func checkCraftedVersions(t *testing.T, store *Store, set fstest.MapFS) *pgmigrate.VersionCheck {
	t.Helper()
	ctx := context.Background()
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	check, err := pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, versionTable)
	if err != nil {
		t.Fatalf("CheckVersions: %v", err)
	}
	return check
}

// An empty table runs only the newest baseline at most the target, records exactly each covered
// file's pinned record, the edited file's first identity among them, and applies each file the
// baseline does not cover once, the late lower file included. A table that records any version
// runs no baseline: migrated file by file through the whole prefix, it records the baselines and
// leaves each earlier row as it was, applied_at included; through part of the prefix, it applies
// the files it lacks and then records the baselines; recording only a version no file has, it
// applies every file; recording no names, it gets Reconcile's fills. After each full run the set
// leaves nothing pending and refuses nothing.
func TestABaselineRunsOnlyOnAnEmptyTable(t *testing.T) {
	t.Parallel()
	set, pinned := baselineRunnerSet(t)
	without := pgmigrate.WithoutBaselines(set, "migrations")
	all := []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}
	for name, tc := range map[string]struct {
		before   func(t *testing.T, store *Store)
		ran      []int
		noFile   []int
		keepRows bool
	}{
		"an empty table": {ran: []int{70}},
		"a table migrated file by file through the whole prefix": {before: func(t *testing.T, store *Store) {
			if err := store.migrateThrough(context.Background(), without, 60); err != nil {
				t.Fatal(err)
			}
		}, keepRows: true},
		"a table migrated through part of the prefix": {before: func(t *testing.T, store *Store) {
			if err := store.migrateThrough(context.Background(), without, 20); err != nil {
				t.Fatal(err)
			}
		}, keepRows: true},
		"a table that records only a version no file has": {before: func(t *testing.T, store *Store) {
			if err := store.migrate(context.Background(), fstest.MapFS{"migrations/9999_later.up.sql": &fstest.MapFile{Data: []byte("select 1;")}}); err != nil {
				t.Fatal(err)
			}
		}, noFile: []int{9999}, keepRows: true},
		"a table whose rows record no name": {before: func(t *testing.T, store *Store) {
			if err := store.migrateThrough(context.Background(), without, 60); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Pool.Exec(context.Background(), "update schema_migrations set name = null, checksum = null, applied_checksum = null"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			if tc.before != nil {
				tc.before(t, store)
			}
			var earlier []versionRow
			if tc.keepRows {
				earlier = readVersionRows(t, store)
			}
			if err := store.migrate(context.Background(), set); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if ran := checkpointsRan(t, store); !slices.Equal(ran, append([]int{}, tc.ran...)) {
				t.Errorf("baselines that ran: %v, want %v", ran, tc.ran)
			}
			requireEveryFileOnce(t, store, baselineRunnerOrdinary...)
			rows := readVersionRows(t, store)
			want := slices.Clone(all)
			for _, v := range tc.noFile {
				want = append(want, int64(v))
			}
			if got := versionsOfRows(rows); !slices.Equal(got, want) {
				t.Errorf("schema_migrations records %v, want %v", got, want)
			}
			if len(tc.ran) > 0 {
				for _, row := range rows {
					c, ok := pinned[int(row.Version)]
					if !ok || !slices.Contains(baselineRunnerCovers[70], int(row.Version)) {
						continue
					}
					if row.Name == nil || *row.Name != c.Identity.Name || *row.Checksum != c.Identity.Checksum || *row.Applied != c.Applied {
						t.Errorf("version %d records %v %v %v, want the pinned %+v", row.Version, deref(row.Name), deref(row.Checksum), deref(row.Applied), c)
					}
				}
			}
			if tc.keepRows {
				for _, before := range earlier {
					i := slices.IndexFunc(rows, func(r versionRow) bool { return r.Version == before.Version })
					if i < 0 || deref(rows[i].Name) != deref(before.Name) || deref(rows[i].Checksum) != deref(before.Checksum) || deref(rows[i].Applied) != deref(before.Applied) || !rows[i].At.Equal(before.At) {
						t.Errorf("the earlier row %+v changed to %+v", before, rows[i])
					}
				}
			}
			check := checkCraftedVersions(t, store, set)
			if len(check.Pending) != 0 || len(check.Refusals) != 0 || !slices.Equal(check.NoFile, append([]int{}, tc.noFile...)) {
				t.Errorf("CheckVersions: pending %v, refusals %v, no file %v; want none pending or refused, no file %v", check.Pending, check.Refusals, check.NoFile, tc.noFile)
			}
			if check.OK() != (len(tc.noFile) == 0) {
				t.Errorf("CheckVersions OK = %v, want %v", check.OK(), len(tc.noFile) == 0)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

// MigrateThrough's target bounds the baselines as it bounds every file: no row above it, on an
// empty table or on one that records a version. Between the two baselines the older one runs, or
// is recorded, and the newer is neither run nor recorded; at the newer, on an empty table, it runs
// and records the older in its transaction.
func TestABaselineHoldsMigrateThroughTargets(t *testing.T) {
	t.Parallel()
	set, _ := baselineRunnerSet(t)
	without := pgmigrate.WithoutBaselines(set, "migrations")
	for _, empty := range []bool{true, false} {
		for target, want := range map[int]struct {
			ran      []int
			recorded []int64
		}{
			30:          {recorded: []int64{10, 20, 25, 30}},
			60:          {ran: []int{40}, recorded: []int64{10, 20, 25, 30, 40, 50, 60}},
			70:          {ran: []int{70}, recorded: []int64{10, 20, 25, 30, 40, 50, 60, 70}},
			math.MaxInt: {ran: []int{70}, recorded: []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}},
		} {
			t.Run(fmt.Sprintf("empty %v, target %d", empty, target), func(t *testing.T) {
				t.Parallel()
				store := openEmptyTestStore(t)
				if !empty {
					if err := store.migrateThrough(context.Background(), without, 10); err != nil {
						t.Fatal(err)
					}
					want.ran = nil
				}
				if err := store.migrateThrough(context.Background(), set, target); err != nil {
					t.Fatalf("migrate through %d: %v", target, err)
				}
				rows := readVersionRows(t, store)
				if got := versionsOfRows(rows); !slices.Equal(got, want.recorded) {
					t.Errorf("schema_migrations records %v, want %v", got, want.recorded)
				}
				for _, row := range rows {
					if target != math.MaxInt && row.Version > int64(target) {
						t.Errorf("version %d is above the target %d", row.Version, target)
					}
				}
				if ran := checkpointsRan(t, store); !slices.Equal(ran, append([]int{}, want.ran...)) {
					t.Errorf("baselines that ran: %v, want %v", ran, want.ran)
				}
			})
		}
	}
}

// Two boots on one empty table: the second is held after its preparation read the table empty, the
// first migrates the whole set, then the second goes on. Its read under the migration key finds the
// first's rows, so the baseline runs once and every covered row is there once. A boot held so while
// another records an ordinary version, as an earlier release's boot would, runs no baseline either
// and applies the rest file by file.
func TestTwoBootsOnAnEmptyTableRunTheBaselineOnce(t *testing.T) {
	t.Parallel()
	set, _ := baselineRunnerSet(t)
	without := pgmigrate.WithoutBaselines(set, "migrations")
	for name, tc := range map[string]struct {
		first func(ctx context.Context, store *Store) error
		ran   []int
	}{
		"the first boot migrates the whole set": {first: func(ctx context.Context, store *Store) error { return store.migrate(ctx, set) }, ran: []int{70}},
		"an earlier release records an ordinary version": {first: func(ctx context.Context, store *Store) error {
			return store.migrateThrough(ctx, without, 10)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			adminURL := adminDatabaseURL(t)
			url := testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_test")
			first, second := openStoreAt(t, url), openStoreAt(t, url)
			reached, proceed := make(chan struct{}), make(chan struct{})
			second.beforeBaseline = func(context.Context) error {
				close(reached)
				<-proceed
				return nil
			}
			done := make(chan error, 1)
			go func() { done <- second.migrate(ctx, set) }()
			select {
			case <-reached:
			case err := <-done:
				t.Fatalf("the second boot returned %v before it planned the baseline", err)
			}
			if err := tc.first(ctx, first); err != nil {
				t.Fatalf("the first boot: %v", err)
			}
			close(proceed)
			if err := <-done; err != nil {
				t.Fatalf("the second boot: %v", err)
			}
			if ran := checkpointsRan(t, first); !slices.Equal(ran, append([]int{}, tc.ran...)) {
				t.Errorf("baselines that ran: %v, want %v", ran, tc.ran)
			}
			requireEveryFileOnce(t, first, baselineRunnerOrdinary...)
			if got, want := versionsOfRows(readVersionRows(t, first)), []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}; !slices.Equal(got, want) {
				t.Errorf("schema_migrations records %v, want %v", got, want)
			}
		})
	}
}

func openStoreAt(t *testing.T, url string) *Store {
	t.Helper()
	store, err := Open(context.Background(), url)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store's pool to come back, so the pool closes", store.Pool.Close)
	})
	return store
}

// A baseline that fails after its first statement leaves neither that statement's table nor any
// row of schema_migrations: its statements and its records are one transaction.
func TestAFailedBaselineLeavesNoSchemaAndNoRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ordinary := fstest.MapFS{"migrations/0001_f.up.sql": &fstest.MapFile{Data: []byte(baselineRunnerFileSQL(1))}}
	loaded, err := pgmigrate.LoadBuilt(ordinary, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{
		"migrations/0001_f.up.sql":        ordinary["migrations/0001_f.up.sql"],
		"migrations/0002_baseline.up.sql": &fstest.MapFile{Data: []byte(baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(loaded[0])}, "create table checkpoint_half ();\nselect 1/0;\n"))},
	}
	store := openEmptyTestStore(t)
	err = store.migrate(ctx, set)
	if err == nil || !strings.Contains(err.Error(), "apply migration 2") || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("migrate = %v, want the baseline's failure naming version 2", err)
	}
	var exists bool
	if err := store.Pool.QueryRow(ctx, "select to_regclass('checkpoint_half') is not null").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("the failed baseline left its table")
	}
	if rows := readVersionRows(t, store); len(rows) != 0 {
		t.Errorf("schema_migrations records %v after the failed baseline, want nothing", versionsOfRows(rows))
	}
	var executeErr executeError
	if !errors.As(err, &executeErr) {
		t.Errorf("migrate = %v, want an executeError", err)
	}
}

// A historical source's applied texts are explicit inputs, not the current embedded set's policy.
// A text the retained file refuses, or a version the set lacks, is rejected before preparation.
func TestABaselineProofKeepsTheSourceRunnersAppliedTexts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := baselineRunnerOrdinarySet(true)
	firstText := pgmigrate.Checksum([]byte(baselineRunnerFileSQL(20)))
	for name, applied := range map[string]map[int]string{
		"the source runner's accepted earlier text": {20: firstText},
		"a text the retained file refuses":           {20: pgmigrate.Checksum([]byte("another text"))},
		"a version the retained set lacks":           {9999: firstText},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			err := store.MigrateSetWithAppliedTexts(ctx, set, applied)
			if name == "the source runner's accepted earlier text" {
				if err != nil {
					t.Fatal(err)
				}
				requireEveryFileOnce(t, store, baselineRunnerOrdinary...)
				for _, row := range readVersionRows(t, store) {
					if row.Version == 20 && deref(row.Applied) != firstText {
						t.Errorf("version 20 applied text = %s, want the source runner's %s", deref(row.Applied), firstText)
					}
				}
				return
			}
			if err == nil {
				t.Fatal("migration accepted an applied text the retained set refuses")
			}
			var prepared bool
			if err := store.Pool.QueryRow(ctx, "select to_regclass('schema_migrations') is not null").Scan(&prepared); err != nil {
				t.Fatal(err)
			}
			if prepared {
				t.Fatal("a refused source policy created the version table")
			}
		})
	}
}
