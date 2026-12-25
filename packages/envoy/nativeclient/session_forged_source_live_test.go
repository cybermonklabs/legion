//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// go-v-forged-source on real NATS: the live rig's session and host (fakeHost), which records each
// copy it gets; the test as fan-out's stand-in, which plants each copy in the context's mailbox with
// the header fan-out writes (liveRig.plant) whatever the publisher-source table says of it; the
// catch-up stand-in built on the contracts (mailboxCatchup), with a dead-letter intake
// (deadLetterIntake) that records each dead letter the session sends and answers it only when the
// test does; and, for role copies, the role service's stand-in (roleService), which the test has
// send role copies whose Envoy-Origin-Subject is a send endpoint's subject. Every refusal is held
// to the table's own reason, native.ForgedSourceReason.

// deadLetterCall is one dead letter the intake took, with the message whose reply subject answers
// it.
type deadLetterCall struct {
	req listenerwire.CatchupDeadLetterRequest
	msg *nats.Msg
}

// deadLetterIntake is the catch-up stand-in's dead-letter intake of one context. It answers a dead
// letter only when the test calls answer or refuse, so a test sees where the session's position
// stands while the dead letter is not yet durable.
type deadLetterIntake struct {
	r        *liveRig
	failures *recorded[error]
	letters  *recorded[deadLetterCall]
	stored   atomic.Uint64
}

// serveDeadLetters subscribes an intake to the dead-letter subject of the rig's context, which
// records each dead letter it decodes with the contracts' codec, and in failures each it cannot.
func (r *liveRig) serveDeadLetters(failures *recorded[error]) *deadLetterIntake {
	t := r.t
	t.Helper()
	in := &deadLetterIntake{r: r, failures: failures, letters: &recorded[deadLetterCall]{}}
	conn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	subject := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](msg.Data)
		if err != nil {
			failures.add(fmt.Errorf("%s: %w", listenerwire.CatchupVerbDeadLetter, err))
			return
		}
		in.letters.add(deadLetterCall{req: req, msg: msg})
	}); err != nil {
		t.Fatalf("subscribe the stand-in to %s: %v", subject, err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	return in
}

// answer answers dead letter c with the record the intake stored for it.
func (in *deadLetterIntake) answer(c deadLetterCall) {
	in.r.t.Helper()
	in.respond(c, listenerwire.CatchupDeadLetterAnswer{RequestID: c.req.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: in.stored.Add(1)}})
}

// refuse answers dead letter c with refusal.
func (in *deadLetterIntake) refuse(c deadLetterCall, refusal listenerwire.CatchupRefusal) {
	in.r.t.Helper()
	in.respond(c, listenerwire.CatchupDeadLetterAnswer{RequestID: c.req.RequestID, Refusal: &refusal})
}

func (in *deadLetterIntake) respond(c deadLetterCall, answer listenerwire.CatchupDeadLetterAnswer) {
	in.r.t.Helper()
	data, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		in.r.t.Fatal(err)
	}
	if err := c.msg.Respond(data); err != nil {
		in.r.t.Fatalf("answer the dead letter %+v: %v", c.req, err)
	}
}

// of is each dead letter the intake took of the copy at seq.
func (in *deadLetterIntake) of(seq uint64) []deadLetterCall {
	var calls []deadLetterCall
	for _, c := range in.letters.all() {
		if c.req.MailboxSeq == seq {
			calls = append(calls, c)
		}
	}
	return calls
}

// refusedMail is a stored copy that the session must refuse: its sequence, what else its frame
// names it by, and its publication digest.
type refusedMail struct {
	seq      uint64
	identity string
	storedAt time.Time
	digest   string
}

// mailAt is the copy ENVOY_MAILBOXES holds at seq.
func (r *liveRig) mailAt(seq uint64) refusedMail {
	r.t.Helper()
	stored, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(r.t), native.MailboxStream, seq)
	if err != nil {
		r.t.Fatalf("read the copy at %d: %v", seq, err)
	}
	return refusedMail{seq: seq, identity: r.writer.MailboxIdentity(), storedAt: stored.Time, digest: nats.Header(stored.Header).Get(native.HeaderPublicationDigest)}
}

