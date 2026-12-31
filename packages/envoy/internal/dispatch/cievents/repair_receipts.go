package cievents

import (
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

const learnsVersion = `(ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null)`

func applyReceipt(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	var applied Applied
	r := msg.Receipt
	rawStream := r.RawStream
	if rawStream == "" {
		rawStream = bus.Stream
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
	var claimed int64
	var inserted bool
	err := tx.QueryRow(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at, lease_through, answer_after,
			status_created_at, status_id, claim_versioned)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered, $12, $13, held.claimed_at,
			held.lease_through, held.answer_after, $15, $16, held.versioned
		from (
			select coalesce(max(c.claimed_through), 0) as claimed, max(c.claimed_at) as claimed_at,
				max(c.lease_through) as lease_through, max(c.answer_after) as answer_after,
				coalesce(bool_or(c.claim_versioned), false) as versioned,
				coalesce((select max(answered_through) from ci_receipt_debts where repo = $1 and head_sha = $3
					and kind = $4 and object_id = $5 and context = $6 and attempt = $7 and stream_epoch = $9
					and raw_stream = $13
					and ($4 <> 'status' or (status_created_at, coalesce(status_id, 0)) = ($15::timestamptz, coalesce($16::bigint, 0))
					or $15::timestamptz is null and status_created_at is null and claimed_through > 0 and not claim_versioned)), 0) as answered
			from (
				select claimed_through, claimed_at, lease_through, answer_after, claim_versioned
				from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
					and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13
					and ($4 <> 'status' or (status_created_at, coalesce(status_id, 0)) = ($15::timestamptz, coalesce($16::bigint, 0))
					or $15::timestamptz is null and status_created_at is null and claimed_through > 0 and not claim_versioned)
				order by claimed_through desc, claim_versioned desc, claimed_at asc nulls first
				limit 1
			) c
		) held
		where not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
			and not exists (
				select 1 from ci_receipt_debts o where o.repo = $1 and o.head_sha = $3 and o.kind = $4 and o.object_id = $5
					and o.context = $6 and o.attempt = $7 and o.delivery_guid = $8 and o.stream_epoch <> $9
					and o.raw_seq <= o.answered_through
					and ($15::timestamptz is null or (o.status_created_at is not null
						and (o.status_created_at, nullif(o.status_id, 0)) >= ($15, coalesce($16::bigint, 0)))))
			and not exists (
				select 1 from ci_receipt_settlements s where s.delivery_guid = $8 and s.repo = $1 and s.head_sha = $3
					and s.kind = $4 and s.object_id = $5 and s.context = $6 and s.attempt = $7
					and ($15::timestamptz is null or (s.status_created_at is not null
						and (s.status_created_at, nullif(s.status_id, 0)) >= ($15, coalesce($16::bigint, 0)))))
		on conflict (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid) do update
			set raw_seq = least(ci_receipt_debts.raw_seq, excluded.raw_seq),
				receipt_seq = case when excluded.raw_seq < ci_receipt_debts.raw_seq then excluded.receipt_seq else ci_receipt_debts.receipt_seq end,
				status_created_at = coalesce(ci_receipt_debts.status_created_at, excluded.status_created_at),
				status_id = coalesce(ci_receipt_debts.status_id, excluded.status_id),
				answered_through = case when `+learnsVersion+` then 0 else ci_receipt_debts.answered_through end,
				claimed_through = case when `+learnsVersion+` then 0 else ci_receipt_debts.claimed_through end,
				claimed_at = case when `+learnsVersion+` then null else ci_receipt_debts.claimed_at end,
				lease_through = case when `+learnsVersion+` then null else ci_receipt_debts.lease_through end,
				answer_after = case when `+learnsVersion+` then null else ci_receipt_debts.answer_after end,
				claim_versioned = ci_receipt_debts.claim_versioned and not (`+learnsVersion+`),
				recovery_checked = ci_receipt_debts.recovery_checked and not (`+learnsVersion+`)
			where $14 and ci_receipt_debts.raw_stream = excluded.raw_stream
				and (excluded.raw_seq < ci_receipt_debts.raw_seq or `+learnsVersion+`)
		returning claimed_through, xmax = 0`,
		strings.ToLower(r.Repository.FullName), int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID),
		r.Context, attempt, r.DeliveryGUID, r.RawEpoch, int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream,
		rawStream == cievidence.CopiesStream, statusCreated, statusID).Scan(&claimed, &inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return applied, nil
	}
	if err != nil {
		return applied, err
	}
	applied = Applied{Repo: strings.ToLower(r.Repository.FullName), SHA: r.HeadSHA, Changed: true}
	if claimed == 0 || !inserted {
		return applied, nil
	}
	object := lanerepair.Object{Kind: r.Kind, Repo: strings.ToLower(r.Repository.FullName), HeadSHA: r.HeadSHA,
		ID: int64(r.ObjectID), Attempt: int(attempt), Name: r.Context}
	if err := lockReceiptObject(ctx, tx, receiptLockKey(rawStream, r.RawEpoch, object)); err != nil {
		return applied, err
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return applied, err
	}
	_, err = tx.Exec(ctx, `update ci_receipt_debts n set (claimed_through, claimed_at, lease_through, answer_after, claim_versioned) = (
			select coalesce(max(c.claimed_through), 0), max(c.claimed_at), max(c.lease_through), max(c.answer_after),
				coalesce(bool_or(c.claim_versioned), false) from (
				select o.claimed_through, o.claimed_at, o.lease_through, o.answer_after, o.claim_versioned
				from ci_receipt_debts o where o.repo = n.repo and o.head_sha = n.head_sha and o.kind = n.kind
					and o.object_id = n.object_id and o.context = n.context and o.attempt = n.attempt
					and o.stream_epoch = n.stream_epoch and o.raw_stream = n.raw_stream
					and `+claimCovers("o", "n")+`
					and (o.delivery_guid, o.raw_seq) <> (n.delivery_guid, n.raw_seq)
				order by o.claimed_through desc, o.claim_versioned desc, o.claimed_at asc nulls first
				limit 1
			) c)
		where n.repo = $1 and n.head_sha = $2 and n.kind = $3 and n.object_id = $4 and n.context = $5 and n.attempt = $6
			and n.stream_epoch = $7 and n.raw_stream = $8 and n.delivery_guid = $9 and n.raw_seq = $10`,
		object.Repo, r.HeadSHA, r.Kind, int64(r.ObjectID), r.Context, attempt, r.RawEpoch, rawStream, r.DeliveryGUID,
		int64(r.RawSequence))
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

func applyReceiptGaps(records []headRecord) {
	for i := range records {
		record := &records[i]
		for j, name := range record.lane.receiptContexts {
			record.Missing = append(record.Missing, Gap{
				Name:       name,
				Reason:     GapCICopyNotApplied,
				FromStatus: record.lane.receiptFromStatus[j],
			})
			if name != "" {
				record.Statuses = slices.DeleteFunc(record.Statuses, func(st cievidence.Status) bool { return strings.EqualFold(st.Context, name) })
			}
		}
	}
}

func finishReceipt(ctx context.Context, tx pgx.Tx, msg Message, applied []Applied) error {
	r := msg.Repair
	if r == nil || !r.IsRead() || r.Status != http.StatusOK || r.Phase == contracts.RepairPhaseToken || r.TooLarge ||
		r.BoundaryEpoch <= 0 || r.Boundary > math.MaxInt64 || len(r.Body) == 0 {
		return nil
	}
	legacy := r.BoundaryEpoch == msg.StreamEpoch && r.Boundary < msg.StreamSeq
	dedicated := r.Need == receiptNeed
	coldStatus := r.Reason == contracts.RepairColdStart && r.Kind == contracts.GithubStatusKind
	if !legacy && !dedicated && !coldStatus {
		return nil
	}
	i := slices.IndexFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA })
	if i < 0 {
		return nil
	}
	matches, newest, newestID := receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body)
	if !matches {
		return nil
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return err
	}
	last := newest != nil && newestID == nil && lastOfItsSecond(*newest, r.ReadAt)
	var settled int
	err := tx.QueryRow(ctx, `with settled as (
			update ci_receipt_debts d set answered_through = greatest(answered_through, $8)
			where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and raw_seq <= $8
				and (answered_through < $8 or not exists (
					select from ci_receipt_settlements s where
						(s.delivery_guid, s.repo, s.head_sha, s.kind, s.object_id, s.context, s.attempt) =
						(d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
						and ($15::timestamptz is null or
							(s.status_created_at, coalesce(s.status_id, 0)) >= ($15, coalesce($16::bigint, 0)))))
				and (status_created_at is null and (kind <> 'status' or not $12 or received_at <= $18)
					or $15::timestamptz is not null and (status_created_at < $15 or
						(status_created_at = $15 and ($17 or $16::bigint is not null and coalesce(status_id, 0) <= $16))))
				and ((raw_stream = $9 and $10) or (raw_stream = $11 and $14) or
					(raw_stream = $11 and $12 and exists (select 1 from ci_event_positions
						where durable = $13 and worker = 0 and stream_epoch = $7)))
			returning delivery_guid, repo, head_sha, kind, object_id, context, attempt,
				case when $17 and status_created_at = $15 then status_id else $16::bigint end as proved_id
		), recorded as (
			insert into ci_receipt_settlements
				(delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id)
			select distinct delivery_guid, repo, head_sha, kind, object_id, context, attempt, $15::timestamptz, proved_id
			from settled
			on conflict (delivery_guid, repo, head_sha, kind, object_id, context, attempt) do update
				set status_created_at = excluded.status_created_at, status_id = excluded.status_id
				where excluded.status_created_at is not null
					and (ci_receipt_settlements.status_created_at is null
						or (excluded.status_created_at, coalesce(excluded.status_id, 0)) >
							(ci_receipt_settlements.status_created_at, coalesce(ci_receipt_settlements.status_id, 0)))
		)
		select count(*) from settled`,
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary),
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream), coldStatus, newest, newestID,
		last, r.ReadAt.Add(-sameSecondWait)).Scan(&settled)
	if err == nil && settled > 0 {
		applied[i].Changed = true
	}
	return err
}

// SettleReceiptsByStatusVersion marks tx as one that follows the status-version rule of status
// receipts. The database refuses to move the answer of a receipt row that names a status version
// in any other transaction, so a Dispatch rolled back past this release cannot settle it, and it
// marks a claim written in any other transaction as one this release did not make, so the loss
// pass takes such a claim back from a row that names a status version.
func SettleReceiptsByStatusVersion(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('dispatch.ci_receipt_rule', 'status_version', true)`)
	return err
}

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

func answersReceipt(o lanerepair.Object, body json.RawMessage) bool {
	matches, _, _ := receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, body)
	return matches
}

var errNotInTheAnswer = errors.New("unreadable: GitHub answer does not contain the receipted object")

type receiptDatabaseError struct {
	cause error
}

func (e *receiptDatabaseError) Error() string {
	return e.cause.Error()
}

func (e *receiptDatabaseError) Unwrap() error {
	return e.cause
}

func (s *RepairStep) readExpiredReceipt(ctx context.Context, r *installationReads, d receiptDebt, interior bool) (bool, error) {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64, readAt time.Time) (bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		if retained, err := s.copyRetained(ctx, d, boundary); err != nil || retained {
			return false, err
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary), readAt, interior)
		if claimed {
			claimedTo = int64(boundary)
		}
		return claimed, err
	})
	_, limited := githubapp.AsRateLimit(err)
	if limited {
		r.stopped.Store(true)
	}
	if (!sent || limited) && claimedTo != 0 {
		err = errors.Join(err, s.giveClaimsBack(ctx, d.epoch, claimedTo, []lanerepair.Object{o}))
	}
	if err != nil {
		return sent, fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return false, nil
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return true, fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !answersReceipt(o, a.Body) {
		return true, errNotInTheAnswer
	}
	fields := lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed}
	if a.Status < http.StatusInternalServerError {
		var answers []storedAnswer
		if answers, err = s.prepared(answer, fields); err == nil {
			err = s.storeAndPublish(ctx, r, d.epoch, claimedTo, answers, nil)
		}
	} else if err = s.streamRoom(ctx, &r.pass.lostStop); err == nil {
		var acks []bus.StoredAck
		acks, err = s.Publisher.PublishRead(ctx, answer, fields)
		r.counts.lostBytes.Add(bytesOf(acks))
	}
	if a.Status != http.StatusOK || a.TooLarge {
		return true, errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return true, err
}

