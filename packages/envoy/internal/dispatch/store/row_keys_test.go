package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func openKeyedStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	return openTestStore(t), maps.Clone(RowSecurityClasses)
}

func plant(t *testing.T, database *Store, table string, values map[string]any) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		var defaults string
		if err := tx.QueryRow(ctx, `
			select coalesce(jsonb_object_agg(a.attname, case t.typcategory
				when 'N' then to_jsonb(0) when 'B' then to_jsonb(false) when 'A' then to_jsonb('{}'::text)
				when 'D' then to_jsonb(now()) when 'U' then case t.typname
					when 'uuid' then to_jsonb(gen_random_uuid()) when 'bytea' then to_jsonb(''::text) else '{}'::jsonb end
				else to_jsonb('x'::text) end), '{}')::text
			from pg_attribute a join pg_type t on t.oid = a.atttypid
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and a.attnotnull and not a.atthasdef
				and a.attidentity = '' and not a.attisdropped`, table).Scan(&defaults); err != nil {
			return err
		}
		row := map[string]any{}
		if err := json.Unmarshal([]byte(defaults), &row); err != nil {
			return err
		}
		maps.Copy(row, values)
		columns := slices.Sorted(maps.Keys(row))
		encoded, err := json.Marshal(row)
		if err != nil {
			return err
		}
		list := strings.Join(columns, ", ")
		_, err = tx.Exec(ctx, `insert into public.`+table+` (`+list+`) select `+list+` from jsonb_populate_record(null::public.`+table+`, $1::jsonb)`, encoded)
		return err
	})
	if err != nil {
		t.Fatalf("store a row of %s: %v", table, err)
	}
}

func belongings(t *testing.T, database *Store, classes RowSecurityList, table, where string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `select array_to_string(array[`+strings.Join(textColumns(classes.KeyColumns(table)), ", ")+`], ' ', '-')
		from public.`+table+` where `+where).Scan(&held); err != nil {
		t.Fatalf("read the row of %s where %s: %v", table, where, err)
	}
	return held
}

func textColumns(columns []string) []string {
	texts := make([]string, len(columns))
	for index, column := range columns {
		texts[index] = column + "::text"
	}
	return texts
}

func wantBelongings(t *testing.T, database *Store, classes RowSecurityList, want map[string]string) {
	t.Helper()
	for _, row := range slices.Sorted(maps.Keys(want)) {
		table, where, _ := strings.Cut(row, " where ")
		if held := belongings(t, database, classes, table, where); held != want[row] {
			t.Errorf("%s belongs to %q, want %q", row, held, want[row])
		}
	}
}

func changeRow(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// targetsLeftOut are the columns of a second project that a table holds in the catalog and that its class keeps no targets in.
func targetsLeftOut(table RowSecurityTable, held []string) []string {
	if !table.Unkeyed || table.TargetOnly || !table.HasTargets() {
		return nil
	}
	return slices.DeleteFunc([]string{"copied_project_keys", "copied_owner_required", "copied_parties", "target_owner_required", "target_parties"},
		func(column string) bool { return !slices.Contains(held, column) })
}

func TestTheKeyOfEveryTableCanBeReadFromItsParents(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	catalog := readCatalogRelations(t, database)
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.Keyed() || table.View || table.PartitionOf != "" || len(table.Parents) == 0 && table.Owner == "" {
			continue
		}
		for _, column := range targetsLeftOut(table, catalog[name].Columns) {
			t.Errorf("%s is registered unkeyed, so its keys leave out the %s it stores", name, column)
		}
		if !table.TargetOnly && (table.Surface == "" || table.Activated) && !table.Unkeyed {
			metadata := rowSecurityMetadataOf(t, name)
			stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
			for index, column := range metadata.Columns {
				stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
				expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
			}
			if _, err := database.Pool.Exec(t.Context(), "explain select from "+pgx.Identifier{"public", name}.Sanitize()+
				" t where row("+strings.Join(stored, ", ")+") is distinct from (select row("+
				strings.Join(expected, ", ")+") from ("+metadata.ExpectedKeys+") k) or ("+metadata.Complete+") is not true"); err != nil {
				t.Errorf("the keys of a row of %s cannot be read from its canonical metadata: %v", name, err)
			}
		}
		statement, err := classes.fillStatement(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := database.Pool.Exec(context.Background(), `explain `+strings.NewReplacer("$1", `'(0,0)'`, "$2", `'(1,0)'`).Replace(statement)); err != nil {
			t.Errorf("the key of a row of %s cannot be read: %v", name, err)
		}
	}
}

func TestACopiedKeyReachesARowThatAnotherTransactionWasKeying(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "workflow_nodes", map[string]any{"kind": "step", "id": "s1", "project_key": "ALPHA", "made_by": map[string]any{"kind": "session", "id": "maker", "project": "ALPHA"}})
	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "role", "to_kind": "value", "to_id": "tester"})
	filling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer filling.Rollback(ctx)
	var first string
	if err := filling.QueryRow(ctx, `update workflow_tuples set project_key = 'ALPHA' where from_id = 's1' returning project_key`).Scan(&first); err != nil || first != "ALPHA" {
		t.Fatalf("key the row by its node's first project: %q (%v), want ALPHA", first, err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update workflow_nodes set project_key = 'BETA' where id = 's1'`)
		return err
	}); err != nil {
		t.Fatalf("give the node its new project: %v", err)
	}

	copier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer copier.Rollback(ctx)
	copied := make(chan error, 1)
	go func() {
		copied <- errors.Join(classes.copyKeys(ctx, copier, "workflow_nodes", map[string]any{"kind": "step", "id": "s1"}), copier.Commit(ctx))
	}()
	copierPID := copier.Conn().PgConn().PID()
	testwait.Eventually(t, "the copy to wait for the row that the fill holds", func() bool {
		select {
		case err := <-copied:
			t.Fatalf("the copy answered %v before it waited for the row that the fill holds", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select $1::int = any(select pid from pg_locks where not granted)`, copierPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := filling.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the copy of the node's new key", copied); err != nil {
		t.Fatalf("give the node's tuples its new project: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"workflow_tuples where from_id = 's1'": "BETA - - {} false {}"})
}

func TestCopyKeysRefusesAnUnknownParentOrAnUnnamedRow(t *testing.T) {
	t.Parallel()
	for _, input := range []struct {
		parent string
		row    map[string]any
	}{
		{parent: `repo_projects; drop table projects`, row: map[string]any{"repo": "org/repo"}},
		{parent: "absent_relation", row: map[string]any{"id": "missing"}},
		{parent: "key_fills", row: map[string]any{"table_name": "issues"}},
		{parent: "people", row: map[string]any{"login": "carol"}},
		{parent: "graph_edges", row: map[string]any{"from_id": "x"}},
		{parent: "meaning_vectors_default", row: map[string]any{"project_key": "ALPHA"}},
		{parent: "request_keys", row: map[string]any{"key": "request"}},
		{parent: "search_records", row: map[string]any{"id": "record"}},
		{parent: "search_items", row: map[string]any{"kind": "message", "id": "item"}},
		{parent: "repo_projects"},
		{parent: "request_keys"},
		{parent: "repo_projects", row: map[string]any{"repo": func() {}}},
	} {
		if err := RowSecurityClasses.copyKeys(context.Background(), nil, input.parent, input.row); err == nil {
			t.Errorf("copy keys from %q with identity %v: want a refusal", input.parent, input.row)
		}
	}
}
