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
// attribute, which may hide copies that left the stream. It is not the lost-copies line: the span
// is held until no reader can be handed one of its copies, then recorded as a gap the durable did
// not prove, and the alert for the jump reads envoy_dispatch_ci_intake_gap_unproved_total.
const ciJumpUnproved = "dispatch ci intake: a jump in the durable's deliveries this process cannot attribute"

const (
	ciGapOldestUncommitted  = "oldest_uncommitted"
	ciGapConsumerRecreated  = "consumer_recreated"
	ciGapStreamRecreated    = "stream_recreated"
	ciGapRetentionPrefix    = "retention_prefix"
	ciGapUnattributedJump   = cievents.CIGapUnattributedJump
	ciGapFilterNarrowed     = cievents.CIGapFilterNarrowed
	ciGapAbsenceUnconfirmed = "delivery_gap_absence_unconfirmed"
	// ciGapRetentionTail: the durable has nothing left to deliver, and the stream's first sequence
	// has passed copies after the last one the lane holds. No later delivery proves them lost yet,
	// and the stream's report alone could be a lagging replica's.
	ciGapRetentionTail = cievents.CIGapRetentionTail
)

// ciGapMeasuredReasons are the stored reasons of rows that name their copies exactly: PR-α's metadata
// prefix, the rows of the copy durable's deliveries (a proof, a quiet tail, a jump), and a run of
// the copy lane's fetch record.
var ciGapMeasuredReasons = map[string]bool{
	cievents.CIGapMetadataPrefix:   true,
	cievents.CIGapRetentionPrefix:  true,
	cievents.CIGapRetentionTail:    true,
	cievents.CIGapUnattributedJump: true,
	cievents.CIGapFilterNarrowed:   true,
	ciGapFetchedNotApplied:         true,
	ciGapAbsenceUnconfirmed:        true,
}

// ciGapRetainedThroughOwnEnd are the stored reasons whose work row is retained through its own last
// copy: a loss the copy durable's deliveries proved names copies the stream no longer holds, so no
// copy of it can still be applied and the repair's applied gate asks nothing past it. A run of the
// copy lane's fetch record is the same: the durable's floor passed those copies, so it delivers
// none of them again. A tail or a jump is unproved: another reader may still hold its copies, so
// its work row is retained through the stream's last sequence at the watch, as a metadata prefix's
// is, and the gate waits for the durable's acknowledgement floor or the same consumer's position.
var ciGapRetainedThroughOwnEnd = map[string]bool{
	cievents.CIGapRetentionPrefix: true,
	ciGapFetchedNotApplied:        true,
}

type ciStreamReading struct {
	firstSeq, lastSeq   uint64
	firstTime, lastTime time.Time
	epoch               int64
	delivered           uint64
	ackFloor            uint64
	deliveries          []ciDelivery
	metadataOnly        bool
	// A copy lane judges loss from the durable's deliveries and confirmed broker absence.
	// It still records a quiet tail as unproved.
	proveLoss    bool
	filterCovers bool
	// A live copy watch carries a sorted list of sequences proved absent in this stream epoch.
	// A nonnil empty list means the watch obtained no proof.
	confirmedAbsent []uint64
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
	// lostFromPublished is the earliest publish time of the copies handed back, zero when unknown.
	lostFrom          uint64
	lostFromPublished time.Time
	oldest            time.Time
	oldestFound       bool
	answer            bus.NotificationStreamState
	corroboratedFirst uint64
	oldEnd, wentBack  bool
	// startsAtFirst says the durable delivers from the stream's first copy (deliver policy all), so a
	// replacement durable delivers every copy stored after it existed.
	startsAtFirst bool
}

type ciDelivery struct {
	seq, consumerSeq uint64
	published        time.Time
	redelivered      bool
}

// ciDeliveryFrontier is the last delivery a holder judged: its stream and consumer sequences, the
// stream and consumer incarnation that delivered it, and its publish time. atUnknown says at is no
// publish bound: the frontier is a replacement's start (consumer sequence 0) seeded while the
// position's publish provenance was not known. It stays unknown until a real delivery of the same
// stream and consumer replaces it, whatever the position learns later.
type ciDeliveryFrontier struct {
	epoch       int64
	created     int64
	seq         uint64
	consumerSeq uint64
	at          time.Time
	atUnknown   bool
	chain       bool
	known       bool
}

// bound is the lower publish bound the frontier gives the copies after it: at, or the stream
// epoch's creation time while at is unknown.
func (f ciDeliveryFrontier) bound(epoch int64) (time.Time, bool) {
	if f.atUnknown {
		return time.UnixMicro(epoch), true
	}
	return f.at, false
}

type ciPosition struct {
	stored                 bool
	epoch                  int64
	fetchedSeq             uint64
	lastAppliedSeq         uint64
	lastAppliedPublishedAt time.Time
	consumerCreated        int64
	behindSince            time.Time
	// publishedKnown says an apply of the stored epoch wrote lastAppliedPublishedAt, and no writer
	// changed it since (the position's publish provenance). Only then is it a lower bound for the
	// copies after the position.
	publishedKnown bool
	// The saved delivery pair: the last delivery a holder of the lane judged in an unbroken chain,
	// with the stream and consumer incarnation it came from. deliveredAtUnknown says the pair has
	// no publish bound (delivered_at null): a replacement's start seeded with its bound unknown
	// (consumer sequence 0), or a fence start. deliveredUnchained says the pair is a fence start
	// (consumer sequence -1): the fetched copy at a take from an older generation, which no delivery
	// follows.
	deliveredSeq         uint64
	deliveredAt          time.Time
	deliveredAtUnknown   bool
	deliveredUnchained   bool
	deliveredConsumerSeq uint64
	deliveredEpoch       int64
	deliveredCreated     int64
	deliveredKnown       bool
}

