package store

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const tableSizeRefusal = " a table a migration touches may be"

func TestTheCensusHoldsEachClassOnBothSidesOfTheLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": {Data: []byte(`
			create table things (id integer primary key, kind text);
			insert into things select id, 'old' from generate_series(1, 1001) as g(id);
			create function keep_thing() returns trigger language plpgsql as $$ begin return new; end; $$;
		`)},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the fixture: %v", err)
	}
	url := store.Pool.Config().ConnString()

	// Keep these counts independent of BoundedWriteRows, so changing the bound fails the test.
	keys := make([]string, 1001)
	inserts := make([]string, 1000)
	for i := range keys {
		keys[i] = strconv.Itoa(i + 1)
	}
	for i := range inserts {
		inserts[i] = "(" + strconv.Itoa(i+1002) + ", 'new')"
	}
	update := func(n int) string {
		return "update things set kind = 'new' where id in (" + strings.Join(keys[:n], ", ") + ")"
	}
	for _, row := range []struct {
		name, sql  string
		catalog    string
		concurrent bool
		bounded    int
		refused    bool
		reason     string
	}{
		{
			name: "catalog only",
			sql: `alter table things rename column kind to label;
				create trigger keep_thing before insert on things for each row execute function keep_thing();`,
			catalog: "rename column and create trigger",
		},
		{
			name:       "marked non-unique concurrent index",
			sql:        "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind)",
			concurrent: true,
		},
		{name: "insert 1000 literal rows", sql: "insert into things (id, kind) values " + strings.Join(inserts, ", "), bounded: 1},
		{name: "update 1000 primary keys", sql: update(1000), bounded: 1},
		{name: "volatile default", sql: "alter table things add column sample double precision default random()", refused: true},
		{name: "non-concurrent index", sql: "create index things_kind on things (kind)", refused: true},
		{name: "update 1001 primary keys", sql: update(1001), refused: true, reason: "an update of 1,001 rows, above the 1,000 a bounded write may hold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			set["migrations/0002_candidate.up.sql"] = &fstest.MapFile{Data: []byte(row.sql)}
			for _, size := range []struct {
				name       string
				tableBytes map[string]int64
			}{
				{name: "above limit"},
				{name: "at limit", tableBytes: map[string]int64{"things": 1}},
			} {
				t.Run(size.name, func(t *testing.T) {
					report, err := census(ctx, url, set, pgmigrate.CensusOptions{TableLimit: 1, TableBytes: size.tableBytes})
					if err != nil {
						t.Fatalf("census: %v", err)
					}
					if len(report.Pending) != 1 {
						t.Fatalf("want one pending migration, got:\n%s", reportText(report))
					}
					entry := report.Pending[0]
					if len(entry.Tables) != 1 || entry.Tables[0].Name != "things" || !entry.Tables[0].Exists {
						t.Fatalf("want the existing table things, got %+v", entry.Tables)
					}
					table := entry.Tables[0]
					if entry.TableSizeExemption != row.catalog || entry.ConcurrentIndex != row.concurrent {
						t.Errorf("catalog exemption = %q, concurrent index = %t; want %q, %t", entry.TableSizeExemption, entry.ConcurrentIndex, row.catalog, row.concurrent)
					}
					if size.tableBytes != nil {
						if table.Bytes != 1 || table.Rows != 1001 || table.BoundedWrites != 0 || report.Refused() {
							t.Errorf("want all 1,001 rows counted and no refusal or bounded-write exemption at the limit:\n%s", reportText(report))
						}
						return
					}
					if table.Bytes <= report.TableLimit || table.Rows != 0 || table.BoundedWrites != row.bounded {
						t.Errorf("want things above the limit, no row count, and %d bounded writes; got %+v", row.bounded, table)
					}
					if !row.refused {
						if report.Refused() {
							t.Errorf("want no refusal:\n%s", reportText(report))
						}
						return
					}
					if got := entry.Refusals; len(got) != 1 || !strings.HasPrefix(got[0], "things is ") ||
						!strings.Contains(got[0], "above the 1 bytes"+tableSizeRefusal) || !strings.Contains(got[0], row.reason) {
						t.Errorf("want a size refusal for things with detail %q, got %q", row.reason, got)
					}
				})
			}
		})
	}
}

// sizeRuleFrom is one more than the last migration shipped before the size rule was added.
const sizeRuleFrom = 20261201075934

// TestEveryMigrationSinceTheSizeRuleChangesNoRecordedLargeTableInPlace takes the census of each
// shipped migration from sizeRuleFrom on at the sizes the table records give, each table whose
// record sets over_census_limit one byte above pgmigrate.CensusTableLimit, and fails on every
// refusal on size. It takes each migration's census alone, in version order, over a store that has
// applied every migration before it, and applies the migration before it takes the next one's:
// the census the deploy of the release that carries the migration takes, since a migration's
// header names the release that must be applied before its own
// (20261201081635_graph_supertags_check_ci_repo's names legion-envoy-v35.69.0). One census with
// all of them pending would read a statement off the census's keep-on list, such as
// 20261202010918_pull_request_link_reads's `create sequence`, pending ahead of the migrations after
// it, and take their size exemptions (cmd/dispatch/README.md, "Pre-deploy census"), which no
// deploy's census does. The second subtest plants a migration the census must refuse on size, the
// check's negative control.
func TestEveryMigrationSinceTheSizeRuleChangesNoRecordedLargeTableInPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set, err := tables.Load(os.DirFS("../../../../.."))
	if err != nil {
		t.Fatalf("load table records: %v", err)
	}
	options := pgmigrate.CensusOptions{TableBytes: map[string]int64{}}
	for name, record := range set.Records {
		if record.OverCensusLimit {
			options.TableBytes[name] = pgmigrate.CensusTableLimit + 1
		}
	}
	store := openMigratedTestStore(t, sizeRuleFrom-1)
	url := store.Pool.Config().ConnString()
	t.Run("shipped migrations", func(t *testing.T) {
		// A store of its own: this subtest moves it forward, and the control below takes its census
		// over store, at sizeRuleFrom-1.
		deployed := openMigratedTestStore(t, sizeRuleFrom-1)
		deployedURL := deployed.Pool.Config().ConnString()
		migrations := shippedMigrations(t)
		applied, judged := sizeRuleFrom-1, 0
		for _, migration := range migrations {
			if migration.Version < sizeRuleFrom {
				continue
			}
			report, err := census(ctx, deployedURL, migrationsThrough(t, migration.Version), options)
			if err != nil {
				t.Fatalf("census through %s: %v", migration.Name, err)
			}
			if report.SchemaVersion != applied || len(report.Pending) != 1 || report.Pending[0].Migration.Version != migration.Version {
				t.Fatalf("want a database at %d and %s alone pending, got:\n%s", applied, migration.Name, reportText(report))
			}
			for _, reason := range refusals(report) {
				if strings.Contains(reason, tableSizeRefusal) {
					t.Error(reason)
				}
			}
			if err := deployed.applyMigration(ctx, migrations, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			applied = migration.Version
			judged++
		}
		t.Logf("took the census of %d shipped migrations from %d on, each alone", judged, sizeRuleFrom)
	})

	t.Run("volatile default on a recorded large table", func(t *testing.T) {
		const table = "events"
		if options.TableBytes[table] <= pgmigrate.CensusTableLimit {
			t.Fatalf("the record for %s must mark it above the limit for this control", table)
		}
		files := migrationsThrough(t, sizeRuleFrom-1)
		name := fmt.Sprintf("%d_size_rule_control", sizeRuleFrom)
		files["migrations/"+name+".up.sql"] = &fstest.MapFile{Data: []byte("alter table " + table + " add column sample double precision default random()")}
		files["migrations/"+name+".census.sql"] = &fstest.MapFile{Data: []byte("select 0")}
		report, err := census(ctx, url, files, options)
		if err != nil {
			t.Fatalf("census: %v", err)
		}
		if got := refusals(report); len(got) != 1 || !strings.HasPrefix(got[0], name+".up.sql: "+table+" is ") || !strings.Contains(got[0], tableSizeRefusal) {
			t.Fatalf("want the planted migration refused on the size of %s, got:\n%s", table, reportText(report))
		}
	})
}
