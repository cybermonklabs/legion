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
		obligation.SubjectIssue, owed, deadline, obligation.RecordRevision).Scan(&id, &storedOwed, &storedDeadline)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select obligation_id::text from work_obligations
			where addressed_issue = $1 and kind = $2 and source_id = $3`, obligation.AddressedIssue, obligation.Kind, obligation.SourceID).Scan(&id)
		return id, model.Event{}, err
	}
	if err != nil {
		return "", model.Event{}, err
	}
	var epoch, modeEpoch int64
	var mode string
	if err := tx.QueryRow(ctx, `select run_epoch, mode, mode_epoch from issues where key = $1`, obligation.AddressedIssue).Scan(&epoch, &mode, &modeEpoch); err != nil {
		return "", model.Event{}, err
	}
	architect := engineevent.WorkObligationOpenedArchitect{RunEpoch: epoch, Mode: mode, ModeEpoch: modeEpoch}
	architect.Payload.ObligationID = id
	architect.Payload.OwedSince = storedOwed.UTC().Format(time.RFC3339Nano)
	architect.Payload.Deadline = storedDeadline.UTC().Format(time.RFC3339Nano)
	architect.Payload.Kind = obligation.Kind
	architect.Payload.SourceKind = obligation.SourceKind
	architect.Payload.SourceID = obligation.SourceID
	architect.Payload.SubjectIssue = obligation.SubjectIssue

	engine := engineevent.WorkObligationOpenedEngine{RunEpoch: epoch, Mode: mode, ModeEpoch: modeEpoch}
	engine.Payload.ObligationID = id
	engine.Payload.OwedSince = architect.Payload.OwedSince
	engine.Payload.Deadline = architect.Payload.Deadline
	row := EngineWorkEvent(model.Event{IssueKey: &obligation.AddressedIssue,
		Type: engineevent.EngineEventWorkObligationOpened, Actor: actor.Recorded()}, architect, engine)
	appended, err := b.Append(ctx, tx, row)
	return id, appended, err
}