// ciGap is one observation of a watch, and, once counted, what its count added. reason is the wire
// value the ERROR line logs (the constants above); stored is the reason the row stores
// (cievents.CIGapMetadataPrefix and the rest), derived from reason when a caller leaves it empty.
// boundUnknown says from is the stream epoch's creation time, standing for a publish bound the
// watch does not know.
type ciGap struct {
	epoch             int64
	firstSeq, lastSeq uint64
	// count is the copies the row's count newly named; unknownExtent is the row's observation
	// category. proved is the durable's proof: set by the producer of a delivery proof, and, once
	// counted, the row's durable_proved.
	count         uint64
	from, to      time.Time
	reason        string
	stored        string
	unappliedFrom uint64
	boundUnknown  bool
	unknownExtent bool
	proved        bool
}

// storedReason is the reason the row stores: stored, or the one reason implies.
func (g ciGap) storedReason() string {
	if g.stored != "" {
		return g.stored
	}
	switch g.reason {
	case ciGapRetentionPrefix:
		if g.proved {
			return cievents.CIGapRetentionPrefix
		}
		return cievents.CIGapMetadataPrefix
	case ciGapOldestUncommitted:
		return cievents.CIGapOldestUncommitted
	case ciGapStreamRecreated:
		return cievents.CIGapStreamRecreated
	case ciGapConsumerRecreated:
		return cievents.CIGapConsumerRecreatedUnguarded
	}
	return g.reason
}

// measured says the row names the copies it lost: a metadata prefix, and every row of the copy
// durable's deliveries.
func (g ciGap) measured() bool { return ciGapMeasuredReasons[g.storedReason()] }

// recoverable says the observation names copies the repair can work: a measured row, or a guarded
// replacement whose span holds a copy.
func (g ciGap) recoverable() bool {
	return g.firstSeq > 0 && g.firstSeq <= g.lastSeq &&
		(g.measured() || g.storedReason() == cievents.CIGapConsumerRecreated)
}

// retainedThrough is the stream sequence through which the repair's applied gate waits for the
// lane before it reads the range from the stream's first copy: the range's own last copy for a loss
// the copy durable's deliveries proved, else the stream's last sequence at the watch.
func (g ciGap) retainedThrough(reading ciStreamReading) uint64 {
	if ciGapRetainedThroughOwnEnd[g.storedReason()] {
		return g.lastSeq
	}
	return reading.lastSeq
}

func (g ciGap) row() cievents.CIGapRow {
	return cievents.CIGapRow{Epoch: g.epoch, First: g.firstSeq, Last: g.lastSeq, From: g.from, To: g.to,
		Unmeasured: !g.measured(), UnappliedFrom: g.unappliedFrom, Reason: g.storedReason(), DurableProved: g.proved && g.measured()}
}

// ciLossWindow is a work range a watch captured whose receipt window is incomplete, which the
// intake reports once (cievents.LogCIReceiptWindowIncomplete).
type ciLossWindow struct {
	epoch       int64
	first, last uint64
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
	incomplete         []ciLossWindow
	// jumps are the spans this watch's unattributable deliveries jumped over; held are the spans the
	// lane still waits on after this watch.
	jumps []ciGap
	held  []ciJump
}

// ciLaneMemory is what the copy lane's intake keeps between its watches: the delivery frontier it
// reached, the proved losses a watch whose commit failed could not record, and the jumped spans it
// holds with the deliveries of them it counted.
type ciLaneMemory struct {
	frontier ciDeliveryFrontier
	carry    []ciGap
	held     []ciJump
}

// publishBound is the lower publish bound the position gives the copies after it: the stored
// publish time while an apply of the epoch wrote it, else unknown, which a row stores as the
// epoch's creation time.
func (p ciPosition) publishBound() (time.Time, bool) {
	if p.publishedKnown {
		return p.lastAppliedPublishedAt, false
	}
	return time.UnixMicro(p.epoch), true
}

