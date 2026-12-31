package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const statusesOfHead = `select ` + statusColumns + ` from ci_commit_statuses
		where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0`

const headStatuses = `select asked.place, status.* from ` + eachAsked + ` cross join lateral (
		` + statusesOfHead + `) status
	order by asked.place, status.context`

const laneGapRules = `select (select ci_lane_gap_to()),
		exists (select 1 from (
			select state from pull_request_heads
			where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) head
			where head.state = 'open'),
		exists (select 1 from (
			select event, first_stored_at from ci_workflow_runs
			where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) run
			where run.event = 'merge_group' and run.first_stored_at > now() - interval '30 days')
	from ` + eachAsked + ` order by asked.place`

type laneGapRule struct {
	gapTo            *time.Time
	open, mergeGroup bool
}

func (r *laneGapRule) scanTargets() []any { return []any{&r.gapTo, &r.open, &r.mergeGroup} }

func readStatuses(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	rows, err := q.Query(ctx, headStatuses, asked.repos, asked.shas)
	statuses, err := byHead(rows, err, asked, (*statusRow).scanTargets)
	if err != nil {
		return err
	}
	held := 0
	for i := range statuses {
		held += len(statuses[i])
	}
	if held == 0 {
		return nil
	}
	rules, err := collect(ctx, q, laneGapRules, (*laneGapRule).scanTargets, asked.repos, asked.shas)
	if err != nil {
		return err
	}
	for i := range records {
		records[i].addStatuses(statuses[i], rules[i])
	}
	return nil
}

func (r *headRecord) addStatuses(statuses []statusRow, rule laneGapRule) {
	r.StatusOnly = !r.Known && len(statuses) > 0
	for i := range statuses {
		status := &statuses[i]
		r.Known = true
		r.newest.see(status.StreamEpoch, status.StreamSeq)
		if status.BodyOmitted {
			r.Missing = append(r.Missing, Gap{Name: status.Context, Reason: GapBodyOmitted, FromStatus: true})
		} else if status.State != nil {
			r.Statuses = append(r.Statuses, status.status(status.Context))
		}
		if (rule.open || rule.mergeGroup) && rule.gapTo != nil && status.knownAt().Before(*rule.gapTo) {
			r.Missing = append(r.Missing, Gap{Name: status.Context, Reason: GapStatusBeforeLaneGap, FromStatus: true})
		}
		if r.ruled && !madeAfter(status.CreatedAt, r.cutoff) {
			r.laneHolds = append(r.laneHolds, Gap{Name: status.Context, Reason: GapBeforeActivation, FromStatus: true})
		}
	}
}

// knownAt is the latest instant at which the record knows that the held status was GitHub's: the
// start of a read that confirmed it, on Dispatch's clock, or its GitHub creation time less
// mergewindow.GitHubClockSkew. known_at holds the read's start only where it is after the creation
// time; otherwise it holds the creation time itself (statuses.go, incomingStatus.onto). The lane
// gap's end is on Dispatch's clock, and GitHub's clock can run ahead of it, so a status GitHub
// created just before the gap's end could otherwise read as made after it while a newer status was
// lost in the gap. ci_status_known_at computes the same in SQL for the window validator.
func (r *statusRow) knownAt() time.Time {
	proved := r.KnownAt != nil && sameInstant(r.KnownStatusCreatedAt, r.CreatedAt) && sameStatusID(r.KnownStatusID, r.StatusID)
	switch {
	case proved && (r.CreatedAt == nil || r.KnownAt.After(*r.CreatedAt)):
		return *r.KnownAt
	case r.CreatedAt != nil:
		return r.CreatedAt.Add(-mergewindow.GitHubClockSkew)
	}
	return time.Time{}
}
