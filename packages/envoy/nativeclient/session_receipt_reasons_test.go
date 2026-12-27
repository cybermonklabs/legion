package nativeclient_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The receipt-reason rig is the session rig's context holding role triage at (1, 7) in two
// projects, mailbox A of INFRA and mailbox B of OPS, each from handled position 10 and each storing
// two copies, 11 and 12. The test plays the role service: it serves each ordered role read from the
// copies it stores, with catch-up frames on the reading context's live subject, pushes a live role
// frame where a case needs one, and answers each receipt the session publishes on that receipt's
// reply subject, so every answer reaches the machine through Session.reply.

const (
	reasonsRole = "triage"
	projectA    = "INFRA"
	projectB    = "OPS"
)

// storedRoleCopy is one copy the role service stores on a role mailbox: its project, its sequence
// and stored predecessor, its stored time and its body.
type storedRoleCopy struct {
	project   string
	seq, pred uint64
	at        time.Time
	body      []byte
}

// roleCopyAt is the copy at seq whose predecessor is seq-1, stored at storedAt(seq), whose body is
// an envelope.
func roleCopyAt(t *testing.T, seq uint64) storedRoleCopy {
	t.Helper()
	return storedRoleCopy{seq: seq, pred: seq - 1, at: storedAt(seq), body: envelopeBody(t, seq)}
}

// refusedCopy is c with a body that is no envelope, which the library refuses permanently.
func refusedCopy(c storedRoleCopy) storedRoleCopy {
	c.body = []byte("not json")
	return c
}

// envelopeRefusalOf is the refusal a refusal receipt of c carries: envelope_refused, with the
// envelope decoder's error for c's body as its detail.
func envelopeRefusalOf(t *testing.T, c storedRoleCopy) *native.RoleReceiptRefusal {
	t.Helper()
	_, err := listenerwire.DecodeEnvelope(c.body)
	if err == nil {
		t.Fatalf("copy %d's body %q decodes as an envelope", c.seq, c.body)
	}
	return &native.RoleReceiptRefusal{Reason: nativeclient.CountEnvelopeRefused, Detail: err.Error()}
}

// hourOld is c stored one hour before the rig's start.
func hourOld(c storedRoleCopy) storedRoleCopy {
	c.at = t0.Add(-time.Hour)
	return c
}

type reasonsRig struct {
	*sessionRig
	// stored is each mailbox's copies, by project, in stored order.
	stored map[string][]storedRoleCopy
}

// startReasonsRig starts the rig with a as mailbox A's copies and copies 11 and 12 in mailbox B,
// answers the context's tail and its own read, and serves mailbox A's first role read. Mailbox B's
// first read waits for its page, so a case decides when B's copies come (drainB).
func startReasonsRig(t *testing.T, a ...storedRoleCopy) *reasonsRig {
	t.Helper()
	return startReasonsRigWith(t, nil, a...)
}

// startReasonsRigWith is startReasonsRig with configure's changes to the session's config.
func startReasonsRigWith(t *testing.T, configure func(*nativeclient.SessionConfig), a ...storedRoleCopy) *reasonsRig {
	t.Helper()
	r := &reasonsRig{stored: map[string][]storedRoleCopy{}}
	for _, c := range a {
		c.project = projectA
		r.stored[projectA] = append(r.stored[projectA], c)
	}
	for _, seq := range []uint64{11, 12} {
		c := roleCopyAt(t, seq)
		c.project = projectB
		r.stored[projectB] = append(r.stored[projectB], c)
	}
	r.sessionRig = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{heldTriage(map[string]uint64{projectA: 10, projectB: 10})}
		if configure != nil {
			configure(cfg)
		}
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 2)
	r.read(r.requestOf(listenerwire.CatchupVerbCatchup, 1), 2)
	r.serve(r.roleReadFor(r.ctx, projectA, 1))
	return r
}

