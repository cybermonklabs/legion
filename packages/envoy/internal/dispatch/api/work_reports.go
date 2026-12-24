package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

const (
	reportCredited = "credited"
	reportHeld     = "held"
	reportLate     = "late"
)

func validAttemptFields(holder issueRoleHolderSetEntry) error {
	if holder.RequestID == nil && holder.Attempt == nil && holder.State == nil {
		return nil
	}
	fields, err := json.Marshal(struct {
		RequestID *string `json:"request_id"`
		Attempt   *string `json:"attempt"`
		State     *string `json:"state"`
	}{holder.RequestID, holder.Attempt, holder.State})
	if err != nil {
		return err
	}
	validate, err := engineevent.Validator("EngineAttemptFields")
	if err != nil {
		return err
	}
	return validate(fields)
}

func reportFieldsOf(input createHandoffV2Input) (*engineevent.EngineReportFields, error) {
	if input.SessionRequestID == nil && input.Attempt == nil && input.Outcome == nil && input.Evidence == nil {
		return nil, nil
	}
	fields, err := json.Marshal(struct {
		SessionRequestID *string          `json:"session_request_id"`
		Attempt          *string          `json:"attempt"`
		Outcome          *string          `json:"outcome"`
		Evidence         *json.RawMessage `json:"evidence"`
	}{input.SessionRequestID, input.Attempt, input.Outcome, input.Evidence})
	if err != nil {
		return nil, err
	}
	validate, err := engineevent.Validator("EngineReportFields")
	if err != nil {
		return nil, err
	}
	if err := validate(fields); err != nil {
		return nil, errorf(apicode.HandoffInput, "an A2 report names session_request_id, attempt, outcome and evidence: %v", err)
	}
	var report engineevent.EngineReportFields
	return &report, json.Unmarshal(fields, &report)
}

func (s *server) creditReport(ctx context.Context, tx pgx.Tx, key, handoffID string, author model.Actor, report engineevent.EngineReportFields) (string, *string, []model.Event, error) {
	if !author.Proven {
		return reportLate, nil, nil, nil
	}
	issue, err := workrecord.ReadIssue(ctx, tx, key)
	if err != nil {
		return "", nil, nil, err
	}
	var open bool
	var state *string
	err = tx.QueryRow(ctx, `select a.action_id is not null and not exists (`+creditedReportOf+`), h.state
		from (select $2::text as request) r
		join issues i on i.key = $1
		join projects p on p.key = i.project_key
		left join work_actions a on a.issue_key = $1 and a.action_id::text = r.request and a.kind = 'session_request'
			and a.run_epoch = $5 and a.mode_epoch = $6
		left join issue_role_session_holders h on h.issue_key = $1 and h.request_id::text = r.request
			and h.attempt = $3 and h.session = $4 and `+roleHolderEligibleSQL,
		key, report.SessionRequestID, report.Attempt, sessionOf(author), issue.RunEpoch, issue.ModeEpoch).Scan(&open, &state)
	if err != nil {
		return "", nil, nil, err
	}
	switch {
	case issue.Mode != workrecord.ModeA2 || !open || state == nil:
		return reportLate, nil, nil, nil
	case *state == "wanted" || *state == "starting":
		return reportHeld, nil, nil, nil
	case *state != "running":
		return reportLate, nil, nil, nil
	}
	id, event, err := workrecord.OpenObligation(ctx, tx, s.deps.Events, issue, workrecord.ObligationReport, workrecord.SourceHandoff, handoffID)
	if err != nil || event == nil {
		return reportCredited, &id, nil, err
	}
	return reportCredited, &id, []model.Event{*event}, nil
}

func (s *server) creditHeldReports(ctx context.Context, tx pgx.Tx, key string, holders []issueRoleHolderSetRecord) ([]model.Event, error) {
	var credited []model.Event
	for _, holder := range holders {
		if holder.RequestID == nil || holder.State == nil || *holder.State != "running" {
			continue
		}
		var handoffID string
		var report engineevent.EngineReportFields
		var author model.Actor
		err := tx.QueryRow(ctx, `select h.id::text, h.session_request_id::text, h.attempt, h.outcome, h.author
			from handoffs h
			where h.issue_key = $1 and h.session_request_id::text = $2 and h.attempt = $3 and h.author->>'id' = $4
			  and not exists (select 1 from work_obligations o where o.issue_key = h.issue_key
				and o.source_kind = 'handoff' and o.source_id = h.id::text)
			order by h.created_at, h.id limit 1`, key, *holder.RequestID, *holder.Attempt, holder.Session).
			Scan(&handoffID, &report.SessionRequestID, &report.Attempt, &report.Outcome, &author)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		_, _, events, err := s.creditReport(ctx, tx, key, handoffID, author, report)
		if err != nil {
			return nil, err
		}
		credited = append(credited, events...)
	}
	return credited, nil
}
