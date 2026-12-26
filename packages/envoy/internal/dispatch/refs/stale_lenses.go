package refs

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func staleLensesOn() string {
	staleLensesOnce.Do(func() {
		staleLensesSQL = StaleLensesOnSQL(graphstore.NodeColumnsOf(`stale`), `$1`) + `
	order by stale.id`
	})
	return staleLensesSQL
}

var (
	staleLensesOnce sync.Once
	staleLensesSQL  string
)

func StaleLensesOnSQL(columns, document string) string {
	return `
	select ` + columns + `
	from (
		` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.asserted`,
		`t.to_kind = '`+graphstore.KindArtifact+`' and t.to_id = `+document+` and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindLens+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes stale on stale.kind = '` + graphstore.KindLens + `' and stale.id = placed.from_id
	where placed.asserted and stale.state <> '` + graphstore.StateGone + `'
	  and ` + StaleSQL(`'`+graphstore.KindLens+`'`, `stale.id`)
}

func StaleLensesOn(ctx context.Context, q store.Queryer, document string) ([]graphstore.Node, error) {
	rows, err := q.Query(ctx, staleLensesOn(), document)
	if err != nil {
		return nil, fmt.Errorf("read the stale lenses on %s: %w", document, err)
	}
	lenses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Node, error) {
		return graphstore.ScanNode[graphstore.LensAttributes](row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the stale lenses on %s: %w", document, err)
	}
	return lenses, nil
}