// roleSubjectOf is project's mailbox of role triage.
func roleSubjectOf(t testing.TB, project string) string {
	t.Helper()
	subject, err := native.RoleMailboxSubject(project, reasonsRole)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// triageClaim is triageClaimAt at the rig's epoch 7.
func triageClaim(positions map[string]uint64) []byte { return triageClaimAt(7, positions) }

// triageClaimAt is the canonical claim answer of role triage held by the rig's session at (1,
// epoch), each project at its handled position and expiry floor.
func triageClaimAt(epoch uint64, positions map[string]uint64) []byte {
	projects := ""
	for _, project := range slices.Sorted(maps.Keys(positions)) {
		if projects != "" {
			projects += ","
		}
		projects += fmt.Sprintf(`%q:{"handled_position":%d,"expiry_floor":%d}`, project, positions[project], positions[project])
	}
	return []byte(fmt.Sprintf(`{"protocol":1,"holder":{"session":%q,"client_instance_id":"instance-1"},"holder_generation":1,"holder_epoch":%d,"projects":{%s}}`, session, epoch, projects))
}

// sessionLiveOf is the rig session's live subject of context cid.
func sessionLiveOf(t testing.TB, cid string) string {
	t.Helper()
	subject, err := native.SessionLiveSubject(session, cid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// roleFrame is the frame of copy c: a catch-up frame of request id, chained to last, or, with id
// "", a live role frame at the rig's epoch pair; each goes on context cid's live subject.
func (r *reasonsRig) roleFrame(cid string, c storedRoleCopy, id string, last uint64) *nats.Msg {
	r.t.Helper()
	subject := roleSubjectOf(r.t, c.project)
	stored, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   "notifications.role." + c.project + "." + reasonsRole,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("role-publication-%s-%d", c.project, c.seq)),
		OriginProject:   c.project,
		MailboxSubject:  subject,
		MailboxStreamID: streamA,
		Predecessor:     c.pred,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	in := native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: subject, Sequence: c.seq, StoredAt: c.at, Headers: stored.Map()},
		ReadStreamID: streamA,
		RequestID:    id,
		LastSequence: last,
	}
	if id == "" {
		in.Kind, in.Holder, in.HolderGeneration, in.HolderEpoch = native.FrameKindRole, session, 1, 7
	}
	h, err := native.BuildServiceFrame(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return &nats.Msg{Subject: sessionLiveOf(r.t, cid), Header: nats.Header(h.Map()), Data: c.body}
}

// put puts msg on link l, as the server delivers it.
func (r *reasonsRig) put(l *fakeLink, msg *nats.Msg) {
	r.t.Helper()
	select {
	case l.in <- msg:
	default:
		r.t.Fatal("the fake connection's buffer is full")
	}
}

// linkOf is context cid's newest connection.
func (r *reasonsRig) linkOf(cid string) *fakeLink {
	r.t.Helper()
	links := r.links.all()
	for i := len(links) - 1; i >= 0; i-- {
		if links[i].cid == cid {
			return links[i]
		}
	}
	r.t.Fatalf("the session dialled no connection for context %s", cid)
	return nil
}

// push stores c in project's mailbox and puts its live role frame on context cid's connection.
func (r *reasonsRig) push(cid, project string, c storedRoleCopy) {
	r.t.Helper()
	c.project = project
	r.stored[project] = append(r.stored[project], c)
	r.put(r.linkOf(cid), r.roleFrame(cid, c, "", 0))
}

// roleReadFor waits for the nth (from 1) ordered role read context cid publishes of project's
// mailbox.
func (r *reasonsRig) roleReadFor(cid, project string, nth int) sessionRoleRead {
	r.t.Helper()
	subject, err := native.RoleCatchupSubject(session, cid)
	if err != nil {
		r.t.Fatal(err)
	}
	return awaitRecorded(r.t, fmt.Sprintf("role read %d of %s from context %s", nth, project, cid), r.published, func(all []published) (sessionRoleRead, bool) {
		n := 0
		for _, p := range all {
			if p.msg.Subject != subject {
				continue
			}
			req, err := native.DecodeRoleCatchupRequest(p.msg.Data)
			if err != nil || req.Project != project {
				continue
			}
			if n++; n == nth {
				return sessionRoleRead{p: p, req: req}, true
			}
		}
		return sessionRoleRead{}, false
	})
}

// serve answers role read read as the role service does: a catch-up frame of each copy it stores
// above the requested position, chained, up to the request's frame bound, then its answer.
func (r *reasonsRig) serve(read sessionRoleRead) {
	r.t.Helper()
	last := read.req.Position
	sent := 0
	for _, c := range r.stored[read.req.Project] {
		if c.seq <= read.req.Position {
			continue
		}
		if sent == read.req.MaxFrames {
			break
		}
		r.put(read.p.link, r.roleFrame(read.p.link.cid, c, read.req.Request, last))
		last = c.seq
		sent++
	}
	r.answerRoleRead(read.p, native.RoleCatchupAnswer{Request: read.req.Request, MailboxStreamID: streamA, Frames: sent, LastSeq: last}, read.req)
}

// sentReceipt is a role receipt the session published, and its request as it decodes.
type sentReceipt struct {
	p   published
	req native.RoleReceiptRequest
}

// receiptsOf is every receipt context cid published for copy seq of project's mailbox, in order.
func (r *reasonsRig) receiptsOf(all []published, cid, project string, seq uint64) []sentReceipt {
	r.t.Helper()
	subject, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, session, cid)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []sentReceipt
	for _, p := range all {
		if p.msg.Subject != subject {
			continue
		}
		req, err := native.DecodeRoleReceiptRequest(p.msg.Data)
		if err != nil {
			r.t.Fatalf("a receipt the session published does not decode: %v", err)
		}
		if req.Project == project && req.ReceiptSeq == seq {
			out = append(out, sentReceipt{p: p, req: req})
		}
	}
	return out
}

// receiptFor waits for the nth (from 1) receipt context cid publishes for copy seq of project's
// mailbox.
func (r *reasonsRig) receiptFor(cid, project string, seq uint64, nth int) sentReceipt {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("receipt %d of %s %d from context %s", nth, project, seq, cid), r.published, func(all []published) (sentReceipt, bool) {
		if sent := r.receiptsOf(all, cid, project, seq); len(sent) >= nth {
			return sent[nth-1], true
		}
		return sentReceipt{}, false
	})
}

// receiptsFor is how many receipts context cid published so far for copy seq of project's mailbox.
func (r *reasonsRig) receiptsFor(cid, project string, seq uint64) int {
	r.t.Helper()
	return len(r.receiptsOf(r.published.all(), cid, project, seq))
}

// answerText puts the role service's answer text on receipt s's reply subject.
func (r *reasonsRig) answerText(s sentReceipt, text string) {
	r.t.Helper()
	r.put(s.p.link, &nats.Msg{Subject: s.p.msg.Reply, Data: []byte(text)})
}

// hostCopy waits until the host was given copy seq of project's mailbox.
func (r *reasonsRig) hostCopy(project string, seq uint64) {
	r.t.Helper()
	subject := roleSubjectOf(r.t, project)
	awaitRecorded(r.t, fmt.Sprintf("the host to be given %s copy %d", project, seq), r.host.calls, func(all []hostCall) (struct{}, bool) {
		return struct{}{}, slices.ContainsFunc(all, func(c hostCall) bool {
			return c.copy != nil && c.copy.MailboxSubject == subject && c.copy.MailboxSeq == seq
		})
	})
}

