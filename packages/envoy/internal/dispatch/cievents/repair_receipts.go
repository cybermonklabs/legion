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
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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
	var copySeq *int64
	if r.ReceiptFirst {
		copySeq = new(int64)
		if r.CopyAccepted {
			*copySeq = int64(r.RawSequence)
		}
	}
	object := lanerepair.Object{Kind: r.Kind, Repo: strings.ToLower(r.Repository.FullName), HeadSHA: r.HeadSHA,
		ID: int64(r.ObjectID), Attempt: int(attempt), Name: r.Context}
	var claimed int64
	err := tx.QueryRow(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at, lease_through, answer_after,
			status_created_at, status_id, claim_versioned, copy_seq, answered_status_created_at, answered_status_id, delivery_settled_at)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, coalesce(answer.through, 0), $12, $13, held.claimed_at,
			held.lease_through, held.answer_after, $14, $15, held.versioned, $16, answer.status_created_at, answer.status_id,
			case when `+deliverySettledElsewhere("$1", "$3", "$4", "$5", "$6", "$7", "$8", "$9", "$14::timestamptz", "$15::bigint")+`
				then clock_timestamp() end
		from (
			select coalesce(max(c.claimed_through), 0) as claimed, max(c.claimed_at) as claimed_at,
				max(c.lease_through) as lease_through, max(c.answer_after) as answer_after,
				coalesce(bool_or(c.claim_versioned), false) as versioned
			from (
				select claimed_through, claimed_at, lease_through, answer_after, claim_versioned
				from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
					and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13 and `+sameStatusVersion+`
				order by claimed_through desc, claimed_at asc nulls first
				limit 1
			) c
		) held
		left join lateral (
			select answered_through as through, answered_status_created_at as status_created_at, answered_status_id as status_id
			from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
				and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13 and answered_through > 0
				and `+receiptInheritsAnswer+`
			order by answered_through desc, answered_status_created_at desc nulls last, answered_status_id desc nulls last
			limit 1
		) answer on true
		where `+receiptStoreGuards+`
		on conflict do nothing
		returning claimed_through`,
		object.Repo, int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID), r.Context, attempt, r.DeliveryGUID, r.RawEpoch,
		int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream, statusCreated, statusID, copySeq).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		if rawStream != cievidence.CopiesStream {
			return applied, nil
		}
		return learnReceipt(ctx, tx, rawStream, r.RawEpoch, object, r, statusCreated, statusID, copySeq, msg)
	}
	if err != nil {
		return applied, err
	}
	// A receipt with no accepted copy (copy_seq 0) holds no context (ci_receipt_uncovered), as main
	// stores no receipt before the broker accepts the copy, so it changes no head's facts.
	applied = Applied{Repo: strings.ToLower(r.Repository.FullName), SHA: r.HeadSHA, Changed: copySeq == nil || *copySeq != 0}
	if claimed == 0 {
		return applied, nil
	}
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
					and (o.delivery_guid, o.raw_seq) <> (n.delivery_guid, n.raw_seq)
					and (o.status_created_at, coalesce(o.status_id, 0)) is not distinct from (n.status_created_at, coalesce(n.status_id, 0))
				order by o.claimed_through desc, o.claimed_at asc nulls first
				limit 1
			) c)
		where n.repo = $1 and n.head_sha = $2 and n.kind = $3 and n.object_id = $4 and n.context = $5 and n.attempt = $6
			and n.stream_epoch = $7 and n.raw_stream = $8 and n.delivery_guid = $9 and n.raw_seq = $10`,
		object.Repo, r.HeadSHA, r.Kind, int64(r.ObjectID), r.Context, attempt, r.RawEpoch, rawStream, r.DeliveryGUID,
		int64(r.RawSequence))
	return applied, err
}

// sameStatusVersion matches a ci_receipt_debts row that names the status version of applyReceipt's
// $14 (status_created_at) and $15 (status_id), or names none where those are null.
const sameStatusVersion = `(status_created_at, coalesce(status_id, 0)) is not distinct from ($14::timestamptz, coalesce($15::bigint, 0))`

