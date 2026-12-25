package nativeclient

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The catch-up service's requests: the tail check, the catch-up read and the registration. A
// context has at most one of each in progress. Each attempt has a request id of its own, so a new
// attempt after a refusal or a lost answer is never taken for an earlier one; a registration is a
// change, whose change id every attempt keeps, so the service answers a retry as it answered the
// registration and stores the registration once. The machine takes one answer per request: the
// first that names the pending attempt's request id. It counts any other, and a request with no
// answer within Periods.CatchupAnswer (R) is lost.
//
// A tail check and a registration answer in one of three classes: unavailable with a retry
// interval, which asks again after it under the same change id; a challenge, which binds a state
// no registration may replace before the host has reported its gap, unless the host answers new
// over a missing head (challenged); or registered, with the resolved pair, the change id of the
// registration in force and the captured watermark triple.

// sendTail sends a tail request for purpose. At the session's end the connection carries the
// retirements alone.
func (m *Machine) sendTail(c *contextState, now time.Time, purpose tailPurpose) {
	if !c.subscribed || m.ending {
		c.tail = nil
		return
	}
	c.tail = &tailRequest{id: m.newRequestID(), sentAt: c.arrivals, purpose: purpose, pending: true, recheck: c.recheckOwed, pair: c.pairMarker != nil, registrations: c.registrations, progress: slices.Clone(c.inherited.progress)}
	m.emit(SendTail{Context: c.id, Request: listenerwire.CatchupTailRequest{RequestID: c.tail.id, Progress: tailProgress(c.tail.progress)}})
	m.arm(c, TimerTail, now.Add(m.periods.CatchupAnswer))
}

// heartbeat is the period's tail check, of a context that reads nothing now. A read of its own
// that waits unsent behind predecessor mail reads nothing yet, so the check still goes.
func (m *Machine) heartbeat(c *contextState, now time.Time) {
	m.arm(c, TimerHeartbeat, now.Add(m.periods.Heartbeat))
	if c.subscribed && c.registered && c.held != "" && c.tail == nil && (!c.reading || (c.attempt == nil && c.inherited.wanted)) {
		m.sendTail(c, now, tailHeartbeat)
	}
}

// tailAnswer takes a tail request's answer, whose restored_through, for a new mailbox identity,
// is restored (nil for none). The registration in force it names, where that is the position's
// pair, gives the activation the identity that registration was captured under: a restart learns
// it from the tail alone. The first registered answer since the live subscription was confirmed
// starts the role reads the connection owes, whatever the request's purpose (readRoles). A
// registration refused registration_moved takes the registration in force a request sent after that
// refusal names as its answer (inForce), and one sent before it is followed by another check.
func (m *Machine) tailAnswer(c *contextState, now time.Time, ans listenerwire.CatchupTailAnswer, restored *uint64) {
	t := c.tail
	if t == nil || !t.pending || ans.RequestID != t.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbTail))
		return
	}
	c.tail = nil
	m.disarm(c, TimerTail)
	if ch := ans.Challenge; ch != nil {
		m.tailChallenged(c, now, t, ch.ContextChallenge)
		return
	}
	if ref := ans.Refusal; ref != nil || ans.Result == nil {
		m.tailRefused(c, now, t, ref)
		return
	}
	r := ans.Result
	m.seeServiceTime(c, r.TailAt)
	m.decide(c, r.MailboxStreamID, t.sentAt, restored)
	c.capturedUnder(r.Registration.ContextRetirementPair, r.Registration.Watermark.MailboxStreamID)
	m.reported(c, t.progress)
	if r.PredecessorMail {
		c.inherited.wanted = true
	}
	m.readRoles(c)
	if t.recheck {
		c.recheckOwed = false
		m.rechecked(c)
	} else if c.recheckOwed {
		m.sendTail(c, now, tailRecheck)
	}
	if g := c.reg; g != nil && g.moved {
		if t.registrations == c.registrations {
			m.takeRegistration(c, inForce(r.Registration))
		} else if c.tail == nil {
			m.sendTail(c, now, tailRecheck)
		}
	}
	if t.pair && c.pairMarker != nil {
		m.pairAnswered(c, r.Registration)
	}
	switch {
	case !c.registered:
		// The registration's answer starts the read.
	case c.replacing != "" || t.purpose == tailConnect:
		m.startRead(c)
	case t.purpose != tailHeartbeat:
		// A frame's identity check, or a refusal's recheck, that found the held identity current.
	case r.TailSeq > c.pos.ReadSeq || m.retentionDue(c):
		// Mail above the cursor that no live frame brought, a lost last republish among it, or a
		// watermark old enough for a retention gap.
		m.startRead(c)
	default:
		// The tail check is a read that found nothing above the cursor: a watermark it moves
		// handles nothing, so it is written with outcome accounted.
		if m.watermark(c, r.TailSeq, r.TailAt) {
			m.queueWrite(c, native.OutcomeAccounted)
		}
	}
}

