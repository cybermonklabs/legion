package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	projectsGatedStepsCheckVersion = 20270101052001
	artifactsRoleCheckValidVersion = 20270101052005
	decisionsValuesSeedStatement   = `
		insert into projects (key, name, default_assignee, gated_steps) values
			('ALL', 'All', 'alice', '{decisions,criteria,spec}'), ('ALONE', 'Alone', 'alice', '{decisions}'),
			('NEW', 'New', 'alice', '{criteria}'), ('NONE', 'None', 'alice', '{}');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('ALL-1', 'ALL', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by) values
			('a0000000-0000-4000-8000-000000000001', 'ALL-1', 'ALL', 'decisions-md', 'decisions.md', 'doc', 'decisions', '{"kind":"user","id":"alice"}'),
			('a0000000-0000-4000-8000-000000000002', 'ALL-1', 'ALL', 'plan-md', 'plan.md', 'doc', 'plan', '{"kind":"user","id":"alice"}');
		insert into design_gates (issue, step, artifact_id) values
			('ALL-1', 'decisions', 'a0000000-0000-4000-8000-000000000001'), ('ALL-1', 'criteria', 'a0000000-0000-4000-8000-000000000002')`
)

func TestTheMigrationsTakeEachStoredDecisionsValueOutAndRefuseANewOne(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, projectsGatedStepsCheckVersion-1)
	execFixture(t, ctx, database, "store the values as an earlier release did", decisionsValuesSeedStatement)

	if err := database.migrate(ctx, migrationsThrough(t, artifactsRoleCheckValidVersion)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	contentWant(t, database, `select string_agg(key || gated_steps::text, ' ' order by key) from projects`, "ALL{criteria,spec} ALONE{spec} NEW{criteria} NONE{}")
	contentWant(t, database, `select string_agg(issue || ' ' || step, ', ') from design_gates`, "ALL-1 criteria")
	contentWant(t, database, `select string_agg(slug || ' ' || coalesce(role, 'none'), ', ' order by slug) from artifacts`, "decisions-md none, plan-md plan")
	contentWant(t, database, `select string_agg(id::text, ' ') from decisions_documents()`, "a0000000-0000-4000-8000-000000000001")
	contentWant(t, database, `select string_agg(conname || ' ' || convalidated, ', ' order by conname) from pg_constraint
		where conname in ('artifacts_role_check', 'design_gates_step_check', 'projects_gated_steps_check')`,
		"artifacts_role_check true, design_gates_step_check true, projects_gated_steps_check true")
	for constraint, write := range map[string]string{
		"artifacts_role_check":       `update artifacts set role = 'decisions' where slug = 'decisions-md'`,
		"design_gates_step_check":    `insert into design_gates (issue, step, artifact_id) values ('ALL-1', 'decisions', 'a0000000-0000-4000-8000-000000000001')`,
		"projects_gated_steps_check": `update projects set gated_steps = '{decisions,spec}' where key = 'NEW'`,
	} {
		_, err := database.Pool.Exec(ctx, write)
		if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != constraint {
			t.Errorf("a write of decisions is answered %v, want the refusal of %s", err, constraint)
		}
	}
}

func TestTheMigrationsStopAtADecisionsDocumentThatItsSlugDoesNotName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, projectsGatedStepsCheckVersion-1)
	execFixture(t, ctx, database, "store the values as an earlier release did", decisionsValuesSeedStatement)
	execFixture(t, ctx, database, "give the document another slug", `update artifacts set slug = 'choices-md' where role = 'decisions'`)

	err := database.migrate(ctx, migrationsThrough(t, artifactsRoleCheckValidVersion))
	if state := ReadSQLState(err); !state.Is(pgerrcode.RaiseException) ||
		!strings.Contains(state.PgError().Message, "a0000000-0000-4000-8000-000000000001") {
		t.Fatalf("the migration over a decisions document at another slug answers %v, want its stop with the document's id", err)
	}
	execFixture(t, ctx, database, "rename the document as the release before does", `update artifacts set name = 'choices.md' where slug = 'choices-md'`)
	contentWant(t, database, `select name || ' ' || role from artifacts where slug = 'choices-md'`, "choices.md decisions")
	execFixture(t, ctx, database, "name the document by its slug", `update artifacts set slug = 'decisions-md', role = null where slug = 'choices-md'`)
	if err := database.migrate(ctx, migrationsThrough(t, artifactsRoleCheckValidVersion)); err != nil {
		t.Fatalf("migrate once the slug names the document: %v", err)
	}
	contentWant(t, database, `select string_agg(id::text, ' ') from decisions_documents()`, "a0000000-0000-4000-8000-000000000001")
}
