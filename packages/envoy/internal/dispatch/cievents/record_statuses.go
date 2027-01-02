package cievents

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const askedIsOpen = `exists (select 1 from (
			select state from pull_request_heads
			where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) head
			where head.state = 'open')`

const statusesOfHead = `select ` + statusColumns + ` from ci_commit_statuses
		where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0`

const headStatuses = `with status as materialized (
		select asked.place, status.* from ` + eachAsked + ` cross join lateral (
			` + statusesOfHead + `) status),
	pull as materialized (
		select asked.place, ` + askedIsOpen + ` as open from ` + eachAsked + ` where asked.place in (select place from status))
	select status.*, ci_status_proved_at(status.newer_at, status.status_read_at, pull.open)
	from status join pull on pull.place = status.place
	order by status.place, status.context`

type provedStatus struct {
	statusRow
	provedAt *time.Time
}

func (r *provedStatus) scanTargets() []any { return append(r.statusRow.scanTargets(), &r.provedAt) }

const laneGapRules = `select (select max(gap_to) from ci_event_gaps),
		` + askedIsOpen + `,
		exists (select 1 from (
			select event, first_stored_at from ci_workflow_runs
			where lower(repo) = lower(asked.repo) and head_sha = asked.sha offset 0) run
			where run.event = 'merge_group' and run.first_stored_at > now() - interval '30 days')
	from ` + eachAsked + ` where asked.place = any($3::bigint[]) order by asked.place`

type laneGapRule struct {
	gapTo            *time.Time
	open, mergeGroup bool
}

func (r *laneGapRule) scanTargets() []any { return []any{&r.gapTo, &r.open, &r.mergeGroup} }

func readStatuses(ctx context.Context, q store.Queryer, asked askedHeads, records []headRecord) error {
	rows, err := q.Query(ctx, headStatuses, asked.repos, asked.shas)
	statuses, err := byHead(rows, err, asked, (*provedStatus).scanTargets)
	if err != nil {
		return err
	}
	var places []int64
	for i := range statuses {
		if len(statuses[i]) > 0 {
			places = append(places, int64(i+1))
		}
	}
	if len(places) == 0 {
		return nil
	}
	rules, err := collect(ctx, q, laneGapRules, (*laneGapRule).scanTargets, asked.repos, asked.shas, places)
	if err != nil {
		return err
	}
	for i, place := range places {
		records[place-1].addStatuses(statuses[place-1], rules[i])
	}
	return nil
}

func (r *headRecord) addStatuses(statuses []provedStatus, rule laneGapRule) {
	r.StatusOnly = !r.Known && len(statuses) > 0
	for i := range statuses {
		status := &statuses[i]
		r.Known = true
		r.anyRead = r.anyRead || status.ReadAt != nil
		r.newest.see(status.StreamEpoch, status.StreamSeq)
		if status.BodyOmitted {
			r.Missing = append(r.Missing, Gap{Name: status.Context, Reason: GapBodyOmitted, FromStatus: true})
		} else if status.State != nil {
			r.Statuses = append(r.Statuses, status.status(status.Context))
		}
		unproved := rule.gapTo != nil && status.State != nil && (status.provedAt == nil || status.provedAt.Before(*rule.gapTo))
		if (rule.open || rule.mergeGroup) && unproved {
			r.Missing = append(r.Missing, Gap{Name: status.Context, Reason: GapStatusBeforeLaneGap, FromStatus: true})
		}
		if r.ruled && !madeAfter(status.CreatedAt, r.cutoff) {
			r.laneHolds = append(r.laneHolds, Gap{Name: status.Context, Reason: GapBeforeActivation, FromStatus: true})
		}
	}
}
