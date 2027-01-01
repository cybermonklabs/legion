package store

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

// ladderTestSet is a set of two migrations for a ladder of a test's own, the second building on
// the first, so a build through version 2 applies two migrations and one through version 1 one.
var ladderTestSet = fstest.MapFS{
	"migrations/0001_things.up.sql": {Data: []byte(`create table things (id int primary key)`)},
	"migrations/0002_parts.up.sql":  {Data: []byte(`create table parts (id int primary key, thing_id int references things (id))`)},
}

// failingBaselineSet is ladderTestSet with a baseline that fails where it runs (select 1/0),
// 0003_baseline, covering both of its files, and a file above it, 0004_more: a reader that runs the
// baseline's statements fails on it, and one that records it or leaves it out does not.
func failingBaselineSet(t *testing.T) fstest.MapFS {
	t.Helper()
	set := maps.Clone(ladderTestSet)
	ordinary, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatalf("load the files the baseline covers: %v", err)
	}
	covers := make([]pgmigrate.Covered, 0, len(ordinary))
	for _, migration := range ordinary {
		covers = append(covers, pgmigrate.CoveredRecord(migration))
	}
	set["migrations/0003_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText(covers, "select 1/0;\n"))}
	set["migrations/0004_more.up.sql"] = &fstest.MapFile{Data: []byte(`create table more (id int primary key)`)}
	return set
}

// ladderOver is a template ladder of the test's own over set, files named
// migrations/<version>_<name>.up.sql, whose templates are dropped when the test ends.
func ladderOver(t *testing.T, admin url.URL, set fstest.MapFS) *templateLadder {
	t.Helper()
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatalf("load the ladder's migrations: %v", err)
	}
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return migrations })
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(time.Now())); err != nil {
			t.Errorf("drop the ladder's templates: %v", err)
		}
	})
	return ladder
}

// A ladder applies each file of its set in order (applyAbove), so it meets a baseline on a version
// table that records every file the baseline covers, and records it as the runner records it there,
// running none of its statements. Over failingBaselineSet, whose baseline the runner fails on where
// it runs it, a rung above the baseline built from empty, one below it, and one at it built from
// the one below each build, and the two at and above it record the baseline with its own identity.
func TestTheLadderRecordsABaselineItNeverRuns(t *testing.T) {
	t.Parallel()
	set := failingBaselineSet(t)
	if err := openEmptyTestStore(t).migrate(context.Background(), set); !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
		t.Fatalf("control: the runner on an empty version table answered %v, want the baseline's division by zero (SQLSTATE %s), so a ladder that ran it would fail", err, pgerrcode.DivisionByZero)
	}
	baseline := pgmigrate.Checksum(set["migrations/0003_baseline.up.sql"].Data)
	admin := adminDatabaseURL(t)
	ladder := ladderOver(t, admin, set)
	for _, rung := range []struct {
		version int
		want    []int64
	}{
		{4, []int64{1, 2, 3, 4}},
		{2, []int64{1, 2}},
		{3, []int64{1, 2, 3}},
	} {
		rows := readVersionRows(t, openTemplateCopy(t, admin, ladder.template(t, admin, rung.version)))
		if got := versionsOfRows(rows); !slices.Equal(got, rung.want) {
			t.Errorf("the rung through %d records the versions %v, want %v", rung.version, got, rung.want)
			continue
		}
		if rung.version < 3 {
			continue
		}
		if row := rows[2]; deref(row.Name) != "0003_baseline.up.sql" || deref(row.Checksum) != baseline || deref(row.Applied) != baseline {
			t.Errorf("the rung through %d records the baseline as %s sha256:%s, applied %s, want 0003_baseline.up.sql sha256:%s, applied the same",
				rung.version, deref(row.Name), deref(row.Checksum), deref(row.Applied), baseline)
		}
	}
}

func TestTheLadderUsesABaselineInsteadOfAnOlderRung(t *testing.T) {
	t.Parallel()
	set := maps.Clone(ladderTestSet)
	things := set["migrations/0001_things.up.sql"].Data
	set["migrations/0001_things.up.sql"] = &fstest.MapFile{Data: []byte("-- replaces: 0001_things.up.sql sha256:" + pgmigrate.Checksum(things) + "\n" + string(things))}
	parts := "create table parts (id int primary key, thing_id int references things (id));"
	set["migrations/0002_parts.up.sql"] = &fstest.MapFile{Data: []byte(parts + "\nselect 1/0;")}
	files, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	covers := []pgmigrate.Covered{pgmigrate.CoveredRecord(files[0]), pgmigrate.CoveredRecord(files[1])}
	covers[0].Applied = pgmigrate.Checksum(things)
	set["migrations/0003_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText(covers, "create table things (id int primary key);\n"+parts+"\n"))}
	set["migrations/0004_more.up.sql"] = &fstest.MapFile{Data: []byte("create table more (part_id int references parts (id));")}
	admin := adminDatabaseURL(t)
	ladder := ladderOver(t, admin, set)
	ladder.useBaseline = true
	ladder.template(t, admin, 1)
	db := openTemplateCopy(t, admin, ladder.template(t, admin, 4))
	rows := readVersionRows(t, db)
	if got := versionsOfRows(rows); !slices.Equal(got, []int64{1, 2, 3, 4}) {
		t.Fatalf("versions = %v, want [1 2 3 4]", got)
	}
	migrations := ladder.migrations(t)
	for i, row := range rows {
		want := migrations[i].RecordedIdentity()
		if deref(row.Name) != want.Name || deref(row.Checksum) != want.Checksum || deref(row.Applied) != migrations[i].AppliedChecksum() {
			t.Errorf("the rung through 4 records version %d as %s sha256:%s, applied %s, want %s, applied %s, as a rung built file by file records it",
				row.Version, deref(row.Name), deref(row.Checksum), deref(row.Applied), want, migrations[i].AppliedChecksum())
		}
	}
}

func TestAStepForwardAppliesOnlyTheMigrationsThatADatabaseLacks(t *testing.T) {
	t.Parallel()
	set := maps.Clone(ladderTestSet)
	set["migrations/0003_notes.up.sql"] = &fstest.MapFile{Data: []byte("create table notes (id int primary key)")}
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	database := openEmptyTestStore(t)
	forward := func() (applied []int) {
		t.Helper()
		if err := applyAboveWith(context.Background(), database, migrations, 0, 3, func(s *Store, ctx context.Context, all []pgmigrate.Migration, migration pgmigrate.Migration) error {
			applied = append(applied, migration.Version)
			return s.applyMigration(ctx, all, migration)
		}); err != nil {
			t.Fatal(err)
		}
		return applied
	}
	if got := forward(); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("an empty database got the migrations %v, want [1 2 3]", got)
	}
	execFixture(t, t.Context(), database, "take migration 2 back", "drop table parts; delete from schema_migrations where version = 2")
	if got := forward(); !slices.Equal(got, []int{2}) {
		t.Errorf("a database without migration 2 got the migrations %v, want [2]", got)
	}
	var transactions int
	if err := database.Pool.QueryRow(t.Context(), "select count(distinct xmin::text) from schema_migrations").Scan(&transactions); err != nil {
		t.Fatal(err)
	}
	if transactions != 3 {
		t.Errorf("%d transactions recorded the 3 migrations, want one for each", transactions)
	}
}
