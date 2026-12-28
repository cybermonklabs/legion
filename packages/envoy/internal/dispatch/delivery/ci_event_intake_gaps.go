//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciGapsLost = cievents.CIIntakeGapAlertMessage

// ciJumpUnproved reports a jump in the copy durable's deliveries that this process cannot
// attribute, which may hide copies that left the stream. It is not the lost-messages line: the
// span is held until no reader can be handed one of its copies, then recorded as a gap the durable
// did not prove, and the alert for the jump reads envoy_dispatch_ci_intake_gap_unproved_total.
const ciJumpUnproved = "dispatch ci intake: a jump in the durable's deliveries this process cannot attribute"

const (
	ciGapOldestUncommitted = "oldest_uncommitted"
	ciGapConsumerRecreated = "consumer_recreated"
	ciGapStreamRecreated   = "stream_recreated"
	ciGapRetentionPrefix   = "retention_prefix"
	ciGapUnattributedJump  = "unattributed_delivery_jump"
	ciGapFilterNarrowed    = "consumer_filter_not_the_whole_stream"
	// ciGapRetentionTail: the durable has nothing left to deliver, and the stream's first sequence
	// has passed copies after the last one the lane holds. No later delivery proves them lost yet,
	// and the stream's report alone could be a lagging replica's.
	ciGapRetentionTail = "retention_tail_unproved"
)

// ciGapProvedReasons are the reasons of a range the durable's deliveries proved lost: it names its
// copies exactly, and its loss range and gap rows are the durable's proof.
var ciGapProvedReasons = map[string]bool{ciGapRetentionPrefix: true}

// ciGapUnprovedReasons are the reasons of a span that names its copies exactly but that no delivery
// proved lost. A gap of a reason in neither set is of unknown extent.
var ciGapUnprovedReasons = map[string]bool{ciGapRetentionTail: true, ciGapUnattributedJump: true, ciGapFilterNarrowed: true}

type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	ackFloor            uint64
	deliveries          []ciDelivery
	metadataOnly        bool
	proveLoss           bool
	filterCovers        bool
	// startsAtFirst: the consumer delivers from the first message the stream holds, so the first
	// delivery of a replacement proves the copies before it gone. A consumer created to start later
	// passes over copies the stream still holds.
	startsAtFirst bool
	// othersPending: the durable holds unacknowledged deliveries that are not this lane's, which
	// another reader may still acknowledge or hand back for redelivery.
	othersPending   bool
	consumerCreated int64
	now             time.Time
	ruleNow         time.Time
	maxAge          time.Duration
	quiet           bool
	// lostFrom is the first copy this lane handed back for a retry when the broker holds nothing for
	// any reader, or 0: such a copy left the stream unapplied unless another reader applied it.
	lostFrom    uint64
	oldest      time.Time
	oldestFound bool
}

type ciDelivery struct {
	seq, consumerSeq uint64
	published        time.Time
	redelivered      bool
}

type ciDeliveryFrontier struct {
	epoch       int64
	created     int64
	seq         uint64
	consumerSeq uint64
	at          time.Time
	chain       bool
	known       bool
}

type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
	deliveredSeq           uint64
	deliveredAt            time.Time
	deliveredConsumerSeq   uint64
	deliveredEpoch         int64
	deliveredCreated       int64
	deliveredKnown         bool
}

type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	count             uint64
	from, to          time.Time
	reason            string
}

type ciGapFinding struct {
	position           ciPosition
	first              bool
	recreated          bool
	gaps               []ciGap
	frontier           ciDeliveryFrontier
	consumerChanged    bool
	unattributed       int
	unattributedReason string
	recoveryUnknown    string
	reading            ciStreamReading
	recoveryFirstSeq   uint64
	recoveryLastSeq    uint64
	// jumps are the spans this watch's unattributable deliveries jumped over; held are the spans the
	// lane still waits on after this watch.
	jumps []ciGap
	held  []ciJump
}

// ciJump is a span an unattributable delivery jumped over. Another reader may still hold some of
// its copies, so the lane waits until the durable holds no unacknowledged delivery but its own, or
// until the copy stream's age limit has passed since the delivery that jumped it: every copy of
// the span was published before that delivery, so no reader can be handed one of them after it. A
// copy of the span not delivered by then never will be, and the span is recorded as a gap the
// durable did not prove. The lane stores the spans it holds with its position, so a holder that
// stops leaves them to the next.
type ciJump struct {
	gap       ciGap
	delivered map[uint64]bool
}