// tailChallenged takes a tail check's challenge. A request sent before a registration result the
// context took, as the check that goes with a registration is, or before catch-up refused the
// registration registration_moved, can read the context's head before another registration's
// record lands and be answered after it: in a running session its challenge binds a state that
// registration replaced, so the check goes again. At the session's end no check goes again, so the
// challenge is taken as it stands.
func (m *Machine) tailChallenged(c *contextState, now time.Time, t *tailRequest, ch native.ContextChallenge) {
	if t.registrations != c.registrations && !m.ending {
		m.sendTail(c, now, t.purpose)
		return
	}
	if !m.challenged(c, ch, false) {
		m.tailRefused(c, now, t, nil)
	}
}

// tailRefused takes a tail request's refusal, or an answer of no class: a busy service is asked
// again after its interval, and any other refusal after Periods.Heartbeat.
func (m *Machine) tailRefused(c *contextState, now time.Time, t *tailRequest, ref *listenerwire.CatchupRefusal) {
	c.tail = &tailRequest{purpose: t.purpose}
	m.arm(c, TimerTail, now.Add(m.refusalWait(c, ref)))
}

// startRead wants a catch-up read; sendRead sends it once the context can take its frames.
func (m *Machine) startRead(c *contextState) {
	if c.reading {
		return
	}
	c.reading = true
	c.gapReported, c.gapQueued = false, false
	c.gapDue = m.retentionDue(c)
}

// sendRead sends the wanted read's next attempt: from read_seq with the view's mailbox_stream_id
// before the activation point, from mailbox_seq after it. A start or a found record whose point is
// unknown, under a registration captured under an earlier identity than the restore that bounds
// the position's identity, has not read the restored prefix (0, restored_through] that says
// whether the restore kept the registration's marker (activation). Until it learns that, its read
// starts from 0, and then from the last frame below read_seq that the read passed again; read_seq
// itself never goes back. It waits until the context holds its identity and is registered, no tail
// request is in progress, and nothing is with the host or being written, so its cursor is the
// position every handled frame reached; and, for a scope change's new context, until the old
// context's last position write is durable, so the merged view reads the old mailbox only above
// every copy the old context handled.
//
// The retention gap is the attempt's to report, not the read's. The catch-up service carries it
// on the frame of that attempt's first copy above accounted_seq, or in the answer when there is
// no such copy. A new attempt after a lost frame or answer reports its gap again; one attempt
// reports it once.
func (m *Machine) sendRead(c *contextState, now time.Time) {
	if !c.reading || c.attempt != nil || c.inherited.wanted || c.inherited.attempt != nil || c.readHold || !c.subscribed || !c.registered || !c.ready() || c.tail != nil || c.predecessor != nil {
		return
	}
	if !c.idle() || len(c.notices) > 0 {
		return
	}
	req := listenerwire.CatchupCatchupRequest{RequestID: m.newRequestID()}
	var head uint64
	if c.activated() {
		head = c.pos.MailboxSeq
		req.MailboxSeq = &head
	} else {
		head = c.pos.ReadSeq
		if r := c.reread; r != nil && *r < head && !c.act.known && !c.act.kept && c.act.through != nil &&
			c.act.stream == c.pos.MailboxStreamID && c.act.capture(c.pair()) != c.act.stream {
			head = *r
		} else {
			c.reread = nil
		}
		req.MailboxStreamID = c.pos.MailboxStreamID
		req.ReadSeq = &head
	}
	c.attempt = &attempt{id: req.RequestID, head: head}
	c.gapReported, c.gapQueued = false, false
	c.gapDue = m.retentionDue(c)
	m.emit(SendCatchup{Context: c.id, Request: req})
	m.arm(c, TimerCatchup, now.Add(m.periods.CatchupAnswer))
}

// closeAttempt ends the pending attempt's frames: it takes no frame and no answer after this.
func (m *Machine) closeAttempt(c *contextState) {
	c.attempt.closed = true
	m.disarm(c, TimerCatchup)
}

