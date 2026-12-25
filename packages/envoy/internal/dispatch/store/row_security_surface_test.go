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

// A rowSecurityKeyCase plants the rows of its tables in a migrated database of its own and says what
// each of them belongs to. A phase that the case leaves out, or a table that a phase leaves alone,
// carries the reason, and the runner holds each such table to that reason.
type rowSecurityKeyCase struct {
	Name                 string
	Tables               []string
	Seed, Move, WriteOld func(*testing.T, *Store)
	Verify               func(*testing.T, *Store, string)

	// MoveNotApplicable and WriteOldNotApplicable say why Move or WriteOld is nil.
	MoveNotApplicable     string
	WriteOldNotApplicable string
	// MoveUnchanged says why Move leaves the keys of a table as they are.
	MoveUnchanged map[string]string
	// WriteOldUnwritten says why no earlier build updates a row of a table.
	WriteOldUnwritten map[string]string
}

var rowSecurityKeyCaseProviders = map[string]func(*testing.T, *Store) []rowSecurityKeyCase{}

// registerRowSecurityKeyCases gives the key proofs the cases of one work surface. provider declares
// them and writes nothing: each case's Seed writes its rows, once, in the case's own database.
func registerRowSecurityKeyCases(surface string, provider func(*testing.T, *Store) []rowSecurityKeyCase) {
	if surface == "" || provider == nil || rowSecurityKeyCaseProviders[surface] != nil {
		panic("row security key cases require a distinct surface and a provider")
	}
	rowSecurityKeyCaseProviders[surface] = provider
}

func TestEveryKeyIsItsParents(t *testing.T) {
	t.Parallel()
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

func TestTheKeyFillFillsEveryStoredRow(t *testing.T) {
	t.Parallel()
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		stamped := rowSecurityKeyRows(t, database, fixture.Tables)
		stripRowSecurityProtection(t, database, fixture.Tables)
		fillRowSecurityKeys(t, database)
		requireRowSecurityExpectedKeys(t, database, fixture.Tables)
		filled := rowSecurityKeyRows(t, database, fixture.Tables)
		for _, table := range fixture.Tables {
			if stamped[table] != filled[table] {
				t.Errorf("the fill gives the rows of %s other keys than their writes did\nwritten: %s\nfilled: %s", table, stamped[table], filled[table])
			}
		}
		fixture.Verify(t, database, "filled")
	})
}

func TestTheKeyFillChangesNothingElse(t *testing.T) {
	t.Parallel()
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		stripRowSecurityProtection(t, database, fixture.Tables)
		before := rowSecurityContentRows(t, database, fixture.Tables)
		fillRowSecurityKeys(t, database)
		filled := rowSecurityContentRows(t, database, fixture.Tables)
		for _, table := range fixture.Tables {
			if before[table] != filled[table] {
				t.Errorf("the fill changed more than the keys of %s\nbefore: %s\nafter: %s", table, before[table], filled[table])
			}
		}
		if fixture.WriteOld == nil {
			t.Logf("%v: no earlier build updates these rows: %s", fixture.Tables, fixture.WriteOldNotApplicable)
			return
		}
		fixture.WriteOld(t, database)
		requireRowSecurityWrites(t, fixture, filled, rowSecurityContentRows(t, database, fixture.Tables))
	})
}

func TestAnUnfilledRowTakesTheOldWritersUpdates(t *testing.T) {
	t.Parallel()
	t.Run("legacy-message-update", oldWriterUpdatesUnfilledMessage)
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		if fixture.WriteOld == nil {
			t.Logf("%v: no earlier build updates these rows: %s", fixture.Tables, fixture.WriteOldNotApplicable)
			return
		}
		stripRowSecurityProtection(t, database, fixture.Tables)
		before := rowSecurityContentRows(t, database, fixture.Tables)
		fixture.WriteOld(t, database)
		requireRowSecurityWrites(t, fixture, before, rowSecurityContentRows(t, database, fixture.Tables))
		written := slices.DeleteFunc(slices.Clone(fixture.Tables), func(table string) bool {
			_, unwritten := fixture.WriteOldUnwritten[table]
			return unwritten
		})
		requireRowSecurityExpectedKeys(t, database, written)
		fixture.Verify(t, database, "old-write")
	})
}

