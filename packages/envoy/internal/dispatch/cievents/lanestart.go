package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The lane's first start (INFRA-7179 spec v23, ruling 2's terms). A head the backfill may read when
// the lane first starts is not whole until a backfill read made after that start covers it: its
// check runs, suites and workflow runs, and its status list to the list's end within 10 pages. "When
// the lane first starts" is the CI intake's first stored position, and the intake records the head
// set then (RecordLaneStart), in the transaction that stores the position. A merge-group head is no
// head of the set, since the backfill reads none; at one, a status context whose newest stored
// status GitHub created before that start reads incomplete until one GitHub created after it
// arrives (GapStatusBeforeLaneStart).

func init() { Register(LaneStartCoverHandler()) }

// laneStartCoverEffect is the lane_start_cover handler's claim of a message in applied_deliveries.
const laneStartCoverEffect = "ci_lane_start_cover"

// recordLaneStart records durable's first start at the stream position (epoch, seq), once.
const recordLaneStart = `insert into ci_lane_start (durable, started_at, stream_epoch, stream_seq) values ($1, now(), $2, $3)
	on conflict (durable) do nothing
	returning started_at`

// recordLaneStartHeads records the heads the backfill may read at the start $1 (ruling 2's scope, as
// the backfill lists them): each open pull request's current head and its former heads, and the head
// of each pull request merged in the 30 days before, by coalesce(merged_at, event_at). Repository
// names are kept lower case.
const recordLaneStartHeads = `insert into ci_lane_start_heads (repo, head_sha)
	select lower(repo), head_sha from pull_request_heads
	where state = 'open' or (state = 'merged' and coalesce(merged_at, event_at) >= $1::timestamptz - interval '30 days')
	union
	select lower(f.repo), f.head_sha from pull_request_former_heads f
	join pull_request_heads p on p.repo = f.repo and p.number = f.number and p.state = 'open'
	on conflict do nothing`

// RecordLaneStart records, within tx, durable's first start at the stream position (epoch, seq) and
// the heads the backfill may read then, unless a start of durable is recorded already: the CI
// intake calls it in the transaction that stores its first position, and in a later watch where a
// build that kept no start stored that position (the start is then that watch's). It reports
// whether it recorded the start.
func RecordLaneStart(ctx context.Context, tx pgx.Tx, durable string, epoch int64, seq uint64) (bool, error) {
	var started time.Time
	err := tx.QueryRow(ctx, recordLaneStart, durable, epoch, int64(seq)).Scan(&started)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("cievents: record the lane's start: %w", err)
	}
	if _, err := tx.Exec(ctx, recordLaneStartHeads, started); err != nil {
		return false, fmt.Errorf("cievents: record the heads open at the lane's start: %w", err)
	}
	return true, nil
}

// headLaneStart reads whether head $2 of repository $1 is a head of the lane's start set no backfill
// read has covered yet (ci_lane_start_heads' key).
const headLaneStart = `select exists (select 1 from ci_lane_start_heads where repo = lower($1) and head_sha = $2 and covered_at is null)`

// readLaneStart adds GapLaneStart, which touches every name of the head, where the head is in the
// lane's start set and no backfill read has covered it. Read adds it after every other gap, so a
// name's own gap is the one Touched answers.
func (h *Head) readLaneStart(ctx context.Context, q store.Queryer, repo, sha string) error {
	var uncovered bool
	if err := q.QueryRow(ctx, headLaneStart, repo, sha).Scan(&uncovered); err != nil {
		return err
	}
	if uncovered {
		h.Missing = append(h.Missing, Gap{Reason: GapLaneStart})
	}
	return nil
}

// LaneStartCoverHandler is the handler of the backfill's lane_start_cover answers
// (contracts.GithubLaneStartCoverKind), version 1, effect ci_lane_start_cover. It clears the head's
// lane-start mark where every one of these holds, and otherwise writes nothing:
//
//   - the answer is a cold-start read (contracts.RepairColdStart) that says it is complete;
//   - its read began on the stream epoch it was published on (no stale epoch), at or after the
//     lane's start position, epoch first;
//   - the head is in the start set and not covered yet;
//   - every answer it names (contracts.LaneStartCover.Components) is applied: a claim in
//     applied_deliveries with no hold pending. While one is neither applied nor parked, it hands
//     the answer back to come again later (RetryLater), before any write; one that was parked
//     (undecodable, no handler, poison) was never applied, so the answer covers nothing.
func LaneStartCoverHandler() Handler {
	return Handler{Kind: contracts.GithubLaneStartCoverKind, Effect: laneStartCoverEffect, Version: 1, Apply: applyLaneStartCover}
}

// errNotLaneStartCover is the poison of a lane_start_cover message that is no cold-start read with
// a body.
var errNotLaneStartCover = errors.New("cievents: a lane_start_cover message is no cold-start read with a body")

func applyLaneStartCover(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	r := msg.Repair
	if r == nil || r.Reason != contracts.RepairColdStart || len(r.Body) == 0 || r.HeadSHA == "" {
		return Applied{}, fmt.Errorf("%w: %w", ErrPoison, errNotLaneStartCover)
	}
	var cover contracts.LaneStartCover
	if err := json.Unmarshal(r.Body, &cover); err != nil {
		return Applied{}, fmt.Errorf("%w: decode the lane_start_cover body: %w", ErrPoison, err)
	}
	applied := Applied{Repo: strings.ToLower(r.Repo), SHA: r.HeadSHA}
	if !cover.Complete || r.BoundaryEpoch != msg.StreamEpoch {
		return applied, nil
	}
	var after, marked bool
	err := tx.QueryRow(ctx, `select coalesce((select (s.stream_epoch, s.stream_seq) <= ($1::bigint, $2::bigint) from ci_lane_start s), false),
		exists (select 1 from ci_lane_start_heads where repo = lower($3) and head_sha = $4 and covered_at is null)`,
		r.BoundaryEpoch, int64(r.Boundary), r.Repo, r.HeadSHA).Scan(&after, &marked)
	if err != nil || !after || !marked {
		return applied, err
	}
	components := uniqueStrings(cover.Components)
	var applies, parks int
	err = tx.QueryRow(ctx, `select
		(select count(distinct a.delivery_id) from applied_deliveries a where a.delivery_id = any($1)
			and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)),
		(select count(distinct p.delivery) from ci_event_parked p where p.delivery = any($1))`, cover.Components).Scan(&applies, &parks)
	switch {
	case err != nil:
		return applied, err
	case parks > 0:
		return applied, nil
	case applies < len(components):
		return Applied{}, fmt.Errorf("%w: %d of the %d answers the cover names are not applied yet", RetryLater, len(components)-applies, len(components))
	}
	tag, err := tx.Exec(ctx, `update ci_lane_start_heads set covered_at = $3, covered_delivery = $4
		where repo = lower($1) and head_sha = $2 and covered_at is null`, r.Repo, r.HeadSHA, msg.PublishedAt, msg.ID)
	if err != nil {
		return applied, err
	}
	applied.Changed = tag.RowsAffected() > 0
	return applied, nil
}

// uniqueStrings is ids without repeats.
func uniqueStrings(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}