// hostSeqs is each copy of project's mailbox the host was given so far, in order.
func (r *reasonsRig) hostSeqs(project string) []uint64 {
	r.t.Helper()
	subject := roleSubjectOf(r.t, project)
	var seqs []uint64
	for _, c := range r.host.calls.all() {
		if c.copy != nil && c.copy.MailboxSubject == subject {
			seqs = append(seqs, c.copy.MailboxSeq)
		}
	}
	return seqs
}

// settle returns once the session has taken every input posted before it.
func (r *reasonsRig) settle() {
	r.t.Helper()
	if _, err := r.s.View(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("the session's view: %v", err)
	}
}

// roleView is context cid's view of project's mailbox.
func (r *reasonsRig) roleView(cid, project string) nativeclient.RoleView {
	r.t.Helper()
	v, held, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, cid, project, reasonsRole)
	if err != nil || !held {
		r.t.Fatalf("context %s's view of role mailbox %s: held %t, %v", cid, project, held, err)
	}
	return v
}

// waitView waits until context cid's view of project's mailbox holds, and returns it.
func (r *reasonsRig) waitView(cid, project, what string, holds func(nativeclient.RoleView) bool) nativeclient.RoleView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.RoleView, bool) {
		v, held, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, cid, project, reasonsRole)
		return v, err == nil && held && holds(v)
	})
}

// drainB serves mailbox B's first page, lets B's copies 11 and 12 reach the host and B's receipts
// succeed, and serves B's next page, which brings no frame.
func (r *reasonsRig) drainB() {
	r.t.Helper()
	r.serve(r.roleReadFor(r.ctx, projectB, 1))
	for _, seq := range []uint64{11, 12} {
		r.hostCopy(projectB, seq)
		r.answerText(r.receiptFor(r.ctx, projectB, seq, 1), success(seq, seq))
	}
	r.serve(r.roleReadFor(r.ctx, projectB, 2))
	r.waitView(r.ctx, projectB, "mailbox B's receipts to succeed and its read to end", func(v nativeclient.RoleView) bool {
		return v.Committed == 12 && v.Pending == 0 && len(v.Queued) == 0 && !v.Reading
	})
}

// claimedDetail is the detail of the input_claimed count of receipt seq of project's mailbox whose
// copy is age old.
func claimedDetail(t testing.TB, project string, seq uint64, age time.Duration) string {
	t.Helper()
	return fmt.Sprintf("%s %d age %s", roleSubjectOf(t, project), seq, age)
}

// claimEachSend answers each send of mailbox A's receipt first with input_claimed, while it moves
// the clock through five retry periods and then past Periods.RoleAnswer, and calls each with how
// many sends it answered after each answer. Each answer must give one input_claimed count whose
// detail states the copy's age from at, the copy's stored time; the next send must go only once
// Periods.Retry has passed since the answer, as the same request. It returns how many sends it
// answered, the last of which waits for its retry period.
func (r *reasonsRig) claimEachSend(first sentReceipt, at time.Time, each func(n int)) int {
	r.t.Helper()
	seq := first.req.ReceiptSeq
	s := first
	steps := []time.Duration{sessionPeriods.Retry, sessionPeriods.Retry, sessionPeriods.Retry, sessionPeriods.Retry, sessionPeriods.Retry, sessionPeriods.RoleAnswer}
	n := 0
	for i := 0; ; i++ {
		n++
		r.answerText(s, refused(seq, native.ReceiptRefusalInputClaimed))
		now := r.clock.Now()
		if c, want := r.countOf(nativeclient.CountInputClaimed, n), claimedDetail(r.t, projectA, seq, now.Sub(at)); c.Detail != want {
			r.t.Fatalf("input_claimed count %d names %q, want %q: the copy's age from its stored time", n, c.Detail, want)
		}
		r.clock.AwaitArmedAt(r.t, fmt.Sprintf("receipt %d's send after answer %d's retry period", seq, n), now.Add(sessionPeriods.Retry))
		if got := r.receiptsFor(r.ctx, projectA, seq); got != n {
			r.t.Fatalf("receipt %d went %d times after %d answers, before the retry period passed", seq, got, n)
		}
		if each != nil {
			each(n)
		}
		if i == len(steps) {
			return n
		}
		r.clock.Advance(steps[i])
		s = r.receiptFor(r.ctx, projectA, seq, n+1)
		if !s.req.Equal(first.req) {
			r.t.Fatalf("send %d of receipt %d is %+v, want the same request %+v", n+1, seq, s.req, first.req)
		}
	}
}

// claimFirst answers mailbox A's first send of receipt seq input_claimed, waits for its count and
// for its retry to be armed, and returns that send.
func (r *reasonsRig) claimFirst(seq uint64) sentReceipt {
	r.t.Helper()
	first := r.receiptFor(r.ctx, projectA, seq, 1)
	r.answerText(first, refused(seq, native.ReceiptRefusalInputClaimed))
	r.countOf(nativeclient.CountInputClaimed, 1)
	r.clock.AwaitArmedAt(r.t, fmt.Sprintf("receipt %d's send after its retry period", seq), r.clock.Now().Add(sessionPeriods.Retry))
	return first
}

// stopOld moves the session to the context of scope-n, which stops the rig's context, and returns
// the new context, whose requests wait for their answers.
func (r *reasonsRig) stopOld() string {
	r.t.Helper()
	n, err := r.s.ChangeScope(testwait.Context(r.t), native.TokenAnswer{Scope: "scope-n", Projects: []string{projectA, projectB}}, []string{originTopic})
	if err != nil {
		r.t.Fatalf("ChangeScope: %v", err)
	}
	return n
}

