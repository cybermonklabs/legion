//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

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
	rawStream := r.RawStream
	if rawStream == "" {
		rawStream = bus.Stream // Decode accepts the legacy receipt only on this transport.
	}
	// A receipt inherits its object's claim whole, from one receipt of the object: the one with the
	// greatest claimed_through, and of those the earliest claimed_at, no time first. claimed_at,
	// lease_through and answer_after belong to that claimed_through, so a claim's boundary never meets
	// another claim's times. The aggregate over that one row turns no row into no claim.
	var claimed int64
	err := tx.QueryRow(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at, lease_through, answer_after)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered, $12, $13, held.claimed_at,
			held.lease_through, held.answer_after
		from (
			select coalesce(max(c.claimed_through), 0) as claimed, max(c.claimed_at) as claimed_at,
				max(c.lease_through) as lease_through, max(c.answer_after) as answer_after,
				coalesce((select max(answered_through) from ci_receipt_debts where repo = $1 and head_sha = $3
					and kind = $4 and object_id = $5 and context = $6 and attempt = $7 and stream_epoch = $9
					and raw_stream = $13), 0) as answered
			from (
				select claimed_through, claimed_at, lease_through, answer_after
				from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
					and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13
				order by claimed_through desc, claimed_at asc nulls first
				limit 1
			) c
		) held
		where not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
		on conflict do nothing
		returning claimed_through`,
		strings.ToLower(r.Repository.FullName), int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID),
		r.Context, attempt, r.DeliveryGUID, r.RawEpoch, int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return applied, nil
	}
	if err != nil {
		return applied, err
	}
	applied = Applied{Repo: strings.ToLower(r.Repository.FullName), SHA: r.HeadSHA, Changed: true}
	if claimed == 0 {
		return applied, nil
	}
	object := lanerepair.Object{Kind: r.Kind, Repo: strings.ToLower(r.Repository.FullName), HeadSHA: r.HeadSHA,
		ID: int64(r.ObjectID), Attempt: int(attempt), Name: r.Context}
	if err := lockReceiptObject(ctx, tx, receiptLockKey(rawStream, r.RawEpoch, object)); err != nil {
		return applied, err
	}
	_, err = tx.Exec(ctx, `update ci_receipt_debts n set (claimed_through, claimed_at, lease_through, answer_after) = (
			select coalesce(max(c.claimed_through), 0), max(c.claimed_at), max(c.lease_through), max(c.answer_after) from (
				select o.claimed_through, o.claimed_at, o.lease_through, o.answer_after
				from ci_receipt_debts o where o.repo = n.repo and o.head_sha = n.head_sha and o.kind = n.kind
					and o.object_id = n.object_id and o.context = n.context and o.attempt = n.attempt
					and o.stream_epoch = n.stream_epoch and o.raw_stream = n.raw_stream
					and (o.delivery_guid, o.raw_seq) <> (n.delivery_guid, n.raw_seq)
				order by o.claimed_through desc, o.claimed_at asc nulls first
				limit 1
			) c)
		where n.repo = $1 and n.head_sha = $2 and n.kind = $3 and n.object_id = $4 and n.context = $5 and n.attempt = $6
			and n.stream_epoch = $7 and n.raw_stream = $8 and n.delivery_guid = $9 and n.raw_seq = $10`,
		object.Repo, r.HeadSHA, r.Kind, int64(r.ObjectID), r.Context, attempt, r.RawEpoch, rawStream, r.DeliveryGUID,
		int64(r.RawSequence))
	return applied, err
}

type receiptDebt struct {
	object     lanerepair.Object
	epoch      int64
	rawSeq     int64
	receiptSeq int64
	delivery   string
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
			h.Statuses = slices.DeleteFunc(h.Statuses, func(st cievidence.Status) bool { return st.Context == gap.Name })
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
	if !legacy && !dedicated {
		return nil
	}
	i := slices.IndexFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA })
	if i < 0 || !receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body) {
		return nil
	}
	// A read's answer through boundary B covers every receipt of its object at or before B, whatever
	// claim the receipt holds when the answer is applied: none, the read's own, or a later read's.
	tag, err := tx.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`,
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary),
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream))
	if err == nil && tag.RowsAffected() > 0 {
		applied[i].Changed = true
	}
	return err
}

