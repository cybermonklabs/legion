package mergebotstore

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each lock a staging write takes waits for its holder past the role's default statement_timeout
// and gives its transaction back the bound in force before, as every registry take that waits does
// (advisorystore's lockwait.go), and as store.ExecLockWaitTag does for a confirmed merge's staging
// row: another start of the same repository holds it to its commit
// (storetest.RequireLockWaitsPastTheRolesDefault).
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheStagingLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	const staging = "10000000-0000-7000-8000-000000000001"
	if _, err := database.Pool.Exec(ctx, `insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits)
		values ('example/merge',$1,$1,'base','[]','[]')`, staging); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := database.Pool.QueryRow(ctx, `insert into merge_bot_merges (repo,staging,action)
		values ('example/merge',$1,'merge') returning id`, staging).Scan(&id); err != nil {
		t.Fatal(err)
	}
	confirm := func(ctx context.Context, tx pgx.Tx) error { return lockMergeStaging(ctx, tx, id) }
	starts := func(ctx context.Context, tx pgx.Tx) error {
		_, err := advisorystore.LockMergeBotStagingStart("example/wait").Exec(ctx, tx)
		return err
	}
	if _, err := database.Pool.Exec(ctx, `insert into merge_bot_operator_stop_fences (repo) values ('example/standing')`); err != nil {
		t.Fatal(err)
	}
	stops := func(repo string) func(ctx context.Context, tx pgx.Tx) error {
		return func(ctx context.Context, tx pgx.Tx) error {
			_, err := lockOperatorStopFence(ctx, tx, repo)
			return err
		}
	}
	endHolds := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select from merge_bot_stagings where repo='example/merge' and id=$1 for update`, staging)
		return err
	}
	buildWrite := func(ctx context.Context, tx pgx.Tx) error {
		took, err := lockInFlightStaging(ctx, tx, "example/merge", uuid.MustParse(staging), rowLockKeyShare)
		if err == nil && !took {
			return errors.New("the take found no staging in flight")
		}
		return err
	}
	buildResult := func(ctx context.Context, tx pgx.Tx) error {
		took, err := lockInFlightStaging(ctx, tx, "example/merge", uuid.MustParse(staging), rowLockNoKeyUpdate)
		if err == nil && !took {
			return errors.New("the take found no staging in flight")
		}
		return err
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "a repository's staging starts (advisorystore.LockMergeBotStagingStart)", Hold: starts, Wait: starts},
		{Name: "a confirmed merge's staging row (lockMergeStaging)", Hold: confirm, Wait: confirm},
		{Name: "a stop's change behind another that claims the fence (lockOperatorStopFence)", Hold: stops("example/wait"), Wait: stops("example/wait")},
		{Name: "a stop's change behind another on a fence that stands (lockOperatorStopFence)", Hold: stops("example/standing"), Wait: stops("example/standing")},
		{Name: "a stop's removal of the send records it reported behind a change (holdOperatorStopFences)", Hold: stops("example/standing"),
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				return holdOperatorStopFences(ctx, tx, []string{"example/standing"})
			}},
		{Name: "a build start's or read stamp's staging row, which a stalled end holds (lockInFlightStaging, key share)", Hold: endHolds, Wait: buildWrite},
		{Name: "a build result's staging row, which an end at the test limit holds (lockInFlightStaging, no key update)", Hold: endHolds, Wait: buildResult},
	})
}