// startNew has new context n hold role triage as claim answer grant names it, and answers its tail
// and its registration.
func (r *reasonsRig) startNew(n string, grant []byte) {
	r.t.Helper()
	if err := r.s.HoldRole(testwait.Context(r.t), n, reasonsRole, grant); err != nil {
		r.t.Fatalf("HoldRole in the new context: %v", err)
	}
	r.answerTail(r.publishedOn(verbSubject(r.t, listenerwire.CatchupVerbTail, n), 1), 2)
	reg := r.publishedOn(verbSubject(r.t, listenerwire.CatchupVerbRegister, n), 1)
	answerOn(r.sessionRig, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
}

// changeScope moves the session to a new context that holds role triage at (1, 7) with mailbox A at
// 10 and mailbox B at 12 (stopOld, startNew), and returns that context.
func (r *reasonsRig) changeScope() string {
	r.t.Helper()
	n := r.stopOld()
	r.startNew(n, triageClaim(map[string]uint64{projectA: 10, projectB: 12}))
	return n
}

// redial moves the clock wait, the session's reconnect period, past the loss of context cid's
// connection, with the clock where it stood at the loss, and returns the tail request of the
// connection the session dials then, once the session has taken that connection's subscription.
func (r *reasonsRig) redial(cid string, wait time.Duration) published {
	r.t.Helper()
	dialled := len(r.links.all())
	r.clock.AwaitArmedAt(r.t, "the reconnect of context "+cid, r.clock.Now().Add(wait))
	r.clock.Advance(wait)
	subject := verbSubject(r.t, listenerwire.CatchupVerbTail, cid)
	tail := awaitRecorded(r.t, "the tail request on context "+cid+"'s next connection", r.published, func(all []published) (published, bool) {
		links := r.links.all()
		for _, p := range all {
			if p.msg.Subject == subject && slices.Contains(links[dialled:], p.link) {
				return p, true
			}
		}
		return published{}, false
	})
	r.settle()
	return tail
}

// leaseReadsBy is how many lease reads context cid published so far.
func (r *reasonsRig) leaseReadsBy(cid string) int {
	r.t.Helper()
	subject, err := native.RoleSessionSubject(native.RoleSessionVerbRead, session, cid)
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == subject {
			n++
		}
	}
	return n
}

// passesTheRefusedCopy refuses mailbox A's first copy and has its refusal receipt refused for
// reason, which ends no hold.
func passesTheRefusedCopy(t *testing.T, reason string) {
	t.Helper()
	r := startReasonsRig(t, refusedCopy(roleCopyAt(t, 11)), roleCopyAt(t, 12))
	r.drainB()
	s := r.receiptFor(r.ctx, projectA, 11, 1)
	if s.req.Refusal == nil || s.req.Refusal.Reason != nativeclient.CountEnvelopeRefused {
		t.Fatalf("receipt %+v (refusal %+v), want copy 11's refusal receipt", s.req, s.req.Refusal)
	}
	r.answerText(s, refused(11, reason))
	if c, want := r.countOf(reason, 1), fmt.Sprintf("%s %d", roleSubjectOf(t, projectA), 11); c.Detail != want {
		t.Fatalf("the %s count names %q, want %q", reason, c.Detail, want)
	}
	r.hostCopy(projectA, 12)
	r.answerText(r.receiptFor(r.ctx, projectA, 12, 1), success(12, 12))
	v := r.waitView(r.ctx, projectA, "copy 12's receipt to succeed", func(v nativeclient.RoleView) bool { return v.Committed == 12 && v.Pending == 0 })
	if v.Ended || r.countsOf(nativeclient.CountRoleEnded) != 0 {
		t.Fatalf("role view %+v after a %s refusal, want the hold kept", v, reason)
	}
	r.clock.Advance(sessionPeriods.RoleAnswer + sessionPeriods.Retry)
	r.settle()
	if got := r.receiptsFor(r.ctx, projectA, 11); got != 1 {
		t.Fatalf("copy 11's refusal receipt went %d times, want once: a %s refusal sends it no more", got, reason)
	}
	if got := r.hostSeqs(projectA); !slices.Equal(got, []uint64{12}) {
		t.Fatalf("the host was given mailbox A's copies %v, want copy 12 alone: the refused copy passes with no host call", got)
	}
	if n := r.countsOf(reason); n != 1 {
		t.Fatalf("%d %s counts, want one", n, reason)
	}
}

// Mailbox A's first copy is refused (its body is no envelope) and its refusal receipt is answered
// not_owed. The library passes that copy with no host call and sends no further receipt for it,
// counts it with its reason, keeps its hold, gives A's second copy to the host and sends that
// receipt, which succeeds. Catches: a library that ends its hold on not_owed, keeps the refused copy
// as A's item, so A's second copy never reaches the host, or sends the refused receipt again.
func TestARefusalReceiptAnsweredNotOwedPassesItsCopyAndKeepsTheHold(t *testing.T) {
	t.Parallel()
	passesTheRefusedCopy(t, native.ReceiptRefusalNotOwed)
}

// A refusal receipt refused for expired, a reason the library does not know, passes its copy as
// not_owed does. Catches: a library that ends its hold on a word it does not know, or keeps the
// refused copy as A's item.
func TestARefusalReceiptRefusedForAnUnknownWordPassesItsCopyAndKeepsTheHold(t *testing.T) {
	t.Parallel()
	passesTheRefusedCopy(t, "expired")
}