// judgeCIJumps adds this watch's jumps to the held ones, counts the deliveries that fill them, and
// moves each span whose copies another reader can no longer deliver into the finding's gaps.
func judgeCIJumps(held []ciJump, finding *ciGapFinding, reading ciStreamReading) []ciJump {
	for _, gap := range finding.jumps {
		held = append(held, ciJump{gap: gap, delivered: map[uint64]bool{}})
	}
	var kept []ciJump
	for _, jump := range held {
		if jump.gap.epoch != reading.epoch {
			continue
		}
		for _, d := range reading.deliveries {
			if d.seq >= jump.gap.firstSeq && d.seq <= jump.gap.lastSeq {
				jump.delivered[d.seq] = true
			}
		}
		ruleNow := reading.ruleNow
		if ruleNow.IsZero() {
			ruleNow = reading.now
		}
		aged := reading.maxAge > 0 && !jump.gap.to.IsZero() && !ruleNow.IsZero() && !ruleNow.Before(jump.gap.to.Add(reading.maxAge))
		switch {
		case uint64(len(jump.delivered)) > jump.gap.lastSeq-jump.gap.firstSeq:
		case !reading.othersPending || aged:
			finding.gaps = append(finding.gaps, jump.gap)
		default:
			kept = append(kept, jump)
		}
	}
	return kept
}

// ciTailGap is the span between the last copy the lane holds and the stream's first sequence,
// found while the durable has nothing left to deliver. A copy the lane handed back that the broker
// no longer holds for any reader starts the span. Nothing after it proves it lost, so it is a gap
// the durable did not prove: the record reads the heads it may hold as incomplete, and the repair
// reads only the receipts of its copies that never applied, once the stream has passed it.
func ciTailGap(stored ciPosition, finding ciGapFinding, reading ciStreamReading, now time.Time) (ciGap, bool) {
	if !reading.proveLoss || !reading.quiet || finding.recreated || finding.consumerChanged || reading.epoch != stored.epoch {
		return ciGap{}, false
	}
	through := max(stored.fetchedSeq, stored.lastAppliedSeq)
	if finding.frontier.known && finding.frontier.epoch == stored.epoch {
		through = max(through, finding.frontier.seq)
	}
	if reading.lostFrom > 0 && reading.lostFrom <= through {
		through = reading.lostFrom - 1
	}
	if reading.firstSeq <= through+1 || reading.firstSeq > reading.lastSeq+1 {
		return ciGap{}, false
	}
	from := stored.lastAppliedPublishedAt
	if !stored.behindSince.IsZero() && stored.behindSince.Before(from) {
		from = stored.behindSince
	}
	return ciGap{epoch: stored.epoch, firstSeq: through + 1, lastSeq: reading.firstSeq - 1, count: 1,
		from: from, to: now, reason: ciGapRetentionTail}, true
}

