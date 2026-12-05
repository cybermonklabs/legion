package events

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// Queryer is the pgx surface shared by *pgxpool.Pool and pgx.Tx, so one query
// serves both the plain-read and in-transaction paths.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// OpenedEventIDs resolves each ask's identity-establishing event id: its
// ask.opened event, falling back to the earliest ask.answered/ask.resolved/
// ask.edited event for a legacy row whose opening event has since been
// pruned. This is the one place an ask's identity event is resolved, shared
// by the read API (api.attachOpenedEventIDs, and api.queueAskDetails through
// QueueOpenedEventIDs) and the anchor-refresh cascade
// (docs.refreshAnchors) — a second, stricter fallback ladder here would make
// a legacy ask readable but unrefreshable, aborting an unrelated document
// write for reasons the read API already tolerates.
//
// It reads the asks' events at the cut that ctx carries, or at the present where it carries none
// (openedEventIDsQuery). It is the sequential half of the one read: QueueOpenedEventIDs queues the
// same statement and reads it with the same scan, for a caller that resolves the ids beside its
// other reads (api.queueAskDetails, for the issue read's batch and every list of asks), so the two
// paths cannot drift.
func OpenedEventIDs(ctx context.Context, q Queryer, askIDs []string) (map[string]int64, error) {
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

// QueueOpenedEventIDs is the batched half: it queues in b OpenedEventIDs's statement for the cut
// that ctx carries, or for the present where it carries none (openedEventIDsQuery), and reads its
// rows into into, keyed by ask id. The caller sends b under ctx. No ask queues nothing and leaves
// into as it is, so a caller need not ask whether it has any.
func QueueOpenedEventIDs(ctx context.Context, b *pgx.Batch, askIDs []string, into map[string]int64) {
	if len(askIDs) == 0 {
		return
	}
	b.Queue(openedEventIDsQuery(ctx), askIDs).Query(func(rows pgx.Rows) error {
		return scanOpenedEventIDs(rows, into)
	})
}

// openedEventTypes are the events of an ask that OpenedEventIDs takes the lowest id of, as a SQL
// list: the predicate of the partial index events_ask_payload_id (migration 0030), which
// dispatch_ask_opened_event_ids (migration 20261203222830) writes out in its body at the present.
const openedEventTypes = `('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')`

// openedEventIDsStatement is the query both halves run at the present, $1 the ask ids: the lowest
// id of each ask's events of openedEventTypes, from dispatch_ask_opened_event_ids, an owner lookup
// given the ids of the asks the statement read under row security (plan D6, form F2). Under row
// security the payload's ->> is not leakproof, so no index condition serves a read of events by
// the id in their payload: the request role would read every event of openedEventTypes and test
// its payload after the policy. The function reads events_ask_payload_id as its owner, keyed by
// the ids. Each ask is read by its id under the viewer's row security (asks_pkey), as
// asof.AskEventsAtCut reads it at a cut, so an id that is no uuid, or that names no ask the viewer
// reads, names no event.
const openedEventIDsStatement = `
		select o.ask, o.id
		from public.dispatch_ask_opened_event_ids(array(
			select k.id::text
			from (select distinct u.id from unnest($1::text[]) as u(id)) u
			cross join lateral (select case when pg_input_is_valid(u.id, 'uuid') then u.id::uuid end as uuid offset 0) u_id
			join asks k on k.id = u_id.uuid)) o
	`

// openedEventIDsQuery is the query both halves run under ctx, $1 the ask ids:
// openedEventIDsStatement at the present. At the cut that ctx carries, it reads the asks' events
// from asof.AskEventsAtCut and tests the types and groups outside it; the present keeps its own
// statement, since only a read at a cut may take events_ask_state (migration 20261120004316).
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

// scanOpenedEventIDs reads the rows openedEventIDsQuery's statement returns into result, keyed by
// ask id.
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
