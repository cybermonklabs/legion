package attempts

import (
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// WaitsSQL is whether the attempt in row waits in the queue: it was put there, and its sending has not ended.
func WaitsSQL(row string) string {
	return `(` + row + `.send_key is not null and ` + row + `.send_ended_at is null)`
}

// UntriedSQL is whether the attempt in row was in the queue and no try to send it began.
func UntriedSQL(row string) string {
	return `(` + row + `.send_key is not null and ` + row + `.send_first_tried_at is null and ` + row + `.send_tries = 0)`
}

// ReplacedSQL is whether a later attempt to deliver the post of row to its addressee waits in the queue, so that row is
// held behind it.
func ReplacedSQL(row string) string {
	return `exists (
		      select 1 from comment_deliveries newer
		      where newer.comment_id = ` + row + `.comment_id and newer.target = ` + row + `.target and newer.attempt > ` + row + `.attempt
		        and ` + WaitsSQL("newer") + `
		  )`
}

// PlaceSQL is the place of the attempt in row in the order in which the queue is sent: by the owner of its event, the
// event's place among the owner's, and the event. Attempts of one event go in the order in which they were put there,
// and those of one transaction by their keys.
func PlaceSQL(row string) string {
	return `(coalesce(` + row + `.send_event_owner, ''), coalesce(` + row + `.send_event_seq, 0), coalesce(` + row + `.send_event_id, 0), ` +
		row + `.send_queued_at, ` + row + `.comment_id, ` + row + `.target, ` + row + `.attempt)`
}

// PlaceParamsSQL is the place whose values are PlaceArgs, in the parameters of a statement from first on.
func PlaceParamsSQL(first int) string {
	types := []string{"text", "bigint", "bigint", "timestamptz", "uuid", "text", "bigint"}
	params := make([]string, len(types))
	for i, name := range types {
		params[i] = "$" + strconv.Itoa(first+i) + "::" + name
	}
	return `(` + strings.Join(params, ", ") + `)`
}

// PlaceArgs are the values of intent's place, for PlaceParamsSQL.
func PlaceArgs(intent model.DeliveryIntent) []any {
	event := int64(0)
	if intent.EventID != nil {
		event = *intent.EventID
	}
	return []any{intent.EventOwner, intent.EventSeq, event, intent.CreatedAt, intent.PostID, intent.Target, intent.Attempt}
}

// SendColumnsOf is the select list of what the relay needs of the attempt in row, in the order in which ScanSend reads
// it.
func SendColumnsOf(row string) string {
	return row + `.comment_id::text, ` + row + `.target, ` + row + `.attempt, ` + row + `.send_event_id, coalesce(` + row + `.send_event_owner, ''), ` +
		`coalesce(` + row + `.send_event_seq, 0), ` + row + `.delivery, ` + row + `.connected_only is not null, ` + row + `.send_key, ` +
		`coalesce(` + row + `.send_outcome, '` + model.IntentPending + `'), ` + row + `.send_tries, ` + row + `.send_next_try_at, ` + row + `.claimed_at, ` +
		row + `.send_first_tried_at, ` + row + `.send_last_error, ` + row + `.send_holder, ` + row + `.send_holder_epoch, ` + row + `.send_queued_at, ` +
		row + `.send_ended_at, (select sent.created_at from events sent where sent.id = ` + row + `.send_event_id)`
}

// ScanSend reads an attempt in the queue that a statement selected by SendColumnsOf, and after it the columns that extra
// points at. Its ID is Key.Wait.
func ScanSend(row pgx.Row, extra ...any) (model.DeliveryIntent, error) {
	intent := model.DeliveryIntent{PostKind: model.IntentPostComment, Reason: model.IntentReasonMention}
	fields := []any{
		&intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID, &intent.EventOwner,
		&intent.EventSeq, &intent.Delivery, &intent.ConnectedOnly, &intent.DedupeID,
		&intent.State, &intent.AttemptCount, &intent.NextAttemptAt, &intent.ClaimedAt,
		&intent.FirstTriedAt, &intent.LastError, &intent.HolderAtSend, &intent.HolderEpochAtSend, &intent.CreatedAt,
		&intent.SettledAt, &intent.EventCreatedAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.DeliveryIntent{}, err
	}
	intent.ID = KeyOf(intent).Wait()
	_, intent.Addressee, _ = strings.Cut(intent.Target, ":")
	return intent, nil
}
