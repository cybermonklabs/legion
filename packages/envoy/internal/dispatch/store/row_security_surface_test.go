package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type rowSecurityKeyCase struct {
	Name                 string
	Tables               []string
	Seed, Move, WriteOld func(*testing.T, *Store)
	Verify               func(*testing.T, *Store, string)

	MoveNotApplicable     string
	WriteOldNotApplicable string
	MoveUnchanged         map[string]string
}

var rowSecurityKeyCaseProviders = map[string]func(*testing.T, *Store) []rowSecurityKeyCase{}

func TestEveryKeyIsItsParents(t *testing.T) {
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		requireRowSecurityExpectedKeys(t, database, fixture.Tables)
		fixture.Verify(t, database, "seed")
		if fixture.Move == nil {
			t.Logf("%v: no source moves: %s", fixture.Tables, fixture.MoveNotApplicable)
			return
		}
		before := rowSecurityKeyRows(t, database, fixture.Tables)
		fixture.Move(t, database)
		after := rowSecurityKeyRows(t, database, fixture.Tables)
		for _, table := range fixture.Tables {
			reason, stays := fixture.MoveUnchanged[table]
			switch moved := before[table] != after[table]; {
			case stays && moved:
				t.Errorf("the move changed the keys of %s, which should stay (%s)\nbefore: %s\nafter: %s", table, reason, before[table], after[table])
			case !stays && !moved:
				t.Errorf("the move left the keys of %s as they were: %s", table, before[table])
			}
		}
		requireRowSecurityExpectedKeys(t, database, fixture.Tables)
		fixture.Verify(t, database, "moved")
	})
}

func forEachRowSecurityKeyCase(t *testing.T, prove func(*testing.T, *Store, rowSecurityKeyCase)) {
	t.Helper()
	allocated := map[string][]string{}
	for name, entry := range RowSecurityClasses {
		if entry.View || !entry.Keyed() || entry.Surface != "" && !entry.Activated {
			continue
		}
		if entry.Unkeyed {
			t.Errorf("%s of the surface %s holds no key columns yet", name, entry.Surface)
		}
		allocated[entry.Surface] = append(allocated[entry.Surface], name)
	}
	if len(allocated) == 0 {
		t.Fatal("no surface owns a keyed relation")
	}
	catalog := openTestStore(t)
	requireInstalledRowSecurity(t, catalog)
	for _, surface := range slices.Sorted(maps.Keys(allocated)) {
		provider := rowSecurityKeyCaseProviders[surface]
		if provider == nil {
			slices.Sort(allocated[surface])
			t.Errorf("no key cases are registered for the surface %s, which owns %v", surface, allocated[surface])
			continue
		}
		declared := provider(t, catalog)
		requireRowSecurityKeyCoverage(t, surface, allocated[surface], declared)
		for _, declaration := range declared {
			t.Run(surface+"/"+declaration.Name, func(t *testing.T) {
				database := openTestStore(t)
				fixtures := provider(t, database)
				at := slices.IndexFunc(fixtures, func(fixture rowSecurityKeyCase) bool { return fixture.Name == declaration.Name })
				if at < 0 || !slices.Equal(fixtures[at].Tables, declaration.Tables) {
					t.Fatal("the provider declares another case for another database")
				}
				fixture := fixtures[at]
				fixture.Seed(t, database)
				for _, table := range fixture.Tables {
					if rows := countRowSecurityRows(t, database, table, "true"); rows == 0 {
						t.Errorf("the case stores no row of %s", table)
					}
				}
				if t.Failed() {
					t.FailNow()
				}
				prove(t, database, fixture)
			})
		}
	}
}

func requireRowSecurityKeyCoverage(t *testing.T, surface string, allocated []string, declared []rowSecurityKeyCase) {
	t.Helper()
	covered := map[string]string{}
	names := map[string]bool{}
	for _, fixture := range declared {
		if fixture.Name == "" || names[fixture.Name] || len(fixture.Tables) == 0 || fixture.Seed == nil || fixture.Verify == nil {
			t.Fatalf("the surface %s declares an unnamed, repeated, empty or unverified key case %q", surface, fixture.Name)
		}
		names[fixture.Name] = true
		if (fixture.Move == nil) != (fixture.MoveNotApplicable != "") {
			t.Errorf("%s/%s must have either a Move or the reason that no source of its rows moves", surface, fixture.Name)
		}
		if (fixture.WriteOld == nil) != (fixture.WriteOldNotApplicable != "") {
			t.Errorf("%s/%s must have either a WriteOld or the reason that no earlier build updates its rows", surface, fixture.Name)
		}
		if fixture.Move == nil && len(fixture.MoveUnchanged) != 0 {
			t.Errorf("%s/%s has unchanged-table reasons but no Move", surface, fixture.Name)
		}
		for table, reason := range fixture.MoveUnchanged {
			if !slices.Contains(fixture.Tables, table) || reason == "" {
				t.Errorf("%s/%s leaves %s unchanged with reason %q, want a table of the case and a reason", surface, fixture.Name, table, reason)
			}
		}
		if len(fixture.MoveUnchanged) >= len(fixture.Tables) {
			t.Errorf("%s/%s has a Move that proves none of its tables", surface, fixture.Name)
		}
		for _, table := range fixture.Tables {
			if !slices.Contains(allocated, table) {
				t.Errorf("%s/%s names %s, which is no keyed relation of the surface", surface, fixture.Name, table)
			}
			if other := covered[table]; other != "" {
				t.Errorf("%s belongs to both %s/%s and %s/%s", table, surface, other, surface, fixture.Name)
			}
			covered[table] = fixture.Name
		}
	}
	for _, table := range allocated {
		if covered[table] == "" {
			t.Errorf("no key case of the surface %s stores a row of %s", surface, table)
		}
	}
}

