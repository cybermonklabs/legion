package store

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestMergeBotRefusedAnotherBranchMigrations(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(migrationFiles, "migrations/*_merge_bot_merges_refused_another_branch.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the merged_into_another_branch downgrade: %v, %v", files, err)
	}
	var version int
	if _, err := fmt.Sscanf(path.Base(files[0]), "%d_merge_bot_merges_refused_another_branch.down.sql", &version); err != nil {
		t.Fatal(err)
	}
	down, err := migrationFiles.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	const journal = `insert into merge_bot_merges (repo, action, refused_kind, refused_reason, layers)
		values ('acme/widgets', 'failure_posted', $1, 'unconfirmed merge: #1 merged into release, not main', '[{"number":1,"head":"head-1","commit":"squash-1"}]')`
	kindCheck := func(t *testing.T, db *Store) (string, bool) {
		t.Helper()
		var definition string
		var validated bool
		if err := db.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(oid), convalidated from pg_constraint
			where conrelid = 'merge_bot_merges'::regclass and conname = 'merge_bot_merges_refused_kind_check'`).Scan(&definition, &validated); err != nil {
			t.Fatalf("read the journal's refusal kind check: %v", err)
		}
		return definition, validated
	}

	t.Run("before the up file the kind is refused", func(t *testing.T) {
		t.Parallel()
		db := openMigratedTestStore(t, migrationBefore(t, version))
		_, err := db.Pool.Exec(t.Context(), journal, "merged_into_another_branch")
		if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "merge_bot_merges_refused_kind_check" {
			t.Fatalf("journal a merged_into_another_branch row before the migration: %v; want merge_bot_merges_refused_kind_check to refuse it", err)
		}
	})

	t.Run("without a merged_into_another_branch row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a merge refused as outside the landing", journal, "merged_outside_landing")
		if _, err := db.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("roll back with no merged_into_another_branch row: %v", err)
		}
		if definition, validated := kindCheck(t, db); !validated || strings.Contains(definition, "merged_into_another_branch") || !strings.Contains(definition, "merged_outside_landing") {
			t.Fatalf("the kind check after the rollback is %q, validated %t; want the validated check of the kinds before merged_into_another_branch", definition, validated)
		}
		_, err := db.Pool.Exec(ctx, journal, "merged_into_another_branch")
		if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "merge_bot_merges_refused_kind_check" {
			t.Fatalf("journal a merged_into_another_branch row after the rollback: %v; want merge_bot_merges_refused_kind_check to refuse it", err)
		}
	})

	t.Run("with a merged_into_another_branch row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a merge into another branch", journal, "merged_into_another_branch")
		_, err := db.Pool.Exec(ctx, string(down))
		requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "merged_into_another_branch rows exist; nothing changed", "roll back with a merged_into_another_branch row")
		if definition, _ := kindCheck(t, db); !strings.Contains(definition, "merged_into_another_branch") {
			t.Fatalf("the kind check after the refused rollback is %q; want it unchanged, with merged_into_another_branch", definition)
		}
	})
}
