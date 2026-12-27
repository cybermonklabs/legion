package deliverystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var recordWatchExpiry = store.NewStatement("delivery.recordWatchExpiry", `
	update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
	where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open'
	  and (ci_record_expires_at is null or ci_record_expires_at > $5::timestamptz)
	  and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)`, store.Write)
var recordTipCreateGap = store.NewStatement("delivery.recordTipCreateGap", `
	insert into merge_window_event_gaps (repo, reason, recorded_at)
	select null, $1, clock_timestamp() where exists (select from merge_window_event_positions)`, store.Write)

// RecordCIRecordWrite stores the record expiry and marks issues when its state requires another read.
func RecordCIRecordWrite(ctx context.Context, db any, debt CheckDebt, repo string, number int, sha string, created time.Time, maxAge time.Duration, owe bool) error {
	if debt == nil {
		return ErrCheckDebtNotConfigured
	}
	expires := pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	if maxAge > 0 {
		expires = pgtype.Timestamptz{Time: created.Add(maxAge), Valid: true}
	}
	if !owe {
		_, err := store.RunOn(db).ExecStatement(ctx, recordWatchExpiry, repo, number, sha, expires, created)
		return err
	}
	return Do(ctx, db, func(tx pgx.Tx) error {
		if _, err := recordWatchExpiry.Exec(ctx, tx, repo, number, sha, expires, created); err != nil {
			return err
		}
		return debt.RecordedPullRequest(ctx, tx, repo, number)
	})
}

// RecordTipCreateGap records a cold-start gap when an intake starts at the stream tip.
func RecordTipCreateGap(ctx context.Context, db any, reason string) error {
	_, err := store.RunOn(db).ExecStatement(ctx, recordTipCreateGap, reason)
	return err
}
