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

// The lane's activations (INFRA-7179 spec v26). An activation is the instant from which every
// serving listener replica copies each CI delivery and the intake holds a stored position; an
// operator records it, and a suspension before copies go off, with a lane control message
// (contracts.CILaneControl), which this package alone applies (LaneControlHandler). Its time is the
// database's clock when the intake writes its row. Until the first activation, and while the latest
// control is a suspension, the record reads no head whole (GapLaneNotActive, GapLaneSuspended).
// While active, a stored fact whose GitHub source time is not more than activationMargin after the
// latest activation's time is no proof that it is the newest of its name or context
// (GapBeforeActivation, factMadeAfter): it reads incomplete until a fact of that name or context
// made after supersedes it, or a complete backfill read made after that activation covers the head
// (LaneStartCoverHandler, ci_lane_covers).

func init() {
	Register(LaneControlHandler())
	Register(LaneStartCoverHandler())
}

// The handlers' claims of a message in applied_deliveries.
const (
	laneControlEffect    = "ci_lane_control"
	laneStartCoverEffect = "ci_lane_start_cover"
)

// laneControlLock is the transaction-scoped advisory lock every control's apply takes, so two
// controls never apply at once: each reads the latest row and writes the next behind it.
const laneControlLock = `select pg_advisory_xact_lock(hashtext('ci_lane_controls'))`

// latestControl reads the lane's latest control row: its generation, op and digest, and false
// where no control was ever applied.
const latestControl = `select generation, op, digest from ci_lane_controls order by generation desc limit 1`

// LaneControlHandler is the handler of the operator's lane control messages
// (contracts.GithubLaneControlKind), version 1, effect ci_lane_control. Under one advisory lock it
// reads the latest control and applies this one only as its next generation:
//
//   - the same generation with the same digest (the same canonical request) is a repeat: nothing is
//     written, and the message is acknowledged;
//   - an activation applies after no control or after a suspension, a suspension after an
//     activation, each at the latest generation plus one;
//   - any other (a stale or skipped generation, the same generation with another request, an
//     activation while active, a suspension while not active, an id another control holds) is
//     poison, parked with its reason: the operator's command reads it there and fails.
//
// A control applied writes its row at the message's own stream position, its time the database's
// clock at that write (clock_timestamp()); a repeat leaves the row and its time as they are.
func LaneControlHandler() Handler {
	return Handler{Kind: contracts.GithubLaneControlKind, Effect: laneControlEffect, Version: 1, Apply: applyLaneControl}
}

// errLaneControlOrder is the poison of a control the lane's state does not take next.
var errLaneControlOrder = errors.New("cievents: the lane does not take this control next")

