package store

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// supersededDifference is the difference, "" where none, between two databases of set seeded
// alike below entry's version (seededDatabase, seedEveryTable, as compareApplyOrders seeds): one
// migrated through the rest of set with entry ignored and the rest of SupersededMigrations in
// force, so entry's text runs, and one with entry in force too, so the runner records it without
// running it. They are compared as applyOrderDifference compares two orders, leaving out what
// entry names, and index_build_declarations' owed_since and version, which each database writes at
// its own run as schema_migrations writes its recorded times.
func supersededDifference(t *testing.T, ctx context.Context, set fs.FS, entry SupersededMigration) string {
	t.Helper()
	admin := adminDatabaseURL(t)
	seeded := seededDatabase(t, ctx, migrationSubset(t, set, func(version int) bool { return version < entry.Version }), seedEveryTable(t.Logf))
	rest := []SupersededMigration{}
	for _, other := range SupersededMigrations() {
		if other.Version != entry.Version {
			rest = append(rest, other)
		}
	}
	ran, skipped := openTemplateCopy(t, admin, seeded), openTemplateCopy(t, admin, seeded)
	ran.superseded = rest
	skipped.superseded = append(slices.Clone(rest), entry)
	for which, store := range map[string]*Store{"with the entry ignored": ran, "with the entry in force": skipped} {
		if err := store.migrate(ctx, set); err != nil {
			t.Fatalf("migrate the database %s: %v", which, err)
		}
	}
	varying := runVaryingColumns{}
	for _, store := range []*Store{ran, skipped} {
		var declarations bool
		if err := store.Pool.QueryRow(ctx, "select to_regclass('index_build_declarations') is not null").Scan(&declarations); err != nil {
			t.Fatal(err)
		}
		if declarations {
			varying["index_build_declarations"] = map[string]bool{"owed_since": true, "version": true}
		}
	}
	return applyOrderDifference(t, ctx, ran, skipped, varying, entry.Differs)
}

// Each entry of the superseded list differs only in its named objects: a database that ran its
// text and one that skipped it have the same schema and rows but for what it names. Over the
// embedded set it runs on each entry; over a set of the test's own, it finds no difference where
// the later migration carries the superseded effect or the entry names each object that differs,
// and a difference naming the object where it does not.
func TestEachSupersededMigrationDiffersOnlyInItsNamedObjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, entry := range SupersededMigrations() {
		t.Run(fmt.Sprintf("the embedded set's %d", entry.Version), func(t *testing.T) {
			t.Parallel()
			if difference := supersededDifference(t, ctx, migrationFiles, entry); difference != "" {
				t.Errorf("the superseded entry %d differs in what it does not name: %s", entry.Version, difference)
			}
		})
	}
	base := map[string]string{
		"0001_things.up.sql": "create table things (id integer not null, note text, n integer)",
		"0002_rows.up.sql":   "insert into things (id, note, n) select g, 'note ' || g, g from generate_series(1, 20) g",
	}
	carried := func(later string) map[string]string {
		return map[string]string{
			"0003_things_note.up.sql": "create index things_note on things (note) where note is not null",
			"0004_marked.up.sql":      "-- pgmigrate:non-transactional\n" + later,
		}
	}
	// serial is a column added with the sequence it makes, as the guard refuses on a large table,
	// carried by a nullable column of the same name with no default, which a backfill fills.
	serial := func(column string) map[string]string {
		return map[string]string{
			"0003_s.up.sql":       "alter table things add column " + column,
			"0004_s_carry.up.sql": "alter table things add column if not exists s bigint",
		}
	}
	serialDiffers := []SupersededObject{SupersededColumn{Schema: "public", Table: "things", Name: "s"}, SupersededSequence{Schema: "public", Name: "things_s_seq"}}
	serialColumn := []SupersededObject{SupersededColumn{Schema: "public", Table: "things", Name: "s"}}
	for _, row := range []struct {
		name  string
		files map[string]string
		entry SupersededMigration
		want  []string
	}{
		{name: "carries the index", files: carried("create index concurrently if not exists things_note on things (note) where note is not null"), entry: SupersededMigration{Version: 3, By: 4}},
		{name: "without its where", files: carried("create index concurrently if not exists things_note on things (note)"), entry: SupersededMigration{Version: 3, By: 4}, want: []string{"things_note"}},
		{name: "under another name", files: carried("create index concurrently if not exists things_note2 on things (note) where note is not null"), entry: SupersededMigration{Version: 3, By: 4}, want: []string{"things_note"}},
		{name: "a type change carried by a new column", files: map[string]string{
			"0003_n_type.up.sql": "alter table things alter column n type bigint",
			"0004_n_wide.up.sql": "alter table things add column n_wide bigint",
		}, entry: SupersededMigration{Version: 3, By: 4, Differs: []SupersededObject{SupersededColumn{Schema: "public", Table: "things", Name: "n"}}}},
		{name: "a type change carried by a new column, its entry naming nothing", files: map[string]string{
			"0003_n_type.up.sql": "alter table things alter column n type bigint",
			"0004_n_wide.up.sql": "alter table things add column n_wide bigint",
		}, entry: SupersededMigration{Version: 3, By: 4}, want: []string{"    n "}},
		{name: "a rewrite with no later migration", files: map[string]string{"0003_unlogged.up.sql": "alter table things set unlogged"},
			entry: SupersededMigration{Version: 3, Differs: []SupersededObject{SupersededTable{Schema: "public", Name: "things"}}}},
		{name: "a rewrite with no later migration, its entry naming nothing", files: map[string]string{"0003_unlogged.up.sql": "alter table things set unlogged"},
			entry: SupersededMigration{Version: 3}, want: []string{"things"}},
		{name: "a primary key with no later migration", files: map[string]string{"0003_pkey.up.sql": "alter table things add constraint things_pkey primary key (id)"},
			entry: SupersededMigration{Version: 3, Differs: []SupersededObject{SupersededConstraint{Schema: "public", Table: "things", Name: "things_pkey"}}}},
		{name: "a primary key with no later migration, its entry naming nothing", files: map[string]string{"0003_pkey.up.sql": "alter table things add constraint things_pkey primary key (id)"},
			entry: SupersededMigration{Version: 3}, want: []string{"things_pkey"}},
		{name: "a bigserial column carried by a nullable one", files: serial("s bigserial"), entry: SupersededMigration{Version: 3, By: 4, Differs: serialDiffers}},
		{name: "a bigserial column carried by a nullable one, its entry naming the column alone", files: serial("s bigserial"),
			entry: SupersededMigration{Version: 3, By: 4, Differs: serialColumn}, want: []string{"things_s_seq"}},
		{name: "an identity column carried by a nullable one", files: serial("s bigint generated by default as identity"), entry: SupersededMigration{Version: 3, By: 4, Differs: serialDiffers}},
		{name: "an identity column carried by a nullable one, its entry naming the column alone", files: serial("s bigint generated by default as identity"),
			entry: SupersededMigration{Version: 3, By: 4, Differs: serialColumn}, want: []string{"things_s_seq"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			difference := supersededDifference(t, ctx, craftedSet(base, row.files), row.entry)
			if row.want == nil {
				if difference != "" {
					t.Errorf("the two databases differ, want them alike: %s", difference)
				}
				return
			}
			if difference == "" {
				t.Fatalf("the two databases are alike, want a difference naming %q", row.want)
			}
			for _, text := range row.want {
				if !strings.Contains(difference, text) {
					t.Errorf("the difference does not name %q: %s", text, difference)
				}
			}
		})
	}
}

