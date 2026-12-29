package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func baselineText(covers []pgmigrate.Covered, body string) string {
	return pgmigrate.Baseline{From: strings.Repeat("a", 40), Release: strings.Repeat("b", 40), Covers: covers}.Header() + body
}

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
	pin := pinned[20]
	file := set["migrations/"+pin.Identity.Name]
	pin.Applied = pgmigrate.Checksum(file.Data)
	pinned[20] = pin
	file.Data = fmt.Appendf(file.Data, "-- replaces: %s sha256:%s\n", pin.Identity.Name, pin.Applied)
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

// MigrateVersions applies exactly the versions it is given, so on an empty table it starts from a
// baseline only where the list holds the baseline and every version the baseline records: the
// files it covers and each older baseline. With such a list it runs the newest such baseline and
// records exactly the list, the covered files with the baseline's pinned records; with a list that
// leaves the baselines out it applies each covered file and records no baseline.
func TestMigrateVersionsRunsABaselineOnlyWhereTheListHoldsAllItRecords(t *testing.T) {
	t.Parallel()
	set, pinned := baselineRunnerSet(t)
	files, err := fs.Sub(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		listed []int
		ran    []int
	}{
		"the older baseline and the files it covers":                  {listed: []int{10, 20, 25, 30, 40}, ran: []int{40}},
		"the newest baseline, the older one and the files they cover": {listed: []int{10, 20, 25, 30, 40, 50, 60, 70}, ran: []int{70}},
		"the covered files without a baseline":                        {listed: []int{10, 20, 25, 30}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			applied, err := store.MigrateVersions(context.Background(), files, tc.listed)
			if err != nil {
				t.Fatalf("MigrateVersions %v: %v", tc.listed, err)
			}
			if got, want := slices.Sorted(slices.Values(applied)), slices.Sorted(slices.Values(tc.listed)); !slices.Equal(got, want) {
				t.Errorf("MigrateVersions answered %v, want every listed version, %v", got, want)
			}
			if ran := checkpointsRan(t, store); !slices.Equal(ran, append([]int{}, tc.ran...)) {
				t.Errorf("baselines that ran: %v, want %v", ran, tc.ran)
			}
			rows := readVersionRows(t, store)
			want := []int64{}
			for _, v := range tc.listed {
				want = append(want, int64(v))
			}
			if got := versionsOfRows(rows); !slices.Equal(got, want) {
				t.Errorf("schema_migrations records %v, want exactly the list %v", got, want)
			}
			i := slices.IndexFunc(rows, func(r versionRow) bool { return r.Version == 20 })
			if i < 0 {
				return
			}
			wantText := pinned[20].Applied
			if len(tc.ran) == 0 {
				wantText = pgmigrate.Checksum([]byte(baselineRunnerFileSQL(20)))
			}
			if got := deref(rows[i].Applied); got != wantText {
				t.Errorf("version 20 records the applied text %q, want %s", got, wantText)
			}
		})
	}
	t.Run("a listed baseline whose covered file is omitted", func(t *testing.T) {
		t.Parallel()
		store := openEmptyTestStore(t)
		if _, err := store.MigrateVersions(context.Background(), files, []int{10, 20, 25, 40}); err == nil {
			t.Error("MigrateVersions recorded baseline 40 although its covered version 30 was not selected")
		}
		if rows := versionsOfRows(readVersionRows(t, store)); !slices.Equal(rows, []int64{10, 20, 25}) {
			t.Errorf("schema_migrations records %v, want only the selected ordinary versions [10 20 25]", rows)
		}
		if ran := checkpointsRan(t, store); len(ran) != 0 {
			t.Errorf("baselines ran %v although the list omitted a covered file", ran)
		}
	})
}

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

