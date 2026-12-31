package store

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

// TestMergeBotBuildPartsHeldMigration: the journal takes parts_held after the up file, and the
// down file restores the check of the kinds before it, not validated as it stood, and refuses,
// changing nothing, while a parts_held row exists.
func TestMergeBotBuildPartsHeldMigration(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(migrationFiles, "migrations/*_merge_bot_build_parts_held.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the parts_held downgrade: %v, %v", files, err)
	}
	var version int
	if _, err := fmt.Sscanf(path.Base(files[0]), "%d_merge_bot_build_parts_held.down.sql", &version); err != nil {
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

	t.Run("without a parts_held row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a refused Job", journal, "job_refused")
		if _, err := db.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("roll back with no parts_held row: %v", err)
		}
		if definition, validated := kindCheck(t, db); validated || strings.Contains(definition, "parts_held") || !strings.Contains(definition, "job_refused") {
			t.Fatalf("the kind check after the rollback is %q, validated %t; want the check of the kinds before parts_held, not validated", definition, validated)
		}
		_, err := db.Pool.Exec(ctx, journal, "parts_held")
		if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "merge_bot_build_journal_kind_check" {
			t.Fatalf("journal a parts_held row after the rollback: %v; want merge_bot_build_journal_kind_check to refuse it", err)
		}
	})

	t.Run("with a parts_held row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a held run", journal, "parts_held")
		_, err := db.Pool.Exec(ctx, string(down))
		requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "parts_held rows exist; nothing changed", "roll back with a parts_held row")
		if definition, _ := kindCheck(t, db); !strings.Contains(definition, "parts_held") {
			t.Fatalf("the kind check after the refused rollback is %q; want it unchanged, with parts_held", definition)
		}
	})
}
