package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func seedRepositoryProjects(t *testing.T, database *Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email) values ('repository@example.com');
		insert into projects (key, name, default_assignee) values
			('SOLE', 'Sole', 'repository@example.com'), ('LEFT', 'Left', 'repository@example.com'),
			('RIGHT', 'Right', 'repository@example.com'), ('PRIVATE', 'Private', 'repository@example.com'),
			('EXTRA', 'Extra', 'repository@example.com');
	`); err != nil {
		t.Fatal(err)
	}
}

func TestTheRepositoryFillPicksTheOneOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRepositoryProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		update projects set default_repo = 'acme/sole' where key = 'SOLE';
		update projects set default_repo = 'acme/shared' where key in ('LEFT', 'RIGHT');
		update projects set default_repo = 'acme/private' where key = 'PRIVATE';
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "PRIVATE"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update projects set visibility = 'private' where key = 'PRIVATE';
		update projects set default_repo = 'acme/private' where key = 'EXTRA';
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.FillRepositoryOwners(t.Context()); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{
		"acme/sole":    "SOLE",
		"acme/shared":  "",
		"acme/private": "PRIVATE",
		"acme/unowned": "",
	} {
		got, err := database.RepositoryOwner(t.Context(), repo)
		if err != nil || got != want {
			t.Errorf("owner of %s = %q, %v; want %q", repo, got, err, want)
		}
	}
	if err := database.SetRepositoryOwner(t.Context(), "acme/sole", "", []byte(`{"kind":"system","id":"test"}`)); err != nil {
		t.Fatal(err)
	}
	if err := database.FillRepositoryOwners(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := database.RepositoryOwner(t.Context(), "acme/sole"); err != nil || got != "" {
		t.Fatalf("explicitly cleared repository re-inferred by FillRepositoryOwners: %q, %v", got, err)
	}
}

func TestARepositoryTakesItsOwnerWhenADefaultOrAVisibilityChanges(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRepositoryProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update projects set default_repo = 'acme/shared' where key in ('LEFT', 'RIGHT')`); err != nil {
		t.Fatal(err)
	}
	if got, err := database.RepositoryOwner(t.Context(), "acme/shared"); err != nil || got != "" {
		t.Fatalf("ambiguous public defaults owner = %q, %v; want unowned", got, err)
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "LEFT"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'LEFT'`); err != nil {
		t.Fatal(err)
	}
	if got, err := database.RepositoryOwner(t.Context(), "acme/shared"); err != nil || got != "LEFT" {
		t.Fatalf("one private default owner = %q, %v; want LEFT", got, err)
	}
	if err := database.SetRepositoryOwner(t.Context(), "ACME/Shared", "RIGHT", []byte(`{"kind":"system","id":"test"}`)); !errors.Is(err, ErrRepositoryOwnerPrivate) {
		t.Fatalf("transfer a private owner's repository: %v", err)
	}
	if err := database.SetRepositoryOwner(t.Context(), "acme/shared", "", []byte(`{"kind":"system","id":"test"}`)); !errors.Is(err, ErrRepositoryOwnerPrivate) {
		t.Fatalf("clear a private owner's repository: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'LEFT'`); err != nil {
		t.Fatal(err)
	}
	if err := database.SetRepositoryOwner(t.Context(), "acme/shared", "LEFT", []byte(`{"kind":"system","id":"test"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into repository_rekeys (repo) values ('acme/shared') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'LEFT'`); err == nil {
		t.Fatal("privacy completed while an owned repository's final rekey batch was still pending")
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "LEFT"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'LEFT'`); err != nil {
		t.Fatalf("privacy after final rekey batch committed: %v", err)
	}
}

func TestRepositoryOwnershipCheckIncludesEverySource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRepositoryProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		update projects set default_repo = 'acme/default' where key = 'SOLE';
		insert into issues (key, project_key, number, title, repo, created_by)
			values ('SOLE-1', 'SOLE', 1, 'Issue', 'acme/issue', '{"kind":"user","id":"repository@example.com"}');
		insert into issue_external_links (issue_key, kind, url)
			values ('SOLE-1', 'url', 'https://github.com/acme/linked/pull/3');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			values ('acme/head', 1, repeat('a', 40), 'open', 'SOLE-1');
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha, issue_key)
			values ('acme/merged', 2, 'Merged', 'https://github.com/acme/merged/pull/2', 'author', now(), repeat('b', 40), 'SOLE-1');
		insert into spec_sources (project_key, repo, branch, created_by)
			values ('SOLE', 'acme/spec', 'main', '{"kind":"system","id":"test"}');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('SOLE', 'acme/architecture', 'main', 1, '{"kind":"system","id":"test"}');
	`); err != nil {
		t.Fatal(err)
	}
	rows, err := database.CheckRepositoryOwners(t.Context(), "SOLE")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"acme/default":      true,
		"acme/issue":        false,
		"acme/linked":       false,
		"acme/head":         false,
		"acme/merged":       false,
		"acme/spec":         false,
		"acme/architecture": false,
	}
	if len(rows) != len(want) {
		t.Fatalf("check = %+v, want all seven sources", rows)
	}
	for _, row := range rows {
		owned, found := want[row.Repository]
		if !found || row.Owned != owned {
			t.Errorf("unexpected repository ownership: %+v", row)
		}
	}
}