// storeRefused stores the refused copy of a dead-letter case with store, before any session reads
// the mailbox, and returns it with a snapshot of the mailbox stream from before it. The server sets
// a copy's stored time, and the ninth fractional digit of one in ten is zero, so that a library that
// rounds the time could send it unchanged. The stream is then restored from the snapshot and the
// copy stored again: a deletion would leave a hole, which a read reports as a retention gap.
func (r *liveRig) storeRefused(store func() uint64) (refusedMail, testnats.StreamSnapshot) {
	r.t.Helper()
	before := r.snapshot(native.MailboxStream)
	refused := testwait.Until(r.t, "a refused copy stored at a time whose ninth fractional digit is not zero", func() (refusedMail, bool) {
		mail := r.mailAt(store())
		if mail.storedAt.Nanosecond()%10 != 0 {
			return mail, true
		}
		r.restore(native.MailboxStream, before)
		return mail, false
	})
	return refused, before
}

// namedBy fails t unless dead letter req names m as its frame did: by its sequence, its identity and
// its stored time, to the nanosecond.
func (m refusedMail) namedBy(t *testing.T, req listenerwire.CatchupDeadLetterRequest) {
	t.Helper()
	if req.MailboxSeq != m.seq || req.MailboxStreamID != m.identity || !req.StoredAt.Equal(m.storedAt) {
		t.Fatalf("the dead letter %+v, want it to name the refused copy at %d of %s, stored at %s", req, m.seq, m.identity, m.storedAt.Format(time.RFC3339Nano))
	}
}

// letter waits for the nth (from 1) dead letter of refused copy m that the intake took, moving the
// session's clock to each retry it arms meanwhile, and requires it to name m (namedBy). It fails the
// test at once when the session, on tap, writes a position at or past m before it comes.
func (in *deadLetterIntake) letter(tap *wireTap, m refusedMail, nth int) deadLetterCall {
	t := in.r.t
	t.Helper()
	var letter deadLetterCall
	in.r.until(fmt.Sprintf("dead letter %d of copy %d", nth, m.seq), func() bool {
		if failures := in.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		in.r.unpassed(tap, m.seq)
		letters := in.of(m.seq)
		if len(letters) < nth {
			return false
		}
		letter = letters[nth-1]
		return true
	})
	m.namedBy(t, letter.req)
	return letter
}

// unpassed fails the test when the session, on tap, has written a position at or past seq.
func (r *liveRig) unpassed(tap *wireTap, seq uint64) {
	r.t.Helper()
	for _, p := range positionsWritten(r.t, tap.carried.all(), r.ctx) {
		if p.MailboxSeq >= seq || p.ReadSeq >= seq {
			r.t.Fatalf("with no dead letter of copy %d stored, the session wrote %q", seq, writeLine(p))
		}
	}
}

// sourcedCopy is a copy fan-out's stand-in plants: its Envoy-Origin-Subject, its envelope's source
// and topic, and whether the library must refuse it as a forged source.
type sourcedCopy struct {
	origin, source, topic string
	refused               bool
}

// originProject is the project fan-out resolves for origin, "" for a subject of no project.
func originProject(origin string) string {
	project, _, ok := contracts.SubjectProject(origin)
	if !ok || project == contracts.NoProject {
		return ""
	}
	return project
}

// forgedRig is the live rig with the catch-up stand-in serving its context and its dead letters,
// and the wire tap on the session's connection.
type forgedRig struct {
	*liveRig
	c   *mailboxCatchup
	dl  *deadLetterIntake
	tap *wireTap
}

func newForgedRig(t *testing.T) *forgedRig {
	t.Helper()
	r, c, tap := withheldStart(t)
	return &forgedRig{liveRig: r, c: c, dl: r.serveDeadLetters(c.failures), tap: tap}
}

// failed fails the test at once when the stand-in failed to answer.
func (r *forgedRig) failed() {
	r.t.Helper()
	if failures := r.c.failures.all(); len(failures) != 0 {
		r.t.Fatalf("the stand-in failed: %v", failures)
	}
}

