package store

import (
	"strconv"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/pglex"
)

func TestIssueListDownFilesAllowTheirMigrationsToApplyAgain(t *testing.T) {
	t.Parallel()
	for _, version := range []int{issueFoldsVersion, issuesNeverAppendedVersion, issuesKeyHasProjectPrefixVersion} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, version)
			exec := func(statement string) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ('DOWN', 'Rollback', 'alice'), ('MOVE', 'Other project', 'alice')`)
			exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('DOWN-1', 'DOWN', 1, 'Before rollback', '{"kind":"user","id":"alice"}', 'a')`)
			files := migrationsThrough(t, version)
			migrations, err := pgmigrate.LoadBuilt(files, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			migration := migrations[len(migrations)-1]
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				for _, statement := range pglex.Statements(migration.Down) {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("run %s: %v", migration.DownName, err)
			}
			exec(`update issues set title = 'After rollback' where key = 'DOWN-1'`)
			if err := database.migrate(ctx, files); err != nil {
				t.Fatalf("redeploy after %s: %v", migration.DownName, err)
			}
			switch version {
			case issueFoldsVersion:
				var title string
				if err := database.Pool.QueryRow(ctx, `select title_folded from issue_folds where key = 'DOWN-1'`).Scan(&title); err != nil || title != "after rollback" {
					t.Fatalf("redeploy must refill the removed folds: title=%q, error=%v", title, err)
				}
				exec(`update issues set title = 'After redeploy' where key = 'DOWN-1'`)
				if err := database.Pool.QueryRow(ctx, `select title_folded from issue_folds where key = 'DOWN-1'`).Scan(&title); err != nil || title != "after redeploy" {
					t.Fatalf("redeploy must restore the fold trigger: title=%q, error=%v", title, err)
				}
			case issuesNeverAppendedVersion:
				var count int
				if err := database.Pool.QueryRow(ctx, `select count(*) from issues_never_appended where key = 'DOWN-1'`).Scan(&count); err != nil || count != 1 {
					t.Fatalf("redeploy must refill the unappended set: count=%d, error=%v", count, err)
				}
				exec(`update issues set last_seq = 1 where key = 'DOWN-1'`)
				if err := database.Pool.QueryRow(ctx, `select count(*) from issues_never_appended where key = 'DOWN-1'`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("redeploy must restore the unappended trigger: count=%d, error=%v", count, err)
				}
			case issuesKeyHasProjectPrefixVersion:
				_, err := database.Pool.Exec(ctx, `update issues set project_key = 'MOVE' where key = 'DOWN-1'`)
				if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "issues_key_has_project_prefix" {
					t.Fatalf("redeploy must restore the prefix guard: %v", err)
				}
			}
		})
	}
}