func (m *Machine) catchupAnswer(c *contextState, now time.Time, ans listenerwire.CatchupCatchupAnswer) {
	a := c.attempt
	if a == nil || a.closed || ans.RequestID != a.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbCatchup))
		return
	}
	m.closeAttempt(c)
	ref, r := ans.Refusal, ans.Result
	switch {
	case ref != nil && gone(ref.Code):
		m.contextGone(c, now, ref)
		return
	case ref != nil || r == nil:
		c.readHold = true
		m.arm(c, TimerCatchup, now.Add(m.refusalWait(c, ref)))
		return
	}
	m.seeServiceTime(c, r.TailAt)
	if r.MailboxStreamID != c.held || (r.Gap != nil && r.Gap.Kind == native.GapKindStreamReplaced) {
		// The stream's identity changed during the read: a tail answer decides it before any
		// sequence of the new stream is used, and the read starts again after it.
		if c.tail == nil {
			m.sendTail(c, now, tailIdentity)
		}
		return
	}
	if r.BoundEnded || r.LastFrameSeq != a.head {
		// The read ended at its bound, or its last frame was lost: the next attempt starts from the
		// cursor once the frames this one accepted are handled.
		return
	}
	a.result = r
	// The answer's gap goes to the host unless this attempt already reported it before a copy
	// whose frame came first (sendRead).
	if g := r.Gap; g != nil && g.Kind == native.GapKindRetention && !c.gapReported && !c.gapQueued {
		m.queueRetentionGap(c, g.FirstSeq)
	}
}

// queueRetentionGap places a read's retention gap before the first of its accepted copies at or
// above firstSeq, so the host sees it before them.
func (m *Machine) queueRetentionGap(c *contextState, firstSeq uint64) {
	e := &entry{state: entryChained, gap: &Gap{Kind: native.GapKindRetention, MailboxStreamID: c.pos.MailboxStreamID, FirstSeq: firstSeq}}
	at := len(c.buf)
	for i, b := range c.buf {
		if b.state == entryChained && b.gap == nil && b.frame.Sequence >= firstSeq {
			at = i
			break
		}
	}
	c.buf = slices.Insert(c.buf, at, e)
	c.gapQueued = true
}

// finishRead completes a read whose every frame is handled: read_seq reaches the tail it
// captured, since the view's copies up to it are handled or excluded, and the watermark moves to
// that tail at the service's time. Either move handles nothing, so a read whose end moves either
// is written with outcome accounted, and one whose end moves neither writes nothing. A read from 0
// that the activation was owed has then passed read_seq.
func (m *Machine) finishRead(c *contextState, r *listenerwire.CatchupFramesResult) {
	moved := r.TailSeq > c.pos.ReadSeq
	c.pos.ReadSeq = max(c.pos.ReadSeq, r.TailSeq)
	if m.watermark(c, r.TailSeq, r.TailAt) || moved {
		m.queueWrite(c, native.OutcomeAccounted)
	}
	c.reading, c.reread = false, nil
	c.gapDue, c.gapReported, c.gapQueued = false, false, false
}

// watermark moves the retention watermark to (tail, at) after a read accounted for every eligible
// copy up to tail, and says whether it moved: at is the catch-up service's time, never the host's,
// and the watermark moves at most once an hour.
func (m *Machine) watermark(c *contextState, tail uint64, at time.Time) bool {
	if at.IsZero() || tail < c.pos.AccountedSeq {
		return false
	}
	if !c.pos.AccountedAt.IsZero() && at.Before(c.pos.AccountedAt.Add(watermarkEvery)) {
		return false
	}
	c.pos.AccountedSeq, c.pos.AccountedAt = tail, at
	return true
}

// retentionDue says a read that starts now reports a retention gap: the watermark is void, or the
// latest service time already meets the service's rule.
func (m *Machine) retentionDue(c *contextState) bool {
	if c.pos.AccountedAt.IsZero() {
		return true
	}
	if c.serviceAt.IsZero() {
		return false
	}
	r := m.retention
	return !c.serviceAt.Add(r.ReadBound).Before(c.pos.AccountedAt.Add(r.Mailbox - 2*r.ClockSkew))
}

func (m *Machine) seeServiceTime(c *contextState, at time.Time) {
	if at.After(c.serviceAt) {
		c.serviceAt = at
	}
}

