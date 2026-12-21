package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// headStatuses reads each context's row at the head (ci_commit_statuses_context).
const headStatuses = `select ` + statusColumns + ` from ci_commit_statuses
	where lower(repo) = lower($1) and head_sha = $2 order by context`

// laneGapRule reads what D5's rule for a status older than a lane gap and spec v23's rule for a
// status older than the lane's start need of a head: the greatest gap_to of every recorded lane gap,
// whatever its epoch (null with none); the lane's first start (null before it); whether the head is
// an open pull request's current head (pull_request_heads_repo_head); and whether it is a
// merge-group head, one where a workflow_run of event merge_group was stored in the last 30 days
// (ci_workflow_runs_head; need 9's).
const laneGapRule = `select (select max(gap_to) from ci_event_gaps), (select min(started_at) from ci_lane_start),
	exists (select 1 from pull_request_heads where lower(repo) = lower($1) and head_sha = $2 and state = 'open'),
	exists (select 1 from ci_workflow_runs where lower(repo) = lower($1) and head_sha = $2 and event = 'merge_group'
		and first_stored_at > now() - interval '30 days')`

// readStatuses reads the head's statuses, each context's newest, and adds their gaps (Read): a
// context stored from a marker with no later status of it (GapBodyOmitted); at an open pull
// request's current head or a merge-group head, a context last stored before the greatest gap_to
// of the recorded lane gaps (GapStatusBeforeLaneGap); and, at a merge-group head, a context whose
// newest stored status GitHub created before the lane's first start, or that holds no creation
// time (GapStatusBeforeLaneStart). A staging commit of the merge bot is no merge-group head. Each
// gap names its context.
func (h *Head) readStatuses(ctx context.Context, q store.Queryer, repo, sha string, newest *position) error {
	rows, err := collect(ctx, q, headStatuses, func(r *statusRow) []any { return r.scanTargets() }, repo, sha)
	if err != nil || len(rows) == 0 {
		return err
	}
	var gapTo, started *time.Time
	var open, mergeGroup bool
	if err := q.QueryRow(ctx, laneGapRule, repo, sha).Scan(&gapTo, &started, &open, &mergeGroup); err != nil {
		return err
	}
	ruled := open || mergeGroup
	for i := range rows {
		r := &rows[i]
		h.Known = true
		newest.see(r.StreamEpoch, r.StreamSeq)
		if r.State != nil {
			h.Statuses = append(h.Statuses, r.status(r.Context))
		}
		if r.BodyOmitted {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapBodyOmitted})
		}
		if ruled && gapTo != nil && r.LastMessageAt.Before(*gapTo) {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapStatusBeforeLaneGap})
		}
		if mergeGroup && started != nil && r.State != nil && (r.CreatedAt == nil || r.CreatedAt.Before(*started)) {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapStatusBeforeLaneStart})
		}
	}
	return nil
}
