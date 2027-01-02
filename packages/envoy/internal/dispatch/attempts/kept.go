package attempts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

// KeptCopy is the copy of a post that the listener kept for a role while nobody held it. EnvelopeID names the one send
// that made it, and the post's attempts for the role share what became of it.
type KeptCopy struct {
	PostID     string
	Role       string
	EnvelopeID string
}

func (c KeptCopy) target() string { return "role:" + c.Role }

// CopyEnd is how the listener, or Envoy's role service, stopped keeping a copy that no session took.
type CopyEnd struct {
	// ForwardUnconfirmed is whether the copy was sent on to a session that did not confirm it.
	ForwardUnconfirmed bool `json:"forward_unconfirmed"`
	// Cause is one of listenerwire's KeptExpiryCause values, listenerwire.ReasonRecipientRefused or KeptCopyUnknown, and
	// empty where a release that did not store causes stored the end.
	Cause string `json:"cause"`
	// Mode is the delivery mode that the holder of the role does not take, for the cause that says so.
	Mode string `json:"delivery_mode"`
	// KeepFor is how long the copy was kept, as time.Duration.String gives it, or KeptCopyUnknown. It is empty where a
	// release that did not store it stored the end.
	KeepFor string `json:"keep_for"`
}

// KeptCopyUnknown is the cause or the keep time of a copy's end where the notice named one that Dispatch cannot read. Dispatch
// words it as the end of a keep time that it does not know.
const KeptCopyUnknown = "unknown"

// CopyRecord is what the attempts of a post know of a kept copy.
type CopyRecord struct {
	// End is how the copy ended with no session taking it, and nil where no notice said so.
	End *CopyEnd
	// Session is the session that the copy reached, and empty where no notice named one. A copy can have both: a forward
	// that the listener could not confirm can arrive.
	Session string
}

const copyEntry = `send_ended_envelopes -> $3::text`

// RecordKeptEnd stores that the copy ended with no session taking it, and answers what the attempts hold of it then. A
// repeated notice keeps the cause, the mode and the keep time of the first one, and adds only a forward that was not
// confirmed. An end without a cause is stored as listenerwire.KeptExpiryCauseExpired. It locks each attempt of the post for
// the role, and answers no end where the post has none.
func RecordKeptEnd(ctx context.Context, tx pgx.Tx, ended KeptCopy, end CopyEnd) (CopyRecord, error) {
	return recordCopy(ctx, tx, ended, `kept_copy_ended(`+copyEntry+`, $4::boolean, $5::text, nullif($6::text, ''), nullif($7::text, ''))`,
		end.ForwardUnconfirmed, cmp.Or(end.Cause, listenerwire.KeptExpiryCauseExpired), end.Mode, end.KeepFor)
}

// RecordKeptForward stores that the copy reached session, and answers what the attempts hold of it then. A repeated notice
// keeps the session of the first one. It locks each attempt of the post for the role.
func RecordKeptForward(ctx context.Context, tx pgx.Tx, forwarded KeptCopy, session string) (CopyRecord, error) {
	return recordCopy(ctx, tx, forwarded, `kept_copy_forwarded(`+copyEntry+`, $4::text)`, session)
}

func recordCopy(ctx context.Context, tx pgx.Tx, copied KeptCopy, entry string, args ...any) (CopyRecord, error) {
	if err := LockRole(ctx, tx, copied.PostID, copied.Role); err != nil {
		return CopyRecord{}, err
	}
	if _, err := tx.Exec(ctx, `
		update comment_deliveries
		set send_ended_envelopes = coalesce(send_ended_envelopes, '{}') || jsonb_build_object($3::text, `+entry+`)
		where comment_id = $1 and target = $2`,
		append([]any{copied.PostID, copied.target(), copied.EnvelopeID}, args...)...); err != nil {
		return CopyRecord{}, err
	}
	return ReadKeptCopy(ctx, tx, copied)
}

