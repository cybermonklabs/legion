//go:build natslive

package nativeclient_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// The cases of libs-v-protocol-go on the live rig (session_live_test.go) that the frame-identity
// and clock cases (session_cases_live_test.go) do not hold: the real catch-up service on the
// three-server catch-up cluster, its dead-letter intake among its endpoints, or for the dead-letter
// cases d1 to d4 and d7 a stand-in whose answers the test gives (forgedRig, reportRig), and the
// session's clock held until the test moves it. A copy fan-out would store with an origin the
// writer's own copies cannot carry is planted in the mailbox in fan-out's form (liveRig.plant). A
// wait for the service's work moves the session's clock to each retry the session arms meanwhile
// (moveRetries), as the service answers a request unavailable when one of its own reads fails.

// plantedCopy is a session copy of fan-out's form for the context's mailbox: its origin subject
// and project (Envoy-Origin-Subject and Envoy-Origin-Project), its source (a fresh stream for ""
// and sequence 1 for 0) and its body.
type plantedCopy struct {
	origin, project string
	source          string
	sourceSeq       uint64
	data            []byte
}

// plant stores c in the context's mailbox with the header fan-out writes, less its mailbox fence,
// as catchuptest.Writer.SessionCopy stores a copy, and returns the sequence the stream stored it
// at. Unlike the writer's copy, whose origin project is the one its origin subject names, it
// carries the origin project the test names, which a family copy of a mismatched project needs.
func (r *liveRig) plant(c plantedCopy) uint64 {
	r.t.Helper()
	header, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   c.origin,
		SourceStreamID:  cmp.Or(c.source, "source-"+id.New()),
		SourceSeq:       max(c.sourceSeq, 1),
		Sender:          peerSession,
		PublicationID:   native.MsgIDPublicationID(id.New()),
		OriginProject:   c.project,
		MailboxSubject:  r.mailbox,
		MailboxStreamID: r.writer.MailboxIdentity(),
		SessionContexts: []string{r.ctx},
		ContextCap:      catchuptest.ContextCap,
	})
	if err != nil {
		r.t.Fatalf("the header of a planted copy: %v", err)
	}
	h := nats.Header(header.Map())
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	ack, err := r.operator.PublishMsg(testwait.Context(r.t), &nats.Msg{Subject: r.mailbox, Header: h, Data: c.data})
	if err != nil {
		r.t.Fatalf("store a planted copy: %v", err)
	}
	return ack.Sequence
}

// heldHost is the rig's host (fakeHost), whose Handle of the copy of each event id gates names
// returns only once the test closes that id's channel, or the session closes: a host slow to
// handle that one copy.
type heldHost struct {
	*fakeHost
	gates map[string]chan struct{}
}

func (h heldHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	h.calls.add(hostCall{copy: &c})
	if gate := h.gates[c.Envelope.EventID]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	return nativeclient.HostApplied, nil
}

// awaitHeld waits until held holds back its first publish, moving the session's clock to each
// retry it arms meanwhile (moveRetries), and fails t at once when the host is shown anything
// beyond its first before calls meanwhile.
func (r *liveRig) awaitHeld(what string, held *testnats.Withheld, before int) {
	r.t.Helper()
	r.until(what, func() bool {
		if calls := r.host.calls.all(); len(calls) > before {
			r.t.Fatalf("waiting for %s, the host was shown %q", what, shown(calls))
		}
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
}

// views is a copy of the state of each context session s holds, by context id.
func (r *liveRig) views(s *nativeclient.Session) map[string]nativeclient.ContextView {
	r.t.Helper()
	views, err := s.Views(testwait.Context(r.t))
	if err != nil {
		r.t.Fatalf("the session's views: %v", err)
	}
	return views
}

// positionOf waits until the position key of context ctx holds a position holds reports true
// of, moving the session's clock to each retry it arms meanwhile, and returns it.
func (r *liveRig) positionOf(ctx, what string, holds func(native.NativePosition) bool) native.NativePosition {
	r.t.Helper()
	reader := r.cluster.Connect(r.t, 1, r.cluster.Session(r.t, liveSession, ctx))
	var got native.NativePosition
	r.until(what, func() bool {
		read, err := nativeclient.ReadPosition(testwait.Context(r.t), reader, liveSession, ctx)
		if err != nil {
			r.t.Fatalf("read the position of context %s: %v", ctx, err)
		}
		if read.Position == nil {
			return false
		}
		got = *read.Position
		return holds(got)
	})
	return got
}

// deadLetters is each dead-letter record ENVOY_NOTIFICATIONS holds on the context's dead-letter
// subject, in stored order, read at the stream's leader.
func (r *liveRig) deadLetters() []listenerwire.CatchupDeadLetterRecord {
	r.t.Helper()
	subject, err := native.DeadLetterSubject(liveSession, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	var records []listenerwire.CatchupDeadLetterRecord
	leader := &bus.Client{Conn: r.operator.Conn()}
	for next := uint64(1); ; {
		msg, err := leader.NextBySubject(testwait.Context(r.t), bus.Stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return records
		}
		if err != nil {
			r.t.Fatalf("read the dead letters of %s: %v", subject, err)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
		if err != nil {
			r.t.Fatalf("the dead letter at %d of %s: %v", msg.Sequence, subject, err)
		}
		records = append(records, record)
		next = msg.Sequence + 1
	}
}

// malformed stores a copy whose body is no envelope in the context's mailbox, and returns its
// sequence.
func (r *liveRig) malformed() uint64 {
	r.t.Helper()
	return r.plant(plantedCopy{origin: liveSendSubject, project: "INFRA", data: []byte("no envelope")})
}

// expireThrough removes every message of ENVOY_MAILBOXES up to seq, seq's own included, as their
// time limit does, so the stream's first sequence is above it.
func (r *liveRig) expireThrough(seq uint64) {
	r.t.Helper()
	mailboxes, err := r.operator.Stream(testwait.Context(r.t), native.MailboxStream)
	if err != nil {
		r.t.Fatalf("open %s: %v", native.MailboxStream, err)
	}
	if err := mailboxes.Purge(testwait.Context(r.t), jetstream.WithPurgeSequence(seq+1)); err != nil {
		r.t.Fatalf("remove the copies up to %d: %v", seq, err)
	}
}

// sentOn is each message the tapped connections carried from the session on subject, in the order
// it sent them.
func sentOn(all []carried, subject string) []wireMessage {
	var on []wireMessage
	for _, m := range messagesOf(all, true) {
		if m.subject == subject {
			on = append(on, m)
		}
	}
	return on
}

// positionsWritten is each position the session wrote to context ctx's key, as its connections
// carried the writes, in the order it sent them.
func positionsWritten(t *testing.T, all []carried, ctx string) []native.NativePosition {
	t.Helper()
	key, err := native.NativePositionKeySubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	var written []native.NativePosition
	for _, m := range sentOn(all, key) {
		p, err := native.DecodeNativePosition(m.body)
		if err != nil {
			t.Fatalf("the session wrote %q to its position key, which is no position: %v", m.body, err)
		}
		written = append(written, p)
	}
	return written
}

// writeLine is a position write as one line: its mailbox and read sequences, its outcome, and its
// mailbox stream and source pair.
func writeLine(p native.NativePosition) string {
	return fmt.Sprintf("mailbox_seq %d read_seq %d %s under %s, source %s at %d", p.MailboxSeq, p.ReadSeq, p.Outcome, p.MailboxStreamID, p.SourceStreamID, p.SourceSeq)
}

// libs-v-protocol-go, "Positions advance only after handling or durable permanent refusal", with
// "durable dead letters before position advance" and "Keep mailbox incarnation and source
// identity distinct": the mailbox holds copy 1, copy 2, whose body is no envelope, and copy 3,
// each of one source stream at source sequences 41, 42 and 43. While the host holds copy 1 the
// position stays where it started; once the host has handled it, the position is written handled at
// copy 1, under the mailbox stream's identity and copy 1's own source pair, neither taken for the
// other.
// Copy 2 goes to the real service's dead-letter intake, whose request the proxy holds back: while
// it is held the position stays at copy 1 and copy 3 waits. Once it goes on, the service stores
// the dead letter and answers, and only then is the position written refused at copy 2, its
// source pair unmoved, before copy 3 is handled and written. Catches: a session that advances the
// position as it hands the host a copy, or as it refuses one, before the host's answer or the
// dead letter is durable, so a crash loses a copy the host never held or a refusal the service
// never stored, and one that writes the mailbox stream's identity as the source's or a mailbox
// sequence as the source's.
func TestLibsVProtocolThePositionAdvancesOnlyAfterHandlingOrADurableDeadLetter(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	source := "source-" + id.New()
	planted := func(sourceSeq uint64, data []byte) uint64 {
		return r.plant(plantedCopy{origin: liveSendSubject, project: "INFRA", source: source, sourceSeq: sourceSeq, data: data})
	}
	seqs := []uint64{planted(41, r.envelope(1)), planted(42, []byte("no envelope")), planted(43, r.envelope(3))}
	identity := r.writer.MailboxIdentity()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	deadLetter := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	handling := make(chan struct{})
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-1": handling}}
	})

	r.hostShown(0, copyLine(seqs[0], 1))
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != r.marker || v.ReadSeq != r.marker {
		t.Fatalf("with copy %d with the host, the session's position is %+v, want it at its marker %d", seqs[0], v, r.marker)
	}
	if p := r.positionOf(r.ctx, "the position key", func(native.NativePosition) bool { return true }); p.MailboxSeq != r.marker {
		t.Fatalf("with copy %d with the host, the position key holds %s", seqs[0], writeLine(p))
	}
	close(handling)

	r.awaitHeld("the dead letter of copy 2 held back", deadLetter, 1)
	v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true })
	if v.MailboxSeq != seqs[0] || v.ReadSeq != seqs[0] || v.MailboxStreamID != identity || v.SourceStreamID != source || v.SourceSeq != 41 {
		t.Fatalf("with copy 2's dead letter held back, the session's position is %+v, want copy %d handled under %s with source %s at 41", v, seqs[0], identity, source)
	}
	p := r.positionOf(r.ctx, "the position key", func(native.NativePosition) bool { return true })
	if p.MailboxSeq != seqs[0] || p.Outcome != native.OutcomeHandled || p.MailboxStreamID != identity || p.SourceStreamID != source || p.SourceSeq != 41 {
		t.Fatalf("with copy 2's dead letter held back, the position key holds %s, want copy %d handled under %s with source %s at 41", writeLine(p), seqs[0], identity, source)
	}
	if records := r.deadLetters(); len(records) != 0 {
		t.Fatalf("the service holds the dead letters %+v before the request went on", records)
	}
	deadLetter.Release()

	r.hostShown(1, copyLine(seqs[2], 3))
	records := r.deadLetters()
	if len(records) != 1 || records[0].MailboxSeq != seqs[1] || records[0].Reason != nativeclient.CountEnvelopeRefused || records[0].MailboxStreamID != identity || records[0].MailboxSubject != r.mailbox {
		t.Fatalf("the service holds the dead letters %+v, want copy %d's of %s, refused %s", records, seqs[1], r.mailbox, nativeclient.CountEnvelopeRefused)
	}
	written := awaitRecorded(t, "copy 3's position write on the session's wire", tap.carried, func(all []carried) ([]native.NativePosition, bool) {
		written := positionsWritten(t, all, r.ctx)
		return written, slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seqs[2] })
	})
	// The writes from the start's confirmation through copy 3's: a write after it, of a read's
	// end, handles nothing.
	last := slices.IndexFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seqs[2] })
	var got []string
	for _, w := range written[1 : last+1] {
		got = append(got, writeLine(w))
	}
	want := []string{
		writeLine(native.NativePosition{MailboxSeq: seqs[0], ReadSeq: seqs[0], Outcome: native.OutcomeHandled, MailboxStreamID: identity, SourceStreamID: source, SourceSeq: 41}),
		writeLine(native.NativePosition{MailboxSeq: seqs[1], ReadSeq: seqs[1], Outcome: native.OutcomeRefused, MailboxStreamID: identity, SourceStreamID: source, SourceSeq: 41}),
		writeLine(native.NativePosition{MailboxSeq: seqs[2], ReadSeq: seqs[2], Outcome: native.OutcomeHandled, MailboxStreamID: identity, SourceStreamID: source, SourceSeq: 43}),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("after its start's confirmation the session wrote\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// writtenPast waits until the session has written its position at mailbox_seq seq, and returns
// each position it wrote until then, moving its clock to each retry it arms meanwhile.
func (r *forgedRig) writtenPast(seq uint64) []native.NativePosition {
	r.t.Helper()
	var written []native.NativePosition
	r.until(fmt.Sprintf("the position written at copy %d", seq), func() bool {
		written = positionsWritten(r.t, r.tap.carried.all(), r.ctx)
		return slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seq })
	})
	return written
}