// supersededListRefusals is one line for each entry of list that names a version set does not
// hold, or a By that set does not hold or that is not later than its Version.
func supersededListRefusals(set []pgmigrate.Migration, list []SupersededMigration) []string {
	versions := map[int]bool{}
	for _, migration := range set {
		versions[migration.Version] = true
	}
	var refusals []string
	for _, entry := range list {
		if !versions[entry.Version] {
			refusals = append(refusals, fmt.Sprintf("the superseded entry %d names no migration of the set", entry.Version))
		}
		if entry.By == 0 {
			continue
		}
		if !versions[entry.By] {
			refusals = append(refusals, fmt.Sprintf("the superseded entry %d is carried by %d, which names no migration of the set", entry.Version, entry.By))
		}
		if entry.By <= entry.Version {
			refusals = append(refusals, fmt.Sprintf("the superseded entry %d is carried by %d, which is not later", entry.Version, entry.By))
		}
	}
	return refusals
}

// Each entry of the superseded list names a version of the embedded set, and its By, where it names
// one, is a version of the set later than it; a list of the test's own whose By is not later is
// refused.
func TestEachSupersededMigrationNamesVersionsOfTheSet(t *testing.T) {
	t.Parallel()
	set := shippedMigrations(t)
	for _, refusal := range supersededListRefusals(set, SupersededMigrations()) {
		t.Error(refusal)
	}
	t.Run("a By that is not later", func(t *testing.T) {
		t.Parallel()
		own := []pgmigrate.Migration{{Version: 1}, {Version: 2}}
		refusals := supersededListRefusals(own, []SupersededMigration{{Version: 2, By: 1}, {Version: 1, By: 3}})
		for _, want := range []string{"2 is carried by 1, which is not later", "1 is carried by 3, which names no migration"} {
			if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, want) }) {
				t.Errorf("the refusals %q lack %q", refusals, want)
			}
		}
		if refusals := supersededListRefusals(own, []SupersededMigration{{Version: 1, By: 2}, {Version: 2}}); len(refusals) != 0 {
			t.Errorf("a list whose By is later is refused: %q", refusals)
		}
	})
}
