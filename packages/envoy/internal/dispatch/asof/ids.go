package asof

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IDsAt runs one of this package's statements that select ids of those in ids at a cut.
func IDsAt(ctx context.Context, q store.Queryer, statement string, ids []string, cut Cut) (map[string]bool, error) {
	found, err := q.Query(ctx, statement, ids, cut.Time())
	if err != nil {
		return nil, err
	}
	read := map[string]bool{}
	var id string
	_, err = pgx.ForEachRow(found, []any{&id}, func() error {
		read[id] = true
		return nil
	})
	return read, err
}
