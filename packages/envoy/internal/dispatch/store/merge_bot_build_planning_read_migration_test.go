package store

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

// TestMergeBotBuildPlanningReadMigration: the journal takes planning_read_refused and planning_read_answered
// after the up file, and the down file restores the check of the kinds before them, not validated
// as it stood, and refuses, changing nothing, while a row of either kind exists.
func TestMergeBotBuildPlanningReadMigration(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(migrationFiles, "migrations/*_merge_bot_build_planning_read.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the planning_read downgrade: %v, %v", files, err)
	}
	var version int
	if _, err := fmt.Sscanf(path.Base(files[0]), "%d_merge_bot_build_planning_read.down.sql", &version); err != nil {
		t.Fatal(err)
	}
	down, err := migrationFiles.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	const journal = `insert into merge_bot_build_journal (repo, kind, job, payload) values ('acme/widgets', $1, '', '{}')`
	kindCheck := func(t *testing.T, db *Store) (string, bool) {
		t.Helper()
		var definition string
		var validated bool
		if err := db.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(oid), convalidated from pg_constraint
			where conrelid = 'merge_bot_build_journal'::regclass and conname = 'merge_bot_build_journal_kind_check'`).Scan(&definition, &validated); err != nil {
			t.Fatalf("read the journal's kind check: %v", err)
		}
		return definition, validated
	}

	t.Run("without a planning_read row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a held run", journal, "parts_held")
		if err := runScript(ctx, db, string(down)); err != nil {
			t.Fatalf("roll back with no planning_read row: %v", err)
		}
		if definition, validated := kindCheck(t, db); validated || strings.Contains(definition, "planning_read") || !strings.Contains(definition, "parts_held") {
			t.Fatalf("the kind check after the rollback is %q, validated %t; want the check of the kinds before planning_read, not validated", definition, validated)
		}
		for _, kind := range []string{"planning_read_refused", "planning_read_answered"} {
			_, err := db.Pool.Exec(ctx, journal, kind)
			if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "merge_bot_build_journal_kind_check" {
				t.Fatalf("journal a %s row after the rollback: %v; want merge_bot_build_journal_kind_check to refuse it", kind, err)
			}
		}
	})

	for _, kind := range []string{"planning_read_refused", "planning_read_answered"} {
		t.Run("with a "+kind+" row", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, version)
			execFixture(t, ctx, db, "journal a plan read", journal, kind)
			err := runScript(ctx, db, string(down))
			requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "planning_read rows exist; nothing changed", "roll back with a "+kind+" row")
			if definition, _ := kindCheck(t, db); !strings.Contains(definition, kind) {
				t.Fatalf("the kind check after the refused rollback is %q; want it unchanged, with %s", definition, kind)
			}
		})
	}
}