// shownSeqs is the mailbox sequence of each copy among calls.
func shownSeqs(calls []hostCall) []uint64 {
	var seqs []uint64
	for _, c := range calls {
		if c.copy != nil {
			seqs = append(seqs, c.copy.MailboxSeq)
		}
	}
	return seqs
}

// refusedAsForged waits for the dead letter of the copy at seq, failing t at once when the host is
// shown that copy. It requires the dead letter and the session's nth count of the table's reason to
// name that reason and source, and the session, with the dead letter unanswered, to hold its
// position below seq and to have written none at or past it; then it answers the dead letter and
// waits for the write that passes the copy with outcome refused.
func (r *forgedRig) refusedAsForged(s *nativeclient.Session, seq uint64, source string, nth int) {
	t := r.t
	t.Helper()
	letter := testwait.Until(t, fmt.Sprintf("the dead letter of copy %d", seq), func() (deadLetterCall, bool) {
		r.failed()
		if calls := r.host.calls.all(); slices.Contains(shownSeqs(calls), seq) {
			t.Fatalf("waiting for the dead letter of copy %d, the host was shown %q", seq, shown(calls))
		}
		if letters := r.dl.of(seq); len(letters) > 0 {
			return letters[0], true
		}
		return deadLetterCall{}, false
	})
	if letter.req.Reason != native.ForgedSourceReason || letter.req.Detail != source {
		t.Fatalf("the session dead-lettered copy %d as %+v, want the table's reason %s with the source %s", seq, letter.req, native.ForgedSourceReason, source)
	}
	if c := r.countOf(native.ForgedSourceReason, nth); c.Detail != source {
		t.Fatalf("the session counted copy %d as %+v, want %s with the source %s", seq, c, native.ForgedSourceReason, source)
	}
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq >= seq || v.ReadSeq >= seq {
		t.Fatalf("with copy %d's dead letter unanswered, the session's position is mailbox_seq %d read_seq %d, at or past it", seq, v.MailboxSeq, v.ReadSeq)
	}
	for _, p := range positionsWritten(t, r.tap.carried.all(), r.ctx) {
		if p.MailboxSeq >= seq || p.ReadSeq >= seq {
			t.Fatalf("with copy %d's dead letter unanswered, the session wrote %q", seq, writeLine(p))
		}
	}
	r.dl.answer(letter)
	awaitRecorded(t, fmt.Sprintf("the position write that passes copy %d as refused", seq), r.tap.carried, func(all []carried) (struct{}, bool) {
		return struct{}{}, slices.ContainsFunc(positionsWritten(t, all, r.ctx), func(p native.NativePosition) bool {
			return p.MailboxSeq == seq && p.ReadSeq == seq && p.Outcome == native.OutcomeRefused
		})
	})
}

// shownCopy waits until the host has been shown the copy at seq, failing t at once when the
// session dead-lettered it, and requires the host to have it with cp's source, topic and origin.
func (r *forgedRig) shownCopy(seq uint64, cp sourcedCopy) {
	t := r.t
	t.Helper()
	got := testwait.Until(t, fmt.Sprintf("copy %d at the host", seq), func() (nativeclient.Copy, bool) {
		r.failed()
		if letters := r.dl.of(seq); len(letters) > 0 {
			t.Fatalf("waiting for copy %d at the host, the session dead-lettered it: %+v", seq, letters[0].req)
		}
		for _, c := range r.host.calls.all() {
			if c.copy != nil && c.copy.MailboxSeq == seq {
				return *c.copy, true
			}
		}
		return nativeclient.Copy{}, false
	})
	if e, o := got.Envelope, got.Origin; e.Source != cp.source || e.Topic != cp.topic || o.Subject != cp.origin {
		t.Fatalf("the host was shown copy %d from %s with the topic %s on %s, want it from %s with the topic %s on %s", seq, e.Source, e.Topic, o.Subject, cp.source, cp.topic, cp.origin)
	}
}