// statusAnswerNotOlder is the version rule of a status receipt's answer, in SQL over the status the
// receipt names (created at, id) and the newest status of its context that the answer holds: the
// answer settles the receipt unless its status is older. A status of an earlier second is older; at
// the receipt's own second only a lower id is, where both ids are known. GitHub creates a status with
// the time of its creation and answers a read with the context's newest status, so a read begun after
// the delivery answers an older status only from a stale copy of its data; an answer of the same
// second is the receipt's status or one GitHub made with it, and a GraphQL answer names no id.
func statusAnswerNotOlder(receiptAt, receiptID, answerAt, answerID string) string {
	return `(` + receiptAt + ` < ` + answerAt + ` or (` + receiptAt + ` = ` + answerAt + ` and (` +
		receiptID + ` is null or ` + answerID + ` is null or ` + receiptID + ` <= ` + answerID + `)))`
}

// receiptTakesAnswer matches a row (its columns prefixed by p) whose answer a receipt naming the status
// version (at, id) takes, as main's receipt takes every answer of its context: any row where the receipt
// names no status version, since every answer settles such a receipt (finishReceipt), a row of the same
// version, and a row whose answer does not hold a status older than the receipt's (statusAnswerNotOlder).
func receiptTakesAnswer(p, at, id string) string {
	return `(` + at + ` is null or (` + p + `status_created_at, coalesce(` + p + `status_id, 0)) is not distinct from (` +
		at + `, coalesce(` + id + `, 0)) or (` + p + `answered_status_created_at is not null and ` +
		statusAnswerNotOlder(at, id, p+"answered_status_created_at", p+"answered_status_id") + `))`
}

// receiptInheritsAnswer is receiptTakesAnswer for applyReceipt's insert, whose receipt names the status
// version $14 (status_created_at) and $15 (status_id).
var receiptInheritsAnswer = receiptTakesAnswer("", "$14::timestamptz", "$15::bigint")

// receiptStoreGuards refuse a receipt whose delivery the intake already applied, as main's do.
// applyReceipt stores a receipt whose delivery a row in another copy stream incarnation settles
// (deliverySettledElsewhere) as main stores it, with the delivery's settlement (delivery_settled_at),
// so it holds no context unread and the repair reads the object no more, where main's row is owed
// and the repair reads the object again.
const receiptStoreGuards = `not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))`

// deliverySettledElsewhere is true where a row of a receipt's delivery and object in another copy
// stream incarnation (stream_epoch) settles a receipt that names the status version (at, id): the
// row is answered and such a receipt takes its answer (receiptTakesAnswer), or an answer in a third
// incarnation settled the row's delivery (delivery_settled_at, answerSettles) and the receipt names
// no status version or the row's own. The receipts of one delivery name one status, or none where
// the listener named no version. The other arguments are SQL for the receipt's repo, head, kind,
// object id, context, attempt, delivery and stream epoch.
func deliverySettledElsewhere(repo, head, kind, object, context, attempt, delivery, epoch, at, id string) string {
	return `exists (select 1 from ci_receipt_debts o
			where (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.delivery_guid) =
					(` + strings.Join([]string{repo, head, kind, object, context, attempt, delivery}, ", ") + `)
				and o.stream_epoch <> ` + epoch + `
				and ((o.raw_seq <= o.answered_through and ` + receiptTakesAnswer("o.", at, id) + `)
					or (o.delivery_settled_at is not null and (` + at + ` is null
						or (o.status_created_at, coalesce(o.status_id, 0)) is not distinct from (` + at + `, coalesce(` + id + `, 0))))))`
}

// answerSettles is true where finishReceipt's answer settles a row (its columns prefixed by p) of
// the answered delivery and object in another copy stream incarnation: the row is neither answered
// nor settled, and the answer proves the status version it names as finishReceipt proves its own
// row's ($15 and $16, statusAnswerNotOlder). The answer marks such a row (delivery_settled_at), so
// it no longer holds its context unread (ci_receipt_uncovered) and the repair reads nothing more
// for it. A second receipt that names the status version of a marked row that named none takes
// the mark back (learnReceipt); the trigger ci_receipt_debts_settle marks the same rows when prune
// deletes an answered row.
func answerSettles(p string) string {
	return `(` + p + `raw_seq > ` + p + `answered_through and ` + p + `delivery_settled_at is null and (` + p +
		`status_created_at is null or ($15::timestamptz is not null and ` +
		statusAnswerNotOlder(p+"status_created_at", p+"status_id", "$15::timestamptz", "$16::bigint") + `)))`
}

