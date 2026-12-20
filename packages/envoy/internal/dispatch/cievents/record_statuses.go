package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// headStatuses reads each context's row at the head (ci_commit_statuses_context).
const headStatuses = `select ` + statusColumns + ` from ci_commit_statuses
	where lower(repo) = lower($1) and head_sha = $2 order by context`

// headStatusesByCreator reads each known creator's current newest status of each context at the
// head (ci_commit_status_by_creator_key): a row a cut status list read marked unknown is not current
// (headUnknownStatusCreators).
const headStatusesByCreator = `select context, creator_id, creator_login, coalesce(status_id, 0), state, created_at, target_url,
	description from ci_commit_status_by_creator where lower(repo) = lower($1) and head_sha = $2 and unknown_since is null
	order by context, creator_id`

// headUnknownStatusCreators reads each known creator of each context at the head whose row a cut
// status list read marked unknown (statuses.go markCreators).
const headUnknownStatusCreators = `select context, creator_id, creator_login from ci_commit_status_by_creator
	where lower(repo) = lower($1) and head_sha = $2 and unknown_since is not null order by context, creator_id`

// laneGapRule reads what D5's rule for a status older than a lane gap needs of a head: the greatest
// gap_to of every recorded lane gap, whatever its epoch (null with none), and whether the head is an
// open pull request's current head (pull_request_heads_repo_head) or a merge-group head, one where a
// workflow_run of event merge_group was stored in the last 30 days (ci_workflow_runs_head; need 9's).
const laneGapRule = `select (select max(gap_to) from ci_event_gaps),
	exists (select 1 from pull_request_heads where lower(repo) = lower($1) and head_sha = $2 and state = 'open')
	or exists (select 1 from ci_workflow_runs where lower(repo) = lower($1) and head_sha = $2 and event = 'merge_group'
		and first_stored_at > now() - interval '30 days')`

// readStatuses reads the head's statuses, each context's newest, each known creator's current one,
// and the creators a cut status list read marked unknown, and adds their gaps (Read): a context
// stored from a marker with no later status of it (GapBodyOmitted), and, at an open pull request's
// current head or a merge-group head, a context last stored before the greatest gap_to of the
// recorded lane gaps (GapStatusBeforeLaneGap). Each gap names its context.
func (h *Head) readStatuses(ctx context.Context, q store.Queryer, repo, sha string, newest *position) error {
	rows, err := collect(ctx, q, headStatuses, func(r *statusRow) []any { return r.scanTargets() }, repo, sha)
	if err != nil || len(rows) == 0 {
		return err
	}
	var gapTo *time.Time
	var ruled bool
	if err := q.QueryRow(ctx, laneGapRule, repo, sha).Scan(&gapTo, &ruled); err != nil {
		return err
	}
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
	}
	byCreator, err := collect(ctx, q, headStatusesByCreator, func(s *cievidence.Status) []any {
		return []any{&s.Context, &s.CreatorID, &s.CreatorLogin, &s.ID, &s.State, &s.CreatedAt, &s.TargetURL, &s.Description}
	}, repo, sha)
	if err != nil {
		return err
	}
	for i := range byCreator {
		byCreator[i].CreatedAt = byCreator[i].CreatedAt.UTC()
	}
	h.StatusesByCreator = byCreator
	h.UnknownStatusCreators, err = collect(ctx, q, headUnknownStatusCreators, func(u *UnknownStatusCreator) []any {
		return []any{&u.Context, &u.CreatorID, &u.CreatorLogin}
	}, repo, sha)
	return err
}