// libs-v-protocol-go, the dead-letter cases d1 and d2, with a stand-in of catch-up: the mailbox
// holds a copy whose body is no envelope and a further copy. In d1 the first leaves the mailbox, as
// at its time limit, while its dead letter's request is held on the way, and the stand-in answers
// copy_not_found; in d2 it answers bad_request. The session sends the request once, counts the
// answer once by its code and logs the copy once as an error; a write with outcome accounted passes
// the refused copy and keeps the source pair, and the host then gets the further copy from the same
// read. Catches: a session that asks again after either answer, whose context then handles nothing
// else, one that reads again from before the refused copy, one that records a refusal no dead letter
// holds, one that writes nothing until the further copy, and one that loses the copy with no line in
// the log.
func TestLibsVProtocolADeadLetterRefusedForGoodLetsTheNextCopyThrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		code    listenerwire.CatchupRefusalCode
		expires bool
	}{
		{"d1", listenerwire.CatchupRefusalCopyNotFound, true},
		{"d2", listenerwire.CatchupRefusalBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newForgedRig(t)
			refused, _ := r.storeRefused(r.malformed)
			further := r.store(2)
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
			held := proxy.Withhold(deadLetter, "")
			logs := &logtest.Buffer{}
			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				r.tap.on(cfg)
				cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			})
			r.awaitHeld("the dead letter held on its way", held, 0)
			if tc.expires {
				r.expireThrough(refused.seq)
			}
			held.Release()
			letter := r.dl.letter(r.tap, refused, 1)
			r.dl.refuse(letter, listenerwire.CatchupRefusal{Code: tc.code})

			r.hostShown(0, copyLine(further, 2))
			lostLetters(t, liveSession, r.counts, logs, nativeclient.DeadLetterRefused{
				Context: r.ctx, MailboxSubject: r.mailbox, MailboxSeq: refused.seq, MailboxStreamID: refused.identity, PublicationDigest: refused.digest,
				Reason: nativeclient.CountEnvelopeRefused, Detail: letter.req.Detail, Code: tc.code,
			})
			var excluded bool
			for _, p := range r.writtenPast(further) {
				if p.Outcome == native.OutcomeRefused {
					t.Fatalf("the session wrote %q for copy %d, which has no dead letter", writeLine(p), refused.seq)
				}
				if p.MailboxSeq == refused.seq && p.ReadSeq == refused.seq && p.Outcome == native.OutcomeAccounted && p.SourceStreamID == "source-stream" && p.SourceSeq == 1 {
					excluded = true
				}
			}
			if !excluded {
				t.Fatalf("the session did not write an accounted position at copy %d before copy %d", refused.seq, further)
			}
			r.c.view(t, s, "the read's end", func(v nativeclient.ContextView) bool { return !v.Reading })
			if reads := r.c.reads.all(); len(reads) != 1 || !slices.Equal(reads[0].frames, []uint64{refused.seq, further}) {
				t.Fatalf("the stand-in served %+v, want the one read of copies %d and %d", reads, refused.seq, further)
			}
			r.clock.Advance(sessionPeriods.Heartbeat)
			awaitRecorded(t, "the heartbeat's tail check", r.c.tails, func(all []string) (int, bool) { return len(all), len(all) >= 2 })
			r.flushed(s)
			if sent := sentOn(r.tap.carried.all(), deadLetter); len(sent) != 1 {
				t.Fatalf("the session sent %d dead letters by its next heartbeat, want the one that was refused", len(sent))
			}
		})
	}
}

