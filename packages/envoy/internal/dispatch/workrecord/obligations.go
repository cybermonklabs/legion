package workrecord

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func OpenObligation(ctx context.Context, tx pgx.Tx, obligation *engineevent.EngineWorkObligation) (bool, error) {
	var owed, deadline *time.Time
	for _, input := range []struct {
		value  string
		target **time.Time
	}{{obligation.OwedSince, &owed}, {obligation.Deadline, &deadline}} {
		if input.value != "" {
			parsed, err := time.Parse(time.RFC3339Nano, input.value)
			if err != nil {
				return false, err
			}
			*input.target = &parsed
		}
	}
	var storedOwed, storedDeadline time.Time
	err := tx.QueryRow(ctx, `
		with owed as (select coalesce($7::timestamptz, clock_timestamp()) as at)
		insert into work_obligations
		    (obligation_id, addressed_issue, kind, source_kind, source_id, subject_issue,
		     owed_since, deadline, state, record_revision)
		select $1::text::uuid, $2, $3, $4, $5, $6, owed.at,
		       coalesce($8::timestamptz, owed.at + interval '15 minutes'), 'open', $9
		from owed on conflict (addressed_issue, kind, source_id) do nothing
		returning obligation_id::text, owed_since, deadline
	`, uuid.NewString(), obligation.AddressedIssue, obligation.Kind, obligation.SourceKind, obligation.SourceID,
		obligation.SubjectIssue, owed, deadline, obligation.RecordRevision).Scan(&obligation.ObligationID, &storedOwed, &storedDeadline)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select obligation_id::text from work_obligations
			where addressed_issue = $1 and kind = $2 and source_id = $3`, obligation.AddressedIssue, obligation.Kind, obligation.SourceID).Scan(&obligation.ObligationID)
		return false, err
	}
	if err != nil {
		return false, err
	}
	obligation.OwedSince = storedOwed.UTC().Format(time.RFC3339Nano)
	obligation.Deadline = storedDeadline.UTC().Format(time.RFC3339Nano)
	return true, nil
}