// Mailbox A's first copy is handled and its receipt is answered not_owed. The library sends that
// receipt no more, keeps its hold and sends the second copy's receipt. Catches: a library that sends
// a receipt answered not_owed again, holds the receipts behind it, or ends its hold.
func TestAHandledReceiptAnsweredNotOwedGoesNoMore(t *testing.T) {
	t.Parallel()
	r := startReasonsRig(t, roleCopyAt(t, 11), roleCopyAt(t, 12))
	r.drainB()
	r.hostCopy(projectA, 11)
	r.hostCopy(projectA, 12)
	r.answerText(r.receiptFor(r.ctx, projectA, 11, 1), refused(11, native.ReceiptRefusalNotOwed))
	if c, want := r.countOf(nativeclient.CountNotOwed, 1), fmt.Sprintf("%s %d", roleSubjectOf(t, projectA), 11); c.Detail != want {
		t.Fatalf("the not_owed count names %q, want %q", c.Detail, want)
	}
	r.answerText(r.receiptFor(r.ctx, projectA, 12, 1), success(12, 12))
	v := r.waitView(r.ctx, projectA, "copy 12's receipt to succeed", func(v nativeclient.RoleView) bool { return v.Committed == 12 && v.Pending == 0 })
	if v.Ended || r.countsOf(nativeclient.CountRoleEnded) != 0 {
		t.Fatalf("role view %+v after a not_owed refusal, want the hold kept", v)
	}
	r.clock.Advance(sessionPeriods.RoleAnswer + sessionPeriods.Retry)
	r.settle()
	if got := r.receiptsFor(r.ctx, projectA, 11); got != 1 {
		t.Fatalf("copy 11's receipt went %d times, want once: a not_owed refusal sends it no more", got)
	}
}

// Mailbox A's first copy, stored one hour before the rig's start, is refused, and its refusal
// receipt is answered input_claimed on each send while the test moves the clock through five retry
// periods and then past Periods.RoleAnswer. The library keeps its hold, sends the same refusal again
// after each retry period, never passes the copy or gives A's second copy to the host, and gives
// one input_claimed count for each answer, whose age, measured from the copy's stored time, grows
// with the clock. Mailbox B goes on meanwhile: its first page, held until A's first answer is
// counted and its retry armed, brings copies 11 and 12, and its live copy 13 comes in the second
// retry period; each reaches the host and each receipt succeeds while A's refusal receipt is
// pending. Catches: a library that ends its hold on input_claimed, passes the copy at a retry period
// or once Periods.RoleAnswer has passed, counts the copy once, measures its age from its first
// refusal, or stops the role's other mailboxes while one mailbox's input is claimed.
func TestARefusalReceiptAnsweredInputClaimedStaysPendingAndHoldsItsMailbox(t *testing.T) {
	t.Parallel()
	r := startReasonsRig(t, hourOld(refusedCopy(roleCopyAt(t, 11))), roleCopyAt(t, 12))
	first := r.receiptFor(r.ctx, projectA, 11, 1)
	if first.req.Refusal == nil {
		t.Fatalf("receipt %+v, want copy 11's refusal receipt", first.req)
	}
	n := r.claimEachSend(first, t0.Add(-time.Hour), func(n int) {
		switch n {
		case 1:
			r.drainB()
		case 2:
			r.push(r.ctx, projectB, roleCopyAt(t, 13))
			r.hostCopy(projectB, 13)
			r.answerText(r.receiptFor(r.ctx, projectB, 13, 1), success(13, 13))
			r.waitView(r.ctx, projectB, "mailbox B's receipt 13 to succeed", func(v nativeclient.RoleView) bool { return v.Committed == 13 && v.Pending == 0 })
		}
		if v := r.roleView(r.ctx, projectA); v.Ended || v.Pending != 11 || v.Passed != 10 || v.Committed != 10 {
			t.Fatalf("role view %+v, want the hold kept with the refusal receipt of 11 pending and nothing passed", v)
		}
	})
	r.clock.Advance(sessionPeriods.Retry)
	r.receiptFor(r.ctx, projectA, 11, n+1)
	if v := r.roleView(r.ctx, projectA); v.Ended || v.Pending != 11 || v.Passed != 10 {
		t.Fatalf("role view %+v, want the refusal receipt of 11 still pending and nothing passed", v)
	}
	if got := r.hostSeqs(projectA); len(got) != 0 {
		t.Fatalf("the host was given mailbox A's copies %v, want none while copy 11's input is claimed", got)
	}
	if got := r.countsOf(nativeclient.CountInputClaimed); got != n {
		t.Fatalf("%d input_claimed counts after %d answers, want one for each", got, n)
	}
	if v := r.roleView(r.ctx, projectB); v.Ended || v.Committed != 13 || !slices.Equal(r.hostSeqs(projectB), []uint64{11, 12, 13}) {
		t.Fatalf("mailbox B's view %+v with host copies %v, want B's copies 11, 12 and 13 handled and committed", v, r.hostSeqs(projectB))
	}
}

// endsTheHold has mailbox A's first copy handled and its receipt refused for reason, while mailbox
// B's copies are with the host or owe their receipts.
func endsTheHold(t *testing.T, reason string) {
	t.Helper()
	r := startReasonsRig(t, roleCopyAt(t, 11), roleCopyAt(t, 12))
	r.serve(r.roleReadFor(r.ctx, projectB, 1))
	r.hostCopy(projectA, 11)
	r.answerText(r.receiptFor(r.ctx, projectA, 11, 1), refused(11, reason))
	if c := r.countOf(nativeclient.CountRoleEnded, 1); c.Detail != reason {
		t.Fatalf("count %+v, want the hold ended for %s", c, reason)
	}
	for _, project := range []string{projectA, projectB} {
		if v := r.roleView(r.ctx, project); !v.Ended || v.Pending != 0 || len(v.Queued) != 0 {
			t.Fatalf("mailbox %s's view %+v, want the role's hold ended with no receipt", project, v)
		}
	}
}

// A role receipt refused other_holder ends the library's hold of the role. Catches: a library that
// keeps its hold on other_holder.
func TestARoleReceiptRefusedOtherHolderEndsTheHold(t *testing.T) {
	t.Parallel()
	endsTheHold(t, native.ReceiptRefusalOtherHolder)
}

