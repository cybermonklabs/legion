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

func init() {
	Register(LaneControlHandler())
	Register(LaneStartCoverHandler())
}

const (
	laneControlEffect    = "ci_lane_control"
	laneStartCoverEffect = "ci_lane_start_cover"
)

const laneControlLock = `select pg_advisory_xact_lock(hashtext('ci_lane_controls'))`

func lockLaneControls(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, laneControlLock)
}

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
	if err := lockLaneControls(ctx, tx); err != nil {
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

const activationMargin = 5 * time.Minute

type laneState struct {
	op          string
	activation  int64
	activatedAt *time.Time
	backfilled  bool
	covered     bool
	heldRow     bool
	heldByCheck bool
}

const readLaneState = `with latest as (
		select generation, recorded_at, backfill_completed_at from ci_lane_controls where op = 'activate' order by generation desc limit 1),
	held as (
		select h.kind from ci_lane_head_kind_holds h, latest l where h.generation = l.generation and h.repo = lower($1) and h.head_sha = $2
			and not exists (select 1 from ci_lane_covers c where c.generation = h.generation and c.repo = h.repo and c.head_sha = h.head_sha
				and (h.read_seq is null or (c.stream_epoch, c.stream_seq) > (h.read_epoch, h.read_seq)))
		union all
		select h.cause_kind from ci_lane_head_holds h, latest l where h.generation = l.generation and h.repo = lower($1) and h.head_sha = $2
			and not exists (select 1 from ci_lane_head_kind_holds k
				where k.generation = h.generation and k.repo = h.repo and k.head_sha = h.head_sha)
			and not exists (select 1 from ci_lane_covers c where c.generation = h.generation and c.repo = h.repo and c.head_sha = h.head_sha))
	select coalesce((select op from ci_lane_controls order by generation desc limit 1), ''),
		coalesce((select generation from latest), 0), (select recorded_at from latest),
		coalesce((select backfill_completed_at is not null from latest), false),
		exists (select 1 from ci_lane_covers c, latest l where c.generation = l.generation and c.repo = lower($1) and c.head_sha = $2),
		exists (select 1 from held), exists (select 1 from held where kind <> $3)`

func laneOf(ctx context.Context, q store.Queryer, repo, sha string) (laneState, error) {
	var l laneState
	err := q.QueryRow(ctx, readLaneState, repo, sha, contracts.GithubStatusKind).Scan(&l.op, &l.activation, &l.activatedAt, &l.backfilled, &l.covered, &l.heldRow, &l.heldByCheck)
	return l, err
}

// LaneGap says why the CI lane itself, whatever the head, keeps every head from reading whole, in
// the words of a check's detail. It is empty where the latest control is an activation whose full
// backfill is recorded.
func LaneGap(ctx context.Context, q store.Queryer) (string, error) {
	lane, err := laneOf(ctx, q, "", "")
	if err != nil {
		return "", err
	}
	gap, held := lane.gap()
	if !held {
		return "", nil
	}
	return gap.words(), nil
}

const holdOnReplace = `with target as (
		select l.generation from (
			select generation, recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1) l
		where (select op from ci_lane_controls order by generation desc limit 1) = 'activate'
			and ($3::timestamptz is null or $3::timestamptz <= l.recorded_at + interval '5 minutes')
			and not exists (select 1 from ci_lane_covers c where c.generation = l.generation and c.repo = lower($1) and c.head_sha = $2)),
	held as (
		insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		select generation, lower($1), $2, clock_timestamp(), $4, $5 from target
		on conflict do nothing)
	insert into ci_lane_head_kind_holds (generation, repo, head_sha, kind, held_at, cause_delivery)
	select generation, lower($1), $2, $4, clock_timestamp(), $5 from target
	on conflict do nothing`

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

const lockHeadKeysSQL = `with given as (
		select kind, id, repo, repo_id, sha
		from unnest($4::text[], $5::bigint[], $6::text[], $7::bigint[], $8::text[]) as o (kind, id, repo, repo_id, sha)
	), objects as (
		select distinct kind, id from given
	), facts as (
		select kind, id, repo, repo_id, sha from given
		union all
		select o.kind, o.id, r.repo, coalesce(r.repository_id, 0), r.head_sha from objects o
			join ci_check_runs r on o.kind = 'check_run' and r.check_run_id = o.id
		union all
		select o.kind, o.id, s.repo, s.repository_id, s.head_sha from objects o
			join ci_check_suites s on o.kind = 'check_suite' and s.check_suite_id = o.id
		union all
		select o.kind, o.id, w.repo, 0, w.head_sha from objects o
			join ci_workflow_runs w on o.kind = 'workflow_run' and w.run_id = o.id
		union all
		select o.kind, o.id, j.repo, 0, j.head_sha from objects o
			join ci_workflow_jobs j on o.kind = 'workflow_job' and j.job_id = o.id
	), commits as (
		select distinct kind, id, sha from facts where sha <> ''
	), heads as (
		select repo, id, sha from unnest($1::text[], $2::bigint[], $3::text[]) as h (repo, id, sha) where repo <> '' and sha <> ''
		union
		select f.repo, 0, c.sha from facts f join commits c on c.kind = f.kind and c.id = f.id where f.repo <> ''
	), ids as (
		select coalesce(nullif(id, 0), case when $9 then ci_evidence_repository_id(repo) end) as id, sha from heads
		union
		select f.repo_id, c.sha from facts f join commits c on c.kind = f.kind and c.id = f.id where f.repo_id <> 0
	)
	select pg_advisory_xact_lock(hashtext('ci_lane_head_holds'), k)
	from (
		select hashtext(lower(repo) || '@' || sha) as k from heads
		union
		select hashtext('id:' || id || '@' || sha) from ids where id is not null
	) keys
	order by k`

type objectKey struct {
	kind   string
	id     int64
	repo   string
	repoID int64
	sha    string
}

const lockObjectKeysSQL = `select pg_advisory_xact_lock(hashtext('ci_lane_objects'), k)
	from (select distinct hashtext(o.kind || ':' || o.id) as k from unnest($1::text[], $2::bigint[]) as o (kind, id)) keys
	order by k`

func lockObjectKeys(ctx context.Context, tx pgx.Tx, objects []objectKey) error {
	if len(objects) == 0 {
		return nil
	}
	kinds, ids := make([]string, len(objects)), make([]int64, len(objects))
	for i, object := range objects {
		kinds[i], ids[i] = object.kind, object.id
	}
	if err := store.ExecLockWait(ctx, tx, lockObjectKeysSQL, kinds, ids); err != nil {
		return fmt.Errorf("cievents: lock %d objects: %w", len(objects), err)
	}
	return nil
}

func lockHeadKeys(ctx context.Context, tx pgx.Tx, heads []headKey, objects []objectKey, lookUpIDs bool) error {
	if len(heads) == 0 && len(objects) == 0 {
		return nil
	}
	repos, ids, shas := make([]string, len(heads)), make([]int64, len(heads)), make([]string, len(heads))
	for i, head := range heads {
		repos[i], ids[i], shas[i] = head.repo, head.repoID, head.sha
	}
	kinds, objectIDs := make([]string, len(objects)), make([]int64, len(objects))
	objectRepos, objectRepoIDs, objectSHAs := make([]string, len(objects)), make([]int64, len(objects)), make([]string, len(objects))
	for i, object := range objects {
		kinds[i], objectIDs[i] = object.kind, object.id
		objectRepos[i], objectRepoIDs[i], objectSHAs[i] = object.repo, object.repoID, object.sha
	}
	if err := store.ExecLockWait(ctx, tx, lockHeadKeysSQL, repos, ids, shas, kinds, objectIDs, objectRepos, objectRepoIDs, objectSHAs,
		lookUpIDs); err != nil {
		return fmt.Errorf("cievents: lock the holds of %d heads and %d stored objects: %w", len(heads), len(objects), err)
	}
	return nil
}

func holdReplacedHead(ctx context.Context, tx pgx.Tx, repo string, repoID int64, sha string, replaced *time.Time, msg Message) error {
	if err := lockHeadKeys(ctx, tx, []headKey{{repo: repo, repoID: repoID, sha: sha}}, nil, false); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, holdOnReplace, repo, sha, replaced, msg.Kind, msg.ID)
	return err
}

