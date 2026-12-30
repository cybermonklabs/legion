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

func openKeyedStore(t *testing.T, materialized ...string) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), maps.Clone(RowSecurityClasses)
	for _, name := range materialized {
		table, found := classes[name]
		if !found || !table.Keyed() || table.View || table.PartitionOf != "" || !table.Unkeyed || table.Activated || table.Surface == "" {
			t.Fatalf("%s is not an uninstalled keyed fixture table", name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	for _, name := range materialized {
		table := classes[name]
		columns := RowSecurityColumns(classes, name)
		if table.HasTargets() {
			columns = append(columns, RowSecurityColumn{Name: "copied_project_keys", Type: "text[]"},
				RowSecurityColumn{Name: "copied_owner_required", Type: "boolean"}, RowSecurityColumn{Name: "copied_parties", Type: "text[]"})
		}
		if table.Writer {
			columns = append(columns, RowSecurityColumn{Name: "writer_project", Type: "text"}, RowSecurityColumn{Name: "writer_person", Type: "text"},
				RowSecurityColumn{Name: "writer_recorded", Type: "boolean"}, RowSecurityColumn{Name: "writer_decides", Type: "boolean"},
				RowSecurityColumn{Name: "writer_project_known", Type: "boolean"}, RowSecurityColumn{Name: "writer_origin", Type: "text"},
				RowSecurityColumn{Name: "recipient_project", Type: "text"})
		}
		if table.Recipient != "" {
			columns = append(columns, RowSecurityColumn{Name: "recipient_person", Type: "text"}, RowSecurityColumn{Name: "recipient_decided", Type: "text"})
		}
		additions := make([]string, len(columns))
		for index, column := range columns {
			additions[index] = "add column if not exists " + pgx.Identifier{column.Name}.Sanitize() + " " + column.Type
		}
		changeRow(t, database, "alter table "+pgx.Identifier{"public", name}.Sanitize()+" "+strings.Join(additions, ", "))
	}
	return database, classes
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

// messagesAlone stops what the bridge and the search do with a message, for a test of the keys of the message tables
// themselves: some name a person or a role on no issue, of which no server makes a message and no comment can be made.
func messagesAlone(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `alter table messages disable trigger write_comment_of_message;
		alter table post_body_history disable trigger write_comment_history_of_message;
		alter table item_person_mentions disable trigger write_comment_person_of_message;
		alter table message_deliveries disable trigger write_comment_attempt_of_message;
		alter table user_agent_thread_dismissed disable trigger write_comment_dismissal_of_message;
		alter table message_send_request_keys disable trigger write_comment_send_key_of_message;
		alter table going_request_posts disable trigger write_comment_source_of_message;
		alter table ask_rewrites disable trigger name_question_comment_of_message;
		alter table search_items disable trigger search_items_no_message`)
}

func TestTheKeyOfEveryTableCanBeReadFromItsParents(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	requireInstalledRowSecurity(t, database)
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.View || !table.Keyed() || table.Surface != "" && !table.Activated {
			continue
		}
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
		if table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 {
			continue
		}
		statement, err := classes.fillStatement(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := database.Pool.Exec(t.Context(), `explain `+strings.NewReplacer("$1", `'(0,0)'`, "$2", `'(1,0)'`).Replace(statement)); err != nil {
			t.Errorf("the key of a row of %s cannot be filled: %v", name, err)
		}
	}
}

func TestACopiedKeyReachesARowThatAnotherTransactionWasKeying(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "commit_pull_reads")
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "repo_projects", map[string]any{"repo": "org/repo", "project": "ALPHA"})
	plant(t, database, "commit_pull_reads", map[string]any{"repo": "org/repo", "sha": "a"})
	filling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer filling.Rollback(ctx)
	if _, err := filling.Exec(ctx, `update commit_pull_reads set project_key = 'ALPHA'`); err != nil {
		t.Fatalf("key the row by its repository's first owner: %v", err)
	}
	changeRow(t, database, `update repo_projects set project = 'BETA'`)

	copier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer copier.Rollback(ctx)
	copied := make(chan error, 1)
	go func() {
		copied <- errors.Join(classes.copyKeys(ctx, copier, "repo_projects", map[string]any{"repo": "org/repo"}), copier.Commit(ctx))
	}()
	copierPID := copier.Conn().PgConn().PID()
	testwait.Eventually(t, "the copy to wait for the row that the fill holds", func() bool {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select $1::int = any(select pid from pg_locks where not granted)`, copierPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := filling.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the copy of the new owner's key", copied); err != nil {
		t.Fatalf("give the repository's rows their new owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"commit_pull_reads where sha = 'a'": "BETA - -"})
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
		{parent: "request_keys"},
		{parent: "repo_projects"},
		{parent: "repo_projects", row: map[string]any{"repo": func() {}}},
	} {
		if err := RowSecurityClasses.copyKeys(context.Background(), nil, input.parent, input.row); err == nil {
			t.Errorf("copy keys from %q with identity %v: want a refusal", input.parent, input.row)
		}
	}
}
