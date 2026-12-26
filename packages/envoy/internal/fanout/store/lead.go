package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The leading copy. Partition 0's authority writer stores each pass record first in ENVOY_CONTROL,
// on ControlPassSubject under its control fence, and then in ENVOY_NOTIFICATIONS, on the pass
// subject under its copy fence: the copy and the pass carry the same decided fields, every field
// but predecessor_seq, which each takes from its own stream's chain at its own write. It stores pass
// k+1's copy only once pass k is stored in ENVOY_NOTIFICATIONS, so ENVOY_CONTROL leads by at most
// one pass, and a new owner of partition 0 finds and repairs that lead before its first pass
// (takeOverLocked).

// ErrPassRefused is the stop at an ENVOY_NOTIFICATIONS write of a pass whose copy ENVOY_CONTROL
// stores, refused definitely for a cause other than the copy fence or room: discarding the pass
// would leave its copy behind, and the next copy would make a false lead of two, so the owner stops
// and the next owner repairs the lead of one.
var ErrPassRefused = errors.New("store: ENVOY_NOTIFICATIONS refused a pass whose copy ENVOY_CONTROL stores")

// ErrComputedUnderEarlierIdentity discards a pass where the writer read, before one of the pass's
// writes and after a writer hold during the pass, that ENVOY_CONTROL or ENVOY_NOTIFICATIONS had
// taken another identity since the pass read its names, while both fences and the owner key still
// held the owner's versions (readNamesAfterHold): the pass names the earlier identity, so the writer
// stores nothing more of it, and its next pass is computed under the new one.
var ErrComputedUnderEarlierIdentity = errors.New("store: a store the pass names took another identity during the pass")

// ErrRestoredAfterCopy wraps the ErrComputedUnderEarlierIdentity of a pass whose copy ENVOY_CONTROL
// already stores, read before the pass's write to ENVOY_NOTIFICATIONS: the copy stays, naming the
// earlier identity, so it decides nothing, and Discarded does not count the pass.
var ErrRestoredAfterCopy = errors.New("store: the pass is discarded after its copy")

// DamageKind is what a DamagedError names: a record no read returns, or a lead of ENVOY_CONTROL
// over ENVOY_NOTIFICATIONS that the write order makes impossible.
type DamageKind int

const (
	// DamageRecord is a record that the stream stores and no read returns.
	DamageRecord DamageKind = iota
	// DamageLead is ENVOY_CONTROL leading ENVOY_NOTIFICATIONS by more than one pass with no restore
	// of ENVOY_NOTIFICATIONS since its newest pass, or a pass copy in ENVOY_CONTROL while
	// ENVOY_NOTIFICATIONS' pass subject holds nothing and no restore of it is recorded; Seq is the
	// sequence of ENVOY_CONTROL's newest copy.
	DamageLead
)

// passNames are the decided fields of a pass that it reads before its reads of Cipher: the
// identities of ENVOY_CONTROL and ENVOY_NOTIFICATIONS, and the sequence and stored time of
// ENVOY_NOTIFICATIONS' newest message, each at its stream's leader.
type passNames struct {
	control, notifications string
	coveredSeq             uint64
	coveredAt              time.Time
}

// sameDecided reports whether a and b, two pass records, carry the same decided fields: every field
// but predecessor_seq.
func sameDecided(a, b listenerwire.CatchupPassRecord) bool {
	a.PredecessorSeq, b.PredecessorSeq = 0, 0
	return reflect.DeepEqual(a, b)
}

// readNames reads the pass's names before its reads of Cipher (passNames): ENVOY_CONTROL's identity
// through its chain of recovery records (readControlIdentity), then ENVOY_NOTIFICATIONS'
// information and its newest message, each at its stream's leader, the two sent together. It keeps
// both identities as those the pass names, and the storage connection's marks of a writer hold,
// taken first, as those of its read of ENVOY_NOTIFICATIONS' identity (readNamesAfterHold).
func (a *AuthorityWriter) readNames(ctx context.Context) (passNames, error) {
	a.notificationsReconnects, a.notificationsViolation = holdMarksOf(a.owner.h.client.Conn)
	control, err := a.readControlIdentity(ctx, true)
	if err != nil {
		return passNames{}, err
	}
	var notifications bus.StreamStatus
	var newest bus.SubjectMessage
	errs := make([]error, 2)
	var reads sync.WaitGroup
	reads.Go(func() { notifications, errs[0] = a.owner.h.status(ctx, bus.Stream, "") })
	reads.Go(func() { newest, errs[1] = a.owner.h.client.LastBySubject(ctx, bus.Stream, ">") })
	reads.Wait()
	a.namedControl, a.namedNotifications = control, notifications.ID
	if err := errors.Join(errs...); err != nil {
		return passNames{}, fmt.Errorf("read the pass's names: %w", err)
	}
	return passNames{control: control, notifications: notifications.ID, coveredSeq: newest.Sequence, coveredAt: newest.Time}, nil
}

