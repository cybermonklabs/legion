package asof

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// IDsAt runs one of this package's statements that select ids of those in ids at a cut.
func IDsAt(ctx context.Context, q store.Queryer, statement string, ids []string, cut Cut) (map[string]bool, error) {
	found, err := q.Query(ctx, statement, ids, cut.Time())
	if err != nil {
		return nil, err
	}
	return scanIDs(found)
}

// QueueIDsAt is IDsAt in a batch. The ids are in into once the batch has closed.
func QueueIDsAt(b *pgx.Batch, statement string, ids []string, cut Cut, into *map[string]bool) {
	if ids == nil {
		ids = []string{}
	}
	b.Queue(statement, ids, cut.Time()).Query(func(found pgx.Rows) (err error) {
		*into, err = scanIDs(found)
		return err
	})
}

func scanIDs(found pgx.Rows) (map[string]bool, error) {
	read := map[string]bool{}
	var id string
	_, err := pgx.ForEachRow(found, []any{&id}, func() error {
		read[id] = true
		return nil
	})
	return read, err
}
