package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCanonicalForeignKeyBindingsPreserveOriginalAssociations(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create table public.projects (key text primary key);
		create table public.issues (key text primary key, project_key text not null);
		create table public.artifacts (
			id uuid primary key, project_key text, issue_key text, session_id text, subject_project text not null,
			constraint artifacts_project_key_fkey foreign key (project_key) references public.projects(key),
			constraint artifacts_issue_key_fkey foreign key (issue_key) references public.issues(key),
			constraint artifacts_one_owner check (case when session_id is null then project_key is not null
				else session_id <> '' and issue_key is null and project_key is null end));
		create table public.deploys (id bigint primary key, project_key text not null);
		create table public.pull_request_deploys (
			repo text, number integer, deploy_id bigint not null, primary key (repo, number),
			constraint pull_request_deploys_deploy_id_fkey foreign key (deploy_id) references public.deploys(id));
		create table public.delivery_pull_requests (
			repo text, number integer, issue_key text, deploy_id bigint, project_key text not null,
			primary key (repo, number),
			constraint delivery_pull_requests_issue_key_fkey foreign key (issue_key) references public.issues(key) on delete set null);
		insert into public.projects values ('ALPHA'), ('BETA');
		insert into public.issues values ('ALPHA-1', 'ALPHA');
		insert into public.deploys values (1, 'ALPHA'), (2, 'ALPHA');
		insert into public.pull_request_deploys values ('example/repo', 1, 1);
		insert into public.delivery_pull_requests values ('example/repo', 1, null, null, 'ALPHA');
		alter table public.delivery_pull_requests add constraint delivery_pull_requests_deploy_id_fkey
			foreign key (deploy_id) references public.deploys(id) not valid;
	`); err != nil {
		t.Fatal(err)
	}
	catalog, err := readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"artifacts", "delivery_pull_requests", "pull_request_deploys"} {
		metadata, err := RowSecurityForeignKeys(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deriveCatalogForeignKeys(ctx, database.Pool, table, catalog[table], catalog, metadata); err != nil {
			t.Fatalf("derive %s foreign keys: %v", table, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into public.artifacts values
			('00000000-0000-4000-8000-000000000001', 'ALPHA', 'ALPHA-1', null, 'ALPHA'),
			('00000000-0000-4000-8000-000000000002', null, null, 'conversation', 'BETA');
		update public.artifacts set subject_project = 'ALPHA' where session_id = 'conversation';
		insert into public.delivery_pull_requests values ('example/repo', 2, null, 2, 'ALPHA');
		update public.delivery_pull_requests set deploy_id = 1 where number = 1;
		update public.delivery_pull_requests set deploy_id = null where number = 1;
	`); err != nil {
		t.Fatalf("independent document home or optional deploy association was refused: %v", err)
	}
	var home string
	if err := database.Pool.QueryRow(ctx, `select subject_project from public.artifacts
		where session_id = 'conversation' and project_key is null`).Scan(&home); err != nil || home != "ALPHA" {
		t.Fatalf("conversation home = %q, %v; want ALPHA without explicit project placement", home, err)
	}
	for _, test := range []struct {
		name       string
		sql        string
		constraint string
	}{
		{"absent explicit project", `insert into public.artifacts values
			('00000000-0000-4000-8000-000000000003', 'MISSING', null, null, 'BETA')`, "artifacts_project_key_fkey"},
		{"mismatched issue home", `insert into public.artifacts values
			('00000000-0000-4000-8000-000000000004', 'ALPHA', 'ALPHA-1', null, 'BETA')`, "artifacts_issue_key_fkey_row_security_fkey"},
		{"absent deploy", `update public.delivery_pull_requests set deploy_id = 404 where number = 1`, "delivery_pull_requests_deploy_id_fkey"},
		{"changed deploy identity", `update public.deploys set id = 3 where id = 2`, "delivery_pull_requests_deploy_id_fkey"},
		{"deleted deploy", `delete from public.deploys where id = 2`, "delivery_pull_requests_deploy_id_fkey"},
		{"old attribution retained", `delete from public.deploys where id = 1`, "pull_request_deploys_deploy_id_fkey"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := database.Pool.Exec(ctx, test.sql)
			var violation *pgconn.PgError
			if !errors.As(err, &violation) || violation.Code != "23503" || violation.ConstraintName != test.constraint {
				t.Fatalf("write error = %v; want foreign-key violation from %s", err, test.constraint)
			}
		})
	}
	catalog, err = readKeyCatalog(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := catalog["artifacts"].constraints["artifacts_project_key_fkey_row_security_fkey"]; exists {
		t.Fatal("artifacts_project_key_fkey generated a composite foreign key on projects")
	}
	if _, exists := catalog["delivery_pull_requests"].constraints["delivery_pull_requests_deploy_id_fkey_row_security_fkey"]; exists {
		t.Fatal("delivery_pull_requests_deploy_id_fkey generated a composite foreign key on deploys")
	}
	original := catalog["delivery_pull_requests"].constraints["delivery_pull_requests_deploy_id_fkey"]
	if original.Kind != "f" || !original.Enforced || original.Validated || original.ParentSchema != "public" || original.Parent != "deploys" ||
		!slices.Equal(original.Columns, []string{"deploy_id"}) || !slices.Equal(original.ParentColumns, []string{"id"}) ||
		original.OnUpdate != "a" || original.OnDelete != "a" || original.Match != "s" || original.Deferrable || original.Deferred {
		t.Fatalf("deploy association changed its original unvalidated identity or actions: %+v", original)
	}
	if _, err := RowSecurityMetadataFor(RowSecurityClasses, "delivery_pull_requests"); err == nil {
		t.Fatal("repository ownership metadata was accepted without an authoritative source")
	}
}