// The second of two boots that planned the baseline from one empty table reads the table again
// under the migration key, once the first boot's baseline has committed, never before it waits for
// the key. The first boot is held inside its baseline's transaction, its statements and records
// written and the key held, until the second boot has armed its first pause for the key on its
// fake clock; only then does the first boot commit, and the test moves the second boot's clock
// once the first boot has returned. A second boot that read the table before it waited would read
// it empty and run the baseline again, failing on its first CREATE.
func TestASecondBootReadsTheTableAgainUnderTheKeyTheFirstHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set, _ := baselineRunnerSet(t)
	adminURL := adminDatabaseURL(t)
	url := testdb.DatabaseOn(t, adminURL.String(), "", "dispatch_test")
	first, second := openStoreAt(t, url), openStoreAt(t, url)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	second.locking.Clock = fake
	gate := func() (chan struct{}, func()) {
		ch, closed := make(chan struct{}), false
		open := func() {
			if !closed {
				closed = true
				close(ch)
			}
		}
		t.Cleanup(open)
		return ch, open
	}
	planned := make(chan struct{})
	proceed, openProceed := gate()
	second.beforeBaseline = func(context.Context) error {
		close(planned)
		<-proceed
		return nil
	}
	held := make(chan struct{})
	release, openRelease := gate()
	first.inBaseline = func(context.Context) error {
		close(held)
		<-release
		return nil
	}
	secondDone, firstDone := make(chan error, 1), make(chan error, 1)
	go func() { secondDone <- second.migrate(ctx, set) }()
	select {
	case <-planned:
	case err := <-secondDone:
		t.Fatalf("the second boot returned %v before it planned the baseline", err)
	}
	go func() { firstDone <- first.migrate(ctx, set) }()
	select {
	case <-held:
	case err := <-firstDone:
		t.Fatalf("the first boot returned %v before it held its baseline's transaction", err)
	}
	openProceed()
	pause := migrationLockBackoff.Next(0)
	fake.AwaitArmedAt(t, "the second boot's first pause for the migration key the first boot holds", fake.Now().Add(pause))
	openRelease()
	if err := <-firstDone; err != nil {
		t.Fatalf("the first boot: %v", err)
	}
	fake.Advance(pause)
	if err := <-secondDone; err != nil {
		t.Fatalf("the second boot: %v", err)
	}
	if ran := checkpointsRan(t, first); !slices.Equal(ran, []int{70}) {
		t.Errorf("baselines that ran: %v, want [70]", ran)
	}
	requireEveryFileOnce(t, first, baselineRunnerOrdinary...)
	if got, want := versionsOfRows(readVersionRows(t, first)), []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}; !slices.Equal(got, want) {
		t.Errorf("schema_migrations records %v, want %v", got, want)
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
	return withTestDeadline(t, store)
}

// A baseline's statements and its records commit together or not at all. The first row fails one of
// the baseline's own statements. The second fails the records once every statement has run: the
// baseline's last statement makes every insert into schema_migrations raise, so RecordBaseline
// fails after the checkpoint table and the trigger exist in the transaction. A runner that
// committed the statements before writing the records would leave both behind, and a version table
// that records nothing, on which every later boot runs the baseline's first CREATE again and fails.
func TestAFailedBaselineLeavesNoSchemaAndNoRecords(t *testing.T) {
	t.Parallel()
	ordinary := fstest.MapFS{"migrations/0001_f.up.sql": &fstest.MapFile{Data: []byte(baselineRunnerFileSQL(1))}}
	loaded, err := pgmigrate.LoadBuilt(ordinary, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		body, failure string
		executed      bool
	}{
		"one of its statements fails": {body: "create table checkpoint_half ();\nselect 1/0;\n", failure: "division by zero", executed: true},
		"its records fail after its statements ran": {body: "create table checkpoint_half ();\n" +
			"create function refuse_records() returns trigger language plpgsql as $$ begin raise exception 'the records are refused'; end $$;\n" +
			"create trigger refuse_records before insert on schema_migrations for each row execute function refuse_records();\n", failure: "the records are refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			set := fstest.MapFS{
				"migrations/0001_f.up.sql":        ordinary["migrations/0001_f.up.sql"],
				"migrations/0002_baseline.up.sql": &fstest.MapFile{Data: []byte(baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(loaded[0])}, tc.body))},
			}
			store := openEmptyTestStore(t)
			err := store.migrate(ctx, set)
			if err == nil || !strings.Contains(err.Error(), "apply migration 2") || !strings.Contains(err.Error(), tc.failure) {
				t.Fatalf("migrate = %v, want the baseline's failure naming version 2 and %q", err, tc.failure)
			}
			var table, function bool
			if err := store.Pool.QueryRow(ctx, "select to_regclass('checkpoint_half') is not null, to_regprocedure('refuse_records()') is not null").Scan(&table, &function); err != nil {
				t.Fatal(err)
			}
			if table || function {
				t.Errorf("the failed baseline left its table (%v) or its function (%v)", table, function)
			}
			if rows := readVersionRows(t, store); len(rows) != 0 {
				t.Errorf("schema_migrations records %v after the failed baseline, want nothing", versionsOfRows(rows))
			}
			var executeErr executeError
			if errors.As(err, &executeErr) != tc.executed {
				t.Errorf("migrate = %v; an executeError: %v, want %v", err, !tc.executed, tc.executed)
			}
		})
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
		"a text the retained file refuses":          {20: pgmigrate.Checksum([]byte("another text"))},
		"a version the retained set lacks":          {9999: firstText},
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

