package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// issuesRepoLowerVersion adds issues_repo_lower, check (repo = lower(repo)), not valid: the lower
// case form the repository rule, dispatch_repo_visible (20261128165628), reads issues.repo in.
const issuesRepoLowerVersion = 20261130181114

// issuesRepoLowerValidatedVersion validates issues_repo_lower over every stored issue.
const issuesRepoLowerValidatedVersion = 20261130181127

// refusedByCheck reports whether err is Postgres's refusal of a row by the check named constraint.
func refusedByCheck(err error, constraint string) bool {
	var refusal *pgconn.PgError
	return errors.As(err, &refusal) && refusal.Code == "23514" && refusal.ConstraintName == constraint
}

// issuesRepoLowerValidated reads whether issues_repo_lower is on issues and validated.
func issuesRepoLowerValidated(t *testing.T, store *Store) (exists, validated bool) {
	t.Helper()
	err := store.Pool.QueryRow(context.Background(), `
		select count(*) = 1, coalesce(bool_and(convalidated), false) from pg_constraint
		where conrelid = 'public.issues'::regclass and conname = 'issues_repo_lower'`).Scan(&exists, &validated)
	if err != nil {
		t.Fatalf("read issues_repo_lower from the catalog: %v", err)
	}
	return exists, validated
}

// censusOfOne takes the pre-deploy census of the migrations through version, of which only version
// is pending, and answers its count and whether the census refuses.
func censusOfOne(t *testing.T, store *Store, version int) (int64, bool) {
	t.Helper()
	report, err := census(context.Background(), store.Pool.Config().ConnString(), migrationsThrough(t, version), pgmigrate.CensusOptions{})
	if err != nil {
		t.Fatalf("census of %d: %v", version, err)
	}
	if len(report.Pending) != 1 || report.Pending[0].Count == nil {
		t.Fatalf("census of %d did not answer one count:\n%s", version, reportText(report))
	}
	return *report.Pending[0].Count, report.Refused()
}

