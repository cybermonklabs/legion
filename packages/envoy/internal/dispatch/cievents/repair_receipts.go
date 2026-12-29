//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receiptNeed = "11"

func applyReceipt(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	var applied Applied
	r := msg.Receipt
	rawStream := r.RawStream
	if rawStream == "" {
		rawStream = bus.Stream // Decode accepts the legacy receipt only on this transport.
	}
	if rawStream == cievidence.CopiesStream && !r.ReceiptFirst {
		if err := recordCopyFirstReceipt(ctx, tx, msg.PublishedAt); err != nil {
			return applied, err
		}
	}
	attempt := int32(0)
	switch r.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind:
		if r.Attempt != 0 {
			return applied, nil
		}
	case contracts.GithubWorkflowJob:
	case contracts.GithubWorkflowRun:
		if r.Attempt == 0 || r.Attempt > math.MaxInt32 {
			return applied, nil
		}
		attempt = int32(r.Attempt)
	default:
		return applied, nil
	}
	if r.ObjectID > math.MaxInt64 || r.Repository.ID > math.MaxInt64 || r.Attempt > math.MaxInt32 ||
		msg.StreamSeq > math.MaxInt64 || r.RawSequence > math.MaxInt64 {
		return applied, nil
	}
	var statusCreated *time.Time
	var statusID *int64
	if r.Kind == contracts.GithubStatusKind && r.StatusID <= math.MaxInt64 {
		if created, err := time.Parse(time.RFC3339, r.StatusCreatedAt); err == nil {
			created, id := created.UTC(), int64(r.StatusID)
			statusCreated, statusID = &created, &id
		}
	}
	// A receipt row starts with no mark: only its own delivery's apply (the prune), a proof of its
	// key or an end of its version covers or ends it, read when a query runs, so the insert copies
	// nothing from another row. A newer status version opens the row again (covered_seq 0); the
	// release before's columns are reset as that release reset them.
	tag, err := tx.Exec(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, receipt_seq, raw_stream, status_created_at, status_id)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $15, $16
		where not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
		on conflict (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid) do update
			set raw_seq = least(ci_receipt_debts.raw_seq, excluded.raw_seq),
				receipt_seq = case when excluded.raw_seq < ci_receipt_debts.raw_seq then excluded.receipt_seq else ci_receipt_debts.receipt_seq end,
				status_created_at = coalesce(ci_receipt_debts.status_created_at, excluded.status_created_at),
				status_id = coalesce(ci_receipt_debts.status_id, excluded.status_id),
				covered_seq = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
					then 0 else ci_receipt_debts.covered_seq end,
				answered_through = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
					then 0 else ci_receipt_debts.answered_through end,
				claimed_through = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
					then 0 else ci_receipt_debts.claimed_through end,
				claim_versioned = ci_receipt_debts.claim_versioned and not (ci_receipt_debts.status_created_at is null
					and excluded.status_created_at is not null),
				recovery_checked = ci_receipt_debts.recovery_checked and not (ci_receipt_debts.status_created_at is null
					and excluded.status_created_at is not null),
				read_attempts = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
					then 0 else ci_receipt_debts.read_attempts end
			where $14 and ci_receipt_debts.raw_stream = excluded.raw_stream
				and (excluded.raw_seq < ci_receipt_debts.raw_seq
					or (ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null))`,
		strings.ToLower(r.Repository.FullName), int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID),
		r.Context, attempt, r.DeliveryGUID, r.RawEpoch, int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream,
		rawStream == cievidence.CopiesStream, statusCreated, statusID)
	if err == nil && tag.RowsAffected() > 0 {
		applied = Applied{Repo: strings.ToLower(r.Repository.FullName), SHA: r.HeadSHA, Changed: true}
	}
	return applied, err
}

func recordCopyFirstReceipt(ctx context.Context, tx pgx.Tx, publishedAt time.Time) error {
	var tainted bool
	if err := tx.QueryRow(ctx, `with prior as (select coalesce((select published_at from ci_lane_copy_first), '-infinity') as at),
		stored as (insert into ci_lane_copy_first (one, published_at) values (true, $1)
			on conflict (one) do update set published_at = greatest(ci_lane_copy_first.published_at, excluded.published_at)
			returning published_at)
		select exists (select from ci_lane_controls c, prior, stored
			where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'
				and prior.at < c.recorded_at - interval '5 minutes' and stored.published_at >= c.recorded_at - interval '5 minutes')`,
		publishedAt).Scan(&tainted); err != nil || !tainted {
		return err
	}
	slog.Warn("dispatch ci lane: a listener that stores copies before their receipts wrote under the latest activation; " +
		"no lane gap clears until the lane is suspended and activated again after every such listener has gone")
	return MarkOpenHeadsOwed(ctx, tx)
}

type receiptDebt struct {
	object        lanerepair.Object
	epoch         int64
	rawSeq        int64
	receiptSeq    int64
	delivery      string
	statusCreated *time.Time
	statusID      *int64
}

// repairKey is the key of one GitHub read of a receipt's object: its copy stream and epoch,
// repository, kind, object id, context and attempt, and its head for a commit status alone
// (receiptObjectKey), since a check run, suite, job or run URL names no head. Its row of
// ci_receipt_repairs holds the read's claim, and every writer of that object's proofs, ends and
// claim locks it first (lockRepairKeys).
type repairKey struct {
	stream  string
	epoch   int64
	repo    string
	kind    string
	id      int64
	context string
	attempt int64
	head    string
}

func (k repairKey) compare(o repairKey) int {
	return cmp.Or(cmp.Compare(k.stream, o.stream), cmp.Compare(k.epoch, o.epoch), cmp.Compare(k.repo, o.repo),
		cmp.Compare(k.kind, o.kind), cmp.Compare(k.id, o.id), cmp.Compare(k.context, o.context),
		cmp.Compare(k.attempt, o.attempt), cmp.Compare(k.head, o.head))
}

// claimKey is the key of the reads of d's object on stream.
func claimKey(stream string, d receiptDebt) repairKey {
	o := receiptObjectKey(d.object)
	return repairKey{stream: stream, epoch: d.epoch, repo: strings.ToLower(o.Repo), kind: o.Kind, id: o.ID,
		context: o.Name, attempt: int64(o.Attempt), head: o.HeadSHA}
}

// lockRepairKeys creates each of keys' rows in ci_receipt_repairs that does not exist and locks
// every one, in key order, so two writers of the same objects wait on each other and never deadlock.
func lockRepairKeys(ctx context.Context, tx pgx.Tx, keys []repairKey) error {
	keys = slices.Clone(keys)
	slices.SortFunc(keys, repairKey.compare)
	keys = slices.CompactFunc(keys, func(a, b repairKey) bool { return a.compare(b) == 0 })
	for _, k := range keys {
		// The insert waits on another writer's insert of the same key as the lock below waits on its row.
		if err := store.ExecLockWait(ctx, tx, `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`,
			k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head); err != nil {
			return fmt.Errorf("cievents: create the repair row of %s %d of %s: %w", k.kind, k.id, k.repo, err)
		}
		if err := store.ExecLockWait(ctx, tx, `select 1 from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			for update`, k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head); err != nil {
			return fmt.Errorf("cievents: lock the repair row of %s %d of %s: %w", k.kind, k.id, k.repo, err)
		}
	}
	return nil
}

// releaseClaim ends the claim of d's object that generation gen holds, and no other: a read that
// sent no request, or one whose answer ends its receipt's reads.
func (s *RepairStep) releaseClaim(ctx context.Context, d receiptDebt, gen int64) error {
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	k := claimKey(s.Publisher.CopyStream(), d)
	_, err := s.Pool.Exec(release, `update ci_receipt_repairs
		set claim_through = 0, claim_until = null, answer_stored_at = null, updated_at = clock_timestamp()
		where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			and claim_gen = $9 and claim_through > 0`,
		k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, gen)
	return err
}

// keepStoredAnswer extends the live claim of generation gen to CIRepairStoredAnswerLease once the
// broker stored its read's covering answer: the CI intake ends the claim when it applies that
// answer, and until then a second read would only repeat it.
func (s *RepairStep) keepStoredAnswer(ctx context.Context, d receiptDebt, gen int64) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	k := claimKey(s.Publisher.CopyStream(), d)
	_, err := s.Pool.Exec(write, `update ci_receipt_repairs
		set claim_until = clock_timestamp() + $10::bigint * interval '1 microsecond', answer_stored_at = clock_timestamp(),
			updated_at = clock_timestamp()
		where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			and claim_gen = $9 and claim_through > 0 and claim_until > clock_timestamp()`,
		k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, gen, CIRepairStoredAnswerLease.Microseconds())
	return err
}

// endReceipt records that GitHub's answer through boundary ends reads of d's status version
// (reason not_found, gone, unprocessable or too_large): the receipt stays uncovered evidence and is
// no longer owed.
func (s *RepairStep) endReceipt(ctx context.Context, d receiptDebt, boundary int64, reason string) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	o := d.object
	_, err := s.Pool.Exec(write, `insert into ci_receipt_ends (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context,
			attempt, status_at, status_id, ended_through, ended_reason)
		values ($1, $2, lower($3), $4, $5, $6, $7, $8, coalesce($9::timestamptz, '-infinity'), coalesce($10::bigint, 0), $11, $12)
		on conflict (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, status_at, status_id) do update
			set ended_through = greatest(ci_receipt_ends.ended_through, excluded.ended_through),
				ended_reason = case when ci_receipt_ends.ended_through = 0 then excluded.ended_reason else ci_receipt_ends.ended_reason end,
				updated_at = clock_timestamp()`,
		s.Publisher.CopyStream(), d.epoch, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.statusCreated, d.statusID,
		boundary, reason)
	return err
}

// recordUnproved counts a read of generation gen whose answer did not show d's status version (or
// d's object at all), once per generation and version. At CIRepairUnprovedReads such reads it ends
// reads of the version through boundary (reason unproved) and releases the claim.
func (s *RepairStep) recordUnproved(ctx context.Context, d receiptDebt, gen, boundary int64) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	o := d.object
	var ended bool
	err := s.Pool.QueryRow(write, `insert into ci_receipt_ends (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context,
			attempt, status_at, status_id, unproved_reads, unproved_gen, ended_through, ended_reason)
		values ($1, $2, lower($3), $4, $5, $6, $7, $8, coalesce($9::timestamptz, '-infinity'), coalesce($10::bigint, 0), 1, $11,
			case when 1 >= $13::bigint then $12::bigint else 0 end, case when 1 >= $13::bigint then 'unproved' else '' end)
		on conflict (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, status_at, status_id) do update
			set unproved_reads = ci_receipt_ends.unproved_reads + 1, unproved_gen = excluded.unproved_gen,
				ended_through = case when ci_receipt_ends.unproved_reads + 1 >= $13
					then greatest(ci_receipt_ends.ended_through, $12) else ci_receipt_ends.ended_through end,
				ended_reason = case when ci_receipt_ends.ended_through = 0 and ci_receipt_ends.unproved_reads + 1 >= $13
					then 'unproved' else ci_receipt_ends.ended_reason end,
				updated_at = clock_timestamp()
			where ci_receipt_ends.unproved_gen <> excluded.unproved_gen
		returning ended_through >= $12`,
		s.Publisher.CopyStream(), d.epoch, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.statusCreated, d.statusID,
		gen, boundary, CIRepairUnprovedReads).Scan(&ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || !ended {
		return err
	}
	return s.releaseClaim(ctx, d, gen)
}

func (h *Head) readReceiptGaps(ctx context.Context, q store.Queryer, repo, sha string) error {
	gaps, err := collect(ctx, q, `select context, bool_and(kind = 'status') from ci_receipt_uncovered
		where repo = lower($1) and head_sha = $2 group by context order by context`,
		func(g *Gap) []any { return []any{&g.Name, &g.FromStatus} }, repo, sha)
	if err != nil {
		return err
	}
	for _, gap := range gaps {
		gap.Reason = GapCICopyNotApplied
		h.Missing = append(h.Missing, gap)
		if gap.Name != "" {
			h.Statuses = slices.DeleteFunc(h.Statuses, func(st cievidence.Status) bool { return strings.EqualFold(st.Context, gap.Name) })
		}
	}
	return nil
}

// answerKey is the repair key whose proofs a verified read answer m writes, and whether m is one:
// a 200 object answer with a body of the receipt repair (need receiptNeed), a cold-start status
// answer (both on the copy stream), or an answer through a boundary of the notification stream
// that the CI intake applies after that boundary (the legacy path). It does not read the body.
func answerKey(m Message) (repairKey, bool) {
	r := m.Repair
	if r == nil || !r.IsRead() || r.Status != http.StatusOK || r.Phase == contracts.RepairPhaseToken || r.TooLarge ||
		r.BoundaryEpoch <= 0 || r.Boundary == 0 || r.Boundary > math.MaxInt64 || len(r.Body) == 0 {
		return repairKey{}, false
	}
	legacy := r.BoundaryEpoch == m.StreamEpoch && r.Boundary < m.StreamSeq
	dedicated := r.Need == receiptNeed
	coldStatus := r.Reason == contracts.RepairColdStart && r.Kind == contracts.GithubStatusKind
	if !legacy && !dedicated && !coldStatus {
		return repairKey{}, false
	}
	stream := cievidence.CopiesStream
	if legacy {
		stream = bus.Stream
	}
	head := ""
	if r.Kind == contracts.GithubStatusKind {
		head = r.HeadSHA
	}
	return repairKey{stream: stream, epoch: r.BoundaryEpoch, repo: strings.ToLower(r.Repo), kind: r.Kind, id: r.ObjectID,
		context: r.ObjectName, attempt: int64(r.Attempt), head: head}, true
}

// finishReceipt records what a verified read answer proves (answerKey): under its key's row lock,
// one statement adds the answer's pair (its boundary, and for a commit status the newest version it
// showed) to the key's proofs at the answer's head unless a proof there already covers all it does,
// deletes the proofs it covers all of, starts again the unproved count of each version it now
// proves, and ends the claim of the read's own generation. A receipt of the key at or below the
// boundary and version is covered whenever it commits. A dedicated answer counts only while the copy
// position is in its boundary's epoch. Where the pair is added, the answer's head is changed, so its
// check states are owed though no receipt row changed.
func finishReceipt(ctx context.Context, tx pgx.Tx, msg Message, applied []Applied) ([]Applied, error) {
	key, ok := answerKey(msg)
	if !ok {
		return applied, nil
	}
	r := msg.Repair
	i := slices.IndexFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA })
	if i < 0 {
		return applied, nil
	}
	matches, newest, newestID := receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body)
	if !matches {
		return applied, nil
	}
	if err := lockRepairKeys(ctx, tx, []repairKey{key}); err != nil {
		return applied, err
	}
	var versionAt *time.Time
	versionID := int64(0)
	if r.Kind == contracts.GithubStatusKind {
		versionAt, versionID = newest, -1
		if newestID != nil {
			versionID = *newestID
		}
	}
	coverSelf := key.stream == bus.Stream || r.Reason == contracts.RepairColdStart && r.Kind == contracts.GithubStatusKind
	var added bool
	if err := tx.QueryRow(ctx, `with admitted as (
			select $12 or exists (select from ci_event_positions where durable = $13 and worker = 0 and stream_epoch = $2) as ok
		), version as (
			select coalesce($10::timestamptz, '-infinity') as at, $11::bigint as id
		), dominated as (
			delete from ci_receipt_proofs p using admitted a, version v
			where a.ok and (p.raw_stream, p.stream_epoch, p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt) =
					($1, $2, $3, $4, $5, $6, $7, $8)
				and p.covered_through <= $9 and (p.covered_status_at, p.covered_status_id) <= (v.at, v.id)
				and (p.covered_through, p.covered_status_at, p.covered_status_id) <> ($9, v.at, v.id)
		), added as (
			insert into ci_receipt_proofs (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt,
				covered_through, covered_status_at, covered_status_id)
			select $1, $2, $3, $4, $5, $6, $7, $8, $9, v.at, v.id from admitted a, version v
			where a.ok and not exists (select from ci_receipt_proofs p
				where (p.raw_stream, p.stream_epoch, p.repo, p.head_sha, p.kind, p.object_id, p.context, p.attempt) =
						($1, $2, $3, $4, $5, $6, $7, $8)
					and p.covered_through >= $9 and (p.covered_status_at, p.covered_status_id) >= (v.at, v.id))
			on conflict do nothing
			returning 1
		), restarted as (
			update ci_receipt_ends e set unproved_reads = 0, unproved_gen = 0, updated_at = clock_timestamp()
			from version v
			where exists (select from added)
				and (e.raw_stream, e.stream_epoch, e.repo, e.head_sha, e.kind, e.object_id, e.context, e.attempt) =
					($1, $2, $3, $4, $5, $6, $7, $8)
				and e.ended_through = 0 and e.unproved_reads > 0 and (e.status_at, e.status_id) <= (v.at, v.id)
		), cleared as (
			update ci_receipt_repairs c
			set claim_through = 0, claim_until = null, answer_stored_at = null, updated_at = clock_timestamp()
			where (c.raw_stream, c.stream_epoch, c.repo, c.kind, c.object_id, c.context, c.attempt, c.head_key) =
					($1, $2, $3, $5, $6, $7, $8, $14)
				and $15::bigint > 0 and c.claim_gen = $15 and c.claim_through > 0
				and exists (select from admitted a where a.ok)
		)
		select exists (select from added)`,
		key.stream, key.epoch, key.repo, r.HeadSHA, key.kind, key.id, key.context, key.attempt, int64(r.Boundary),
		versionAt, versionID, coverSelf, copyPositionKey(cievidence.CopiesStream), key.head, r.ClaimGeneration).Scan(&added); err != nil {
		return applied, err
	}
	if added {
		applied[i].Changed = true
	}
	return applied, nil
}

// SettleReceiptsByStatusVersion marks tx as one that follows the status-version rule of status
// receipts. The database refuses to move the release before's answer column of a receipt row that
// names a status version in any other transaction, so a Dispatch of that release cannot settle
// such a row. The prune still writes that column while such a Dispatch may serve.
func SettleReceiptsByStatusVersion(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('dispatch.ci_receipt_rule', 'status_version', true)`)
	return err
}

