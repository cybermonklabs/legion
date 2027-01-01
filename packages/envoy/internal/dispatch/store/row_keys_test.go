package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (l RowSecurityList) fillStatement(name string) (string, error) {
	return l.keyStatement(name, l.fillRows(name), false)
}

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

func keyRows(t *testing.T, database *Store, classes RowSecurityList, tables ...string) {
	t.Helper()
	fills := make([]keyFill, len(tables))
	for index, table := range tables {
		fills[index] = keyFill{table: table}
	}
	if err := database.fillKeys(context.Background(), discardLog, classes, fills); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

func changeRow(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	var err error
	if class := statementClasses.of(statement); class.runsBlock || class.control != "" {
		err = runScript(context.Background(), database, statement)
	} else {
		_, err = database.Pool.Exec(context.Background(), statement, args...)
	}
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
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

func keepKeysOutOfTheDeliveryLog(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `alter table delivery_runs disable trigger delivery_runs_changed`)
	changeRow(t, database, `alter table delivery_run_jobs disable trigger delivery_run_jobs_changed`)
}

func TestARepositorysNewOwnerReachesItsRows(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "pull_request_heads", "pull_request_window_files", "delivery_runs", "delivery_run_jobs", "branch_commits")
	keepKeysOutOfTheDeliveryLog(t, database)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA"})
	plant(t, database, "repo_projects", map[string]any{"repo": "org/owned", "project": "ALPHA"})
	plant(t, database, "pull_request_heads", map[string]any{"repo": "Org/Owned", "number": 7, "issue_key": "BETA-1", "state": "open"})
	plant(t, database, "pull_request_window_files", map[string]any{"repo": "org/owned", "number": 7})
	plant(t, database, "delivery_runs", map[string]any{"repo": "org/owned", "run_id": 3, "pr_number": 7, "kind": "deploy"})
	plant(t, database, "delivery_run_jobs", map[string]any{"repo": "org/owned", "run_id": 3, "name": "build"})
	for sha := range 300 {
		plant(t, database, "branch_commits", map[string]any{"repo": "org/owned", "branch": "main", "sha": fmt.Sprint(sha)})
	}
	plant(t, database, "branch_commits", map[string]any{"repo": "org/nobodys", "branch": "main", "sha": "a"})
	keyRows(t, database, classes, "pull_request_heads", "pull_request_window_files", "delivery_runs", "delivery_run_jobs", "branch_commits")
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7":        "ALPHA - - BETA false {}",
		"pull_request_window_files where number = 7": "ALPHA - - BETA false {}",
		"delivery_runs where run_id = 3":             "ALPHA - - BETA false {}",
		"delivery_run_jobs where run_id = 3":         "ALPHA - - BETA false {}",
		"branch_commits where sha = '299'":           "ALPHA - -",
		"branch_commits where repo = 'org/nobodys'":  "- deployment {}",
	})

	owned := map[string]string{"repo": "org/owned"}
	changeRow(t, database, `update repo_projects set project = 'BETA' where repo = 'org/owned'`)
	if err := classes.copyKeys(ctx, database.Pool, "repo_projects", owned); err != nil {
		t.Fatalf("give the repository's rows their new owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7":        "BETA - - BETA false {}",
		"pull_request_window_files where number = 7": "BETA - - BETA false {}",
		"delivery_run_jobs where run_id = 3":         "BETA - - BETA false {}",
		"branch_commits where repo = 'org/nobodys'":  "- deployment {}",
	})
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from branch_commits where repo = 'org/owned' and project_key is distinct from 'BETA'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d commits of the repository kept another key than its new owner's (%v)", left, err)
	}

	changeRow(t, database, `delete from repo_projects where repo = 'org/owned'`)
	if err := classes.copyKeys(ctx, database.Pool, "repo_projects", owned); err != nil {
		t.Fatalf("take the repository's rows from their owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7": "- deployment {} BETA false {}",
		"branch_commits where sha = '0'":      "- deployment {}",
	})
}

