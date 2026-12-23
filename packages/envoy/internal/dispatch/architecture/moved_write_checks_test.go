package architecture

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state the mark of a push's sources checks while the
// mark waits for a held source row outside its transaction, and requires the answer the changed
// state calls for (storetest.RunCheckCase): an import that holds the source disables it meanwhile,
// and the mark's update reads `enabled` again, leaves the source as it was and fails no write. The
// mark logs a failed write rather than answer it, so the answer counts those lines.
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try; it sets the default logger.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("store/A1", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
			t.Fatalf("seed project: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by, succeeded_at)
			values ('CORE', $1, 'main', 1, '{"kind":"user","id":"alice"}', now())`, archRepo); err != nil {
			t.Fatalf("seed source: %v", err)
		}
		importer := NewImporter(database, nil, events.NewBroker())
		t.Cleanup(importer.Close)
		logged := &storetest.LockedLog{}
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
		t.Cleanup(func() { slog.SetDefault(previous) })
		storetest.RunCheckCase(t, database, storetest.CheckCase{
			Row:  "store/A1",
			Form: "WaitForRefusedTry",
			Lock: storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1 from architecture_sources where repo = $1 and branch = 'main' for update`, archRepo)
				return err
			}},
			Write: func(ctx context.Context) string {
				importer.readAtNextPass(archRepo, "main")
				failed := strings.Count(logged.String(), markDueFailedMessage)
				var due bool
				if err := database.Pool.QueryRow(ctx, `select succeeded_at is null from architecture_sources where repo = $1 and branch = 'main'`, archRepo).Scan(&due); err != nil {
					return fmt.Sprintf("failed=%d due=%s", failed, storetest.CheckErr(err))
				}
				return fmt.Sprintf("failed=%d due=%t", failed, due)
			},
			Change: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update architecture_sources set enabled = false where repo = $1 and branch = 'main'`, archRepo)
				return err
			},
			Want: "failed=0 due=false",
		})
	})
}
