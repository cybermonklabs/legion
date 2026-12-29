package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// forgeProtection writes a protection of its own over every key of the stored rows of table. The key that a row states
// itself is no copy of another row's, so writing it is no forgery.
func forgeProtection(t *testing.T, database *Store, table string) error {
	t.Helper()
	var forged []string
	for _, column := range rowSecurityMetadataOf(t, table).Columns {
		if column.Name == RowSecurityClasses[table].KeyColumn() && statesItsOwnKey(table) {
			continue
		}
		var kind string
		if err := database.Pool.QueryRow(context.Background(), `select format_type(atttypid, null) from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attname = $2 and not attisdropped`, table, column.Name).Scan(&kind); err != nil {
			t.Fatalf("read the type of %s.%s: %v", table, column.Name, err)
		}
		name := pgx.Identifier{column.Name}.Sanitize()
		person := column.Name == "owner" || strings.HasSuffix(column.Name, "parties")
		switch {
		case kind == "boolean":
			forged = append(forged, name+" = not coalesce("+name+", false)")
		case kind == "text[]" && person:
			forged = append(forged, name+" = '{person:forger@example.com}'")
		case kind == "text[]":
			forged = append(forged, name+" = '{FORGED}'")
		case kind == "text" && person:
			forged = append(forged, name+" = 'person:forger@example.com'")
		case kind == "text":
			forged = append(forged, name+" = 'FORGED'")
		default:
			t.Fatalf("%s.%s holds a protection of the type %s, which this test cannot forge", table, column.Name, kind)
		}
	}
	if len(forged) == 0 {
		return nil
	}
	_, err := database.Pool.Exec(context.Background(), "update "+pgx.Identifier{"public", table}.Sanitize()+" set "+strings.Join(forged, ", "))
	return err
}

// The row security of a row reads its keys alone, so a writer that could choose them could show a hidden row or hide a
// visible one. The last write goes past the stamp, and has to show in the comparison that the others passed.
func TestNoWriterGivesARowOtherProtectionThanItsSources(t *testing.T) {
	t.Parallel()
	const surface = "relationships"
	cases := rowSecurityKeyCaseProviders[surface]
	for _, declared := range cases(t, openTestStore(t)) {
		t.Run(declared.Name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			fixtures := cases(t, database)
			fixture := fixtures[slices.IndexFunc(fixtures, func(fixture rowSecurityKeyCase) bool { return fixture.Name == declared.Name })]
			fixture.Seed(t, database)
			if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('FORGED', 'Forged', 'carol')`); err != nil {
				t.Fatalf("store the project that the forged keys name: %v", err)
			}
			stamped := rowSecurityKeyRows(t, database, fixture.Tables)
			for _, table := range fixture.Tables {
				if err := forgeProtection(t, database, table); err != nil {
					t.Errorf("a write that forges the keys of %s failed, so it proves nothing: %v", table, err)
				}
			}
			requireRowSecurityExpectedKeys(t, database, fixture.Tables)
			kept := rowSecurityKeyRows(t, database, fixture.Tables)
			for _, table := range fixture.Tables {
				if kept[table] != stamped[table] {
					t.Errorf("a writer gave the rows of %s keys of its own\nbefore: %s\nafter: %s", table, stamped[table], kept[table])
				}
			}

			at := slices.IndexFunc(fixture.Tables, func(table string) bool {
				return slices.ContainsFunc(rowSecurityMetadataOf(t, table).Columns, func(column RowSecurityColumn) bool {
					return column.Name != RowSecurityClasses[table].KeyColumn() || !statesItsOwnKey(table)
				})
			})
			if at < 0 {
				t.Logf("%v state their own project identity and hold no copied protection column to forge; no disabled-stamp control applies", fixture.Tables)
				return
			}
			unguarded := fixture.Tables[at]
			if _, err := database.Pool.Exec(t.Context(), "alter table "+pgx.Identifier{"public", unguarded}.Sanitize()+" disable trigger user"); err != nil {
				t.Fatalf("take the stamp of %s away: %v", unguarded, err)
			}
			if err := forgeProtection(t, database, unguarded); err != nil {
				t.Fatalf("control: forge the keys of %s without its stamp: %v", unguarded, err)
			}
			if rowSecurityKeyRows(t, database, []string{unguarded})[unguarded] == stamped[unguarded] {
				t.Errorf("control: forged keys of %s without its stamp left its rows as they were, so the writes above forged nothing", unguarded)
			}
			if found, err := database.MisKeyedRowsForTest(t.Context(), unguarded); err != nil || len(found) == 0 {
				t.Errorf("control: forged keys of %s without its stamp are found %q (%v), want them found", unguarded, found, err)
			}
		})
	}
}