// readControlIdentity is ENVOY_CONTROL's identity that the writer's copies name, read through its
// chain of recovery records at the stream's leader (StreamRecords): before each pass (always), and
// otherwise only where the writer holds none or the storage connection may have been held since
// the last read, being not connected now or having reconnected or reported another permissions
// violation since (holdMarksOf), as the copy writer reads its chains after each writer hold
// (CopyWriter.readAfterHold), so a restore under a hold during the pass is met before its copy.
// Where the identity read is not the one the writer holds, a restore of ENVOY_CONTROL kept the
// control fence's version or not: the owner checks every fence and the owner key first
// (Owner.checkFences, checkOwnerKey), as RecoverInPlace does, and stops restored where any lost the
// owner's version; otherwise the writer takes the identity in place and forgets its tip of
// ENVOY_CONTROL's pass subject alone, so its next copy comes after a validation record.
func (a *AuthorityWriter) readControlIdentity(ctx context.Context, always bool) (string, error) {
	conn := a.owner.h.client.Conn
	reconnects, violation := holdMarksOf(conn)
	if !always && a.controlIdentity != "" && conn.IsConnected() && reconnects == a.controlReconnects && violation == a.controlViolation {
		return a.controlIdentity, nil
	}
	chain, err := StreamRecords(a.owner.h.client).Read(ctx, topology.ControlStream)
	if err != nil {
		return "", err
	}
	if chain.Identity != a.controlIdentity && a.controlIdentity != "" {
		if err := a.owner.checkFences(ctx); err != nil {
			return "", err
		}
		if err := a.owner.checkOwnerKey(ctx); err != nil {
			return "", err
		}
		a.controlTipped = false
	}
	a.controlIdentity, a.controlReconnects, a.controlViolation = chain.Identity, reconnects, violation
	return chain.Identity, nil
}

// storePass stores rec, a pass whose decided fields are set, first as its copy in ENVOY_CONTROL
// (writeCopy) and then in ENVOY_NOTIFICATIONS (writePass), and answers the pass's sequence there.
func (a *AuthorityWriter) storePass(ctx context.Context, rec listenerwire.CatchupPassRecord) (uint64, error) {
	if err := a.writeCopy(ctx, rec); err != nil {
		return 0, fmt.Errorf("its copy in %s: %w", topology.ControlStream, err)
	}
	return a.writePass(ctx, rec)
}

// writeCopy stores rec's copy on ControlPassSubject, naming the writer's tip there as its
// predecessor, under the owner's control fence and with no Nats-Msg-Id (fencedWrite), storing a
// validation record first where the writer holds no tip there (validateControl). It reads what a
// writer hold may have changed first (readNamesAfterHold), which discards the pass where either
// store's identity is no longer the one rec names (ErrComputedUnderEarlierIdentity), and a send
// that stored nothing, one nats.go refused while it reconnected the connection or one no stream
// captured (storedNothing), discards the pass too, with the owner running. A copy the stream
// refuses for room waits, unsettled, and is stored again each retryEvery with the same decided
// fields, while the owner keeps its term; a refusal by the
// control fence stops the owner (ErrFenceRefused), and a write whose outcome is
// unknown stops it too (ErrUnanswered); any other definite refusal stores nothing and discards the
// pass.
func (a *AuthorityWriter) writeCopy(ctx context.Context, rec listenerwire.CatchupPassRecord) error {
	if err := a.readNamesAfterHold(ctx); err != nil {
		return err
	}
	if !a.controlTipped {
		if _, err := a.validateControl(ctx); err != nil {
			return err
		}
	}
	rec.PredecessorSeq = a.controlTip
	body, err := listenerwire.EncodeCatchup(rec)
	if err != nil {
		return err
	}
	for waited := false; ; waited = true {
		fence, sent, seq, err := a.owner.fencedWrite(ctx, a.owner.controlFenceLocked, ControlPassSubject, body, true)
		if !sent {
			return err
		}
		var refusal *jetstream.APIError
		switch {
		case err == nil:
			a.controlTip = seq
			return nil
		case storedNothing(err):
			return fmt.Errorf("the copy under the control fence at %d was not stored: %w", fence.Seq, err)
		case errors.Is(err, ErrWriteUnavailable):
			return fmt.Errorf("the copy under the control fence at %d: %w", fence.Seq, err)
		case refusedForRoom(err):
			if !waited {
				a.owner.log.Warn("ENVOY_CONTROL refused partition 0's pass copy for room; the owner stores it again each retry interval and keeps its term",
					"term", a.owner.term, "fence", fence.Seq, "error", err)
			}
			if err := a.owner.sleep(ctx); err != nil {
				return err
			}
		case errors.As(err, &refusal):
			return fmt.Errorf("the copy under the control fence at %d was refused: %w", fence.Seq, err)
		default:
			return a.owner.stop(ErrUnanswered, fmt.Errorf("the copy under the control fence at %d: %w", fence.Seq, err))
		}
	}
}