func receiptAnswerMatches(kind string, id int64, attempt int, name, sha string, body json.RawMessage) bool {
	if kind == contracts.GithubStatusKind {
		a, err := contracts.DecodeStatusListAnswer(body)
		return err == nil && slices.ContainsFunc(a.Statuses, func(s contracts.StatusObservation) bool { return s.Context == name })
	}
	var answer struct {
		ID      int64  `json:"id"`
		Attempt int    `json:"run_attempt"`
		HeadSHA string `json:"head_sha"`
		Status  string `json:"status"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.ID == id && answer.HeadSHA == sha && answer.Status != "" &&
		(attempt == 0 || answer.Attempt == attempt)
}

// readExpiredReceipt reads d's object under a claim, which the read takes once its credentials are
// ready and before its object request (lanerepair.Publisher.ReadInEpoch). What becomes of the
// claim follows whether that object request may have reached GitHub, as the read attempt records it
// (githubreads.Attempt.Outcome):
//   - An App credential request, the installation lookup or the token mint, runs before the claim,
//     so one that fails or that the pass's budget refuses takes no claim, and the receipt stays owed.
//   - An object request refused before it went out, by a recorded rate-limit hold, the pass's request
//     budget or its deadline, releases the claim at once under the object's lock, so the receipt
//     stays owed and the next pass reads it.
//   - An object request that went out keeps its claim under the claim's lease, whether its answer
//     came or was lost. The read ends once the broker has stored GitHub's answer (endLease);
//     otherwise the claim lapses after CIRepairClaimLease, and the pass looks for the read's answer
//     before it releases the claim (releaseLapsedClaims). A redirect's follow-up the budget refuses
//     counts as sent, as the first request went out, so its claim lapses and the object is read again.
func (s *RepairStep) readExpiredReceipt(ctx context.Context, d receiptDebt, interior bool) error {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary), interior)
		if claimed {
			claimedTo = int64(boundary)
		}
		return claimed, err
	})
	if !sent && claimedTo != 0 {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
		defer cancel()
		err = errors.Join(err, pgx.BeginFunc(release, s.Pool, func(tx pgx.Tx) error {
			if err := lockReceiptObject(release, tx, receiptLockKey(s.Publisher.CopyStream(), d.epoch, o)); err != nil {
				return err
			}
			tag, err := tx.Exec(release, `update ci_receipt_debts set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
				where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
					and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
				o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, claimedTo, s.Publisher.CopyStream())
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			_, err = reopenChecked(release, tx, o, d.epoch, s.Publisher.CopyStream(), claimedTo, nil)
			return err
		}))
	}
	if err != nil {
		return fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return nil
	}
	// A read whose answer proves neither its boundary nor its object stores nothing, so its claim keeps
	// its lease: the claim lapses and the object is read again.
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body) {
		return fmt.Errorf("unreadable: GitHub answer does not contain the receipted object")
	}
	_, err = s.Publisher.PublishRead(ctx, answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
	if err == nil && s.stopAfterStore != nil && s.stopAfterStore() {
		return nil
	}
	// An answer GitHub gave with a server error settles nothing and says nothing of the object, so its
	// claim keeps its lease: the claim lapses and the object is read again. Any other stored answer
	// ends the lease, so an object GitHub answers with 404 is not read again.
	if err == nil && a.Status < http.StatusInternalServerError {
		s.endLease(ctx, d, claimedTo)
	}
	if a.Status != http.StatusOK || a.TooLarge {
		return errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return err
}

// endLease ends the lease of the claim d's read took through boundary through, once the broker has
// stored the read's answer: claimed_at becomes 'infinity', which no lapse reaches, so the claim
// stays for as long as its receipts are kept.
func (s *RepairStep) endLease(ctx context.Context, d receiptDebt, through int64) {
	o := d.object
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	if err := s.endClaimLease(end, o, d.epoch, through); err != nil {
		s.log().Warn("dispatch ci loss recovery: a handled read's claim keeps its lease and is read again once it lapses",
			"kind", o.Kind, "repo", o.Repo, "object_id", o.ID, "error", err)
	}
}

func (s *RepairStep) endClaimLease(ctx context.Context, o lanerepair.Object, epoch, through int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(ctx, tx, receiptLockKey(s.Publisher.CopyStream(), epoch, o)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update ci_receipt_debts set claimed_at = 'infinity', lease_through = $8
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, epoch, through, s.Publisher.CopyStream())
		return err
	})
}

