package store

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const roleHoldersBySessionVersion = 20261203183106

const releaseBeforeInsert = `
			insert into issue_role_holders (issue_key, role, session)
			select $1::text, published.role, published.session
			from unnest($2::text[], $3::text[]) as published(role, session)
			on conflict (issue_key, role) do nothing
		`

const releaseBeforeMark = `
			update issue_role_holders set daemon_proven = $4
			where issue_key = $1 and daemon_proven <> $4
			  and (role, session) in (select * from unnest($2::text[], $3::text[]))
		`

func wayBackOf(t *testing.T, file string) string {
	t.Helper()
	text, err := os.ReadFile("migrations/" + file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var lines []string
	in := false
	for _, line := range strings.Split(string(text), "\n") {
		if line == "-- begin;" {
			in = true
		}
		if in {
			lines = append(lines, strings.TrimPrefix(line, "-- "))
		}
		if in && line == "-- commit;" {
			return strings.Join(lines, "\n")
		}
	}
	t.Fatalf("%s holds no way back between `-- begin;` and `-- commit;`", file)
	return ""
}

// The migration keeps issue_role_holders as the release before has it — its primary key on
// (issue_key, role), its unique index on (issue_key, session) and its columns — and adds
// issue_role_session_holders keyed by (issue_key, session), filled from issue_role_holders with no
// claim, works_step false and the stored recorded_at. A write of the release before, which writes
// issue_role_holders alone with its `on conflict (issue_key, role)` insert, still succeeds and
// reaches the new table through the mirror trigger: an insert mirrors a row, a delete removes it. A
// write of this release sets legion.role_holders_by_session, which the trigger reads and skips, so
// its own write of issue_role_holders does not fire the trigger over a set it already wrote to
// issue_role_session_holders.
func TestTheBySessionMigrationAddsTheNewTableAndMirrorTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, roleHoldersBySessionVersion-1)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('INFRA', 'Infra', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issue_role_holders (issue_key, role, session, recorded_at) values ('INFRA-1', 'tester', 'ses-own', now() - interval '1 hour')`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}

	migrateAbove(t, store, roleHoldersBySessionVersion-1, roleHoldersBySessionVersion)

	var stored string
	if err := store.Pool.QueryRow(ctx, `select string_agg(role || '=' || session || ':' || claim || ':' || works_step, ',' order by session) from issue_role_session_holders`).Scan(&stored); err != nil {
		t.Fatalf("read the new table after the migration: %v", err)
	}
	if want := "tester=ses-own::false"; stored != want {
		t.Fatalf("the new table holds %q after the fill, want the tester's row with no claim and no step, %q", stored, want)
	}
	var carried bool
	if err := store.Pool.QueryRow(ctx, `
		select s.recorded_at = h.recorded_at
		from issue_role_session_holders s join issue_role_holders h on h.issue_key = s.issue_key and h.session = s.session
		where s.role = 'tester'
	`).Scan(&carried); err != nil || !carried {
		t.Fatalf("the fill carried recorded_at = %v, %v; want the stored time", carried, err)
	}

	if _, err := store.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-keyed')`); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("after the migration the table answered a second session of the tester with %v, want its key refusing it (%s)", err, pgerrcode.UniqueViolation)
	}

	if _, err := store.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"reviewer"}, []string{"ses-r"}); err != nil {
		t.Fatalf("the release before's insert: %v", err)
	}
	var mirrored string
	if err := store.Pool.QueryRow(ctx, `select coalesce(role, '') from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-r'`).Scan(&mirrored); err != nil || mirrored != "reviewer" {
		t.Fatalf("the trigger mirrored the release before's insert as role %q, %v; want reviewer", mirrored, err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from issue_role_holders where issue_key = 'INFRA-1' and role = 'reviewer'`); err != nil {
		t.Fatalf("the release before's delete: %v", err)
	}
	var present bool
	if err := store.Pool.QueryRow(ctx, `select exists (select 1 from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-r')`).Scan(&present); err != nil || present {
		t.Fatalf("after the release before's delete the new table still holds ses-r = %v, %v; want the trigger to have removed it", present, err)
	}

	if _, err := store.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"planner"}, []string{"ses-p"}); err != nil {
		t.Fatalf("the release before's insert of the planner: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `update issue_role_session_holders set claim = 'claim-p', works_step = true where session = 'ses-p'`); err != nil {
		t.Fatalf("seed ses-p's claim and step: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, releaseBeforeMark, "INFRA-1", []string{"planner"}, []string{"ses-p"}, true); err != nil {
		t.Fatalf("the release before's mark of the planner: %v", err)
	}
	var updatedRole, updatedClaim string
	var updatedStep bool
	if err := store.Pool.QueryRow(ctx, `
		select role, claim, works_step from issue_role_session_holders where session = 'ses-p'
	`).Scan(&updatedRole, &updatedClaim, &updatedStep); err != nil || updatedRole != "planner" || updatedClaim != "" || updatedStep {
		t.Fatalf("the trigger's UPDATE arm mirrored ses-p as role %q claim=%q step=%v, %v; want planner with claim and step reset", updatedRole, updatedClaim, updatedStep, err)
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		t.Fatalf("set the marker: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'merger', 'ses-m')`); err != nil {
		t.Fatalf("the marked write of the legacy table: %v", err)
	}
	var fired bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-m')`).Scan(&fired); err != nil || fired {
		t.Fatalf("the trigger fired for a marked write = %v, %v; want it to skip a write of this release", fired, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `select exists (select 1 from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-m')`).Scan(&fired); err != nil || fired {
		t.Fatalf("after the marked write committed the new table holds ses-m = %v, %v; want none", fired, err)
	}
}

// The way back drops the trigger, its function and the new table, and deletes the version row, so
// the roll forward runs the migration again. It leaves issue_role_holders untouched.
func TestTheBySessionMigrationWayBackDropsTheNewTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, roleHoldersBySessionVersion)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('INFRA', 'Infra', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-own')`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	if _, err := store.Pool.Exec(ctx, wayBackOf(t, "20261203183106_issue_role_holders_by_session.up.sql")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	var exists bool
	if err := store.Pool.QueryRow(ctx, `select exists (select 1 from information_schema.tables where table_name = 'issue_role_session_holders')`).Scan(&exists); err != nil || exists {
		t.Fatalf("after the way back issue_role_session_holders still exists = %v, %v; want it dropped", exists, err)
	}
	var stored string
	if err := store.Pool.QueryRow(ctx, `select string_agg(role || '=' || session, ',' order by role) from issue_role_holders`).Scan(&stored); err != nil || stored != "tester=ses-own" {
		t.Fatalf("after the way back issue_role_holders holds %q, %v; want it untouched", stored, err)
	}
	var recorded int
	if err := store.Pool.QueryRow(ctx, `select count(*) from schema_migrations where version = $1`, roleHoldersBySessionVersion).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("after the way back the version is recorded %d times, %v; want none", recorded, err)
	}
	if _, err := store.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"planner"}, []string{"ses-p"}); err != nil {
		t.Fatalf("after the way back the release before's insert answered %v, want it taken", err)
	}
	if err := store.MigrateThrough(ctx, roleHoldersBySessionVersion); err != nil {
		t.Fatalf("roll forward through %d: %v", roleHoldersBySessionVersion, err)
	}
	if _, err := store.Pool.Exec(ctx, releaseBeforeInsert, "INFRA-1", []string{"reviewer"}, []string{"ses-r"}); err != nil {
		t.Fatalf("after the roll forward the release before's insert answered %v, want it taken", err)
	}
	var role string
	if err := store.Pool.QueryRow(ctx, `select role from issue_role_session_holders where issue_key = 'INFRA-1' and session = 'ses-r'`).Scan(&role); err != nil || role != "reviewer" {
		t.Fatalf("after the roll forward the trigger mirrored ses-r as %q, %v; want reviewer", role, err)
	}
}