// writePass stores rec on the pass subject of ENVOY_NOTIFICATIONS, naming the writer's tip there
// (writeChained), once its copy is stored. A write the stream refuses for room waits and is stored
// again each retryEvery with the same decided fields, and so does one that stored nothing for a
// cause no stream decided: a send nats.go refused or no stream captured (storedNothing), a fence or
// tip read that decided nothing, or a validation record whose claim it could not check yet. A
// write whose connection Close ended, or a client without reconnect lost (connectionEnded), can
// never be stored on it, and its copy is stored already: the owner stops as at a write whose
// outcome is unknown (ErrUnanswered), which is no discard, and the next owner repairs the lead of
// one. A connection that reconnects is waited for. A restore that the write reads first discards
// the pass after its copy (ErrRestoredAfterCopy). Any definite refusal stops the owner, by the
// copy fence (ErrFenceRefused) or otherwise (ErrPassRefused), and so does a write whose outcome is
// unknown (ErrUnanswered).
func (a *AuthorityWriter) writePass(ctx context.Context, rec listenerwire.CatchupPassRecord) (uint64, error) {
	for waited := false; ; waited = true {
		seq, err := a.writeChained(ctx, native.AuthorityPassSubject, func(predecessor uint64) ([]byte, error) {
			rec.PredecessorSeq = predecessor
			return listenerwire.EncodeCatchup(rec)
		})
		switch {
		case err == nil:
			return seq, nil
		case a.owner.Err() != nil:
			return 0, a.owner.Err()
		case ctx.Err() != nil:
			return 0, err
		case connectionEnded(err):
			return 0, a.owner.stop(ErrUnanswered, err)
		case errors.Is(err, ErrComputedUnderEarlierIdentity):
			return 0, fmt.Errorf("%w: %w", ErrRestoredAfterCopy, err)
		case refusedForRoom(err), storedNothing(err),
			errors.Is(err, ErrWriteUnavailable), errors.Is(err, ErrUndecided), errors.Is(err, ErrKeyUnavailable), errors.Is(err, ErrClaimUnavailable):
			if !waited {
				a.owner.log.Warn("partition 0's pass is not stored in ENVOY_NOTIFICATIONS yet; the owner stores it again each retry interval, its copy leading by that pass",
					"term", a.owner.term, "error", err)
			}
			if err := a.owner.sleep(ctx); err != nil {
				return 0, err
			}
		default:
			return 0, a.owner.stop(ErrPassRefused, err)
		}
	}
}

// connectionEnded reports whether err comes of a connection that Close ended, or of a client
// without reconnect whose connection was lost: no write on it is stored, however often it is
// sent again. A connection nats.go reconnects is not ended (bus.ErrReconnecting). A handle whose
// connection the client replaced answers nats.ErrConnectionClosed too (bus's request_lost.go).
func connectionEnded(err error) bool {
	return errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, bus.ErrConnectionEnded)
}

// readNamesAfterHold is the read each write of a pass makes first (write, writeCopy), as the copy
// writer reads its chains after each writer hold (CopyWriter.readAfterHold): where the storage
// connection may have been held since the writer last read ENVOY_NOTIFICATIONS' identity, being not
// connected now or having reconnected or reported another permissions violation since
// (holdMarksOf), it reads ENVOY_NOTIFICATIONS' chain of recovery records and identity at its leader
// (StreamRecords), and then ENVOY_CONTROL's identity (readControlIdentity, which takes a restore of
// ENVOY_CONTROL in place or stops the owner). Where ENVOY_NOTIFICATIONS' identity is no longer the
// one the pass names, a restore under the hold may have lost or replaced the messages the writer's
// tips name: the owner checks every fence and the owner key first (Owner.checkFences,
// checkOwnerKey), as RecoverInPlace does, and stops restored where any lost the owner's version;
// otherwise the writer begins a new term of its chains (Forget). Where either identity is no longer
// the one the pass names, the pass is discarded (ErrComputedUnderEarlierIdentity). A read that
// fails decides nothing (ErrUndecided), and the write is not sent.
func (a *AuthorityWriter) readNamesAfterHold(ctx context.Context) error {
	conn := a.owner.h.client.Conn
	reconnects, violation := holdMarksOf(conn)
	if conn.IsConnected() && reconnects == a.notificationsReconnects && violation == a.notificationsViolation {
		return nil
	}
	undecided := func(err error) error {
		if stop := a.owner.Err(); stop != nil {
			return stop
		}
		return fmt.Errorf("%w: a read after a possible writer hold: %w", ErrUndecided, err)
	}
	chain, err := StreamRecords(a.owner.h.client).Read(ctx, bus.Stream)
	if err != nil {
		return undecided(err)
	}
	if chain.Identity != a.namedNotifications {
		if err := a.owner.checkFences(ctx); err != nil {
			return undecided(err)
		}
		if err := a.owner.checkOwnerKey(ctx); err != nil {
			return undecided(err)
		}
		a.forgetLocked()
		return fmt.Errorf("%w: the pass names %s, and ENVOY_NOTIFICATIONS is %s", ErrComputedUnderEarlierIdentity, a.namedNotifications, chain.Identity)
	}
	control, err := a.readControlIdentity(ctx, false)
	if err != nil {
		return undecided(err)
	}
	if control != a.namedControl {
		return fmt.Errorf("%w: the pass names %s, and ENVOY_CONTROL is %s", ErrComputedUnderEarlierIdentity, a.namedControl, control)
	}
	a.notificationsReconnects, a.notificationsViolation = reconnects, violation
	return nil
}