// register sends the next attempt of the context's registration under a new request id. The
// registration is one change: its first attempt draws its change id (changeID), and every retry,
// after a lost answer, a refusal that asks again, a failed send or a reconnect, carries the same
// one. No registration goes at the session's end or after, nor for a context a scope change stops,
// except while its retirement recovers from a retired or unknown refusal; and none goes over a
// challenge until the host has answered its report with success or its question with new, or the
// challenge binds the creation record of the context's own acknowledged registration, when the
// registration acknowledges the challenge's binding.
func (m *Machine) register(c *contextState, now time.Time) {
	if m.ending || (c.leaving() && (c.retiring == nil || !c.retiring.recovering)) {
		return
	}
	ch := c.challenge
	if ch != nil && !ch.acked {
		return
	}
	if c.reg == nil {
		c.reg = &registration{}
		if ch != nil {
			b := ch.binding
			c.reg.acknowledges = &b
		}
	}
	g := c.reg
	if g.failed != nil || g.moved || now.Before(g.retryAt) {
		return
	}
	g.pending = false
	if !c.subscribed {
		return
	}
	g.retryAt = time.Time{}
	change, ok := m.changeID(c, g.change)
	if !ok {
		m.arm(c, TimerRegistration, now.Add(m.periods.Retry))
		return
	}
	g.change, g.id, g.pending = change, m.newRequestID(), true
	req := listenerwire.CatchupRegisterRequest{
		RequestID: g.id,
		Change:    g.change,
		Scope:     c.scope,
		ReadOnly:  c.readOnly,
		Projects:  slices.Clone(c.projects),
		Topics:    slices.Clone(c.topics),
	}
	if g.acknowledges != nil {
		b := *g.acknowledges
		req.Acknowledges = &b
		c.acknowledged = c.acknowledged || c.answeredNew
	}
	m.emit(SendRegistration{Context: c.id, Request: req})
	m.arm(c, TimerRegistration, now.Add(m.periods.CatchupAnswer))
}

// changeID is the change id the next attempt of a change carries: drawn, the one its first attempt
// drew, or one drawn now (Config.NewChangeID) for the first attempt. A draw that fails is counted,
// and false asks the change to draw again after Periods.Retry.
func (m *Machine) changeID(c *contextState, drawn string) (string, bool) {
	if drawn != "" {
		return drawn, true
	}
	change, err := m.newChangeID()
	if err != nil {
		m.count(c, CountChangeIDFailed, err.Error())
		return "", false
	}
	return change, true
}

// registrationAnswer takes a registration's answer. A result is the registration in force, also
// one that names the change id of an equal registration in force in place of this one's, which
// committed nothing; a challenge, which a retry of a committed registration can get too once the
// context classifies otherwise, is taken as a tail check's is; registration_moved, catch-up's
// refusal of an acknowledged registration that meets a registered context, ends the registration's
// attempts, raises the context's registrations, since another registration's record landed before
// it, and sends the tail check at once, whose registered answer is the registration in force and
// whose challenge is taken as any is (tailAnswer); any other refusal that asks again sends the same
// registration after its interval.
func (m *Machine) registrationAnswer(c *contextState, now time.Time, ans RegistrationAnswer) {
	g := c.reg
	if g == nil || !g.pending || ans.RequestID != g.id {
		m.count(c, CountStaleAnswer, string(listenerwire.CatchupVerbRegister))
		return
	}
	g.pending = false
	m.disarm(c, TimerRegistration)
	if ans.Err != nil {
		m.count(c, CountRefusal, refusedWord(ans.Err))
		g.failed = ans.Err
		m.endChanges(c, ans.Err)
		return
	}
	if ch := ans.Challenge; ch != nil {
		if m.challenged(c, *ch, g.acknowledges != nil) {
			return
		}
		m.arm(c, TimerRegistration, now.Add(m.refusalWait(c, nil)))
		return
	}
	if ref := ans.Refusal; ref != nil && ref.Refused == native.ContextRefusalRegistrationMoved {
		m.count(c, CountRefusal, ref.Refused)
		g.moved = true
		c.registrations++
		if c.tail == nil {
			m.sendTail(c, now, tailRecheck)
		}
		return
	}
	ref, r := contextRefusal(ans.Refusal), ans.Result
	if ref != nil || r == nil {
		// transfer_pending and unavailable ask for the same registration again after their
		// interval, with no gap and no delivery.
		g.retryAt = now.Add(m.refusalWait(c, ref))
		m.arm(c, TimerRegistration, g.retryAt)
		return
	}
	m.takeRegistration(c, r)
}

// takeRegistration takes r, the registration in force, as the answer of the context's
// registration, which the context admits once it is idle (admit).
func (m *Machine) takeRegistration(c *contextState, r *listenerwire.CatchupRegisterResult) {
	c.reg = nil
	c.registrations++
	// The commit answer's watermark is the pair the service captured just before the
	// registration's record: its time is a service time.
	m.seeServiceTime(c, r.Commit.Watermark.At)
	c.notices = append(c.notices, notice{kind: noticeRegistered, reg: r})
}