// takeCopies plants copies in the context's mailbox, and then the session's next copy
// (liveRig.store), so that they reach the session in a catch-up frame of its connect read or, for
// kind "live", on live frames after that read has ended. It requires the library to give the host
// each copy it must not refuse and to dead-letter each other one before its position passes it
// (refusedAsForged), in stored order, and the host to be shown nothing else.
func takeCopies(t *testing.T, kind string, copies []sourcedCopy) {
	t.Helper()
	r := newForgedRig(t)
	var s *nativeclient.Session
	start := func() { s = r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), r.tap.on) }
	if kind == "live" {
		start()
		r.view(s, "the connect read's end", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	}
	seqs := make([]uint64, len(copies))
	for i, cp := range copies {
		seqs[i] = r.plant(plantedCopy{origin: cp.origin, project: originProject(cp.origin), sourceSeq: uint64(i + 1), data: sourcedBody(t, uint64(i+1), cp.source, cp.topic)})
	}
	last := r.store(len(copies) + 1)
	if kind != "live" {
		start()
	}
	var want []uint64
	refusals := 0
	for i, cp := range copies {
		if cp.refused {
			refusals++
			r.refusedAsForged(s, seqs[i], cp.source, refusals)
			continue
		}
		r.shownCopy(seqs[i], cp)
		want = append(want, seqs[i])
	}
	if got := r.copies(len(want) + 1); !slices.Equal(got, append(want, last)) {
		t.Fatalf("the host was shown copies %v, want %v and the session's copy %d", got, want, last)
	}
	for i, cp := range copies {
		if n := len(r.dl.of(seqs[i])); cp.refused && n != 1 || !cp.refused && n != 0 {
			t.Fatalf("the session sent %d dead letters of copy %d from %s on %s", n, seqs[i], cp.source, cp.origin)
		}
	}
	reads := r.c.reads.all()
	if kind == "live" && (len(reads) != 1 || len(reads[0].frames) != 0) {
		t.Fatalf("the stand-in served %+v, want the connect read alone, of no frame, so that every copy came on a live frame", reads)
	}
	if kind != "live" && (len(reads) == 0 || !slices.Equal(reads[0].frames, append(seqs, last))) {
		t.Fatalf("the stand-in served %+v, want the connect read of the copies %v and %d", reads, seqs, last)
	}
}

// copyRuns are the two runs of a session copy's case: in a catch-up frame and on a live frame.
var copyRuns = []string{"catch-up", "live"}

// go-v-forged-source, case 1, once in a catch-up frame and once on a live frame: copies whose
// envelope's source is dispatch and whose Envoy-Origin-Subject is the session's agent subject, in
// its project form and in its three-token legacy form, while the envelope's topic names a
// notifications.dispatch. subject. The host gets neither; the library dead-letters each with the
// table's reason and the source dispatch before its position passes it, counts it by that reason,
// and gives the host the session's copy after them. Catches: a library without the check, one that
// checks live frames alone, and one that reads the envelope's topic in place of
// Envoy-Origin-Subject.
func TestGoVForgedSourceCase1ADispatchSourceOnAnAgentSubjectIsDeadLettered(t *testing.T) {
	t.Parallel()
	topic := contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created")
	for _, kind := range copyRuns {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			takeCopies(t, kind, []sourcedCopy{
				{origin: contracts.AgentSubject("INFRA", liveSession), source: "dispatch", topic: topic, refused: true},
				{origin: contracts.LegacyAgentSubject(liveSession), source: "dispatch", topic: topic, refused: true},
			})
		})
	}
}

// go-v-forged-source, case 2, once in a catch-up frame and once on a live frame: a copy whose
// envelope's source is github and whose Envoy-Origin-Subject is a role subject, while the
// envelope's topic names a notifications.github. subject. The host does not get it; the library
// dead-letters it with the table's reason and the source github before its position passes it,
// counts it by that reason, and gives the host the session's copy after it. Catches: a library
// without the check, one that checks live frames alone, and one that reads the envelope's topic.
func TestGoVForgedSourceCase2AGitHubSourceOnARoleSubjectIsDeadLettered(t *testing.T) {
	t.Parallel()
	for _, kind := range copyRuns {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			takeCopies(t, kind, []sourcedCopy{
				{origin: contracts.RoleSubject("INFRA", "implementer"), source: "github", topic: contracts.GithubSubject("acme", "widgets", "pull_request"), refused: true},
			})
		})
	}
}

