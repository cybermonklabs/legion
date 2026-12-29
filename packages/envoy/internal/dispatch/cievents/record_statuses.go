package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const headStatuses = `select ` + statusColumns + ` from ci_commit_statuses
	where lower(repo) = lower($1) and head_sha = $2 order by context`

const laneGapRule = `select ci_lane_gap_to(),
	exists (select 1 from pull_request_heads where lower(repo) = lower($1) and head_sha = $2 and state = 'open'),
	exists (select 1 from ci_workflow_runs where lower(repo) = lower($1) and head_sha = $2 and event = 'merge_group'
		and first_stored_at > now() - interval '30 days')`

func (h *Head) readStatuses(ctx context.Context, q store.Queryer, repo, sha string, newest *position, cutoff time.Time, lane bool) error {
	rows, err := collect(ctx, q, headStatuses, func(r *statusRow) []any { return r.scanTargets() }, repo, sha)
	if err != nil || len(rows) == 0 {
		return err
	}
	var gapTo *time.Time
	var open, mergeGroup bool
	if err := q.QueryRow(ctx, laneGapRule, repo, sha).Scan(&gapTo, &open, &mergeGroup); err != nil {
		return err
	}
	ruled := open || mergeGroup
	for i := range rows {
		r := &rows[i]
		h.Known = true
		newest.see(r.StreamEpoch, r.StreamSeq)
		if r.BodyOmitted {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapBodyOmitted, FromStatus: true})
		} else if r.State != nil {
			h.Statuses = append(h.Statuses, r.status(r.Context))
		}
		if ruled && gapTo != nil && r.knownAt().Before(*gapTo) {
			h.Missing = append(h.Missing, Gap{Name: r.Context, Reason: GapStatusBeforeLaneGap, FromStatus: true})
		}
		if lane && !madeAfter(r.CreatedAt, cutoff) {
			h.laneHolds = append(h.laneHolds, Gap{Name: r.Context, Reason: GapBeforeActivation, FromStatus: true})
		}
	}
	return nil
}

func (r *statusRow) knownAt() time.Time {
	proved := r.KnownAt != nil && sameInstant(r.KnownStatusCreatedAt, r.CreatedAt) && sameStatusID(r.KnownStatusID, r.StatusID)
	switch {
	case proved && (r.CreatedAt == nil || r.KnownAt.After(*r.CreatedAt)):
		return *r.KnownAt
	case r.CreatedAt != nil:
		return *r.CreatedAt
	case proved:
		return *r.KnownAt
	}
	return time.Time{}
}