// replacedFrom is a replacement's lower bound: the earlier of the stored publish time and the
// oldest pending copy's time, while the stored publish time is known. A quiet tail that starts
// after the position takes the same bound.
func (p ciPosition) replacedFrom() (time.Time, bool) {
	from, unknown := p.publishBound()
	if !unknown && !p.behindSince.IsZero() && p.behindSince.Before(from) {
		from = p.behindSince
	}
	return from, unknown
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
//
// Its lower publish bound is the position's (the earlier of the stored publish time and the oldest
// pending copy's time) while an apply of the epoch wrote the stored time, else unknown. When a
// handed-back copy starts the span, that copy may precede the last applied one, so the bound also
// takes the earliest publish time of the copies handed back, which alone is sound for the span;
// with no such time it is the stream epoch's creation time, which no copy of the epoch precedes.
// Its upper bound is the stream read that found the stream's first sequence (reading.now, design
// r8 2.8), not the caller's clock.
func ciTailGap(stored ciPosition, finding ciGapFinding, reading ciStreamReading, now time.Time) (ciGap, bool) {
	if !reading.proveLoss || !reading.quiet || finding.recreated || finding.consumerChanged || reading.epoch != stored.epoch {
		return ciGap{}, false
	}
	if !reading.now.IsZero() {
		now = reading.now
	}
	through := max(stored.fetchedSeq, stored.lastAppliedSeq)
	if finding.frontier.known && finding.frontier.epoch == stored.epoch {
		through = max(through, finding.frontier.seq)
	}
	movedBack := false
	if reading.lostFrom > 0 && reading.lostFrom <= through {
		through, movedBack = reading.lostFrom-1, true
	}
	if reading.firstSeq <= through+1 || reading.firstSeq > reading.lastSeq+1 {
		return ciGap{}, false
	}
	from, unknown := stored.replacedFrom()
	if movedBack {
		switch {
		case !reading.lostFromPublished.IsZero() && !unknown:
			if reading.lostFromPublished.Before(from) {
				from = reading.lostFromPublished
			}
		case !reading.lostFromPublished.IsZero():
			from, unknown = reading.lostFromPublished, false
		case !unknown:
			from = time.UnixMicro(stored.epoch)
		}
	}
	return ciGap{epoch: stored.epoch, firstSeq: through + 1, lastSeq: reading.firstSeq - 1,
		from: from, to: now, reason: ciGapRetentionTail, stored: cievents.CIGapRetentionTail, boundUnknown: unknown}, true
}

// findCIGaps is findCIGapsFrom with no frontier held in memory.
func findCIGaps(stored ciPosition, reading ciStreamReading, now time.Time) ciGapFinding {
	return findCIGapsFrom(stored, reading, ciDeliveryFrontier{}, now)
}

// findCIGapsFrom judges one reading against the stored position and the frontier this holder
// reached (zero when it holds none).
func findCIGapsFrom(stored ciPosition, reading ciStreamReading, frontier ciDeliveryFrontier, now time.Time) ciGapFinding {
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
	if stored.epoch != reading.epoch || reading.wentBack || reading.lastSeq < stored.fetchedSeq {
		start := reading.lastSeq
		if reading.metadataOnly {
			start = ciPositionStart(reading)
		}
		from, unknown := stored.publishBound()
		return ciGapFinding{
			recreated: true,
			gaps: []ciGap{{epoch: stored.epoch, firstSeq: stored.fetchedSeq + 1, lastSeq: stored.fetchedSeq + 1,
				from: from, to: now, reason: ciGapStreamRecreated, stored: cievents.CIGapStreamRecreated, boundUnknown: unknown}},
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
	finding.consumerChanged = createdChanged
	tooOld := reading.maxAge > 0 && !stored.behindSince.IsZero() && ruleNow.Sub(stored.behindSince) >= reading.maxAge
	if reading.metadataOnly && reading.lastSeq <= stored.lastAppliedSeq {
		tooOld = false
	}
	// A lost prefix is its own observation whether or not the durable changed. A lane whose
	// durable's deliveries prove loss records none: a delivery after the prefix proves it, and a
	// quiet tail names it.
	prefix := reading.metadataOnly && !reading.proveLoss && reading.firstSeq > stored.lastAppliedSeq+1
	if prefix {
		from, unknown := stored.publishBound()
		finding.gaps = append(finding.gaps, ciGap{
			epoch: stored.epoch, firstSeq: stored.lastAppliedSeq + 1, lastSeq: reading.firstSeq - 1,
			from: from, to: now, reason: ciGapRetentionPrefix, stored: cievents.CIGapMetadataPrefix, boundUnknown: unknown,
		})
	}
	if reading.proveLoss {
		judged := stored
		if createdChanged && reading.startsAtFirst {
			// A replacement that delivers from the stream's first copy delivers every copy after
			// the fetched one that the stream still holds, so its first delivery proves the copies
			// before it lost. The replacement's start stands in for the delivery before them, with
			// consumer sequence 0 and the position's bound, unknown unless an apply of the epoch
			// wrote the stored publish time.
			from, unknown := stored.replacedFrom()
			judged.deliveredKnown, judged.deliveredSeq, judged.deliveredConsumerSeq = true, stored.fetchedSeq, 0
			judged.deliveredAt, judged.deliveredAtUnknown, judged.deliveredUnchained = from, unknown, false
			judged.deliveredEpoch, judged.deliveredCreated = reading.epoch, reading.consumerCreated
		}
		var lost []ciGap
		finding.frontier, lost, finding.jumps = findDeliveredLoss(judged, reading, frontier)
		finding.gaps = append(finding.gaps, lost...)
		finding.unattributed = len(finding.jumps)
		finding.unattributedReason = ciGapUnattributedJump
		if !reading.filterCovers {
			finding.unattributedReason = ciGapFilterNarrowed
		}
		for i := range finding.jumps {
			finding.jumps[i].reason, finding.jumps[i].stored = finding.unattributedReason, finding.unattributedReason
		}
	}
	if createdChanged {
		finding.gaps = append(finding.gaps, replacementGap(stored, reading, now, ruleNow))
	} else if !prefix && tooOld && !reading.proveLoss {
		var unappliedFrom uint64
		if reading.metadataOnly {
			unappliedFrom = reading.ackFloor + 1
		}
		seq := stored.fetchedSeq + 1
		finding.gaps = append(finding.gaps, ciGap{epoch: stored.epoch, firstSeq: seq, lastSeq: seq,
			from: stored.behindSince, to: ruleNow.Add(-reading.maxAge), reason: ciGapOldestUncommitted,
			stored: cievents.CIGapOldestUncommitted, unappliedFrom: unappliedFrom})
	}
	finding.position.consumerCreated = reading.consumerCreated
	if reading.quiet {
		finding.position.behindSince = now
	} else if reading.oldestFound {
		finding.position.behindSince = reading.oldest
	}
	return finding
}

// findDeliveredLoss finds proof candidates from consecutive consumer sequences in one unbroken
// stream and consumer incarnation. A narrower filter can skip retained copies. The live watch
// therefore confirms absence in the broker before these candidates can authorize repair.
//
// A proof's lower publish bound is the publish time of the delivery before it, unknown while that
// delivery is a replacement's start seeded with no known bound.
//
// With no saved pair of the delivering consumer and no frontier this holder reached (after a bind, a
// stream re-creation, a chain no holder saved, or a replacement that does not deliver from the
// stream's first copy), the copy the lane last fetched or applied stands in as an unchained start,
// as the fence start does (cievents.TakeCILane): a first delivery past the copy after it jumps an
// unattributable span, which the lane holds and then records unproved, so a copy lost before that
// delivery is never passed unjudged. A first delivery of that copy itself starts the chain.
func findDeliveredLoss(stored ciPosition, reading ciStreamReading, held ciDeliveryFrontier) (ciDeliveryFrontier, []ciGap, []ciGap) {
	f := ciDeliveryFrontier{epoch: stored.epoch, created: reading.consumerCreated}
	if stored.deliveredKnown && reading.consumerCreated != 0 &&
		stored.deliveredEpoch == reading.epoch && stored.deliveredCreated == reading.consumerCreated {
		f.seq, f.consumerSeq, f.at, f.atUnknown, f.chain, f.known =
			stored.deliveredSeq, stored.deliveredConsumerSeq, stored.deliveredAt, stored.deliveredAtUnknown, !stored.deliveredUnchained, true
	}
	if held.known && held.epoch == stored.epoch && held.created == reading.consumerCreated {
		f = held
	}
	seeded := false
	if !f.known {
		from, unknown := stored.replacedFrom()
		f.seq, f.at, f.atUnknown, f.known, seeded = max(stored.fetchedSeq, stored.lastAppliedSeq), from, unknown, true, true
	}
	deliveries := slices.SortedFunc(slices.Values(reading.deliveries), func(a, b ciDelivery) int {
		return cmp.Compare(a.consumerSeq, b.consumerSeq)
	})
	var gaps, jumps []ciGap
	for _, d := range deliveries {
		followed := f.known && d.consumerSeq == f.consumerSeq+1
		from, unknown := f.bound(stored.epoch)
		switch {
		case !f.known || d.seq <= f.seq+1:
		case followed && f.chain && !d.redelivered && reading.filterCovers:
			gaps = append(gaps, ciGap{epoch: stored.epoch, firstSeq: f.seq + 1, lastSeq: d.seq - 1,
				from: from, to: d.published, reason: ciGapRetentionPrefix, stored: cievents.CIGapRetentionPrefix,
				proved: true, boundUnknown: unknown})
		default:
			jumps = append(jumps, ciGap{epoch: stored.epoch, firstSeq: f.seq + 1, lastSeq: d.seq - 1,
				from: from, to: d.published, boundUnknown: unknown})
		}
		f.epoch, f.created, f.consumerSeq, f.known = stored.epoch, reading.consumerCreated, d.consumerSeq, true
		if d.seq > f.seq {
			f.seq, f.at, f.atUnknown = d.seq, d.published, false
			f.chain = !d.redelivered
		} else if d.seq == f.seq && !f.chain && !d.redelivered {
			// The first delivery of the start's own copy names the consumer sequence it was
			// delivered at, so the chain starts there.
			f.at, f.atUnknown, f.chain = d.published, false, true
		} else if !followed {
			f.chain = false
		}
	}
	if seeded && len(deliveries) == 0 {
		return ciDeliveryFrontier{epoch: stored.epoch, created: reading.consumerCreated}, nil, nil
	}
	if !reading.filterCovers {
		f.chain = false
	}
	return f, gaps, jumps
}

func (c *CIIntake) readCopyGapAbsence(ctx context.Context, reading ciStreamReading) ([]uint64, error) {
	absent := make([]uint64, 0)
	if !reading.proveLoss || !reading.filterCovers || len(reading.deliveries) == 0 {
		return absent, nil
	}
	stored, err := readCIPosition(ctx, c.pool, c.positionKey, false)
	if err != nil {
		return nil, err
	}
	candidates := findCIGapsFrom(stored, reading, c.frontier, reading.now).gaps
	binding := bus.SequenceBinding{Epoch: reading.epoch}
	for _, gap := range candidates {
		if !gap.proved || gap.reason != ciGapRetentionPrefix {
			continue
		}
		for first := gap.firstSeq; first <= gap.lastSeq && ctx.Err() == nil; {
			last := first + min(uint64(ciFetchMax-1), gap.lastSeq-first)
			targets := make([]bus.SequenceTarget, 0, last-first+1)
			for seq := first; seq <= last; seq++ {
				targets = append(targets, bus.SequenceTarget{Sequence: seq})
			}
			for _, result := range c.nats.ReadSequencePresence(ctx, c.stream, binding, targets) {
				if result.Presence == bus.SequenceAbsent {
					absent = append(absent, result.Sequence)
				}
			}
			first = last + 1
		}
	}
	slices.Sort(absent)
	return slices.Compact(absent), nil
}

// confirmDeliveryGaps splits a candidate into runs because broker evidence can prove one copy
// absent while another is retained or unresolved. Keep an observation for every unresolved run.
func confirmDeliveryGaps(gaps []ciGap, absent []uint64) []ciGap {
	var confirmed []ciGap
	for _, gap := range gaps {
		if !gap.proved || gap.reason != ciGapRetentionPrefix {
			confirmed = append(confirmed, gap)
			continue
		}
		i, _ := slices.BinarySearch(absent, gap.firstSeq)
		unconfirmed := gap
		unconfirmed.proved, unconfirmed.reason, unconfirmed.stored = false, ciGapAbsenceUnconfirmed, ciGapAbsenceUnconfirmed
		next := gap.firstSeq
		for i < len(absent) && absent[i] <= gap.lastSeq {
			first, last := absent[i], absent[i]
			i++
			for i < len(absent) && absent[i] == last+1 && absent[i] <= gap.lastSeq {
				last = absent[i]
				i++
			}
			if next < first {
				unconfirmed.firstSeq, unconfirmed.lastSeq = next, first-1
				confirmed = append(confirmed, unconfirmed)
			}
			proof := gap
			proof.firstSeq, proof.lastSeq = first, last
			confirmed = append(confirmed, proof)
			next = last + 1
		}
		if next <= gap.lastSeq {
			unconfirmed.firstSeq, unconfirmed.lastSeq = next, gap.lastSeq
			confirmed = append(confirmed, unconfirmed)
		}
	}
	return confirmed
}

// replacementGap is the observation of a replaced durable (design r8 2.9). The reading reads the
// stream, then the durable, then the stream again (ruleNow), so a copy above reading.lastSeq was
// stored after the replacement existed, and a replacement that delivers from the stream's first
// copy delivers it. Such a replacement guards the copies after the fetched position through
// reading.lastSeq (a guarded span, held until covered), or none (an empty span). A replacement that
// does not start at the first copy guards nothing: its row names only the first copy after the
// fetched position and is opaque.
func replacementGap(stored ciPosition, reading ciStreamReading, now, ruleNow time.Time) ciGap {
	fetched := stored.fetchedSeq
	from, unknown := stored.replacedFrom()
	gap := ciGap{epoch: stored.epoch, firstSeq: fetched + 1, from: from, reason: ciGapConsumerRecreated, boundUnknown: unknown}
	switch {
	case reading.startsAtFirst && reading.lastSeq > fetched:
		gap.lastSeq, gap.to, gap.stored = reading.lastSeq, ruleNow, cievents.CIGapConsumerRecreated
	case reading.startsAtFirst:
		gap.lastSeq, gap.to, gap.stored = fetched, ruleNow, cievents.CIGapConsumerRecreated
	default:
		gap.lastSeq, gap.to, gap.stored = fetched+1, now, cievents.CIGapConsumerRecreatedUnguarded
	}
	return gap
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

func lockCIIntakeHold(ctx context.Context, tx pgx.Tx, writer cievents.CILaneWriter) error {
	if writer.Holder == uuid.Nil || writer.HoldName == "" {
		return nil
	}
	var live bool
	err := tx.QueryRow(ctx, `select h.holder = $2 and h.expires_at > clock_timestamp()
		from (select holder, expires_at from duty_holds where name = $1 for update) h`,
		writer.HoldName, writer.Holder).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
		return errCIHoldLost
	}
	return err
}

// watchCIPosition is watchCIPositionAs for a copy-lane writer of this generation that holds the
// lane only under the lane lock and keeps nothing between watches, as a test's watch does.
func watchCIPosition(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context, ciPosition) (ciStreamReading, error),
	now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPositionFrom(ctx, pool, positionKey, read, ciDeliveryFrontier{}, now)
}

// watchCIPositionFrom is watchCIPosition for a holder that reached frontier.
func watchCIPositionFrom(ctx context.Context, pool *store.Pool, positionKey string, read func(context.Context, ciPosition) (ciStreamReading, error),
	frontier ciDeliveryFrontier, now time.Time) (ciGapFinding, []ciGap, error) {
	return watchCIPositionAs(ctx, pool, positionKey, cievents.CILaneWriter{Writer: cievents.CILaneIntake, Generation: cievents.CILaneGeneration},
		ciLaneMemory{frontier: frontier}, read, now)
}

// watchCIPositionAs judges a stream observation against the locked position and records its evidence.
// A live copy watch supplies an observation it read before the transaction. TakeCILane records the
// writer generation under the lane lock, then the watch locks the position and checks the duty hold.
// If a write fails after the judgment, the returned finding lets the caller keep the proved gaps.
func watchCIPositionAs(ctx context.Context, pool *store.Pool, positionKey string, writer cievents.CILaneWriter,
	memory ciLaneMemory, read func(context.Context, ciPosition) (ciStreamReading, error), now time.Time) (ciGapFinding, []ciGap, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	watchLoss := positionKey == bus.DispatchCIDurable || positionKey == bus.DispatchCICopiesPosition
	copyLane := positionKey == bus.DispatchCICopiesPosition
	var unverified map[int64]int64
	switch {
	case copyLane:
		prior, err := cievents.TakeCILaneAt(ctx, tx, writer, now)
		if err != nil {
			return ciGapFinding{}, nil, err
		}
		if prior < writer.Generation {
			// An older release held the lane since this generation last wrote: TakeCILane replaced
			// the saved delivery pair with a fence start, and the frontier this process reached
			// before that proves nothing either.
			memory.frontier = ciDeliveryFrontier{}
		}
		// Count the unverified spans left by an uncertain fetch or by a writer generation change.
		if unverified, err = uncountedUnverifiedSpans(ctx, tx); err != nil {
			return ciGapFinding{}, nil, err
		}
	case watchLoss:
		if err := cievents.LockCILane(ctx, tx); err != nil {
			return ciGapFinding{}, nil, err
		}
	}
	stored, err := readCIPosition(ctx, tx, positionKey, true)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	reading, err := read(ctx, stored)
	if err != nil {
		return ciGapFinding{}, nil, err
	}
	// Check the duty hold after obtaining the observation. The role's statement timeout bounds
	// the row-lock wait. A lost hold or a timeout leaves the watch's writes uncommitted.
	if err := lockCIIntakeHold(ctx, tx, writer); err != nil {
		return ciGapFinding{}, nil, err
	}
	if reading.oldEnd {
		return ciGapFinding{position: stored}, nil, nil
	}
	finding := findCIGapsFrom(stored, reading, memory.frontier, now)
	if copyLane && stored.stored {
		if reading.confirmedAbsent != nil {
			finding.gaps = confirmDeliveryGaps(finding.gaps, reading.confirmedAbsent)
		}
		var carried []ciGap
		for _, gap := range memory.carry {
			if gap.epoch == reading.epoch {
				carried = append(carried, gap)
			}
		}
		finding.gaps = append(carried, finding.gaps...)
		// The fetch rows the durable's floor passed unapplied are proofs of their own, judged
		// before the capture below, so each run's work row is timed by this watch's reading.
		inHand := make([]uint64, len(reading.deliveries))
		for i, d := range reading.deliveries {
			inHand[i] = d.seq
		}
		lost, err := judgeCopyFetches(ctx, tx, reading.epoch, reading.ackFloor, inHand)
		if err != nil {
			return finding, nil, err
		}
		finding.gaps = append(finding.gaps, lost...)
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
				return finding, nil, err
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
				return finding, nil, err
			}
		}
	}
	if ackAdvance {
		finding.position.lastAppliedSeq = reading.ackFloor
		finding.position.fetchedSeq = max(finding.position.fetchedSeq, reading.ackFloor)
		finding.position.lastAppliedPublishedAt = reading.now
	}
	if watchLoss && stored.stored {
		if copyLane {
			if tail, ok := ciTailGap(stored, finding, reading, now); ok {
				finding.gaps = append(finding.gaps, tail)
				// The next watch judges from the tail's end, so a quiet durable records the span once.
				finding.position.fetchedSeq = max(finding.position.fetchedSeq, tail.lastSeq)
			}
			held, err := heldCIJumps(ctx, tx, positionKey, memory.held)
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
			if stored.epoch != reading.epoch {
				finding.recoveryUnknown = "stream_identity_changed"
			}
			// Each observation that names copies the repair can work gets its own work row, of its
			// exact extent, timed by the watch's own reading (observed_at), never a publish time.
			for _, gap := range finding.gaps {
				if gap.epoch != reading.epoch || !gap.recoverable() {
					continue
				}
				var incomplete string
				var err error
				if gap.storedReason() == cievents.CIGapMetadataPrefix {
					incomplete, err = cievents.CaptureCILossBound(ctx, tx, bus.DispatchCIDurable, stored.epoch,
						stored.lastAppliedSeq, gap.from, gap.boundUnknown, bus.NotificationStreamState{
							Epoch: reading.epoch, FirstSeq: reading.firstSeq, LastSeq: reading.lastSeq, Now: reading.now,
						})
				} else {
					incomplete, err = cievents.CaptureCILossRange(ctx, tx, cievents.CILossObservation{
						Epoch: gap.epoch, First: gap.firstSeq, Last: gap.lastSeq, RetainedThrough: gap.retainedThrough(reading),
						Earliest: gap.from, BoundUnknown: gap.boundUnknown, Observed: observed, Now: reading.now,
					})
				}
				if err != nil {
					return finding, nil, err
				}
				if incomplete != "" {
					finding.incomplete = append(finding.incomplete, ciLossWindow{gap.epoch, gap.firstSeq, gap.lastSeq})
				}
			}
		}
		if !copyLane || stored.epoch == reading.epoch {
			firstRetained := reading.firstSeq
			if copyLane && reading.answer.Epoch == reading.epoch {
				firstRetained = min(firstRetained, reading.answer.FirstSeq)
			}
			finding.recoveryUnknown, err = cievents.CaptureCILossBound(ctx, tx, bus.DispatchCIDurable, stored.epoch,
				stored.lastAppliedSeq, stored.lastAppliedPublishedAt, !stored.publishedKnown, bus.NotificationStreamState{
					Epoch: reading.epoch, FirstSeq: firstRetained, LastSeq: reading.lastSeq, Now: reading.now,
				})
			if err != nil {
				return finding, nil, err
			}
			if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
				finding.incomplete = append(finding.incomplete, ciLossWindow{stored.epoch, stored.lastAppliedSeq + 1, firstRetained - 1})
				finding.recoveryUnknown = ""
			}
		}
	}
	var counted []ciGap
	// Each lane counts and closes only its own epochs' rows: the epoch it reads and, when the stream
	// was created again, the stored one. The copy lane's first watch also counts the rows ci-purge
	// recorded before any watch of the lane stored a position.
	gapEpochs := []int64{reading.epoch}
	if finding.recreated && stored.epoch != reading.epoch {
		gapEpochs = append(gapEpochs, stored.epoch)
	}
	for _, epoch := range unverified {
		if !slices.Contains(gapEpochs, epoch) {
			gapEpochs = append(gapEpochs, epoch)
		}
	}
	if copyLane && finding.first {
		rows, err := tx.Query(ctx, `select distinct stream_epoch from ci_event_gaps where operator_purge and counted_at is null`)
		if err != nil {
			return finding, nil, err
		}
		purged, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return finding, nil, err
		}
		for _, epoch := range purged {
			if !slices.Contains(gapEpochs, epoch) {
				gapEpochs = append(gapEpochs, epoch)
			}
		}
	}
	if watchLoss {
		inserted, _, changed, err := storeCIGaps(ctx, tx, finding)
		if err != nil {
			return finding, nil, err
		}
		if copyLane && reading.corroboratedFirst > 1 {
			if err := authorizeExpiredCopyFetches(ctx, tx, reading.epoch, reading.corroboratedFirst, reading.lastSeq); err != nil {
				return finding, nil, err
			}
		}
		for id := range unverified {
			inserted[id] = cievents.CIGapFetchLedgerUnverified
		}
		if changed || len(unverified) > 0 {
			if err := cievents.MarkOpenHeadsOwed(ctx, tx); err != nil {
				return finding, nil, err
			}
		}
		counted, err = countCIGaps(ctx, tx, now, inserted, gapEpochs)
		if err != nil {
			return finding, nil, err
		}
	}
	if watchLoss && reading.quiet {
		closedAt := reading.now
		if closedAt.IsZero() {
			closedAt = now
		}
		prefixResolved := !reading.metadataOnly || reading.firstSeq <= finding.position.lastAppliedSeq+1
		if reading.proveLoss {
			// A lane that records no prefix has resolved its epoch once it applied every copy its
			// durable delivered.
			prefixResolved = !reading.metadataOnly || finding.frontier.seq <= finding.position.lastAppliedSeq
		}
		if _, err := tx.Exec(ctx, `update ci_event_gaps set closed_at = $1
			where closed_at is null and (stream_epoch <> $2 or $3) and stream_epoch = any($4::bigint[])`,
			closedAt, reading.epoch, prefixResolved, gapEpochs); err != nil {
			return finding, nil, err
		}
	}
	saved := ciSavedPair(finding.frontier)
	if finding.first {
		_, err = tx.Exec(ctx, `insert into ci_event_positions
				(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch, consumer_created, behind_since,
					delivered_seq, delivered_consumer_seq, delivered_at, delivered_epoch, delivered_consumer_created)
			values ($1, 0, $2, $3, now(), $2, $4, $5, $6, $7, $8, $9, $10, $11)`,
			positionKey, int64(finding.position.lastAppliedSeq), finding.position.lastAppliedPublishedAt, finding.position.epoch,
			finding.position.consumerCreated, finding.position.behindSince,
			saved.seq, saved.consumerSeq, saved.at, saved.epoch, saved.created)
	} else if finding.position != stored || finding.frontier.known || finding.consumerChanged {
		// The saved pair: cleared on a stream re-creation; on a changed consumer, this watch's pair
		// or none; otherwise this watch's pair when it saw an unbroken chain, else the stored one,
		// left for the next holder to judge against.
		_, err = tx.Exec(ctx, `update ci_event_positions set stream_epoch = $2, fetched_seq = $3, last_applied_seq = $4,
			consumer_created = $5, behind_since = $6,
			last_applied_published_at = case when $8 or $9 then $7 else last_applied_published_at end,
			last_applied_published_epoch = case when $8 or $9 then null else last_applied_published_epoch end,
			last_applied_published_bound = case when $8 or $9 then null else last_applied_published_bound end,
			fetched_published_at = case when $8 then $7 else fetched_published_at end,
			oldest_open_published_at = case when $8 then null else oldest_open_published_at end,
			last_commit_at = case when $8 or $9 then $7 else last_commit_at end,
			delivered_seq = case when $8 then null when $10 or $11 then $12 else delivered_seq end,
			delivered_consumer_seq = case when $8 then null when $10 or $11 then $13 else delivered_consumer_seq end,
			delivered_at = case when $8 then null when $10 or $11 then $14 else delivered_at end,
			delivered_epoch = case when $8 then null when $10 or $11 then $15 else delivered_epoch end,
			delivered_consumer_created = case when $8 then null when $10 or $11 then $16 else delivered_consumer_created end
			where durable = $1 and worker = 0`,
			positionKey, finding.position.epoch, int64(finding.position.fetchedSeq), int64(finding.position.lastAppliedSeq),
			finding.position.consumerCreated, finding.position.behindSince, finding.position.lastAppliedPublishedAt, finding.recreated,
			ackAdvance, finding.consumerChanged, saved.save, saved.seq, saved.consumerSeq, saved.at, saved.epoch, saved.created)
	}
	if err != nil {
		return finding, nil, err
	}
	if receiptFloor {
		if _, err := tx.Exec(ctx, `update ci_event_positions set
				ledger_from = case when $2 then $4 else ledger_from end,
				ack_unproved_at = case when $2 then null when $3 then coalesce(ack_unproved_at, clock_timestamp()) else ack_unproved_at end
			where durable = $1 and worker = 0`, positionKey, restart, floorUnproved, int64(finding.position.lastAppliedSeq)); err != nil {
			return finding, nil, err
		}
		if _, err := tx.Exec(ctx, `delete from ci_receipt_commits where stream_epoch <> $1 or seq <= $2`,
			finding.position.epoch, int64(finding.position.lastAppliedSeq)); err != nil {
			return finding, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return finding, nil, err
	}
	return finding, counted, nil
}

