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
		report, err := census(ctx, url, migrationFiles, options)
		if err != nil {
			t.Fatalf("census: %v", err)
		}
		want := 0
		for _, migration := range shippedMigrations(t) {
			if migration.Version >= sizeRuleFrom {
				want++
			}
		}
		if report.SchemaVersion != sizeRuleFrom-1 || len(report.Pending) != want {
			t.Fatalf("want a database at %d and %d pending migrations, got:\n%s", sizeRuleFrom-1, want, reportText(report))
		}
		if want == 0 {
			t.Logf("no shipped migrations from %d on", sizeRuleFrom)
		}
		for _, reason := range refusals(report) {
			if strings.Contains(reason, tableSizeRefusal) {
				t.Error(reason)
			}
		}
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
