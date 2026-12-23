package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { engineCheckStateHooks = append(engineCheckStateHooks, prepareWorkRoundOutcomes) }

func prepareWorkRoundOutcomes(_ context.Context, c *checkStatesSettler, _ string, computed *checkStatesComputed) (engineCheckStateCommit, error) {
	type subject struct{ repo, head string }
	outcomes := make(map[subject]string)
	for _, head := range computed.heads {
		var considered int
		result := "pass"
		for _, check := range head.states {
			if check.isCI {
				continue
			}
			considered++
			if check.state == model.PassStandsYes {
				continue
			}
			if check.state == model.PassStandsNo && !noResultYet(check) {
				result = "fail"
				break
			}
			result = "unknown"
		}
		if considered != 0 {
			outcomes[subject{head.repo, head.head}] = result
		}
	}
	if len(outcomes) == 0 {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx, issue engineIssue) ([]model.Event, error) {
		if issue.Mode != "a1" {
			return nil, nil
		}
		rows, err := tx.Query(ctx, `select r.report_id::text, r.payload from work_reports r
			join work_session_requests w on w.request_id=r.session_request_id
			where r.issue_key=$1 and r.state='credited' and r.payload->'evidence'->>'end_commit' is not null
			and w.run_epoch=$2 and w.mode_epoch=$3 order by r.payload->>'recorded_at',r.report_id`, issue.Key, issue.RunEpoch, issue.ModeEpoch)
		if err != nil {
			return nil, err
		}
		entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
			ID     string
			Report engineevent.EngineWorkReport
		}])
		if err != nil {
			return nil, err
		}
		var saved []model.Event
		for _, entry := range entries {
			if entry.Report.Evidence.EndCommit == nil {
				continue
			}
			outcome := ""
			for _, pr := range entry.Report.Evidence.PullRequests {
				val := outcomes[subject{pr.Repo, *entry.Report.Evidence.EndCommit}]
				switch {
				case val == "fail":
					outcome = "fail"
				case val == "unknown" && outcome != "fail":
					outcome = "unknown"
				case val == "pass" && outcome == "":
					outcome = "pass"
				}
			}
			if outcome == "" {
				continue
			}
			write, err := tx.Exec(ctx, `insert into work_check_round_outcomes(issue_key, report_id, outcome) values ($1,$2,$3)
				on conflict(issue_key,report_id) do update set outcome=excluded.outcome where work_check_round_outcomes.outcome<>excluded.outcome`, issue.Key, entry.ID, outcome)
			if err != nil {
				return nil, err
			}
			if write.RowsAffected() == 0 {
				continue
			}
			payload := engineevent.WorkRoundOutcomeEngine{}.Payload
			payload.WorkRound, payload.Outcome = entry.Report.WorkRound, outcome
			row, err := events.EngineWorkEvent(issueOwner(issue.Key).event(engineevent.EngineEventWorkRoundOutcome, model.CheckStatesActor, payload), issue.RunEpoch, issue.Mode, issue.ModeEpoch)
			if err != nil {
				return nil, err
			}
			stored, err := c.events.Append(ctx, tx, row)
			if err != nil {
				return nil, err
			}
			saved = append(saved, stored)
		}
		return saved, nil
	}, nil
}