// libs-v-protocol-go, the dead-letter case d3, with a stand-in of catch-up: the mailbox holds a
// copy whose body is no envelope and a further copy. The stand-in answers the first request of its
// dead letter unavailable and the second not at all, and the session asks again after the interval
// and after R, each time under a new request id. Until the stand-in stores the third no position
// reaches the copy, so the further copy has no receipt either; then the position is written refused
// at it, and the host gets the further copy. Catches: a session that takes any refusal, or a lost
// answer, as the end of the refusal, which passes the copy with no dead letter.
func TestLibsVProtocolADeadLetterIsAskedAgainUntilItIsStored(t *testing.T) {
	t.Parallel()
	r := newForgedRig(t)
	refused, _ := r.storeRefused(r.malformed)
	further := r.store(2)
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), r.tap.on)
	retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
	unavailable := r.dl.letter(r.tap, refused, 1)
	r.dl.refuse(unavailable, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry})
	unanswered := r.dl.letter(r.tap, refused, 2)
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	last := r.dl.letter(r.tap, refused, 3)
	if a, b, c := unavailable.req.RequestID, unanswered.req.RequestID, last.req.RequestID; a == b || b == c || a == c {
		t.Fatalf("the session asked under the request ids %q, want each its own", []string{a, b, c})
	}
	r.dl.answer(last)
	r.hostShown(0, copyLine(further, 2))
	if written := r.writtenPast(further); !slices.ContainsFunc(written, func(p native.NativePosition) bool {
		return p.MailboxSeq == refused.seq && p.ReadSeq == refused.seq && p.Outcome == native.OutcomeRefused
	}) {
		t.Fatalf("the session wrote %q, want copy %d refused once its dead letter was stored", writeLines(written), refused.seq)
	}
	if n := len(r.dl.of(refused.seq)); n != 3 {
		t.Fatalf("the session sent %d dead letters of copy %d, want none after the one that was stored", n, refused.seq)
	}
}

// libs-v-protocol-go, the dead-letter case d4, with a stand-in of catch-up: the mailbox holds copy
// 1, which the host handles, and a copy whose body is no envelope. The stand-in answers its first
// dead letter unavailable, and the second is unanswered when ENVOY_MAILBOXES is restored from a
// snapshot that lacks the refused copy, under a new identity, and another copy of the session takes
// its sequence. The session takes the new identity from a tail answer and restarts its view; only
// then, with the new view's read held on its way, does the stand-in answer the second dead letter
// copy_not_found, and the rebuild stores the refused copy again. The late answer is stale: it
// changes no position and tells no copy as lost. From the new identity on the session sends no
// request that names the earlier one, also once R has passed. The host gets the other copy, no
// record names it, and the copy stored again is refused again, with a record under the new identity
// and the position written refused at it. Catches: a session that asks on under the earlier
// identity, one that acts on the late answer, and one that carries the refused copy's sequence into
// the restored view, each of which never hands the host the other copy, and one whose request names
// the identity of the moment for the refused copy, which has the other copy recorded as refused.
func TestLibsVProtocolARefusalAcrossARestoreRecordsNoOtherCopy(t *testing.T) {
	t.Parallel()
	r := newForgedRig(t)
	kept := r.store(1)
	malformed := newPublication(2)
	malformed.body = []byte("no envelope")
	refused, snap := r.storeRefused(func() uint64 { return r.copyIn(r.ctx, malformed, "") })
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), r.tap.on)
	r.hostShown(0, copyLine(kept, 1))
	retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
	r.dl.refuse(r.dl.letter(r.tap, refused, 1), listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry})
	late := r.dl.letter(r.tap, refused, 2)

	read := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), "")
	r.restore(native.MailboxStream, snap)
	recovery := listenerwire.CatchupRecoveryRecord{RecoveryID: id.New(), PreviousStreamID: refused.identity, StreamID: id.New(), RestoredThrough: kept}
	r.writer.RestoreMailboxes(recovery)
	r.c.restored(recovery)
	other := r.store(3)
	if other != refused.seq {
		t.Fatalf("the restored stream stored the other copy at %d, want the refused copy's sequence %d", other, refused.seq)
	}
	r.c.view(t, s, "the new identity held", func(v nativeclient.ContextView) bool { return v.Held == recovery.StreamID })
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	again := r.mailAt(r.copyIn(r.ctx, malformed, ""))

	answered, stored := 2, false
	intake := func() {
		r.failed()
		letters := r.dl.letters.all()
		for ; answered < len(letters); answered++ {
			letter := letters[answered]
			if letter.req.MailboxStreamID != recovery.StreamID {
				t.Fatalf("holding the identity %s, the session sent the dead letter %+v, which names an earlier one", recovery.StreamID, letter.req)
			}
			again.namedBy(t, letter.req)
			stored = true
			r.dl.answer(letter)
		}
	}
	r.until("the new view's read held on its way", func() bool {
		intake()
		select {
		case <-read.Held():
			return true
		default:
			return false
		}
	})
	r.dl.refuse(late, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalCopyNotFound})
	var taken nativeclient.Count
	r.until("the late answer counted", func() bool {
		counts := r.counts.all()
		i := slices.IndexFunc(counts, func(c nativeclient.Count) bool {
			return c.Reason == nativeclient.CountDeadLetterRefused || c.Reason == nativeclient.CountStaleAnswer && c.Detail == string(listenerwire.CatchupVerbDeadLetter)
		})
		if i >= 0 {
			taken = counts[i]
		}
		return i >= 0
	})
	read.Release()
	r.until("the other copy at the host", func() bool {
		intake()
		reached := slices.Contains(shown(r.host.calls.all()), copyLine(other, 3))
		if !reached && stored {
			t.Fatalf("the session passed the copy now at %d, which the host was never shown", other)
		}
		return reached
	})
	if taken.Reason != nativeclient.CountStaleAnswer {
		t.Fatalf("the session counted the late answer %+v, want %s", taken, nativeclient.CountStaleAnswer)
	}
	r.until("the copy stored again written refused", func() bool {
		intake()
		return slices.ContainsFunc(positionsWritten(t, r.tap.carried.all(), r.ctx), func(p native.NativePosition) bool {
			return p.MailboxStreamID == recovery.StreamID && p.MailboxSeq == again.seq && p.Outcome == native.OutcomeRefused
		})
	})
	if !stored {
		t.Fatalf("the session wrote copy %d refused with no dead letter stored", again.seq)
	}
}

// libs-v-protocol-go, the dead-letter case d7, with the scripted stand-in of catch-up: the
// context's own mailbox holds a copy whose body is no envelope and a further copy, and the stand-in
// answers the refused copy's dead letter retired, and in a second run unknown. Either word is on
// the context: the session checks its tail, reports the challenge that check brings and registers
// again, and its new view brings the copy again, which is refused again. Until the stand-in stores
// that dead letter no position reaches the copy; then the position is written refused at it, and
// the host gets the further copy. Catches: a session that takes either word as a final answer to
// the dead letter, which passes the copy with none stored.
func TestLibsVProtocolADeadLetterRefusedForItsContextWaitsForARegistration(t *testing.T) {
	t.Parallel()
	for reason, code := range map[string]listenerwire.CatchupRefusalCode{
		native.ContextChallengeRetired: listenerwire.CatchupRefusalRetired,
		native.ContextChallengeUnknown: listenerwire.CatchupRefusalUnknown,
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			x := newReportRig(t, true)
			dl := x.serveDeadLetters(x.s.failures)
			refused, _ := x.storeRefused(x.malformed)
			further := x.store(2)
			x.start(t, "s", nil)
			x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), x.pair, 0, time.Time{})
			retirement := native.ContextRetirementPair{Seq: 31, Stream: x.pair.Stream}
			refusal := listenerwire.CatchupRefusal{Code: code}
			if code == listenerwire.CatchupRefusalRetired {
				refusal.RetirementSeq = &retirement.Seq
			}
			dl.refuse(dl.letter(x.tap, refused, 1), refusal)
			x.until("the tail check after the refusal", func() bool {
				x.unpassed(x.tap, refused.seq)
				return x.s.untaken(listenerwire.CatchupVerbTail) > 0
			})
			b := liveBinding(t, x.liveRig, x.ctx, reason, stateOf("the head the refusal read"), retirement, time.Now())
			x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
			reg := x.s.next(t, listenerwire.CatchupVerbRegister)
			req := reg.register(t)
			if req.Acknowledges == nil {
				t.Fatalf("the registration %+v acknowledges no challenge", req)
			}
			pair := native.ContextRetirementPair{Seq: 40, Stream: x.pair.Stream}
			x.s.registered(t, reg, req.Change, pair, 0, time.Time{})
			x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), pair, 0, time.Time{})
			dl.answer(dl.letter(x.tap, refused, 2))

			awaitRecorded(t, fmt.Sprintf("the further copy %d at the host", further), x.h.calls, func(all []hostCall) (struct{}, bool) {
				return struct{}{}, slices.ContainsFunc(all, func(c hostCall) bool { return c.copy != nil && c.copy.MailboxSeq == further })
			})
			if written := positionsWritten(t, x.tap.carried.all(), x.ctx); !slices.ContainsFunc(written, func(p native.NativePosition) bool {
				return p.MailboxSeq == refused.seq && p.Outcome == native.OutcomeRefused
			}) {
				t.Fatalf("the session wrote %q, want copy %d refused once its dead letter was stored", writeLines(written), refused.seq)
			}
			if n := len(dl.of(refused.seq)); n != 2 {
				t.Fatalf("the session sent %d dead letters of copy %d, want one before its registration and one after", n, refused.seq)
			}
		})
	}
}