// A role receipt refused other_pair ends the library's hold of the role. Catches: a library that
// keeps its hold on other_pair.
func TestARoleReceiptRefusedOtherPairEndsTheHold(t *testing.T) {
	t.Parallel()
	endsTheHold(t, native.ReceiptRefusalOtherPair)
}

// A receipt answered input_claimed, a refused copy's refusal receipt or a handled copy's receipt,
// counts as refused at a scope change that moves mailbox A to a new context, whether the answer
// came before the change or comes after it, to a send of the receipt still in flight at the
// change. Mailbox B's first page waits until A's first answer is counted and its retry armed, and
// B's copies reach the host and their receipts succeed before the change. The old context sends
// that receipt no more, hands A over and retires, and the new context's read meets the copy again:
// it sends the same refusal receipt, or gives the handled copy to the host again and sends its
// receipt. Catches: a library that keeps the receipt owed in a context the change stops, at the
// change or at an answer after it, so the old context never hands A over and never retires, that
// counts only a refusal receipt as refused at the change, or that stops mailbox B while A's input
// is claimed.
func TestAnInputClaimedRefusalReceiptCountsAsRefusedAtAScopeChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		handled, after bool
	}{
		{"a refused copy answered before the change", false, false},
		{"a refused copy answered after the change", false, true},
		{"a handled copy answered before the change", true, false},
		{"a handled copy answered after the change", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copy11 := hourOld(refusedCopy(roleCopyAt(t, 11)))
			a := []storedRoleCopy{copy11, roleCopyAt(t, 12)}
			want := native.RoleReceiptRequest{Role: reasonsRole, Project: projectA, ReceiptSeq: 11, HolderGeneration: 1, HolderEpoch: 7, Refusal: envelopeRefusalOf(t, copy11)}
			var given []uint64
			if tc.handled {
				a, want.Refusal, given = []storedRoleCopy{hourOld(roleCopyAt(t, 11))}, nil, []uint64{11, 11}
			}
			r := startReasonsRig(t, a...)
			r.claimFirst(11)
			r.drainB()
			sends := 1
			if tc.after {
				r.clock.Advance(sessionPeriods.Retry)
				sends = 2
			}
			sent := r.receiptFor(r.ctx, projectA, 11, sends)
			old := r.link()
			n := r.changeScope()
			if tc.after {
				r.answerText(sent, refused(11, native.ReceiptRefusalInputClaimed))
				r.countOf(nativeclient.CountInputClaimed, 2)
			}
			for range 3 {
				r.clock.Advance(sessionPeriods.Retry)
			}
			r.settle()
			if got := r.receiptsFor(r.ctx, projectA, 11); got != sends {
				t.Fatalf("the old context sent copy 11's receipt %d times, want %d: an input_claimed answer in a context the scope change stops ends it", got, sends)
			}
			retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
			answerOn(r.sessionRig, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
			testwait.Until(t, "the old context's connection to close", func() (bool, bool) { return old.isClosed(), old.isClosed() })
			read := r.roleReadFor(n, projectA, 1)
			if read.req.Position != 10 {
				t.Fatalf("the new context reads mailbox A from %d, want 10, the claim's handled position", read.req.Position)
			}
			r.serve(read)
			if s := r.receiptFor(n, projectA, 11, 1); !s.req.Equal(want) {
				t.Fatalf("the new context's receipt %+v (refusal %+v), want %+v (refusal %+v)", s.req, s.req.Refusal, want, want.Refusal)
			}
			if got := r.hostSeqs(projectA); !slices.Equal(got, given) {
				t.Fatalf("the host was given mailbox A's copies %v, want %v", got, given)
			}
		})
	}
}

// Mailbox A's first copy, stored one hour before the rig's start, is handled, and its receipt is
// answered input_claimed on each send while the test moves the clock through five retry periods and
// then past Periods.RoleAnswer. The library keeps its hold, sends that receipt again after each
// retry period, gives one input_claimed count for each answer, whose age, measured from the copy's
// stored time, grows with the clock, gives A's second copy, which arrives after the first answer,
// to the host while the first receipt is still pending, and sends that copy's receipt only after
// the first receipt succeeds. Mailbox B's first page waits until A's first answer is counted and its
// retry armed; B's copies then reach the host and their receipts succeed while A's receipt is
// pending. Catches: a library that drops the receipt at a retry period or once Periods.RoleAnswer
// has passed, ends its hold there, counts the receipt once, measures its age from its first
// refusal, holds A's second copy back until the first receipt succeeds, or stops the role's other
// mailboxes while one mailbox's input is claimed.
func TestAHandledReceiptAnsweredInputClaimedHoldsOnlyItsMailboxsLaterReceipts(t *testing.T) {
	t.Parallel()
	r := startReasonsRig(t, hourOld(roleCopyAt(t, 11)))
	r.hostCopy(projectA, 11)
	first := r.receiptFor(r.ctx, projectA, 11, 1)
	r.serve(r.roleReadFor(r.ctx, projectA, 2))
	r.waitView(r.ctx, projectA, "mailbox A's read to end", func(v nativeclient.RoleView) bool { return !v.Reading })
	n := r.claimEachSend(first, t0.Add(-time.Hour), func(n int) {
		if n == 1 {
			r.push(r.ctx, projectA, roleCopyAt(t, 12))
			r.hostCopy(projectA, 12)
			r.drainB()
		}
		v := r.roleView(r.ctx, projectA)
		if v.Ended || v.Pending != 11 || v.Committed != 10 {
			t.Fatalf("role view %+v, want the hold kept with receipt 11 pending at position 10", v)
		}
		if got := r.receiptsFor(r.ctx, projectA, 12); got != 0 {
			t.Fatalf("copy 12's receipt went %d times while receipt 11 was pending, want none", got)
		}
	})
	if got := r.countsOf(nativeclient.CountInputClaimed); got != n {
		t.Fatalf("%d input_claimed counts after %d answers, want one for each", got, n)
	}
	r.clock.Advance(sessionPeriods.Retry)
	r.answerText(r.receiptFor(r.ctx, projectA, 11, n+1), success(11, 11))
	r.answerText(r.receiptFor(r.ctx, projectA, 12, 1), success(12, 12))
	if v := r.waitView(r.ctx, projectA, "receipt 12 to succeed", func(v nativeclient.RoleView) bool { return v.Committed == 12 && v.Pending == 0 }); v.Ended {
		t.Fatalf("role view %+v, want the hold kept", v)
	}
	if got := r.hostSeqs(projectA); !slices.Equal(got, []uint64{11, 12}) {
		t.Fatalf("the host was given mailbox A's copies %v, want 11 and 12 once each", got)
	}
	if v := r.roleView(r.ctx, projectB); v.Ended || v.Committed != 12 || !slices.Equal(r.hostSeqs(projectB), []uint64{11, 12}) {
		t.Fatalf("mailbox B's view %+v with host copies %v, want B's copies 11 and 12 handled and committed", v, r.hostSeqs(projectB))
	}
}