func findCIGaps(stored ciPosition, reading ciStreamReading, frontier ciDeliveryFrontier, now time.Time) ciGapFinding {
	if !reading.now.IsZero() {
		now = reading.now
	}
	if !stored.stored {
		start := ciPositionStart(reading)
		return ciGapFinding{first: true, position: ciPosition{
			stored: true, epoch: reading.epoch, fetchedSeq: start, lastAppliedSeq: start,
			lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now,
		}}
	}
	if stored.epoch != reading.epoch || reading.lastSeq < stored.fetchedSeq {
		start := reading.lastSeq
		if reading.metadataOnly {
			start = ciPositionStart(reading)
		}
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1,
				count: 1, from: stored.lastAppliedPublishedAt, to: now, reason: ciGapStreamRecreated}},
			position: ciPosition{stored: true, epoch: reading.epoch, fetchedSeq: start,
				lastAppliedSeq: start, lastAppliedPublishedAt: now, consumerCreated: reading.consumerCreated, behindSince: now},
		}
	}
	finding := ciGapFinding{position: stored}
	ruleNow := now
	if !reading.ruleNow.IsZero() {
		ruleNow = reading.ruleNow
	}
	createdChanged := stored.consumerCreated != 0 && stored.consumerCreated != reading.consumerCreated
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if reading.metadataOnly && reading.lastSeq <= stored.lastAppliedSeq {
		tooOld = false
	}
	var lost []ciGap
	finding.consumerChanged = createdChanged
	replacedFrom := stored.lastAppliedPublishedAt
	if !stored.behindSince.IsZero() && stored.behindSince.Before(replacedFrom) {
		replacedFrom = stored.behindSince
	}
	if reading.proveLoss {
		judged := stored
		if createdChanged && reading.startsAtFirst {
			judged.deliveredKnown, judged.deliveredSeq, judged.deliveredConsumerSeq = true, stored.fetchedSeq, 0
			judged.deliveredAt, judged.deliveredEpoch, judged.deliveredCreated = replacedFrom, reading.epoch, reading.consumerCreated
		}
		finding.frontier, lost, finding.jumps = findDeliveredLoss(judged, reading, frontier)
		finding.gaps = append(finding.gaps, lost...)
		finding.unattributed = len(finding.jumps)
		finding.unattributedReason = ciGapUnattributedJump
		if !reading.filterCovers {
			finding.unattributedReason = ciGapFilterNarrowed
		}
		for i := range finding.jumps {
			finding.jumps[i].reason = finding.unattributedReason
		}
	}
	if createdChanged || tooOld && !reading.metadataOnly {
		seq := stored.fetchedSeq + 1
		from, to := stored.behindSince, ruleNow.Add(-reading.maxAge)
		reason := ciGapOldestUncommitted
		if createdChanged {
			reason = ciGapConsumerRecreated
			from, to = replacedFrom, now
		}
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			count: 1, from: from, to: to, reason: reason})
	}
	finding.position.consumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.behindSince = now
	} else if reading.oldestFound {
		finding.position.behindSince = reading.oldest
	}
	return finding
}

// findDeliveredLoss judges the deliveries of one watch against the frontier this holder reached,
// or the pair the last holder saved. Only a delivery whose consumer sequence follows the one
// before it proves that the durable passed the stream sequences between them: the consumer's
// sequence counts every message it ever delivered, so an unbroken consumer sequence over a jump
// in stream sequences means the stream no longer holds what lies between.
//
// Two conditions carry that reading. The frontier must come from the consumer incarnation that is
// delivering now, since a replacement consumer counts from its own start. The consumer's filters
// must be the whole stream's subjects, since a narrower filter passes over messages the stream
// still holds. Where either fails, a jump is counted as unattributable and proves nothing.
func findDeliveredLoss(stored ciPosition, reading ciStreamReading, held ciDeliveryFrontier) (ciDeliveryFrontier, []ciGap, []ciGap) {
	f := ciDeliveryFrontier{epoch: stored.epoch, created: reading.consumerCreated}
	if stored.deliveredKnown && reading.consumerCreated != 0 &&
		stored.deliveredEpoch == reading.epoch && stored.deliveredCreated == reading.consumerCreated {
		f.seq, f.consumerSeq, f.at, f.chain, f.known = stored.deliveredSeq, stored.deliveredConsumerSeq, stored.deliveredAt, true, true
	}
	if held.known && held.epoch == stored.epoch && held.created == reading.consumerCreated {
		f = held
	}
	deliveries := slices.SortedFunc(slices.Values(reading.deliveries), func(a, b ciDelivery) int {
		return cmp.Compare(a.consumerSeq, b.consumerSeq)
	})
	var gaps, jumps []ciGap
	for _, d := range deliveries {
		followed := f.known && d.consumerSeq == f.consumerSeq+1
		switch {
		case !f.known || d.seq <= f.seq+1:
		case followed && f.chain && !d.redelivered && reading.filterCovers:
			gaps = append(gaps, ciGap{epoch: stored.epoch, firstSeq: f.seq + 1, lastSeq: d.seq - 1,
				count: 1, from: f.at, to: d.published, reason: ciGapRetentionPrefix})
		default:
			jumps = append(jumps, ciGap{epoch: stored.epoch, firstSeq: f.seq + 1, lastSeq: d.seq - 1,
				count: 1, from: f.at, to: d.published})
		}
		f.epoch, f.created, f.consumerSeq, f.known = stored.epoch, reading.consumerCreated, d.consumerSeq, true
		if d.seq > f.seq {
			f.seq, f.at = d.seq, d.published
			f.chain = !d.redelivered
		} else if !followed {
			f.chain = false
		}
	}
	if !reading.filterCovers {
		f.chain = false
	}
	return f, gaps, jumps
}

