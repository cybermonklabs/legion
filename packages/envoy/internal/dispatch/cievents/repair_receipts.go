//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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
	tag, err := tx.Exec(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through, receipt_seq, raw_stream, status_created_at, status_id, claim_versioned)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered, $12, $13, $15, $16, held.versioned
		from (
			select coalesce(max(claimed_through), 0) as claimed, coalesce(max(answered_through), 0) as answered,
				coalesce((array_agg(claim_versioned order by claimed_through desc, claim_versioned desc))[1], false) as versioned
			from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
				and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13
				and (status_created_at, coalesce(status_id, 0)) is not distinct from ($15::timestamptz, coalesce($16::bigint, 0))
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

const receiptReadsPerVersion = 3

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
				and (status_created_at is null or ($15::timestamptz is not null and (status_created_at < $15 or
					(status_created_at = $15 and $16::bigint is not null and coalesce(status_id, 0) <= $16))))
				and ((raw_stream = $9 and $10) or (raw_stream = $11 and $14) or
					(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
						where durable = $13 and worker = 0 and stream_epoch = $7)))
			returning delivery_guid, repo, head_sha, kind, object_id, context, attempt
		), recorded as (
			insert into ci_receipt_settlements
				(delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id)
			select distinct delivery_guid, repo, head_sha, kind, object_id, context, attempt, $15::timestamptz, $16::bigint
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
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream), coldStatus, newest, newestID).Scan(&settled)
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
	var claimedTo int64
	// A status receipt that names its status's version reads the REST status list first, which
	// names each status's id, so one request settles it (readStatusListFirst).
	var reader lanerepair.Reader
	if o.Kind == contracts.GithubStatusKind && d.statusCreated != nil {
		reader = readStatusListFirst
	}
	answer, sent, err := s.Publisher.ReadInEpochWith(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		if retained, err := s.copyRetained(ctx, d, boundary); err != nil || retained {
			return false, err
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary), interior)
		if claimed {
			claimedTo = int64(boundary)
		}
		return claimed, err
	}, reader)
	// A read the pass's request budget refused before it was sent counts as no read: the first
	// request, or the GraphQL read a status list without the context leads to.
	if claimedTo != 0 && (!sent || errors.Is(err, githubreads.ErrBudgetSpent)) {
		if releaseErr := s.releaseReceiptClaim(ctx, d, claimedTo, false); releaseErr != nil {
			err = errors.Join(err, &receiptDatabaseError{cause: releaseErr})
		}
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
	a := &answer.Answers[0]
	insufficient := false
	if a.Status == http.StatusOK && !a.TooLarge {
		matches, newest, newestID := receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body)
		if !matches {
			return sent, fmt.Errorf("unreadable: GitHub answer does not contain the receipted object")
		}
		insufficient = o.Kind == contracts.GithubStatusKind && !answerSettlesStatus(d.statusCreated, d.statusID, newest, newestID)
	}
	_, err = s.Publisher.PublishRead(ctx, answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
	if insufficient {
		if releaseErr := s.releaseReceiptClaim(ctx, d, claimedTo, true); releaseErr != nil {
			err = errors.Join(err, &receiptDatabaseError{cause: releaseErr})
		}
	}
	if a.Status != http.StatusOK || a.TooLarge {
		return sent, errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return sent, err
}

func (s *RepairStep) releaseReceiptClaim(ctx context.Context, d receiptDebt, claimedTo int64, read bool) error {
	o := d.object
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	tag, err := s.Pool.Exec(release, `update ci_receipt_debts set claimed_through = 0, claim_versioned = false,
			read_attempts = read_attempts + case when $10 then 1 else 0 end
		where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9
			and (status_created_at, coalesce(status_id, 0)) is not distinct from ($11::timestamptz, coalesce($12::bigint, 0))
			and (not $10 or (answered_through < raw_seq and read_attempts + 1 < $13))`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, claimedTo, s.Publisher.CopyStream(), read,
		d.statusCreated, d.statusID, receiptReadsPerVersion)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = s.Pool.Exec(release, `update ci_receipt_debts set recovery_checked = false
		where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and raw_stream = $8 and recovery_checked and answered_through < raw_seq
			and (status_created_at, coalesce(status_id, 0)) is not distinct from ($9::timestamptz, coalesce($10::bigint, 0))`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, s.Publisher.CopyStream(), d.statusCreated, d.statusID)
	return err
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

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64, interior bool) (bool, error) {
	o := d.object
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockReceiptObject(ctx, tx, fmt.Sprintf("ci-loss:%s:%d:%v", s.Publisher.CopyStream(), d.epoch, receiptObjectKey(o))); err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	tag, err := tx.Exec(ctx, `update ci_receipt_debts d set claimed_through = $9, claim_versioned = true
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4
			and d.context = $5 and d.attempt = $6 and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and d.raw_stream = $14
			and (d.status_created_at, coalesce(d.status_id, 0)) is not distinct from ($16::timestamptz, coalesce($17::bigint, 0))
			and exists (select 1 from ci_event_positions p where p.durable = $13 and p.worker = 0 and p.stream_epoch = $7)
			and ($11 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $7 and l.phase = 'ready'
				and $8 <= l.last_seq and ($8 >= l.first_seq or $14 = $15)))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = $1
				and (prior.kind <> 'status' or prior.head_sha = $2) and prior.kind = $3 and prior.object_id = $4
				and prior.context = $5 and prior.attempt = $6 and prior.stream_epoch = $7
				and prior.raw_stream = $14
				and (prior.status_created_at, coalesce(prior.status_id, 0)) is not distinct from ($16::timestamptz, coalesce($17::bigint, 0))
				and prior.claimed_through > 0 and prior.claimed_through >= $8)
			and not exists (select 1 from ci_event_parked p where p.delivery = $10 and p.kind = $3 and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				($1, $2, $3, $4, $5, $6, $7)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq
				and u.raw_stream = $14
				and (not $11 or (u.receipt_seq = $12 and u.receipt_seq > u.raw_seq)))`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, d.rawSeq, through, d.delivery, interior,
		d.receiptSeq, copyPositionKey(s.Publisher.CopyStream()), s.Publisher.CopyStream(), cievidence.CopiesStream,
		d.statusCreated, d.statusID)
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return true, nil
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, key)
}
