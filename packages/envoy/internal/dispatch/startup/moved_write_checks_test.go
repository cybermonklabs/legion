package startup

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMovedWritesKeepTheirChecks changes the state each moved write of the package checks while
// the write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	t.Run("docs/24", func(t *testing.T) {
		db, c := announceCheck(t)
		storetest.RunCheckCase(t, db, c)
	})
}

// announceCheck: an announcer's pass finds the fleet agreeing on its own build, and the delivery
// rank cutover it runs there finds a project's owner held, so the pass waits for that owner
// outside the announcing transaction (Announcer.waitOutside); a process of another build
// registers meanwhile. The pass announces again, reads the live processes in that transaction,
// finds the fleet no longer agreeing, and neither makes the cutover nor announces.
func announceCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	w := newRankWorld(t)
	register(t, w.database, rankFirst)
	announcer := w.announcer(rankFirst)
	before := w.state(t).defaultValue
	announced := func(ctx context.Context) string {
		var count int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from server_build_announcements`).Scan(&count); err != nil {
			return "announced=" + storetest.CheckErr(err)
		}
		return fmt.Sprintf("announced=%d", count)
	}
	announcedBefore := announced(context.Background())
	return w.database, storetest.CheckCase{
		Row:  "docs/24",
		Form: "announcerWaitOutside",
		Lock: storetest.HeldOwner(store.ProjectOwner("PLAIN"), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			announcer.pass(ctx)
			var value string
			if err := w.database.Pool.QueryRow(ctx, `
				select coalesce(pg_get_expr(d.adbin, d.adrelid), '')
				from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
				where a.attrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'`).Scan(&value); err != nil {
				return announced(ctx) + " default=" + storetest.CheckErr(err)
			}
			return fmt.Sprintf("%s default=%q", announced(ctx), value)
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into server_processes (instance, commit, signing_keys, owner_lock_protocol)
				values (gen_random_uuid(), $1, '{another-key}', $2)`, rankLater, store.OwnerLockProtocol)
			return err
		},
		Want: fmt.Sprintf("%s default=%q", announcedBefore, before),
	}
}