func answerSettlesStatus(created *time.Time, id *int64, newest *time.Time, newestID *int64) bool {
	if created == nil {
		return true
	}
	if newest == nil {
		return false
	}
	if !created.Equal(*newest) {
		return created.Before(*newest)
	}
	return newestID != nil && (id == nil || *id <= *newestID)
}

// receiptAnswerMatches reports whether the answer holds the receipt's object, and for a commit
// status the creation time of the newest status of that context the answer holds, with its GitHub
// id where the answer names one. A REST list (cold start, statuses-only backfill, the loss repair's
// tie read) names an id for each status, and the newest is taken by (created_at, id). GitHub's
// GraphQL status context (the loss repair's first read) names only the context's current status
// and no numeric id: it settles a receipt whose status GitHub created in an earlier second, and no
// receipt of its own second, since nothing GitHub documents says which status of that second it
// names.
func receiptAnswerMatches(kind string, id int64, attempt int, name, sha string, body json.RawMessage) (bool, *time.Time, *int64) {
	if kind == contracts.GithubStatusKind {
		a, err := contracts.DecodeStatusListAnswer(body)
		if err != nil {
			return false, nil, nil
		}
		var newest *time.Time
		var newestID *int64
		found := false
		for _, s := range a.Statuses {
			if s.Context != name {
				continue
			}
			created, err := time.Parse(time.RFC3339, s.CreatedAt)
			if err != nil {
				continue
			}
			found = true
			created = created.UTC()
			var statusID *int64
			if parsed, idErr := strconv.ParseInt(s.ID, 10, 64); idErr == nil {
				statusID = &parsed
			}
			if newest == nil || created.After(*newest) ||
				created.Equal(*newest) && statusID != nil && (newestID == nil || *statusID > *newestID) {
				newest, newestID = &created, statusID
			}
		}
		return found, newest, newestID
	}
	var answer struct {
		ID      int64  `json:"id"`
		Attempt int    `json:"run_attempt"`
		HeadSHA string `json:"head_sha"`
		Status  string `json:"status"`
	}
	matched := json.Unmarshal(body, &answer) == nil && answer.ID == id && answer.HeadSHA == sha && answer.Status != "" &&
		(attempt == 0 || answer.Attempt == attempt)
	return matched, nil, nil
}