// receiptLearnsVersion is true where a second receipt of a row's delivery names the status version
// that the row did not name. $12 and $13 are the second receipt's status_created_at and status_id in
// learnReceipt's statement.
const receiptLearnsVersion = `(d.status_created_at is null and $12::timestamptz is not null)`

// receiptAnswerProvesVersion is true where the row's answer (finishReceipt's answered_status_*)
// holds no status older than the learned version, as finishReceipt's version rule reads an answer
// (statusAnswerNotOlder).
var receiptAnswerProvesVersion = `(d.answered_through >= d.raw_seq and d.answered_status_created_at is not null and ` +
	statusAnswerNotOlder("$12::timestamptz", "$13::bigint", "d.answered_status_created_at", "d.answered_status_id") + `)`

// receiptReopens is true where the learned version leaves the row owed: its answer was of no known
// version, or of an older one.
var receiptReopens = `(` + receiptLearnsVersion + ` and not ` + receiptAnswerProvesVersion + `)`

// receiptReleasesClaim is true where a reopened row's answer gives its claim back, so a later read
// can prove the version: its answer held no known version or an older status than the learned one,
// and a read of the context answers its newest status. A row with no answer yet keeps its claim: the
// claim's read is still to answer, and finishReceipt judges that answer by the learned version.
var receiptReleasesClaim = `(` + receiptReopens + ` and d.answered_through >= d.raw_seq)`

// receiptOpensToTheScan is true where the learned version leaves a row that holds neither a claim
// nor an answer: the loss scan that checked it checked a row of no version, so it checks it again.
const receiptOpensToTheScan = `(` + receiptLearnsVersion + ` and d.claimed_through < d.raw_seq and d.answered_through < d.raw_seq)`

// receiptCopyAccepted is true where a receipt names the accepted copy of a row that named none
// (copy_seq 0). The row then takes that copy's sequence as its own (raw_seq), as the receipt of a
// copy-first listener names it: the lower bound it held was no copy's, so a claim or an answer that
// reached only the bound does not reach the copy.
const receiptCopyAccepted = `(coalesce(d.copy_seq, -1) = 0 and ` + receiptNamedCopy + ` is not null)`

// receiptNamedCopy is the exact copy sequence that learnReceipt's receipt names ($14 copy_seq, $9
// raw_sequence), null where it names only a lower bound.
const receiptNamedCopy = `ci_receipt_exact_copy_seq($14::bigint, $9)`

// receiptFirstAgain is true where learnReceipt's receipt is a later first receipt ($14 copy_seq 0) of a
// row that names no accepted copy. The row then takes that receipt's publish as its received_at ($15)
// where it is later: the covered-gap rule (ci_first_receipt_may_hold) and the prune time a receipt that
// names no accepted copy by its latest first receipt, as a redelivery's copy follows its own first
// receipt.
const receiptFirstAgain = `(coalesce(d.copy_seq, -1) = 0 and $14::bigint = 0)`

// receiptReceivedAt is the received_at a row takes from learnReceipt's receipt: the receipt that names
// the accepted copy of a row that named none gives its own publish ($15), so the row holds the time of
// its first applied exact receipt, as main's insert keeps its first receipt (on conflict do nothing),
// also where a later first receipt was applied before it; a later first receipt of a row with no
// accepted copy moves it later (receiptFirstAgain). Every other receipt leaves it.
const receiptReceivedAt = `(case when ` + receiptCopyAccepted + ` then $15::timestamptz
		when ` + receiptFirstAgain + ` then greatest(d.received_at, $15::timestamptz) else d.received_at end)`

// receiptRawSeq is the sequence a row takes from learnReceipt's receipt. A row or a receipt that names
// an exact copy gives the row the lowest exact copy either names, as a copy-first listener's receipts
// name them; a receipt that names only a lower bound then moves nothing, so a first receipt applied
// after the copy's never lowers it (the intake can apply a first receipt handed back after a later
// attempt's). Between lower bounds alone the row keeps the lowest.
const receiptRawSeq = `(case when ci_receipt_exact_copy_seq(d.copy_seq, d.raw_seq) is not null or ` + receiptNamedCopy + ` is not null
		then least(ci_receipt_exact_copy_seq(d.copy_seq, d.raw_seq), ` + receiptNamedCopy + `) else least(d.raw_seq, $9) end)`

