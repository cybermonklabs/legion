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

func claimKey(stream string, d receiptDebt) repairKey {
	o := receiptObjectKey(d.object)
	return repairKey{stream: stream, epoch: d.epoch, repo: strings.ToLower(o.Repo), kind: o.Kind, id: o.ID,
		context: o.Name, attempt: int64(o.Attempt), head: o.HeadSHA}
}

func (k repairKey) args() []any {
	return []any{k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head}
}

func lockRepairKeys(ctx context.Context, tx pgx.Tx, keys []repairKey) error {
	keys = slices.Clone(keys)
	slices.SortFunc(keys, repairKey.compare)
	keys = slices.CompactFunc(keys, func(a, b repairKey) bool { return a.compare(b) == 0 })
	for _, k := range keys {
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

func (s *RepairStep) releaseClaim(ctx context.Context, d receiptDebt, gen int64, unsent *receiptClaim) error {
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	k := claimKey(s.Publisher.CopyStream(), d)
	var priorAttempted *int64
	var through, priorClaimedThrough int64
	var priorClaimVersioned bool
	if unsent != nil {
		priorAttempted = &unsent.priorAttempted
		through, priorClaimedThrough, priorClaimVersioned = unsent.through, unsent.priorClaimedThrough, unsent.priorClaimVersioned
	}
	const releaseSQL = `with released as (
		update ci_receipt_repairs
		set claim_through = 0, claim_until = null, answer_stored_at = null, updated_at = clock_timestamp(),
			attempted_through = coalesce($10::bigint, attempted_through)
		where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			and claim_gen = $9 and claim_through > 0
		returning 1
	)
	update ci_receipt_debts d set claimed_through = $16, claim_versioned = $17
	where $10 is not null and exists (select from released)
		and (d.raw_stream, d.stream_epoch, d.repo, d.kind, d.object_id, d.context, d.attempt, d.head_sha, d.delivery_guid) =
			($1, $2, $3, $4, $5, $6, $7, $11, $12)
		and (d.status_created_at, coalesce(d.status_id, 0)) is not distinct from ($13::timestamptz, coalesce($14::bigint, 0))
		and d.claimed_through = $15 and d.claim_versioned`
	args := append(k.args(), gen, priorAttempted, d.object.HeadSHA, d.delivery, d.statusCreated, d.statusID,
		through, priorClaimedThrough, priorClaimVersioned)
	if unsent == nil || d.statusCreated == nil {
		_, err := s.Pool.Exec(release, releaseSQL, args...)
		return err
	}
	return pgx.BeginFunc(release, s.Pool, func(tx pgx.Tx) error {
		if err := SettleReceiptsByStatusVersion(release, tx); err != nil {
			return err
		}
		_, err := tx.Exec(release, releaseSQL, args...)
		return err
	})
}

func endReceipt(ctx context.Context, tx pgx.Tx, k repairKey, head string, statusCreated *time.Time, statusID *int64, boundary int64, reason string) error {
	_, err := tx.Exec(ctx, `insert into ci_receipt_ends (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context,
			attempt, status_at, status_id, ended_through, ended_reason)
		values ($1, $2, lower($3), $4, $5, $6, $7, $8, coalesce($9::timestamptz, '-infinity'), coalesce($10::bigint, 0), $11, $12)
		on conflict (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context, attempt, status_at, status_id) do update
			set ended_through = greatest(ci_receipt_ends.ended_through, excluded.ended_through),
				ended_reason = case when ci_receipt_ends.ended_through = 0 then excluded.ended_reason else ci_receipt_ends.ended_reason end,
				updated_at = clock_timestamp()`,
		k.stream, k.epoch, k.repo, head, k.kind, k.id, k.context, k.attempt, statusCreated, statusID, boundary, reason)
	return err
}

func (s *RepairStep) recordUnproved(ctx context.Context, d receiptDebt, gen, boundary int64) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	ended, err := s.countUnproved(write, s.Pool, d, gen, boundary)
	if err != nil || !ended {
		return err
	}
	return s.releaseClaim(ctx, d, gen, nil)
}

func (s *RepairStep) countUnproved(ctx context.Context, q store.Queryer, d receiptDebt, gen, boundary int64) (bool, error) {
	o := d.object
	var ended bool
	err := q.QueryRow(ctx, `insert into ci_receipt_ends (raw_stream, stream_epoch, repo, head_sha, kind, object_id, context,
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
		return false, nil
	}
	return ended, err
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
	// A proof starts the miss count of a status version again (restarted) only where its boundary
	// reaches every receipt of that version, each of which it then covers.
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
				and not exists (select from ci_receipt_debts d
					where (d.raw_stream, d.stream_epoch, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt) =
							(e.raw_stream, e.stream_epoch, e.repo, e.head_sha, e.kind, e.object_id, e.context, e.attempt)
						and (coalesce(d.status_created_at, '-infinity'), coalesce(d.status_id, 0)) = (e.status_at, e.status_id)
						and d.raw_seq > $9)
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

type receiptDatabaseError struct {
	cause error
}

func (e *receiptDatabaseError) Error() string {
	return e.cause.Error()
}

func (e *receiptDatabaseError) Unwrap() error {
	return e.cause
}

func (s *RepairStep) readExpiredReceipt(ctx context.Context, d receiptDebt, interior bool) (bool, error) {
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
	// A refused first request gives back its boundary. A request GitHub may have received
	// keeps its boundary even if the answer is lost or the lease expires.
	if claim.gen != 0 && !sent {
		if releaseErr := s.releaseClaim(ctx, d, claim.gen, &claim); releaseErr != nil {
			err = errors.Join(err, &receiptDatabaseError{cause: releaseErr})
		}
	} else if sent && claim.takenOver {
		reason := "lease"
		if claim.stored {
			reason = "stored_answer"
		}
		s.Rereads.Inc([2]string{"reason", reason})
	}
	if err != nil {
		return sent, fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return false, nil
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return sent, fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	boundary := int64(answer.Boundary)
	a := &answer.Answers[0]
	ok := a.Status == http.StatusOK && !a.TooLarge && a.Phase != contracts.RepairPhaseToken
	insufficient := false
	if ok {
		matches, newest, newestID := receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body)
		if !matches {
			unread := fmt.Errorf("unreadable: GitHub answer does not contain the receipted object")
			if unprovedErr := s.recordUnproved(ctx, d, claim.gen, boundary); unprovedErr != nil {
				unread = errors.Join(unread, &receiptDatabaseError{cause: unprovedErr})
			}
			return sent, unread
		}
		insufficient = o.Kind == contracts.GithubStatusKind && !answerSettlesStatus(d.statusCreated, d.statusID, newest, newestID)
	}
	inputs, err := s.Publisher.Prepare(answer, lanerepair.Fields{Reason: contracts.RepairOverdue,
		Need: receiptNeed, ClaimGeneration: claim.gen})
	if err != nil {
		return sent, err
	}
	in := inputs[0]
	if !ok {
		in.Body = nil
	}
	pending, err := s.stageRepairAnswer(ctx, d, in, insufficient)
	if err != nil {
		return sent, &receiptDatabaseError{cause: err}
	}
	if pending == nil {
		return sent, nil
	}
	published, err := s.publishStagedAnswer(ctx, *pending, in)
	if err != nil {
		return sent, err
	}
	if !ok || published.TooLarge {
		return sent, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status)
	}
	return sent, nil
}

func terminalAnswer(a contracts.RepairInput) string {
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

type receiptClaim struct {
	gen                 int64
	through             int64
	priorAttempted      int64
	priorClaimedThrough int64
	priorClaimVersioned bool
	until               time.Time
	takenOver           bool
	stored              bool
}

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64, interior bool) (receiptClaim, bool, error) {
	lease := s.ClaimLease
	if lease <= 0 {
		lease = CIRepairClaimLease
	}
	k := claimKey(s.Publisher.CopyStream(), d)
	o := d.object
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return receiptClaim{}, false, &receiptDatabaseError{cause: err}
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`,
		fmt.Sprintf("ci-loss:%s:%d:%v", k.stream, k.epoch, receiptObjectKey(o))); err != nil {
		return receiptClaim{}, false, &receiptDatabaseError{cause: err}
	}
	locked := false
	for range 3 {
		if err := store.ExecLockWait(ctx, tx, `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key)
			values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`,
			k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head); err != nil {
			return receiptClaim{}, false, &receiptDatabaseError{cause: err}
		}
		var gen int64
		err := tx.QueryRow(ctx, `select claim_gen from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			for update`, k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head).Scan(&gen)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return receiptClaim{}, false, &receiptDatabaseError{cause: err}
		}
		locked = true
		break
	}
	if !locked {
		return receiptClaim{}, false, &receiptDatabaseError{cause: fmt.Errorf(
			"CI receipt repair: the claim row of %s %d of %s was deleted three times before its lock", o.Kind, o.ID, o.Repo)}
	}
	if d.statusCreated != nil {
		if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
			return receiptClaim{}, false, &receiptDatabaseError{cause: err}
		}
	}
	c := receiptClaim{through: through}
	var left int64
	start := time.Now()
	err = tx.QueryRow(ctx, `with receipt as (
		select d.claimed_through, d.claim_versioned from ci_receipt_debts d
		where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
			(lower($15), $16, $4, $5, $6, $7, $2, $17)
			and d.raw_seq = $13 and d.raw_stream = $1
			and (d.status_created_at, coalesce(d.status_id, 0)) is not distinct from ($18::timestamptz, coalesce($19::bigint, 0))
			and (not $12 or (d.receipt_seq = $20 and d.receipt_seq > d.raw_seq))
			and not public.ci_receipt_legacy_attempted(d)
			and public.ci_receipt_owes(d)
		for no key update
	), taken as (
		update ci_receipt_repairs r
		set claim_gen = nextval('ci_receipt_claim_gen'), claim_through = $9,
			attempted_through = $9,
			claim_until = clock_timestamp() + $10::bigint * interval '1 microsecond', answer_stored_at = null,
			updated_at = clock_timestamp()
		from (select claim_through, answer_stored_at, attempted_through from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)) prior
		cross join receipt
		where (r.raw_stream, r.stream_epoch, r.repo, r.kind, r.object_id, r.context, r.attempt, r.head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
			and (r.claim_through = 0 or r.claim_until <= clock_timestamp())
			and r.attempted_through < $13
			and not exists (select from ci_repair_outbox
				where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8))
			and public.ci_receipt_repair_drained()
			and exists (select 1 from ci_event_positions p where p.durable = $11 and p.worker = 0 and p.stream_epoch = $2)
			and ($12 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $2 and l.phase in ('ready', 'finished')
				and $13 <= l.last_seq and ($13 >= l.first_seq or $1 = $14)))
		returning r.claim_gen, r.claim_until, prior.claim_through > 0 as taken_over,
			prior.answer_stored_at is not null as stored, prior.attempted_through, receipt.claimed_through, receipt.claim_versioned
	)
	update ci_receipt_debts d set claimed_through = $9, claim_versioned = true
	from taken
	where (d.raw_stream, d.stream_epoch, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid) =
		($1, $2, lower($15), $16, $4, $5, $6, $7, $17)
	returning taken.claim_gen, (extract(epoch from taken.claim_until - clock_timestamp()) * 1000000)::bigint,
		taken.taken_over, taken.stored, taken.attempted_through, taken.claimed_through, taken.claim_versioned`,
		k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, through, lease.Microseconds(),
		copyPositionKey(k.stream), interior, d.rawSeq, cievidence.CopiesStream, o.Repo, o.HeadSHA, d.delivery,
		d.statusCreated, d.statusID, d.receiptSeq).Scan(&c.gen, &left, &c.takenOver, &c.stored, &c.priorAttempted,
		&c.priorClaimedThrough, &c.priorClaimVersioned)
	if errors.Is(err, pgx.ErrNoRows) {
		return receiptClaim{}, false, nil
	}
	if err != nil {
		return receiptClaim{}, false, &receiptDatabaseError{cause: err}
	}
	if s.beforeClaimCommit != nil {
		s.beforeClaimCommit()
	}
	if err := tx.Commit(ctx); err != nil {
		return receiptClaim{}, false, &receiptDatabaseError{cause: err}
	}
	c.until = start.Add(time.Duration(left) * time.Microsecond)
	return c, true, nil
}
