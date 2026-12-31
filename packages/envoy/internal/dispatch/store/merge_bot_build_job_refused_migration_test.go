package store

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestMergeBotBuildJobRefusedDownMigration(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(migrationFiles, "migrations/*_merge_bot_build_job_refused.down.sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("find the job_refused downgrade: %v, %v", files, err)
	}
	var version int
	if _, err := fmt.Sscanf(path.Base(files[0]), "%d_merge_bot_build_job_refused.down.sql", &version); err != nil {
		t.Fatal(err)
	}
	down, err := migrationFiles.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	const journal = `insert into merge_bot_build_journal (repo, kind, job, payload) values ('acme/widgets', $1, 'job', '{}')`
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

	t.Run("without a job_refused row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a lost Job", journal, "job_lost")
		if _, err := db.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("roll back with no job_refused row: %v", err)
		}
		if definition, validated := kindCheck(t, db); !validated || strings.Contains(definition, "job_refused") || !strings.Contains(definition, "job_lost") {
			t.Fatalf("the kind check after the rollback is %q, validated %t; want the validated check of the kinds before job_refused", definition, validated)
		}
		_, err := db.Pool.Exec(ctx, journal, "job_refused")
		if refusal := ReadSQLState(err); !refusal.Is(pgerrcode.CheckViolation) || refusal.PgError().ConstraintName != "merge_bot_build_journal_kind_check" {
			t.Fatalf("journal a job_refused row after the rollback: %v; want merge_bot_build_journal_kind_check to refuse it", err)
		}
	})

	t.Run("with a job_refused row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := openMigratedTestStore(t, version)
		execFixture(t, ctx, db, "journal a refused Job", journal, "job_refused")
		_, err := db.Pool.Exec(ctx, string(down))
		requireRefused(t, err, pgerrcode.ObjectNotInPrerequisiteState, "job_refused rows exist; nothing changed", "roll back with a job_refused row")
		if definition, _ := kindCheck(t, db); !strings.Contains(definition, "job_refused") {
			t.Fatalf("the kind check after the refused rollback is %q; want it unchanged, with job_refused", definition)
		}
	})
}