// ciSaved is the saved delivery pair a watch writes: its values, nil when the watch writes none,
// and whether it writes them (save). A frontier whose publish time is unknown saves delivered_at
// null.
type ciSaved struct {
	save                             bool
	seq, consumerSeq, epoch, created *int64
	at                               *time.Time
}

// ciSavedPair is the pair a watch saves: the frontier it reached, but only when that frontier is an
// unbroken chain of this holder's deliveries. The pair is this holder's proof that it saw every
// delivery from the stream sequence to the consumer sequence. A holder whose chain is broken writes
// nothing, and leaves the last holder's pair for the next one to judge against.
func ciSavedPair(f ciDeliveryFrontier) ciSaved {
	if !f.known || !f.chain {
		return ciSaved{}
	}
	seq, consumer, epoch, created := int64(f.seq), int64(f.consumerSeq), f.epoch, f.created
	saved := ciSaved{save: true, seq: &seq, consumerSeq: &consumer, epoch: &epoch, created: &created}
	if !f.atUnknown {
		at := f.at
		saved.at = &at
	}
	return saved
}

// storedCIJump is a held span as the copy lane's position row keeps it (held_jumps), with the copies
// of it the lane's holders saw delivered so far.
type storedCIJump struct {
	Epoch        int64     `json:"epoch"`
	First        uint64    `json:"first_seq"`
	Last         uint64    `json:"last_seq"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Reason       string    `json:"reason"`
	BoundUnknown bool      `json:"bound_unknown,omitempty"`
	Delivered    []uint64  `json:"delivered,omitempty"`
}

// heldCIJumps returns the spans the position row holds, each with the deliveries of it the row
// keeps and those this process has counted: a holder that takes the lane from one that stopped
// judges the spans that one held, and counts the copies of them it saw delivered. The row is locked
// for this watch, and a span this process holds that the row does not was settled by another holder.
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
		jump := ciJump{gap: ciGap{epoch: s.Epoch, firstSeq: s.First, lastSeq: s.Last, from: s.From, to: s.To,
			reason: s.Reason, stored: s.Reason, boundUnknown: s.BoundUnknown}, delivered: map[uint64]bool{}}
		for _, seq := range s.Delivered {
			jump.delivered[seq] = true
		}
		for _, l := range local {
			if l.gap.epoch == s.Epoch && l.gap.firstSeq == s.First && l.gap.lastSeq == s.Last {
				for seq := range l.delivered {
					jump.delivered[seq] = true
				}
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
		delivered := make([]uint64, 0, len(j.delivered))
		for seq := range j.delivered {
			delivered = append(delivered, seq)
		}
		slices.Sort(delivered)
		stored = append(stored, storedCIJump{Epoch: j.gap.epoch, First: j.gap.firstSeq, Last: j.gap.lastSeq,
			From: j.gap.from, To: j.gap.to, Reason: j.gap.reason, BoundUnknown: j.gap.boundUnknown, Delivered: delivered})
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update ci_event_positions set held_jumps = $2::jsonb where durable = $1 and worker = 0`, positionKey, string(raw))
	return err
}