// validateControl stores a validation record on ControlPassSubject in ENVOY_CONTROL, proving the
// subject's last message as the writer's tip there (proveControl), and answers that message's
// sequence, 0 for none.
func (a *AuthorityWriter) validateControl(ctx context.Context) (uint64, error) {
	return a.proveControl(ctx, a.readControlTip)
}

// readControlTip is ControlPassSubject's last message in ENVOY_CONTROL, read at its leader by the
// guard's reader rule (readLast).
func (a *AuthorityWriter) readControlTip(ctx context.Context) (tipRead, error) {
	msg, found, err := readLast(ctx, a.owner.h, a.owner.log, topology.ControlStream, ControlPassSubject, ControlPassSubject)
	if err != nil {
		return tipRead{}, fmt.Errorf("read the last message on %s: %w", ControlPassSubject, err)
	}
	return tipRead{msg: msg, found: found}, nil
}

// proveControl stores a validation record on ControlPassSubject (Owner.storeValidation),
// expecting the last message read reads there, and answers that message's sequence, 0 for none:
// once the record is stored, that message is proved the subject's last, and the record is the
// writer's tip there. ENVOY_CONTROL denies deletes, purges and per-message TTLs from its creation,
// so the record's claim needs no scan. A store the expectation refuses, or one answered as a
// duplicate, proves nothing by itself: read runs again, and where the subject's last message is a
// validation record expecting the refused store's sequence, a wrong last sequence answered a store
// the stream made, or another writer proved the same tip, and that record is the tip; otherwise it
// stores again, maxAttempts times in all, then answers ErrUndecided.
func (a *AuthorityWriter) proveControl(ctx context.Context, read func(context.Context) (tipRead, error)) (uint64, error) {
	var refused bool
	var refusedExpected uint64
	for range maxAttempts {
		tip, err := read(ctx)
		if err != nil {
			return 0, err
		}
		if tip.found && refused && validates(tip.msg, refusedExpected) {
			a.controlTip, a.controlTipped = tip.msg.Sequence, true
			return refusedExpected, nil
		}
		var expected uint64
		if tip.found {
			expected = tip.msg.Sequence
		}
		seq, err := a.owner.storeValidation(ctx, topology.ControlStream, ControlPassSubject, expected)
		if refused = errors.Is(err, errValidationRefused); refused {
			refusedExpected = expected
			continue
		}
		if err != nil {
			return 0, err
		}
		a.controlTip, a.controlTipped = seq, true
		return expected, nil
	}
	return 0, fmt.Errorf("%w: the validation record on %s proved no tip in %d attempts", ErrUndecided, ControlPassSubject, maxAttempts)
}

// controlLink is one record of ENVOY_CONTROL's pass subject that the takeover reads: a pass copy,
// its sequence and its record.
type controlLink struct {
	seq uint64
	rec listenerwire.CatchupPassRecord
}

// passLinkAt is one pass record of ENVOY_NOTIFICATIONS' pass subject that the takeover reads.
type passLinkAt struct {
	seq uint64
	rec listenerwire.CatchupPassRecord
}

// leadState is what the takeover reads of both pass subjects from the tips it proved or read: C,
// ENVOY_CONTROL's newest copy, and the copy before it, prev, with whether C is the first copy the
// stream holds, and, where ENVOY_NOTIFICATIONS' pass subject holds no pass, the oldest copy it
// holds; R, ENVOY_NOTIFICATIONS' last message on its pass subject, and N, its newest pass; and the
// streams' identities and ENVOY_NOTIFICATIONS' chain of recovery records.
type leadState struct {
	c, prev, oldest *controlLink
	first           bool
	r               *bus.SubjectMessage
	n               *passLinkAt
	control         string
	notifications   listenerwire.RecoveryChain
}

// leadKind is how the takeover classifies a leadState (classify).
type leadKind int

const (
	// leadRestored is a restore of ENVOY_NOTIFICATIONS since its newest pass: no copy is written.
	leadRestored leadKind = iota
	// leadBehind is ENVOY_CONTROL holding no pass, or a newest copy under another identity of
	// ENVOY_CONTROL than the current one: no repair copy is written.
	leadBehind
	// leadZero is ENVOY_CONTROL's newest copy being ENVOY_NOTIFICATIONS' newest pass.
	leadZero
	// leadOne is ENVOY_CONTROL leading by one pass, which ENVOY_NOTIFICATIONS lacks: the takeover
	// repairs it.
	leadOne
	// leadBroken is a lead of more than one pass, or a copy over an empty pass subject of
	// ENVOY_NOTIFICATIONS with no restore recorded: the owner stops at damage.
	leadBroken
)

