package attempts

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// KeptCopy is the copy of a post that the listener kept for a role while nobody held it. EnvelopeID names the one send
// that made it, and the post's attempts for the role share what became of it.
type KeptCopy struct {
	PostID     string
	Role       string
	EnvelopeID string
}

func (c KeptCopy) target() string { return "role:" + c.Role }

// KeptCopyEnded stores that the listener stopped keeping the copy and that no session took it. forwardUnconfirmed is
// whether the listener sent it on to a session that did not confirm it, which one such notice settles for each later
// one. It locks each attempt of the post for the role.
func KeptCopyEnded(ctx context.Context, tx pgx.Tx, ended KeptCopy, forwardUnconfirmed bool) error {
	if err := LockRole(ctx, tx, ended.PostID, ended.Role); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		update comment_deliveries
		set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object($3::text,
		        coalesce(send_ended_envelopes -> $3::text, '{}') || jsonb_build_object('forward_unconfirmed',
		            $4::boolean or coalesce((send_ended_envelopes -> $3::text ->> 'forward_unconfirmed')::boolean, false)))
		where comment_id = $1 and target = $2`, ended.PostID, ended.target(), ended.EnvelopeID, forwardUnconfirmed)
	return err
}

// KeptCopyEnd reads whether the copy ended with no session taking it (KeptCopyEnded). A copy that the listener passed on
// to a session did not.
func KeptCopyEnd(ctx context.Context, tx pgx.Tx, copied KeptCopy) (forwardUnconfirmed, found bool, err error) {
	err = tx.QueryRow(ctx, `
		select coalesce(bool_or((ended.entry ->> 'forward_unconfirmed')::boolean), false), count(*) > 0
		from comment_deliveries d cross join lateral (select d.send_ended_envelopes -> $3::text as entry) ended
		where d.comment_id = $1 and d.target = $2 and `+endedUntakenSQL("ended.entry"),
		copied.PostID, copied.target(), copied.EnvelopeID).Scan(&forwardUnconfirmed, &found)
	return forwardUnconfirmed, found, err
}

func endedUntakenSQL(entry string) string {
	return `(` + entry + ` is not null and ` + entry + ` ->> 'session_id' is null)`
}

// KeptCopyEndedSQL is whether the attempt in row waits for a holder of its role although its copy ended, since the end
// came before the attempt had the copy's envelope.
func KeptCopyEndedSQL(row string) string {
	return `(` + row + `.state = 'queued' and ` + row + `.session_id is null and ` + row + `.reply_id is null and exists (
		select 1 from comment_deliveries sibling
		where sibling.comment_id = ` + row + `.comment_id and sibling.target = ` + row + `.target
		  and ` + endedUntakenSQL("(sibling.send_ended_envelopes -> "+row+".envelope_id)") + `))`
}

// FailedCopy is an attempt that failed with the copy that carried it.
type FailedCopy struct {
	Attempt model.CommentDelivery
	// Sent is whether the listener had passed the copy on to a session.
	Sent bool
}

// FailKeptCopy fails each attempt that the copy carried and that has no reply: one that waits for a holder of the role
// with unheld, and one that was sent to a session with sent. An attempt whose own last error is one of arrived keeps
// that as its error, since an earlier try can have reached a session. The caller holds the locks that KeptCopyEnded takes
// (LockRole).
func FailKeptCopy(ctx context.Context, tx pgx.Tx, copied KeptCopy, unheld, sent string, arrived []string) ([]FailedCopy, error) {
	rows, err := tx.Query(ctx, `
		update comment_deliveries d
		set state = 'failed', envelope_id = null,
		    error = case when d.send_last_error = any($6) then d.send_last_error when d.state = 'sent' then $5 else $4 end
		from comment_deliveries was
		where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3 and d.reply_id is null
		  and (d.state = 'sent' or d.state = 'queued' and d.session_id is null)
		  and was.comment_id = d.comment_id and was.target = d.target and was.attempt = d.attempt
		returning `+ColumnsOf("d")+`, was.state = 'sent'`,
		copied.PostID, copied.target(), copied.EnvelopeID, unheld, sent, arrived)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (failed FailedCopy, err error) {
		failed.Attempt, err = Scan(row, &failed.Sent)
		return failed, err
	})
}