func bytesOf(acks []bus.StoredAck) (bytes int64) {
	for _, ack := range acks {
		bytes += int64(ack.Bytes)
	}
	return bytes
}

const claimedObjects = `unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[]) with ordinality
	as a(repo, head_sha, kind, object_id, context, attempt, n)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.stream_epoch = $7 and d.claimed_through = $8 and d.raw_stream = $9`

func (s *RepairStep) leaseClaimsIn(ctx context.Context, tx pgx.Tx, epoch, through int64, answered, unanswered []lanerepair.Object) error {
	_, err := tx.Exec(ctx, `update ci_receipt_debts d set lease_through = $8,
		claimed_at = case when a.n <= $10 then 'infinity' else clock_timestamp() end
		from `+claimedObjects, append(s.claimsOf(slices.Concat(answered, unanswered), epoch, through), len(answered))...)
	return err
}

func (s *RepairStep) giveClaimsBack(ctx context.Context, epoch, through int64, objects []lanerepair.Object) error {
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	if err := pgx.BeginFunc(release, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(release, tx, epoch, objects); err != nil {
			return err
		}
		if err := SettleReceiptsByStatusVersion(release, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(release, `update ci_receipt_debts d set claimed_through = 0, claim_versioned = false, claimed_at = null,
			lease_through = null, answer_after = null from `+claimedObjects, s.claimsOf(objects, epoch, through)...); err != nil {
			return err
		}
		_, err := s.openSkipped(release, tx, epoch, objects, slices.Repeat([]int64{through}, len(objects)))
		return err
	}); err != nil {
		return &receiptDatabaseError{cause: err}
	}
	return nil
}

