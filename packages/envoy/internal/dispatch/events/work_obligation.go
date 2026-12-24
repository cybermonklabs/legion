package events

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (b *Broker) OpenWorkObligation(ctx context.Context, tx pgx.Tx, actor model.Actor, obligation engineevent.EngineWorkObligation) (string, model.Event, error) {
	var owed, deadline *time.Time
	for _, input := range []struct {
		value  string
		target **time.Time
	}{{obligation.OwedSince, &owed}, {obligation.Deadline, &deadline}} {
		if input.value != "" {
			parsed, err := time.Parse(time.RFC3339Nano, input.value)
			if err != nil {
				return "", model.Event{}, err
			}
			*input.target = &parsed
		}
	}
	var id string
	var storedOwed, storedDeadline time.Time
	var epoch, modeEpoch int64
	var mode string
	err := tx.QueryRow(ctx, `
		with owed as (select coalesce($7::timestamptz, clock_timestamp()) as at),
		inserted as (
		    insert into work_obligations
		        (obligation_id, addressed_issue, kind, source_kind, source_id, subject_issue,
		         owed_since, deadline, state, record_revision)
		    select $1::text::uuid, $2, $3, $4, $5, $6, owed.at,
		           coalesce($8::timestamptz, owed.at + interval '15 minutes'), 'open', $9
		    from owed on conflict (addressed_issue, kind, source_id) do nothing
		    returning obligation_id::text, owed_since, deadline, addressed_issue
		)
		select o.obligation_id, o.owed_since, o.deadline, i.run_epoch, i.mode, i.mode_epoch
		from inserted o join issues i on i.key = o.addressed_issue
	`, uuid.NewString(), obligation.AddressedIssue, obligation.Kind, obligation.SourceKind, obligation.SourceID,
		obligation.SubjectIssue, owed, deadline, obligation.RecordRevision).Scan(&id, &storedOwed, &storedDeadline, &epoch, &mode, &modeEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select obligation_id::text from work_obligations
			where addressed_issue = $1 and kind = $2 and source_id = $3`, obligation.AddressedIssue, obligation.Kind, obligation.SourceID).Scan(&id)
		return id, model.Event{}, err
	}
	if err != nil {
		return "", model.Event{}, err
	}
	payload := engineevent.WorkObligationOpenedArchitect{}.Payload
	payload.ObligationID, payload.OwedSince, payload.Deadline = id, storedOwed.UTC().Format(time.RFC3339Nano), storedDeadline.UTC().Format(time.RFC3339Nano)
	payload.Kind, payload.SourceKind, payload.SourceID, payload.SubjectIssue = obligation.Kind, obligation.SourceKind, obligation.SourceID, obligation.SubjectIssue
	row, err := EngineWorkEvent(model.Event{IssueKey: &obligation.AddressedIssue,
		Type: engineevent.EngineEventWorkObligationOpened, Actor: actor.Recorded(), Payload: payload}, epoch, mode, modeEpoch)
	if err != nil {
		return "", model.Event{}, err
	}
	appended, err := b.Append(ctx, tx, row)
	return id, appended, err
}