const holdingLane = `select coalesce((select generation = $1 and op = 'activate' from ci_lane_controls order by generation desc limit 1), false)`

// ErrLaneChanged is the answer of CheckLane, and of HoldHead, where the activation named is no
// longer the CI lane's latest control, since a suspension or a later activation followed it: the
// backfill run that began on that activation publishes nothing more.
var ErrLaneChanged = errors.New("cievents: the CI lane's latest control is no longer the activation the backfill run began on")

// CheckLane answers ErrLaneChanged where the CI lane's latest control, read in q, is not the
// activation: the backfill checks it before each answer it publishes.
func CheckLane(ctx context.Context, q store.Queryer, activation int64) error {
	var latest bool
	if err := q.QueryRow(ctx, holdingLane, activation).Scan(&latest); err != nil {
		return err
	}
	if !latest {
		return fmt.Errorf("%w: activation %d", ErrLaneChanged, activation)
	}
	return nil
}

const holdBackfillHead = `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
	select $1, lower($2), $3, clock_timestamp(), $4, $5
	where not exists (select 1 from ci_lane_covers c where c.generation = $1 and c.repo = lower($2) and c.head_sha = $3)
	on conflict (generation, repo, head_sha) do update set held_at = excluded.held_at, cause_kind = excluded.cause_kind,
		cause_delivery = excluded.cause_delivery
		where $6::text <> '' and ci_lane_head_holds.cause_delivery = $6`