func ciPositionStart(reading ciStreamReading) uint64 {
	if reading.metadataOnly {
		// Delivered includes unacknowledged messages from the previous holder. The ACK floor
		// does not advance past an earlier unacknowledged delivery.
		return reading.ackFloor
	}
	if reading.firstSeq > 0 {
		return max(reading.delivered, reading.firstSeq-1)
	}
	return reading.delivered
}

var errCIDurableGone = errors.New("the durable is no longer on the hub")

var errCIHoldLost = errors.New("the CI intake's hold is no longer this process's")

// watchCIPosition judges one watch of a CI durable and commits what it finds with the durable's
// position. holder is the process that holds the intake's lease: the write refuses to run unless
// that lease is still live and still names it, so a holder that lost it cannot overwrite its
// successor's checkpoint. carry holds proved losses an earlier watch could not commit.
func watchCIPosition(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context) (ciStreamReading, error),
	frontier ciDeliveryFrontier, holder uuid.UUID, carry []ciGap, now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPositionHolding(ctx, pool, positionKey, read, frontier, holder, carry, nil, now)
}

// watchCIPositionHolding is watchCIPosition with the jumped spans the lane still holds; the
// finding's held are the ones it holds after this watch.
func watchCIPositionHolding(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context) (ciStreamReading, error),
	frontier ciDeliveryFrontier, holder uuid.UUID, carry []ciGap, held []ciJump, now time.Time) (ciGapFinding, []ciGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := readCIPosition(ctx, tx, positionKey, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	reading, err := read(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	// The hub read above takes as long as the hub does, so the lease is locked after it: a
	// successor's take waits only for this transaction's writes, and no write runs unless the
	// lease is still this holder's by the database's own clock.
	if holder != uuid.Nil {
		var live bool
		err := tx.QueryRow(ctx, `select h.holder = $2 and h.expires_at > clock_timestamp() from duty_holds h
			where h.name = $1 for update`, intakeHoldName(positionKey), holder).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) {
			return ciGapFinding{reading: reading}, nil, errCIHoldLost
		}
		if err != nil {
			return ciGapFinding{reading: reading}, nil, err
		}
		if !live {
			return ciGapFinding{reading: reading}, nil, errCIHoldLost
		}
	}
	finding := findCIGaps(stored, reading, frontier, now)
	watchLoss := positionKey == bus.DispatchCIDurable || positionKey == bus.DispatchCICopiesPosition
	if watchLoss && stored.stored {
		var carried []ciGap
		for _, gap := range carry {
			if gap.epoch == reading.epoch {
				carried = append(carried, gap)
			}
		}
		finding.gaps = append(carried, finding.gaps...)
	}
	if !watchLoss {
		finding.gaps = nil
	}
	receiptFloor := positionKey == cievidence.ReceiptsDurable
	restart := false
	if receiptFloor {
		var ledgerFrom *int64
		if stored.stored {
			if err := tx.QueryRow(ctx, `select ledger_from from ci_event_positions where durable = $1 and worker = 0`, positionKey).Scan(&ledgerFrom); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
		replaced := stored.stored && !finding.recreated && stored.consumerCreated != reading.consumerCreated
		if replaced {
			finding.position.lastAppliedSeq, finding.position.fetchedSeq = reading.ackFloor, reading.ackFloor
		}
		restart = finding.first || finding.recreated || replaced || ledgerFrom == nil
	}
	ackAdvance := !watchLoss && reading.ackFloor > finding.position.lastAppliedSeq
	floorUnproved := false
	if ackAdvance && receiptFloor && !restart {
		if from := max(finding.position.lastAppliedSeq+1, reading.firstSeq); from <= reading.ackFloor {
			if err := tx.QueryRow(ctx, `select exists (select 1 from generate_series($2::bigint, $3::bigint) s
				where not exists (select 1 from ci_receipt_commits c where c.stream_epoch = $1 and c.seq = s))`,
				reading.epoch, int64(from), int64(reading.ackFloor)).Scan(&floorUnproved); err != nil {
				return ciGapFinding{}, nil, err
			}
		}
	}
	if ackAdvance {
		finding.position.lastAppliedSeq = reading.ackFloor
		finding.position.fetchedSeq = max(finding.position.fetchedSeq, reading.ackFloor)
		finding.position.lastAppliedPublishedAt = reading.now
	}
	if watchLoss && stored.stored && positionKey == bus.DispatchCICopiesPosition {
		if tail, ok := ciTailGap(stored, finding, reading, now); ok {
			finding.gaps = append(finding.gaps, tail)
			// The next watch judges from the tail's end, so a quiet durable records the span once.
			finding.position.fetchedSeq = max(finding.position.fetchedSeq, tail.lastSeq)
		}
		held, err = heldCIJumps(ctx, tx, positionKey, held)
		if err != nil {
			return finding, nil, err
		}
		finding.held = judgeCIJumps(held, &finding, reading)
		if err := storeHeldCIJumps(ctx, tx, positionKey, finding.held); err != nil {
			return finding, nil, err
		}
		observed := reading.now
		if observed.IsZero() {
			observed = now
		}
		for _, gap := range finding.gaps {
			capture, last := cievents.CaptureCILossRange, gap.lastSeq
			switch {
			case ciGapProvedReasons[gap.reason]:
			case gap.reason == ciGapConsumerRecreated:
				capture, last = cievents.CaptureCIUnprovedRange, reading.lastSeq
			case ciGapUnprovedReasons[gap.reason]:
				capture = cievents.CaptureCIUnprovedRange
			default:
				continue
			}
			unknown, err := capture(ctx, tx, gap.epoch, gap.firstSeq, last, gap.from, observed)
			if err != nil {
				return finding, nil, err
			}
			if unknown != "" && finding.recoveryUnknown == "" {
				finding.recoveryUnknown, finding.recoveryFirstSeq, finding.recoveryLastSeq = unknown, gap.firstSeq, last
			}
		}
	} else if watchLoss && stored.stored {
		finding.recoveryUnknown, err = cievents.CaptureCILoss(ctx, tx, bus.DispatchCIDurable, stored.epoch,
			stored.lastAppliedSeq, stored.lastAppliedPublishedAt, bus.NotificationStreamState{
				Epoch: reading.epoch, FirstSeq: reading.firstSeq, LastSeq: reading.lastSeq, Now: reading.now,
			})
		if err != nil {
			return finding, nil, err
		}
		if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
			finding.recoveryFirstSeq, finding.recoveryLastSeq = stored.lastAppliedSeq+1, reading.firstSeq-1
		}
	}
	var counted []ciGap
	// Count and close only the dedicated copy stream's gaps, including its replaced epoch.
	var gapEpochs []int64
	if positionKey == bus.DispatchCICopiesPosition {
		gapEpochs = []int64{reading.epoch}
		if finding.recreated && stored.epoch != reading.epoch {
			gapEpochs = append(gapEpochs, stored.epoch)
		}
	}
	if watchLoss {
		inserted, gaps, changed, err := storeCIGaps(ctx, tx, finding)
		if err != nil {
			return finding, nil, err
		}
		if changed {
			if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				return finding, nil, err
			}
		}
		rows, err := countCIGaps(ctx, tx, now, inserted, gapEpochs)
		if err != nil {
			return finding, nil, err
		}
		counted = append(gaps, rows...)
	}
	if watchLoss && reading.quiet {
		closedAt := reading.now
		if closedAt.IsZero() {
			closedAt = now
		}
		prefixResolved := !reading.metadataOnly ||
			finding.frontier.seq <= finding.position.lastAppliedSeq
		if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1
			where closed_at is null and (stream_epoch <> $2 or $3)
				and ($4::bigint[] is null or stream_epoch = any($4))`, closedAt, reading.epoch, prefixResolved, gapEpochs); err != nil {
			return finding, nil, err
		}
	}
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since,
					delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6, $7, $8, $9, $10, $11)`,
			positionKey, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince,
			ciDeliveredArg(finding.frontier, int64(finding.frontier.seq)), ciDeliveredArg(finding.frontier, int64(finding.frontier.consumerSeq)),
			ciDeliveredAt(finding.frontier),
			ciDeliveredArg(finding.frontier, finding.frontier.epoch), ciDeliveredArg(finding.frontier, finding.frontier.created))
	} else if finding.position != stored || finding.frontier.known || finding.consumerChanged {
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end,
			delivered_seq = case when $8 then null when $12 then $10 else coalesce($10, delivered_seq) end,
			delivered_consumer_seq = case when $8 then null when $12 then $11 else coalesce($11, delivered_consumer_seq) end,
			delivered_at = case when $8 then null when $12 then $13 else coalesce($13, delivered_at) end,
			delivered_epoch = case when $8 then null when $12 then $14 else coalesce($14, delivered_epoch) end,
			delivered_consumer_created = case when $8 then null when $12 then $15 else coalesce($15, delivered_consumer_created) end
			where durable = $1 and worker = 0`,
			positionKey, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated,
			ackAdvance, ciDeliveredArg(finding.frontier, int64(finding.frontier.seq)), ciDeliveredArg(finding.frontier, int64(finding.frontier.consumerSeq)),
			finding.consumerChanged, ciDeliveredAt(finding.frontier),
			ciDeliveredArg(finding.frontier, finding.frontier.epoch), ciDeliveredArg(finding.frontier, finding.frontier.created))
	}
	if err != nil {
		return finding, nil, err
	}
	if receiptFloor {
		if _, err := tx.Exec(ctx, `update ci_event_positions set
				ledger_from = case when $2 then $4 else ledger_from end,
				ack_unproved_at = case when $2 then null when $3 then coalesce(ack_unproved_at, clock_timestamp()) else ack_unproved_at end
			where durable = $1 and worker = 0`, positionKey, restart, floorUnproved, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
		if _, err := tx.Exec(ctx, `delete from ci_receipt_commits where stream_epoch <> $1 or seq <= $2`,
			finding.position.epoch, int64(finding.position.lastAppliedSeq)); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return finding, nil, err
	}
	return finding, counted, nil
}

// storedCIJump is a held span as the copy lane's position row keeps it (held_jumps).
type storedCIJump struct {
	Epoch  int64     `json:"epoch"`
	First  uint64    `json:"first_seq"`
	Last   uint64    `json:"last_seq"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

// heldCIJumps returns the spans the position row holds, each with the deliveries of it this process
// has counted: a holder that takes the lane from one that stopped judges the spans that one held.
// The row is locked for this watch, and a span this process holds that the row does not was
// settled by another holder.
func heldCIJumps(ctx context.Context, tx pgx.Tx, positionKey string, local []ciJump) ([]ciJump, error) {
	var raw string
	if err := tx.QueryRow(ctx, `select held_jumps::text from ci_event_positions where durable = $1 and worker = 0`, positionKey).Scan(&raw); err != nil {
		return nil, err
	}
	var stored []storedCIJump
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return nil, fmt.Errorf("read the jumps %s holds: %w", positionKey, err)
	}
	held := make([]ciJump, 0, len(stored))
	for _, s := range stored {
		jump := ciJump{gap: ciGap{epoch: s.Epoch, firstSeq: s.First, lastSeq: s.Last, count: 1, from: s.From, to: s.To, reason: s.Reason},
			delivered: map[uint64]bool{}}
		for _, l := range local {
			if l.gap.epoch == s.Epoch && l.gap.firstSeq == s.First && l.gap.lastSeq == s.Last {
				jump.delivered = l.delivered
				break
			}
		}
		held = append(held, jump)
	}
	return held, nil
}