// sourcedRoleCopy is a role copy the role service's stand-in sends: its Envoy-Origin-Subject, its
// envelope's source, and whether the library must refuse it as a forged source.
type sourcedRoleCopy struct {
	origin, source string
	refused        bool
}

// sourcedFrame is the frame in, under the stand-in's identity, of the role copy the role service
// stored at seq with predecessor pred, whose Envoy-Origin-Subject is origin and whose envelope's
// source is source.
func (svc *roleService) sourcedFrame(in native.ServiceFrame, seq, pred uint64, origin, source string) *nats.Msg {
	svc.t.Helper()
	svc.mu.Lock()
	stream := svc.stream
	svc.mu.Unlock()
	h, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject:   origin,
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("role-publication-%d", seq)),
		OriginProject:   roleProject,
		MailboxSubject:  svc.subject,
		MailboxStreamID: stream,
		Predecessor:     pred,
	})
	if err != nil {
		svc.t.Fatal(err)
	}
	in.Stored = native.StoredCopy{Subject: svc.subject, Sequence: seq, StoredAt: storedAt(seq), Headers: h.Map()}
	in.ReadStreamID = stream
	frame, err := native.BuildServiceFrame(in)
	if err != nil {
		svc.t.Fatal(err)
	}
	return &nats.Msg{Subject: svc.live, Header: nats.Header(frame.Map()), Data: sourcedBody(svc.t, seq, source, roleOrigin)}
}

// peerCaller is the caller of the role service's session-kind send endpoint for the peer session's
// context: its session id and context id.
func peerCaller(t *testing.T) string {
	t.Helper()
	ctx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	return peerSession + "." + ctx
}

// takeRoleCopies has a session hold the role at position 10 and the role service's stand-in send
// copies at 11 on, each the predecessor of the next, and then a role copy of its own after them:
// in the role catch-up page of an ordered role read, which that last copy's live role frame starts,
// or, for kind "live", each on a live role frame. It requires the library to send the role service,
// in stored order, a refusal receipt carrying the table's reason and the source for each copy it
// must refuse, counted by that reason, and the handled receipt of each other one; to give the host
// those other copies and the last, and nothing else; and to send catch-up no dead letter.
func takeRoleCopies(t *testing.T, kind string, copies []sourcedRoleCopy) {
	t.Helper()
	r := newRoleLive(t, 10)
	n := uint64(len(copies))
	last := roleCopy(11+n, 10+n)
	if kind == "live" {
		for i, cp := range copies {
			seq := 11 + uint64(i)
			r.svc.send(r.svc.sourcedFrame(native.ServiceFrame{Kind: native.FrameKindRole, Holder: liveSession, HolderGeneration: 1, HolderEpoch: 7}, seq, seq-1, cp.origin, cp.source))
		}
		r.svc.push(last)
	} else {
		r.svc.set(func(svc *roleService) { svc.holdReads = true })
		r.svc.push(last)
		read := r.svc.read(2)
		if read.req.Position != 10 {
			t.Fatalf("role read %+v, want the mailbox from 10", read.req)
		}
		prev := uint64(10)
		for i, cp := range copies {
			seq := 11 + uint64(i)
			r.svc.send(r.svc.sourcedFrame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: read.req.Request, LastSequence: prev}, seq, prev, cp.origin, cp.source))
			prev = seq
		}
		msg, err := r.svc.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: read.req.Request, LastSequence: prev}, last, r.svc.stream)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.send(msg)
		data, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: read.req.Request, MailboxStreamID: r.svc.stream, Frames: len(copies) + 1, LastSeq: last.seq}, read.req)
		if err != nil {
			t.Fatal(err)
		}
		if err := read.msg.Respond(data); err != nil {
			t.Fatalf("answer the role read: %v", err)
		}
	}
	var want []string
	refusals := 0
	for i, cp := range copies {
		seq := 11 + uint64(i)
		c := r.svc.receipt(seq, 1)
		expected := request(seq, 1, 7)
		if cp.refused {
			expected.Refusal = &native.RoleReceiptRefusal{Reason: native.ForgedSourceReason, Detail: cp.source}
		} else {
			want = append(want, fmt.Sprintf("copy %d", seq))
		}
		if !c.req.Equal(expected) {
			t.Fatalf("receipt %+v (refusal %+v) of the copy from %s on %s, want %+v (refusal %+v)", c.req, c.req.Refusal, cp.source, cp.origin, expected, expected.Refusal)
		}
		if cp.refused {
			refusals++
			if got := r.countOf(native.ForgedSourceReason, refusals); got.Detail != cp.source {
				t.Fatalf("the session counted role copy %d as %+v, want %s with the source %s", seq, got, native.ForgedSourceReason, cp.source)
			}
		}
		r.svc.commit(c)
	}
	r.svc.commit(r.wantReceipt(last.seq, 1, 1, 7))
	r.wantShown(append(want, fmt.Sprintf("copy %d", last.seq))...)
	r.awaitRole("the last receipt committed", func(v nativeclient.RoleView) bool { return v.Committed == last.seq && v.Pending == 0 })
	if sent := publishedOf(r.proxy.TakeSubjects(t), serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)); sent != 0 {
		t.Fatalf("the session sent %d dead letters to catch-up, want the role service's refusal receipts alone", sent)
	}
}