// A grant of role triage at the newer pair (1, 8) comes for the old context while a scope change
// runs, and that context still owes mailbox A's receipt 11 at (1, 7). HoldRole refuses it with
// ErrContextLeaving, and the old context keeps its hold and that receipt. Copy 12, stored after the
// change and pushed to the old context, reaches no host there. The same grant in the new context is
// taken: once the role service refuses the older pair's receipt, that context reads mailbox A from
// the handled position, the host gets copy 11 again and copy 12, the receipt of 11 goes at the
// newer pair, and the old context retires. Catches: a HoldRole that returns nil for the old
// context, so the host claims nothing in the new one, one that tells the refusal and takes the
// hold, which drops the receipt the old context owes, and one that keeps the mailbox from the new
// context.
func TestAGrantRefusedInTheOldContextIsReadInTheNewOne(t *testing.T) {
	t.Parallel()
	r := startReasonsRig(t, roleCopyAt(t, 11))
	r.drainB()
	r.serve(r.roleReadFor(r.ctx, projectA, 2))
	owed := r.receiptFor(r.ctx, projectA, 11, 1)
	n := r.stopOld()
	grant := triageClaimAt(8, map[string]uint64{projectA: 10, projectB: 12})
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, reasonsRole, grant); !errors.Is(err, nativeclient.ErrContextLeaving) {
		t.Fatalf("HoldRole in the old context returned %v, want ErrContextLeaving", err)
	}
	if v := r.roleView(r.ctx, projectA); v.Ended || v.HolderEpoch != 7 || v.Pending != 11 {
		t.Fatalf("the old context's role view %+v after the refused grant, want its hold at (1, 7) with receipt 11 pending", v)
	}
	r.push(r.ctx, projectA, roleCopyAt(t, 12))
	r.startNew(n, grant)
	r.answerText(owed, refused(11, native.ReceiptRefusalOtherPair))
	read := r.roleReadFor(n, projectA, 1)
	if read.req.Position != 10 {
		t.Fatalf("the new context reads mailbox A from %d, want 10, the grant's handled position", read.req.Position)
	}
	if got := r.hostSeqs(projectA); !slices.Equal(got, []uint64{11}) {
		t.Fatalf("the host was given mailbox A's copies %v before the new context's read, want copy 11 alone", got)
	}
	r.serve(read)
	r.hostCopy(projectA, 12)
	if got := r.hostSeqs(projectA); !slices.Equal(got, []uint64{11, 11, 12}) {
		t.Fatalf("the host was given mailbox A's copies %v, want copy 11 again and copy 12 from the new context", got)
	}
	if s := r.receiptFor(n, projectA, 11, 1); s.req.HolderEpoch != 8 {
		t.Fatalf("the new context's receipt %+v, want it at the grant's pair (1, 8)", s.req)
	}
	r.requestOf(listenerwire.CatchupVerbRetire, 1)
}

// A lost connection keeps a receipt's input_claimed answer and its retry deadline: the context reads
// no lease for it on its next connection, as it does for a receipt whose answer the lost connection
// took. A reconnect within the retry period sends nothing, and the same refusal receipt goes once
// the period ends; a period that ends while the connection is down sends it at the reconnect.
// Catches: a library that takes a lost connection as leaving the claimed receipt's result unknown,
// so it reads the lease and sends the receipt again at the reconnect, or that sends the receipt
// while the connection is down, where it goes nowhere.
func TestAnInputClaimedReceiptKeepsItsClaimAcrossALostConnection(t *testing.T) {
	t.Parallel()
	claimed := func(t *testing.T, reconnect time.Duration) (*reasonsRig, sentReceipt) {
		t.Helper()
		r := startReasonsRigWith(t, func(cfg *nativeclient.SessionConfig) { cfg.ReconnectPeriod = reconnect }, hourOld(refusedCopy(roleCopyAt(t, 11))), roleCopyAt(t, 12))
		r.drainB()
		return r, r.claimFirst(11)
	}
	t.Run("a reconnect within the retry period", func(t *testing.T) {
		t.Parallel()
		r, first := claimed(t, sessionPeriods.Retry/2)
		due := r.clock.Now().Add(sessionPeriods.Retry)
		r.linkOf(r.ctx).drop()
		tail := r.redial(r.ctx, sessionPeriods.Retry/2)
		if leases, sends := r.leaseReadsBy(r.ctx), r.receiptsFor(r.ctx, projectA, 11); leases != 0 || sends != 1 {
			t.Fatalf("the reconnect within the retry period sent %d lease reads and copy 11's refusal receipt %d times, want no lease read and the one send before the loss", leases, sends)
		}
		r.answerTail(tail, 2)
		r.clock.Set(due)
		s := r.receiptFor(r.ctx, projectA, 11, 2)
		if s.p.link != tail.link || !s.req.Equal(first.req) {
			t.Fatalf("the send at the retry period's end is %+v, want the same request %+v on the new connection", s.req, first.req)
		}
		if got := r.leaseReadsBy(r.ctx); got != 0 {
			t.Fatalf("the context sent %d lease reads, want none", got)
		}
	})
	t.Run("a retry period that ends while the connection is down", func(t *testing.T) {
		t.Parallel()
		r, first := claimed(t, rigReconnect)
		r.linkOf(r.ctx).drop()
		tail := r.redial(r.ctx, rigReconnect)
		sent := r.receiptsOf(r.published.all(), r.ctx, projectA, 11)
		if leases := r.leaseReadsBy(r.ctx); leases != 0 || len(sent) != 2 {
			t.Fatalf("the reconnect after the retry period ended sent %d lease reads and copy 11's refusal receipt %d times, want no lease read and two sends", leases, len(sent))
		}
		if s := sent[1]; s.p.link != tail.link || !s.req.Equal(first.req) {
			t.Fatalf("the second send is %+v, want the same request %+v on the new connection", s.req, first.req)
		}
	})
}

