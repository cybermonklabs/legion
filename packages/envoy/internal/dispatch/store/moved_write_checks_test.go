package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// movedWriteCheck is one case of TestMovedWritesKeepTheirChecks: its census row, and the case made
// on a database of its own.
type movedWriteCheck struct {
	row  string
	make func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// movedWriteChecks are the cases of the package's moved writes. Another file of the package adds
// the cases of its rows in an init function.
var movedWriteChecks = []movedWriteCheck{
	{"store/S3", unlinkCheck},
	{"store/S4", endGitHubAuthorityCheck},
	{"store/S5", searchItemsFillCheck},
	{"store/S6", searchItemsDrainCheck},
	{"store/S7", versionCountFillCheck},
}

// TestMovedWritesKeepTheirChecks changes the state each moved write checks while the write waits
// for its lock outside its transaction, and requires the answer the changed state calls for
// (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range movedWriteChecks {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
}

// heldRow is the lock of the rows statement locks, a select ... for update, taken in the holder.
func heldRow(statement string, args ...any) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}}
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// aliceConnection answers alice's connection row as a case's answer names it.
func aliceConnection(ctx context.Context, db *store.Store) string {
	var state string
	var generation int64
	if err := db.Pool.QueryRow(ctx, `select state, connection_generation from github_connections where subject = 'alice'`).Scan(&state, &generation); err != nil {
		return "row=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("state=%s generation=%d", state, generation)
}

// unlinkCheck: alice's GitHub disconnect waits for her connection row, which another unlink holds
// and ends meanwhile. The disconnect's update keeps its `state <> 'unlinked'` check, so it changes
// nothing: the generation the other unlink moved to stays.
func unlinkCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	return db, storetest.CheckCase{
		Row:  "store/S3",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_connections where subject = 'alice' for update`),
		Write: func(ctx context.Context) string {
			_, err := store.NewGitHubConnections(db.Pool, githubSealKey).Unlink(ctx, githubPrincipal, nil)
			return "err=" + storetest.CheckErr(err) + " " + aliceConnection(ctx, db)
		},
		Change: changing(`update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
			access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
			refresh_claimant = null, refresh_claim_until = null,
			connection_generation = connection_generation + 1, updated_at = clock_timestamp()
			where subject = 'alice'`),
		Want: "err=nil state=unlinked generation=3",
	}
}

// endGitHubAuthorityCheck: the end of GitHub user 10's authority, in a held run as delivery's
// intake makes it, waits for alice's connection row, which an unlink holds and ends meanwhile. The
// end's update keeps its `state <> 'unlinked'` check and ends no connection.
func endGitHubAuthorityCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	return db, storetest.CheckCase{
		Row:  "store/S4",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_connections where subject = 'alice' for update`),
		Write: func(ctx context.Context) string {
			var ended store.GitHubAuthorityEnded
			err := db.Pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
				var err error
				ended, err = store.EndGitHubAuthority(ctx, tx, store.GitHubAuthorityChange{GitHubUserID: 10})
				return err
			})
			return fmt.Sprintf("err=%s connections=%d %s", storetest.CheckErr(err), ended.Connections, aliceConnection(ctx, db))
		},
		Change: changing(`update github_connections set state = 'unlinked', access_token = null, refresh_token = null,
			connection_generation = connection_generation + 1 where subject = 'alice'`),
		Want: "err=nil connections=0 state=unlinked generation=3",
	}
}

// searchItems answers how many search_items rows SRCH-1 has, as a case's answer names it.
func searchItems(ctx context.Context, db *store.Store) string {
	var items int
	if err := db.Pool.QueryRow(ctx, `select count(*) from search_items where kind = 'issue' and id = 'SRCH-1'`).Scan(&items); err != nil {
		return "items=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("items=%d", items)
}

// searchItemsFillCheck: a batch of the search items fill waits for the search items lock, whose
// holder, another process's fill, records the pass done meanwhile. The batch reads the cursor again
// under the lock, finds the pass done and writes nothing.
func searchItemsFillCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := heldWaitStore(t)
	restartFill(t, db)
	return db, storetest.CheckCase{
		Row:  "store/S5",
		Form: "BeginHolding",
		Lock: heldSearchItems,
		Write: func(ctx context.Context) string {
			written, err := db.FillSearchItems(ctx)
			return fmt.Sprintf("err=%s written=%d %s", storetest.CheckErr(err), written, searchItems(ctx, db))
		},
		Change: changing(`update search_items_fill set done = true, completed_at = now()`),
		Want:   "err=nil written=0 items=0",
	}
}

// searchItemsDrainCheck: a batch of the search items worker waits for the search items lock, whose
// holder, another process's worker, takes SRCH-1's queue row meanwhile. The batch reads the queue
// under the lock, finds it empty and takes nothing.
func searchItemsDrainCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := heldWaitStore(t)
	return db, storetest.CheckCase{
		Row:  "store/S6",
		Form: "BeginHolding",
		Lock: heldSearchItems,
		Write: func(ctx context.Context) string {
			taken, _, err := db.DrainSearchItemsQueue(ctx, versions.HeadForm)
			return fmt.Sprintf("err=%s taken=%d %s", storetest.CheckErr(err), taken, searchItems(ctx, db))
		},
		Change: changing(`delete from search_items_queue`),
		Want:   "err=nil taken=0 items=0",
	}
}

// versionCountFillCheck: the boot's fill of artifact_version_counts waits for an artifact's count
// row, which a version write inserts and commits meanwhile with a count of 7. The fill's insert
// keeps its `on conflict do nothing`, so the version write's count stands.
func versionCountFillCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FILL', 'FILL', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('FILL-1', 'FILL', 1, 'A fill beside a write', '{"kind":"user","id":"alice"}'::jsonb, 'U')`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var artifact string
	if err := db.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('FILL-1', 'FILL', 'notes', 'notes', 'doc', false, '{"kind":"user","id":"alice"}'::jsonb)
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatalf("seed the artifact: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from artifact_version_counts where artifact_id = $1::uuid`, artifact); err != nil {
		t.Fatalf("leave the artifact with no count row: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "store/S7",
		Form: "RunHolding",
		Lock: heldRow(`insert into artifact_version_counts (artifact_id, version_count) values ($1::uuid, 1)`, artifact),
		Write: func(ctx context.Context) string {
			filled, err := store.FillVersionCounts(ctx, db.Pool)
			var count int
			if readErr := db.Pool.QueryRow(ctx, `select version_count from artifact_version_counts where artifact_id = $1::uuid`, artifact).Scan(&count); readErr != nil {
				return fmt.Sprintf("err=%s filled=%d count=%s", storetest.CheckErr(err), filled, storetest.CheckErr(readErr))
			}
			return fmt.Sprintf("err=%s filled=%d count=%d", storetest.CheckErr(err), filled, count)
		},
		Change: changing(`update artifact_version_counts set version_count = 7 where artifact_id = $1::uuid`, artifact),
		Want:   "err=nil filled=0 count=7",
	}
}
