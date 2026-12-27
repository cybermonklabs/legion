package scan

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// A routed owner is a partition's owner as the read-once router arm (internal/fanout/router) runs
// it: the same Partition, core, store and steps as this arm's, with no durable of its own on
// ENVOY_NOTIFICATIONS. The router reads every source once and hands the owner of each partition it
// concerns that source (Offer); the owner decides and stores in turn (Turn), and commits its
// checkpoint at the router's commit step (CommitThrough), and at once whenever its window is full
// (CommitIfFull). The router alone acknowledges a source, once every owner it concerns has
// committed a checkpoint that passes it. The owner reads envoy_presence and
// envoy_session_positions itself, through its partition's reader durables, as this arm's owner
// does. The methods below run on the owner's one goroutine, as CopyStep and CommitStep do.

// ActivateRouted acquires partition of cfg on conn and recovers it as Activate does, for the
// read-once router arm: it opens no durable on ENVOY_NOTIFICATIONS, and its presence and positions
// readers read its partition's reader durables as Activate's owner's do.
func ActivateRouted(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*Partition, error) {
	return activate(ctx, conn, cfg, partition, true, false)
}

// ContendRouted begins an acquisition of partition of cfg on conn as Contend does, for an owner
// the router hands its sources: the owner it makes starts as ActivateRouted's does.
func ContendRouted(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*Acquisition, error) {
	return contend(ctx, conn, cfg, partition, true)
}

// Identity is ENVOY_NOTIFICATIONS' identity as the owner's recovery read it: every source it takes
// is a source of this identity.
func (p *Partition) Identity() string { return p.identity }

// Term is the owner's term.
func (p *Partition) Term() uint64 { return p.owner.Term() }

// Err is the owner's stop, nil while it runs.
func (p *Partition) Err() error { return p.owner.Err() }

// Seen is the last source the owner has taken, or was handed, or recovered to: a source at or
// below it is no new source of the owner's.
func (p *Partition) Seen() uint64 { return p.seen }

// DecidedThrough is the last source at and below which the owner has decided every source it was
// handed, the one its core holds for a read among them: below the first handed source still
// waiting for its turn, or Seen.
func (p *Partition) DecidedThrough() uint64 {
	if len(p.incoming) > 0 {
		return p.incoming[0].Seq - 1
	}
	return p.seen
}

// Settled is the last source every copy and marker of which, and of each source before it, is
// stored: where the next checkpoint goes.
func (p *Partition) Settled() uint64 { return p.settled }

// Committed is the source sequence of the last checkpoint the owner committed.
func (p *Partition) Committed() uint64 { return p.accepted }

// Offer hands the owner src, the next source of its partition that the router routed to it,
// after every source it was handed before: src waits for its turn (Turn). A source at or below
// Seen, or of another stream identity, is refused.
func (p *Partition) Offer(src protocol.Source) error {
	if src.Seq <= p.seen {
		return fmt.Errorf("scan: partition %d was handed source %d, at or below the last it has, %d", p.partition, src.Seq, p.seen)
	}
	if src.StreamID != p.identity {
		return fmt.Errorf("scan: partition %d was handed source %d of identity %q, not %q", p.partition, src.Seq, src.StreamID, p.identity)
	}
	p.incoming = append(p.incoming, src)
	p.seen = src.Seq
	return nil
}

// TakeGone takes seq, a source the router routed that ENVOY_NOTIFICATIONS no longer holds, behind
// the retention marker of the gap that starts at seq, which it stores in each registered mailbox
// of the partition (store.CopyWriter.StoreRetentionGap) before any write of a later source; only
// then is seq settled, so no checkpoint passes it with nothing in a mailbox to say it is lost.
// Every source at or below the stream's first sequence less one (store.CopyWriter.RetentionFloor)
// has left the stream too, so the owner takes each through that floor with seq, as
// TakeRetentionGap takes a gap: a gone source the router routes later up to the floor lies in the
// same gap and takes no marker of its own. While a source handed before waits for its turn or its
// stores, or a rebuild runs, it takes nothing and answers why, since the marker goes after every
// write of each source before it; a read of the floor or a store of the marker that fails takes
// nothing either and answers its error, and the router routes seq again.
func (p *Partition) TakeGone(ctx context.Context, seq uint64) error {
	if p.rebuild != nil || p.held != nil || len(p.incoming) > 0 || len(p.queue) > 0 {
		return fmt.Errorf("scan: partition %d takes the gone source %d only once each source it was handed is settled", p.partition, seq)
	}
	floor, err := p.cw.RetentionFloor(ctx)
	if err != nil {
		return err
	}
	if err := p.cw.StoreRetentionGap(ctx, p, protocol.Position{StreamID: p.identity, Seq: seq}); err != nil {
		return err
	}
	p.seen = max(seq, floor)
	p.settled = p.seen
	return nil
}

