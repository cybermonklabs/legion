package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

const asksApprovalDecodesVersion = 20261230031032

// 20261230031032 reads the approval asks a database already holds, under its trigger's lock, and
// refuses to finish over one that docs.ScanAsk does not decode, naming asks_approval_kind_check and
// how many it checked, so no database records the version while it holds such an ask. The same
// migration applies once that ask is gone, so the refusal is the ask's and not the migration's.
func TestTheApprovalDecodesMigrationRefusesAStoredApprovalItDoesNotDecode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, asksApprovalDecodesVersion-1)
	execFixture(t, ctx, store, "seed issue", `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Spec', '{"kind":"session","id":"s"}', 'U');
	`)
	const insert = `
		insert into asks (issue_key, author, question, options, kind, approval)
		values ('CORE-1', '{"kind":"session","id":"s"}', 'Approve spec.md (version 1)?',
			'[{"label":"Approve"},{"label":"Request changes"}]', 'approval', $1::jsonb)
		returning id::text`
	var decodes, undecodable string
	if err := store.Pool.QueryRow(ctx, insert, `{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1,"requested_version":1}`).Scan(&decodes); err != nil {
		t.Fatalf("store an approval ask that decodes: %v", err)
	}
	// 0053 admits it, by its exact keys; encoding/json puts "Version" on AskApproval.Version and
	// fails on the 1.5.
	if err := store.Pool.QueryRow(ctx, insert, `{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":1,"requested_version":1,"Version":1.5}`).Scan(&undecodable); err != nil {
		t.Fatalf("store an approval ask that does not decode before the migration: %v", err)
	}
	recorded := func() bool {
		t.Helper()
		var found bool
		if err := store.Pool.QueryRow(ctx, `select exists (select 1 from schema_migrations where version = $1)`, asksApprovalDecodesVersion).Scan(&found); err != nil {
			t.Fatalf("read the version row: %v", err)
		}
		return found
	}

	err := store.MigrateSet(ctx, migrationsThrough(t, asksApprovalDecodesVersion))
	state := ReadSQLState(err)
	if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "asks_approval_kind_check" {
		t.Fatalf("migration over an approval ask that does not decode: error = %v, want SQLSTATE %s naming asks_approval_kind_check", err, pgerrcode.CheckViolation)
	}
	if message := state.PgError().Message; !strings.Contains(message, "1 of the 2 stored approval asks") || !strings.Contains(message, undecodable) {
		t.Fatalf("refusal = %q, want it to count 1 of the 2 stored approval asks and name %s", message, undecodable)
	}
	if recorded() {
		t.Fatalf("version %d is recorded after the migration refused", asksApprovalDecodesVersion)
	}

	execFixture(t, ctx, store, "delete the approval ask that does not decode", `delete from asks where id = $1`, undecodable)
	if err := store.MigrateSet(ctx, migrationsThrough(t, asksApprovalDecodesVersion)); err != nil {
		t.Fatalf("migration over the approval ask %s alone, which decodes: %v", decodes, err)
	}
	if !recorded() {
		t.Fatalf("version %d is not recorded after the migration applied", asksApprovalDecodesVersion)
	}
}