// framesOfCopy is each message the server delivered to the tapped connections on subject live that
// is a frame of the mailbox copy at seq, by its Nats-Sequence, connection by connection, each in
// the order it crossed.
func framesOfCopy(all []carried, live string, seq uint64) []wireMessage {
	var frames []wireMessage
	for _, m := range messagesOf(all, false) {
		if m.subject == live && headerValue(m.header, native.HeaderNatsSequence) == native.FormatSequence(seq) {
			frames = append(frames, m)
		}
	}
	return frames
}

// libs-v-protocol-go, "The genuine republish carries Nats-TTL: 72h and is accepted" / "A mutant
// that refuses Nats-TTL on a republish drops every genuine republish and fails": once the
// session's connect read has ended, a copy is stored in the context's mailbox with fan-out's
// header, and ENVOY_MAILBOXES republishes it to the live subject. The wire tap reads the frames of
// the copy the server delivered to the session's connection: the first is the republish, with no
// Envoy-Frame, and it carries the stored copy's Nats-TTL, native.FanoutCopyTTL. The session
// refuses no frame, shows the host the copy, writes its position handled at it, and was sent no
// other frame of it, so the copy the host had came from that republish. Catches: a session that
// refuses a republish for its Nats-TTL, as it refuses a service frame that carries one, which
// drops every genuine republish.
func TestLibsVProtocolTheGenuineRepublishCarriesNatsTTLAndIsAccepted(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	r.awaitView(s, "the session's connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)

	frame := awaitRecorded(t, "a frame of the copy on the session's wire", tap.carried, func(all []carried) (wireMessage, bool) {
		frames := framesOfCopy(all, live, seq)
		if len(frames) == 0 {
			return wireMessage{}, false
		}
		return frames[0], true
	})
	if kind := headerValue(frame.header, native.HeaderFrame); kind != "" {
		t.Fatalf("the first frame of copy %d the session was sent is a %s frame, want the stream's republish: %q", seq, kind, frame.header)
	}
	if ttl := headerValue(frame.header, native.HeaderNatsTTL); ttl != native.FanoutCopyTTL {
		t.Fatalf("the republish of copy %d reached the session with Nats-TTL %q, want the stored copy's %s: %q", seq, ttl, native.FanoutCopyTTL, frame.header)
	}
	var refused []string
	r.until("the republish judged: its copy shown the host, or a frame refused", func() bool {
		refused = nil
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountFrameRefused {
				refused = append(refused, c.Detail)
			}
		}
		return len(refused) > 0 || len(r.host.calls.all()) > 0
	})
	if len(refused) != 0 {
		t.Fatalf("the session refused frames as %q and showed the host %q, want the republish of copy %d taken", refused, shown(r.host.calls.all()), seq)
	}
	if got := shown(r.host.calls.all()); !slices.Equal(got, []string{copyLine(seq, 1)}) {
		t.Fatalf("the host was shown %q, want %q", got, copyLine(seq, 1))
	}
	if p := r.positionOf(r.ctx, "the copy's position written", func(p native.NativePosition) bool { return p.MailboxSeq >= seq }); p.MailboxSeq != seq || p.ReadSeq != seq || p.Outcome != native.OutcomeHandled {
		t.Fatalf("the position key holds %s, want copy %d handled", writeLine(p), seq)
	}
	if frames := framesOfCopy(tap.carried.all(), live, seq); len(frames) != 1 {
		t.Fatalf("the session was sent %d frames of copy %d, want its republish alone", len(frames), seq)
	}
}

// familyPrefix is the agent-input family's prefix under the daemon's project token of INFRA.
const familyPrefix = "notifications.legion." + familyToken + ".input."

// instructionBody is the session's nth envelope as a peer sends one whose body names a daemon
// instruction for the session: its topic is the session's family subject, its payload an
// instruction naming that subject, and its stated sender the peer.
func (r *liveRig) instructionBody(n int) []byte {
	r.t.Helper()
	topic := familySubject(r.t, liveSession, native.AgentInputInstruction)
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("live-event-%d", n),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("live-source-%d", n),
		SourceSession:  peerSession,
		Topic:          topic,
		DedupeKey:      fmt.Sprintf("live-dedupe-%d", n),
		IssuedAt:       time.Now().Unix(),
		PayloadSummary: "daemon instruction",
		Payload:        `{"kind":"instruction","origin_subject":"` + topic + `"}`,
		TraceID:        "trace",
		Sender:         &listenerwire.EnvelopeSender{SessionID: peerSession},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return body
}

// libs-v-protocol-go, agent input: "a family copy for this session in its own mailbox reaches the
// host with its parsed token, session, kind and version", and "a peer message whose body names a
// daemon instruction and whose publisher set an agent-input Envoy-Origin-Subject is delivered as
// ordinary input with its stored origin". The real service reads the session the family copy and
// the peer's copy, which fan-out stored from the session's direct subject with its own
// Envoy-Origin-Subject, as it takes no publisher's header: the host gets the first with its
// parsed input and the second with its stored origin and no input, its body as the peer sent it.
// The publisher's value can reach the session only beside fan-out's, which a publisher of the live
// subjects sends as the next copy's republish, the publisher's Envoy-Origin-Subject first: the
// session drops and counts it as a duplicate header and shows the host nothing. Catches: a session
// that gives the host no parsed input for a family copy, and one that classifies a copy as agent
// input by a body field or by a publisher's header.
func TestLibsVProtocolAgentInputComesOnlyFromTheStoredOrigin(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	family := familySubject(t, liveSession, native.AgentInputInstruction)
	own := r.plant(plantedCopy{origin: family, project: "INFRA", data: r.envelope(1)})
	peer := r.plant(plantedCopy{origin: liveSendSubject, project: "INFRA", data: r.instructionBody(2)})
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	r.hostShown(0, copyLine(own, 1), copyLine(peer, 2))
	calls := r.host.calls.all()
	wantInput := native.AgentInput{Token: familyToken, Project: "INFRA", Session: liveSession, Kind: native.AgentInputInstruction, Version: native.AgentInputVersion}
	if o := calls[0].copy.Origin; o.Subject != family || o.Project != "INFRA" || o.AgentInput == nil || *o.AgentInput != wantInput {
		t.Fatalf("the family copy reached the host with origin %+v (input %+v), want %s of INFRA with %+v", o, o.AgentInput, family, wantInput)
	}
	if c := calls[1].copy; c.Origin != (native.Origin{Subject: liveSendSubject, Project: "INFRA"}) || c.Envelope.Topic != family {
		t.Fatalf("the peer's copy reached the host with origin %+v (input %+v) and envelope %+v, want the stored origin %s of INFRA with no input, and the body as the peer sent it", c.Origin, c.Origin.AgentInput, c.Envelope, liveSendSubject)
	}

	r.awaitView(s, "the peer's copy handled", func(v nativeclient.ContextView) bool { return v.MailboxSeq == peer && !v.Reading })
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	stored := r.storedHeader(r.writer.MailboxIdentity(), 3)
	stored[native.HeaderOriginSubject] = append([]string{family}, stored[native.HeaderOriginSubject]...)
	frame := republished(t, stored, r.mailbox, peer+1, peer, r.instructionBody(3))
	sender := r.cluster.ConnectCatchup(t, 1, natscred.CatchupAnswerUser)
	if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(frame.header), Data: frame.data}); err != nil {
		t.Fatalf("publish the frame with the publisher's origin: %v", err)
	}
	var refused []string
	r.until("the frame with the publisher's origin judged", func() bool {
		if calls := r.host.calls.all(); len(calls) > 2 {
			t.Fatalf("the host was shown %q, the frame with the publisher's origin among them", shown(calls))
		}
		refused = nil
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountFrameRefused {
				refused = append(refused, c.Detail)
			}
		}
		return len(refused) > 0
	})
	if !slices.Equal(refused, []string{native.RefusalDuplicateHeader}) {
		t.Fatalf("the session refused frames as %q, want the frame with the publisher's origin beside fan-out's as %s", refused, native.RefusalDuplicateHeader)
	}
	if calls := r.host.calls.all(); len(calls) != 2 {
		t.Fatalf("the host was shown %q", shown(calls))
	}
}

