package events

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func OpenedEventIDs(ctx context.Context, q store.Queryer, askIDs []string) (map[string]int64, error) {
	result := make(map[string]int64, len(askIDs))
	if len(askIDs) == 0 {
		return result, nil
	}
	rows, err := q.Query(ctx, openedEventIDsSelect+openedEvents(ctx)+openedEventIDsGroup, askIDs)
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
	b.Queue(OpenedEventIDsSQL(ctx), askIDs).Query(func(rows pgx.Rows) error {
		return scanOpenedEventIDs(rows, into)
	})
}

const openedEventTypes = `('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')`

const askOwnEvents = `e.id = any(array(select found.id from public.dispatch_ask_event_keys(array[a.id::text]) found))`

func AskOpenedEventIDSQL(ctx context.Context) string {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return `(select min(e.id)
			from ` + asof.AskEventsAtCut("array[a.id::text]", cut.Literal()) + `
			where e.type in ` + openedEventTypes + `
			group by e.payload->>'id')`
	}
	return `(select min(e.id)
		from events e
		where ` + askOwnEvents + `)`
}

const AskOpenedEventExistsSQL = `exists (select 1
		from events e
		where ` + askOwnEvents + `)`

const (
	openedEventIDsSelect = `
		select e.payload->>'id', min(e.id)
		from `
	openedEventIDsGroup = `
		group by e.payload->>'id'
	`
)

// OpenedEventIDsSQL reads the id of the event that opened each of the asks $1 (text[]) names, in one read of the page.
func OpenedEventIDsSQL(ctx context.Context) string {
	return openedEventIDsSelect + openedEvents(ctx) + openedEventIDsGroup
}

func openedEvents(ctx context.Context) string {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return `events e
		where e.id = any(array(select found.id from public.dispatch_ask_event_keys($1::text[]) found))`
	}
	return asof.AskEventsAtCut("$1::text[]", cut.Literal()) + `
		where e.type in ` + openedEventTypes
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
