package graphstoretest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Queryer is what CurrentValue reads the tuple log through.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CurrentValue reads what the newest tuple of one attribute of a node asserts, and false where the
// log holds none or its newest is a retraction.
func CurrentValue(ctx context.Context, q Queryer, fromKind, fromID, attribute string) (string, bool, error) {
	var value string
	var asserted bool
	err := q.QueryRow(ctx, `
		select to_id, asserted
		from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'value'
		order by seq desc
		limit 1
	`, fromKind, fromID, attribute).Scan(&value, &asserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read attribute %s of %s/%s: %w", attribute, fromKind, fromID, err)
	}
	if !asserted {
		return "", false, nil
	}
	return value, true, nil
}