// learnReceipt applies a second receipt of a copy-stream delivery whose row applyReceipt's insert did
// not store, under the object's lock, as the claims of the loss pass take it: the copy's lower bound
// moves down (raw_seq) until an exact copy is known and then takes the lowest exact copy (receiptRawSeq),
// the copy's own sequence fills in (copy_seq), the status version is learned, and a row whose
// answer does not prove the learned version is owed again (receiptReopens), giving back its claim
// only where a later read could prove more (receiptReleasesClaim). A row that an answer in another
// copy stream incarnation settled (delivery_settled_at) is owed again where it learns a status
// version that no row of its delivery there settles (deliverySettledElsewhere). The guards are
// applyReceipt's, less the one for a delivery settled elsewhere, which concerns a new row only. A
// receipt that names its copy's exact sequence, as main's one receipt does (the receipt of the accepted
// copy, or the one receipt of a copy-first listener), then gives the row the answer that main's insert of
// that receipt would take now (receiptTakesAnswer): a read can answer the object while the first
// receipt's row is not yet committed, and that read's answer could not settle the row. The row's
// received_at follows receiptReceivedAt.
func learnReceipt(ctx context.Context, tx pgx.Tx, rawStream string, epoch int64, object lanerepair.Object, r *contracts.GitHubCIReceipt,
	statusCreated *time.Time, statusID, copySeq *int64, msg Message) (Applied, error) {
	if err := lockReceiptObject(ctx, tx, receiptLockKey(rawStream, epoch, object)); err != nil {
		return Applied{}, err
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return Applied{}, err
	}
	// The row's facts change for its head only where the row holds its context: where its copy was
	// accepted (ci_receipt_uncovered). A first receipt that leaves the row with no accepted copy
	// changes nothing that any reader reads, as main stores no receipt there.
	var holds bool
	err := tx.QueryRow(ctx, `update ci_receipt_debts d
		set raw_seq = `+receiptRawSeq+`,
			receipt_seq = case when `+receiptRawSeq+` <> d.raw_seq then $10 else d.receipt_seq end,
			received_at = `+receiptReceivedAt+`,
			copy_seq = coalesce(least(ci_receipt_exact_copy_seq(d.copy_seq, d.raw_seq), `+receiptNamedCopy+`), 0),
			status_created_at = coalesce(d.status_created_at, $12::timestamptz),
			status_id = coalesce(d.status_id, $13::bigint),
			answered_through = case when `+receiptReopens+` then 0 else d.answered_through end,
			claimed_through = case when `+receiptReleasesClaim+` then 0 else d.claimed_through end,
			claimed_at = case when `+receiptReleasesClaim+` then null else d.claimed_at end,
			lease_through = case when `+receiptReleasesClaim+` then null else d.lease_through end,
			answer_after = case when `+receiptReleasesClaim+` then null else d.answer_after end,
			claim_versioned = d.claim_versioned and not `+receiptReleasesClaim+`,
			recovery_checked = d.recovery_checked and not (`+receiptReleasesClaim+` or `+receiptOpensToTheScan+`)
				and not `+receiptCopyAccepted+`,
			delivery_settled_at = case when `+receiptLearnsVersion+` and not `+
		deliverySettledElsewhere("$1", "$2", "$3", "$4", "$5", "$6", "$7", "$8", "$12::timestamptz", "$13::bigint")+`
				then null else d.delivery_settled_at end
		where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
				($1, $2, $3, $4, $5, $6, $8, $7)
			and d.raw_stream = $11
			and not exists (
				select 1 from applied_deliveries a where a.delivery_id = $7 and a.effect = 'ci_' || $3
					and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
			and ($9 < d.raw_seq or `+receiptLearnsVersion+`
				or (coalesce($14::bigint, 0) > 0 and d.copy_seq is distinct from $14::bigint)
				or `+receiptCopyAccepted+`
				or (`+receiptFirstAgain+` and $15::timestamptz > d.received_at))
		returning coalesce(d.copy_seq, 1) <> 0`,
		object.Repo, object.HeadSHA, object.Kind, object.ID, object.Name, int32(object.Attempt), r.DeliveryGUID, epoch,
		int64(r.RawSequence), int64(msg.StreamSeq), rawStream, statusCreated, statusID, copySeq, msg.PublishedAt).Scan(&holds)
	if errors.Is(err, pgx.ErrNoRows) {
		return Applied{}, nil
	}
	if err != nil {
		return Applied{}, err
	}
	applied := Applied{Repo: object.Repo, SHA: object.HeadSHA, Changed: holds}
	if copySeq != nil && *copySeq == 0 {
		return applied, nil
	}
	_, err = tx.Exec(ctx, `with best as (
			select o.answered_through, o.answered_status_created_at, o.answered_status_id
			from ci_receipt_debts n join ci_receipt_debts o on (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt,
					o.stream_epoch, o.raw_stream) = (n.repo, n.head_sha, n.kind, n.object_id, n.context, n.attempt, n.stream_epoch, n.raw_stream)
			where (n.repo, n.head_sha, n.kind, n.object_id, n.context, n.attempt, n.stream_epoch, n.delivery_guid) =
					($1, $2, $3, $4, $5, $6, $8, $7)
				and n.raw_stream = $9 and o.answered_through > n.answered_through
				and `+receiptTakesAnswer("o.", "n.status_created_at", "n.status_id")+`
			order by o.answered_through desc, o.answered_status_created_at desc nulls last, o.answered_status_id desc nulls last
			limit 1)
		update ci_receipt_debts d set answered_through = best.answered_through,
			answered_status_created_at = best.answered_status_created_at, answered_status_id = best.answered_status_id
		from best
		where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
				($1, $2, $3, $4, $5, $6, $8, $7)
			and d.raw_stream = $9`,
		object.Repo, object.HeadSHA, object.Kind, object.ID, object.Name, int32(object.Attempt), r.DeliveryGUID, epoch, rawStream)
	return applied, err
}