// classify is s's lead, compared by decided fields in this order: a restore of ENVOY_NOTIFICATIONS
// since its newest pass; ENVOY_CONTROL behind; C equal to N; C one ahead, where the copy before C is
// N, or C is the first copy the stream holds, or the copy before C names an earlier identity of
// ENVOY_CONTROL; and otherwise broken. A lead of one over a pass subject of ENVOY_NOTIFICATIONS that
// holds nothing, which no repair may expect, is broken too.
func (s leadState) classify() leadKind {
	switch {
	case s.restoredSinceNewestPass():
		return leadRestored
	case s.c == nil || s.c.rec.ControlStreamID != s.control:
		return leadBehind
	case s.n != nil && sameDecided(s.c.rec, s.n.rec):
		return leadZero
	case s.r == nil:
		return leadBroken
	case s.first, s.prev != nil && s.prev.rec.ControlStreamID != s.control, s.prev != nil && s.n != nil && sameDecided(s.prev.rec, s.n.rec):
		return leadOne
	}
	return leadBroken
}

// restoredSinceNewestPass reports whether ENVOY_NOTIFICATIONS was restored since its newest pass: N
// names another identity than the stream's now; or, where its pass subject holds no pass, being
// empty or holding only a first new owner's validation record, ENVOY_CONTROL's oldest copy names an
// earlier identity of ENVOY_NOTIFICATIONS that the stream's chain of recovery records leads away
// from, a recovery record carrying no time. A restore recorded before the oldest copy, which then
// names the stream's identity now, is none.
func (s leadState) restoredSinceNewestPass() bool {
	if s.n != nil {
		return s.n.rec.NotificationsStreamID != s.notifications.Identity
	}
	if s.oldest == nil || s.oldest.rec.NotificationsStreamID == s.notifications.Identity {
		return false
	}
	_, away := s.notifications.Path(s.oldest.rec.NotificationsStreamID)
	return away
}

// takeOverLocked is the takeover of a new owner of partition 0, before its first pass. It reads
// ENVOY_CONTROL's pass-subject tip and ENVOY_NOTIFICATIONS' side of the lead together
// (readBothLocked), each through the guard's reader, so a subject listed and unreadable answers
// unavailable before anything is written, and so does a guard-confirmed empty pass subject beside
// a copy with no restore of ENVOY_NOTIFICATIONS after ENVOY_CONTROL's oldest copy, which stops the
// owner at damage, since each term stores its validation record there before its first copy. It
// proves ENVOY_CONTROL's tip with a validation record conditional on it (proveControl), reading
// both again after a refusal, so the lead is judged with the newest R. It then reads
// ENVOY_CONTROL's side from the tip it proved (readControlLead) and classifies the lead
// (classify). A lead of one it repairs (repair) before its term's validation record on
// ENVOY_NOTIFICATIONS' pass subject; a broken lead stops the owner at damage (ErrDamaged with a
// DamagedError of DamageLead naming ENVOY_CONTROL's newest copy) once that validation record proves
// R too, so both tips the alert rests on are proved; where it proves another tip, R having been
// stale, the takeover reads both again and judges the lead anew. Every other case writes no copy.
// Then it stores the term's validation record on ENVOY_NOTIFICATIONS' pass subject, expecting the
// repair or R, the tip it read (validateFrom), after which the writer's first pass stores its copy
// first. A repair its condition refused, R having been stale, reads both pass subjects again and
// repairs only where ENVOY_CONTROL still leads by one, never resending.
func (a *AuthorityWriter) takeOverLocked(ctx context.Context) error {
	var s leadState
	from, err := a.proveControl(ctx, func(ctx context.Context) (tipRead, error) {
		tip, both, err := a.readBothLocked(ctx)
		if err != nil {
			return tip, err
		}
		s = both
		if s.r == nil && tip.found {
			if err := a.readControlLead(ctx, &s, tip.msg.Sequence); err != nil {
				return tip, err
			}
			if s.c != nil && s.classify() == leadBroken {
				return tip, a.damagedLead(s)
			}
		}
		return tip, nil
	})
	if err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		if err := a.readControlLead(ctx, &s, from); err != nil {
			return err
		}
		a.controlIdentity = s.control
		a.controlReconnects, a.controlViolation = holdMarksOf(a.owner.h.client.Conn)
		tip := &tipRead{}
		if s.r != nil {
			tip = &tipRead{msg: *s.r, found: true}
		}
		switch s.classify() {
		case leadBroken:
			proved, err := a.validateFrom(ctx, native.AuthorityPassSubject, tip)
			if err != nil {
				return err
			}
			if s.r == nil && proved == nil || s.r != nil && proved != nil && proved.Sequence == s.r.Sequence {
				return a.damagedLead(s)
			}
			if attempt == maxAttempts {
				return fmt.Errorf("%w: the proof of ENVOY_NOTIFICATIONS' pass-subject tip found another tip than the one read, %d times", ErrUndecided, maxAttempts)
			}
			control, both, err := a.readBothLocked(ctx)
			if err != nil {
				return err
			}
			s, from = both, control.msg.Sequence
			continue
		case leadOne:
			repaired, err := a.repair(ctx, s)
			switch {
			case err != nil:
				return err
			case !repaired && attempt == maxAttempts:
				return fmt.Errorf("%w: the repair of partition 0's lead was refused by its tip condition %d times", ErrUndecided, maxAttempts)
			case !repaired:
				control, both, err := a.readBothLocked(ctx)
				if err != nil {
					return err
				}
				s, from = both, control.msg.Sequence
				continue
			}
			tip = &tipRead{msg: bus.SubjectMessage{Subject: native.AuthorityPassSubject, Sequence: a.tips[native.AuthorityPassSubject]}, found: true}
		}
		if _, err := a.validateFrom(ctx, native.AuthorityPassSubject, tip); err != nil {
			return err
		}
		if hook := a.cfg.AfterValidation; hook != nil {
			if err := hook(ctx, native.AuthorityPassSubject, a.tips[native.AuthorityPassSubject]); err != nil {
				return err
			}
		}
		a.led = true
		return nil
	}
}

