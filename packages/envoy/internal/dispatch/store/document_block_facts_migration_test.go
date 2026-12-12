package store

import (
	"context"
	"testing"
)

func TestTheFactsMigrationDoesNotClaimOrRewriteExistingVersions(t *testing.T) {
	t.Parallel()
	const version = 20261212234652
	ctx := context.Background()
	for _, marked := range []bool{false, true} {
		t.Run(map[bool]string{false: "paid", true: "marked"}[marked], func(t *testing.T) {
			database := openMigratedTestStore(t, version-1)
			seedCoreWithADefaultAssignee(t, database)
			seedBlockIndexIssue(t, database)
			document := insertReturningID(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by) values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}') returning id::text`, map[bool]string{false: "paid", true: "marked"}[marked])
			if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '# Spec')`, document); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 1, store_version = 1, store_owed_at = case when $2 then now() - interval '1 hour' end where artifact_id = $1`, document, marked); err != nil {
				t.Fatal(err)
			}
			var before string
			if err := database.Pool.QueryRow(ctx, `select xmin::text from document_block_versions where artifact_id = $1`, document).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := database.migrate(ctx, migrationsThrough(t, version)); err != nil {
				t.Fatal(err)
			}
			var after string
			var claim *int
			if err := database.Pool.QueryRow(ctx, `select xmin::text, facts_version from document_block_versions where artifact_id = $1`, document).Scan(&after, &claim); err != nil {
				t.Fatal(err)
			}
			if before != after || claim != nil {
				t.Fatalf("migration changed xmin %s to %s or manufactured facts_version %v", before, after, claim)
			}
			var nullable string
			var defaulted *string
			if err := database.Pool.QueryRow(ctx, `select is_nullable, column_default from information_schema.columns where table_schema = current_schema() and table_name = 'document_block_versions' and column_name = 'facts_version'`).Scan(&nullable, &defaulted); err != nil {
				t.Fatal(err)
			}
			if nullable != "YES" || defaulted != nil {
				t.Fatalf("facts_version nullable=%s default=%v", nullable, defaulted)
			}
		})
	}
}