// recordCopyFirstReceipt keeps the latest publish time of a receipt without the receipt_first mark
// in copy_first_at of the receipts reader's ci_event_positions row, which the reader's position
// watch writes before it applies a receipt (CIIntake.deliver). It writes the row only when the time
// is later than the one it holds.
func recordCopyFirstReceipt(ctx context.Context, tx pgx.Tx, publishedAt time.Time) error {
	var tainted bool
	if err := tx.QueryRow(ctx, `with prior as (select coalesce((select copy_first_at from ci_event_positions
				where durable = $2 and worker = 0), '-infinity') as at),
		stored as (update ci_event_positions set copy_first_at = $1
			where durable = $2 and worker = 0 and (copy_first_at is null or copy_first_at < $1)
			returning copy_first_at)
		select exists (select from ci_lane_controls c, prior, stored
			where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'
				and prior.at < c.recorded_at - interval '5 minutes' and stored.copy_first_at >= c.recorded_at - interval '5 minutes')`,
		publishedAt, cievidence.ReceiptsDurable).Scan(&tainted); err != nil || !tainted {
		return err
	}
	slog.Warn("dispatch ci lane: a listener that stores copies before their receipts wrote under the latest activation; " +
		"no lane gap clears until the lane is suspended and activated again after every such listener has gone")
	return MarkOpenHeadsOwed(ctx, tx)
}

// receiptDebt is a receipt row the repair can read. copySeq is the sequence of the row's copy in its
// stream (ci_receipt_exact_copy_seq): raw_seq for a row that names its copy's own sequence, and the
// accepted copy's sequence for a receipt stored before its copy. Each list of debts selects only rows
// whose copySeq is known, and a loss range holds a row by it (range, order, place and rewind).
// statusCreated and statusID are the status version a status receipt names, nil where it names none.
type receiptDebt struct {
	object        lanerepair.Object
	epoch         int64
	rawSeq        int64
	receiptSeq    int64
	delivery      string
	copySeq       int64
	statusCreated *time.Time
	statusID      *int64
}