func applyLaneControl(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	c := msg.LaneControl
	if c == nil {
		return Applied{}, fmt.Errorf("%w: a lane control message holds no control", ErrPoison)
	}
	digest, err := c.Digest()
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %w", ErrPoison, err)
	}
	if _, err := tx.Exec(ctx, laneControlLock); err != nil {
		return Applied{}, err
	}
	var generation int64
	var op, held string
	switch err := tx.QueryRow(ctx, latestControl).Scan(&generation, &op, &held); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Applied{}, err
	}
	refuse := func(format string, args ...any) (Applied, error) {
		return Applied{}, fmt.Errorf("%w: %w: %s", ErrPoison, errLaneControlOrder, fmt.Sprintf(format, args...))
	}
	switch {
	case c.Generation == generation && digest == held:
		return Applied{}, nil
	case c.Generation == generation:
		return refuse("generation %d holds another request (%s, not %s)", generation, held, digest)
	case c.Generation != generation+1:
		return refuse("generation %d is not the next, %d", c.Generation, generation+1)
	case c.Op == contracts.LaneActivate && op == contracts.LaneActivate:
		return refuse("the lane is active at generation %d: suspend it first", generation)
	case c.Op == contracts.LaneSuspend && op != contracts.LaneActivate:
		return refuse("the lane is not active (latest %q at generation %d)", op, generation)
	}
	var taken bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from ci_lane_controls where id = $1)`, c.ID).Scan(&taken); err != nil {
		return Applied{}, err
	}
	if taken {
		return refuse("the id %q names another control", c.ID)
	}
	canonical, err := c.Canonical()
	if err != nil {
		return Applied{}, fmt.Errorf("%w: %w", ErrPoison, err)
	}
	if _, err := tx.Exec(ctx, `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values ($1, $2, $3, $4, clock_timestamp(), $5, $6, $7, $8)`,
		c.Generation, c.Op, c.ID, digest, msg.StreamEpoch, int64(msg.StreamSeq), msg.ID, canonical); err != nil {
		return Applied{}, err
	}
	if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, ServingChannel); err != nil {
		return Applied{}, err
	}
	return Applied{Changed: true, Lane: true}, nil
}

// activationMargin is how far after an activation's time GitHub's source time for a fact must be,
// strictly, for the fact to prove it was made after the activation: the activation's time is the
// database's clock, a fact's GitHub's (INFRA-7179 spec v26).
const activationMargin = 5 * time.Minute

// laneState is the lane as a read of one head needs it: the latest control's op ("" before any),
// the latest activation's generation and time (0 and nil before one), whether a complete backfill
// read made after that activation covered the head, whether the intake wrote a hold of the head for
// that activation (ci_lane_head_holds), and whether that hold's cause is of a kind other than a
// commit status, which the check selection reads (Gap.FromStatus).
type laneState struct {
	op          string
	activation  int64
	activatedAt *time.Time
	covered     bool
	heldRow     bool
	heldByCheck bool
}

// readLaneState reads the lane's state for head $2 of repository $1; $3 is a commit status's kind.
const readLaneState = `with latest as (
		select generation, recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1)
	select coalesce((select op from ci_lane_controls order by generation desc limit 1), ''),
		coalesce((select generation from latest), 0), (select recorded_at from latest),
		exists (select 1 from ci_lane_covers c, latest l where c.generation = l.generation and c.repo = lower($1) and c.head_sha = $2),
		exists (select 1 from ci_lane_head_holds h, latest l where h.generation = l.generation and h.repo = lower($1) and h.head_sha = $2),
		exists (select 1 from ci_lane_head_holds h, latest l where h.generation = l.generation and h.repo = lower($1) and h.head_sha = $2
			and h.cause_kind <> $3)`

func laneOf(ctx context.Context, q store.Queryer, repo, sha string) (laneState, error) {
	var l laneState
	err := q.QueryRow(ctx, readLaneState, repo, sha, contracts.GithubStatusKind).Scan(&l.op, &l.activation, &l.activatedAt, &l.covered, &l.heldRow, &l.heldByCheck)
	return l, err
}

// holdOnReplace writes the hold of head $2 of repository $1 for the latest activation where the
// lane is active, the head is not covered for it, and the stored newest fact the apply replaces
// has GitHub source time $3 not more than activationMargin after the activation's time, or none.
const holdOnReplace = `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
	select l.generation, lower($1), $2, clock_timestamp(), $4, $5 from (
		select generation, recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1) l
	where (select op from ci_lane_controls order by generation desc limit 1) = 'activate'
		and ($3::timestamptz is null or $3::timestamptz <= l.recorded_at + interval '5 minutes')
		and not exists (select 1 from ci_lane_covers c where c.generation = l.generation and c.repo = lower($1) and c.head_sha = $2)
	on conflict do nothing`

// sameInstant reports whether a and b are both unknown or the same instant.
func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// holdReplacedHead writes, in the apply's transaction, the hold of the head whose stored newest
// fact, made at replaced (nil: unknown), the apply of msg replaces (holdOnReplace): the head then
// reads held as a whole until a cover of the activation, though the newer fact clears its name.
func holdReplacedHead(ctx context.Context, tx pgx.Tx, repo, sha string, replaced *time.Time, msg Message) error {
	_, err := tx.Exec(ctx, holdOnReplace, repo, sha, replaced, msg.Kind, msg.ID)
	return err
}

// cutoff is the time a fact's GitHub source time must be after to prove it was made after the
// latest activation, and false where no fact rule applies: before any activation and while
// suspended (the lane's own gap touches every name), and at a head a backfill read covered.
func (l laneState) cutoff() (time.Time, bool) {
	if l.activatedAt == nil || l.op == contracts.LaneSuspend || l.covered {
		return time.Time{}, false
	}
	return l.activatedAt.Add(activationMargin), true
}

// gap is the lane's own gap of every name: GapLaneNotActive before the first activation,
// GapLaneSuspended while the latest control is a suspension, and none while active.
func (l laneState) gap() (Gap, bool) {
	switch {
	case l.activatedAt == nil:
		return Gap{Reason: GapLaneNotActive}, true
	case l.op == contracts.LaneSuspend:
		return Gap{Reason: GapLaneSuspended}, true
	}
	return Gap{}, false
}

// madeAfter reports whether a fact's GitHub source time proves it was made after the activation:
// strictly after cutoff. A fact with no source time was not.
func madeAfter(source *time.Time, cutoff time.Time) bool {
	return source != nil && source.After(cutoff)
}

// LaneStartCoverHandler is the handler of the backfill's lane_start_cover answers
// (contracts.GithubLaneStartCoverKind), version 1, effect ci_lane_start_cover. It records that a
// complete backfill read made after an activation covered the head (ci_lane_covers) where every one
// of these holds, and otherwise writes nothing:
//
//   - the answer is a cold-start read (contracts.RepairColdStart) that says it is complete;
//   - its read began on the stream epoch it was published on (no stale epoch), at or after the
//     position of the activation it names, epoch first, which is an activation the record holds;
//   - every answer it names (contracts.LaneStartCover.Components) is applied: a claim in
//     applied_deliveries with no hold pending. While one is neither applied nor parked, it hands
//     the answer back to come again later (RetryLater), before any write; one that was parked
//     (undecodable, no handler, poison) was never applied, so the answer covers nothing.
//
// The cover is of the activation the answer names alone: a read that began before a later
// activation covers none of it, on the same epoch too.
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
	if !cover.Complete || r.BoundaryEpoch != msg.StreamEpoch || cover.Activation < 1 {
		return applied, nil
	}
	var after bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from ci_lane_controls where generation = $3 and op = 'activate'
		and (stream_epoch, stream_seq) <= ($1::bigint, $2::bigint))`, r.BoundaryEpoch, int64(r.Boundary), cover.Activation).Scan(&after); err != nil || !after {
		return applied, err
	}
	components := uniqueStrings(cover.Components)
	var applies, parks int
	err := tx.QueryRow(ctx, `select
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
	tag, err := tx.Exec(ctx, `insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery)
		values ($1, lower($2), $3, $4, $5) on conflict do nothing`, cover.Activation, r.Repo, r.HeadSHA, msg.PublishedAt, msg.ID)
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