// inForce is the registration in force that a tail check names, as catch-up answers a
// registration equal to it: under its change id, with its resolved pair, its captured triple and
// its first watermark.
func inForce(reg listenerwire.CatchupTailRegistration) *listenerwire.CatchupRegisterResult {
	return &listenerwire.CatchupRegisterResult{
		Commit: native.ContextCommitAnswer{
			Change: reg.Change, Seq: reg.Seq, RegistrationSeq: reg.Seq, RegistrationStream: reg.Stream,
			Watermark: reg.Watermark.ContextWatermark,
		},
		MailboxStreamID: reg.Watermark.MailboxStreamID,
		AccountedSeq:    reg.AccountedSeq,
		AccountedAt:     reg.AccountedAt,
	}
}

// admit takes a registration in force, as its commit answer names it: registration_seq and
// registration_stream, the pair ResolveRegistration returns, so one registration_seq under another
// registration_stream is another registration. The position keeps that pair and never takes one
// from the change's own record. A new pair sets both and starts read_seq again at 0, since its
// topic set can admit copies below the earlier cursor, with the first watermark its answer
// returns, bound to the mailbox_stream_id of the triple it captured (a watermark of another
// identity is void), and, as the activation point, its own registration marker: the one whose
// Envoy-Source-Seq is the new registration_seq and whose source stream hashes to
// registration_stream through native.RegistrationStream, stored above the mailbox_seq kept. Where
// a restore bounds the identity, a rebuild_complete marker above the boundary comes first only
// when the registration was captured under an earlier identity than the restore made and the read
// from 0 meets the registration's marker at or below the boundary; so the answer's
// mailbox_stream_id goes to the activation, also for the pair already in force (activation). The
// context writes its position from its registration on, so a new pair is written at once with
// outcome registered: its registration_seq, registration_stream, read_seq 0 and its watermark, and
// the mailbox_seq and source pair of the context's earlier position, the empty pair before its
// first handled copy. A retry of the same registration keeps read_seq and writes nothing new while
// its resolved pair is unchanged, and so does a registration equal to the one in force. A
// registration in force ends the challenge the context was in.
func (m *Machine) admit(c *contextState, now time.Time, r *listenerwire.CatchupRegisterResult) {
	c.registered = true
	c.challenge = nil
	if rt := c.retiring; rt != nil {
		rt.recovering = false
	}
	if c.pos.MailboxStreamID == "" {
		c.pos.MailboxStreamID = r.MailboxStreamID
	}
	if pair := (native.ContextRetirementPair{Seq: r.Commit.RegistrationSeq, Stream: r.Commit.RegistrationStream}); pair != c.pair() {
		m.takePair(c, pair, r.MailboxStreamID, r.MailboxStreamID, r.AccountedSeq, r.AccountedAt)
	} else {
		c.capturedUnder(pair, r.MailboxStreamID)
	}
	if c.subscribed && c.tail == nil && (c.held == "" || r.MailboxStreamID != c.pos.MailboxStreamID) {
		purpose := tailConnect
		if c.held != "" {
			purpose = tailIdentity
		}
		m.sendTail(c, now, purpose)
	}
	m.startRead(c)
}

// takePair writes pair as the registration in force's, with read_seq 0 and the first watermark
// (accountedSeq, accountedAt) where the identity that watermark is bound to, watermarkStream, is
// the position's, and a void one otherwise; mailbox_seq and the source pair stay. The activation
// starts again with captured, the identity the registration was captured under, above the
// mailbox_seq kept and the restore boundary the context holds (setActivation), and without kept:
// whether the restore kept a marker of this pair, the read from 0 learns (activation).
func (m *Machine) takePair(c *contextState, pair native.ContextRetirementPair, watermarkStream, captured string, accountedSeq uint64, accountedAt time.Time) {
	c.pos.RegistrationSeq, c.pos.RegistrationStream = pair.Seq, pair.Stream
	c.pos.ReadSeq = 0
	c.pos.AccountedSeq, c.pos.AccountedAt = 0, time.Time{}
	if watermarkStream == c.pos.MailboxStreamID {
		c.pos.AccountedSeq, c.pos.AccountedAt = accountedSeq, accountedAt
	}
	c.setActivation(activation{floor: c.pos.MailboxSeq, captured: captured, of: pair})
	m.queueWrite(c, native.OutcomeRegistered)
}

// contextGone takes a read refused retired or unknown: the refusal names no state the host can
// report, so the tail check finds it, and its challenge, or its registered answer, decides what
// follows. The read goes again once that check has answered registered.
func (m *Machine) contextGone(c *contextState, now time.Time, ref *listenerwire.CatchupRefusal) {
	m.count(c, CountRefusal, string(ref.Code))
	m.recheck(c, now)
}