func countRowSecurityRows(t *testing.T, database *Store, table, where string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()+" t where "+where).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", table, err)
	}
	return rows
}

func rowSecurityMetadataOf(t *testing.T, table string) RowSecurityMetadata {
	t.Helper()
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
	if err != nil {
		t.Fatalf("read the metadata of %s: %v", table, err)
	}
	if metadata.ExpectedKeys == "" || metadata.Complete == "" || len(metadata.Columns) == 0 {
		t.Fatalf("the metadata of %s names no key, or no rule for one", table)
	}
	return metadata
}

func requireRowSecurityExpectedKeys(t *testing.T, database *Store, tables []string) {
	t.Helper()
	found, err := database.MisKeyedRowsForTest(context.Background(), tables...)
	if err != nil {
		t.Fatal(err)
	}
	for _, rows := range found {
		t.Error(rows)
	}
}

func statesItsOwnKey(table string) bool {
	entry := RowSecurityClasses[table]
	if len(entry.CustomKeyColumns) != 0 || entry.Writer {
		return false
	}
	return len(entry.Parents) == 0 || slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool {
		return strings.HasSuffix(parent.On, "t."+entry.KeyColumn())
	})
}

func rowSecurityStoredProtection(t *testing.T, database *Store, table string) (all, added []string) {
	t.Helper()
	metadata := rowSecurityMetadataOf(t, table)
	entry := RowSecurityClasses[table]
	names := slices.Clone(metadata.CopyColumns)
	for _, column := range metadata.Columns {
		names = append(names, column.Name)
	}
	if entry.Writer {
		names = append(names, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	if entry.Recipient != "" {
		names = append(names, "recipient_person", "recipient_decided")
	}
	rows, err := database.Pool.Query(context.Background(), `select attname::text, attnotnull from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attname = any($2::text[]) order by attname`, table, names)
	if err != nil {
		t.Fatalf("read the protection columns of %s: %v", table, err)
	}
	var name string
	var required bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &required}, func() error {
		all = append(all, name)
		if !required && (name != entry.KeyColumn() || !statesItsOwnKey(table)) {
			added = append(added, name)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the protection columns of %s: %v", table, err)
	}
	if len(all) != len(names) {
		t.Fatalf("%s holds the protection columns %v, want %v", table, all, names)
	}
	return all, added
}

func rowSecurityKeyRows(t *testing.T, database *Store, tables []string) map[string]string {
	t.Helper()
	return rowSecurityRows(t, database, tables, func(table string) (string, []string) {
		var keys []string
		for _, column := range rowSecurityMetadataOf(t, table).Columns {
			keys = append(keys, column.Name)
		}
		return "(select jsonb_object_agg(key, value) from jsonb_each(to_jsonb(t)) where key = any($1::text[]))", keys
	})
}

func rowSecurityRows(t *testing.T, database *Store, tables []string, shown func(table string) (string, []string)) map[string]string {
	t.Helper()
	held := make(map[string]string, len(tables))
	encoded := make([]string, len(tables))
	var batch pgx.Batch
	for index, table := range tables {
		expression, columns := shown(table)
		batch.Queue("select coalesce(jsonb_agg(shown order by shown::text), '[]')::text from (select "+expression+" as shown from "+
			pgx.Identifier{"public", table}.Sanitize()+" t) rows", columns).QueryRow(func(row pgx.Row) error {
			if err := row.Scan(&encoded[index]); err != nil {
				return fmt.Errorf("read the rows of %s: %w", table, err)
			}
			return nil
		})
	}
	if err := database.Pool.SendBatch(context.Background(), &batch).Close(); err != nil {
		t.Fatal(err)
	}
	for index, table := range tables {
		var values []json.RawMessage
		if err := json.Unmarshal([]byte(encoded[index]), &values); err != nil || len(values) == 0 {
			t.Fatalf("%s holds the rows %s (%v), want at least one", table, encoded[index], err)
		}
		held[table] = encoded[index]
	}
	return held
}
