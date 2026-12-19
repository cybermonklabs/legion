package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// TestALegacyOwnerRowWaitAndItsHeldWriteHaveDifferentTransactions observes the same invocation's
// row readiness and protected write with the shared pg_locks witness. The raw holder takes no
// advisory key, as an earlier build's writer or Inbox takes an owner's row. The waiting attempt
// fully rolls back before readiness; its fresh attempt writes under the owner key after release.
// It opens its database through the package's own template (OpenLatestMigratedTestStore), since
// this package's TestMain is not storetest.Main.
func TestALegacyOwnerRowWaitAndItsHeldWriteHaveDifferentTransactions(t *testing.T) {
	// Not parallel: HoldPastTries and RequireOutside bound transaction ages over a 5.5 s owner-row hold.
	for _, share := range []bool{false, true} {
		name := "writer"
		if share {
			name = "inbox"
		}
		t.Run(name, func(t *testing.T) {
			database := store.OpenLatestMigratedTestStore(t)
			ctx := poolguard.WithTransactionTracking(t.Context())
			if _, err := database.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values ('ROW', 'Row witness', 'alice');
				insert into issues (key, number, project_key, rank, title, created_by)
				values ('ROW-1', 1, 'ROW', 'a', 'Before readiness', '{}');
				insert into server_processes (instance, signing_keys, heartbeat_at)
				values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
				t.Fatal(err)
			}
			owner := store.IssueOwner("ROW-1")
			const statement = `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`
			lock := storetest.HeldOwnerRow(t, database, owner, statement).Writing("issues")
			if share {
				lock.Take = func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `select key from issues where key = $1 for share`, owner.Key)
					return err
				}
			}
			call := storetest.SingleConnection(t, database)
			var pid uint32
			if err := call.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			got, samples := storetest.HoldPastTries(t, database, pid, lock, func() error {
				_, err := store.RetryHeld(ctx, call.Pool, func() (struct{}, error) {
					tx, err := call.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(owner))
					if err != nil {
						return struct{}{}, err
					}
					defer tx.Rollback(context.Background())
					if err := store.LockOwner(ctx, tx, owner); err != nil {
						return struct{}{}, err
					}
					if _, err := tx.Exec(ctx, `update issues set title = 'After readiness' where key = $1`, owner.Key); err != nil {
						return struct{}{}, err
					}
					return struct{}{}, tx.Commit(ctx)
				})
				return err
			})
			samples.RequireOutside(t, statement)
			if got != nil {
				t.Fatalf("the held write after readiness: %v", got)
			}
			var title string
			if err := database.Pool.QueryRow(ctx, `select title from issues where key = $1`, owner.Key).Scan(&title); err != nil || title != "After readiness" {
				t.Fatalf("protected write title %q, error %v; want After readiness", title, err)
			}
		})
	}
}
