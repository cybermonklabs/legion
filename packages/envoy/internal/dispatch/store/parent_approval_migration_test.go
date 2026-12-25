package store

import (
	"fmt"
	"io/fs"
	"path"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestParentApprovalDownMigration(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(migrationFiles, "migrations/*_parent_approval.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the parent approval downgrade: %v, %v", files, err)
	}
	var version int
	if _, err := fmt.Sscanf(path.Base(files[0]), "%d_parent_approval.down.sql", &version); err != nil {
		t.Fatal(err)
	}
	down, err := migrationFiles.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}

	openWithChildSpec := func(t *testing.T) (*Store, string) {
		t.Helper()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "seed the parent and child issues", `
			insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice');
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Parent', '{"kind":"user","id":"alice"}', 'A');
			insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ('TEST-2', 'TEST', 2, 'Child', '{"kind":"user","id":"alice"}', 'B', 'TEST-1');`)
		artifactID := insertReturningID(t, db, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('TEST-2', 'TEST', 'spec-md', 'spec.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text`)
		execFixture(t, ctx, db, "seed version 1 of the child spec", `
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, 'The approved text.')`, artifactID)
		return db, artifactID
	}

	t.Run("without parent approvals", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db, artifactID := openWithChildSpec(t)
		reviewID := insertReturningID(t, db, `
			insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version)
			values ($1, 1, 'approved', 'person', '{"kind":"user","id":"alice"}', null)
			returning id::text`, artifactID)
		if _, err := db.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("roll back with only a person approval: %v", err)
		}
		var kept bool
		if err := db.Pool.QueryRow(ctx, `select exists (
			select 1 from artifact_reviews where id = $1 and artifact_id = $2 and version = 1 and kind = 'person' and state = 'approved'
		)`, reviewID, artifactID).Scan(&kept); err != nil || !kept {
			t.Fatalf("person approval kept after rollback = %t, err = %v", kept, err)
		}
		if _, err := db.Pool.Exec(ctx, `select parent_issue_key from artifact_reviews`); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
			t.Fatalf("read parent_issue_key after rollback: %v, want undefined_column", err)
		}
		_, err := db.Pool.Exec(ctx, `
			insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version)
			values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"architect","proven":true}', null)`, artifactID)
		if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "artifact_reviews_kind_check" {
			t.Fatalf("insert a parent_owner review after rollback: %v, want artifact_reviews_kind_check to refuse it", err)
		}
	})

	t.Run("with a parent approval", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db, artifactID := openWithChildSpec(t)
		reviewID := insertReturningID(t, db, `
			insert into artifact_reviews (artifact_id, version, state, kind, actor, carries_version, parent_issue_key)
			values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"architect","proven":true}', null, 'TEST-1')
			returning id::text`, artifactID)
		var before string
		if err := db.Pool.QueryRow(ctx, `select to_jsonb(review)::text from artifact_reviews review where id = $1`, reviewID).Scan(&before); err != nil {
			t.Fatalf("read the recorded parent approval: %v", err)
		}
		_, err := db.Pool.Exec(ctx, string(down))
		requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "parent approvals exist; nothing changed", "roll back with a recorded parent approval")

		var after string
		if err := db.Pool.QueryRow(ctx, `select to_jsonb(review)::text from artifact_reviews review where id = $1`, reviewID).Scan(&after); err != nil {
			t.Fatalf("read the parent approval after the refused rollback: %v", err)
		}
		if after != before {
			t.Errorf("the refused rollback changed the parent approval:\nbefore: %s\nafter:  %s", before, after)
		}
	})
}