func TestEveryRepositoryKeyedTableIsReKeyed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedRepositoryProjects(t, database)
	const repo = "acme/rekeyed"
	set := func(project string) {
		t.Helper()
		if err := database.SetRepositoryOwner(ctx, repo, project, []byte(`{"kind":"system","id":"test"}`)); err != nil {
			t.Fatal(err)
		}
	}
	set("LEFT")
	tables := repositoryKeyedTables(RowSecurityClasses)
	if len(tables) == 0 {
		t.Fatal("RowSecurityClasses lists no repository-keyed tables")
	}
	seedRepositoryKeyedRows(t, ctx, database, repo, tables)
	stale := func(project string) {
		t.Helper()
		for _, table := range tables {
			key := RowSecurityClasses[table].KeyColumn()
			held := `t.` + key + ` is distinct from $1`
			if project == "" {
				held = `t.` + key + ` is not null or $1 <> ''`
				if RowSecurityClasses.HoldsOwner(table) {
					held = `t.` + key + ` is not null or t.owner is distinct from 'deployment' or $1 <> ''`
				}
			}
			var rows, wrong int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where `+held+`) from public.`+table+` t`, project).Scan(&rows, &wrong); err != nil {
				t.Fatalf("read the keys of %s: %v", table, err)
			}
			if rows == 0 || wrong != 0 {
				t.Errorf("owner %q: %s holds %d rows, %d of them under another key", project, table, rows, wrong)
			}
		}
	}
	set("RIGHT")
	stale("RIGHT")
	set("")
	stale("")
}

func repositoryKeyedTables(classes RowSecurityList) []string {
	var tables []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.Keyed() || table.Unkeyed || table.View || table.PartitionOf != "" || name == "repo_projects" {
			continue
		}
		if reachesParent(classes, name, "repo_projects", nil) {
			tables = append(tables, name)
		}
	}
	return tables
}

func reachesParent(classes RowSecurityList, name, ancestor string, seen []string) bool {
	if slices.Contains(seen, name) {
		return false
	}
	seen = append(seen, name)
	for _, parent := range classes[name].Parents {
		if parent.Copy {
			continue
		}
		if parent.Table == ancestor || reachesParent(classes, parent.Table, ancestor, seen) {
			return true
		}
	}
	return false
}

func seedRepositoryKeyedRows(t *testing.T, ctx context.Context, database *Store, repo string, keyed []string) {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to seed the repository's rows: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tables, err := seedTables(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	done := map[string]bool{}
	var write func(name string)
	write = func(name string) {
		t.Helper()
		if done[name] {
			return
		}
		done[name] = true
		table := tables[name]
		if table == nil {
			t.Fatalf("the catalog holds no table %s", name)
		}
		if !slices.Contains(keyed, name) {
			var held bool
			if err := conn.QueryRow(ctx, "select exists (select from "+name+")").Scan(&held); err != nil {
				t.Fatalf("read whether %s holds a row: %v", name, err)
			}
			if held {
				return
			}
		}
		for _, parent := range slices.Concat(RowSecurityClasses[name].Parents, RowSecurityClasses[name].Targets) {
			if parent.Table != name && slices.Contains(keyed, parent.Table) {
				write(parent.Table)
			}
		}
		parentRows := map[string][][]string{}
		for _, key := range table.keys {
			if key.parent == name || !seedWritesKey(table, key) {
				continue
			}
			write(key.parent)
			rows, err := parentKeys(ctx, conn, key)
			if err != nil {
				t.Fatalf("read the rows %s refers to in %s: %v", name, key.parent, err)
			}
			parentRows[key.name] = rows
		}
		row := map[string]string{}
		if entry, ok := seedEntryRows(name); ok {
			maps.Copy(row, entry[len(entry)-1])
		}
		for _, column := range table.columns {
			switch column.name {
			case "repo":
				row[column.name] = "'" + repo + "'"
			case "head_sha", "sha", "commit_sha", "merge_sha", "base_sha":
				row[column.name] = seedCommitSHA
			}
			if column.typeName == "jsonb" && (column.name == "groups" || column.name == "entries") {
				row[column.name] = "'[]'::jsonb"
			}
		}
		switch name {
		case "ci_commit_statuses":
			row["body_omitted"] = "true"
		case "merge_bot_marks":
			row["kind"], row["judgement"] = "'judgement'", "1"
		}
		statement, args, err := seedInsert(table, row, 2, parentRows)
		if err != nil {
			t.Fatalf("make the row of %s: %v", name, err)
		}
		if _, err := conn.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	for _, name := range keyed {
		write(name)
	}
}

func TestRepositoryOwnerFillNormalizesLegacyNamesAndRejectsCaseCollisions(t *testing.T) {
	t.Parallel()
	for _, collision := range []bool{false, true} {
		t.Run(fmt.Sprintf("collision=%t", collision), func(t *testing.T) {
			database := openTestStore(t)
			seedRepositoryProjects(t, database)
			if _, err := database.Pool.Exec(t.Context(), `
				alter table repo_projects disable trigger repository_owner_guard;
				insert into repo_projects (repo, project, created_by)
				values ('Acme/Legacy', 'LEFT', '{"kind":"system","id":"legacy"}');
				alter table repo_projects enable trigger repository_owner_guard;
			`); err != nil {
				t.Fatal(err)
			}
			if collision {
				if _, err := database.Pool.Exec(t.Context(), `
					insert into repo_projects (repo, project, created_by)
					values ('acme/legacy', 'RIGHT', '{"kind":"system","id":"legacy"}')
				`); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := database.PrepareRepositoryPrivacy(t.Context(), "LEFT"); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'LEFT'`); err != nil {
					t.Fatal(err)
				}
			}
			err := database.FillRepositoryOwners(t.Context())
			if collision {
				if !errors.Is(err, ErrRepositoryOwnershipCaseCollision) {
					t.Fatalf("conflicting case variants: %v, want case-collision refusal", err)
				}
				var unchanged bool
				if err := database.Pool.QueryRow(t.Context(), `
					select count(*) = 2 and bool_and(
						(repo = 'Acme/Legacy' and project = 'LEFT') or
						(repo = 'acme/legacy' and project = 'RIGHT'))
					from repo_projects
				`).Scan(&unchanged); err != nil || !unchanged {
					t.Fatalf("collision chose or changed an owner: unchanged=%t, %v", unchanged, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if project, err := database.RepositoryOwner(t.Context(), "acme/legacy"); err != nil || project != "LEFT" {
				t.Fatalf("normalized legacy owner = %q, %v; want LEFT", project, err)
			}
			var stale int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from repo_projects where repo <> lower(repo)`).Scan(&stale); err != nil || stale != 0 {
				t.Fatalf("mixed-case mappings after fill: %d, %v", stale, err)
			}
		})
	}
}

func TestLegacyRepositoryRoutingDoesNotGrantSecurityOwnership(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261225190509)
	seedRepositoryProjects(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into repo_projects (repo, project, created_by) values
			('acme/legacy-only', 'LEFT', '{"kind":"system","id":"legacy-routing"}'),
			('acme/default', 'LEFT', '{"kind":"system","id":"legacy-routing"}');
		update projects set default_repo = 'acme/default' where key = 'RIGHT';
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := database.FillRepositoryOwners(t.Context()); err != nil {
		t.Fatal(err)
	}
	for repository, want := range map[string]string{"acme/legacy-only": "", "acme/default": "RIGHT"} {
		if got, err := database.RepositoryOwner(t.Context(), repository); err != nil || got != want {
			t.Errorf("security owner of %s after routing-map upgrade = %q, %v; want %q", repository, got, err, want)
		}
	}
}
