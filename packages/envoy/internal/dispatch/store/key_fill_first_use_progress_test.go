package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAKeyFillRechecksItsPlaceAfterTryingFirstUses(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	changeRow(t, database, `create table first_use_progress(id int); insert into first_use_progress values(1);
		insert into key_fills(table_name) values('first_use_progress')`)
	ran := false
	_, err := database.walkBatch(ctx, blockWalk{
		over: "first_use_progress",
		prepare: func(ctx context.Context, tx pgx.Tx, size int64) (int64, error) {
			var next int64
			if err := tx.QueryRow(ctx, `select next_block from key_fills where table_name='first_use_progress'`).Scan(&next); err != nil {
				return 0, err
			}
			_, err := database.Pool.Exec(t.Context(), `update key_fills set next_block=64 where table_name='first_use_progress'`)
			return next, err
		},
		load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
			err = tx.QueryRow(ctx, `select next_block from key_fills where table_name='first_use_progress' for update`).Scan(&place.next)
			return
		},
		run: func(context.Context, pgx.Tx, string, string) (int64, error) {
			ran = true
			return 0, nil
		},
	}, 64)
	if !errors.Is(err, errKeyFillFirstUseHeld) || ran {
		t.Fatalf("moved progress batch: ran=%t err=%v; want rollback before an unprepared range is written", ran, err)
	}
	if record := readKeyFill(t, database, "first_use_progress"); record.next != 64 || record.done {
		t.Fatalf("moved progress after rollback=%+v, want the other batch's 64", record)
	}
}
