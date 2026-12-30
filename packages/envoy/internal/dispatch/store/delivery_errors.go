package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WithheldReason stands in a delivery attempt for the words of an error that its agent reported.
const WithheldReason = "the reason is not shown to you"

// WithholdErrorSQL sets a delivery attempt whose event tells of the reported error. The event keeps the projects of who
// reported it, and the attempt gets those of its post alone.
const WithholdErrorSQL = `error = '` + WithheldReason + `', copied_project_keys = null, error_event_id`

// ErrorClosesSQL says, of the row d that takes a reported error and its earlier version before, whether the error took keys
// that the post does not have.
const ErrorClosesSQL = `not coalesce(d.target_project_keys, '{}') <@ coalesce(before.target_project_keys, '{}')`

// ReportedErrorSQL is the error of a delivery attempt, with the words that its agent reported for who may read their event.
// row is empty or the attempt's alias with its dot.
func ReportedErrorSQL(row string) string {
	return "case when " + row + "error = '" + WithheldReason + "' then coalesce((select coalesce(told.payload ->> 'error', '') from events told where told.id = " +
		row + "error_event_id), " + row + "error) else " + row + "error end"
}

// ReadableAnswerSQL is the id of the answer to a delivery attempt, a row of table, or null where its reader may not read it.
func ReadableAnswerSQL(table string) string {
	return `(select answer.id::text from ` + table + ` answer where answer.id = reply_id) as reply_id`
}

// AnswerClosedSQL says whether the answer $2 to the post $1, both rows of table, stays in a project that the post is not in.
func AnswerClosedSQL(table string) string {
	return `select not array_remove(answer.target_project_keys || answer.project_key, null) <@ array_remove(post.target_project_keys || post.project_key, null)
		from ` + table + ` answer, ` + table + ` post where post.id = $1 and answer.id = $2`
}

var toldErrorsSQL = map[string]string{
	"comment_deliveries": toldErrorsOf("comment_deliveries", "comment.delivery", "comment_id", ` and event.payload ->> 'target' = delivery.target`),
	"message_deliveries": toldErrorsOf("message_deliveries", "message.delivery", "message_id", ""),
}

func toldErrorsOf(table, event, post, address string) string {
	return `with told as materialized (
			select delivery.ctid as row_place, receipt.id
			from public.` + table + ` delivery
			cross join lateral (
				select event.id, event.target_project_keys
				from public.events event
				where event.type = '` + event + `' and coalesce(event.payload ->> 'comment_id', event.payload ->> 'message_id') = delivery.` + post + `::text
					and event.payload ->> 'attempt' = delivery.attempt::text and coalesce(event.payload ->> 'error', '') = delivery.error` + address + `
				order by event.id desc
				limit 1
			) receipt
			where delivery.ctid >= $1::tid and delivery.ctid < $2::tid
				and delivery.error_author ->> 'kind' = 'session' and delivery.error <> '` + WithheldReason + `'
				and coalesce(delivery.target_project_keys, '{}') <@ coalesce(receipt.target_project_keys, '{}')
		), changed as (
			update public.` + table + ` delivery set ` + WithholdErrorSQL + ` = told.id
			from told
			where delivery.ctid = told.row_place
			returning 1
		)
		select count(*) from changed`
}

func toldErrorKeyFills() []keyFill {
	var fills []keyFill
	for _, table := range []string{"comment_deliveries", "message_deliveries"} {
		fills = append(fills, keyFill{table: table, progress: table + "_told_errors", statement: toldErrorsSQL[table]})
	}
	return fills
}

func withholdToldErrors(ctx context.Context, tx pgx.Tx, table string) (moved int64, err error) {
	if err := tx.QueryRow(ctx, toldErrorsSQL[table], "(0,0)", "(4294967295,0)").Scan(&moved); err != nil {
		return 0, fmt.Errorf("move the reported errors of %s to their events: %w", table, err)
	}
	return moved, nil
}