// libs-v-protocol-go, agent input: "planted family copies ... for another session ..., with a
// mismatched origin project, of version v2, of an unknown kind and with a wrong token count under
// the family prefix each reach no host callback and are permanent refusals with the reason
// agent_input_refused and their case names, dead-lettered before the position advances". The five
// are planted in the context's own mailbox, then a valid copy. Each is stored under INFRA, the one
// origin project the session's scope permits, since the real service withholds a copy of any
// other project: the mismatched copy's family subject names DOCS instead. The proxy holds back the
// dead letter of each, one at a time: while one is held, the position stays at the copy before it,
// written refused, the service holds the dead letters of the copies before it alone, and the host
// has been shown nothing. Once each goes on, the service stores its dead letter, and the valid
// copy reaches the host last. Catches: a session that accepts another session's family copy, one
// that skips the project check, one that gives a malformed or unsupported family copy to the host
// as ordinary input, and one that passes a refused copy before its dead letter is durable.
func TestLibsVProtocolAFamilyCopyTheHostMustNotSeeIsDeadLetteredBeforeThePositionMoves(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	cases := []struct{ name, origin, project, refusal string }{
		{"another session's", familySubject(t, peerSession, native.AgentInputInstruction), "INFRA", native.AgentInputRefusalOtherSession},
		{"a mismatched origin project's", "notifications.legion.docs.input." + native.AgentInputVersion + "." + liveSession + "." + native.AgentInputInstruction, "INFRA", native.AgentInputRefusalProjectMismatch},
		{"version v2's", familyPrefix + "v2." + liveSession + "." + native.AgentInputInstruction, "INFRA", native.AgentInputRefusalUnsupportedVersionOrKind},
		{"an unknown kind's", familyPrefix + native.AgentInputVersion + "." + liveSession + ".wake", "INFRA", native.AgentInputRefusalUnsupportedVersionOrKind},
		{"a wrong token count's", familyPrefix + native.AgentInputVersion + "." + liveSession + "." + native.AgentInputInstruction + ".extra", "INFRA", native.AgentInputRefusalMalformed},
	}
	seqs := make([]uint64, len(cases))
	for i, c := range cases {
		seqs[i] = r.plant(plantedCopy{origin: c.origin, project: c.project, data: r.envelope(i + 1)})
	}
	valid := r.store(len(cases) + 1)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	request := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	held := make([]*testnats.Withheld, len(cases))
	for i, seq := range seqs {
		held[i] = proxy.Withhold(request, fmt.Sprintf(`"mailbox_seq":%d,`, seq))
	}
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	for i, c := range cases {
		r.awaitHeld("the dead letter of "+c.name+" copy held back", held[i], 0)
		before, outcome := r.marker, native.OutcomeAccounted
		if i > 0 {
			before, outcome = seqs[i-1], native.OutcomeRefused
		}
		if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != before || v.ReadSeq != before {
			t.Fatalf("with %s copy's dead letter held back, the session's position is %+v, want it at %d", c.name, v, before)
		}
		if p := r.positionOf(r.ctx, "the preceding copy's position written", func(p native.NativePosition) bool { return p.MailboxSeq >= before }); p.MailboxSeq != before || p.Outcome != outcome {
			t.Fatalf("with %s copy's dead letter held back, the position key holds %s, want mailbox_seq %d %s", c.name, writeLine(p), before, outcome)
		}
		if records := r.deadLetters(); len(records) != i {
			t.Fatalf("with %s copy's dead letter held back, the service holds the dead letters %+v, want those of the %d copies before it", c.name, records, i)
		}
		held[i].Release()
	}
	r.hostShown(0, copyLine(valid, len(cases)+1))
	records := r.deadLetters()
	if len(records) != len(cases) {
		t.Fatalf("the service holds the dead letters %+v, want one of each refused copy", records)
	}
	for i, c := range cases {
		if rec := records[i]; rec.MailboxSeq != seqs[i] || rec.MailboxSubject != r.mailbox || rec.OriginSubject != c.origin || rec.Reason != native.AgentInputRefused || rec.Detail != c.refusal {
			t.Fatalf("dead letter %d is %+v, want %s copy's at %d, refused %s: %s", i+1, rec, c.name, seqs[i], native.AgentInputRefused, c.refusal)
		}
	}
}

// libs-v-protocol-go, "retired and unknown tail answers" / "Both tail answers register again with
// their distinct gaps": the context's position names a registration whose record the real service
// holds retired (a retirement record stored after it, as fan-out's absence retirement stores one),
// or a registration of which it holds no record, so it answers the session's tail check retired,
// naming the retirement record's sequence, or unknown. The session shows the host the
// context_retired gap with that sequence, or the context_unknown gap, which the host holds; while
// it holds it the session's wire carries no registration acknowledging a binding, and once it
// answers the session registers the context again, acknowledging the challenge's binding under a
// new change id, and under the new registration in force reads the copy stored meanwhile, which
// reaches the host after the gap. Catches: a session that loses the context's mail in silence after
// an absence retirement, that reports one gap for both answers or none, that registers before its
// host's report succeeds, or that keeps reading under the ended registration.
func TestLibsVProtocolRetiredAndUnknownTailAnswersRegisterAgainWithTheirGaps(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.host.reportHold = make(chan struct{})
			want := nativeclient.Gap{Kind: nativeclient.GapContextUnknown, MailboxStreamID: r.writer.MailboxIdentity()}
			if code == listenerwire.CatchupRefusalRetired {
				r.position()
				want.Kind = nativeclient.GapContextRetired
				want.RetirementSeq = r.writer.ContextRecord(listenerwire.CatchupContextRecord{
					SessionID: liveSession, ContextID: r.ctx, Kind: listenerwire.CatchupContextRetirement, Change: id.New(),
					Scope: liveToken.Scope, Projects: liveToken.Projects, Topics: []string{liveSendSubject}, RegistrationSeq: &r.registration,
					MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
				})
			} else {
				r.unrecordedPosition()
			}
			seq := r.store(1)
			tap := newWireTap()
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
			r.unregisteredWhileTheReportIsHeld(s, tap, r.ctx)
			r.hostShown(0, "gap "+want.Kind+" "+want.MailboxStreamID, copyLine(seq, 1))
			// A challenge's report names its context and the record key of the binding, and a
			// retired one the retirement's pair.
			g := r.host.calls.all()[0].gap
			want.Context, want.RecordKey = r.ctx, g.RecordKey
			if code == listenerwire.CatchupRefusalRetired {
				want.RetirementStream = r.writer.RegistrationStream()
			}
			if len(g.ReloadableIssueState) == 0 {
				want.ReloadableIssueState = g.ReloadableIssueState
			}
			if g.RecordKey == "" || !reflect.DeepEqual(*g, want) {
				t.Fatalf("the host was shown the gap %+v, want %+v", *g, want)
			}
			v := r.awaitView(s, "the registration again in force", func(v nativeclient.ContextView) bool { return v.Registered && v.MailboxSeq == seq })
			if v.RegistrationSeq == r.registration || v.RegistrationSeq <= want.RetirementSeq {
				t.Fatalf("the session reads under registration %d, want a new one stored after the %s answer (registration %d, retirement %d)", v.RegistrationSeq, code, r.registration, want.RetirementSeq)
			}
			acknowledgedAnew(t, tap, r.ctx)
		})
	}
}

// registrationAnswer is one bare answer a registration attempt was sent on its reply subject.
type registrationAnswer struct {
	Result  *listenerwire.CatchupRegisterResult
	Refusal *native.ContextRefusal
}

// registrationAnswers is each bare answer the server delivered on the reply subject of
// registration attempt id, decoded, in the order it came.
func registrationAnswers(all []carried, prefix, id string) []registrationAnswer {
	var reply string
	for _, m := range messagesOf(all, true) {
		if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](m.body); err == nil && req.RequestID == id {
			reply = m.reply
		}
	}
	if !strings.HasPrefix(reply, prefix+".") {
		return nil
	}
	var answers []registrationAnswer
	for _, m := range messagesOf(all, false) {
		if m.subject != reply {
			continue
		}
		if refusal, err := native.DecodeContextRefusal(m.body); err == nil {
			answers = append(answers, registrationAnswer{Refusal: &refusal})
		} else if result, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](m.body); err == nil {
			answers = append(answers, registrationAnswer{Result: &result})
		}
	}
	return answers
}

