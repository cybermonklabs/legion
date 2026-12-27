package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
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
	if err := database.Pool.QueryRow(context.Background(), `select array_to_string(array[`+strings.Join(textColumns(classes.storedKeyColumns(table)), ", ")+`], ' ', '-')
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

type rowProtection struct {
	Project             *string
	Owner               *string
	Parties             []string
	Targets             []string
	TargetOwnerRequired *bool
	TargetParties       []string
	Reader              *string
}

func storedProtection(t *testing.T, database *Store, classes RowSecurityList, table, where string) rowProtection {
	t.Helper()
	fields := map[string]string{
		classes[table].KeyColumn():     "Project",
		"owner":                        "Owner",
		classes[table].PartiesColumn(): "Parties",
		classes[table].TargetColumn():  "Targets",
		"target_owner_required":        "TargetOwnerRequired",
		"target_parties":               "TargetParties",
		"reader_person":                "Reader",
	}
	columns := classes.KeyColumns(table)
	selected := make([]string, len(columns))
	for index, column := range columns {
		field, known := fields[column]
		if !known {
			t.Fatalf("%s keeps protection in %s, which rowProtection does not hold", table, column)
		}
		selected[index] = column + ` as "` + field + `"`
	}
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(), `select to_jsonb(held) from (select `+strings.Join(selected, ", ")+`
		from public.`+table+` where `+where+`) held`).Scan(&encoded); err != nil {
		t.Fatalf("read the protection of %s where %s: %v", table, where, err)
	}
	var held rowProtection
	if err := json.Unmarshal(encoded, &held); err != nil {
		t.Fatalf("decode the protection of %s where %s: %v", table, where, err)
	}
	return held
}

func wantProtection(t *testing.T, database *Store, classes RowSecurityList, want map[string]rowProtection) {
	t.Helper()
	for _, row := range slices.Sorted(maps.Keys(want)) {
		table, where, _ := strings.Cut(row, " where ")
		held := storedProtection(t, database, classes, table, where)
		if reflect.DeepEqual(held, want[row]) {
			continue
		}
		got, err := json.Marshal(held)
		if err != nil {
			t.Fatal(err)
		}
		wanted, err := json.Marshal(want[row])
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s holds %s, want %s", row, got, wanted)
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
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func TestTheKeyOfEveryTableCanBeReadFromItsParents(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
<<<<<<< 05a4f6ee
	catalog := readCatalogRelations(t, database)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	requireInstalledRowSecurity(t, database)
>>>>>>> origin/legion/i19-e812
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
		if table.Unkeyed && table.HasTargets() {
			for _, column := range []string{"copied_project_keys", "copied_owner_required", "copied_parties", "target_owner_required", "target_parties"} {
				if slices.Contains(catalog[name].Columns, column) {
					t.Errorf("%s is registered unkeyed, so its keys leave out the %s it stores", name, column)
				}
			}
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
		if _, err := database.Pool.Exec(t.Context(), `explain `+strings.NewReplacer("$1", `'(0,0)'`, "$2", `'(1,0)'`).Replace(statement)); err != nil {
			t.Errorf("the key of a row of %s cannot be filled: %v", name, err)
		}
	}
}

<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func TestARepositorysNewOwnerReachesItsRows(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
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
		"pull_request_heads where number = 7":        "ALPHA - - BETA",
		"pull_request_window_files where number = 7": "ALPHA - - BETA",
		"delivery_runs where run_id = 3":             "ALPHA - - BETA",
		"delivery_run_jobs where run_id = 3":         "ALPHA - - BETA",
		"branch_commits where sha = '299'":           "ALPHA - -",
		"branch_commits where repo = 'org/nobodys'":  "- deployment {}",
	})

	owned := map[string]any{"repo": "org/owned"}
	changeRow(t, database, `update repo_projects set project = 'BETA' where repo = 'org/owned'`)
	if err := classes.copyKeysInBatches(ctx, database, "repo_projects", owned); err != nil {
		t.Fatalf("give the repository's rows their new owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7":        "BETA - - BETA",
		"pull_request_window_files where number = 7": "BETA - - BETA",
		"delivery_run_jobs where run_id = 3":         "BETA - - BETA",
		"branch_commits where repo = 'org/nobodys'":  "- deployment {}",
	})
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from branch_commits where repo = 'org/owned' and project_key is distinct from 'BETA'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d commits of the repository kept another key than its new owner's (%v)", left, err)
	}

	changeRow(t, database, `delete from repo_projects where repo = 'org/owned'`)
	if err := classes.copyKeysInBatches(ctx, database, "repo_projects", owned); err != nil {
		t.Fatalf("take the repository's rows from their owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7": "- deployment {} BETA",
		"branch_commits where sha = '0'":      "- deployment {}",
	})
}

=======
func TestARepositorysNewOwnerReachesItsRows(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "pull_request_heads", "pull_request_window_files", "delivery_runs", "delivery_run_jobs", "branch_commits")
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

	owned := map[string]any{"repo": "org/owned"}
	changeRow(t, database, `update repo_projects set project = 'BETA' where repo = 'org/owned'`)
	if err := classes.copyKeysInBatches(ctx, database, "repo_projects", owned); err != nil {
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
	if err := classes.copyKeysInBatches(ctx, database, "repo_projects", owned); err != nil {
		t.Fatalf("take the repository's rows from their owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_heads where number = 7": "- deployment {} BETA false {}",
		"branch_commits where sha = '0'":      "- deployment {}",
	})
}

>>>>>>> origin/legion/i19-e812
func TestAPullRequestsNewIssueReachesItsRows(t *testing.T) {
	t.Parallel()
<<<<<<< 05a4f6ee
	database := openMigratedTestStore(t, 20261225204641)
	classes, _ := graphStageRegistry()
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	database, classes := openKeyedStore(t)
=======
	database, classes := openKeyedStore(t, "pull_request_heads", "pull_request_reviews", "delivery_runs", "delivery_run_jobs")
>>>>>>> origin/legion/i19-e812
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	plant(t, database, "repo_projects", map[string]any{"repo": "org/repo", "project": "ALPHA"})
	for _, number := range []int{1, 2} {
		plant(t, database, "pull_request_heads", map[string]any{"repo": "Org/Repo", "number": number, "state": "open"})
		plant(t, database, "pull_request_reviews", map[string]any{"repo": "org/repo", "number": number, "state": "APPROVED"})
		plant(t, database, "pull_request_window_files", map[string]any{"repo": "org/repo", "number": number})
		plant(t, database, "delivery_runs", map[string]any{"repo": "org/repo", "run_id": number, "pr_number": number, "kind": "deploy"})
		plant(t, database, "delivery_run_jobs", map[string]any{"repo": "org/repo", "run_id": number, "name": "build"})
	}
<<<<<<< 05a4f6ee
	chain := []struct{ table, key string }{
		{"pull_request_heads", "number"},
		{"pull_request_reviews", "number"},
		{"pull_request_window_files", "number"},
		{"delivery_runs", "run_id"},
		{"delivery_run_jobs", "run_id"},
	}
	read := func(q Queryer, table, key string, number int) (string, map[string]any) {
		t.Helper()
		var targets string
		var content map[string]any
		if err := q.QueryRow(ctx, fmt.Sprintf(`
			select coalesce(to_jsonb(target_project_keys)::text, 'unknown'), to_jsonb(t) - `+pullRequestTargetMetadata+`
			from %s t where %s = $1
		`, table, key), number).Scan(&targets, &content); err != nil {
			t.Fatalf("read %s of pull request %d: %v", table, number, err)
		}
		return targets, content
	}
	before := make(map[string]map[int]map[string]any, len(chain))
	for _, row := range chain {
		before[row.table] = make(map[int]map[string]any, 2)
		for _, number := range []int{1, 2} {
			_, before[row.table][number] = read(database.Pool, row.table, row.key, number)
		}
	}
	keyRows(t, database, classes, "pull_request_heads", "pull_request_reviews", "pull_request_window_files", "delivery_runs", "delivery_run_jobs")
	requireChain := func(q Queryer, number int, issue any, want string) {
		t.Helper()
		for _, row := range chain {
			targets, content := read(q, row.table, row.key, number)
			if targets != want {
				t.Errorf("%s of pull request %d targets %s, want %s", row.table, number, targets, want)
			}
			source := before[row.table][number]
			if row.table == "pull_request_heads" {
				source = maps.Clone(source)
				source["issue_key"] = issue
			}
			if !reflect.DeepEqual(content, source) {
				t.Errorf("%s of pull request %d changed outside its targets and issue: %#v, want %#v", row.table, number, content, source)
			}
		}
	}
	requireChain(database.Pool, 1, nil, `[]`)
	requireChain(database.Pool, 2, nil, `[]`)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	keyRows(t, database, classes, "pull_request_heads", "pull_request_reviews", "delivery_runs", "delivery_run_jobs")
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - - ",
		"delivery_run_jobs where run_id = 1":    "ALPHA - - ",
	})
=======
	keyRows(t, database, classes, "pull_request_heads", "pull_request_reviews", "delivery_runs", "delivery_run_jobs")
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - -  false {}",
		"delivery_run_jobs where run_id = 1":    "ALPHA - -  false {}",
	})
>>>>>>> origin/legion/i19-e812

	refused := errors.New("the write that moved the pull request failed")
	move := func(issue any, targets string, outcome error) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update pull_request_heads set issue_key = $1 where repo = 'Org/Repo' and number = 1`, issue); err != nil {
				return err
			}
			if err := classes.copyKeys(ctx, tx, "pull_request_heads", map[string]any{"repo": "Org/Repo", "number": 1}); err != nil {
				return err
			}
			requireChain(tx, 1, issue, targets)
			return outcome
		})
	}
	if err := move("BETA-1", `["BETA"]`, refused); !errors.Is(err, refused) {
		t.Fatalf("move the pull request in a transaction that fails: %v", err)
	}