func (s *RepairStep) claimsOf(objects []lanerepair.Object, epoch, through int64) []any {
	return append(objectColumns(objects), epoch, through, s.Publisher.CopyStream())
}

func objectColumns(objects []lanerepair.Object) []any {
	repos, shas, kinds, names := make([]string, len(objects)), make([]string, len(objects)), make([]string, len(objects)), make([]string, len(objects))
	ids, attempts := make([]int64, len(objects)), make([]int32, len(objects))
	for i, o := range objects {
		repos[i], shas[i], kinds[i], ids[i], names[i], attempts[i] = o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, int32(o.Attempt)
	}
	return []any{repos, shas, kinds, ids, names, attempts}
}

const openSkippedReceipts = `update ci_receipt_debts d set recovery_checked = false
	from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[])
		as a(repo, head_sha, kind, object_id, context, attempt, through)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.raw_seq <= a.through and d.stream_epoch = $8 and d.raw_stream = $9
		and d.recovery_checked and d.raw_seq > d.answered_through
	returning d.raw_seq, coalesce(d.receipt_seq, 0), d.delivery_guid`

func (s *RepairStep) openSkipped(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object, through []int64) ([]lossPosition, error) {
	return collect(ctx, tx, openSkippedReceipts, (*lossPosition).columns, append(objectColumns(objects), through, epoch, s.Publisher.CopyStream())...)
}