func applyReceiptGaps(records []headRecord, sameContext func(string, string) bool) {
	for i := range records {
		record := &records[i]
		for j, name := range record.lane.receiptContexts {
			record.Missing = append(record.Missing, Gap{
				Name:       name,
				Reason:     GapCICopyNotApplied,
				FromStatus: record.lane.receiptFromStatus[j],
			})
			if name != "" {
				record.Statuses = slices.DeleteFunc(record.Statuses, func(st cievidence.Status) bool { return sameContext(st.Context, name) })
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
	matches, newest, newestID := receiptAnswerVersion(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body)
	if !matches {
		return nil
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return err
	}
	var settled int
	err := tx.QueryRow(ctx, `with settled as (
			update ci_receipt_debts d
			set answered_through = greatest(answered_through, $8),
				answered_status_created_at = case when answered_through < $8
					then greatest(answered_status_created_at, $15::timestamptz) else answered_status_created_at end,
				answered_status_id = case
					when answered_through >= $8 then answered_status_id
					when $15 is not null and (answered_status_created_at is null or answered_status_created_at < $15) then $16::bigint
					when answered_status_created_at = $15 then greatest(answered_status_id, $16)
					else answered_status_id end
			where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and greatest(raw_seq, coalesce(copy_seq, 0)) <= $8
				and (answered_through < $8 or exists (
					select from ci_receipt_debts o where
						(o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
						(d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
						and o.stream_epoch <> d.stream_epoch and `+answerSettles("o.")+`))
				and (status_created_at is null or ($15::timestamptz is not null and `+
		statusAnswerNotOlder("status_created_at", "status_id", "$15::timestamptz", "$16::bigint")+`))
				and ((raw_stream = $9 and $10) or (raw_stream = $11 and $14) or
					(raw_stream = $11 and $12 and exists (select 1 from ci_event_positions
						where durable = $13 and worker = 0 and stream_epoch = $7)))
			returning delivery_guid, repo, head_sha, kind, object_id, context, attempt
		), marked as (
			update ci_receipt_debts o set delivery_settled_at = clock_timestamp()
			from (select distinct delivery_guid, repo, head_sha, kind, object_id, context, attempt from settled) s
			where (o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
					(s.delivery_guid, s.repo, s.head_sha, s.kind, s.object_id, s.context, s.attempt)
				and o.stream_epoch <> $7 and `+answerSettles("o.")+`
		)
		select count(*) from settled`,
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary),
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream), coldStatus, newest, newestID).Scan(&settled)
	if err != nil {
		return err
	}
	if settled > 0 {
		applied[i].Changed = true
	}
	return nil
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

// receiptAnswerMatches reports whether an answer body holds the receipted object (receiptAnswerVersion).
func receiptAnswerMatches(kind string, id int64, attempt int, name, sha string, body json.RawMessage) bool {
	holds, _, _ := receiptAnswerVersion(kind, id, attempt, name, sha, body)
	return holds
}

// receiptAnswerVersion reports whether an answer body holds the receipted object, and for a status
// list the newest status of the context it holds: its created_at and its id, nil where it has none.
func receiptAnswerVersion(kind string, id int64, attempt int, name, sha string, body json.RawMessage) (bool, *time.Time, *int64) {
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

func (s *RepairStep) readExpiredReceipt(ctx context.Context, r *installationReads, d receiptDebt) (bool, error) {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(max(d.rawSeq, d.copySeq)) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary))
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
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(max(d.rawSeq, d.copySeq)) || len(answer.Answers) != 1 {
		return true, fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body) {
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
		_, err := tx.Exec(release, `update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null,
			answer_after = null, claim_versioned = false
			from `+claimedObjects, s.claimsOf(objects, epoch, through)...)
		if err != nil {
			return err
		}
		return s.reopenVersionedRows(release, tx, epoch, objects, nil)
	}); err != nil {
		return &receiptDatabaseError{cause: err}
	}
	return nil
}

// reopenVersionedRows makes the unanswered, unclaimed rows of objects that name a status version owed to
// the loss scan again, once their objects' claims are free: the scan marked such a row checked while
// a claim of its object held it (receiptsOnThePage's prior claim), and the claim is gone. It rewinds the
// loss cursors to them and to released, the positions of the freed rows. Rows with no status version,
// all rows main's release writes, are as they were.
func (s *RepairStep) reopenVersionedRows(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object, released []lossPosition) error {
	reopened, err := collect(ctx, tx, `update ci_receipt_debts d set recovery_checked = false
		from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[])
			as a(repo, head_sha, kind, object_id, context, attempt)
		where d.repo = a.repo and (d.kind <> 'status' or d.head_sha = a.head_sha) and d.kind = a.kind
			and d.object_id = a.object_id and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = $7
			and d.raw_stream = $8 and d.recovery_checked and d.status_created_at is not null
			and d.raw_seq > d.answered_through and d.raw_seq > d.claimed_through
		returning `+lossPositionOf+``, (*lossPosition).columns, append(objectColumns(objects), epoch, s.Publisher.CopyStream())...)
	if err != nil {
		return err
	}
	return rewindLossCursors(ctx, tx, epoch, append(released, reopened...))
}