// TakeRetentionGap reports whether the owner has taken after, a source the router names as the
// last it routed to the owner before a route. Where the owner has not, and after lies below
// ENVOY_NOTIFICATIONS' first sequence (store.CopyWriter.RetentionFloor), every source after Seen
// through after left the stream before the owner took it, as where the router's checkpoint lay
// below the stream's first at its activation: the owner stores the retention marker of that gap
// (store.CopyWriter.StoreRetentionGap) and takes after. It answers false where the stream still
// holds after. While a source handed before waits for its turn or its stores, or a rebuild runs,
// it takes no gap and answers why, since the marker goes after every write of each source before
// it.
func (p *Partition) TakeRetentionGap(ctx context.Context, after uint64) (bool, error) {
	if after <= p.seen {
		return true, nil
	}
	floor, err := p.cw.RetentionFloor(ctx)
	if err != nil || after > floor {
		return false, err
	}
	if p.rebuild != nil || p.held != nil || len(p.incoming) > 0 || len(p.queue) > 0 {
		return false, fmt.Errorf("scan: partition %d takes the gap after %d through %d only once each source it was handed is settled", p.partition, p.seen, after)
	}
	if err := p.cw.StoreRetentionGap(ctx, p, protocol.Position{StreamID: p.identity, Seq: p.seen + 1}); err != nil {
		return false, err
	}
	p.seen = after
	return true, nil
}

// Turn is the owner's work but a pull: a recovery in place, with every step of its rebuild, where
// a writer hold came with a restore (RecoverAfterHold); partition 0's pass where it is due; the
// retire step of each retire its route or its arm handed it (Arm.Retire); a read again for the
// source the core holds; each handed source in turn while the core holds none and fewer than
// Config.Batch decided sources sit above the committed checkpoint, each decided as CopyStep decides
// the source it takes; the stores the queue owes, as drain says; the owed wakes ENVOY_NOTIFICATIONS
// did not store, where Config.RetryEvery has passed since it last sent them; the read of its oldest
// owed source where LagReadEvery has passed on Config.LagClock (ReadOwedNow); and the publish of the
// sessions it holds (HeldSessions). It also commits the checkpoint after an automatic rebuild in
// place, retrying a failed closing commit on later turns; it acknowledges nothing.
// Where a step's read decides nothing (store.ErrUndecided), Turn waits a retry interval and answers
// nil, and the next turn reads again.
func (p *Partition) Turn(ctx context.Context) error {
	if err := p.routedTurn(ctx); err != nil {
		return p.undecided(ctx, "a step of the owner's turn", err)
	}
	return nil
}

func (p *Partition) routedTurn(ctx context.Context) error {
	if !p.started {
		return errNotStarted
	}
	if err := p.awaitPass(ctx); err != nil {
		return err
	}
	if err := p.stopped(ctx); err != nil {
		return err
	}
	if err := p.recoverAfterHold(ctx); err != nil {
		return err
	}
	// The pass ends within this turn, before the routed owner's run serves its next route, which the
	// delivery-promise model's stepping, no step between a pass's copy and its record, depends on.
	if err := p.passIfDue(ctx); err != nil {
		return err
	}
	if err := p.holdTurn(ctx); err != nil {
		return err
	}
	if err := p.retireTurn(ctx); err != nil {
		return err
	}
	if p.held != nil {
		if err := p.resolve(ctx); err != nil {
			return err
		}
	}
	for len(p.incoming) > 0 && p.held == nil && p.uncommitted() < p.batch() {
		if err := p.decideNext(ctx); err != nil {
			return err
		}
	}
	if err := p.drain(ctx); err != nil {
		return err
	}
	p.noteSettled()
	if err := p.sendWakesIfDue(ctx, p.clock.Now()); err != nil {
		return err
	}
	p.readOwedIfDue(ctx, p.lagClock().Now())
	p.publishHolds(ctx)
	return nil
}

