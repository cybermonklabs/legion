package outbox

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// errRecipientsNotSettled is a settling that marked fewer events than it was given: the publisher
// hold is another's, or another holder settled one of the events first. The batch then sends
// nothing, since an owner's later event sent past the unsettled one could reach a session that the
// earlier event still gains. The next read finds each settled event's mark.
var errRecipientsNotSettled = errors.New("the batch's recipients were settled by another holder")

// settleRecipients fixes the static recipients of each event with no mark, before the batch's
// first send: it writes the rows that found answers for the event, and its mark, and leaves the
// event marked with those rows, so this try and every later one send to the same recipients.
//
// A batch reads an owner's unpublished events in the order of their ids, the ones that are not due
// among them, and an owner's events commit in that order. So no event is read before an earlier one
// of its owner, and none gains a recipient after a later event reached it. An event whose lookups
// did not all answer stays unmarked, and planChains holds its owner's later events back from the
// sessions it could still name (batchEvent.incomplete).
//
// A mark is inserted once and never replaced, only while holder has the publisher hold, and its
// rows go with it in one statement: a former holder's statement that arrives late finds the hold
// gone or the mark taken, and writes nothing. A row the event already has names a recipient an
// earlier try reached (lookupPathRecipients, the catch-up pass), so it stays as it is.
func settleRecipients(ctx context.Context, deps Deps, holder uuid.UUID, events []*batchEvent, found lookup) error {
	settled := map[*batchEvent][]eventRecipient{}
	var ids, rowIDs, places []int64
	var kinds, addressees, reasons []string
	var follows []bool
	for _, event := range events {
		if event.marked || !recipients.MayAdmitArm(event.event.Type, event.event.Notify) {
			continue
		}
		to, err := eventDestinations(event, found)
		if err != nil {
			continue
		}
		var rows []eventRecipient
		for index, dest := range to.list {
			if row, ok := recipientRow(dest, index+1); ok {
				rows = append(rows, row)
			}
		}
		rows = append(rows, to.unsendable...)
		kept := rows[:0]
		for _, row := range rows {
			if row.Kind == model.RecipientKindSession && len(row.Addressee) > native.NativeSessionIDMaxBytes {
				deps.log().Warn("dispatch outbox: a session id is past Envoy's bound, so the event has no row for the session and reaches it by no static route",
					"event_id", event.event.ID, "reason", row.Reason, "bytes", len(row.Addressee))
				continue
			}
			kept = append(kept, row)
			rowIDs = append(rowIDs, event.event.ID)
			kinds, addressees, reasons = append(kinds, row.Kind), append(addressees, row.Addressee), append(reasons, row.Reason)
			places, follows = append(places, int64(row.Place)), append(follows, row.Follows)
		}
		ids = append(ids, event.event.ID)
		settled[event] = kept
	}
	if len(ids) == 0 {
		return nil
	}
	var written int
	if err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, settleRecipientsSQL, publisherHold, holder, ids,
			rowIDs, kinds, addressees, reasons, places, follows).Scan(&written)
	}); err != nil {
		return fmt.Errorf("settle the batch's recipients: %w", err)
	}
	if written != len(ids) {
		return errRecipientsNotSettled
	}
	for event, rows := range settled {
		event.marked, event.recipients = true, rows
	}
	return nil
}

// The rows are inserted in (event_id, addressee_kind, addressee) order, as every writer of the
// table inserts them, so two writers of one event's rows cannot deadlock.
var settleRecipientsSQL = `
	with marked as (
		insert into event_recipients_written (event_id)
		select e.id from events e
		where e.id = any($3::bigint[]) and e.published_at is null
		  and exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
		order by e.id
		on conflict (event_id) do nothing
		returning event_id
	), recorded as (
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread)
		select e.id, r.kind, r.addressee, r.reason, r.place, ` + model.PersonWordsSQL("e") + `, false, e.created_at, r.follows_thread
		from unnest($4::bigint[], $5::text[], $6::text[], $7::text[], $8::bigint[], $9::boolean[])
			as r(id, kind, addressee, reason, place, follows_thread)
		join marked m on m.event_id = r.id
		join events e on e.id = r.id
		order by r.id, r.kind, r.addressee
		on conflict (event_id, addressee_kind, md5(addressee)) do nothing
	)
	select count(*) from marked`

// recipientRow is the row of event_recipients that names dest, a static recipient at place among
// its event's destinations: a destination with a reason that no delivery intent sends.
func recipientRow(dest destination, place int) (eventRecipient, bool) {
	if dest.intent != nil || dest.reason == "" {
		return eventRecipient{}, false
	}
	row := eventRecipient{Kind: model.RecipientKindRole, Addressee: dest.role, Reason: dest.reason, Follows: dest.followsThread, Place: place}
	if dest.role == "" {
		session, ok := subjectnames.AgentSession(dest.subject)
		if !ok {
			return eventRecipient{}, false
		}
		row.Kind, row.Addressee = model.RecipientKindSession, session
	}
	return row, true
}
