package main

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheNewerServersBranchesHaveOneName plants one branch at each place that only the newer server
// has, in that server's own migrated database, and lets the map name it. Each place names the branch
// as the merge window's repository does, a JSON value that is no branch stays, and no row holds the
// old name after the commit, though a deferred trigger of the server writes a repository's former
// default branch into another table.
func TestTheNewerServersBranchesHaveOneName(t *testing.T) {
	t.Parallel()
	database := openFillCompatibilityDatabase(t, "f860341")
	ctx := t.Context()
	const branch = "harbour/topic"
	planted := map[string]map[string]string{
		"check_result_supersessions": {
			"earlier_context": `{"branch": "BRANCH", "reason": "KEPT"}`,
			"later_context":   `{"branch": "BRANCH", "reason": "KEPT"}`,
		},
		"check_results":               {"run_branch": "BRANCH"},
		"check_state_sets":            {"pull_checks": `{"pulls": [{"repository": "octo/app", "branch": "BRANCH"}, {"branch": "BRANCH", "check": "KEPT"}], "branch": "KEPT"}`},
		"events":                      {"seq": "900001", "type": "pull_request.finalized", "payload": `{"repository": "octo/app", "base": "BRANCH", "reason": "KEPT"}`},
		"merge_window_repositories":   {"default_branch": "BRANCH"},
		"pull_request_heads":          {"base_sha_ref": "BRANCH"},
		"repository_default_branches": {"default_branch": "BRANCH"},
		"workflow_task_carried_heads": {
			"base_ref":         "BRANCH",
			"joined_approvals": `[{"verification_basis": {"branch": "BRANCH", "head": "KEPT"}, "branch": "KEPT"}]`,
		},
		"workflow_task_github_readiness_owed": {"basis": `["BRANCH", "KEPT", null, null, null, [], true, [], "BRANCH", {}, null, null, null, "BRANCH", "KEPT"]`},
		"workflow_task_pull_requests":         {"original_branch": "BRANCH"},
		"workflow_task_readiness_base_tips":   {"base_ref": "BRANCH", "repo": "octo/tip"},
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	list := func(query, table string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, query, table)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	const project, issue = "BNPRIV", "BNPRIV-1"
	exec(`insert into projects (key, name, default_assignee, visibility) values ('BNPRIV', 'Private', 'alice', 'private')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank) values ('BNPRIV-1', 'BNPRIV', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}', 'a')`)
	source := strings.NewReplacer("BRANCH", branch, "KEPT", branch)
	byType := map[string]string{
		"text": strings.Repeat("0", 40), "integer": "1", "bigint": "1", "boolean": "false", "jsonb": "{}", "uuid": "00000000-0000-4000-8000-000000000001",
		"timestamp with time zone": "2026-12-01T10:20:30Z", "text[]": "{}",
	}
	for table, columns := range planted {
		row := map[string]string{}
		for _, column := range list(`select attname || ' ' || format_type(atttypid, atttypmod) from pg_attribute
			where attrelid = $1::text::regclass and attnum > 0 and not attisdropped and attnotnull and not atthasdef and attidentity = ''`, table) {
			name, columnType, _ := strings.Cut(column, " ")
			value, known := byType[columnType]
			switch {
			case strings.HasSuffix(name, "issue_key"):
				value = issue
			case name == "project_key":
				value = project
			case name == "repo" || name == "repository":
				value = "octo/app"
			case !known:
				t.Fatalf("%s.%s has the type %s, for which this test has no value", table, name, columnType)
			}
			row[name] = value
		}
		for column, value := range columns {
			row[column] = source.Replace(value)
		}
		for _, constraint := range list(`select conname::text from pg_constraint where conrelid = $1::text::regclass and contype in ('c', 'f')`, table) {
			exec(fmt.Sprintf(`alter table %s drop constraint %s`, quoteIdent(table), quoteIdent(constraint)))
		}
		names := slices.Sorted(maps.Keys(row))
		values := make([]string, len(names))
		for i, name := range names {
			names[i], values[i] = quoteIdent(name), sqlLiteral(row[name])
		}
		exec(fmt.Sprintf(`alter table %s disable trigger user`, quoteIdent(table)))
		exec(fmt.Sprintf(`insert into %s (%s) values (%s)`, quoteIdent(table), strings.Join(names, ", "), strings.Join(values, ", ")))
		exec(fmt.Sprintf(`alter table %s enable trigger user`, quoteIdent(table)))
	}
	exec(`insert into workflow_task_readiness_repositories (repo) values ('octo/app')`)

	byTable := map[string][]copyRepoColumn{}
	rows, err := database.Pool.Query(ctx, copyRepoColumnsSQL)
	if err != nil {
		t.Fatal(err)
	}
	var c copyRepoColumn
	if _, err := pgx.ForEachRow(rows, []any{&c.table, &c.name, &c.typ, &c.category, &c.array}, func() error {
		byTable[c.table] = append(byTable[c.table], c)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var tables []copyIDTable
	for _, table := range slices.Sorted(maps.Keys(planted)) {
		tables = append(tables, copyIDTable{name: table, public: "$1::text[] is null"})
	}
	held, err := readPublicBranches(ctx, database.Pool, tables, byTable, []string{project})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := (copyVersionMaps{ids: &copyPrivateIDs{}, seed: 9502, branches: newCopyBranchMap(held)}).nameBranches(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var image string
	if err := database.Pool.QueryRow(ctx, `select default_branch from merge_window_repositories where repo = 'octo/app'`).Scan(&image); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[a-z]{7}/[a-z]{5}$`).MatchString(image) || image == branch {
		t.Fatalf("the merge window's repository names its default branch %q after the copy, want a made-up name", image)
	}
	copied := strings.NewReplacer("BRANCH", image, "KEPT", branch)
	for table, columns := range planted {
		for column, value := range columns {
			if !strings.Contains(value, "BRANCH") {
				continue
			}
			var named, left int
			if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select count(*) filter (where %[1]s = %[3]s), count(*) filter (where %[1]s = %[4]s) from %[2]s`,
				quoteIdent(column), quoteIdent(table), sqlLiteral(copied.Replace(value)), sqlLiteral(source.Replace(value)))).Scan(&named, &left); err != nil {
				t.Fatalf("read %s.%s: %v", table, column, err)
			}
			if named != 1 || left != 0 {
				t.Errorf("%s.%s names the branch %s in %d rows and by its old name in %d, want 1 and 0", table, column, image, named, left)
			}
		}
	}
}