// roleRuns are the two runs of a role copy's case: in a role catch-up page and on a live role
// frame.
var roleRuns = []string{"page", "live"}

// go-v-forged-source, case 3: copies on the lanes the table allows reach the host. Session copies,
// once in a catch-up frame and once on live frames: source dispatch on a notifications.dispatch.
// subject, whose envelope's topic is the session's agent subject, off its lane; source github on a
// notifications.github. and on a notifications.ci. subject; and source agent on an agent subject.
// A role copy, once in a role catch-up page and once on a live role frame: source dispatch whose
// Envoy-Origin-Subject is the role service's Dispatch-kind send endpoint followed by the caller.
// The host gets every copy, no dead letter goes, and the role copy's receipt is a handled one.
// Catches: a library that refuses on an allowed lane, such as notifications.ci., and one that reads
// the envelope's topic, which refuses the off-topic copy.
func TestGoVForgedSourceCase3CopiesOnTheirLanesReachTheHost(t *testing.T) {
	t.Parallel()
	for _, kind := range copyRuns {
		t.Run("session "+kind, func(t *testing.T) {
			t.Parallel()
			takeCopies(t, kind, []sourcedCopy{
				{origin: contracts.DispatchIssueSubject("INFRA", "INFRA-12", "comment.created"), source: "dispatch", topic: liveSendSubject},
				{origin: contracts.GithubSubject("acme", "widgets", "pull_request"), source: "github", topic: contracts.GithubSubject("acme", "widgets", "pull_request")},
				{origin: contracts.GithubCISubject("acme", "widgets", "workflow_run"), source: "github", topic: contracts.GithubCISubject("acme", "widgets", "workflow_run")},
				{origin: liveSendSubject, source: "agent", topic: liveSendSubject},
			})
		})
	}
	for _, kind := range roleRuns {
		t.Run("role "+kind, func(t *testing.T) {
			t.Parallel()
			takeRoleCopies(t, kind, []sourcedRoleCopy{{origin: roleSendSubject("dispatch", "prod"), source: "dispatch"}})
		})
	}
}