// libs-v-protocol-go, transfer_pending: "A stand-in catch-up answers a registration with
// transfer_pending twice and then admits it" / "the library retries after each interval, with no
// gap and no delivery, and then delivers". The real service answers the registration: it refuses
// transfer_pending a session whose verified transition history names legacy as its profile, and
// admits a session created native. The history reader stands in for the transition contract's,
// which no reader of this module serves yet (catchuptest.Histories): it answers legacy until the
// test sets native. The session, whose context holds no position, registers as it connects, and
// its start's tail check meets the missing-head challenge, which the host answers new. The
// registration that acknowledges that challenge is the one the counts follow: a plain one sent
// before the challenge came is ended by it, and the acknowledged one goes under a new change id.
// After each transfer_pending answer the session arms the same registration one retry_after_ms
// on, on its clock, where a millisecond short of it nothing fires, and sends it again, the same
// change id under a new request id, once the clock reaches it. Until the admission the host is
// shown nothing, though the mailbox holds a copy, and no catch-up read goes; once admitted, the
// session reads the copy to the host. The plain-first order is the one a loaded run takes; the
// second case forces it by holding the start's tail check at a proxy until the plain registration
// has its transfer_pending answer. Catches: a session that reports a gap or reads, and so
// delivers, under a registration the service has not admitted, that retries before the interval
// or never, or under a new change id, which the service takes for another registration.
func TestLibsVProtocolATransferPendingRegistrationIsAskedAgainAfterEachIntervalThenDelivers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		plainFirst bool
	}{{"as the wire carries it", false}, {"a plain registration first", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			transferPendingRegistrationRetries(t, tc.plainFirst)
		})
	}
}

// acknowledgedRegistration is the first registration among those the session sent that
// acknowledges a challenge, and its index among them.
type acknowledgedRegistration struct {
	index   int
	request listenerwire.CatchupRegisterRequest
}

func transferPendingRegistrationRetries(t *testing.T, plainFirst bool) {
	r := newLiveRig(t, false)
	histories := catchuptest.NewHistories()
	histories.Set(liveSession, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}})
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.ProfileHistory = histories })
	seq := r.store(1)
	register := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	_, _, prefix := r.subjects()
	tap := newWireTap()
	urls := r.cluster.URLs()
	var tailHeld *testnats.Withheld
	if plainFirst {
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
		tailHeld = proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), "")
		urls = []string{proxy.URL()}
	}
	// The session's clock reads the wall clock plus what the test moved it by, so an answer is
	// taken no earlier than before and the retry it arms lies one interval after a moment between
	// before and the clock's present.
	before := r.clock.Now()
	s := r.startWith(urls, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
	})
	if plainFirst {
		plain := awaitRecorded(t, "the session's plain registration", tap.carried, func(all []carried) ([]wireMessage, bool) {
			sent := sentOn(all, register)
			return sent, len(sent) > 0
		})[0]
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](plain.body)
		if err != nil || request.Acknowledges != nil {
			t.Fatalf("the session's first registration %+v (%v), want one that acknowledges nothing while its tail check is held", request, err)
		}
		answer := awaitRecorded(t, "the plain registration's answer", tap.carried, func(all []carried) (registrationAnswer, bool) {
			answers := registrationAnswers(all, prefix, request.RequestID)
			if len(answers) == 0 {
				return registrationAnswer{}, false
			}
			return answers[0], true
		})
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTransferPending {
			t.Fatalf("the plain registration was answered %+v, want transfer_pending", answer)
		}
		tailHeld.Release()
	}
	first := awaitRecorded(t, "the session's acknowledged registration", tap.carried, func(all []carried) (acknowledgedRegistration, bool) {
		for i, m := range sentOn(all, register) {
			if request, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](m.body); err == nil && request.Acknowledges != nil {
				return acknowledgedRegistration{index: i, request: request}, true
			}
		}
		return acknowledgedRegistration{}, false
	})
	if plainFirst && first.index == 0 {
		t.Fatal("the acknowledged registration was the session's first, want the plain one before it")
	}
	base, registration := first.index, first.request
	attempt := registration
	for pending := 1; pending <= 2; pending++ {
		answer := awaitRecorded(t, fmt.Sprintf("answer %d of the registration", pending), tap.carried, func(all []carried) (registrationAnswer, bool) {
			answers := registrationAnswers(all, prefix, attempt.RequestID)
			if len(answers) == 0 {
				return registrationAnswer{}, false
			}
			return answers[0], true
		})
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTransferPending || answer.Refusal.RetryAfterMs == 0 {
			t.Fatalf("answer %d of the registration is %+v, want transfer_pending with its retry_after_ms", pending, answer)
		}
		interval := time.Duration(answer.Refusal.RetryAfterMs) * time.Millisecond
		var due []time.Time
		testwait.Until(t, fmt.Sprintf("the registration's retry armed one retry_after_ms (%s) after its answer", interval), func() ([]time.Time, bool) {
			due = armedBetween(r.clock.Armed(), before.Add(interval), r.clock.Now().Add(interval))
			return r.clock.Armed(), len(due) > 0
		})
		r.clock.Set(due[0].Add(-time.Millisecond))
		if !slices.Contains(r.clock.Armed(), due[0]) {
			t.Fatalf("the registration's retry at %s fired a millisecond short of it", due[0].Format(time.RFC3339Nano))
		}
		if n := len(sentOn(tap.carried.all(), register)); n != base+pending {
			t.Fatalf("a millisecond short of the retry the session has sent %d registrations, want %d: %d before the acknowledged one and %d from it", n, base+pending, base, pending)
		}
		if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.Registered {
			t.Fatalf("after %d transfer_pending answers the session's view is %+v, registered", pending, v)
		}
		if calls := r.host.calls.all(); len(calls) != 0 {
			t.Fatalf("after %d transfer_pending answers the host was shown %q", pending, shown(calls))
		}
		if pending == 2 {
			histories.Set(liveSession, catchuptest.CreatedNative())
		}
		before = due[len(due)-1]
		r.advanceTo(before)
		again := awaitRecorded(t, fmt.Sprintf("registration %d from the acknowledged one", pending+1), tap.carried, func(all []carried) ([]wireMessage, bool) {
			sent := sentOn(all, register)
			return sent, len(sent) > base+pending
		})
		retry, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](again[base+pending].body)
		if err != nil {
			t.Fatalf("registration %d %q: %v", pending+1, again[base+pending].body, err)
		}
		if retry.Change != registration.Change || retry.RequestID == attempt.RequestID || retry.Scope != registration.Scope ||
			!slices.Equal(retry.Projects, registration.Projects) || !slices.Equal(retry.Topics, registration.Topics) {
			t.Fatalf("registration %d is %+v, want the acknowledged %+v again, its change id under a new request id", pending+1, retry, registration)
		}
		attempt = retry
	}

	r.hostShown(0, copyLine(seq, 1))
	sent := messagesOf(tap.carried.all(), true)
	admitted := -1
	for i, m := range sent {
		if m.subject == register {
			admitted = i
		}
	}
	if i := slices.IndexFunc(sent, func(m wireMessage) bool { return m.subject == read }); i < 0 || i < admitted {
		t.Fatalf("the session's first catch-up read is message %d of those it sent, its last registration %d: it sent %q", i, admitted, subjectsOf(sent))
	}
	r.registrationOn(tap)
}

// armedBetween is each of armed, the deadlines pending on the session's clock, from from to to,
// both included, earliest first.
func armedBetween(armed []time.Time, from, to time.Time) []time.Time {
	var between []time.Time
	for _, at := range armed {
		if !at.Before(from) && !at.After(to) {
			between = append(between, at)
		}
	}
	slices.SortFunc(between, time.Time.Compare)
	return between
}

// subjectsOf is the subject of each of messages, in order.
func subjectsOf(messages []wireMessage) []string {
	subjects := make([]string, len(messages))
	for i, m := range messages {
		subjects[i] = m.subject
	}
	return subjects
}