<<<<<<< 05a4f6ee
	requireChain(database.Pool, 1, nil, `[]`)
	for _, next := range []struct {
		issue   any
		targets string
	}{{"BETA-1", `["BETA"]`}, {"GAMMA-1", `["GAMMA"]`}, {nil, `[]`}} {
		if err := move(next.issue, next.targets, nil); err != nil {
			t.Fatalf("move the pull request to %v: %v", next.issue, err)
		}
		requireChain(database.Pool, 1, next.issue, next.targets)
		requireChain(database.Pool, 2, nil, `[]`)
	}
}

func TestAResumedFillCannotRestoreAPullRequestsOldIssue(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261225204641)
	classes, _ := graphStageRegistry()
	ctx := testwait.Context(t)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	plant(t, database, "pull_request_heads", map[string]any{"repo": "org/repo", "number": 1, "issue_key": "ALPHA-1", "state": "open"})
	keyRows(t, database, classes, "pull_request_heads")
	plant(t, database, "pull_request_reviews", map[string]any{"repo": "org/repo", "number": 1, "state": "APPROVED"})
	var before map[string]any
	if err := database.Pool.QueryRow(ctx, `select to_jsonb(t) - `+pullRequestTargetMetadata+`
		from pull_request_reviews t where repo = 'org/repo' and number = 1`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	statement, err := classes.fillStatement("pull_request_reviews")
	if err != nil {
		t.Fatal(err)
	}
	filling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer filling.Rollback(ctx)
	var filled int64
	if err := filling.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&filled); err != nil || filled != 1 {
		t.Fatalf("fill the review from the pull request's old issue: rows=%d: %v", filled, err)
	}
	moving, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	moved := make(chan error, 1)
	go func() {
		move := func() error {
			if _, err := moving.Exec(ctx, `update pull_request_heads set issue_key = 'BETA-1' where repo = 'org/repo' and number = 1`); err != nil {
				return err
			}
			if err := classes.copyKeys(ctx, moving, "pull_request_heads", map[string]any{"repo": "org/repo", "number": 1}); err != nil {
				return err
			}
			return moving.Commit(ctx)
		}
		if err := move(); err != nil {
			moved <- errors.Join(err, moving.Rollback(ctx))
			return
		}
		moved <- nil
	}()
	answer, answered := awaitBlockedBy(t, database, filling.Conn().PgConn().PID(), moving.Conn().PgConn().PID(), moved)
	if answered && answer != nil {
		t.Fatalf("move the pull request while its review is being filled: %v", answer)
	}
	if err := filling.Commit(ctx); err != nil {
		t.Fatalf("commit the review's old target: %v", err)
	}
	if !answered {
		if err := testwait.Receive(t, "the pull request's move after its review was filled", moved); err != nil {
			t.Fatalf("move the pull request after its review was filled: %v", err)
		}
	}
	var targets string
	var content map[string]any
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(to_jsonb(target_project_keys)::text, 'unknown'), to_jsonb(t) - `+pullRequestTargetMetadata+`
		from pull_request_reviews t where repo = 'org/repo' and number = 1
	`).Scan(&targets, &content); err != nil {
		t.Fatal(err)
	}
	if targets != `["BETA"]` {
		t.Errorf("the review holds targets %s, want [\"BETA\"]", targets)
	}
	if !reflect.DeepEqual(content, before) {
		t.Errorf("the review changed outside its targets: %#v, before %#v", content, before)
	}
}

func TestAFilingsChangeNeedsItsFilingProjectBesideItsIssue(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	for _, project := range []string{"FILER", "HOME"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	plant(t, database, "delivery_changes", map[string]any{"seq": 1, "kind": "issue_filings", "repo": "FILER", "ref": "HOME-1"})
	registered := classes["delivery_changes"]
	issueOnly := registered
	issueOnly.Targets = slices.DeleteFunc(slices.Clone(registered.Targets), func(parent RowSecurityParent) bool { return parent.Table == "projects" })
	for _, targets := range []struct {
		name  string
		table RowSecurityTable
		want  string
	}{
		{"the registered targets", registered, `["FILER", "HOME"]`},
		{"the issue's target alone", issueOnly, `["HOME"]`},
	} {
		classes["delivery_changes"] = targets.table
		expression, err := classes.targetOfRow("delivery_changes", false, false, nil)
		if err != nil {
			t.Fatalf("%s: %v", targets.name, err)
		}
		var held string
		if err := database.Pool.QueryRow(context.Background(), `select coalesce(to_jsonb(`+expression+`)::text, 'unknown') from delivery_changes t where t.seq = 1`).Scan(&held); err != nil {
			t.Fatalf("read %s: %v", targets.name, err)
		}
		if held != targets.want {
			t.Errorf("%s of a filing by FILER of HOME-1 are %s, want %s", targets.name, held, targets.want)
		}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{"pull_request_reviews where number = 1": "ALPHA - - "})
	if err := move(nil); err != nil {
		t.Fatalf("move the pull request: %v", err)
=======
	wantBelongings(t, database, classes, map[string]string{"pull_request_reviews where number = 1": "ALPHA - -  false {}"})
	if err := move(nil); err != nil {
		t.Fatalf("move the pull request: %v", err)
>>>>>>> origin/legion/i19-e812
	}
<<<<<<< 05a4f6ee
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - - BETA",
		"delivery_runs where run_id = 1":        "ALPHA - - BETA",
		"delivery_run_jobs where run_id = 1":    "ALPHA - - BETA",
		"pull_request_reviews where number = 2": "ALPHA - - ",
		"delivery_run_jobs where run_id = 2":    "ALPHA - - ",
	})
=======
	wantBelongings(t, database, classes, map[string]string{
		"pull_request_reviews where number = 1": "ALPHA - - BETA false {}",
		"delivery_runs where run_id = 1":        "ALPHA - - BETA false {}",
		"delivery_run_jobs where run_id = 1":    "ALPHA - - BETA false {}",
		"pull_request_reviews where number = 2": "ALPHA - -  false {}",
		"delivery_run_jobs where run_id = 2":    "ALPHA - -  false {}",
	})
>>>>>>> origin/legion/i19-e812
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
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"workflow_nodes where id = 's1'": {Owner: new("session:maker"), Parties: []string{}},
		"workflow_tuples where kind = 'role'": {Owner: new("session:maker"), Parties: []string{},
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"workflow_nodes where id = 's1'":      "- session:maker {}",
		"workflow_tuples where kind = 'role'": "- session:maker {}",
=======
	wantBelongings(t, database, classes, map[string]string{
		"workflow_nodes where id = 's1'":      "- session:maker {}",
		"workflow_tuples where kind = 'role'": "- session:maker {} {} false {}",
>>>>>>> origin/legion/i19-e812
	})

	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "part_of", "to_kind": "issue", "to_id": "ALPHA-1", "asserted": true})
	changeRow(t, database, `update workflow_nodes set project_key = 'ALPHA', owner = null, parties = null where id = 's1'`)
	if err := classes.copyKeys(ctx, database.Pool, "workflow_nodes", map[string]any{"kind": "step", "id": "s1"}); err != nil {
		t.Fatalf("give the node's tuples its new place: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"workflow_tuples where kind = 'role'": {Project: new("ALPHA"),
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
		"workflow_tuples where kind = 'part_of'": {Project: new("ALPHA"),
			Targets: []string{"ALPHA"}, TargetOwnerRequired: new(false), TargetParties: []string{}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"workflow_tuples where kind = 'role'":    "ALPHA - -",
		"workflow_tuples where kind = 'part_of'": "ALPHA - -",
=======
	wantBelongings(t, database, classes, map[string]string{
		"workflow_tuples where kind = 'role'":    "ALPHA - - {} false {}",
		"workflow_tuples where kind = 'part_of'": "ALPHA - - {ALPHA} false {}",
>>>>>>> origin/legion/i19-e812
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
	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 1, "text": "the first version"})
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "comments", map[string]any{"id": citing, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "refs", map[string]any{"from_kind": "artifact", "from_id": file, "to_kind": "comment", "to_id": comment})
	plant(t, database, "refs", map[string]any{"from_kind": "comment", "from_id": citing, "to_kind": "artifact", "to_id": "agent/ses/note"})
	plant(t, database, "graph_nodes", map[string]any{"kind": "block", "id": "agent/ses/note#b1"})
<<<<<<< 05a4f6ee
	keyRows(t, database, classes, "artifact_versions", "artifacts", "document_blocks", "document_block_texts", "comments", "asks", "refs", "graph_nodes")
	sessions := rowProtection{Owner: new("session:ses"), Parties: []string{}}
	alphas := rowProtection{Project: new("ALPHA")}
	carolsAsk := rowProtection{Owner: new("person:carol"), Parties: []string{"person:carol"}}
	carolsComment := rowProtection{Owner: new("person:carol"), Parties: []string{"person:carol"},
		Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}}
	wantProtection(t, database, classes, map[string]rowProtection{
		"artifacts where session_id = 'ses'":    sessions,
		"document_blocks where block_id = 'b1'": sessions,
		"comments where id = '" + comment + "'": carolsComment,
		"refs where from_kind = 'comment'": {Owner: new("person:carol"), Parties: []string{"person:carol"},
			Targets: []string{}, TargetOwnerRequired: new(true), TargetParties: []string{}},
		"graph_nodes where kind = 'block'": {Owner: new("session:ses"), Parties: []string{},
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	keyRows(t, database, classes, "artifact_versions", "artifacts", "document_blocks", "document_block_texts", "comments", "asks", "refs", "graph_nodes")
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":    "- session:ses {}",
		"document_blocks where block_id = 'b1'": "- session:ses {}",
		"comments where id = '" + comment + "'": "- person:carol {} ",
		"refs where from_kind = 'comment'":      "- person:carol {} ",
		"graph_nodes where kind = 'block'":      "- session:ses {}",
=======
	keyRows(t, database, classes, "artifact_versions", "artifacts", "document_blocks", "document_block_texts", "comments", "refs", "graph_nodes")
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":    "- session:ses {}",
		"document_blocks where block_id = 'b1'": "- session:ses {}",
		"refs where from_kind = 'comment'":      "BETA - - {} true {}",
		"graph_nodes where kind = 'block'":      "- session:ses {} {} false {}",
>>>>>>> origin/legion/i19-e812
	})

	changeRow(t, database, `update artifact_versions set authors = '[{"kind":"session","id":"ses","project":"ALPHA"}]' where number = 2`)
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]any{"artifact_id": file, "number": 2}); err != nil {
		t.Fatalf("give the file's rows the key of its newest version: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"artifacts where session_id = 'ses'":    alphas,
		"document_blocks where block_id = 'b1'": alphas,
		"graph_nodes where kind = 'block'": {Project: new("ALPHA"),
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
		"refs where from_kind = 'artifact'": {Project: new("ALPHA"),
			Targets: []string{}, TargetOwnerRequired: new(true), TargetParties: []string{"person:carol"}},
		"refs where from_kind = 'comment'": {Owner: new("person:carol"), Parties: []string{"person:carol"},
			Targets: []string{"ALPHA"}, TargetOwnerRequired: new(false), TargetParties: []string{}},
		"artifact_versions where number = 1":      sessions,
		"comments where id = '" + comment + "'":   carolsComment,
		"asks where artifact_id = '" + file + "'": carolsAsk,
		"document_block_texts where version = 1":  sessions,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":      "ALPHA - -",
		"document_blocks where block_id = 'b1'":   "ALPHA - -",
		"graph_nodes where kind = 'block'":        "ALPHA - -",
		"refs where from_kind = 'artifact'":       "ALPHA - - ",
		"refs where from_kind = 'comment'":        "- person:carol {} ALPHA",
		"artifact_versions where number = 1":      "- session:ses {}",
		"comments where id = '" + comment + "'":   "- person:carol {} ",
		"asks where artifact_id = '" + file + "'": "- person:carol {}",
		"document_block_texts where version = 1":  "- session:ses {}",
=======
	if err := classes.copyKeys(ctx, database.Pool, "artifacts", map[string]any{"id": file}); err != nil {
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
>>>>>>> origin/legion/i19-e812
	})

	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 2, "text": "the private version", "project_key": "ALPHA"})
	plant(t, database, "doc_snapshots", map[string]any{"artifact_id": file, "name": "private", "version": 2})
	keyRows(t, database, classes, "doc_snapshots")
	plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": 3, "owner": "session:ses", "parties": "{}"})
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]any{"artifact_id": file, "number": 3}); err != nil {
		t.Fatalf("give the file's rows the next writer's key: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"artifacts where session_id = 'ses'":    sessions,
		"document_blocks where block_id = 'b1'": sessions,
		"graph_nodes where kind = 'block'": {Owner: new("session:ses"), Parties: []string{},
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
		"refs where from_kind = 'artifact'": {Owner: new("session:ses"), Parties: []string{},
			Targets: []string{}, TargetOwnerRequired: new(true), TargetParties: []string{"person:carol"}},
		"refs where from_kind = 'comment'": {Owner: new("person:carol"), Parties: []string{"person:carol"},
			Targets: []string{}, TargetOwnerRequired: new(true), TargetParties: []string{}},
		"artifact_versions where number = 2":      alphas,
		"document_block_texts where version = 2":  alphas,
		"doc_snapshots where name = 'private'":    alphas,
		"comments where id = '" + comment + "'":   carolsComment,
		"asks where artifact_id = '" + file + "'": carolsAsk,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":      "- session:ses {}",
		"document_blocks where block_id = 'b1'":   "- session:ses {}",
		"graph_nodes where kind = 'block'":        "- session:ses {}",
		"refs where from_kind = 'artifact'":       "- session:ses {} ",
		"refs where from_kind = 'comment'":        "- person:carol {} ",
		"artifact_versions where number = 2":      "ALPHA - -",
		"document_block_texts where version = 2":  "ALPHA - -",
		"doc_snapshots where name = 'private'":    "ALPHA - -",
		"comments where id = '" + comment + "'":   "- person:carol {} ",
		"asks where artifact_id = '" + file + "'": "- person:carol {}",
=======
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":     "- session:ses {}",
		"document_blocks where block_id = 'b1'":  "- session:ses {}",
		"graph_nodes where kind = 'block'":       "- session:ses {} {} false {}",
		"refs where from_kind = 'artifact'":      "- session:ses {} {BETA} false {}",
		"refs where from_kind = 'comment'":       "BETA - - {} true {}",
		"artifact_versions where number = 2":     "ALPHA - -",
		"document_block_texts where version = 2": "ALPHA - -",
		"doc_snapshots where name = 'private'":   "ALPHA - -",
>>>>>>> origin/legion/i19-e812
	})
}

func TestACopiedKeyReachesARowThatAnotherTransactionWasKeying(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "commit_pull_reads")
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "workflow_nodes", map[string]any{"kind": "step", "id": "s1", "made_by": map[string]any{"kind": "session", "id": "maker", "project": "ALPHA"}})
	keyRows(t, database, classes, "workflow_nodes")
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
	wantProtection(t, database, classes, map[string]rowProtection{
		"workflow_tuples where from_id = 's1'": {Project: new("BETA"),
			Targets: []string{}, TargetOwnerRequired: new(false), TargetParties: []string{}},
	})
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
<<<<<<< 05a4f6ee
	writtenIn := func(project string) map[string]any {
		return map[string]any{"kind": "session", "id": "ses", "project": project}
	}
	inBeta := func(targets ...string) rowProtection {
		return rowProtection{Project: new("BETA"), Targets: targets, TargetOwnerRequired: new(false), TargetParties: []string{}}
	}
	plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:other", "author": writtenIn("ALPHA")})
	plant(t, database, "messages", map[string]any{"id": quoting, "target": "session:ses", "author": writtenIn("BETA"), "in_reply_to": quoted,
		"replies_to_quote": "the quoted words"})
	plant(t, database, "messages", map[string]any{"id": other, "target": "session:other", "author": writtenIn("GAMMA")})
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	author := map[string]any{"kind": "session", "id": "ses"}
	plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:other", "author": author, "project_key": "ALPHA"})
	plant(t, database, "messages", map[string]any{"id": quoting, "target": "session:ses", "author": author, "in_reply_to": quoted,
		"replies_to_quote": "the quoted words", "project_key": "BETA"})
	plant(t, database, "messages", map[string]any{"id": other, "target": "session:other", "author": author, "project_key": "GAMMA"})
=======
	author := map[string]any{"kind": "session", "id": "ses"}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "ALPHA"}, "project_key": "ALPHA"})
	plant(t, database, "messages", map[string]any{"id": quoting, "target": "session:ses", "author": map[string]any{"kind": "session", "id": "ses", "project": "BETA"}, "in_reply_to": quoted,
		"replies_to_quote": "the quoted words", "project_key": "BETA"})
	plant(t, database, "messages", map[string]any{"id": other, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "GAMMA"}, "project_key": "GAMMA"})
>>>>>>> origin/legion/i19-e812
	plant(t, database, "refs", map[string]any{"from_kind": "message", "from_id": quoting, "to_kind": "message", "to_id": quoted})
	keyRows(t, database, classes, "messages", "refs")
	plant(t, database, "message_deliveries", map[string]any{"message_id": quoting, "attempt": 1, "delivery": "btw", "state": "sent"})
	plant(t, database, "events", map[string]any{"type": "message.created", "payload": map[string]any{"id": quoting}, "actor": writtenIn("BETA")})
	keyRows(t, database, classes, "message_deliveries", "events")
<<<<<<< 05a4f6ee
	var writer string
	var decides bool
	if err := database.Pool.QueryRow(ctx, `select writer_project, writer_decides from messages where id = $1`, quoting).
		Scan(&writer, &decides); err != nil || writer != "BETA" || !decides {
		t.Fatalf("the quoting message records writer project=%q decides=%t (%v), want its author's BETA", writer, decides, err)
	}
	wantProtection(t, database, classes, map[string]rowProtection{
		"messages where id = '" + quoting + "'": inBeta("ALPHA"),
		"message_deliveries where attempt = 1":  inBeta("ALPHA"),
		"events where type = 'message.created'": inBeta("ALPHA"),
		"refs where from_kind = 'message'":      inBeta("ALPHA"),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - ALPHA",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA}",
		"events where type = 'message.created'": "BETA - - ALPHA",
		"refs where from_kind = 'message'":      "BETA - - ALPHA",
=======
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA} false {}",
>>>>>>> origin/legion/i19-e812
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]any{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's new key: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"messages where id = '" + quoting + "'": inBeta("ALPHA"),
		"message_deliveries where attempt = 1":  inBeta("ALPHA"),
		"events where type = 'message.created'": inBeta("ALPHA"),
		"refs where from_kind = 'message'":      inBeta("GAMMA"),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - ALPHA",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA}",
		"events where type = 'message.created'": "BETA - - ALPHA",
		"refs where from_kind = 'message'":      "BETA - - GAMMA",
=======
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {GAMMA} false {}",
>>>>>>> origin/legion/i19-e812
	})

	changeRow(t, database, `update refs set to_id = $1 where from_kind = 'message'`, other)
	changeRow(t, database, `update messages set body = 'elsewhere', author = '{"kind":"session","id":"other"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]any{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's owner: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"messages where id = '" + quoting + "'": inBeta("ALPHA"),
		"refs where from_kind = 'message'":      inBeta("GAMMA"),
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - ALPHA",
		"refs where from_kind = 'message'":      "BETA - - GAMMA",