const takeHeadHolds = `update ci_lane_head_kind_holds set cause_delivery = $4
	where generation = $1 and repo = lower($2) and head_sha = $3 and cause_delivery <> $4`

const endHeadHolds = `delete from ci_lane_head_kind_holds where generation = $1 and repo = lower($2) and head_sha = $3 and cause_delivery = $4`

const addHeadHold = `insert into ci_lane_head_kind_holds (generation, repo, head_sha, kind, held_at, cause_delivery, read_epoch, read_seq)
	values ($1, lower($2), $3, $4, clock_timestamp(), $5, $6, $7)
	on conflict (generation, repo, head_sha, kind) do update set held_at = excluded.held_at, cause_delivery = excluded.cause_delivery,
		read_epoch = excluded.read_epoch, read_seq = excluded.read_seq
		where ci_lane_head_kind_holds.read_seq is null
			or (ci_lane_head_kind_holds.read_epoch, ci_lane_head_kind_holds.read_seq) < (excluded.read_epoch, excluded.read_seq)`

// A HeadHold is one hold of a head (Repo, SHA) after the CI lane's activation Activation that
// HoldHead writes for a backfill read: Kind is the kind of what it holds, Cause names the read,
// Replaces is the cause of the holds it takes the place of, and StreamEpoch and StreamSeq are the
// position of the CI lane's notification stream when the read's run began, epoch first.
type HeadHold struct {
	Activation      int64
	Repo, SHA, Kind string
	Cause, Replaces string
	StreamEpoch     int64
	StreamSeq       uint64
}