// emptyState and creationState are the states a challenge's binding names over a missing head: the
// SHA-256 of the empty string, a key with no value, and of a creation record alone, as the
// contracts encode it. A creation record that carries a collection's collect has no fixed bytes,
// so no state names it, and its challenge is reported without a question.
var emptyState, creationState = func() (string, string) {
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		panic(fmt.Sprintf("nativeclient: the contracts encode no creation record: %v", err))
	}
	empty, created := sha256.Sum256(nil), sha256.Sum256(creation)
	return hex.EncodeToString(empty[:]), hex.EncodeToString(created[:])
}()

// challenged takes a challenge, of a tail check or of a registration (acknowledged: of one that
// acknowledged a binding the service then did not take), and says false where its binding gives no
// record key, which leaves it an answer of no class. The context is registered no more: its read
// ends, and a change or retirement that waits for a recheck waits for the registration that
// follows. A challenge that binds the state of the one the context is in, at another time, changes
// nothing more: the host reports that state once, and the registration that acknowledges either
// binding replaces it. Any other challenge is the context's from now on, owing its question or its
// report, and the registration in progress, which no challenged state takes, ends; so does a
// registration result that waits behind the host to be admitted, since the challenge came after it
// (tailChallenged) and admitting it would end the challenge. One over the creation record alone
// owes neither where the host answered new for the context in this run and the library sent an
// acknowledged registration after it: a commit refused after catch-up stored that record leaves it
// standing, nothing was delivered under the context, and the host, which began the registration at
// its new, would answer known.
func (m *Machine) challenged(c *contextState, got native.ContextChallenge, acknowledged bool) bool {
	key, err := native.GapChallengeRecordKey(got.Challenge)
	if err != nil {
		m.count(c, CountRefusal, "challenge: "+err.Error())
		return false
	}
	c.recheckOwed = false
	if len(c.changes) > 0 {
		c.changes[0].recheck = false
	}
	c.pairMarker = nil
	if c.registered {
		c.registered = false
		m.endRead(c)
	}
	if old := c.challenge; old != nil && !acknowledged && sameState(old.binding, got.Challenge) {
		return true
	}
	m.endRegistration(c)
	c.notices = slices.DeleteFunc(c.notices, func(n notice) bool { return n.kind == noticeRegistered })
	b := got.Challenge
	creation := b.Reason == native.ContextChallengeUnknown && b.State == creationState
	c.challenge = &challenge{
		binding: b,
		seen:    got.GenerationSeen,
		key:     key,
		missing: creation || b.Reason == native.ContextChallengeUnknown && b.State == emptyState,
		own:     creation && c.acknowledged && c.answeredNew,
	}
	return true
}

// sameState says two bindings bind one state: equal in every field but the time of their read.
func sameState(a, b native.ContextBinding) bool {
	return a.Context == b.Context && a.Generation == b.Generation && a.Revision == b.Revision && a.State == b.State &&
		a.History == b.History && a.Reason == b.Reason && (a.Retirement == nil) == (b.Retirement == nil) &&
		(a.Retirement == nil || *a.Retirement == *b.Retirement)
}

// endRead ends the read in progress of a context that is registered no more: its accepted frames,
// its retention gap and its attempt go, and the read starts again once a registration is in force.
func (m *Machine) endRead(c *contextState) {
	for i := 0; i < len(c.buf); {
		if e := c.buf[i]; e.state == entryChained && e.gap == nil {
			m.count(c, CountStaleFrame, e.frame.CatchupRequestID)
			c.remove(i)
			continue
		}
		i++
	}
	m.dropGapEntries(c)
	m.endAttempt(c)
	c.readHold = false
	m.disarm(c, TimerCatchup)
	m.endInherited(c)
	m.startRead(c)
}

// endAttempt is the one end of the context's catch-up attempt: its read is complete, cut by a lost
// connection, a new identity, a challenge, a new pair, a scope change, the session's end or its
// suspension. The host is told the withheld items the attempt passed (tellWithheld) as it ends, so
// no count waits for a later request.
func (m *Machine) endAttempt(c *contextState) {
	m.tellWithheld(c)
	c.attempt = nil
}