// storeHeldCIJumps writes the spans the lane holds after this watch with its position.
func storeHeldCIJumps(ctx context.Context, tx pgx.Tx, positionKey string, held []ciJump) error {
	stored := make([]storedCIJump, 0, len(held))
	for _, j := range held {
		stored = append(stored, storedCIJump{Epoch: j.gap.epoch, First: j.gap.firstSeq, Last: j.gap.lastSeq,
			From: j.gap.from, To: j.gap.to, Reason: j.gap.reason})
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update ci_event_positions set held_jumps = $2::jsonb where durable = $1 and worker = 0`, positionKey, string(raw))
	return err
}

// The saved pair is this holder's proof that it saw every delivery from the stream sequence to the
// consumer sequence. A holder whose chain is broken writes nothing, and leaves the last holder's
// pair for the next one to judge against.
func ciDeliveredArg(frontier ciDeliveryFrontier, value int64) *int64 {
	if !frontier.known || !frontier.chain {
		return nil
	}
	stored := value
	return &stored
}

// ciDeliveredAt is the publish time of the saved pair's delivery. The next holder dates a proved
// loss from it: no copy the range lost was published before the delivery that precedes the range.
func ciDeliveredAt(frontier ciDeliveryFrontier) *time.Time {
	if !frontier.known || !frontier.chain {
		return nil
	}
	at := frontier.at
	return &at
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

// storeCIGaps writes each finding's gap. A range the durable proved, an unproved tail, an
// unattributable jump and a narrowed filter's span name their copies exactly, as an operator's
// purge row does, and the rows of a stream epoch that name their copies are disjoint: such a gap
// first takes away the copies a row of its epoch already names, and writes the pieces left, each a
// row of its own, which a covered loss range of that extent lifts from the lane gap. Merged into
// another row, a range would name copies the durable delivered, or reach past the loss range that
// covers it. So no copy is counted twice, and observing a range again changes no row: it neither
// moves a row's time nor counts again. A range the durable proved makes the part of each unproved
// row it holds that row's proof: a row the intake wrote is cut at the proof's ends, and an
// operator's row, which keeps the range the purge wrote, is marked where the proof holds it whole.
// It also measures, at its anchor, each row an age alarm of #13897 left whose anchor it holds, even
// where another row names that copy. A gap of unknown extent (the age alarm's and a replacement's
// fetched_seq+1 is a guess) takes nothing away and extends the epoch's latest open row of unknown
// extent. The watch writes under its position row's lock, which ci-purge takes before it writes,
// so no other writer adds a row of the epoch while the watch reads them.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, bool, error) {
	inserted := map[int64]string{}
	var counted []ciGap
	changed := false
	for _, gap := range finding.gaps {
		proved := ciGapProvedReasons[gap.reason]
		if !proved && !ciGapUnprovedReasons[gap.reason] {
			var id int64
			var updated bool
			err := tx.QueryRow(ctx, `with prior as materialized (
				select id from ci_event_gaps where stream_epoch = $1 and closed_at is null and not durable_proved and unmeasured
				order by id desc limit 1 for update
			), extended as (
				update ci_event_gaps set
					first_seq = least(first_seq, $2), last_seq = greatest(last_seq, $3),
					gap_from = least(gap_from, $4), gap_to = greatest(gap_to, $5)
				where id = (select id from prior)
				returning id
			)
			select id, exists (select 1 from extended) from prior`,
				gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to).Scan(&id, &updated)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				err = tx.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
					values ($1, $2, $3, $4, $5) returning id`,
					gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to).Scan(&id)
				if err == nil {
					inserted[id] = gap.reason
					updated = true
				}
			case err == nil && gap.reason != ciGapOldestUncommitted:
				counted = append(counted, gap)
			}
			if err != nil {
				return nil, nil, false, err
			}
			changed = changed || updated
			continue
		}
		if proved {
			anchored, err := proveCIGapRows(ctx, tx, gap)
			if err != nil {
				return nil, nil, false, err
			}
			changed = changed || anchored
		}
		rows, err := tx.Query(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, durable_proved, unmeasured)
			select $1, lower(piece), upper(piece) - 1, $4, $5, $6, false
			from unnest(int8multirange(int8range($2, $3, '[]')) - (
				select coalesce(range_agg(int8range(first_seq, last_seq, '[]')), '{}') from ci_event_gaps
				where stream_epoch = $1 and not unmeasured and first_seq <= last_seq)) as piece
			returning id`,
			gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq), gap.from, gap.to, proved)
		if err != nil {
			return nil, nil, false, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return nil, nil, false, err
		}
		for _, id := range ids {
			inserted[id] = gap.reason
		}
		changed = changed || len(ids) > 0
	}
	return inserted, counted, changed, nil
}

// proveCIGapRows makes gap, a range the durable proved, the proof of the rows of its epoch that
// name its copies unproved, and measures at its anchor each age alarm's row whose anchor it holds.
// A row the intake wrote that reaches past the proof keeps its parts outside it as rows of their
// own, with its times and its count, so the epoch's rows stay disjoint and nothing counts again.
// It reports whether an age alarm's row changed, which changes the lane gap.
func proveCIGapRows(ctx context.Context, tx pgx.Tx, gap ciGap) (bool, error) {
	// The age alarm knew that the copy at its anchor waited past the age limit, so a proof that
	// holds that copy measures the alarm's row at it, whatever row names the proof's copies.
	tag, err := tx.Exec(ctx, `update ci_event_gaps set unmeasured = false, durable_proved = true, first_seq = unapplied_from, last_seq = unapplied_from
		where stream_epoch = $1 and unmeasured and unapplied_from between $2 and $3`,
		gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq))
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `with cut as materialized (
		select id from ci_event_gaps
		where stream_epoch = $1 and not unmeasured and not durable_proved and first_seq <= $3 and last_seq >= $2
			and (not operator_purge or first_seq >= $2 and last_seq <= $3) and false
	), outside as (
		insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, detected_at, closed_at, counted_at, unmeasured)
		select g.stream_epoch, p.first_seq, p.last_seq, g.gap_from, g.gap_to, g.detected_at, g.closed_at, g.counted_at, false
		from cut c join ci_event_gaps g on g.id = c.id
		cross join lateral (values (g.first_seq, $2::bigint - 1), ($3::bigint + 1, g.last_seq)) as p (first_seq, last_seq)
		where p.first_seq <= p.last_seq
	)
	update ci_event_gaps g set durable_proved = true, first_seq = greatest(g.first_seq, $2), last_seq = least(g.last_seq, $3)
	from cut c where g.id = c.id`,
		gap.epoch, int64(gap.firstSeq), int64(gap.lastSeq))
	return tag.RowsAffected() > 0, err
}

// countCIGaps counts each row of the epochs that no check counted yet, whoever wrote it: a row that
// names its copies counts each of them, and a row of unknown extent counts 1. The rows of an epoch
// that name their copies are disjoint, so each copy counts once.
func countCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string, epochs []int64) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `update ci_event_gaps set counted_at = $1 where counted_at is null
		and ($2::bigint[] is null or stream_epoch = any($2))
		returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured`, now, epochs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type counted struct {
		id  int64
		gap ciGap
	}
	var found []counted
	for rows.Next() {
		var row counted
		var first, last int64
		var unmeasured bool
		if err := rows.Scan(&row.id, &row.gap.epoch, &first, &last, &row.gap.from, &row.gap.to, &unmeasured); err != nil {
			return nil, err
		}
		row.gap.firstSeq, row.gap.lastSeq, row.gap.count = uint64(first), uint64(last), 1
		if !unmeasured && last >= first {
			row.gap.count = uint64(last-first) + 1
		}
		row.gap.reason = ciGapRecordedOutside
		if reason, ok := inserted[row.id]; ok {
			row.gap.reason = reason
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(found, func(a, b counted) int { return cmp.Compare(a.id, b.id) })
	gaps := make([]ciGap, 0, len(found))
	for _, row := range found {
		gaps = append(gaps, row.gap)
	}
	return gaps, nil
}

const (
	ciPositionRead = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at),
		delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created
		from ci_event_positions where durable = $1 and worker = 0`
	ciPositionReadForUpdate = ciPositionRead + ` for update`
)