// lossPositionOf is a receipt row d's place in a loss range: its exact copy sequence, then its receipt
// sequence and delivery, 0 where the row holds only a lower bound of its copy's sequence (no range
// holds such a row).
const lossPositionOf = `coalesce(ci_receipt_exact_copy_seq(d.copy_seq, d.raw_seq), 0), coalesce(d.receipt_seq, 0), d.delivery_guid`

func (p *lossPosition) columns() []any { return []any{&p.raw, &p.receipt, &p.guid} }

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

// timeOlderClaims starts the lease of each claim that has none: one a release before the leases wrote,
// and one that a release before the status-version rule (ci_receipt_version_rule) left on a row that names a
// status version, whose answer that rule refuses to settle. leaseClaimsIn holds such a claim at
// claimed_at 'infinity' once its answer is stored, so without a lease it would keep the row from every
// read. A claim whose answer waits in ci_repair_outbox keeps its place. releaseLapsedClaims frees the
// claim after CIRepairClaimLease, and rewinds the loss cursors to its rows.
const timeOlderClaims = `update ci_receipt_debts d set claimed_at = clock_timestamp(), lease_through = claimed_through, answer_after = null
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
		and (claimed_at is null or lease_through is distinct from claimed_through
			or (claimed_at = 'infinity' and not claim_versioned and status_created_at is not null
				and not exists (select 1 from ci_repair_outbox o
					where (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream, o.claimed_through) =
						(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt::bigint, d.stream_epoch, d.raw_stream, d.claimed_through))))`