// The repository rule compares a repository by the lower case form of the name it is given, so
// both columns it reads hold only that form. Over an issue whose repository is stored as GitHub
// spells it (ACME-3, Acme/Widgets), the census of each migration of issues_repo_lower counts that
// issue alone and refuses the deploy. 20261130181114 still applies, since a not valid check reads no
// row, and from then on refuses every write of a row whose repository is not lower case, ACME-3's
// next write among them. 20261130181127 then refuses to validate it and applies nothing. Once the
// repository is lowered, both pass, the check is validated, and an insert or an update of a
// repository in mixed case is refused by issues_repo_lower, as one of a project's default
// repository is by its own check.
func TestAnIssueRepositoryIsLowerCaseFrom20261130181114AndEveryStoredOneFrom20261130181127(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesRepoLowerVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'acme/widgets');
		insert into issues (key, project_key, number, title, created_by, rank, repo) values
			('ACME-1', 'ACME', 1, 'In lower case', '{"kind":"user","id":"alice"}', 'U1', 'acme/widgets'),
			('ACME-2', 'ACME', 2, 'Of no repository', '{"kind":"user","id":"alice"}', 'U2', null),
			('ACME-3', 'ACME', 3, 'As GitHub spells it', '{"kind":"user","id":"alice"}', 'U3', 'Acme/Widgets');
	`); err != nil {
		t.Fatalf("seed three issues, one of a repository in mixed case: %v", err)
	}

	if count, refused := censusOfOne(t, store, issuesRepoLowerVersion); count != 1 || !refused {
		t.Fatalf("census of %d = %d (refused %t), want 1, ACME-3 alone, and a refusal", issuesRepoLowerVersion, count, refused)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issuesRepoLowerVersion)); err != nil {
		t.Fatalf("migrate to %d over a repository in mixed case: %v", issuesRepoLowerVersion, err)
	}
	if exists, validated := issuesRepoLowerValidated(t, store); !exists || validated {
		t.Fatalf("after %d issues_repo_lower exists %t, validated %t; want it added not valid", issuesRepoLowerVersion, exists, validated)
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Renamed' where key = 'ACME-3'`); !refusedByCheck(err, "issues_repo_lower") {
		t.Fatalf("a write of ACME-3, stored as Acme/Widgets, after %d: %v, want SQLSTATE 23514 from issues_repo_lower", issuesRepoLowerVersion, err)
	}
	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Renamed' where key = 'ACME-1'`); err != nil {
		t.Fatalf("a write of ACME-1, stored as acme/widgets, after %d: %v", issuesRepoLowerVersion, err)
	}

	migrateAbove(t, store, issuesRepoLowerVersion, issuesRepoLowerValidatedVersion-1)
	if count, refused := censusOfOne(t, store, issuesRepoLowerValidatedVersion); count != 1 || !refused {
		t.Fatalf("census of %d = %d (refused %t), want 1, ACME-3 alone, and a refusal", issuesRepoLowerValidatedVersion, count, refused)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issuesRepoLowerValidatedVersion)); !refusedByCheck(err, "issues_repo_lower") {
		t.Fatalf("migrate to %d over ACME-3: %v, want SQLSTATE 23514 from issues_repo_lower", issuesRepoLowerValidatedVersion, err)
	}
	if _, validated := issuesRepoLowerValidated(t, store); validated || schemaVersion(t, store) >= issuesRepoLowerValidatedVersion {
		t.Fatalf("after the refusal issues_repo_lower is validated %t at schema %d, want it not valid below %d", validated, schemaVersion(t, store), issuesRepoLowerValidatedVersion)
	}

	if _, err := store.Pool.Exec(ctx, `update issues set repo = lower(repo) where key = 'ACME-3'`); err != nil {
		t.Fatalf("lower ACME-3's repository: %v", err)
	}
	if count, refused := censusOfOne(t, store, issuesRepoLowerValidatedVersion); count != 0 || refused {
		t.Fatalf("census of %d once ACME-3 is lowered = %d (refused %t), want 0 and no refusal", issuesRepoLowerValidatedVersion, count, refused)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issuesRepoLowerValidatedVersion)); err != nil {
		t.Fatalf("migrate to %d once ACME-3 is lowered: %v", issuesRepoLowerValidatedVersion, err)
	}
	if exists, validated := issuesRepoLowerValidated(t, store); !exists || !validated {
		t.Fatalf("after %d issues_repo_lower exists %t, validated %t; want it validated", issuesRepoLowerValidatedVersion, exists, validated)
	}

	for _, row := range []struct {
		name, statement, constraint string
	}{
		{"an issue inserted in mixed case", `insert into issues (key, project_key, number, title, created_by, rank, repo)
			values ('ACME-4', 'ACME', 4, 'Four', '{"kind":"user","id":"alice"}', 'U4', 'Acme/Gadgets')`, "issues_repo_lower"},
		{"an issue's repository updated to mixed case", `update issues set repo = 'acme/Widgets' where key = 'ACME-1'`, "issues_repo_lower"},
		{"a project inserted with a default repository in mixed case", `insert into projects (key, name, default_assignee, default_repo)
			values ('BETA', 'Beta', 'alice', 'Beta/Tools')`, "projects_default_repo_check"},
		{"a project's default repository updated to mixed case", `update projects set default_repo = 'Acme/Widgets' where key = 'ACME'`, "projects_default_repo_check"},
	} {
		if _, err := store.Pool.Exec(ctx, row.statement); !refusedByCheck(err, row.constraint) {
			t.Errorf("%s: %v, want SQLSTATE 23514 from %s", row.name, err, row.constraint)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ('BETA', 'Beta', 'alice', 'beta/tools');
		insert into issues (key, project_key, number, title, created_by, rank, repo) values
			('BETA-1', 'BETA', 1, 'One', '{"kind":"user","id":"alice"}', 'U1', 'beta/tools'),
			('BETA-2', 'BETA', 2, 'Two', '{"kind":"user","id":"alice"}', 'U2', null);
	`); err != nil {
		t.Fatalf("a project and issues of repositories in lower case, and of none: %v", err)
	}
}
