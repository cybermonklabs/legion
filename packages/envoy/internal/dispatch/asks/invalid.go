package asks

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PlanInvalidReasons(ctx context.Context, q store.Queryer, invalid map[string]string, readable []string, who model.Actor, at time.Time) (func(b *store.WriteBatch, cause int64) error, error) {
	if len(invalid) == 0 && len(readable) == 0 {
		return nil, nil
	}
	kind := schemanodes.StoreName("ask", "invalid")
	rows, err := q.Query(ctx, `
		select k.id::text, coalesce(held.to_id, ''), coalesce(held.asserted, false)
		from asks k
		left join lateral (
			select t.to_id, t.asserted from graph_tuples t
			where t.from_kind = $2 and t.from_id = k.id::text and t.kind = $3 and t.to_kind = $4
			order by t.seq desc limit 1
		) held on true
		where k.id = any($1::uuid[]) and k.node_kind is not null
		order by k.id
	`, slices.Concat(slices.Sorted(maps.Keys(invalid)), readable), graphstore.KindAsk, kind, graphstore.KindValue)
	if err != nil {
		return nil, fmt.Errorf("read the readability the ask nodes hold: %w", err)
	}
	var tuples []graphstore.Tuple
	for rows.Next() {
		var ask, current string
		var holds bool
		if err := rows.Scan(&ask, &current, &holds); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the readability an ask node holds: %w", err)
		}
		tuple := graphstore.Tuple{
			FromKind: graphstore.KindAsk, FromID: ask, Kind: kind, ToKind: graphstore.KindValue,
			At: at, Who: who,
		}
		reason, flagged := invalid[ask]
		switch {
		case flagged && (!holds || current != reason):
			tuple.ToID, tuple.Asserted = reason, true
		case !flagged && holds:
			tuple.ToID = current
		default:
			continue
		}
		tuples = append(tuples, tuple)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the readability the ask nodes hold: %w", err)
	}
	if len(tuples) == 0 {
		return nil, nil
	}
	return func(b *store.WriteBatch, cause int64) error {
		for index := range tuples {
			tuples[index].SourceEvent = cause
		}
		graphstore.QueueWrite(b, nil, tuples)
		return nil
	}, nil
}