func (p *lossPosition) columns() []any { return []any{&p.raw, &p.receipt, &p.guid} }

const timeOlderClaims = `update ci_receipt_debts set claimed_at = clock_timestamp(), lease_through = claimed_through, answer_after = null
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
		and (claimed_at is null or lease_through is distinct from claimed_through)`

const lapsedClaims = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	from ci_receipt_debts
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
	group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	having bool_or(lease_through = claimed_through and claimed_at < clock_timestamp() - $2::bigint * interval '1 microsecond')
	order by min(claimed_at) filter (where lease_through = claimed_through), repo, head_sha, kind, object_id, context, attempt,
		stream_epoch, claimed_through`

const freeLapsedClaims = `update ci_receipt_debts d set claimed_through = 0, claim_versioned = false, claimed_at = null,
		lease_through = null, answer_after = null
	from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[])
		as a(repo, head_sha, kind, object_id, context, attempt, through)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.stream_epoch = $8 and d.raw_stream = $9 and d.claimed_through = a.through
		and d.claimed_through > d.answered_through
		and (d.lease_through is distinct from d.claimed_through or d.claimed_at is null
			or d.claimed_at < clock_timestamp() - $10::bigint * interval '1 microsecond')
	returning d.raw_seq, coalesce(d.receipt_seq, 0), d.delivery_guid`

const claimsPerRelease = 100

const partsOfAPass = 4

func (s *RepairStep) claimLease() time.Duration {
	if s.ClaimLease > 0 {
		return s.ClaimLease
	}
	return CIRepairClaimLease
}

type lapsedClaim struct {
	object  lanerepair.Object
	epoch   int64
	through int64
}

func (s *RepairStep) releaseLapsedClaims(ctx context.Context) error {
	stream := s.Publisher.CopyStream()
	if _, err := s.Pool.Exec(ctx, timeOlderClaims, stream); err != nil {
		return err
	}
	claims, err := collect(ctx, s.Pool, lapsedClaims, func(c *lapsedClaim) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through}
	}, stream, s.claimLease().Microseconds())
	if err != nil || len(claims) == 0 {
		return err
	}
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / partsOfAPass)
	}
	released := 0
	for len(claims) != 0 && (until.IsZero() || time.Now().Before(until)) {
		n := 1
		for n < min(len(claims), claimsPerRelease) && claims[n].epoch == claims[0].epoch {
			n++
		}
		if err := s.freeClaims(ctx, claims[:n]); err != nil {
			s.log().Warn("dispatch ci loss recovery: lapsed claims stay for the next pass", "claims", n, "error", err)
		} else {
			released += n
		}
		claims = claims[n:]
	}
	s.log().Info("dispatch ci loss recovery: released lapsed claims", "claims", released, "waiting", len(claims))
	return nil
}

func (s *RepairStep) freeClaims(ctx context.Context, claims []lapsedClaim) error {
	epoch, objects, through := claims[0].epoch, make([]lanerepair.Object, len(claims)), make([]int64, len(claims))
	for i, c := range claims {
		objects[i], through[i] = c.object, c.through
	}
	write, cancel := context.WithTimeout(ctx, receiptReleaseTimeout)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(write, tx, epoch, objects); err != nil {
			return err
		}
		if err := SettleReceiptsByStatusVersion(write, tx); err != nil {
			return err
		}
		released, err := collect(write, tx, freeLapsedClaims, (*lossPosition).columns,
			append(objectColumns(objects), through, epoch, s.Publisher.CopyStream(), s.claimLease().Microseconds())...)
		if err != nil {
			return err
		}
		opened, err := s.openSkipped(write, tx, epoch, objects, through)
		if err != nil {
			return err
		}
		return rewindLossCursors(write, tx, s.Publisher.CopyStream(), epoch, append(released, opened...))
	})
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

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64, readAt time.Time, interior bool) (bool, error) {
	claimed := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(ctx, tx, d.epoch, []lanerepair.Object{d.object}); err != nil {
			return err
		}
		places, err := s.claimReceiptsIn(ctx, tx, []receiptDebt{d}, through, readAt, interior, 0)
		claimed = len(places) != 0
		return err
	})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return claimed, nil
}

func (s *RepairStep) claimPage(ctx context.Context, debts []receiptDebt, through int64, readAt time.Time, interior bool) (claimed, busy []int, err error) {
	epoch, stream := debts[0].epoch, s.Publisher.CopyStream()
	keys := make([]string, len(debts))
	for i, d := range debts {
		keys[i] = receiptLockKey(stream, epoch, d.object)
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		type lock struct {
			place int
			taken bool
		}
		locks, err := collect(ctx, tx, `select n::int - 1, pg_try_advisory_xact_lock(hashtextextended(k, 0))
			from unnest($1::text[]) with ordinality as t(k, n)`, func(l *lock) []any { return []any{&l.place, &l.taken} }, keys)
		if err != nil {
			return err
		}
		var free []receiptDebt
		var places []int
		for _, l := range locks {
			if l.taken {
				free, places = append(free, debts[l.place]), append(places, l.place)
			} else {
				busy = append(busy, l.place)
			}
		}
		if len(free) == 0 {
			return nil
		}
		taken, err := s.claimReceiptsIn(ctx, tx, free, through, readAt, interior, s.claimLease())
		for _, i := range taken {
			claimed = append(claimed, places[i])
		}
		return err
	})
	if err != nil {
		return nil, nil, &receiptDatabaseError{cause: err}
	}
	return claimed, busy, nil
}

func (s *RepairStep) claimReceiptsIn(ctx context.Context, tx pgx.Tx, debts []receiptDebt, through int64, readAt time.Time, interior bool,
	leaseGone time.Duration) ([]int, error) {
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return nil, err
	}
	objects := make([]lanerepair.Object, len(debts))
	raws, receipts, deliveries := make([]int64, len(debts)), make([]int64, len(debts)), make([]string, len(debts))
	for i, d := range debts {
		objects[i], raws[i], receipts[i], deliveries[i] = d.object, d.rawSeq, d.receiptSeq, d.delivery
	}
	stream := s.Publisher.CopyStream()
	places, err := collect(ctx, tx, `with claim_time as materialized (select clock_timestamp() as stamp)
		update ci_receipt_debts d set claimed_through = $11, claim_versioned = true, claimed_at = claim_time.stamp - $15::bigint * interval '1 microsecond',
			lease_through = $11, answer_after = claim_time.stamp
		from claim_time, unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[], $8::bigint[], $9::text[])
			with ordinality as a(repo, head_sha, kind, object_id, context, attempt, raw_seq, receipt_seq, delivery, n)
		where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id
			and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = $10 and d.claimed_through < d.raw_seq and d.raw_seq <= $11
			and d.raw_stream = $13 and `+dueReceipt("d", "$16")+`
			and exists (select 1 from ci_event_positions p where p.durable = $12 and p.worker = 0 and p.stream_epoch = $10)
			and ($14 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $10 and l.phase = 'ready'
				and a.raw_seq <= l.last_seq and (a.raw_seq >= l.first_seq or $13 = '`+cievidence.CopiesStream+`')))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = a.repo
				and (prior.kind <> 'status' or prior.head_sha = a.head_sha) and prior.kind = a.kind and prior.object_id = a.object_id
				and prior.context = a.context and prior.attempt = a.attempt and prior.stream_epoch = $10
				and prior.raw_stream = $13 and `+claimCovers("prior", "d")+`
				and prior.claimed_through > 0 and prior.claimed_through >= d.raw_seq)
			and not exists (select 1 from ci_event_parked p where p.delivery = a.delivery and p.kind = a.kind and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				(a.repo, a.head_sha, a.kind, a.object_id, a.context, a.attempt, $10)
				and u.raw_seq = a.raw_seq and u.delivery_guid = a.delivery and u.claimed_through < u.raw_seq
				and u.raw_stream = $13
				and (not $14 or (u.receipt_seq = a.receipt_seq and u.receipt_seq > u.raw_seq)))
		returning a.n::int - 1`, func(place *int) []any { return []any{place} },
		append(objectColumns(objects), raws, receipts, deliveries, debts[0].epoch, through, copyPositionKey(stream), stream, interior,
			leaseGone.Microseconds(), readAt.Add(-sameSecondWait))...)
	slices.Sort(places)
	return slices.Compact(places), err
}

func dueReceipt(receipt, late string) string {
	return strings.NewReplacer("receipt.", receipt+".", "$late", late).Replace(`(receipt.kind <> 'status'
		or coalesce(receipt.status_created_at, receipt.received_at) <= $late
		or exists (select 1 from ci_commit_statuses later where lower(later.repo) = receipt.repo
			and later.head_sha = receipt.head_sha and later.context = receipt.context
			and later.created_at > receipt.status_created_at))`)
}

func claimCovers(claimed, other string) string {
	return strings.NewReplacer("$a", claimed, "$b", other).Replace(`($b.kind <> 'status'
		or ($a.status_created_at, coalesce($a.status_id, 0)) = ($b.status_created_at, coalesce($b.status_id, 0))
		or ($a.status_created_at is null and $b.status_created_at is null and not $a.claim_versioned))`)
}

func inLossRange(receipt, lossRange string) string {
	return fmt.Sprintf(`%[1]s.raw_seq <= %[2]s.last_seq and (%[1]s.raw_seq >= %[2]s.first_seq or %[1]s.raw_stream = '%[3]s')`,
		receipt, lossRange, cievidence.CopiesStream)
}

func (s *RepairStep) lockReceiptObjects(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object) error {
	keys := make([]string, len(objects))
	for i, o := range objects {
		keys[i] = receiptLockKey(s.Publisher.CopyStream(), epoch, o)
	}
	slices.Sort(keys)
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended(k,0)) from unnest($1::text[]) as t(k)`, slices.Compact(keys))
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, key)
}

const receiptReleaseTimeout = 10 * time.Second

func receiptLockKey(stream string, epoch int64, o lanerepair.Object) string {
	return fmt.Sprintf("ci-loss:%s:%d:%v", stream, epoch, receiptObjectKey(o))
}