// readExpiredReceipt reads d's object once under a claim of its key (claimExpiredReceipt) and
// publishes the answer with the claim's generation, unless the copy stream still holds d's copy.
// The request's deadline is the claim's end, so a read paused past it sends nothing. What the answer
// shows decides the claim: a read that sent no request, or that the pass's request budget refused,
// releases it; a covering 200 extends it to CIRepairStoredAnswerLease, and the CI intake ends it
// when it applies the answer; a 200 that does not show d's version, or d's object, counts toward
// CIRepairUnprovedReads (recordUnproved) before it is published; a 404, 410, 422 or a body past
// the hub's payload (the reader's or the hub's) ends reads of d's version (endReceipt) and then
// releases it; any other answer, and a lost publish, keep it until its lease ends, after which a
// pass reads again (counted in Rereads once that read is sent).
func (s *RepairStep) readExpiredReceipt(ctx context.Context, d receiptDebt, interior bool) error {
	o := d.object
	var claim receiptClaim
	// A status receipt that names its status's version reads the REST status list first, which
	// names each status's id, so one request settles it (readStatusListFirst).
	var reader lanerepair.Reader
	if o.Kind == contracts.GithubStatusKind && d.statusCreated != nil {
		reader = readStatusListFirst
	}
	answer, sent, err := s.Publisher.ReadInEpochWith(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (time.Time, bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return time.Time{}, false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		if retained, err := s.copyRetained(ctx, d, boundary); err != nil || retained {
			return time.Time{}, false, err
		}
		taken, claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary), interior)
		if err != nil || !claimed {
			return time.Time{}, false, err
		}
		claim = taken
		if s.afterClaim != nil {
			s.afterClaim()
		}
		return taken.until, true, nil
	}, reader)
	// A read the pass's request budget refused before it was sent counts as no read: the first
	// request, or the GraphQL read a status list without the context leads to.
	if claim.gen != 0 && (!sent || errors.Is(err, githubreads.ErrBudgetSpent)) {
		err = errors.Join(err, s.releaseClaim(ctx, d, claim.gen))
	} else if sent && claim.takenOver {
		reason := "lease"
		if claim.stored {
			reason = "stored_answer"
		}
		s.Rereads.Inc([2]string{"reason", reason})
	}
	if err != nil {
		return fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return nil
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	boundary := int64(answer.Boundary)
	a := &answer.Answers[0]
	ok := a.Status == http.StatusOK && !a.TooLarge && a.Phase != contracts.RepairPhaseToken
	insufficient := false
	if ok {
		matches, newest, newestID := receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body)
		if !matches {
			return errors.Join(fmt.Errorf("unreadable: GitHub answer does not contain the receipted object"),
				s.recordUnproved(ctx, d, claim.gen, boundary))
		}
		insufficient = o.Kind == contracts.GithubStatusKind && !answerSettlesStatus(d.statusCreated, d.statusID, newest, newestID)
	}
	// The read is counted before its answer is published, so neither a failed publish nor the
	// intake's end of the claim lets a read past CIRepairUnprovedReads.
	if ok && insufficient {
		if err := s.recordUnproved(ctx, d, claim.gen, boundary); err != nil {
			return err
		}
	}
	bodiless, err := s.Publisher.PublishReadBodiless(ctx, answer, lanerepair.Fields{Reason: contracts.RepairOverdue,
		Need: receiptNeed, ClaimGeneration: claim.gen})
	if s.stopAfterStore != nil && s.stopAfterStore() {
		return err
	}
	if err != nil {
		return err
	}
	end := terminalAnswer(a)
	if ok && len(bodiless) == 1 && bodiless[0] {
		ok, end = false, "too_large"
	}
	switch {
	case ok && insufficient:
		return nil
	case ok:
		return s.keepStoredAnswer(ctx, d, claim.gen)
	case end != "":
		if err := s.endReceipt(ctx, d, boundary, end); err != nil {
			return err
		}
		err = s.releaseClaim(ctx, d, claim.gen)
	}
	return errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
}