func readCIPosition(ctx context.Context, q store.Queryer, durable string, forUpdate bool) (ciPosition, error) {
	var row pgx.Row
	if forUpdate {
		row = q.QueryRow(ctx, ciPositionReadForUpdate, durable)
	} else {
		row = q.QueryRow(ctx, ciPositionRead, durable)
	}
	var position ciPosition
	var fetched, applied int64
	var deliveredSeq, deliveredConsumer, deliveredEpoch, deliveredCreated *int64
	var deliveredAt *time.Time
	err := row.Scan(&position.epoch, &fetched, &applied, &position.lastAppliedPublishedAt,
		&position.consumerCreated, &position.behindSince, &deliveredSeq, &deliveredConsumer, &deliveredAt,
		&deliveredEpoch, &deliveredCreated)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	if deliveredSeq != nil && deliveredConsumer != nil && deliveredAt != nil && deliveredEpoch != nil && deliveredCreated != nil {
		position.deliveredKnown = true
		position.deliveredSeq, position.deliveredConsumerSeq = uint64(*deliveredSeq), uint64(*deliveredConsumer)
		position.deliveredAt = *deliveredAt
		position.deliveredEpoch, position.deliveredCreated = *deliveredEpoch, *deliveredCreated
	}
	return position, nil
}

func recordCIFetch(ctx context.Context, pool *store.Pool, durable string, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	tag, err := pool.Exec(ctx, `update ci_event_positions set
			fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
			fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
			oldest_open_published_at = $5
		where durable = $1 and worker = 0 and stream_epoch = $2`, durable, epoch, int64(newestSeq), newest, oldest)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("dispatch ci intake: fetch position has no row for the stream epoch")
	}
	return nil
}