// stampedTable creates a table whose column at a baseline computes again: the baseline loads a
// fixed value and its UPDATE sets now(), as the shipped baseline loads the cut's frozen literal and
// computes graph_tuples.at again. The column is indexed, so each row the UPDATE sets is a new
// version, not a HOT one, and leaves a dead item that only an index vacuum frees. The UPDATE sets
// the first 100 of 20,000 rows, which lie on the first of the table's hundred or so pages, so a
// plain VACUUM (INDEX_CLEANUP AUTO) finds dead items on fewer than 2% of its pages and skips index
// vacuuming, as it does for graph_tuples in a grown database. The table has autovacuum off, so no
// autovacuum frees them before the test counts them.
func stampedTable(table string) string {
	return "create table " + table + " (id integer primary key, at timestamptz not null) with (autovacuum_enabled = false);\n" +
		"create index " + table + "_at on " + table + " (at);\n" +
		"insert into " + table + " (id, at) select g, '2000-01-01 00:00:00+00' from generate_series(1, 20000) g;\n"
}

// stampedTables are the tables stampedBaseline's migration creates.
var stampedTables = []string{"restamped_t", "stamped_t"}

// stampedBaseline answers a migration that creates each of stampedTables (stampedTable) and a
// baseline that covers it and sets the first 100 rows' at of each again, as files and as the loaded
// set.
func stampedBaseline(t *testing.T) (fstest.MapFS, []pgmigrate.Migration) {
	t.Helper()
	var stamped, restamp strings.Builder
	for _, table := range stampedTables {
		stamped.WriteString(stampedTable(table))
		restamp.WriteString("update " + table + " set at = now() where id <= 100;\n")
	}
	file := &fstest.MapFile{Data: []byte(stamped.String())}
	ordinary, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/0010_stamped.up.sql": file}, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseline := baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(ordinary[0])}, stamped.String()+restamp.String())
	set := fstest.MapFS{
		"migrations/0010_stamped.up.sql":  file,
		"migrations/0020_baseline.up.sql": &fstest.MapFile{Data: []byte(baseline)},
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return set, migrations
}

// The runner's vacuum of a table its baseline rewrote (vacuumRewritten) gives way to the
// background job: after the baseline's transaction rewrote restamped_t and stamped_t, S builds an
// index of stamped_t behind H's snapshot, holding SHARE UPDATE EXCLUSIVE on it, which the vacuum
// waits for until its lock_timeout of 200 ms refuses it (SQLSTATE 55P03). Where S carries the job's
// application_name, the run cancels S at the refused lock (pgmigrate.Locking.GiveWayOn) and the
// vacuum finishes on a later attempt within its retry budget of 6 s, and S's build fails with
// 57014. The control is the same build in a session of another application_name, which the run
// does not cancel: each attempt's lock wait is refused until the budget ends the vacuum, and S
// still builds.
//
//nolint:paralleltest // it holds the vacuum to a retry budget of 6 s of wall time.
func TestTheBaselineVacuumGivesWayToTheJobsBuild(t *testing.T) {
	ctx := context.Background()
	_, migrations := stampedBaseline(t)
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			store, _ := openStepTestStore(t)
			run := store.migrationRun()
			if _, err := store.prepareVersionTableWith(ctx, run, migrations); err != nil {
				t.Fatalf("prepare the version table: %v", err)
			}
			rewritten, _, err := store.executeBaselineWith(ctx, run, migrations, migrations[1])
			if want := []pgx.Identifier{{"public", "restamped_t"}, {"public", "stamped_t"}}; err != nil || !slices.EqualFunc(rewritten, want, slices.Equal) {
				t.Fatalf("the baseline's transaction rewrote %v, %v; want %v", rewritten, err, want)
			}
			built := startBuildBehindSnapshot(t, store, row.application, "stamped_t_job", "stamped_t (id)")
			run.Timeout = 200 * time.Millisecond
			run.RetryBudget = 6 * time.Second
			bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			started := time.Now()
			err = store.vacuumRewritten(bounded, run, migrations[1], rewritten)
			checkGaveWay(t, row, "the vacuum", err, time.Since(started), built)
		})
	}
}

