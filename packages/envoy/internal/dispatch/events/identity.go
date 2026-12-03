package events

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Queryer is the pgx surface shared by *pgxpool.Pool and pgx.Tx, so one query
// serves both the plain-read and in-transaction paths.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// OpenedEventIDs resolves each ask's identity to the lowest id among its
// ask.opened, ask.answered, ask.resolved and ask.edited events. The opening event
// comes first unless it was pruned from a legacy ask.
//
// The lists and anchor refresh use this read (or QueueOpenedEventIDs in a batch).
// AskOpenedEventIDSQL uses the same selection when reading one ask with its row.
func OpenedEventIDs(ctx context.Context, q Queryer, askIDs []string) (map[string]int64, error) {
	result := make(map[string]int64, len(askIDs))
	if len(askIDs) == 0 {
		return result, nil
	}
	rows, err := q.Query(ctx, openedEventIDsStatement, askIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if err := scanOpenedEventIDs(rows, result); err != nil {
		return nil, err
	}
	return result, nil
}

// QueueOpenedEventIDs is the batched half: it queues OpenedEventIDs's statement in b and reads its
// rows into into, keyed by ask id. No ask queues nothing and leaves into as it is, so a caller
// need not ask whether it has any.
func QueueOpenedEventIDs(b *pgx.Batch, askIDs []string, into map[string]int64) {
	if len(askIDs) == 0 {
		return
	}
	b.Queue(openedEventIDsStatement, askIDs).Query(func(rows pgx.Rows) error {
		return scanOpenedEventIDs(rows, into)
	})
}

// Keep the type list aligned with the partial index events_ask_payload_id (migration 0030).
const openedEventIDFrom = `
		from events e
		where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
		  and e.payload->>'id'`

const openedEventIDSelect = `min(e.id)` + openedEventIDFrom

const openedEventIDGroup = `group by e.payload->>'id'`

// AskOpenedEventIDSQL is the identity of the ask aliased a, or SQL NULL when
// no matching event exists. Keep the grouping even for one ask so that the planner
// can aggregate the matching rows by ask id instead of walking the events primary key for min.
const AskOpenedEventIDSQL = `(select ` + openedEventIDSelect + ` = a.id::text
		` + openedEventIDGroup + `)`

// AskOpenedEventExistsSQL checks the same events for the ask aliased a without selecting its id.
const AskOpenedEventExistsSQL = `exists (select 1` + openedEventIDFrom + ` = a.id::text)`

const openedEventIDsStatement = `
		select e.payload->>'id', ` + openedEventIDSelect + ` = any($1)
		` + openedEventIDGroup

// scanOpenedEventIDs reads the rows openedEventIDsStatement returns into result, keyed by ask id.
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