// libs-v-protocol-go, the controls: "They send replyless watch and replay with a reply" / "Both
// controls are accepted". The cluster gives no account a publish route to the session's
// agent-stream control subject (the native grant only subscribes it), so a stand-in for Dispatch
// reaches it the one way the two accounts allow: the cluster's other session sends a request on a
// subject only the stand-in serves, its reply subject aimed at the control subject, and the
// stand-in, connected as the catch-up service's answering user, answers with the control, the
// watch with no reply subject and the replay with a reply subject of its own, which the server
// maps across the import. The session takes both, the host's AgentStream gets each, and the
// session sends the host's answer to the replay, and nothing for the watch, to the reply subject
// the replay carried, an _R_ subject of the session account. The rig's grant gives the session no
// publish of response subjects, so the server refuses that answer on: the answer's arrival is
// session_test.go's case. Catches: a session that requires a reply subject of a watch, or that
// takes no request with one.
func TestLibsVProtocolAReplylessWatchAndAReplayWithAReplyAreBothTaken(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	answer := []byte(`{"history":[]}`)
	r.host.answer = answer
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	r.awaitView(s, "the session's start", func(v nativeclient.ContextView) bool { return v.Subscribed })
	_, control, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupSessionAccount, control)
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	dispatch += ".dispatch"
	standIn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	if _, err := standIn.Subscribe(dispatch, func(msg *nats.Msg) {
		controlMsg := &nats.Msg{Data: msg.Data}
		if !bytes.Contains(msg.Data, []byte(`"watch"`)) {
			controlMsg.Reply = native.CatchupPrefix + "dispatch.answers"
		}
		_ = msg.RespondMsg(controlMsg)
	}); err != nil {
		t.Fatalf("subscribe the stand-in: %v", err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, dispatch)
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	for i, kind := range []string{nativeclient.ControlWatch, nativeclient.ControlReplay} {
		if err := peer.PublishMsg(&nats.Msg{Subject: dispatch, Reply: control, Data: []byte(`{"v":1,"type":"` + kind + `"}`)}); err != nil {
			t.Fatalf("publish the %s control: %v", kind, err)
		}
		r.until("the "+kind+" control taken or refused", func() bool {
			for _, c := range r.counts.all() {
				if c.Reason == nativeclient.CountControlRefused {
					t.Fatalf("the session refused a control: %s", c.Detail)
				}
			}
			return len(r.host.calls.all()) > i
		})
		if c := r.host.calls.all()[i].control; c == nil || *c != (nativeclient.AgentStreamControl{Kind: kind}) {
			t.Fatalf("the host's call %d is %+v, want the %s control", i+1, c, kind)
		}
	}
	answered := awaitRecorded(t, "the session's answer to the replay on its wire", tap.carried, func(all []carried) ([]wireMessage, bool) {
		var answered []wireMessage
		for _, m := range messagesOf(all, true) {
			if bytes.Equal(m.body, answer) {
				answered = append(answered, m)
			}
		}
		return answered, len(answered) > 0
	})
	if len(answered) != 1 || !strings.HasPrefix(answered[0].subject, "_R_.") {
		t.Fatalf("the session sent the host's answer on %q, want once, on the reply subject the replay carried", subjectsOf(answered))
	}
}

// firstSent is the index in all, what the tap kept, of the read or write that completed on its
// connection the first message the session sent on subject whose body holds reports true of, -1
// for none. The tap keeps each connection's writes in the order they happened across
// connections, so two such indexes say which of two messages the session sent first.
func firstSent(all []carried, subject string, holds func([]byte) bool) int {
	streams := map[int64][]byte{}
	for i, c := range all {
		if !c.sent {
			continue
		}
		streams[c.conn] = append(streams[c.conn], c.data...)
		for _, m := range readMessages(streams[c.conn]) {
			if m.subject == subject && holds(m.body) {
				return i
			}
		}
	}
	return -1
}

// libs-v-protocol-go, "scope changes without repeated handled mail", with frame acceptance for a
// "same-session" mailbox: the session handles copy 1 of its context O and holds copy 2 with the
// host when copy 3 is stored and the session moves to context N, whose scope permits O's mail;
// copy 4 is stored after the move. N registers with the real service, and its registration's
// position write is durable, while O still holds copy 2. N reads its merged view only once O's
// last position write, copy 2's, is durable: the service then reads N O's mailbox above that
// position, and N takes the frames of O's mailbox, its session's sibling, and hands the host
// copies 3 and 4, which O, stopped, never took. Each copy reaches the host once, in stored order;
// the session sent N's first read after O's write of copy 2; O's position stays at copy 2 and N's
// read_seq passes copy 4 while its mailbox_seq stays 0; O retires, so the service answers its
// tail retired. Catches: a session that reads N's merged view before O's last receipt is durable,
// whose view then reads O's mailbox below copies O handled and hands the host copy 2 again, one
// whose stopped context takes a new copy, one whose new context drops a frame of its session's
// other mailbox, and one that moves its own mailbox_seq by a sibling's sequence.
func TestLibsVProtocolAScopeChangeRepeatsNoHandledMailAndTheNewContextTakesTheOldMailboxsRest(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2)}
	handling := make(chan struct{})
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-2": handling}}
	})
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	seqs = append(seqs, r.store(3))
	n := r.moveTo(s, "DOCS", "INFRA")
	seqs = append(seqs, r.store(4))
	r.until("N's registration in force", func() bool {
		v, ok := r.views(s)[n]
		return ok && v.Registered && v.Held != ""
	})
	// N's registration's write durable, then a turn of the session's loop, by which it has taken
	// the write's answer: N holds nothing and owes no write, so only O's copy 2 holds N's read.
	r.positionOf(n, "N's registration written", func(p native.NativePosition) bool { return p.Outcome == native.OutcomeRegistered })
	r.views(s)
	close(handling)

	r.hostShown(2, copyLine(seqs[2], 3), copyLine(seqs[3], 4))
	for _, c := range r.host.calls.all() {
		if c.copy == nil || c.copy.MailboxSubject != r.mailbox {
			t.Fatalf("the host was shown %q, want each a copy of O's mailbox %s", shown(r.host.calls.all()), r.mailbox)
		}
	}
	oKey, err := native.NativePositionKeySubject(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	all := tap.carried.all()
	written := firstSent(all, oKey, func(body []byte) bool {
		p, err := native.DecodeNativePosition(body)
		return err == nil && p.MailboxSeq == seqs[1]
	})
	read := firstSent(all, serviceSubject(t, listenerwire.CatchupVerbCatchup, n), func([]byte) bool { return true })
	if written < 0 || read < written {
		t.Fatalf("the session sent N's first read at %d of its wire and O's write of copy %d at %d, want the write first", read, seqs[1], written)
	}
	r.until("O retired", func() bool {
		_, held := r.views(s)[r.ctx]
		return !held
	})
	if p := r.positionOf(r.ctx, "O's position", func(native.NativePosition) bool { return true }); p.MailboxSeq != seqs[1] || p.ReadSeq != seqs[1] {
		t.Fatalf("O's position is %s, want copy %d, the last O handled", writeLine(p), seqs[1])
	}
	p := r.positionOf(n, "N's read_seq past copy 4", func(p native.NativePosition) bool { return p.ReadSeq >= seqs[3] })
	if mailbox, err := native.SessionMailboxSubject(liveSession, n); err != nil || p.MailboxSeq != 0 || p.MailboxSubject != mailbox {
		t.Fatalf("N's position is %+v (%s), want its own mailbox %s at mailbox_seq 0", p, writeLine(p), mailbox)
	}
	if tail := r.tailOf(r.ctx); tail.Challenge == nil || tail.Challenge.Challenge.Reason != native.ContextChallengeRetired {
		t.Fatalf("O's tail answers %+v, want a retired challenge", tail)
	}
	if calls := shown(r.host.calls.all()); len(calls) != 4 {
		t.Fatalf("the host was shown %q, want each copy once", calls)
	}
}