// timeOlderClaims gives each unanswered claim that holds no lease of its own the time of this pass,
// so it lapses CIRepairClaimLease later: a claim with no time, or whose time belongs to another
// claim (lease_through is not its claimed_through), as an older release leaves the claims it takes,
// since it writes claimed_through alone. It gives the claim no answer_after, which the row may hold
// from another boundary: the claim's read may have stored its answer before this pass timed it.
const timeOlderClaims = `update ci_receipt_debts set claimed_at = clock_timestamp(), lease_through = claimed_through, answer_after = null
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
		and (claimed_at is null or lease_through is distinct from claimed_through)`

// settleMissedReceipts settles each receipt on raw stream $1 that an answer of its object missed:
// an answer through a boundary settles every receipt of its object at or before it (finishReceipt),
// and a receipt that another intake inserts while the claim is taken or the answer applies holds the
// claim, or none, but not the answer. Unsettled, it keeps its commit's CI evidence incomplete. Such a
// receipt holds a claim, or the loss scan has checked it, finding the claim at or after its sequence.
// The answer is taken only from a receipt a repair answer settled under its own claim: one that holds
// a claim through a boundary at or after its sequence and an answer through that boundary or later.
// The retention of applied deliveries marks a receipt whose own delivery applied with its own
// sequence and no claim, and a receipt inserted later copies the object's greatest mark and claim,
// so neither is taken for an answer unless the mark reaches the claim's boundary. It returns the heads
// it settled a receipt of, whose served facts changed.
const settleMissedReceipts = `update ci_receipt_debts d set answered_through = a.through
	from (select repo, head_sha, kind, object_id, context, attempt, stream_epoch, max(answered_through) as through
		from ci_receipt_debts
		where raw_stream = $1 and claimed_through >= raw_seq and answered_through >= claimed_through
		group by repo, head_sha, kind, object_id, context, attempt, stream_epoch) a
	where d.raw_stream = $1 and d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind
		and d.object_id = a.object_id and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = a.stream_epoch
		and (d.claimed_through > 0 or d.recovery_checked) and d.raw_seq > d.answered_through
		and d.raw_seq <= a.through
	returning d.repo, d.head_sha`

// answerStart is the start of the search for a claim's read answer, over the claim's unanswered
// receipts: the earliest of their answer_after, the earliest time the answer can have been stored,
// or NULL, unknown, where any of them has none or holds no lease of the claim (lease_through is not
// its claimed_through), since what that receipt holds may belong to another boundary.
const answerStart = `case when bool_or(answer_after is null or lease_through is distinct from claimed_through) then null
		else min(answer_after) end`