func TestTheRunnerVacuumsTheTablesItsBaselineRewrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set, migrations := stampedBaseline(t)
	for name, tc := range map[string]struct {
		run         func(t *testing.T, store *Store)
		vacuumed    bool
		dead, tries int
	}{
		"the runner's migrate": {vacuumed: true, dead: 0, tries: 5, run: func(t *testing.T, store *Store) {
			if err := store.migrate(ctx, set); err != nil {
				t.Fatalf("migrate: %v", err)
			}
		}},
		"the baseline's transaction alone, before the runner's vacuum": {dead: 100, tries: 1, run: func(t *testing.T, store *Store) {
			if _, err := store.prepareVersionTable(ctx, migrations); err != nil {
				t.Fatal(err)
			}
			rewritten, _, err := store.executeBaselineWith(ctx, store.locking.ForRun(), migrations, migrations[1])
			if err != nil {
				t.Fatalf("run the baseline: %v", err)
			}
			if want := []pgx.Identifier{{"public", "restamped_t"}, {"public", "stamped_t"}}; !slices.EqualFunc(rewritten, want, slices.Equal) {
				t.Errorf("the baseline's transaction rewrote %v, want %v", rewritten, want)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := slices.Repeat([]int{tc.dead}, len(stampedTables))
			var found [][]int
			for range tc.tries {
				store := openEmptyTestStore(t)
				tc.run(t, store)
				dead := make([]int, 0, len(stampedTables))
				for _, table := range stampedTables {
					var vacuumed, analyzed bool
					if err := store.Pool.QueryRow(ctx, "select last_vacuum is not null, last_analyze is not null from pg_stat_user_tables where relid = $1::regclass", table).Scan(&vacuumed, &analyzed); err != nil {
						t.Fatal(err)
					}
					if vacuumed != tc.vacuumed || analyzed {
						t.Fatalf("after %s, %s was vacuumed: %t, and analyzed: %t; want vacuumed: %t, and not analyzed", name, table, vacuumed, analyzed, tc.vacuumed)
					}
					dead = append(dead, deadRowsOf(t, store, table))
				}
				if slices.Equal(dead, want) {
					return
				}
				found = append(found, dead)
			}
			t.Errorf("after %s, a vacuum of each of %v finds %v dead rows in %d tries, want %v in one of them", name, stampedTables, found, tc.tries, want)
		})
	}
}

var deadRows = regexp.MustCompile(`(\d+) (?:dead item identifiers|are dead but not yet removable)|tuples missed: (\d+) dead`)

func deadRowsOf(t *testing.T, store *Store, table string) int {
	t.Helper()
	ctx := context.Background()
	config := store.Pool.Config().ConnConfig.Copy()
	var notices []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { notices = append(notices, notice.Message) }
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "vacuum (verbose) "+table); err != nil {
		t.Fatalf("vacuum %s: %v", table, err)
	}
	for _, notice := range notices {
		if !strings.HasPrefix(notice, "finished vacuuming ") || !strings.Contains(notice, ".public."+table+`"`) {
			continue
		}
		counts := deadRows.FindAllStringSubmatch(notice, -1)
		if len(counts) < 2 {
			break
		}
		sum := 0
		for _, count := range counts {
			n, err := strconv.Atoi(count[1] + count[2])
			if err != nil {
				t.Fatal(err)
			}
			sum += n
		}
		return sum
	}
	t.Fatalf("vacuum (verbose) %s reported no dead rows of its heap; notices: %q", table, notices)
	return 0
}