const lapsedClaims = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	from ci_receipt_debts
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
	group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	having bool_or(lease_through = claimed_through and claimed_at < clock_timestamp() - $2::bigint * interval '1 microsecond')
	order by min(claimed_at) filter (where lease_through = claimed_through), repo, head_sha, kind, object_id, context, attempt,
		stream_epoch, claimed_through`

const freeLapsedClaims = `update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null,
		claim_versioned = false
	from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[])
		as a(repo, head_sha, kind, object_id, context, attempt, through)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.stream_epoch = $8 and d.raw_stream = $9 and d.claimed_through = a.through
		and d.claimed_through > d.answered_through
		and (d.lease_through is distinct from d.claimed_through or d.claimed_at is null
			or d.claimed_at < clock_timestamp() - $10::bigint * interval '1 microsecond')
	returning ` + lossPositionOf

const claimsPerRelease = 100

const partsOfAPass = 4

type lapsedClaim struct {
	object  lanerepair.Object
	epoch   int64
	through int64
}

func (s *RepairStep) releaseLapsedClaims(ctx context.Context) error {
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / partsOfAPass)
	}
	stream := s.Publisher.CopyStream()
	if _, err := s.Pool.Exec(ctx, timeOlderClaims, stream); err != nil {
		return err
	}
	claims, err := collect(ctx, s.Pool, lapsedClaims, func(c *lapsedClaim) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through}
	}, stream, CIRepairClaimLease.Microseconds())
	if err != nil || len(claims) == 0 {
		return err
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
			append(objectColumns(objects), through, epoch, s.Publisher.CopyStream(), CIRepairClaimLease.Microseconds())...)
		if err != nil {
			return err
		}
		return s.reopenVersionedRows(write, tx, epoch, objects, released)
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

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64) (bool, error) {
	claimed := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(ctx, tx, d.epoch, []lanerepair.Object{d.object}); err != nil {
			return err
		}
		places, err := s.claimReceiptsIn(ctx, tx, []receiptDebt{d}, through, 0)
		claimed = len(places) != 0
		return err
	})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return claimed, nil
}

func (s *RepairStep) claimPage(ctx context.Context, debts []receiptDebt, through int64) (claimed, busy []int, err error) {
	epoch, stream := debts[0].epoch, s.Publisher.CopyStream()
	keys := make([]string, len(debts))
	for i, d := range debts {
		keys[i] = receiptLockKey(stream, epoch, d.object)
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := advisorystore.TryCILosses(keys).Query(ctx, tx)
		if err != nil {
			return err
		}
		granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		var free []receiptDebt
		var places []int
		for i, key := range keys {
			if slices.Contains(granted, key) {
				free, places = append(free, debts[i]), append(places, i)
			} else {
				busy = append(busy, i)
			}
		}
		if len(free) == 0 {
			return nil
		}
		taken, err := s.claimReceiptsIn(ctx, tx, free, through, CIRepairClaimLease)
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

// claimReceiptsIn claims, for each debt whose copy a ready loss range holds, the rows of its object
// through the boundary, as main claims them: a row of the object whose copy came after the range is
// claimed with it, since the one read at the boundary answers it too. The debt stands at the exact copy
// sequence of its stored row (ci_receipt_exact_copy_seq): a row that names no copy sequence, as every
// row of main's release does, at its raw_seq, as main places it, and a row with no accepted copy in no
// range.
func (s *RepairStep) claimReceiptsIn(ctx context.Context, tx pgx.Tx, debts []receiptDebt, through int64, leaseGone time.Duration) ([]int, error) {
	objects := make([]lanerepair.Object, len(debts))
	raws, copies, deliveries := make([]int64, len(debts)), make([]int64, len(debts)), make([]string, len(debts))
	created, ids := make([]*time.Time, len(debts)), make([]*int64, len(debts))
	for i, d := range debts {
		objects[i], raws[i], copies[i], deliveries[i], created[i], ids[i] = d.object, d.rawSeq, d.copySeq, d.delivery, d.statusCreated, d.statusID
	}
	if err := SettleReceiptsByStatusVersion(ctx, tx); err != nil {
		return nil, err
	}
	stream := s.Publisher.CopyStream()
	places, err := collect(ctx, tx, `with claim_time as materialized (select clock_timestamp() as stamp)
		update ci_receipt_debts d set claimed_through = $10, claimed_at = claim_time.stamp - $13::bigint * interval '1 microsecond',
			lease_through = $10, answer_after = claim_time.stamp, claim_versioned = true
		from claim_time, unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[], $8::text[],
				$14::timestamptz[], $15::bigint[], $16::bigint[])
			with ordinality as a(repo, head_sha, kind, object_id, context, attempt, raw_seq, delivery, status_created_at, status_id, copy_seq, n)
		where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id
			and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = $9 and d.claimed_through < d.raw_seq
			and greatest(d.raw_seq, coalesce(d.copy_seq, 0)) <= $10
			and d.raw_stream = $12
			and (d.status_created_at, coalesce(d.status_id, 0)) is not distinct from (a.status_created_at, coalesce(a.status_id, 0))
			and exists (select 1 from ci_event_positions p where p.durable = $11 and p.worker = 0 and p.stream_epoch = $9)
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = a.repo
				and (prior.kind <> 'status' or prior.head_sha = a.head_sha) and prior.kind = a.kind and prior.object_id = a.object_id
				and prior.context = a.context and prior.attempt = a.attempt and prior.stream_epoch = $9
				and prior.raw_stream = $12
				and (prior.claim_versioned or (prior.status_created_at, coalesce(prior.status_id, 0))
					is not distinct from (d.status_created_at, coalesce(d.status_id, 0)))
				and prior.claimed_through > 0 and prior.claimed_through >= `+claimReachOfA+`)
			and not exists (select 1 from ci_event_parked p where p.delivery = a.delivery and p.kind = a.kind and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u join ci_loss_recovery l on l.stream_epoch = $9 and l.phase = 'ready'
					and `+exactSeqOfU+` between l.first_seq and l.last_seq
				where (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				(a.repo, a.head_sha, a.kind, a.object_id, a.context, a.attempt, $9)
				and u.raw_seq = a.raw_seq and u.delivery_guid = a.delivery and u.claimed_through < u.raw_seq
				and u.raw_stream = $12)
		returning a.n::int - 1`, func(place *int) []any { return []any{place} },
		append(objectColumns(objects), raws, deliveries, debts[0].epoch, through, copyPositionKey(stream), stream, leaseGone.Microseconds(),
			created, ids, copies)...)
	slices.Sort(places)
	return slices.Compact(places), err
}

func (s *RepairStep) lockReceiptObjects(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object) error {
	keys := make([]string, len(objects))
	for i, o := range objects {
		keys[i] = receiptLockKey(s.Publisher.CopyStream(), epoch, o)
	}
	_, err := advisorystore.LockCILosses(keys).Exec(ctx, tx)
	return err
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, receipt string) error {
	_, err := advisorystore.LockCILoss(receipt).Exec(ctx, tx)
	return err
}

const receiptReleaseTimeout = 10 * time.Second

func receiptLockKey(stream string, epoch int64, o lanerepair.Object) string {
	return fmt.Sprintf("%s:%d:%v", stream, epoch, receiptObjectKey(o))
}
