package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReportKey is the claim of a request key that a report holds while Dispatch decides it.
type ReportKey struct {
	Owner, Key string
	Attempt    int
	CreatedAt  time.Time
}

// ReportedStart is the start that a report names, and the session that sent the report.
type ReportedStart struct {
	Issue, Run string
	Launch     int64
	Session    string
}

// ReportRefusal is the answer to a report that Dispatch refused.
type ReportRefusal struct {
	Status       int
	Code, Reason string
}

// ReportAnswer is what Dispatch keeps for the repeat of a report, past the life of its request key: a
// refusal, or else a receipt with the reply that its sender got. The start of a receipt is that of its
// report. Reply is empty for a receipt older than the replies that Dispatch keeps. Digest is that of the
// whole request. Submission is that of the request without saved_at, and is empty for an answer that an
// older build kept.
type ReportAnswer struct {
	ReportedStart
	Digest     string
	Submission []byte
	Refusal    *ReportRefusal
	Receipt    string
	Reply      []byte
}

// KeepReportReceipt keeps the reply to a report that Dispatch took. kept is false when the claim of the
// key no longer stands. The caller holds the lock of the claim.
func KeepReportReceipt(ctx context.Context, tx pgx.Tx, key ReportKey, submission []byte, session, receipt string, reply []byte) (kept bool, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			insert into workflow_run_report_answers
				(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
			select login, idempotency_key, request_digest, $5, $6, $7, $8
			from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		`, key.Owner, key.Key, key.Attempt, key.CreatedAt, session, receipt, reply, submission)
		kept = tag.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, fmt.Errorf("keep the accepted report answer: %w", err)
	}
	return kept, nil
}

// KeepReportRefusal keeps the refusal of a report. kept is false when the claim of the key no longer
// stands. It locks the claim first, so no other request takes the key before this one commits.
func KeepReportRefusal(ctx context.Context, tx pgx.Tx, key ReportKey, submission []byte, start ReportedStart, refusal ReportRefusal) (kept bool, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		held, err := store.ExecLockWaitTag(ctx, tx, `
			select request_digest from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
			for update
		`, key.Owner, key.Key, key.Attempt, key.CreatedAt)
		if err != nil {
			return fmt.Errorf("lock the refused report's request key: %w", err)
		}
		if held.RowsAffected() != 1 {
			return nil
		}
		tag, err := tx.Exec(ctx, `
			insert into workflow_run_report_answers
				(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest)
			select login, idempotency_key, request_digest, $5, $6, $7, $8, $9, $10, $11, $12
			from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		`, key.Owner, key.Key, key.Attempt, key.CreatedAt, start.Issue, start.Run, start.Launch, start.Session, refusal.Status, refusal.Code, refusal.Reason, submission)
		if err != nil {
			return fmt.Errorf("keep the refused report answer: %w", err)
		}
		kept = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return kept, nil
}

// ReadReportAnswer reads the answer that Dispatch keeps for a report key, and answers pgx.ErrNoRows for
// a key with none.
func ReadReportAnswer(ctx context.Context, q store.Queryer, owner, key string) (ReportAnswer, error) {
	var answer ReportAnswer
	var status *int
	var code, reason, receipt *string
	err := q.QueryRow(ctx, `
		select coalesce(a.issue_key, r.issue_key), coalesce(a.run_id, r.run_id)::text, coalesce(a.launch, r.launch),
			a.submitter_session, a.request_digest, a.submission_digest, a.status, a.code, a.reason, a.receipt_id::text, a.original_reply
		from workflow_run_report_answers a left join workflow_run_reports r on r.id = a.receipt_id
		where a.key_owner = $1 and a.request_key = $2
	`, owner, key).Scan(&answer.Issue, &answer.Run, &answer.Launch, &answer.Session, &answer.Digest, &answer.Submission, &status, &code, &reason, &receipt, &answer.Reply)
	if err != nil {
		return ReportAnswer{}, err
	}
	if receipt != nil {
		answer.Receipt = *receipt
		return answer, nil
	}
	if status == nil || code == nil || reason == nil {
		return ReportAnswer{}, errors.New("the kept report answer is neither a refusal nor a receipt")
	}
	answer.Refusal = &ReportRefusal{Status: *status, Code: *code, Reason: *reason}
	return answer, nil
}

// KeepsReportAnswer says whether Dispatch keeps an answer for a report key.
func KeepsReportAnswer(ctx context.Context, q store.Queryer, owner, key string) (kept bool, err error) {
	err = q.QueryRow(ctx, `select exists (select from workflow_run_report_answers where key_owner = $1 and request_key = $2)`, owner, key).Scan(&kept)
	return kept, err
}

// ReadUndecidedReport reads what Dispatch remembers of a report that it could not decide yet: its start, its
// session and its submission, with no refusal and no receipt. It answers pgx.ErrNoRows for a key with none.
func ReadUndecidedReport(ctx context.Context, q store.Queryer, owner, key string) (ReportAnswer, error) {
	var report ReportAnswer
	err := q.QueryRow(ctx, `
		select issue_key, run_id::text, launch, submitter_session, submission_digest
		from workflow_run_report_notices where key_owner = $1 and request_key = $2 and pending
	`, owner, key).Scan(&report.Issue, &report.Run, &report.Launch, &report.Session, &report.Submission)
	return report, err
}

// OriginalReportReply reads the first reply to the report of a receipt: the one that accepted it, where
// one did. It answers pgx.ErrNoRows for a receipt with no kept answer.
func OriginalReportReply(ctx context.Context, q store.Queryer, receipt string) ([]byte, error) {
	var reply []byte
	err := q.QueryRow(ctx, `
		select original_reply from workflow_run_report_answers
		where receipt_id = $1
		order by (convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted') desc nulls last
		limit 1
	`, receipt).Scan(&reply)
	return reply, err
}