// HoldHead holds the head as a whole after the activation where a backfill read has not read it
// whole: the read is about to publish its first answer of the head, which it reads whole and ends
// with a cover, so a run that stops before that cover leaves the head held; it cut the head's status
// list at its page cap, so the record may lack a context GitHub holds past the cut; or it could not
// read the head, since a read of its repository failed or its installation was refused or stopped.
// Kind is the kind of that first answer or of the first objects the read left unread:
// contracts.GithubStatusKind holds the head by its statuses alone (the gap is Gap.FromStatus where
// nothing else holds the head), and any other kind by its checks. A head's holds are kept by kind
// (ci_lane_head_kind_holds), so a hold of its checks and one of its statuses alone stand side by
// side, and a head reads held by its checks while any hold of its checks stands. While Activation is
// the latest activation the head reads GapHeadBeforeActivation until a cover of that activation
// (ci_lane_covers) published on the notification stream after the hold's position ends it, with
// its other holds of every kind before that cover. A hold written after an earlier cover, such as a
// later run's hold of a status list it cut, holds the head until a later cover.
//
// Where Replaces is empty, the read is about to publish its first answer of the head and reads the
// head whole after it, so it takes every hold of the head after the activation as its own (Cause)
// and adds its own of Kind. Where Replaces is not empty, every hold whose cause is Replaces ends and
// the read holds the head by Kind: a read that held the head before its first answer replaces its
// holds with the hold of what it then left unread, so a read that read every check list and cut the
// status list leaves the head held by its statuses alone. Each hold is also kept as the release
// before this one reads holds, one per activation and head (ci_lane_head_holds) whose first writer's
// kind and cause stand unless Replaces is that cause, written only while no cover of the head
// exists, so that release, serving beside this one during a roll, sees the holds it can read; this
// release reads such a row as a hold of its kind only where ci_lane_head_kind_holds holds none of
// the head and no cover of it exists.
//
// HoldHead reads the lane's latest control in its own transaction: where it is not the activation,
// it writes nothing and answers ErrLaneChanged, so no hold names an activation that a later one does
// not read. It then takes the head's hold lock, a transaction advisory lock keyed by the repository
// and the commit, before it writes any row, as the intake takes the locks of every head of a batch,
// a retry or a replay before any row of its own (ApplyBatch), so each waits for the other on the
// head's lock rather than deadlock on its rows. A hold it adds or ends changes what the head reads
// with no fact of the head, so the same transaction advances the head's evidence generation
// (ci_head_evidence), leaving no merge window view of it current, and marks owed the check states
// of the issues that hold it open (check_states_owe_commit).
func HoldHead(ctx context.Context, pool *store.Pool, hold HeadHold) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := CheckLane(ctx, tx, hold.Activation); err != nil {
		return err
	}
	if err := lockHeadKeys(ctx, tx, []headKey{{repo: hold.Repo, sha: hold.SHA}}, nil, true); err != nil {
		return err
	}
	held, err := tx.Exec(ctx, holdBackfillHead, hold.Activation, hold.Repo, hold.SHA, hold.Kind, hold.Cause, hold.Replaces)
	if err != nil {
		return err
	}
	changed := held.RowsAffected()
	if hold.Replaces == "" {
		if _, err := tx.Exec(ctx, takeHeadHolds, hold.Activation, hold.Repo, hold.SHA, hold.Cause); err != nil {
			return err
		}
	} else {
		ended, err := tx.Exec(ctx, endHeadHolds, hold.Activation, hold.Repo, hold.SHA, hold.Replaces)
		if err != nil {
			return err
		}
		changed += ended.RowsAffected()
	}
	added, err := tx.Exec(ctx, addHeadHold, hold.Activation, hold.Repo, hold.SHA, hold.Kind, hold.Cause, hold.StreamEpoch, int64(hold.StreamSeq))
	if err != nil {
		return err
	}
	if changed+added.RowsAffected() > 0 {
		heads, shas := []string{strings.ToLower(hold.Repo)}, []string{hold.SHA}
		if err := advanceEvidence(ctx, tx, heads, shas); err != nil {
			return err
		}
		if err := oweHeads(ctx, tx, heads, shas); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (l laneState) holding() bool {
	return l.activatedAt != nil && l.op != contracts.LaneSuspend
}

func (l laneState) cutoff() (time.Time, bool) {
	if l.activatedAt == nil || l.op == contracts.LaneSuspend || l.covered {
		return time.Time{}, false
	}
	return l.activatedAt.Add(activationMargin), true
}

func (l laneState) gap() (Gap, bool) {
	switch {
	case l.activatedAt == nil:
		return Gap{Reason: GapLaneNotActive}, true
	case l.op == contracts.LaneSuspend:
		return Gap{Reason: GapLaneSuspended}, true
	case !l.backfilled:
		return Gap{Reason: GapLaneNotBackfilled}, true
	}
	return Gap{}, false
}

func madeAfter(source *time.Time, cutoff time.Time) bool {
	return source != nil && source.After(cutoff)
}

// LaneStartCoverHandler is the handler of the backfill's lane_start_cover answers
// (contracts.GithubLaneStartCoverKind), version 1, effect ci_lane_start_cover. It records that a
// complete backfill read made after an activation covered the head (ci_lane_covers), at the
// answer's own position on the notification stream, where every one of these holds, and otherwise
// writes nothing:
//
//   - the answer is a cold-start read (contracts.RepairColdStart) that says it is complete;
//   - its read began on the stream epoch it was published on (no stale epoch), at or after the
//     position of the activation it names, epoch first, which is the lane's latest control: a cover
//     applied after a suspension, or after a later activation, records nothing;
//   - every answer it names (contracts.LaneStartCover.Components) is applied: a claim in
//     applied_deliveries with no hold pending. While one is neither applied nor parked, it hands
//     the answer back to come again later (RetryLater), before any write; one that was parked
//     (undecodable, no handler, poison) was never applied, so the answer covers nothing.
//
// The cover is of the activation the answer names alone: a read that began before a later
// activation covers none of it, on the same epoch too, and a cover that arrives after a suspension
// or a later activation records nothing, since no read of that activation can count it. A cover of
// a head the record already covers for that activation takes the row's place where its position is
// after the row's, or the row has none: a cover ends the head's holds whose position is before its
// own (HoldHead), so a later cover ends a hold written after an earlier one.
func LaneStartCoverHandler() Handler {
	return Handler{Kind: contracts.GithubLaneStartCoverKind, Effect: laneStartCoverEffect, Version: 1, Apply: applyLaneStartCover,
		Head: laneStartCoverHead}
}

func laneStartCoverHead(msg Message) (Target, bool) {
	if r := msg.Repair; r != nil {
		return Target{Repo: r.Repo, SHA: r.HeadSHA}, true
	}
	return Target{}, false
}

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
		and (stream_epoch, stream_seq) <= ($1::bigint, $2::bigint)
		and generation = (select max(generation) from ci_lane_controls))`,
		r.BoundaryEpoch, int64(r.Boundary), cover.Activation).Scan(&after); err != nil || !after {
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
	tag, err := tx.Exec(ctx, `insert into ci_lane_covers (generation, repo, head_sha, covered_at, covered_delivery, stream_epoch, stream_seq)
		values ($1, lower($2), $3, $4, $5, $6, $7)
		on conflict (generation, repo, head_sha) do update set covered_at = excluded.covered_at, covered_delivery = excluded.covered_delivery,
			stream_epoch = excluded.stream_epoch, stream_seq = excluded.stream_seq
			where ci_lane_covers.stream_seq is null
				or (ci_lane_covers.stream_epoch, ci_lane_covers.stream_seq) < (excluded.stream_epoch, excluded.stream_seq)`,
		cover.Activation, r.Repo, r.HeadSHA, msg.PublishedAt, msg.ID, msg.StreamEpoch, int64(msg.StreamSeq))
	if err != nil {
		return applied, err
	}
	applied.Changed = tag.RowsAffected() > 0
	return applied, nil
}

func uniqueStrings(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}
