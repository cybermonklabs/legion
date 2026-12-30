package events

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EnvelopeEventID formats the Envoy envelope event_id and dedupe_key of one Dispatch event row.
func EnvelopeEventID(id int64) string {
	return "dispatch-" + strconv.FormatInt(id, 10)
}

// ParseEnvelopeEventID parses an Envoy envelope event_id produced by EnvelopeEventID.
func ParseEnvelopeEventID(raw string) (int64, bool) {
	digits, ok := strings.CutPrefix(raw, "dispatch-")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != digits {
		return 0, false
	}
	return id, true
}

func OpenedEventIDs(ctx context.Context, q store.Queryer, askIDs []string) (map[string]int64, error) {
	result := make(map[string]int64, len(askIDs))
	if len(askIDs) == 0 {
		return result, nil
	}
	rows, err := q.Query(ctx, openedEventIDsSelect+openedEventIDsFrom(ctx), askIDs)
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

const openedEventIDsSelect = `
		select e.payload->>'id', min(e.id)`

// OpenedEventIDsSQL reads the id of the event that opened each of the asks $1 (text[]) names, in one read of the page.
func OpenedEventIDsSQL(ctx context.Context) string {
	return openedEventIDsSelect + openedEventIDsFrom(ctx)
}

func openedEventIDsFrom(ctx context.Context) string {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return `
		from events e
		where e.id = any(array(select found.id from public.dispatch_ask_event_keys($1::text[]) found))
		group by e.payload->>'id'
	`
	}
	return `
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