func forEachRowSecurityKeyCase(t *testing.T, prove func(*testing.T, *Store, rowSecurityKeyCase)) {
	t.Helper()
	allocated := map[string][]string{}
	for name, entry := range RowSecurityClasses {
		if entry.Surface == "" || !entry.Keyed() || entry.View {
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
				t.Parallel()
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
		for phase, reasons := range map[string]map[string]string{"Move": fixture.MoveUnchanged, "WriteOld": fixture.WriteOldUnwritten} {
			for table, reason := range reasons {
				if !slices.Contains(fixture.Tables, table) || reason == "" {
					t.Errorf("%s/%s leaves %s out of its %s with the reason %q, want a table of the case and a reason", surface, fixture.Name, table, phase, reason)
				}
			}
			if len(reasons) >= len(fixture.Tables) {
				t.Errorf("%s/%s has a %s that proves none of its tables", surface, fixture.Name, phase)
			}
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

func requireRowSecurityWrites(t *testing.T, fixture rowSecurityKeyCase, before, after map[string]string) {
	t.Helper()
	for _, table := range fixture.Tables {
		reason, unwritten := fixture.WriteOldUnwritten[table]
		switch written := before[table] != after[table]; {
		case unwritten && written:
			t.Errorf("the earlier build's writes changed %s, which none should (%s)\nbefore: %s\nafter: %s", table, reason, before[table], after[table])
		case !unwritten && !written:
			t.Errorf("the earlier build's writes left %s as it was: %s", table, before[table])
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
	for _, table := range tables {
		metadata := rowSecurityMetadataOf(t, table)
		stored := make([]string, len(metadata.Columns))
		expected := make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
			expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
		}
		differs := "(" + strings.Join(stored, ", ") + ") is distinct from (select " + strings.Join(expected, ", ") + " from (" + metadata.ExpectedKeys + ") k)"
		if len(stored) == 1 {
			differs = stored[0] + " is distinct from (select " + expected[0] + " from (" + metadata.ExpectedKeys + ") k)"
		}
		if rows := countRowSecurityRows(t, database, table, differs); rows != 0 {
			t.Errorf("%d rows of %s hold other keys than their parents give them: %s", rows, table, rowSecurityKeyRows(t, database, []string{table})[table])
		}
		if rows := countRowSecurityRows(t, database, table, "("+metadata.Complete+") is not true"); rows != 0 {
			t.Errorf("%d rows of %s have no complete key: %s", rows, table, rowSecurityKeyRows(t, database, []string{table})[table])
		}
	}
}

// statesItsOwnKey says whether a row of the table states its project itself, in a column that a
// writer fills, so that nothing else could give it back.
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
	if slices.Contains([]string{"asks", "comments", "messages"}, table) {
		names = append(names, "previous_project_key", "previous_parties")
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

// stripRowSecurityProtection leaves the rows as an earlier build stored them, before their tables
// had the columns that the row-security migrations add, and with no fill begun.
func stripRowSecurityProtection(t *testing.T, database *Store, tables []string) {
	t.Helper()
	ctx := context.Background()
	stripped := map[string][]string{}
	for _, table := range tables {
		if _, added := rowSecurityStoredProtection(t, database, table); len(added) != 0 && RowSecurityClasses[table].PartitionOf == "" {
			stripped[table] = added
		}
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
			return err
		}
		for _, table := range slices.Sorted(maps.Keys(stripped)) {
			assignments := make([]string, len(stripped[table]))
			for index, column := range stripped[table] {
				assignments[index] = pgx.Identifier{column}.Sanitize() + " = null"
			}
			if _, err := tx.Exec(ctx, "update "+pgx.Identifier{"public", table}.Sanitize()+" set "+strings.Join(assignments, ", ")); err != nil {
				return fmt.Errorf("take the keys from %s: %w", table, err)
			}
		}
		_, err := tx.Exec(ctx, "delete from public.key_fills")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range slices.Sorted(maps.Keys(stripped)) {
		if countRowSecurityRows(t, database, table, "("+rowSecurityMetadataOf(t, table).Complete+") is not true") == 0 {
			t.Errorf("every row of %s has a complete key without the columns %v, so nothing is left to fill", table, stripped[table])
		}
	}
}

func fillRowSecurityKeys(t *testing.T, database *Store) {
	t.Helper()
	ctx := context.Background()
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || !done {
		t.Fatalf("KeyFillsDone answers %t (%v) after the fill, want true", done, err)
	}
}

func rowSecurityContentRows(t *testing.T, database *Store, tables []string) map[string]string {
	t.Helper()
	return rowSecurityRows(t, database, tables, func(table string) (string, []string) {
		all, _ := rowSecurityStoredProtection(t, database, table)
		return "to_jsonb(t) - $1::text[]", all
	})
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
	held := map[string]string{}
	for _, table := range tables {
		expression, columns := shown(table)
		var rows string
		if err := database.Pool.QueryRow(context.Background(), "select coalesce(jsonb_agg(shown order by shown::text), '[]')::text from (select "+expression+" as shown from "+pgx.Identifier{"public", table}.Sanitize()+" t) rows", columns).Scan(&rows); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		var values []json.RawMessage
		if err := json.Unmarshal([]byte(rows), &values); err != nil || len(values) == 0 {
			t.Fatalf("%s holds the rows %s (%v), want at least one", table, rows, err)
		}
		held[table] = rows
	}
	return held
}
