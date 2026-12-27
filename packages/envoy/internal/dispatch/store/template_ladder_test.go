package store

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
		t.Fatalf("control: the runner on an empty version table answered %v, want the baseline's division by zero (SQLSTATE 22012), so a ladder that ran it would fail", err)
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

func TestTheLadderRunsAgainOnlyTheFileThatTimedOut(t *testing.T) {
	t.Parallel()
	admin := adminDatabaseURL(t)
	for _, way := range []struct {
		name  string
		build func(*templateLadder)
	}{
		{"a ladder as newTemplateLadder makes it", func(*templateLadder) {}},
		{"the down files' ladder", func(ladder *templateLadder) { ladder.apply = applyForTemplate }},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			ladder := ladderOver(t, admin, fstest.MapFS{
				"migrations/0001_things.up.sql": {Data: []byte(`create table things (id int primary key); create sequence tries`)},
				"migrations/0002_slow.up.sql": {Data: []byte(`set local statement_timeout = '200ms';
					create table parts (id int primary key, thing_id int references things (id));
					select pg_sleep(case nextval('tries') when 1 then 60 else 0 end)`)},
			})
			way.build(ladder)
			database := openTemplateCopy(t, admin, ladder.template(t, admin, 2))
			if got := versionsOfRows(readVersionRows(t, database)); !slices.Equal(got, []int64{1, 2}) {
				t.Errorf("the template records the versions %v, want [1 2]", got)
			}
			var tries int
			if err := database.Pool.QueryRow(t.Context(), `select last_value from tries`).Scan(&tries); err != nil {
				t.Fatal(err)
			}
			if tries < 2 {
				t.Errorf("0002_slow.up.sql ran %d times, want at least 2: once to its timeout and once to its end", tries)
			}
		})
	}
}

type beforeSessionReset func()

func (f beforeSessionReset) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "discard all" {
		f()
	}
	return ctx
}

func (beforeSessionReset) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestATemplatesFileRunsOnceWhereItsSessionResetTimesOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	migrations, err := pgmigrate.Load(fstest.MapFS{"migrations/0001_parts.up.sql": {Data: []byte(`create table parts (id int);
		create temporary sequence numbers;
		alter table parts alter column id set default nextval('numbers');
		set statement_timeout = '200ms'`)}}, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	hold := func() {}
	database := openIsolatedStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = beforeSessionReset(func() { hold() }) })
	if _, err := database.prepareVersionTable(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, database)
	reader, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hold = func() {
		if _, err := reader.Exec(ctx, `lock table parts in access share mode`); err != nil {
			t.Errorf("hold back the reset, which drops the file's temporary sequence and so the default that parts takes from it: %v", err)
		}
	}
	err = applyForTemplate(database, ctx, migrations, migrations[0])
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) || !strings.Contains(err.Error(), "discard the session's state") {
		t.Errorf("the file whose session reset times out answered %v, want the reset's statement timeout", err)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `select version from schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil || !slices.Equal(got, []int64{1}) {
		t.Errorf("the database records the versions %v (%v), want [1]", got, err)
	}
}