// Full reports whether the owner may take no further source: the decided sources above its
// committed checkpoint and those handed to it and not decided yet fill Config.Batch.
func (p *Partition) Full() bool { return p.room() <= 0 }

// CommitIfFull takes CommitStep at once where the owner's window is full and a commit makes room
// in it, as Run does between its checkpoint intervals, rather than wait for the router's commit
// step; otherwise it commits nothing.
func (p *Partition) CommitIfFull(ctx context.Context) error {
	if !p.commitDue() {
		return nil
	}
	return p.CommitStep(ctx)
}

// CommitThrough is CommitStep at the router's commit step, which asks for a checkpoint through
// through. Where the owner holds no source undecided, held or unsettled and runs no rebuild, every
// source it was handed is settled, and since the router hands an owner each source of its
// partition, none between the last it handed and through is the partition's: Seen and Settled
// move to through, where through is above them, so a partition no source concerned keeps its
// checkpoint beside the router's. Otherwise the checkpoint goes where CommitStep puts it, and
// stays where it is while a rebuild in place runs. While a recovery in place has not started its
// rebuild, it moves neither and answers ErrUndecided, as CommitStep does, so the router answers no
// commit of it.
func (p *Partition) CommitThrough(ctx context.Context, through uint64) error {
	if p.pendingInPlace != nil {
		return fmt.Errorf("%w: the recovery in place has not started its rebuild", store.ErrUndecided)
	}
	if p.rebuild == nil && p.held == nil && len(p.incoming) == 0 && len(p.queue) == 0 {
		p.seen = max(p.seen, through)
		p.settled = max(p.settled, p.seen)
	}
	return p.CommitStep(ctx)
}

// CheckAbsence is the owner's check of absence at now on its stream-time clock, which Run makes
// once each checkpoint interval: it applies the presence its reader read and has the core weigh
// each context's absence (store.PresenceReader.CheckAbsence), then requests the retirement of
// each context absent for protocol.AbsenceLimit, naming the revision of the head the core applied
// for it (store.Owner.RequestRetirement). Fan-out writes no retirement commit: catch-up commits
// one while the head key still holds that revision. The owner's retirement requests whose answer
// did not come, and those stored whose retirement has not landed, it resolves at most hourly
// (store.Owner.ResolveRetirements), and requests again each the resolution answers. A request the
// owner could not store, a full stream's refusal among the causes, is requested again at the next
// check. Each is requested again only while the core still owes it
// (protocol.Partition.RetirementOwed): the context registered at that revision, and no presence of
// its session since. A request of a session whose view is pending (SetPending) is requested again
// at each check until one after EndPending. The core's state holds from then on each presence the
// reader took, which the next checkpoint names (Partition.presenceAt).
func (p *Partition) CheckAbsence(ctx context.Context, now time.Time) error {
	if !p.started {
		return errNotStarted
	}
	owed, err := p.presence.CheckAbsence(ctx, p.core, now)
	if err != nil {
		return err
	}
	p.presenceAt = p.presence.Applied()
	owed = p.liveAbsence(now, owed)
	again, err := p.owner.ResolveRetirements(ctx, now)
	if err != nil {
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		p.log.Warn("the owner could not resolve its kept retirement requests; it resolves them again at its next check", "error", err)
	}
	requests := append(append(p.retirements, owed...), again...)
	p.retirements = nil
	for _, w := range requests {
		if !p.currentRetirementOwed(w) {
			continue
		}
		if _, pending := p.pending[w.Session]; pending {
			p.retirements = append(p.retirements, w)
			continue
		}
		if _, err := p.owner.RequestRetirement(ctx, w.Session, w.Context, w.Revision); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			p.log.Warn("the owner could not store a retirement request; it requests it again at its next check",
				"session", w.Session, "context", w.Context, "revision", w.Revision, "error", err)
			p.retirements = append(p.retirements, w)
		}
	}
	return nil
}