const ciGapRecordedOutside = "recorded_outside_the_intake"

// storeCIGaps records each observation of the finding as its own row (cievents.InsertCIGap), under
// the lane lock the watch holds. It changes no stored row. It returns the rows it inserted with the
// reason each logs, and whether it inserted any.
func storeCIGaps(ctx context.Context, tx pgx.Tx, finding ciGapFinding) (map[int64]string, []ciGap, bool, error) {
	inserted := map[int64]string{}
	for _, gap := range finding.gaps {
		id, ok, err := cievents.InsertCIGap(ctx, tx, gap.row())
		if err != nil {
			return nil, nil, false, err
		}
		if ok {
			inserted[id] = gap.reason
		}
	}
	return inserted, nil, len(inserted) > 0, nil
}

// countCIGaps marks every uncounted row of epochs counted, in one statement after the lane lock, and
// returns the rows that named a copy no earlier counted row named, or whose copies are unknown, in
// id order, each with what it added: copies first named (count), its observation category
// (unknownExtent) and its durable proof (proved). Summed over a statement, count is the growth of
// the union of counted copies of each epoch. A row this watch inserted logs its observation's
// reason; any other logs ciGapRecordedOutside.
func countCIGaps(ctx context.Context, tx pgx.Tx, now time.Time, inserted map[int64]string, epochs []int64) ([]ciGap, error) {
	rows, err := tx.Query(ctx, `with marked as (
			update ci_event_gaps set counted_at = $1
			where counted_at is null and stream_epoch = any($2::bigint[])
			returning id, stream_epoch, first_seq, last_seq, gap_from, gap_to, unmeasured, durable_proved
		)
		select m.id, m.stream_epoch, m.first_seq, m.last_seq, m.gap_from, m.gap_to, m.durable_proved,
			isempty(own.copies) as unknown_extent,
			ci_copy_count(own.copies - coalesce((
				select range_agg(int8range(o.first_seq, o.last_seq, '[]')) from ci_event_gaps o
				where o.stream_epoch = m.stream_epoch and o.id <> m.id and not o.unmeasured and o.first_seq <= o.last_seq
					and (o.counted_at is not null or o.id < m.id)), '{}')) as added_copies
		from marked m
		cross join lateral (select ci_gap_copies(m.unmeasured, m.first_seq, m.last_seq) as copies) as own
		order by m.id`, now, epochs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []ciGap
	for rows.Next() {
		var gap ciGap
		var id, first, last, added int64
		if err := rows.Scan(&id, &gap.epoch, &first, &last, &gap.from, &gap.to, &gap.proved, &gap.unknownExtent, &added); err != nil {
			return nil, err
		}
		if added <= 0 && !gap.unknownExtent {
			continue
		}
		gap.firstSeq, gap.lastSeq, gap.count = uint64(first), uint64(last), uint64(max(added, 0))
		gap.reason = ciGapRecordedOutside
		if reason, ok := inserted[id]; ok {
			gap.reason = reason
		}
		gaps = append(gaps, gap)
	}
	return gaps, rows.Err()
}

const (
	ciPositionRead = `select coalesce(stream_epoch, 0), coalesce(fetched_seq, last_applied_seq), last_applied_seq,
		last_applied_published_at, coalesce(consumer_created, 0), coalesce(behind_since, last_applied_published_at),
		coalesce(last_applied_published_epoch = stream_epoch and last_applied_published_bound = last_applied_published_at, false),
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
		&position.consumerCreated, &position.behindSince, &position.publishedKnown,
		&deliveredSeq, &deliveredConsumer, &deliveredAt, &deliveredEpoch, &deliveredCreated)
	if errors.Is(err, pgx.ErrNoRows) {
		return ciPosition{}, nil
	}
	if err != nil {
		return ciPosition{}, err
	}
	position.stored, position.fetchedSeq, position.lastAppliedSeq = true, uint64(fetched), uint64(applied)
	// A saved pair with no publish time is a replacement's start whose bound was unknown when the
	// watch seeded it (consumer sequence 0), or a fence start (consumer sequence -1); any other pair
	// needs its time.
	if deliveredSeq != nil && deliveredConsumer != nil && deliveredEpoch != nil && deliveredCreated != nil &&
		(deliveredAt != nil || *deliveredConsumer <= 0) {
		position.deliveredKnown = true
		position.deliveredSeq, position.deliveredConsumerSeq = uint64(*deliveredSeq), uint64(max(*deliveredConsumer, 0))
		position.deliveredUnchained = *deliveredConsumer < 0
		position.deliveredEpoch, position.deliveredCreated = *deliveredEpoch, *deliveredCreated
		if deliveredAt != nil {
			position.deliveredAt = *deliveredAt
		} else {
			position.deliveredAt, position.deliveredAtUnknown = time.UnixMicro(*deliveredEpoch), true
		}
	}
	return position, nil
}

func recordCIFetch(ctx context.Context, q store.Queryer, durable string, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	var recorded int
	err := q.QueryRow(ctx, `update ci_event_positions set
			fetched_seq = greatest(coalesce(fetched_seq, last_applied_seq), $3),
			fetched_published_at = greatest(coalesce(fetched_published_at, $4), $4),
			oldest_open_published_at = $5
		where durable = $1 and worker = 0 and stream_epoch = $2 returning 1`, durable, epoch, int64(newestSeq), newest, oldest).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("dispatch ci intake: fetch position has no row for the stream epoch")
	}
	return err
}
