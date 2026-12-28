package events

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func OpenedEventIDs(ctx context.Context, q store.Queryer, askIDs []string) (map[string]int64, error) {
	result := make(map[string]int64, len(askIDs))
	if len(askIDs) == 0 {
		return result, nil
	}
	rows, err := q.Query(ctx, openedEventIDsQuery(ctx), askIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if err := scanOpenedEventIDs(rows, result); err != nil {
		return nil, err
	}
	return result, nil
}

func QueueOpenedEventIDs(ctx context.Context, b *pgx.Batch, askIDs []string, into map[string]int64) {
	if len(askIDs) == 0 {
		return
	}
	b.Queue(openedEventIDsQuery(ctx), askIDs).Query(func(rows pgx.Rows) error {
		return scanOpenedEventIDs(rows, into)
	})
}

const openedEventTypes = `('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')`

func AskOpenedEventIDSQL(ctx context.Context) string {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return `(select min(e.id)
			from ` + asof.AskEventsAtCut("array[a.id::text]", cut.Literal()) + `
			where e.type in ` + openedEventTypes + `
			group by e.payload->>'id')`
	}
	return `(select min(e.id)
		from events e
		where e.type in ` + openedEventTypes + `
		  and e.payload->>'id' = a.id::text
		group by e.payload->>'id')`
}

const AskOpenedEventExistsSQL = `exists (select 1
		from events e
		where e.type in ` + openedEventTypes + `
		  and e.payload->>'id' = a.id::text)`

const openedEventIDsStatement = `
		select e.payload->>'id', min(e.id)
		from events e
		where e.type in ` + openedEventTypes + `
		  and e.payload->>'id' = any($1)
		group by e.payload->>'id'
	`

func openedEventIDsQuery(ctx context.Context) string {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return openedEventIDsStatement
	}
	return `
		select e.payload->>'id', min(e.id)
		from ` + asof.AskEventsAtCut("$1::text[]", cut.Literal()) + `
		where e.type in ` + openedEventTypes + `
		group by e.payload->>'id'
	`
}

func scanOpenedEventIDs(rows pgx.Rows, result map[string]int64) error {
	for rows.Next() {
		var askID string
		var eventID int64
		if err := rows.Scan(&askID, &eventID); err != nil {
			return err
		}
		result[askID] = eventID
	}
	return rows.Err()
}
