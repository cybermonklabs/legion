package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// WindowMembershipRepairKinds is the seed order of the release-specific membership repair. A message
// has no windows of its own: they are its comment's, written for the first time once the copy of the
// moved posts is done, with their current block IDs. A direct post has none at all. So the seed
// lists neither a message nor a comment made from one nor a direct post, and a message that the older
// build listed is settled as it stands.
//
// kept for one release: window-membership-repair
var WindowMembershipRepairKinds = [...]string{"document", "comment", "message", "ask"}

// WindowMembershipBarrier holds the transactions that the repair waits for until its drain commits.
// A restart reads them again, since elapsed time cannot say that an earlier function body returned.
//
// kept for one release: window-membership-repair
type WindowMembershipBarrier struct {
	writers  []string
	captured bool
	logged   bool
}

// DrainWindowMembershipWriters answers whether the repair can go on: search upkeep is active, and every
// transaction open at the barrier's first read, which can still run an earlier window function, ended.
// Before the activation, a waiting window can have its retries in embeddings alone, and a write of
// its owner's windows would start them again. It runs after the migrations commit and never waits.
// The first answer that the transactions hold back is logged, with their number.
//
// kept for one release: window-membership-repair
func DrainWindowMembershipWriters(ctx context.Context, pool *store.Pool, barrier *WindowMembershipBarrier, logger *slog.Logger) (bool, error) {
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, WindowMembershipSettings)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var active, drained bool
	if err := tx.QueryRow(ctx, `select coalesce((select marking and activated_at is not null from search_upkeep_state where id), false),
		writers_drained_at is not null from embedding_window_membership_repair where id for update`).Scan(&active, &drained); err != nil {
		return false, err
	}
	if !active || drained {
		return active, tx.Commit(ctx)
	}
	if !barrier.captured {
		if barrier.writers, err = store.OpenWriters(ctx, tx, ""); err != nil {
			return false, err
		}
		barrier.captured = true
	}
	if drained, err = store.WritersEnded(ctx, tx, barrier.writers); err != nil {
		return false, err
	}
	if !drained {
		if !barrier.logged {
			logger.Info("dispatch: window membership repair waits for the transactions open when it began and for every prepared one",
				"transactions", len(barrier.writers))
			barrier.logged = true
		}
		return false, nil
	}
	if _, err := tx.Exec(ctx, `update embedding_window_membership_repair
		set writers_drained_at = clock_timestamp() where id`); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// WindowMembershipSettings goes with the begin of each transaction of the repair. The transaction waits at most 100 ms
// for a lock that another session holds, since a later write of the same rows queues behind it for that time.
//
// kept for one release: window-membership-repair
const WindowMembershipSettings = `set local lock_timeout = '100ms'`

// WindowMembershipSeedBatch describes one committed keyset page, not owner reconciliation.
//
// kept for one release: window-membership-repair
type WindowMembershipSeedBatch struct {
	Read                  int
	NewKind, Seeded, Done bool
	Held                  time.Duration
}

// SeedWindowMembershipBatch inserts independent owner debt and advances its cursor atomically.
// It must run only after the writer barrier; ordinary window stamps cannot certify this repair.
//
// kept for one release: window-membership-repair
func SeedWindowMembershipBatch(ctx context.Context, pool *store.Pool, limit int) (WindowMembershipSeedBatch, error) {
	if limit < 1 {
		return WindowMembershipSeedBatch{}, fmt.Errorf("seed window membership: limit must be positive")
	}
	started := time.Now()
	var batch WindowMembershipSeedBatch
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, WindowMembershipSettings)
	if err != nil {
		return batch, err
	}
	defer tx.Rollback(ctx)
	var kind int
	var after *string
	var drained, done bool
	if err := tx.QueryRow(ctx, `select seed_kind, after_id::text, writers_drained_at is not null,
		completed_at is not null from embedding_window_membership_repair where id for update`).Scan(
		&kind, &after, &drained, &done); err != nil {
		return batch, err
	}
	if done {
		if done, err = windowMembershipStaysComplete(ctx, tx); err != nil {
			return batch, err
		}
	}
	batch.Done, batch.Seeded = done, kind == len(WindowMembershipRepairKinds)
	if !done && !batch.Seeded {
		if !drained {
			return batch, errors.New("window membership writers have not drained")
		}
		owners := [...]string{"artifacts where true", "comments where not moved and (issue_key is not null or artifact_id is not null)", "", "asks where true"}[kind]
		var last *string
		if owners != "" {
			if err := tx.QueryRow(ctx, `with page as materialized (
				select id from `+owners+` and ($1::uuid is null or id > $1::uuid)
				order by id limit $2
			), owed as (
				insert into embedding_window_membership_owed (kind, id)
				select $3, page.id from page where $3 <> 'document'
					or exists (select from artifact_versions v where v.artifact_id = page.id and `+versions.IsDocument("v")+`)
				on conflict do nothing
			)
			select count(*), (array_agg(id order by id desc))[1]::text from page`, after, limit,
				WindowMembershipRepairKinds[kind]).Scan(&batch.Read, &last); err != nil {
				return batch, err
			}
		}
		batch.NewKind = batch.Read < limit
		if batch.NewKind {
			kind++
			last = nil
		}
		if _, err := tx.Exec(ctx, `update embedding_window_membership_repair
			set seed_kind = $1, after_id = $2::uuid where id`, kind, last); err != nil {
			return batch, err
		}
		batch.Seeded = kind == len(WindowMembershipRepairKinds)
	}
	if err := tx.Commit(ctx); err != nil {
		return batch, err
	}
	batch.Held = time.Since(started)
	return batch, nil
}