// A lost connection keeps a receipt's input_claimed answer, so a scope change while the connection
// is down counts that receipt as refused at once: the old context sends it no more and hands
// mailbox A over, and the new context reads A before the old context connects again. On its next
// connection the old context reads no lease and sends no receipt, and it retires; the new
// context's read meets the copy again and sends its refusal. Catches: a library that takes a lost
// connection as leaving the claimed receipt's result unknown, so the handover waits for the old
// context's reconnect, its lease read and its resend.
func TestAScopeChangeWhileTheConnectionIsDownCountsAnInputClaimedReceiptAsRefused(t *testing.T) {
	t.Parallel()
	copy11 := hourOld(refusedCopy(roleCopyAt(t, 11)))
	r := startReasonsRig(t, copy11, roleCopyAt(t, 12))
	r.drainB()
	r.claimFirst(11)
	r.linkOf(r.ctx).drop()
	r.clock.AwaitArmedAt(t, "the old context's reconnect", r.clock.Now().Add(rigReconnect))
	n := r.changeScope()
	read := r.roleReadFor(n, projectA, 1)
	if read.req.Position != 10 {
		t.Fatalf("the new context reads mailbox A from %d, want 10, the claim's handled position", read.req.Position)
	}
	r.serve(read)
	if s, want := r.receiptFor(n, projectA, 11, 1), (native.RoleReceiptRequest{Role: reasonsRole, Project: projectA, ReceiptSeq: 11, HolderGeneration: 1, HolderEpoch: 7, Refusal: envelopeRefusalOf(t, copy11)}); !s.req.Equal(want) {
		t.Fatalf("the new context's receipt %+v (refusal %+v), want %+v (refusal %+v)", s.req, s.req.Refusal, want, want.Refusal)
	}
	r.answerTail(r.redial(r.ctx, rigReconnect), 2)
	if leases, sends := r.leaseReadsBy(r.ctx), r.receiptsFor(r.ctx, projectA, 11); leases != 0 || sends != 1 {
		t.Fatalf("the old context's reconnect sent %d lease reads and copy 11's refusal receipt %d times, want no lease read and the one send before the loss", leases, sends)
	}
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	answerOn(r.sessionRig, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
	testwait.Until(t, "the old context's connection to close", func() (bool, bool) { closed := r.linkOf(r.ctx).isClosed(); return closed, closed })
	if got := r.hostSeqs(projectA); len(got) != 0 {
		t.Fatalf("the host was given mailbox A's copies %v, want none", got)
	}
}

func TestALateAnswerToAnEarlierRunsReceiptDecidesNothing(t *testing.T) {
	t.Parallel()
	r := startReasonsRig(t, roleCopyAt(t, 11))
	r.drainB()
	first := r.receiptFor(r.ctx, projectA, 11, 1)
	r.stopOld()
	gate := make(chan struct{})
	confirm := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(confirm)
	r.bucket.mu.Lock()
	r.bucket.gate = gate
	r.bucket.mu.Unlock()
	accessSessionMove(r.sessionRig, "scope-o")
	testwait.Until(t, "the returned context's confirmation on its way", func() (bool, bool) {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return r.bucket.gate == nil, r.bucket.gate == nil
	})
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, reasonsRole, triageClaim(map[string]uint64{projectA: 10, projectB: 12})); err != nil {
		t.Fatal(err)
	}
	unmatched := r.countsOf(nativeclient.CountReplyUnmatched)
	r.answerText(first, retry(11, 2000))
	awaitCount(t, r.counts, nativeclient.CountReplyUnmatched, unmatched+1)
	r.clock.Advance(3 * time.Second)
	confirm()
	subject, err := native.RoleSessionSubject(native.RoleSessionVerbRead, session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	answerOn(r.sessionRig, r.publishedOn(subject, 1), native.RoleLeaseRead{
		Result: native.LeaseResultLease, Holder: &native.RoleLeaseHolder{Session: session, ClientInstanceID: "instance-1", HolderState: native.HolderLive},
		HolderGeneration: 1, HolderEpoch: 7, ServingSide: native.ServingRoleService,
	}, native.EncodeRoleLeaseRead)
	if again := r.receiptFor(r.ctx, projectA, 11, 2); !again.req.Equal(first.req) {
		t.Fatalf("the receipt after the lease read is %+v, want %+v", again.req, first.req)
	}
}