// ReadKeptCopy reads what the attempts of the post know of the copy.
func ReadKeptCopy(ctx context.Context, tx pgx.Tx, copied KeptCopy) (CopyRecord, error) {
	var entry []byte
	err := tx.QueryRow(ctx, `
		select `+copyEntry+` from comment_deliveries
		where comment_id = $1 and target = $2 and `+copyEntry+` is not null
		order by attempt limit 1`, copied.PostID, copied.target(), copied.EnvelopeID).Scan(&entry)
	if errors.Is(err, pgx.ErrNoRows) {
		return CopyRecord{}, nil
	}
	if err != nil {
		return CopyRecord{}, err
	}
	var held struct {
		CopyEnd
		Unconfirmed *bool  `json:"forward_unconfirmed"`
		Session     string `json:"session_id"`
	}
	if err := json.Unmarshal(entry, &held); err != nil {
		return CopyRecord{}, err
	}
	record := CopyRecord{Session: held.Session}
	if held.Unconfirmed != nil {
		end := held.CopyEnd
		end.ForwardUnconfirmed = *held.Unconfirmed
		record.End = &end
	}
	return record, nil
}

// KeptCopyEndedSQL is whether the attempt in row waits for a holder of its role although its copy ended and reached nobody,
// since the end came before the attempt had the copy's envelope.
func KeptCopyEndedSQL(row string) string {
	return `(` + row + `.state = 'queued' and ` + row + `.session_id is null and ` + row + `.reply_id is null and exists (
		select 1 from comment_deliveries sibling
		where sibling.comment_id = ` + row + `.comment_id and sibling.target = ` + row + `.target
		  and sibling.send_ended_envelopes -> ` + row + `.envelope_id ? 'forward_unconfirmed'
		  and not sibling.send_ended_envelopes -> ` + row + `.envelope_id ? 'session_id'))`
}

// CopyFailures is the error of each attempt that a copy's end fails.
type CopyFailures struct {
	// ByListener and ByRoleService are for an attempt that waits for a holder of the role, by who kept its copy.
	ByListener, ByRoleService string
	// FromRoleService is whether the role service ended the copy. It kept each attempt then that does not say who did.
	FromRoleService bool
	// Sent is for an attempt that was sent to a session, and empty where the end leaves such an attempt as it is.
	Sent string
}

// FailedCopy is an attempt that failed with the copy that carried it.
type FailedCopy struct {
	Attempt model.CommentDelivery
	// Sent is whether the listener had passed the copy on to a session.
	Sent bool
}

// FailKeptCopy fails each attempt that the copy carried and that has no reply. An attempt whose own last error says that
// an earlier try can have reached a session (rolesend.SaysPossiblyDelivered) keeps that as its error. A forward that
// arrives after all still finds the attempt (DeliverKeptCopy). The caller holds the locks that RecordKeptEnd takes (LockRole).
func FailKeptCopy(ctx context.Context, tx pgx.Tx, copied KeptCopy, with CopyFailures) ([]FailedCopy, error) {
	rows, err := tx.Query(ctx, `
		update comment_deliveries d
		set state = 'failed', `+model.KeptExpiryMoveSQL+`,
		    error = case when `+rolesend.SaysPossiblyDeliveredSQL("d.send_last_error")+` then d.send_last_error when d.state = 'sent' then $4
		      when d.deferred_by = '`+model.DeferredByRoleService+`' or d.deferred_by is null and $5 then $6 else $7 end
		from comment_deliveries was
		where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3 and d.reply_id is null
		  and (d.state = 'sent' and $4 <> '' or d.state = 'queued' and d.session_id is null)
		  and was.comment_id = d.comment_id and was.target = d.target and was.attempt = d.attempt
		returning `+ColumnsOf("d")+`, was.state = 'sent'`,
		copied.PostID, copied.target(), copied.EnvelopeID, with.Sent, with.FromRoleService, with.ByRoleService, with.ByListener)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (failed FailedCopy, err error) {
		failed.Attempt, err = Scan(row, &failed.Sent)
		return failed, err
	})
}

// DeliverKeptCopy gives the copy's attempts without a reply to session, which has the message: one that waits for a holder of
// the role, and one that the copy's end failed. The caller holds the locks that RecordKeptForward takes (LockRole).
func DeliverKeptCopy(ctx context.Context, tx pgx.Tx, copied KeptCopy, session string) ([]model.CommentDelivery, error) {
	rows, err := tx.Query(ctx, `
		update comment_deliveries
		set state = 'sent', session_id = $4, envelope_id = $3, error = null, kept_expiry_envelope_id = null
		where comment_id = $1 and target = $2 and (session_id is null or state = 'failed') and reply_id is null
		  and `+model.KeptForwardSettlesSQL("$3")+`
		returning `+Columns, copied.PostID, copied.target(), copied.EnvelopeID, session)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) { return Scan(row) })
}