// kept for one release: window-membership-repair
const windowMembershipUndecided = `(o.reason is null or o.reason in (
	'a block of the index is not found in the text of its version',
	'a block of the latest version has no ID in the live text or in the index',
	'the live text is not the latest version, and no settlement will bring it into one'))`

// kept for one release: window-membership-repair
func windowMembershipStaysComplete(ctx context.Context, tx pgx.Tx) (bool, error) {
	reopened, err := tx.Exec(ctx, `update embedding_window_membership_repair set completed_at = null
		where id and exists (select from embedding_window_membership_owed o where `+windowMembershipUndecided+`)`)
	return err == nil && reopened.RowsAffected() == 0, err
}

// WindowMembershipOwners reads the owners still to be settled or refused in key order, so a deferred
// owner cannot pin a pass. An owner is also still to be tried when its reason is one of the three
// texts that a release before this one stored: that release took the text of an older renderer for
// a changed one. This release stores other texts, so it tries such an owner once.
//
// kept for one release: window-membership-repair
func WindowMembershipOwners(ctx context.Context, q store.Queryer, kind, after string, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `select o.id::text from embedding_window_membership_owed o
		where o.kind = $1 and o.id > $2::uuid and `+windowMembershipUndecided+` order by o.id limit $3`, kind, uuidAfter(after), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SettleWindowMembership must share the successful reconstruction's owner-locked transaction.
// A terminal absent-source proof under the same owner protocol may also settle the debt.
//
// kept for one release: window-membership-repair
func SettleWindowMembership(ctx context.Context, tx pgx.Tx, kind, id string) error {
	_, err := tx.Exec(ctx, `delete from embedding_window_membership_owed where kind = $1 and id = $2::uuid`, kind, id)
	return err
}

// RefuseWindowMembership stores why an owner's windows keep the block IDs that they have. The owner
// stays listed and no longer holds back completion.
//
// kept for one release: window-membership-repair
func RefuseWindowMembership(ctx context.Context, exec Execer, kind, id, reason string) error {
	_, err := exec.Exec(ctx, `update embedding_window_membership_owed set reason = $3 where kind = $1 and id = $2::uuid`, kind, id, reason)
	return err
}

// RepairItemWindowMembership distinguishes an absent source from an index that is not ready.
// Debt settlement shares the owner's lock and the successful window write's transaction.
//
// kept for one release: window-membership-repair
func RepairItemWindowMembership(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind, id string) (bool, error) {
	if kind == ItemMessage {
		return true, SettleWindowMembership(ctx, tx, string(kind), id)
	}
	tables, err := kind.tables()
	if err != nil {
		return false, err
	}
	_, found, err := LockItemOwner(ctx, tx, kind, id)
	if err != nil {
		return false, err
	}
	if !found {
		return true, SettleWindowMembership(ctx, tx, string(kind), id)
	}
	var exists, ready bool
	if err := tx.QueryRow(ctx, `select exists (select from `+tables.items+` where id = $1::uuid),
		exists (select from `+tables.state+` where `+tables.item+` = $1::uuid
		and body_sha256 is not null and owed_at is null)`, id).Scan(&exists, &ready); err != nil {
		return false, err
	}
	if !exists {
		return true, SettleWindowMembership(ctx, tx, string(kind), id)
	}
	if !ready {
		return false, markItemBlocksOwed(ctx, tx, kind, tables, id)
	}
	written, err := WriteItemWindows(ctx, tx, texts, kind, id)
	if err != nil || !written {
		return false, err
	}
	return true, SettleWindowMembership(ctx, tx, string(kind), id)
}

// CompleteWindowMembership proves seeded ranges, writer drain and no owner still to be tried under
// the seed lock. It takes back a completion that a release before this one recorded beside such an
// owner, because a complete repair accepts no change of its list.
//
// kept for one release: window-membership-repair
func CompleteWindowMembership(ctx context.Context, pool *store.Pool) (bool, error) {
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, WindowMembershipSettings)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var ready, done bool
	if err := tx.QueryRow(ctx, `select writers_drained_at is not null and seed_kind = $1,
		completed_at is not null from embedding_window_membership_repair where id for update`, len(WindowMembershipRepairKinds)).Scan(&ready, &done); err != nil {
		return false, err
	}
	switch {
	case done:
		if done, err = windowMembershipStaysComplete(ctx, tx); err != nil {
			return false, err
		}
	case ready:
		if err := tx.QueryRow(ctx, `select not exists (select from embedding_window_membership_owed o where `+windowMembershipUndecided+`)`).Scan(&done); err != nil {
			return false, err
		}
		if done {
			if _, err := tx.Exec(ctx, `update embedding_window_membership_repair set completed_at = clock_timestamp() where id`); err != nil {
				return false, err
			}
		}
	}
	return done, tx.Commit(ctx)
}