=======
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {GAMMA} false {}",
>>>>>>> origin/legion/i19-e812
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoting)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]any{"id": quoting}); err != nil {
		t.Fatalf("copy the quoting message's writer key: %v", err)
	}
<<<<<<< 05a4f6ee
	wantProtection(t, database, classes, map[string]rowProtection{
		"message_deliveries where attempt = 1":  inBeta("ALPHA"),
		"events where type = 'message.created'": inBeta("ALPHA"),
		"refs where from_kind = 'message'": {Project: new("GAMMA"),
			Targets: []string{"GAMMA"}, TargetOwnerRequired: new(false), TargetParties: []string{}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	wantBelongings(t, database, classes, map[string]string{
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA}",
		"events where type = 'message.created'": "BETA - - ALPHA",
		"refs where from_kind = 'message'":      "GAMMA - - GAMMA",
=======
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "GAMMA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "GAMMA - - {GAMMA} false {}",
>>>>>>> origin/legion/i19-e812
	})
}

func TestCopyKeysRefusesAnUnknownParentOrAnUnnamedRow(t *testing.T) {
	t.Parallel()
	for _, input := range []struct {
		parent string
		row    map[string]any
	}{
		{parent: `repo_projects; drop table projects`, row: map[string]any{"repo": "org/repo"}},
<<<<<<< 05a4f6ee
		{parent: "absent_relation", row: map[string]any{"id": "missing"}},
		{parent: "key_fills", row: map[string]any{"table_name": "issues"}},
		{parent: "people", row: map[string]any{"login": "carol"}},
		{parent: "graph_edges", row: map[string]any{"from_id": "x"}},
		{parent: "meaning_vectors_default", row: map[string]any{"project_key": "ALPHA"}},
		{parent: "request_keys", row: map[string]any{"key": "request"}},
		{parent: "search_records", row: map[string]any{"id": "record"}},
		{parent: "search_items", row: map[string]any{"kind": "message", "id": "item"}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		{parent: "request_keys", row: map[string]any{"key": "request"}},
=======
		{parent: "absent_relation", row: map[string]any{"id": "missing"}},
		{parent: "key_fills", row: map[string]any{"table_name": "issues"}},
		{parent: "people", row: map[string]any{"login": "carol"}},
		{parent: "graph_edges", row: map[string]any{"from_id": "x"}},
		{parent: "meaning_vectors_default", row: map[string]any{"project_key": "ALPHA"}},
		{parent: "request_keys"},
>>>>>>> origin/legion/i19-e812
		{parent: "repo_projects"},
<<<<<<< 05a4f6ee
		{parent: "request_keys"},
		{parent: "repo_projects", row: map[string]any{"repo": func() {}}},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
		{parent: "repo_projects", row: map[string]any{"repo": func() {}}},
>>>>>>> origin/legion/i19-e812
	} {
		if err := RowSecurityClasses.copyKeys(context.Background(), nil, input.parent, input.row); err == nil {
			t.Errorf("copy keys from %q with identity %v: want a refusal", input.parent, input.row)
		}
		if err := RowSecurityClasses.copyKeysInBatches(context.Background(), nil, input.parent, input.row); err == nil {
			t.Errorf("copy keys in batches from %q with identity %v: want a refusal", input.parent, input.row)
		}
	}
}
