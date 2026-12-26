package deliverystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var lockChanges = store.NewStatement("delivery.lockChanges", `select pg_advisory_xact_lock(6900, 0)`, store.Lock)
var drainChanges = store.NewStatement("delivery.drainChanges", `select delivery_changes_drain($1)`, store.Write)
var changesSince = store.NewStatement("delivery.changesSince", `select seq, at, kind, coalesce(run_kind, ''), coalesce(repo, ''), coalesce(ref, ''), t_old, t_new from delivery_changes where seq > $1 order by seq limit $2`, store.Read)
var oldestChangeSeq = store.NewStatement("delivery.oldestChangeSeq", `select coalesce(min(seq), 0) from delivery_changes`, store.Read)
var cursorPosition = store.NewStatement("delivery.cursorPosition", `select (select at from delivery_changes where seq = $1), (select coalesce(max(seq), 0) from delivery_changes), now()`, store.Read)
var changesHead = store.NewStatement("delivery.changesHead", `select seq, at from delivery_changes order by seq desc limit 1`, store.Read)
var pruneChanges = store.NewStatement("delivery.pruneChanges", `delete from delivery_changes where at < now() - $1::interval`, store.Write)

func QueueLockChanges(batch *store.Batch) {
	lockChanges.QueueLockWait(batch, "take the delivery change log's lock")
}

func DrainChanges(ctx context.Context, db *store.Pool, limit int) (int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int64, error) {
		var moved int64
		if err := drainChanges.QueryRow(ctx, tx, limit).Scan(&moved); err != nil {
			return 0, fmt.Errorf("move the pending delivery changes into the change log: %w", err)
		}
		return moved, nil
	})
}

func ChangesSince(ctx context.Context, db store.Queryer, seq int64, limit int) ([]deliverydata.Change, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.Change, error) {
		rows, err := changesSince.Query(ctx, tx, seq, limit)
		if err != nil {
			return nil, err
		}
		changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.Change, error) {
			var c deliverydata.Change
			err := row.Scan(&c.Seq, &c.At, &c.Kind, &c.RunKind, &c.Repo, &c.Ref, &c.TOld, &c.TNew)
			return c, err
		})
		if changes == nil && err == nil {
			changes = []deliverydata.Change{}
		}
		return changes, err
	})
}

func OldestChangeSeq(ctx context.Context, db store.Queryer) (int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int64, error) {
		var seq int64
		err := oldestChangeSeq.QueryRow(ctx, tx).Scan(&seq)
		return seq, err
	})
}

func CursorLost(ctx context.Context, db store.Queryer, cursor deliverydata.ChangeCursor, now time.Time) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var held *time.Time
		var latest int64
		var clock time.Time
		if err := cursorPosition.QueryRow(ctx, tx, cursor.Seq).Scan(&held, &latest, &clock); err != nil {
			return false, err
		}
		if latest > 0 && latest < cursor.Seq {
			return true, nil
		}
		moved := held == nil || (cursor.At != nil && !held.Equal(*cursor.At))
		young := cursor.At != nil && clock.Sub(*cursor.At) < deliverydata.ChangeRetention
		stalled := now.Sub(cursor.ReadAt) > deliverydata.ChangeRetention
		return moved && (young || stalled), nil
	})
}

func ChangesHead(ctx context.Context, db store.Queryer) (deliverydata.ChangeCursor, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (deliverydata.ChangeCursor, error) {
		var head deliverydata.ChangeCursor
		err := changesHead.QueryRow(ctx, tx).Scan(&head.Seq, &head.At)
		if errors.Is(err, pgx.ErrNoRows) {
			return deliverydata.ChangeCursor{}, nil
		}
		if err != nil {
			return deliverydata.ChangeCursor{}, err
		}
		return head, nil
	})
}

func PruneChanges(ctx context.Context, db *store.Pool) (int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int64, error) {
		tag, err := pruneChanges.Exec(ctx, tx, deliverydata.ChangeRetention)
		if err != nil {
			return 0, err
		}
		return tag.RowsAffected(), nil
	})
}