func TestAPullRequestsNewIssueReachesItsRows(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "pull_request_heads", "pull_request_reviews", "delivery_runs", "delivery_run_jobs")
	keepKeysOutOfTheDeliveryLog(t, database)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	plant(t, database, "repo_projects", map[string]any{"repo": "org/repo", "project": "ALPHA"})
	for _, number := range []int{1, 2} {
		plant(t, database, "pull_request_heads", map[string]any{"repo": "org/repo", "number": number, "state": "open"})
		plant(t, database, "pull_request_reviews", map[string]any{"repo": "org/repo", "number": number, "state": "APPROVED"})
		plant(t, database, "delivery_runs", map[string]any{"repo": "org/repo", "run_id": number, "pr_number": number, "kind": "deploy"})
		plant(t, database, "delivery_run_jobs", map[string]any{"repo": "org/repo", "run_id": number})
	}
	keyRows(t, database, classes, "pull_request_heads", "pull_request_reviews", "delivery_runs", "delivery_run_jobs")
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - -  false {}",
		"delivery_run_jobs where run_id = 1":    "ALPHA - -  false {}",
	})

	refused := errors.New("the write that moved the pull request failed")
	move := func(outcome error) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update pull_request_heads set issue_key = 'BETA-1', target_project_key = 'BETA' where repo = 'org/repo' and number = 1`); err != nil {
				return err
			}
			if err := classes.copyKeys(ctx, tx, "pull_request_heads", map[string]string{"repo": "org/repo", "number": "1"}); err != nil {
				return err
			}
			return outcome
		})
	}
	if err := move(refused); !errors.Is(err, refused) {
		t.Fatalf("move the pull request in a transaction that fails: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"pull_request_reviews where number = 1": "ALPHA - -  false {}"})
	if err := move(nil); err != nil {
		t.Fatalf("move the pull request: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - - BETA false {}",
		"delivery_runs where run_id = 1":        "ALPHA - - BETA false {}",
		"delivery_run_jobs where run_id = 1":    "ALPHA - - BETA false {}",
		"pull_request_reviews where number = 2": "ALPHA - -  false {}",
		"delivery_run_jobs where run_id = 2":    "ALPHA - -  false {}",
	})
}

func TestAWorkflowNodesNewPlaceReachesItsTuples(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "workflow_nodes", "workflow_tuples")
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	plant(t, database, "workflow_nodes", map[string]any{"kind": "step", "id": "s1", "made_by": map[string]any{"kind": "session", "id": "maker"}})
	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "role", "to_kind": "value", "to_id": "tester"})
	keyRows(t, database, classes, "workflow_nodes", "workflow_tuples")
	wantBelongings(t, database, classes, map[string]string{
		"workflow_nodes where id = 's1'":      "- session:maker {}",
		"workflow_tuples where kind = 'role'": "- session:maker {} {} false {}",
	})

	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "part_of", "to_kind": "issue", "to_id": "ALPHA-1", "asserted": true})
	changeRow(t, database, `update workflow_nodes set project_key = 'ALPHA', owner = null, parties = null where id = 's1'`)
	if err := classes.copyKeys(ctx, database.Pool, "workflow_nodes", map[string]string{"kind": "step", "id": "s1"}); err != nil {
		t.Fatalf("give the node's tuples its new place: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"workflow_tuples where kind = 'role'":    "ALPHA - - {} false {}",
		"workflow_tuples where kind = 'part_of'": "ALPHA - - {ALPHA} false {}",
	})
}

func TestTheFactsOfAWorkRecordFollowItsNodeInTheGraph(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "graph_nodes", "graph_tuples")
	maker := map[string]any{"kind": "session", "id": "maker"}
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	for id, kind := range map[string]string{"s1": "step", "r1": "risk", "p1": "priority"} {
		plant(t, database, "graph_nodes", map[string]any{"kind": kind, "id": id, "made_by": maker})
		plant(t, database, "graph_tuples", map[string]any{"from_kind": kind, "from_id": id, "kind": "of-" + id, "to_kind": "value", "to_id": "v", "who": maker})
	}
	plant(t, database, "graph_tuples", map[string]any{"from_kind": "issue", "from_id": "ALPHA-1", "kind": "advances", "to_kind": "priority", "to_id": "p1", "who": maker, "asserted": true})
	keyRows(t, database, classes, "graph_nodes", "graph_tuples")
	wantBelongings(t, database, classes, map[string]string{
		"graph_nodes where id = 's1'":          "- session:maker {} {} false {}",
		"graph_nodes where id = 'p1'":          "- deployment {} {} false {}",
		"graph_tuples where kind = 'of-s1'":    "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-r1'":    "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-p1'":    "- deployment {} {} false {}",
		"graph_tuples where kind = 'advances'": "ALPHA - - {} true {}",
	})

	for id, kind := range map[string]string{"s1": "step", "r1": "risk"} {
		changeRow(t, database, `update graph_nodes set project_key = 'ALPHA', subject_project = 'ALPHA', owner = null where id = $1`, id)
		if err := classes.copyKeys(context.Background(), database.Pool, "graph_nodes", map[string]string{"kind": kind, "id": id}); err != nil {
			t.Fatalf("give the facts of %s its new place: %v", id, err)
		}
	}
	wantBelongings(t, database, classes, map[string]string{
		"graph_tuples where kind = 'of-s1'": "ALPHA - - {} false {}",
		"graph_tuples where kind = 'of-r1'": "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-p1'": "- deployment {} {} false {}",
	})
}

func TestAConversationFilesNewVersionMovesTheRowsMadeFromItsText(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "refs", "graph_nodes")
	ctx := context.Background()
	const (
		file    = "11111111-1111-4111-8111-111111111111"
		comment = "22222222-2222-4222-8222-222222222222"
		citing  = "33333333-3333-4333-8333-333333333333"
	)
	changeRow(t, database, `alter table comment_watermarks disable trigger comment_watermarks_guard`)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA", "number": 1})
	plant(t, database, "artifacts", map[string]any{"id": file, "session_id": "ses", "slug": "note", "kind": "doc", "ref_key": "agent/ses/note"})
	for _, number := range []int{1, 2} {
		plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": number})
	}
	plant(t, database, "document_blocks", map[string]any{"artifact_id": file, "block_id": "b1"})
	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 1})
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "comments", map[string]any{"id": citing, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "refs", map[string]any{"from_kind": "artifact", "from_id": file, "to_kind": "comment", "to_id": comment})
	plant(t, database, "refs", map[string]any{"from_kind": "comment", "from_id": citing, "to_kind": "artifact", "to_id": "agent/ses/note"})
	plant(t, database, "graph_nodes", map[string]any{"kind": "block", "id": "agent/ses/note#b1"})
	keyRows(t, database, classes, "artifact_versions", "artifacts", "document_blocks", "document_block_texts", "comments", "refs", "graph_nodes")
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":    "- session:ses {}",
		"document_blocks where block_id = 'b1'": "- session:ses {}",
		"refs where from_kind = 'comment'":      "BETA - - {} true {}",
		"graph_nodes where kind = 'block'":      "- session:ses {} {} false {}",
	})

	changeRow(t, database, `update artifact_versions set authors = '[{"kind":"session","id":"ses","project":"ALPHA"}]' where number = 2`)
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]string{"artifact_id": file, "number": "2"}); err != nil {
		t.Fatalf("give the file's rows the key of its newest version: %v", err)
	}
	if err := classes.copyKeys(ctx, database.Pool, "artifacts", map[string]string{"id": file}); err != nil {
		t.Fatalf("give the file's derived rows its newest key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":     "ALPHA - -",
		"document_blocks where block_id = 'b1'":  "ALPHA - -",
		"graph_nodes where kind = 'block'":       "ALPHA - - {} false {}",
		"refs where from_kind = 'artifact'":      "ALPHA - - {BETA} false {}",
		"refs where from_kind = 'comment'":       "BETA - - {ALPHA} false {}",
		"artifact_versions where number = 1":     "- session:ses {}",
		"document_block_texts where version = 1": "- session:ses {}",
	})

	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 2, "project_key": "ALPHA"})
	plant(t, database, "doc_snapshots", map[string]any{"artifact_id": file, "name": "private", "version": 2})
	keyRows(t, database, classes, "doc_snapshots")
	plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": 3, "owner": "session:ses", "parties": "{}"})
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]string{"artifact_id": file, "number": "3"}); err != nil {
		t.Fatalf("give the file's rows the next writer's key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":     "- session:ses {}",
		"document_blocks where block_id = 'b1'":  "- session:ses {}",
		"graph_nodes where kind = 'block'":       "- session:ses {} {} false {}",
		"refs where from_kind = 'artifact'":      "- session:ses {} {BETA} false {}",
		"refs where from_kind = 'comment'":       "BETA - - {} true {}",
		"artifact_versions where number = 2":     "ALPHA - -",
		"document_block_texts where version = 2": "ALPHA - -",
		"doc_snapshots where name = 'private'":   "ALPHA - -",
	})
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
		copied <- errors.Join(classes.copyKeys(ctx, copier, "repo_projects", map[string]string{"repo": "org/repo"}), copier.Commit(ctx))
	}()
	copierPID := BackendPID(copier)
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

func TestAQuotedRowsNewKeyLeavesTheQuotingRowItsWritersKey(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "refs")
	ctx := context.Background()
	const (
		quoted  = "11111111-1111-4111-8111-111111111111"
		quoting = "22222222-2222-4222-8222-222222222222"
		other   = "33333333-3333-4333-8333-333333333333"
	)
	author := map[string]any{"kind": "session", "id": "ses"}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "ALPHA"}, "project_key": "ALPHA"})
	plant(t, database, "messages", map[string]any{"id": quoting, "target": "session:ses", "author": map[string]any{"kind": "session", "id": "ses", "project": "BETA"}, "in_reply_to": quoted,
		"replies_to_quote": "the quoted words", "project_key": "BETA"})
	plant(t, database, "messages", map[string]any{"id": other, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "GAMMA"}, "project_key": "GAMMA"})
	plant(t, database, "refs", map[string]any{"from_kind": "message", "from_id": quoting, "to_kind": "message", "to_id": quoted})
	keyRows(t, database, classes, "messages", "refs")
	plant(t, database, "message_deliveries", map[string]any{"message_id": quoting, "attempt": 1, "delivery": "btw", "state": "sent"})
	plant(t, database, "events", map[string]any{"type": "message.created", "payload": map[string]any{"id": quoting}, "actor": author})
	keyRows(t, database, classes, "message_deliveries", "events")
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA} false {}",
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's new key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA,GAMMA} false {}",
	})

	changeRow(t, database, `update refs set to_id = $1 where from_kind = 'message'`, other)
	changeRow(t, database, `update messages set body = 'elsewhere', author = '{"kind":"session","id":"other"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA,GAMMA} false {}",
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoting)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoting}); err != nil {
		t.Fatalf("copy the quoting message's writer key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "GAMMA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "GAMMA - - {ALPHA,GAMMA} false {}",
	})
}

func TestCopyKeysRefusesAnUnknownParentOrAnUnnamedRow(t *testing.T) {
	t.Parallel()
	for _, input := range []struct {
		parent string
		row    map[string]string
	}{
		{parent: `repo_projects; drop table projects`, row: map[string]string{"repo": "org/repo"}},
		{parent: "absent_relation", row: map[string]string{"id": "missing"}},
		{parent: "key_fills", row: map[string]string{"table_name": "issues"}},
		{parent: "people", row: map[string]string{"login": "carol"}},
		{parent: "graph_edges", row: map[string]string{"from_id": "x"}},
		{parent: "meaning_vectors_default", row: map[string]string{"project_key": "ALPHA"}},
		{parent: "request_keys"},
		{parent: "repo_projects"},
	} {
		if err := RowSecurityClasses.copyKeys(context.Background(), nil, input.parent, input.row); err == nil {
			t.Errorf("copy keys from %q with identity %v: want a refusal", input.parent, input.row)
		}
	}
}