// readBothLocked reads, together, ENVOY_CONTROL's pass-subject tip (readControlTip) and
// ENVOY_NOTIFICATIONS' side of the lead (readNotificationsLead).
func (a *AuthorityWriter) readBothLocked(ctx context.Context) (tipRead, leadState, error) {
	var control tipRead
	var s leadState
	errs := make([]error, 2)
	var reads sync.WaitGroup
	reads.Go(func() { control, errs[0] = a.readControlTip(ctx) })
	reads.Go(func() { s, errs[1] = a.readNotificationsLead(ctx) })
	reads.Wait()
	return control, s, errors.Join(errs...)
}

// tipRead is a subject's last message as a read by the guard's reader rule answered it, and
// whether there was one.
type tipRead struct {
	msg   bus.SubjectMessage
	found bool
}

// readNotificationsLead reads ENVOY_NOTIFICATIONS' side of the lead (leadState) at its leader:
// its chain of recovery records; R, its pass subject's last message, read by the guard's reader
// rule (readLast), so a subject listed and unreadable answers unavailable and writes nothing; and
// N, the newest pass record at or before R, walking back by sequence past validation records as
// the chain reader does.
func (a *AuthorityWriter) readNotificationsLead(ctx context.Context) (leadState, error) {
	var s leadState
	var r bus.SubjectMessage
	var found bool
	var reader *chainReader
	errs := make([]error, 3)
	var reads sync.WaitGroup
	reads.Go(func() { s.notifications, errs[0] = StreamRecords(a.owner.h.client).Read(ctx, bus.Stream) })
	reads.Go(func() {
		if r, found, errs[1] = readLast(ctx, a.owner.h, a.owner.log, bus.Stream, native.AuthorityPassSubject, native.AuthorityPassSubject); errs[1] != nil {
			errs[1] = fmt.Errorf("read the last message on %s for the takeover: %w", native.AuthorityPassSubject, errs[1])
		}
	})
	reads.Go(func() { reader, errs[2] = newChainReader(ctx, a.owner, "") })
	reads.Wait()
	if err := errors.Join(errs...); err != nil {
		return leadState{}, err
	}
	if !found {
		return s, nil
	}
	s.r = &r
	var err error
	s.n, err = newestPassFrom(ctx, reader, r)
	return s, err
}

// readControlLead reads ENVOY_CONTROL's side of the lead into s: its identity and, from
// controlTip, the message the validation record on its pass subject proved the last or the
// subject's last message read since, C and the copy before it, walking back by predecessor_seq past
// validation records by message get at the stream's leader; and, where s holds no N, the oldest
// copy the stream holds (oldestCopy).
func (a *AuthorityWriter) readControlLead(ctx context.Context, s *leadState, controlTip uint64) error {
	control, err := a.owner.h.status(ctx, topology.ControlStream, "")
	if err != nil {
		return err
	}
	s.control, s.c, s.prev, s.oldest, s.first = control.ID, nil, nil, nil, false
	if s.c, _, err = copyAtOrBefore(ctx, a.owner.h.client, controlTip, control.FirstSequence); err != nil || s.c == nil {
		return err
	}
	if s.prev, s.first, err = copyAtOrBefore(ctx, a.owner.h.client, s.c.rec.PredecessorSeq, control.FirstSequence); err != nil || s.n != nil {
		return err
	}
	s.oldest, err = oldestCopy(ctx, a.owner.h.client, a.owner.h.api.Unreadable, control.FirstSequence)
	return err
}

