package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The reasons why a job does an item of table_copy_open again. TableCopyDiffers is the third reason,
// and a person looks for its cause.
const (
	TableCopyFailed  = "failed"
	TableCopyToBuild = "to_build"
)

// ReadTableCopyOpen reads at most limit items of the copy name that stand in table_copy_open for one of
// the reasons whys, in the order of their kind and id, from the first one behind after.
func ReadTableCopyOpen(ctx context.Context, tx pgx.Tx, name string, whys []string, after OpenTableCopyItem, limit int) ([]OpenTableCopyItem, error) {
	rows, err := tx.Query(ctx, `
		select kind, id, why, detail from public.table_copy_open
		where copy = $1 and why = any($2) and (kind, id) > ($3, $4)
		order by kind, id limit $5`, name, whys, after.Kind, after.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("read the open items of the copy %s: %w", name, err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OpenTableCopyItem])
	if err != nil {
		return nil, fmt.Errorf("read the open items of the copy %s: %w", name, err)
	}
	return items, nil
}

func countTableCopyOpen(ctx context.Context, q Queryer, name string, whys []string) (int, error) {
	var open int
	if err := q.QueryRow(ctx, `select count(*) from public.table_copy_open where copy = $1 and why = any($2)`, name, whys).Scan(&open); err != nil {
		return 0, fmt.Errorf("count the open items of the copy %s: %w", name, err)
	}
	return open, nil
}

func readTableCopyFailure(ctx context.Context, tx pgx.Tx, name string, item OpenTableCopyItem) (string, error) {
	var detail string
	err := tx.QueryRow(ctx, `
		select detail from public.table_copy_open where copy = $1 and kind = $2 and id = $3 and why = $4`,
		name, item.Kind, item.ID, TableCopyFailed).Scan(&detail)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the failure of %s %s of the copy %s: %w", item.Kind, item.ID, name, err)
	}
	return detail, nil
}

// CloseTableCopyOpen takes one item of the copy name out of table_copy_open. An item that stands there
// for another reason than item.Why by now stays. tx must hold the lock that a save of the item takes,
// from before it read the item's text: otherwise this takes out the mark of a newer save too.
func CloseTableCopyOpen(ctx context.Context, tx pgx.Tx, name string, item OpenTableCopyItem) error {
	if _, err := tx.Exec(ctx, `delete from public.table_copy_open where copy = $1 and kind = $2 and id = $3 and why = $4`,
		name, item.Kind, item.ID, item.Why); err != nil {
		return fmt.Errorf("close %s %s of the copy %s: %w", item.Kind, item.ID, name, err)
	}
	return nil
}