// lapsedClaims are the claims whose lease lapsed, the longest lapsed first, each with the start of
// the search for its read's answer (answerStart) over every unanswered receipt of the claim, those
// whose lease has not lapsed and those that hold none included.
const lapsedClaims = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through, ` + answerStart + `
	from ci_receipt_debts
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
	group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	having false and bool_or(lease_through = claimed_through and claimed_at < clock_timestamp() - $2::bigint * interval '1 microsecond')
	order by min(claimed_at) filter (where lease_through = claimed_through), repo, head_sha, kind, object_id, context, attempt,
		stream_epoch, claimed_through`

// claimAnswerStart is answerStart for one claim: the claim through $9 of the object's receipts in
// epoch $7 on raw stream $8.
const claimAnswerStart = `select ` + answerStart + ` from ci_receipt_debts
	where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
		and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_through > answered_through`

// releaseLapsedClaim releases a lapsed claim's receipts: each of them but those that hold a lease of
// the claim that has not lapsed, as when the claim's read ended its lease after the search. A
// released receipt keeps no time of the claim.
const releaseLapsedClaim = `update ci_receipt_debts set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
	where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
		and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_through > answered_through
		and (lease_through is distinct from claimed_through or claimed_at is null
			or claimed_at < clock_timestamp() - $10::bigint * interval '1 microsecond')
	returning raw_seq, coalesce(receipt_seq, 0), delivery_guid`

// reopenCheckedReceipts gives the loss scan back each receipt of the object of a claim through $9
// that the claim's release left owed and that the scan checked: the scan checks a receipt that a
// claim at or after its sequence covers (receiptSkippable), and reads it no more, so once that claim
// is released with no answer only this reads it again. The object is the scan's: but for a status,
// any head. A receipt checked for another reason the scan checks again.
const reopenCheckedReceipts = `update ci_receipt_debts set recovery_checked = false
	where repo = $1 and (kind <> 'status' or head_sha = $2) and kind = $3 and object_id = $4 and context = $5
		and attempt = $6 and stream_epoch = $7 and raw_stream = $8 and recovery_checked and raw_seq <= $9
		and raw_seq > claimed_through and raw_seq > answered_through
	returning raw_seq, coalesce(receipt_seq, 0), delivery_guid`

// reopenChecked runs reopenCheckedReceipts in tx for o's claim through through, once its release
// released a receipt, and adds the receipts it gives back to the scan to released.
func reopenChecked(ctx context.Context, tx pgx.Tx, o lanerepair.Object, epoch int64, stream string, through int64,
	released []lossPosition) ([]lossPosition, error) {
	reopened, err := collect(ctx, tx, reopenCheckedReceipts, func(p *lossPosition) []any {
		return []any{&p.raw, &p.receipt, &p.guid}
	}, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, epoch, stream, through)
	return append(released, reopened...), err
}

// receiptAnswerSearchReads is the most stored messages a pass reads in its search for one lapsed
// claim's answer. A search it leaves goes on in the next pass from where it stopped.
const receiptAnswerSearchReads = 1000

// receiptAnswerSearchWait bounds one lapsed claim's search in a pass.
const receiptAnswerSearchWait = 10 * time.Second

// receiptAnswerSearchShare is the share of a pass, one part in this many from its start to its
// deadline, after which the pass starts no more searches for lapsed claims' answers, so their
// searches leave the rest of the pass to its reads.
const receiptAnswerSearchShare = 4

// receiptAnswerClockSkew is how long before its claim's time the search for the claim's answer
// starts: the most the database's clock, which times the claim, may run ahead of the broker's, which
// times the stored answer.
const receiptAnswerClockSkew = 5 * time.Minute

func (s *RepairStep) claimLease() time.Duration {
	if s.ClaimLease > 0 {
		return s.ClaimLease
	}
	return CIRepairClaimLease
}

func (s *RepairStep) answerClockSkew() time.Duration {
	if s.AnswerClockSkew > 0 {
		return s.AnswerClockSkew
	}
	return receiptAnswerClockSkew
}

// answerSearch is where the search for a lapsed claim's answer goes on: next is the stream sequence
// it reads from, 0 until it has read the claim's first message, end the last sequence the
// repository's repair subject held when the search began, and start the time it starts from
// (answerStart), zero where that is unknown. A message stored after end is not read.
type answerSearch struct {
	next, end uint64
	start     time.Time
}

type answerSearchKey struct {
	object  lanerepair.Object
	epoch   int64
	through int64
}

// releaseLapsedClaims first times the claims that hold no lease of their own (timeOlderClaims) and
// settles the receipts an answer of their object missed (settleMissedReceipts), marking owed the
// check states at their heads in the same transaction (MarkOwed), then,
// for each claim whose lease lapsed, the longest lapsed first, looks for its read's answer on the
// notification stream (searchStoredAnswer) from the claim's answerStart: where the broker holds it,
// the claim's lease ends and the claim stays, so the object is not read again and the answer settles
// the receipt once applied; where it does not, the claim is released, so its receipts are owed
// again, and each range cursor past a released receipt moves back to it (rewindLossCursors), so the
// pass reads it. The release first reads the claim's answerStart again under the object's lock, and
// where it is now earlier than the one the search started from, as when an older release added a
// receipt of the claim with no time, it releases nothing, and the next pass searches again. A claim
// whose search is not over, or whose search or write fails, or whose lock is not taken within
// receiptReleaseTimeout, is left for the next pass. The searches start only in the first
// 1/receiptAnswerSearchShare of the time to ctx's deadline, each for at most receiptAnswerSearchWait.
func (s *RepairStep) releaseLapsedClaims(ctx context.Context) error {
	stream, lease := s.Publisher.CopyStream(), s.claimLease().Microseconds()
	if _, err := s.Pool.Exec(ctx, timeOlderClaims, stream); err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, settleMissedReceipts, stream)
		if err != nil {
			return err
		}
		settled, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Applied, error) {
			var a Applied
			err := row.Scan(&a.Repo, &a.SHA)
			a.Changed = true
			return a, err
		})
		if err != nil {
			return err
		}
		return MarkOwed(ctx, tx, settled)
	}); err != nil {
		return err
	}
	type lapsed struct {
		object  lanerepair.Object
		epoch   int64
		through int64
		start   *time.Time
	}
	claims, err := collect(ctx, s.Pool, lapsedClaims, func(c *lapsed) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through, &c.start}
	}, stream, lease)
	if err != nil {
		return err
	}
	lapsedNow := make(map[answerSearchKey]bool, len(claims))
	for _, c := range claims {
		lapsedNow[answerSearchKey{c.object, c.epoch, c.through}] = true
	}
	s.mu.Lock()
	maps.DeleteFunc(s.searches, func(key answerSearchKey, _ answerSearch) bool { return !lapsedNow[key] })
	s.mu.Unlock()
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / receiptAnswerSearchShare)
	}
	for i, c := range claims {
		o, start := c.object, answerStartOf(c.start)
		bound := time.Now().Add(receiptAnswerSearchWait)
		if !until.IsZero() {
			if !time.Now().Before(until) {
				s.log().Info("dispatch ci loss recovery: lapsed claims wait for the next pass", "claims", len(claims)-i)
				break
			}
			bound = earliest(bound, until)
		}
		search, cancel := context.WithDeadline(ctx, bound)
		stored, over, err := s.searchStoredAnswer(search, o, c.epoch, c.through, start)
		bounded := search.Err() != nil
		cancel()
		switch {
		case err != nil && !bounded:
			s.log().Warn("dispatch ci loss recovery: a lapsed claim stays until its answer can be looked for",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID, "error", err)
			continue
		case !over:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID)
			continue
		}
		write, cancel := context.WithTimeout(ctx, receiptReleaseTimeout)
		var moved bool
		if stored {
			err = s.endClaimLease(write, o, c.epoch, c.through)
		} else {
			err = pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
				if err := lockReceiptObject(write, tx, receiptLockKey(stream, c.epoch, o)); err != nil {
					return err
				}
				var now *time.Time
				if err := tx.QueryRow(write, claimAnswerStart, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, c.epoch,
					stream, c.through).Scan(&now); err != nil {
					return err
				}
				if moved = earlierStart(answerStartOf(now), start); moved {
					return nil
				}
				released, err := collect(write, tx, releaseLapsedClaim, func(p *lossPosition) []any {
					return []any{&p.raw, &p.receipt, &p.guid}
				}, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, c.epoch, stream, c.through, lease)
				if err != nil {
					return err
				}
				if len(released) > 0 {
					if released, err = reopenChecked(write, tx, o, c.epoch, stream, c.through, released); err != nil {
						return err
					}
				}
				return rewindLossCursors(write, tx, c.epoch, released)
			})
		}
		cancel()
		switch {
		case err != nil:
			s.log().Warn("dispatch ci loss recovery: a lapsed claim stays for the next pass", "kind", o.Kind,
				"repo", o.Repo, "object_id", o.ID, "error", err)
		case stored:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is stored, so the claim stays", "kind", o.Kind,
				"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name)
		case moved:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass, from an earlier start",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID)
		default:
			s.log().Info("dispatch ci loss recovery: released a lapsed claim", "kind", o.Kind, "repo", o.Repo,
				"sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name)
		}
	}
	return nil
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// answerStartOf is the search start an answerStart answer names: zero, unknown, for NULL.
func answerStartOf(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

// earlierStart reports whether search start a is earlier than b, an unknown (zero) start being
// earlier than any known one.
func earlierStart(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && !b.IsZero()
	}
	return a.Before(b)
}

// searchStoredAnswer goes on with the search for the answer of the receipt repair's read of o that
// claimed through boundary in epoch, on o's repository's repair subject. A search starts from start,
// the claim's answerStart, at the first message stored s.answerClockSkew() before it, the most the
// database's clock, which gives start, may run ahead of the broker's, which times the stored answer;
// where start is unknown (zero), at the subject's first message. It ends at the last message the
// subject held when it began. A search that goes on from an earlier call keeps its place where start
// is no earlier than the one it started from, and starts again from start, to the same end, where
// start is earlier. It reads at most receiptAnswerSearchReads messages a call: found tells whether it
// found the answer, over whether the search is over, by finding it or by reaching the end. A search
// not over, an error's included, goes on at the next call for the same claim.
func (s *RepairStep) searchStoredAnswer(ctx context.Context, o lanerepair.Object, epoch, boundary int64,
	start time.Time) (found, over bool, err error) {
	owner, repo, _ := strings.Cut(o.Repo, "/")
	subject := contracts.GithubCIRepairSubject(owner, repo)
	key := answerSearchKey{o, epoch, boundary}
	s.mu.Lock()
	search, started := s.searches[key]
	s.mu.Unlock()
	if started && earlierStart(start, search.start) {
		search.next, search.start = 0, start
	}
	if !started {
		end, err := s.Publisher.Bus.LastStoredSequence(ctx, subject)
		if err != nil || end == 0 {
			return false, err == nil, err
		}
		search = answerSearch{end: end, start: start}
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if over {
			delete(s.searches, key)
			return
		}
		if s.searches == nil {
			s.searches = map[answerSearchKey]answerSearch{}
		}
		s.searches[key] = search
	}()
	for reads := 0; search.next <= search.end; reads++ {
		if reads == receiptAnswerSearchReads {
			return false, false, nil
		}
		var m bus.StoredMessage
		switch {
		case search.next != 0:
			m, err = s.Publisher.Bus.NextStoredMessage(ctx, subject, search.next)
		case search.start.IsZero():
			m, err = s.Publisher.Bus.NextStoredMessage(ctx, subject, 1)
		default:
			m, err = s.Publisher.Bus.FirstStoredMessageSince(ctx, subject, search.start.Add(-s.answerClockSkew()))
		}
		if errors.Is(err, nats.ErrMsgNotFound) || err == nil && m.Sequence > search.end {
			return false, true, nil
		}
		if err != nil {
			return false, false, err
		}
		search.next = m.Sequence + 1
		if storedAnswerOf(m, o, epoch, boundary) {
			return true, true, nil
		}
	}
	return false, true, nil
}

// storedAnswerOf reports whether m is an answer of the receipt repair's read of o that claimed
// through boundary in epoch: a read answer of need receiptNeed for o's kind, repository, head,
// context and attempt (and, but for a status, o's id) with that boundary and epoch.
func storedAnswerOf(m bus.StoredMessage, o lanerepair.Object, epoch, boundary int64) bool {
	var envelope contracts.Envelope
	if json.Unmarshal(m.Data, &envelope) != nil {
		return false
	}
	r, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	return err == nil && r.IsRead() && r.Need == receiptNeed && r.BoundaryEpoch == epoch && r.Boundary == uint64(boundary) &&
		r.Kind == o.Kind && strings.EqualFold(r.Repo, o.Repo) && r.HeadSHA == o.HeadSHA && r.ObjectName == o.Name &&
		r.Attempt == o.Attempt && (o.Kind == contracts.GithubStatusKind || r.ObjectID == o.ID) &&
		r.Status < http.StatusInternalServerError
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
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockReceiptObject(ctx, tx, receiptLockKey(s.Publisher.CopyStream(), d.epoch, o)); err != nil {
		return false, err
	}
	// One reading of the clock, taken once the object's lock is held, is both the start of the claim's
	// lease and the earliest time its read's answer can be stored, as the request goes out after it.
	tag, err := tx.Exec(ctx, `with claim_time as materialized (select clock_timestamp() as stamp)
		update ci_receipt_debts d set claimed_through = $9, claimed_at = claim_time.stamp, lease_through = $9,
			answer_after = claim_time.stamp
		from claim_time
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4
			and d.context = $5 and d.attempt = $6 and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and d.raw_stream = $14
			and exists (select 1 from ci_event_positions p where p.durable = $13 and p.worker = 0 and p.stream_epoch = $7)
			and ($11 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $7 and l.phase = 'ready'
				and $8 between l.first_seq and l.last_seq))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = $1
				and (prior.kind <> 'status' or prior.head_sha = $2) and prior.kind = $3 and prior.object_id = $4
				and prior.context = $5 and prior.attempt = $6 and prior.stream_epoch = $7
				and prior.raw_stream = $14
				and prior.claimed_through > 0 and prior.claimed_through >= $8)
			and not exists (select 1 from ci_event_parked p where p.delivery = $10 and p.kind = $3 and p.reason = 'no_handler')
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				($1, $2, $3, $4, $5, $6, $7)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq
				and u.raw_stream = $14
				and (not $11 or (u.receipt_seq = $12 and u.receipt_seq > u.raw_seq)))`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, d.rawSeq, through, d.delivery, interior,
		d.receiptSeq, copyPositionKey(s.Publisher.CopyStream()), s.Publisher.CopyStream())
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, key)
}

const receiptReleaseTimeout = 10 * time.Second

func receiptLockKey(stream string, epoch int64, o lanerepair.Object) string {
	return fmt.Sprintf("ci-loss:%s:%d:%v", stream, epoch, receiptObjectKey(o))
}