// recover takes the next step the context owes for its challenge, and sends the tail check a held
// registration marker waits for. Over the creation record of the context's own acknowledged
// registration it sends the registration that acknowledges the binding at once (challenged). Over
// any other missing head the host is asked first, with the challenge's generation_seen as it came;
// over any other state, or once the host answers known, the host is given one report:
// context_retired from the retirement's pair or context_unknown with no position. Only the Handle
// whose unfollow needs this recovery may overlap that report. It names the context and record key
// as the machine decoded it, with the reload hints of the follows the host holds. A context a
// scope change stops recovers only for its retirement, and nothing recovers at the session's end.
func (m *Machine) recover(c *contextState, now time.Time) {
	if m.ending {
		return
	}
	if c.pairMarker != nil && c.tail == nil {
		m.sendTail(c, now, tailPair)
	}
	ch := c.challenge
	if ch == nil || ch.asking != 0 || ch.askHold || ch.report != nil || c.hostBusy(c.item) {
		return
	}
	if c.leaving() && (c.retiring == nil || !c.retiring.recovering) {
		return
	}
	if ch.acked {
		if c.leaving() && !c.recheckOwed && !m.isArmed(c, TimerRegistration) && !c.registrationAnswered() {
			m.register(c, now)
		}
		return
	}
	if ch.own {
		m.acknowledge(c, now)
		return
	}
	if ch.missing {
		ask := AskContextIsNew{Context: c.id}
		if !ch.seen.IsZero() {
			seen := ch.seen
			ask.GenerationSeen = &seen
		}
		m.hostCall(func(t uint64) Effect {
			ask.Ticket = t
			return ask
		}, func(t uint64) {
			ch.asking, c.question = t, t
		})
		return
	}
	overlap := false
	if c.hostBusy(nil) && c.item.copy != nil {
		handle := c.item.ticket
		overlap = slices.ContainsFunc(c.changes, func(change *topicChange) bool {
			return change.verb == listenerwire.CatchupVerbUnfollow && change.handleTicket == handle
		})
	}
	if !overlap && (!c.idle() || len(c.notices) > 0) {
		return
	}
	g := Gap{Kind: GapContextUnknown, Context: c.id, RecordKey: ch.key, MailboxStreamID: c.pos.MailboxStreamID}
	if r := ch.binding.Retirement; ch.binding.Reason == native.ContextChallengeRetired && r != nil {
		g.Kind, g.RetirementSeq, g.RetirementStream = GapContextRetired, r.Seq, r.Stream
	}
	if overlap {
		g.ReloadableIssueState = m.reloadHints(c, &g)
		m.hostCall(func(t uint64) Effect { return ReportGap{Context: c.id, Ticket: t, Gap: g} }, func(t uint64) {
			ch.report = &item{ticket: t, gap: &g}
			ch.overlap, c.overlap = true, ch.report
		})
	} else {
		m.reportGap(c, g, nil)
		ch.report = c.item
	}
}

// questionAnswered takes the host's answer to the question over a missing head: new, which the
// context keeps for the run (answeredNew), sends the registration that acknowledges the binding,
// with no report; known reports the challenge; an error, which a question with no answer is too,
// leaves the context in its challenge, taking neither answer, and asks again after Periods.Retry.
func (m *Machine) questionAnswered(c *contextState, now time.Time, ans ContextIsNewAnswer) {
	if c.question == ans.Ticket {
		c.question = 0
	}
	ch := c.challenge
	if ch == nil || ch.asking == 0 || ch.asking != ans.Ticket {
		m.count(c, CountStaleAnswer, "question")
		return
	}
	ch.asking = 0
	switch {
	case ans.Err != nil:
		ch.askHold = true
		m.arm(c, TimerQuestion, now.Add(m.periods.Retry))
	case ans.New:
		c.answeredNew = true
		m.acknowledge(c, now)
	default:
		ch.missing = false
	}
}

// challengeReported takes the host's applied or already_applied for the challenge's report, which
// hostAnswer took off the context's item: wait and error leave it the item, given again later.
func (m *Machine) challengeReported(c *contextState, now time.Time) {
	ch := c.challenge
	if ch == nil || ch.report == nil || ch.overlap || c.item == ch.report {
		return
	}
	ch.report = nil
	m.acknowledge(c, now)
}

// acknowledge sends the registration that acknowledges the challenge's binding, under a new change
// id that each of its retries keeps.
func (m *Machine) acknowledge(c *contextState, now time.Time) {
	c.challenge.acked = true
	m.endRegistration(c)
	m.register(c, now)
}

// endRegistration ends the registration in progress, unless it failed for good: a registration
// that acknowledges another binding, or none, is no longer the one the context sends. Its attempt
// in flight goes with it (DropChange).
func (m *Machine) endRegistration(c *contextState) {
	g := c.reg
	if g == nil || g.failed != nil {
		return
	}
	m.disarm(c, TimerRegistration)
	if g.pending {
		m.dropChange(c, listenerwire.CatchupVerbRegister, g.id)
	}
	c.reg = nil
}

