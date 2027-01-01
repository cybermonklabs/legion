//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func openGuardFixture(t *testing.T, guarded bool) *Store {
	t.Helper()
	database := openTestStore(t)
	classes := RowSecurityList{
		"guard_home":     {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 100},
		"guard_by_id":    {Class: RowSecurityOwned, Parents: from{rowOf("guard_home", "p.id = t.home_id")}},
		"guard_by_place": {Class: RowSecurityOwned, Parents: from{rowOf("guard_home", "p.place_id = t.place_id")}},
	}
	names := slices.Sorted(maps.Keys(classes))
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create table guard_home (id int primary key, project_key text, owner text, parties text[], place_id int);
		create table guard_by_id (id int primary key, home_id int);
		create table guard_by_place (id int primary key, place_id int);
		create table guard_writes (relation text not null);
		create function guard_count() returns trigger language plpgsql as $$
		begin
		  insert into guard_writes values (tg_table_name);
		  return null;
		end $$`)
	for _, name := range names {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	if !guarded {
		propagation, err := classes.propagateSQL("guard_home", names)
		if err != nil {
			t.Fatal(err)
		}
		for _, join := range []string{"id", "place_id"} {
			for _, columns := range [][]string{{join}, append(classes.KeyColumns("guard_home"), join)} {
				guard := "if " + changedColumns(columns) + " and "
				unguarded := strings.ReplaceAll(propagation, guard, "if true and ")
				if unguarded == propagation {
					t.Fatalf("the propagation holds no guard %q to remove:\n%s", guard, propagation)
				}
				propagation = unguarded
			}
		}
		changeRow(t, database, propagation)
	}
	changeRow(t, database, `insert into guard_home (id, project_key, place_id) values (1, 'ALPHA', 1);
		insert into guard_by_id (id, home_id) values (1, 1);
		insert into guard_by_place (id, place_id) values (1, 1), (2, 2);
		create trigger guard_count after update on guard_by_id for each row execute function guard_count();
		create trigger guard_count after update on guard_by_place for each row execute function guard_count()`)
	return database
}

// TestAChangeOfASourceStampsOnlyTheTablesThatItsColumnsReach: two tables join one source by different columns. Without
// the guards, as the control, each change that reaches one table stamps both.
func TestAChangeOfASourceStampsOnlyTheTablesThatItsColumnsReach(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the guards", false: "without the guards"}[guarded], func(t *testing.T) {
			t.Parallel()
			database := openGuardFixture(t, guarded)
			for _, change := range []struct {
				name, statement                 string
				byID, byPlace                   int64
				unguardedByID, unguardedByPlace int64
			}{
				{"a key, which each table takes from the new row", `update guard_home set project_key = 'BETA'`, 1, 1, 2, 2},
				{"a column that one table joins, from its new and its former row", `update guard_home set place_id = 2`, 0, 2, 2, 2},
			} {
				changeRow(t, database, `delete from guard_writes`)
				changeRow(t, database, change.statement)
				byID, byPlace := change.byID, change.byPlace
				if !guarded {
					byID, byPlace = change.unguardedByID, change.unguardedByPlace
				}
				for table, want := range map[string]int64{"guard_by_id": byID, "guard_by_place": byPlace} {
					var writes int64
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from guard_writes where relation = $1`, table).Scan(&writes); err != nil {
						t.Fatal(err)
					}
					if writes != want {
						t.Errorf("%s wrote %d rows of %s, want %d", change.name, writes, table, want)
					}
				}
				requirePropagationKeys(t, database, "guard_by_id", `{"project_key":"BETA"}`)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from guard_by_place t where id = 2`), `{"project_key":"BETA"}`)
		})
	}
}
