//go:build testhooks

package prioritystore

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind <> '`+KindValue+`'
		) stated
		order by seq
	`, fromKind, fromID, kind)
	if err != nil {
		return nil, fmt.Errorf("read history of %s on %s/%s: %w", kind, fromKind, fromID, err)
	}
	return scanTuples(rows)
}
