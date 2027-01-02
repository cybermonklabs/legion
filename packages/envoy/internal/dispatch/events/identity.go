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
	return `(select min(opening.id) from ` + askOpeningKeys + ` opening)`
}

// askOpeningKeys are the events that can open the ask a. The database searches them as the tables' owner, because a row policy
// keeps a request's condition on an event's payload out of the index.
const askOpeningKeys = `public.dispatch_ask_event_keys(array[a.id::text])`

const AskOpenedEventExistsSQL = `exists (select 1 from ` + askOpeningKeys + `)`

const openedEventIDsStatement = `
		select ask.id, opening.id
		from unnest($1::text[]) ask(id)
		cross join lateral (select min(key.id) as id from public.dispatch_ask_event_keys(array[ask.id]) key) opening
		where opening.id is not null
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
