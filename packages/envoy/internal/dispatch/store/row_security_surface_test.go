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

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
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

func registerRowSecurityKeyCases(surface string, provider func(*testing.T, *Store) []rowSecurityKeyCase) {
	if surface == "" || provider == nil || rowSecurityKeyCaseProviders[surface] != nil {
		panic("row security key cases require a distinct surface and a provider")
	}
	rowSecurityKeyCaseProviders[surface] = provider
}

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

func TestTheKeyFillFillsEveryStoredRow(t *testing.T) {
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
	forEachRowSecurityKeyCase(t, func(t *testing.T, database *Store, fixture rowSecurityKeyCase) {
		stripRowSecurityProtection(t, database, fixture.Tables)
		before := rowSecurityContentRows(t, database, fixture.Tables)
		fillRowSecurityKeys(t, database)
		requireRowSecurityExpectedKeys(t, database, fixture.Tables)
		fixture.Verify(t, database, "filled")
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
		for _, table := range fixture.Tables {
			metadata := rowSecurityMetadataOf(t, table)
			if wrong := countRowSecurityRows(t, database, table, "("+metadata.Complete+") and "+rowSecurityExpectedKeyDifferenceSQL(metadata)); wrong != 0 {
				t.Errorf("before the fill, %d rows of %s hold a complete key other than their parents give them: %s", wrong, table, rowSecurityKeyRows(t, database, []string{table})[table])
			}
		}
		fillRowSecurityKeys(t, database)
		requireRowSecurityExpectedKeys(t, database, fixture.Tables)
		fixture.Verify(t, database, "old-write")
	})
}