// go-v-forged-source, case 4, once in a catch-up frame and once on a live frame: case 3's copy of
// source github on a notifications.ci. subject, which fan-out's stand-in plants whatever the table
// says. The library's verdict is the table's in force: with the table at this head the host gets
// the copy; in a scratch copy of the head whose native.PublisherSourceAllowed refuses github on
// notifications.ci., the library dead-letters it with the table's reason and the host does not get
// it. The test logs which. Catches: a library with its own list of lanes, even one equal to the
// table at this head, which takes the copy under that mutant.
func TestGoVForgedSourceCase4TheCICopyFollowsTheTableInForce(t *testing.T) {
	t.Parallel()
	origin := contracts.GithubCISubject("acme", "widgets", "workflow_run")
	refused := !native.PublisherSourceAllowed("github", origin)
	for _, kind := range copyRuns {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			takeCopies(t, kind, []sourcedCopy{{origin: origin, source: "github", topic: origin, refused: refused}})
			if refused {
				t.Logf("the table in force refuses github on %s: the library dead-lettered the copy as %s", origin, native.ForgedSourceReason)
			} else {
				t.Logf("the table in force allows github on %s: the host got the copy", origin)
			}
		})
	}
}

// go-v-forged-source, case 5, once in a role catch-up page and once on live role frames, from the
// role service's stand-in: a role copy whose envelope's source is github and whose
// Envoy-Origin-Subject is the role service's session-kind send endpoint followed by the caller,
// and a role copy of source dispatch on that same subject. The role holder's host gets neither; the
// library sends the role service each copy's refusal receipt with the table's reason and the source,
// in stored order, sends catch-up no dead letter, and gives the host the role copy after them.
// Catches: a library that checks session copies alone.
func TestGoVForgedSourceCase5ARoleCopyOffItsLaneGoesAsARefusalReceipt(t *testing.T) {
	t.Parallel()
	for _, kind := range roleRuns {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			origin := roleSendSubject("session", peerCaller(t))
			takeRoleCopies(t, kind, []sourcedRoleCopy{
				{origin: origin, source: "github", refused: true},
				{origin: origin, source: "dispatch", refused: true},
			})
		})
	}
}

// publisherSourceVector is one entry of the table's shared vector file: a source, an origin
// subject, and whether the table allows that source from that subject.
type publisherSourceVector struct {
	Source        string `json:"source"`
	OriginSubject string `json:"origin_subject"`
	Allowed       bool   `json:"allowed"`
}

// go-v-forged-source, case 6, on live frames: for each source of the table's shared vectors that an
// envelope can carry, one copy on a subject the vectors allow it and one on a subject they refuse
// it, where the vectors hold one, the vector's subject as both its Envoy-Origin-Subject and its
// topic; among them a copy whose source has no row in the table, such as human, on an agent
// subject. The library's verdict on each copy is the vector's: the host gets each allowed copy, and
// each refused one is dead-lettered with the table's reason before its position passes it. A
// source the envelope decoder refuses, such as none, never reaches the table and has no copy here.
// Catches: a library that checks only dispatch and github, which takes another source off its
// lane.
func TestGoVForgedSourceCase6EachVectorsVerdictIsTheLibrarys(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(nativeVectorDir, "publisher-source.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []publisherSourceVector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	type verdict struct {
		source  string
		allowed bool
	}
	taken := map[verdict]bool{}
	var copies []sourcedCopy
	for _, v := range file.Vectors {
		key := verdict{v.Source, v.Allowed}
		if taken[key] || v.OriginSubject == "" {
			continue
		}
		if _, err := listenerwire.DecodeEnvelope(sourcedBody(t, 1, v.Source, v.OriginSubject)); err != nil {
			continue
		}
		taken[key] = true
		copies = append(copies, sourcedCopy{origin: v.OriginSubject, source: v.Source, topic: v.OriginSubject, refused: !v.Allowed})
	}
	if !slices.ContainsFunc(copies, func(cp sourcedCopy) bool {
		_, row := native.PublisherSourceLanes[cp.source]
		return cp.refused && cp.source != "agent" && !row && strings.HasPrefix(cp.origin, contracts.AgentTopicPrefix)
	}) {
		t.Fatalf("the vectors give the copies %+v, none of a source with no row on an agent subject", copies)
	}
	takeCopies(t, "live", copies)
}