// oldestCopy is ENVOY_CONTROL's oldest pass copy, read forward from first, the stream's first
// sequence, past validation records at the stream's leader through client; nil where it holds none.
// A read the leader shows a message for and cannot load is counted on unreadable.
func oldestCopy(ctx context.Context, client *bus.Client, unreadable *metrics.Counter, first uint64) (*controlLink, error) {
	for next := max(first, 1); ; {
		msg, err := client.NextBySubject(ctx, topology.ControlStream, ControlPassSubject, next)
		err = CountUnreadable(unreadable, topology.ControlStream, err)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return nil, nil
		case err != nil:
			return nil, fmt.Errorf("read %s's oldest pass copy from %d: %w", topology.ControlStream, next, err)
		}
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			return nil, fmt.Errorf("%s's pass subject's message at %d: %w", topology.ControlStream, msg.Sequence, err)
		}
		if !link.Validation {
			return &controlLink{seq: msg.Sequence, rec: link.Record}, nil
		}
		next = msg.Sequence + 1
	}
}

// copyAtOrBefore is ENVOY_CONTROL's newest pass copy at or before seq on its pass subject, read by
// message get at the stream's leader through client, walking back past validation records by the
// sequence each names; nil, and true, where the walk reaches 0 or a sequence below first, the
// stream's first sequence, below which a record left by age. A message the leader does not answer
// at or above first decides nothing (ErrUndecided).
func copyAtOrBefore(ctx context.Context, client *bus.Client, seq, first uint64) (*controlLink, bool, error) {
	for seq != 0 && seq >= first {
		msg, err := client.MessageAt(ctx, topology.ControlStream, seq)
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return nil, false, fmt.Errorf("%w: %s's pass chain names the message at %d, which its leader does not answer", ErrUndecided, topology.ControlStream, seq)
		case err != nil:
			return nil, false, fmt.Errorf("read %s's pass chain at %d: %w", topology.ControlStream, seq, err)
		case msg.Subject != ControlPassSubject:
			return nil, false, fmt.Errorf("%s's pass chain names the message at %d, which is on %s", topology.ControlStream, seq, msg.Subject)
		}
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			return nil, false, fmt.Errorf("%s's pass subject's message at %d: %w", topology.ControlStream, seq, err)
		}
		if !link.Validation {
			return &controlLink{seq: seq, rec: link.Record}, false, nil
		}
		seq = link.Names
	}
	return nil, true, nil
}

// newestPassFrom is the newest pass record at or before r, ENVOY_NOTIFICATIONS' pass subject's last
// message, walking back from it past validation records through c (chainReader.past, at); nil
// where the walk reaches the chain's start or a message proved aged out.
func newestPassFrom(ctx context.Context, c *chainReader, r bus.SubjectMessage) (*passLinkAt, error) {
	src := c.keep(r)
	for {
		link, err := passLink(src)
		if err != nil {
			return nil, fmt.Errorf("the pass subject's message at %d: %w", src.Seq, err)
		}
		if !link.Validation {
			return &passLinkAt{seq: src.Seq, rec: link.Record}, nil
		}
		named, err := c.past(ctx, src, true, link.Names)
		if err != nil || named == 0 {
			return nil, err
		}
		next, found, err := c.at(ctx, named, native.AuthorityPassSubject, src.StoredAt)
		if err != nil || !found {
			return nil, err
		}
		src = next
	}
}

// repair stores C's decided fields on ENVOY_NOTIFICATIONS' pass subject with that stream's chain,
// its predecessor_seq naming R, conditional on R alone and on no fence, since one publish carries
// one condition, so of two owners racing the repair only the first lands it and the other's
// condition refuses it. It reports whether it stored the repair, which is then the writer's tip on
// the pass subject; false where the condition refused it, the read of R having been stale, for the
// takeover to read and classify again. A repair the stream refuses for room waits and is made again
// each retryEvery; one whose outcome is unknown stops the owner (ErrUnanswered); any other refusal
// is its error.
func (a *AuthorityWriter) repair(ctx context.Context, s leadState) (bool, error) {
	rec := s.c.rec
	rec.PredecessorSeq = s.r.Sequence
	body, err := listenerwire.EncodeCatchup(rec)
	if err != nil {
		return false, err
	}
	for waited := false; ; waited = true {
		if err := a.owner.Err(); err != nil {
			return false, err
		}
		if err := a.owner.h.mayServe(ctx); err != nil {
			return false, err
		}
		seq, err := a.owner.h.client.PublishIfLastSubjectSequence(ctx, bus.Stream, bus.SubjectWrite{Subject: native.AuthorityPassSubject, Data: body}, "", s.r.Sequence)
		var refusal *jetstream.APIError
		switch {
		case err == nil:
			a.tips[native.AuthorityPassSubject] = seq
			return true, nil
		case errors.Is(err, bus.ErrWrongLastSequence):
			return false, nil
		case refusedForRoom(err):
			if !waited {
				a.owner.log.Warn("ENVOY_NOTIFICATIONS refused the repair of partition 0's lead for room; the owner makes it again each retry interval and decides nothing meanwhile",
					"term", a.owner.term, "copy", s.c.seq, "error", err)
			}
			if err := a.owner.sleep(ctx); err != nil {
				return false, err
			}
		case errors.As(err, &refusal):
			return false, fmt.Errorf("the repair of the copy at %d was refused: %w", s.c.seq, err)
		case ctx.Err() != nil:
			return false, err
		default:
			return false, a.owner.stop(ErrUnanswered, fmt.Errorf("the repair of the copy at %d: %w", s.c.seq, err))
		}
	}
}