func forEachRowSecurityKeyCase(t *testing.T, prove func(*testing.T, *Store, rowSecurityKeyCase)) {
	t.Helper()
	allocated := map[string][]string{}
	for name, entry := range RowSecurityClasses {
		if entry.View || !entry.Keyed() || entry.TargetOnly || entry.Surface != "" && !entry.Activated {
			continue
		}
		if entry.Unkeyed {
			t.Errorf("%s of the surface %s holds no key columns yet", name, entry.Surface)
		}
		allocated[entry.Surface] = append(allocated[entry.Surface], name)
	}
	targets := targetOnlyRelations(RowSecurityClasses)
	for name, entry := range RowSecurityClasses {
		if entry.View || !entry.Keyed() || !entry.TargetOnly && entry.Surface != "" && !entry.Activated {
			continue
		}
		home := slices.Contains(allocated[entry.Surface], name)
		target := slices.Contains(targets, name)
		if home == target || target != entry.TargetOnly {
			t.Errorf("%s has home-key coverage=%t and target-only coverage=%t, want exactly its canonical proof population", name, home, target)
		}
	}
	if len(allocated) == 0 {
		t.Fatal("no surface owns a keyed relation")
	}
	catalog := openTestStore(t)
	requireInstalledRowSecurity(t, catalog)
	slots := make(chan struct{}, 2)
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
				slots <- struct{}{}
				t.Cleanup(func() { <-slots })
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

func requireRowSecurityWrites(t *testing.T, fixture rowSecurityKeyCase, before, after map[string]string) {
	t.Helper()
	for _, table := range fixture.Tables {
		if before[table] == after[table] {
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
	type keyCounts struct {
		table               string
		differs, incomplete int
	}
	counts := make([]keyCounts, len(tables))
	var batch pgx.Batch
	for index, table := range tables {
		metadata := rowSecurityMetadataOf(t, table)
		differs := rowSecurityExpectedKeyDifferenceSQL(metadata)
		counts[index].table = table
		batch.Queue("select count(*) filter (where " + differs + "), count(*) filter (where (" + metadata.Complete + ") is not true) from " +
			pgx.Identifier{"public", table}.Sanitize() + " t").QueryRow(func(row pgx.Row) error {
			if err := row.Scan(&counts[index].differs, &counts[index].incomplete); err != nil {
				return fmt.Errorf("check the keys of %s: %w", table, err)
			}
			return nil
		})
	}
	if err := database.Pool.SendBatch(context.Background(), &batch).Close(); err != nil {
		t.Fatal(err)
	}
	for _, count := range counts {
		if count.differs != 0 {
			t.Errorf("%d rows of %s hold other keys than their parents give them: %s", count.differs, count.table, rowSecurityKeyRows(t, database, []string{count.table})[count.table])
		}
		if count.incomplete != 0 {
			t.Errorf("%d rows of %s have no complete key: %s", count.incomplete, count.table, rowSecurityKeyRows(t, database, []string{count.table})[count.table])
		}
	}
}

func rowSecurityExpectedKeyDifferenceSQL(metadata RowSecurityMetadata) string {
	stored := make([]string, len(metadata.Columns))
	expected := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + metadata.ExpectedKeys + ") k)"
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

func stripRowSecurityProtection(t *testing.T, database *Store, tables []string) {
	t.Helper()
	keylesstest.DropConstraints(t, database.Pool)
	ctx := context.Background()
	stripped := map[string][]string{}
	wantIncomplete := map[string]int{}
	storedRows := map[string]int{}
	for _, table := range tables {
		storedRows[table] = countRowSecurityRows(t, database, table, "true")
		if storedRows[table] == 0 {
			t.Fatalf("%s holds no stored row to strip", table)
		}
		_, added := rowSecurityStoredProtection(t, database, table)
		if RowSecurityClasses[table].PartitionOf != "" {
			t.Logf("%s inherits its stored rows and protection from %s", table, RowSecurityClasses[table].PartitionOf)
			continue
		}
		if len(added) == 0 {
			t.Logf("%s has no nullable added protection to strip; its original project identity remains stored", table)
			continue
		}
		stripped[table] = added
		empty := make(map[string]any, len(added))
		for _, column := range added {
			empty[column] = nil
		}
		encoded, err := json.Marshal(empty)
		if err != nil {
			t.Fatal(err)
		}
		statement := "select count(*) from " + pgx.Identifier{"public", table}.Sanitize() +
			" held where (select (" + rowSecurityMetadataOf(t, table).Complete +
			") from jsonb_populate_record(null::" + pgx.Identifier{"public", table}.Sanitize() +
			", to_jsonb(held) || $1::jsonb) t) is not true"
		var incomplete int
		if err := database.Pool.QueryRow(ctx, statement, encoded).Scan(&incomplete); err != nil {
			t.Fatalf("evaluate %s completeness without %v: %v", table, added, err)
		}
		wantIncomplete[table] = incomplete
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
	for _, table := range tables {
		if rows := countRowSecurityRows(t, database, table, "true"); rows != storedRows[table] {
			t.Errorf("%s holds %d rows after stripping, want its %d stored rows", table, rows, storedRows[table])
		}
	}
	for _, table := range slices.Sorted(maps.Keys(stripped)) {
		incomplete := countRowSecurityRows(t, database, table, "("+rowSecurityMetadataOf(t, table).Complete+") is not true")
		if incomplete != wantIncomplete[table] {
			t.Errorf("%s has %d incomplete rows after stripping %v, want %d from canonical completeness", table, incomplete, stripped[table], wantIncomplete[table])
		}
		if wantIncomplete[table] == 0 {
			t.Logf("%s remains complete without %v: its retained original project identity supplies the complete key", table, stripped[table])
		}
	}
}

func fillRowSecurityKeys(t *testing.T, database *Store) {
	t.Helper()
	ctx := context.Background()
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	open := 0
	for _, table := range RowSecurityOwedTables() {
		open += countRowSecurityRows(t, database, table, "true")
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || done != (open == 0) {
		t.Fatalf("KeyFillsDone answers %t (%v) after the fill with %d open key marks, want %t", done, err, open, open == 0)
	}
	for _, table := range RowSecurityOwedTables() {
		changeRow(t, database, "delete from public."+table)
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