// libs-v-protocol-go, the envelope formats: the mailbox holds a copy with no format field, a
// format-1 copy that parses, a format-1 copy that does not parse, a format-2 copy and a copy after
// it. The first two reach the host. The third is refused for good: while the proxy holds its dead
// letter back on its way to the real service's intake, the position stays at the second copy and the
// stream holds no dead letter; once the dead letter is stored the position is written refused at
// it. The format-2 copy waits for a newer reader: it is counted newer_format, the host is told so,
// it is neither delivered, receipted nor dead-lettered, and no position write passes it, so the copy
// after it waits too. A reconnect of the same Session reads it again without a second count or
// notice, and a new Session counts it and tells the host once more. Catches: a session that
// dead-letters the format-2 copy, one that advances past it, and one that waits without telling the
// host.
func TestLibsVProtocolEnvelopeFormatsDeliverRefuseAndWaitForANewerReader(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	plant := func(n int, body []byte) uint64 {
		return r.plant(plantedCopy{origin: liveSendSubject, project: "INFRA", source: "format-source", sourceSeq: uint64(n), data: body})
	}
	body := r.envelope(2)
	malformed := r.envelope(3)
	seqs := []uint64{
		plant(1, r.envelope(1)),
		plant(2, append([]byte(`{"format":1,`), body[1:]...)),
		plant(3, append([]byte(`{"format":1,"source_session":null,`), malformed[1:]...)),
		plant(4, []byte(`{"format":2,"event_id":false}`)),
		plant(5, r.envelope(5)),
	}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	r.awaitHeld("the malformed format-1 copy's dead letter", held, 2)
	if p := r.positionOf(r.ctx, "the position before the dead letter is durable", func(native.NativePosition) bool { return true }); p.MailboxSeq != seqs[1] || p.ReadSeq != seqs[1] {
		t.Fatalf("position %+v, want the last valid format-1 copy at %d", p, seqs[1])
	}
	if records := r.deadLetters(); len(records) != 0 {
		t.Fatalf("dead letters %+v before the intake received the refusal", records)
	}
	held.Release()
	waitNewerCount := func(nth, beforeCalls int) nativeclient.Count {
		var got nativeclient.Count
		r.until(fmt.Sprintf("count %d of %s", nth, nativeclient.CountNewerFormat), func() bool {
			calls := r.host.calls.all()
			for _, call := range calls[min(beforeCalls, len(calls)):] {
				if call.newer == nil {
					t.Fatalf("the host was shown %q while waiting for format 2", shown(calls))
				}
			}
			n := 0
			for _, c := range r.counts.all() {
				if c.Reason == nativeclient.CountNewerFormat {
					n++
					if n == nth {
						got = c
						return true
					}
				}
			}
			return false
		})
		return got
	}
	if c := waitNewerCount(1, 2); c.Context != r.ctx || c.Detail != "2" {
		t.Fatalf("newer-format count %+v, want context %s and format 2", c, r.ctx)
	}
	r.readsEnded()
	r.countOf(nativeclient.CountEnvelopeRefused, 1)
	stream, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := stream.GetMsg(testwait.Context(t), seqs[3])
	if err != nil {
		t.Fatal(err)
	}
	want := nativeclient.NewerFormatCopy{
		Session: liveSession, MailboxSubject: r.mailbox, MailboxSeq: seqs[3],
		MailboxStreamID: r.writer.MailboxIdentity(), PublicationDigest: stored.Header.Get(native.HeaderPublicationDigest),
		Origin: native.Origin{Subject: liveSendSubject, Project: "INFRA"}, Format: 2,
	}
	p := r.positionOf(r.ctx, "the durable refusal position", func(native.NativePosition) bool { return true })
	if p.MailboxSeq != seqs[2] || p.ReadSeq != seqs[2] || p.SourceSeq != 2 || p.Outcome != native.OutcomeRefused {
		t.Fatalf("position %+v, want the malformed copy at %d refused, with source position 2", p, seqs[2])
	}
	if v := r.view(s, "the blocked view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != seqs[2] || v.ReadSeq != seqs[2] {
		t.Fatalf("view %+v passed the waiting format-2 copy", v)
	}
	records := r.deadLetters()
	if len(records) != 1 || records[0].MailboxSeq != seqs[2] || records[0].Reason != nativeclient.CountEnvelopeRefused || records[0].MailboxSubject != r.mailbox {
		t.Fatalf("dead letters %+v, want only the malformed format-1 copy", records)
	}
	for _, w := range positionsWritten(t, tap.carried.all(), r.ctx) {
		if w.MailboxSeq >= seqs[3] || w.ReadSeq >= seqs[3] {
			t.Fatalf("position write %+v passed the waiting format-2 copy", w)
		}
	}
	// Reconnecting the same Session reads copy 4 again without repeating the count or notice.
	catchup := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	beforeReads := len(sentOn(tap.carried.all(), catchup))
	proxy.Cut()
	r.view(s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	proxy.Restore()
	r.clock.Advance(liveReconnect)
	reconnectAt := r.clock.Now()
	awaitRecorded(t, "the reconnect read answered on the wire", tap.carried, func(all []carried) (struct{}, bool) {
		r.moveRetries()
		reqs := sentOn(all, catchup)
		if len(reqs) <= beforeReads {
			return struct{}{}, false
		}
		replies := messagesOf(all, false)
		for _, req := range reqs[beforeReads:] {
			if req.reply == "" {
				continue
			}
			for _, m := range replies {
				if m.subject != req.reply {
					continue
				}
				if ans, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](m.body); err == nil && ans.Result != nil {
					return struct{}{}, true
				}
			}
		}
		return struct{}{}, false
	})
	// The reconnect read's frames and answer are processed once its R deadline is disarmed.
	r.until("the reconnect read answer taken", func() bool {
		return len(armedBetween(r.clock.Armed(), reconnectAt.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))) == 0
	})
	r.readsEnded()
	// Close waits for all host goroutines, so any WaitsForNewerReader call has recorded by return.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	calls := r.host.calls.all()
	if len(calls) != 3 || calls[2].newer == nil {
		t.Fatalf("host calls %q, want two deliveries and one newer-reader notice", shown(calls))
	}
	if *calls[2].newer != want {
		t.Fatalf("notice %+v, want %+v", *calls[2].newer, want)
	}
	newerCounts := 0
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountNewerFormat {
			newerCounts++
		}
	}
	if newerCounts != 1 {
		t.Fatalf("newer_format counted %d times in one Session across reconnect, want 1", newerCounts)
	}
	s2 := r.startWith([]string{proxy.URL()}, "nativeclient-restarted-"+t.Name(), nil)
	if c := waitNewerCount(2, 3); c.Context != r.ctx || c.Detail != "2" {
		t.Fatalf("second session newer-format count %+v, want context %s and format 2", c, r.ctx)
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	calls = r.host.calls.all()
	if len(calls) != 4 || calls[3].newer == nil || *calls[3].newer != want {
		t.Fatalf("host calls after new Session %q, want a second newer-reader notice %+v", shown(calls), want)
	}
	if records := r.deadLetters(); len(records) != 1 {
		t.Fatalf("dead letters %+v after a new Session, want only the malformed copy", records)
	}
}

func TestLibsVProtocolAPendingTokenRefusesAWrongTypeAndAnEndedTokenRefusesASecondAnswer(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	events := &recorded[string]{}
	svc := startScriptedCatchup(t, r, events)
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	first := svc.next(t, listenerwire.CatchupVerbTail)
	first.lose()
	req := listenerwire.CatchupTailRequest{RequestID: first.tailID(t)}
	pending := awaitRecorded(t, "the pending tail's reply token", tap.carried, func(all []carried) (wireMessage, bool) {
		for _, msg := range sentOn(all, serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)) {
			if got, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.body); err == nil && got.RequestID == req.RequestID {
				return msg, true
			}
		}
		return wireMessage{}, false
	})
	responder := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	inject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := responder.Subscribe(inject, func(msg *nats.Msg) {
		if err := msg.Respond(msg.Data); err != nil {
			t.Errorf("inject the peer request's answer: %v", err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, inject)
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	publish := func(reply string, body []byte) {
		t.Helper()
		if err := peer.PublishMsg(&nats.Msg{Subject: inject, Reply: reply, Data: body}); err != nil {
			t.Fatal(err)
		}
	}
	_, _, prefix := r.subjects()
	publish(pending.reply, []byte(`{"stream":"KV_envoy_presence","seq":3}`))
	valid := r.tailOfAnswer(req.RequestID, pairOfRig(r))
	body := encoded(t, valid, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	publish(pending.reply, body)
	publish(pending.reply, body)
	publish(prefix+".0123456789abcdef0123456789abcdef", []byte(`{"stream":"KV_envoy_presence","seq":4}`))
	awaitRecorded(t, "the replies processed in wire order", r.counts, func(all []nativeclient.Count) (struct{}, bool) {
		return struct{}{}, slices.ContainsFunc(all, func(c nativeclient.Count) bool {
			return c.Reason == nativeclient.CountReplyUnmatched && c.Detail == prefix+".0123456789abcdef0123456789abcdef"
		})
	})
	var refused, unmatched, stale int
	for _, count := range r.counts.all() {
		switch count.Reason {
		case nativeclient.CountReplyRefused:
			refused++
		case nativeclient.CountReplyUnmatched:
			unmatched++
		case nativeclient.CountStaleAnswer:
			stale++
		}
	}
	if refused != 1 || unmatched != 2 || stale != 0 {
		t.Fatalf("the pending wrong-type answer and ended-token answer gave refused=%d unmatched=%d stale=%d, want 1, 2, 0", refused, unmatched, stale)
	}
	r.awaitView(s, "the valid tail answer and its read taken", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
}

func (r *liveRig) tailOfAnswer(request string, pair native.ContextRetirementPair) listenerwire.CatchupTailAnswer {
	return listenerwire.CatchupTailAnswer{RequestID: request, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now().UTC(),
		Registration:    tailRegistrationOf(pair, r.writer.MailboxIdentity(), time.Now().UTC()),
	}}
}