// terminalAnswer is the reason an answer ends reads of its receipt's version, "" where it ends
// none: the object is not found (404), gone (410) or unprocessable (422), or its body is past the
// hub's payload. A refusal (401, 403, 429), a server error or a token answer tells nothing of the
// object, so the receipt is read again once the claim's lease ends.
func terminalAnswer(a *lanerepair.Answer) string {
	switch {
	case a.Phase == contracts.RepairPhaseToken:
		return ""
	case a.Status == http.StatusOK && a.TooLarge:
		return "too_large"
	case a.Status == http.StatusNotFound:
		return "not_found"
	case a.Status == http.StatusGone:
		return "gone"
	case a.Status == http.StatusUnprocessableEntity:
		return "unprocessable"
	}
	return ""
}

func unreadReceiptResult(status int, err error) string {
	if _, limited := githubapp.AsRateLimit(err); limited || status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	var refused *githubapp.StatusError
	if errors.As(err, &refused) {
		status = refused.Status
	}
	if errors.Is(err, githubapp.ErrNoInstallation) || status == http.StatusForbidden || status == http.StatusUnauthorized {
		return "denied"
	}
	return "unreadable"
}

// receiptClaim is a claim claimExpiredReceipt took: its generation, its end by this process's clock,
// whether it took over a claim whose lease had ended, and whether that claim's answer was stored.
type receiptClaim struct {
	gen       int64
	until     time.Time
	takenOver bool
	stored    bool
}