// damagedLead stops the owner at the broken lead s, a candidate for the stream-damage entry,
// naming both stores' newest passes in its error log, with a DamagedError of DamageLead naming
// ENVOY_CONTROL and C's sequence.
func (a *AuthorityWriter) damagedLead(s leadState) error {
	damaged := &DamagedError{Stream: topology.ControlStream, Kind: DamageLead}
	if s.c != nil {
		damaged.Seq = s.c.seq
	}
	var newestPass uint64
	if s.n != nil {
		newestPass = s.n.seq
	}
	a.owner.log.Error("ENVOY_CONTROL leads ENVOY_NOTIFICATIONS by more than one pass, which the write order makes impossible, a candidate for the stream-damage entry; partition 0's owner stops and writes no pass",
		"term", a.owner.term, "control_newest_copy", damaged.Seq, "notifications_newest_pass", newestPass)
	return a.owner.stop(ErrDamaged, damaged)
}

// leadCleared reports whether the broken lead a damage stop of DamageLead names has ended, reading
// only, on client: ENVOY_CONTROL's pass subject's last message, C and the copy before it, and
// ENVOY_NOTIFICATIONS' pass subject's last message and newest pass, each walk taking each
// validation record's named message as it stands, with no claim check and no validation record,
// and, where ENVOY_NOTIFICATIONS' pass subject holds no pass, ENVOY_CONTROL's oldest copy. Each
// pass subject holds none only where its leader lists none (newestOrNone); one it lists and cannot
// read is counted on unreadable and decides nothing.
func leadCleared(ctx context.Context, client *bus.Client, unreadable *metrics.Counter) (bool, error) {
	control, err := client.StreamStatus(ctx, topology.ControlStream, "")
	if err != nil {
		return false, err
	}
	notifications, err := StreamRecords(client).Read(ctx, bus.Stream)
	if err != nil {
		return false, err
	}
	s := leadState{control: control.ID, notifications: notifications}
	tip, found, err := newestOrNone(ctx, client, unreadable, topology.ControlStream, ControlPassSubject)
	switch {
	case err != nil:
		return false, err
	case !found:
		return true, nil
	}
	if s.c, _, err = copyAtOrBefore(ctx, client, tip.Sequence, control.FirstSequence); err != nil || s.c == nil {
		return s.c == nil, err
	}
	if s.prev, s.first, err = copyAtOrBefore(ctx, client, s.c.rec.PredecessorSeq, control.FirstSequence); err != nil {
		return false, err
	}
	r, found, err := newestOrNone(ctx, client, unreadable, bus.Stream, native.AuthorityPassSubject)
	switch {
	case err != nil:
		return false, err
	case !found:
		return clearedWithoutPass(ctx, client, unreadable, s, control.FirstSequence)
	}
	s.r = &r
	for msg := r; ; {
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, msg.Header[listenerwire.CatchupAuthorityValidationHeader], msg.Data)
		if err != nil {
			return false, err
		}
		if !link.Validation {
			s.n = &passLinkAt{seq: msg.Sequence, rec: link.Record}
			break
		}
		if link.Names == 0 {
			break
		}
		if msg, err = client.MessageAt(ctx, bus.Stream, link.Names); err != nil {
			return false, err
		}
	}
	if s.n == nil {
		return clearedWithoutPass(ctx, client, unreadable, s, control.FirstSequence)
	}
	return s.classify() != leadBroken, nil
}

// clearedWithoutPass is leadCleared's answer for s, whose ENVOY_NOTIFICATIONS pass subject holds no
// pass: its classification with ENVOY_CONTROL's oldest copy, read from first, the stream's first
// sequence.
func clearedWithoutPass(ctx context.Context, client *bus.Client, unreadable *metrics.Counter, s leadState, first uint64) (bool, error) {
	oldest, err := oldestCopy(ctx, client, unreadable, first)
	if err != nil {
		return false, err
	}
	s.oldest = oldest
	return s.classify() != leadBroken, nil
}

// storedNothing reports whether err, the error of a write of a pass, is a refusal of the send that
// stored nothing: one nats.go refused while it reconnected the connection (bus.ErrReconnecting), or
// one the server answered that no stream captures its subject (bus.ErrNoStreamResponder).
func storedNothing(err error) bool {
	return errors.Is(err, bus.ErrReconnecting) || errors.Is(err, bus.ErrNoStreamResponder)
}
