package workflowstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReportKey is the request key of a report, with the digest of the request that claimed it.
type ReportKey struct {
	Owner, Key, Digest string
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

// KeepReportReceipt keeps the reply to a report that Dispatch took. The caller holds the claim of the key.
func KeepReportReceipt(ctx context.Context, tx pgx.Tx, key ReportKey, submission []byte, session, receipt string, reply []byte) error {
	if _, err := tx.Exec(ctx, `
		insert into workflow_run_report_answers
			(key_owner, request_key, request_digest, submission_digest, submitter_session, receipt_id, original_reply)
		values ($1, $2, $3, $4, $5, $6, $7)
	`, key.Owner, key.Key, key.Digest, submission, session, receipt, reply); err != nil {
		return fmt.Errorf("keep the accepted report answer: %w", err)
	}
	return nil
}

// KeepReportRefusal keeps the refusal of a report. The caller holds the claim of the key.
func KeepReportRefusal(ctx context.Context, tx pgx.Tx, key ReportKey, submission []byte, start ReportedStart, refusal ReportRefusal) error {
	if _, err := tx.Exec(ctx, `
		insert into workflow_run_report_answers
			(key_owner, request_key, request_digest, submission_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`, key.Owner, key.Key, key.Digest, submission, start.Issue, start.Run, start.Launch, start.Session, refusal.Status, refusal.Code, refusal.Reason); err != nil {
		return fmt.Errorf("keep the refused report answer: %w", err)
	}
	return nil
}

// ReadReportAnswer reads the answer that Dispatch keeps for a report key. It answers pgx.ErrNoRows for a
// key with none, and for one whose report the reader may not see.
func ReadReportAnswer(ctx context.Context, q store.Queryer, owner, key string) (ReportAnswer, error) {
	var answer ReportAnswer
	var status *int
	var code, reason, receipt *string
	err := q.QueryRow(ctx, `
		select coalesce(a.issue_key, r.issue_key), coalesce(a.run_id, r.run_id)::text, coalesce(a.launch, r.launch),
			a.submitter_session, a.request_digest, a.submission_digest, a.status, a.code, a.reason, a.receipt_id::text, a.original_reply
		from workflow_run_report_answers a left join workflow_run_reports r on r.id = a.receipt_id
		where a.key_owner = $1 and a.request_key = $2 and (a.receipt_id is null or r.id is not null)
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

// UndecidedReport is what Dispatch remembers of a report that it could not decide yet. Submission is the
// digest that an answer keeps too (ReportAnswer).
type UndecidedReport struct {
	ReportedStart
	Submission []byte
}

// ReadUndecidedReport reads the undecided report of a key. It answers pgx.ErrNoRows for a key with none.
func ReadUndecidedReport(ctx context.Context, q store.Queryer, owner, key string) (UndecidedReport, error) {
	var report UndecidedReport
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