// holdPairMarker holds e, a marker the context handles, where it is a registration marker of the
// context's own mailbox under the identity the position is bound to that names another pair than
// the position, and says whether it did. A registration's pair can change after its commit, and
// only catch-up says which pair the registration in force resolves to, never a marker: the tail
// check that recover sends decides (pairAnswered), and the context handles nothing until then.
func (m *Machine) holdPairMarker(c *contextState, e *entry) bool {
	f := &e.frame
	src := f.Item.MarkerSource
	if e.pairChecked || !c.registered || f.Item.Marker != native.MarkerRegistration || src == nil || f.Subject != c.mailbox || f.MailboxStreamID != c.pos.MailboxStreamID {
		return false
	}
	stream, err := native.RegistrationStream(src.StreamID)
	if err != nil || (src.Seq == c.pos.RegistrationSeq && stream == c.pos.RegistrationStream) {
		return false
	}
	c.pairMarker = e
	return true
}

// pairAnswered takes the registered answer of the tail check a held registration marker waits
// for. The registration in force at the position's pair makes the marker one of an earlier
// registration, which passes as any marker does and changes no position. Another pair is the
// registration in force's from now on (takePair), with the identity its triple was captured under,
// written before the marker is handled: the merged view is read again from read_seq 0, and the
// marker comes again in that read, where it activates the context when it is stored above the
// mailbox_seq kept and above the restore boundary the context holds, and at or below that boundary
// shows that the restore kept the new pair's marker (activation).
func (m *Machine) pairAnswered(c *contextState, reg listenerwire.CatchupTailRegistration) {
	e := c.pairMarker
	c.pairMarker = nil
	if reg.Seq == c.pos.RegistrationSeq && reg.Stream == c.pos.RegistrationStream {
		e.pairChecked = true
		c.buf = slices.Insert(c.buf, 0, e)
		c.frames++
		c.bytes += e.size
		return
	}
	m.takePair(c, reg.ContextRetirementPair, reg.Watermark.MailboxStreamID, reg.Watermark.MailboxStreamID, reg.AccountedSeq, reg.AccountedAt)
	m.endRead(c)
}

func (m *Machine) requestFailed(c *contextState, now time.Time, verb listenerwire.CatchupVerb, id string) {
	retryAt := now.Add(m.periods.Retry)
	switch verb {
	case listenerwire.CatchupVerbTail:
		if t := c.tail; t != nil && t.pending && t.id == id {
			t.pending = false
			m.arm(c, TimerTail, retryAt)
			return
		}
	case listenerwire.CatchupVerbCatchup:
		if a := c.attempt; a != nil && !a.closed && a.id == id {
			m.closeAttempt(c)
			c.readHold = true
			m.arm(c, TimerCatchup, retryAt)
			return
		}
		if mb := c.roleReadOf(id); mb != nil {
			m.roleReadFailed(c, mb, retryAt)
			return
		}
	case listenerwire.CatchupVerbInherited:
		if m.inheritedFailed(c, id, retryAt) {
			return
		}
	case listenerwire.CatchupVerbRegister:
		if g := c.reg; g != nil && g.pending && g.id == id {
			g.pending = false
			m.arm(c, TimerRegistration, retryAt)
			return
		}
	case listenerwire.CatchupVerbDeadLetter:
		if m.deadLetterFailed(c, id, retryAt) {
			return
		}
	case listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow:
		if len(c.changes) > 0 {
			if ch := c.changes[0]; ch.id != "" && ch.id == id && ch.verb == verb {
				ch.id, ch.hold = "", true
				m.arm(c, TimerChange, retryAt)
				return
			}
		}
	case listenerwire.CatchupVerbRetire:
		if rt := c.retiring; rt != nil && rt.id != "" && rt.id == id {
			rt.id, rt.hold = "", true
			m.arm(c, TimerRetirement, retryAt)
			return
		}
	}
	m.count(c, CountStaleAnswer, string(verb))
}

// retryable says a refusal asks for the same request again after its interval.
func retryable(code listenerwire.CatchupRefusalCode) bool {
	switch code {
	case listenerwire.CatchupRefusalUnavailable, listenerwire.CatchupRefusalTransferPending:
		return true
	}
	return false
}

// refusalWait is the wait before a request the service refused with ref goes again: the interval
// a retry refusal asks for (retryAfter), and Periods.Heartbeat after any other refusal or an answer
// with no result, which it counts.
func (m *Machine) refusalWait(c *contextState, ref *listenerwire.CatchupRefusal) time.Duration {
	if ref != nil && retryable(ref.Code) {
		return m.retryAfter(ref)
	}
	m.count(c, CountRefusal, refusalCode(ref))
	return m.periods.Heartbeat
}

func refusalCode(ref *listenerwire.CatchupRefusal) string {
	if ref == nil {
		return "no result"
	}
	return string(ref.Code)
}