// claimExpiredReceipt takes the claim of d's object, read through copy through, for the claim's
// lease (ClaimLease, CIRepairClaimLease where 0). It creates the key's row, locks it, and then, in
// one statement whose snapshot starts after the lock, takes the claim only where no live claim
// holds it, no process of the release before serves (ci_receipt_repair_drained), the copy position
// is in d's epoch, a range in discovery admits d's copy (or the read is an interior one), and d is
// owed (ci_receipt_owes). A claim whose lease ended is taken over. It retries where the row is gone
// before the lock.
func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64, interior bool) (receiptClaim, bool, error) {
	lease := s.ClaimLease
	if lease <= 0 {
		lease = CIRepairClaimLease
	}
	k := claimKey(s.Publisher.CopyStream(), d)
	o := d.object
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return receiptClaim{}, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	locked := false
	for range 3 {
		if err := store.ExecLockWait(ctx, tx, `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`,
			k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head); err != nil {
			return receiptClaim{}, false, err
		}
		var gen int64
		err := tx.QueryRow(ctx, `select claim_gen from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			for update`, k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head).Scan(&gen)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return receiptClaim{}, false, err
		}
		locked = true
		break
	}
	if !locked {
		return receiptClaim{}, false, fmt.Errorf("CI receipt repair: the claim row of %s %d of %s was deleted three times before its lock",
			o.Kind, o.ID, o.Repo)
	}
	var c receiptClaim
	var left int64
	// The lease left is measured by the database before the commit; the deadline counts it from a
	// moment before the statement, so a slow statement or commit never moves it past the lease.
	start := time.Now()
	err = tx.QueryRow(ctx, `update ci_receipt_repairs r
		set claim_gen = nextval('ci_receipt_claim_gen'), claim_through = $9,
			claim_until = clock_timestamp() + $10::bigint * interval '1 microsecond', answer_stored_at = null,
			updated_at = clock_timestamp()
		from (select claim_through, answer_stored_at from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)) prior
		where (r.raw_stream, r.stream_epoch, r.repo, r.kind, r.object_id, r.context, r.attempt, r.head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			and (r.claim_through = 0 or r.claim_until <= clock_timestamp())
			and public.ci_receipt_repair_drained()
			and exists (select 1 from ci_event_positions p where p.durable = $11 and p.worker = 0 and p.stream_epoch = $2)
			and ($12 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $2 and l.phase in ('ready', 'finished')
				and $13 <= l.last_seq and ($13 >= l.first_seq or $1 = $14)))
			and exists (select 1 from ci_receipt_debts d
				where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
					(lower($15), $16, $4, $5, $6, $7, $2, $17)
					and d.raw_seq = $13 and d.raw_stream = $1
					and (d.status_created_at, coalesce(d.status_id, 0)) is not distinct from ($18::timestamptz, coalesce($19::bigint, 0))
					and (not $12 or (d.receipt_seq = $20 and d.receipt_seq > d.raw_seq))
					and public.ci_receipt_owes(d))
		returning r.claim_gen, (extract(epoch from r.claim_until - clock_timestamp()) * 1000000)::bigint,
			prior.claim_through > 0, prior.answer_stored_at is not null`,
		k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, through, lease.Microseconds(),
		copyPositionKey(k.stream), interior, d.rawSeq, cievidence.CopiesStream, o.Repo, o.HeadSHA, d.delivery,
		d.statusCreated, d.statusID, d.receiptSeq).Scan(&c.gen, &left, &c.takenOver, &c.stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return receiptClaim{}, false, nil
	}
	if err != nil {
		return receiptClaim{}, false, err
	}
	if s.beforeClaimCommit != nil {
		s.beforeClaimCommit()
	}
	if err := tx.Commit(ctx); err != nil {
		return receiptClaim{}, false, err
	}
	c.until = start.Add(time.Duration(left) * time.Microsecond)
	return c, true, nil
}
