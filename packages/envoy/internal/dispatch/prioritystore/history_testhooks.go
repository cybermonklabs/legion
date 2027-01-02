//go:build testhooks

package prioritystore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind <> '`+KindValue+`'
		) stated
		order by seq
	`, fromKind, fromID, kind)
	if err != nil {
		return nil, fmt.Errorf("read history of %s on %s/%s: %w", kind, fromKind, fromID, err)
	}
	return scanTuples(rows)
}

// SetLiveForTest makes the gone priority id live again. No request of the server does this.
func SetLiveForTest(ctx context.Context, tx pgx.Tx, id string, actor model.Actor, at time.Time) error {
	return changePriority(ctx, tx, targetOf(id), func(held graphstore.HeldNode) (graphstore.NodeChange, error) {
		if held.State != StateGone {
			return graphstore.NodeChange{}, graphstore.ErrNoNode
		}
		return graphstore.NodeChange{State: StateLive, Tuples: []graphstore.Tuple{valueTuple(id, AttributeState, StateLive, actor, at)}}, nil
	})
}
