package cievents

import "time"

const headStatuses = `select jsonb_build_array(` + statusColumns + `) as facts, context from ci_commit_statuses
	where lower(repo) = ci_head.repo and head_sha = ci_head.sha`

const laneGapRule = `select jsonb_build_array((select max(gap_to) from ci_event_gaps),
	exists (select 1 from pull_request_heads where lower(repo) = ci_head.repo and head_sha = ci_head.sha and state = 'open'),
	exists (select 1 from ci_workflow_runs where lower(repo) = ci_head.repo and head_sha = ci_head.sha and event = 'merge_group'
		and first_stored_at > statement_timestamp() - interval '30 days'))`

func (h *Head) assembleStatuses(rows []statusRow, gapTo *time.Time, ruled bool, newest *position, cutoff time.Time, lane bool) {
	for i := range rows {
		r := &rows[i]
		h.Known = true
		newest.see(r.StreamEpoch, r.StreamSeq)
		if r.BodyOmitted {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapBodyOmitted, FromStatus: true})
		} else if r.State != nil {
			h.Statuses = append(h.Statuses, r.status(r.Context))
		}
		if ruled && gapTo != nil && r.LastMessageAt.Before(*gapTo) {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapStatusBeforeLaneGap, FromStatus: true})
		}
		if lane && !madeAfter(r.CreatedAt, cutoff) {
			h.laneHolds = append(h.laneHolds, Gap{Name: r.Context, Reason: GapBeforeActivation, FromStatus: true})
		}
	}
}
