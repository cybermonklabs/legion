package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// anyRoleHoldersVersion is the migration that widens issue_role_holders.role from the six Legion
// roles to the role grammar (20261124122030_issue_role_holders_any_role).
const anyRoleHoldersVersion = 20261124122030

// The migration keeps every row the table holds and takes a role the deployment defines from then
// on: a database migrated through the version before it holds a tester's row, which the migration
// leaves as it is; after it the table stores a checker and a name of 32 characters, and its check
// still refuses the controller, a name with a capital and a name of 33 characters. The check is
// added not valid, so the migration reads no stored row: the catalog records it unvalidated.
func TestTheAnyRoleMigrationKeepsTheStoredHoldersAndTakesTheRoleGrammar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, anyRoleHoldersVersion-1)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('INFRA', 'Infra', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('INFRA-1', 'INFRA', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', 'tester', 'ses-t')`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	insert := func(role, session string) error {
		_, err := store.Pool.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('INFRA-1', $1, $2)`, role, session)
		return err
	}
	// The control: before the migration the table refuses a role the deployment defines.
	if err := insert("checker", "ses-c"); !sqlstate.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("before the migration the table answered the role checker with %v, want its check refusing it (%s)", err, pgerrcode.CheckViolation)
	}

	migrateAbove(t, store, anyRoleHoldersVersion-1, anyRoleHoldersVersion)

	var stored string
	if err := store.Pool.QueryRow(ctx, `select string_agg(role || '=' || session, ',' order by role) from issue_role_holders`).Scan(&stored); err != nil {
		t.Fatalf("read the stored holders: %v", err)
	}
	if stored != "tester=ses-t" {
		t.Fatalf("after the migration the table holds %q, want the tester's row it held, %q", stored, "tester=ses-t")
	}
	for role, session := range map[string]string{"checker": "ses-c", "a" + strings.Repeat("b", 31): "ses-32"} {
		if err := insert(role, session); err != nil {
			t.Errorf("after the migration the table refused the role %q: %v", role, err)
		}
	}
	for _, role := range []string{"controller", "Checker", "c" + strings.Repeat("h", 32)} {
		if err := insert(role, "ses-x"); !sqlstate.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("after the migration the table answered the role %q with %v, want its check refusing it (%s)", role, err, pgerrcode.CheckViolation)
		}
	}
	var validated bool
	if err := store.Pool.QueryRow(ctx, `
		select convalidated from pg_constraint
		where conrelid = 'issue_role_holders'::regclass and conname = 'issue_role_holders_role_check'
	`).Scan(&validated); err != nil {
		t.Fatalf("read the role check of issue_role_holders: %v", err)
	}
	if validated {
		t.Error("the role check is recorded validated, want it added not valid, which reads no stored row")
	}
}
