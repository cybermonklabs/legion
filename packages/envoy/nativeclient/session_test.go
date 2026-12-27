package nativeclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The Session's own logic, on a fake connection and a fake clock: what it subscribes, which reply
// it takes, which control it takes, how it writes a position, how its timers and its reconnect run
// on its clock, how it ends and suspends, and how it puts a role request on the wire.

// A session subscribes exactly the context's live subject, the session's agent-stream control
// subject and the context's reply prefix, confirms its position at the revision it read before it
// tells the machine, and only then sends its tail request, under the reply prefix, and its
// presence. Catches: a session that subscribes one subject more (a wildcard of the session, a
// notification topic) or one less, that acts on a position it never confirmed, or that takes its
// replies on nats.go's own inbox.
func TestStartSubscribesItsThreeSubjectsAndConfirmsItsPositionBeforeItsTail(t *testing.T) {
	t.Parallel()
	start := activatedPosition(contextID(t, "scope-o"), 2)
	r := startSessionRig(t, start, nil)
	tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
	if got, want := r.link().subscribed(), []string{r.live, controlSubject(), r.replyPrefix + ".*"}; !slices.Equal(got, want) {
		t.Fatalf("the session subscribed %q, want exactly %q", got, want)
	}
	held, revision, stores := r.bucket.held(t)
	if stores != 1 || revision != 8 || held != *start {
		t.Fatalf("before its tail the bucket took %d stores, holding %+v at revision %d; want the position read at 7 written again once, at 8", stores, held, revision)
	}
	r.replyToken(tail.msg.Reply)
	if id := r.tailRequest(tail); len(id) != 32 {
		t.Fatalf("the tail request's id %q is not 128 bits of hex", id)
	}
	p := awaitRecorded(t, "the session's presence", r.presence, func(all []native.Presence) (native.Presence, bool) {
		if len(all) > 0 {
			return all[0], true
		}
		return native.Presence{}, false
	})
	if p.SessionID != session || p.ClientInstanceID != "instance-1" {
		t.Fatalf("the session wrote the presence %+v, want session %s's instance-1", p, session)
	}
	if got := r.s.Token(); got.AdmissionProfile != rigToken.AdmissionProfile || r.s.Context() != r.ctx {
		t.Fatalf("the session exposes token %+v and context %s, want %+v and %s", got, r.s.Context(), rigToken, r.ctx)
	}
}

// A reply is taken only on the token of a request in flight, only as the answer that request
// expects and only when it names the request's id; anything else under the reply prefix is dropped
// and counted, and the request still waits for its answer. Catches: a session that takes any
// message under its reply prefix as an answer (an injected publish acknowledgement among them),
// that takes an answer of another type or request, or that takes a second answer on a token
// already answered.
func TestAReplyIsTakenOnlyOnItsRequestsTokenAsTheAnswerItExpects(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
	pubAck := []byte(`{"stream":"KV_envoy_presence","seq":3}`)

	r.inject(&nats.Msg{Subject: r.replyPrefix + ".0123456789abcdef0123456789abcdef", Data: pubAck})
	if c := r.countOf(nativeclient.CountReplyUnmatched, 1); c.Context != r.ctx {
		t.Fatalf("the unmatched reply was counted for %s, not %s", c.Context, r.ctx)
	}
	r.inject(&nats.Msg{Subject: tail.msg.Reply, Data: pubAck})
	r.countOf(nativeclient.CountReplyRefused, 1)
	answerOn(r, tail, listenerwire.CatchupTailAnswer{
		RequestID: "ffffffffffffffffffffffffffffffff",
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 2, TailAt: t0, Registration: tailRegistration(streamA, t0)},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	r.countOf(nativeclient.CountReplyRefused, 2)

	r.answerTail(tail, 2)
	r.requestOf(listenerwire.CatchupVerbCatchup, 1)
	r.answerTail(tail, 2)
	r.countOf(nativeclient.CountReplyUnmatched, 2)
	if n := r.countsOf(nativeclient.CountStaleAnswer); n != 0 {
		t.Fatalf("the machine counted %d stale answers: a reply that named no request reached it", n)
	}
}

func TestSessionTailRestoreBoundaryControlsMarkerActivation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, through string
		// point is the marker that activates the context, of the markers of its pair at 2 and 3.
		point   uint64
		refused bool
	}{
		{name: "kept marker at boundary", through: "2", point: 3},
		{name: "refused tail then new identity", through: "2", point: 3, refused: true},
		{name: "present zero", through: "0", point: 2},
		{name: "absent", point: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 7), nil)
			tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
			if tc.refused {
				wait := uint64(1000)
				answerOn(r, tail, listenerwire.CatchupTailAnswer{
					RequestID: r.tailRequest(tail),
					Refusal:   &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait},
				}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
				r.clock.AwaitArmedAt(t, "the refused tail's retry", t0.Add(time.Second))
				view, err := r.s.View(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				if view.Held != "" || view.MailboxStreamID != streamA || view.MailboxSeq != 7 || len(r.host.calls.all()) != 0 {
					t.Fatalf("refused tail changed identity, position or host effects: view %+v, host %+v", view, r.host.calls.all())
				}
				r.clock.Advance(time.Second)
				tail = r.requestOf(listenerwire.CatchupVerbTail, 2)
			}
			r.inject(&nats.Msg{Subject: tail.msg.Reply, Data: restoredTailJSON(r.tailRequest(tail), tc.through)})
			read := r.catchupRequest(r.requestOf(listenerwire.CatchupVerbCatchup, 1))
			if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != streamB {
				t.Fatalf("restore read %+v, want read_seq 0 under %s", read, streamB)
			}
			for seq := uint64(2); seq <= tc.point; seq++ {
				last := seq - 1
				if seq == 2 {
					last = 0
				}
				r.frame(serviceFrame(t, registrationMarkerHeader(streamB, registrationSeq), r.mailbox, seq, streamB, read.RequestID, last, nil))
				testwait.Until(t, "the registration marker passed", func() (nativeclient.ContextView, bool) {
					v, err := r.s.View(testwait.Context(t))
					if err != nil {
						t.Fatal(err)
					}
					return v, v.ReadSeq >= seq
				})
				if point, known := r.activation(); known != (seq == tc.point) || known && point != tc.point {
					t.Fatalf("restored_through %q after marker %d: activation (%d,%t), want it at %d", tc.through, seq, point, known, tc.point)
				}
			}
		})
	}
}

func TestSessionTailRestoreRefusesMalformedBoundaryWithoutConsumingTheRequest(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"9007199254740992", "-1", "1.5", "null"} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 7), nil)
			tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
			r.inject(&nats.Msg{Subject: tail.msg.Reply, Data: restoredTailJSON(r.tailRequest(tail), raw)})
			r.answerTail(tail, 7)
			read := r.catchupRequest(r.requestOf(listenerwire.CatchupVerbCatchup, 1))
			if read.MailboxSeq == nil || *read.MailboxSeq != 7 || read.ReadSeq != nil {
				t.Fatalf("restored_through %s outside the sequence range or not a whole number was accepted: read %+v, want the corrected answer's mailbox_seq 7", raw, read)
			}
			var refused []nativeclient.Count
			for _, c := range r.counts.all() {
				if c.Reason == nativeclient.CountReplyRefused {
					refused = append(refused, c)
				}
			}
			if len(refused) != 1 || !strings.Contains(refused[0].Detail, native.RestoredThroughField) {
				t.Fatalf("restored_through %s: refused replies %+v, want one naming the boundary", raw, refused)
			}
			if calls := r.host.calls.all(); len(calls) != 0 {
				t.Fatalf("refused boundary reached the host: %+v", calls)
			}
		})
	}
}

// restoredTailJSON is a tail answer to request on streamB whose result's restored_through is the
// JSON text through, or absent for "": the codec writes the rest, and through goes in by hand, since
// the tests send texts the codec never writes.
func restoredTailJSON(request, through string) []byte {
	raw, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: request, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: streamB, TailSeq: 3, TailAt: t0, Registration: tailRegistration(streamA, t0),
	}})
	if err != nil {
		panic(err)
	}
	if through == "" {
		return raw
	}
	return bytes.Replace(raw, []byte(`"predecessor_mail":false`), []byte(`"predecessor_mail":false,"restored_through":`+through), 1)
}

// The agent-stream control subject takes a message with no reply subject only as the exact watch
// control, and a replay, history or interrupt request only with a reply subject. The host's answer
// to a request goes to its reply subject once, its answer to a watch goes nowhere, and a request
// with no reply subject is counted and reaches no host call. The session judges the controls in
// the order they come, so its host call for a request sent last comes after each refusal before
// it. Catches: a session that takes any message on its control subject (an injected publish
// acknowledgement), that requires a reply for watch, that takes a request with no reply subject or
// drops it uncounted, that loosens the control's shape, that answers a request twice or on another
// subject, or that publishes the host's answer to a watch.
func TestAControlIsTakenAsAReplylessWatchOrAsARequestWithAReply(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		data, reply string
		want        *nativeclient.AgentStreamControl
	}{
		{`{"v":1,"type":"watch"}`, "", &nativeclient.AgentStreamControl{Kind: nativeclient.ControlWatch}},
		{`{"v":1,"type":"watch"}`, "_INBOX.r", &nativeclient.AgentStreamControl{Kind: nativeclient.ControlWatch}},
		{`{"v":1,"type":"replay"}`, "_INBOX.r", &nativeclient.AgentStreamControl{Kind: nativeclient.ControlReplay}},
		{`{"v":1,"type":"history","before":"c1"}`, "_INBOX.r", &nativeclient.AgentStreamControl{Kind: nativeclient.ControlHistory, Before: "c1"}},
		{`{"v":1,"type":"interrupt","turnId":"turn-1"}`, "_INBOX.r", &nativeclient.AgentStreamControl{Kind: nativeclient.ControlInterrupt, TurnID: "turn-1"}},
		{`{"v":1,"type":"replay"}`, "", nil},
		{`{"v":1,"type":"history","before":"c1"}`, "", nil},
		{`{"stream":"KV_envoy_presence","seq":3}`, "", nil},
		{`{"v":1,"type":"watch","extra":true}`, "", nil},
		{`{"V":1,"TYPE":"watch"}`, "", nil},
		{`{"v":2,"type":"watch"}`, "", nil},
		{`{"v":1,"type":"history"}`, "_INBOX.r", nil},
		{`{"v":1,"type":"interrupt","turnId":""}`, "_INBOX.r", nil},
		{`{"v":1,"type":"watch"} {}`, "", nil},
		{``, "", nil},
	} {
		got, err := nativeclient.DecodeControl(&nats.Msg{Data: []byte(row.data), Reply: row.reply})
		switch {
		case row.want == nil && err == nil:
			t.Errorf("%s with reply %q decoded as %+v, want it refused", row.data, row.reply, got)
		case row.want != nil && (err != nil || got != *row.want):
			t.Errorf("%s with reply %q decoded as %+v (%v), want %+v", row.data, row.reply, got, err, *row.want)
		}
	}

	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.host.answer = []byte(`{"history":[]}`)
	const reply = "_INBOX.dispatch.replay"
	acknowledgement := []byte(`{"stream":"KV_envoy_presence","seq":3}`)
	replay := []byte(`{"v":1,"type":"replay"}`)
	replyless := &nats.Msg{Data: replay}
	sent := []*nats.Msg{{Data: acknowledgement}, replyless, {Data: []byte(`{"v":1,"type":"watch"}`)}, {Data: acknowledgement}, {Reply: reply, Data: replay}}
	for _, msg := range sent {
		msg.Subject = controlSubject()
		r.inject(msg)
	}
	r.hostCall(2)
	awaitRecorded(t, "the host's answer published", r.published, func(all []published) (published, bool) {
		i := slices.IndexFunc(all, func(p published) bool { return bytes.Equal(p.msg.Data, r.host.answer) })
		return published{}, i >= 0
	})
	// Close returns once each host call that the session started, and the publish after it, has
	// ended, and a publish that reached a closed connection is in afterClose, so the controls made no
	// call and no publish beyond what these read.
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range r.host.calls.all() {
		if c.control == nil {
			t.Fatalf("the host was shown %+v, want controls alone", c)
		}
		kinds = append(kinds, c.control.Kind)
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{nativeclient.ControlReplay, nativeclient.ControlWatch}) {
		t.Fatalf("the host was called for the controls %q, want the watch and the replay with a reply subject, once each", kinds)
	}
	var answers []string
	for _, p := range append(r.published.all(), r.afterClose.all()...) {
		if p.msg.Subject == reply || p.msg.Subject == "" || bytes.Equal(p.msg.Data, r.host.answer) {
			answers = append(answers, fmt.Sprintf("%s on %q", p.msg.Data, p.msg.Subject))
		}
	}
	if want := []string{fmt.Sprintf("%s on %q", r.host.answer, reply)}; !slices.Equal(answers, want) {
		t.Fatalf("the session published %q for the controls, want %q: the host's answer once, on the replay's reply subject, and nothing for the watch", answers, want)
	}
	var refused, want []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountControlRefused {
			refused = append(refused, c.Detail)
		}
	}
	for _, msg := range []*nats.Msg{sent[0], replyless, sent[3]} {
		if _, err := nativeclient.DecodeControl(msg); err != nil {
			want = append(want, err.Error())
		}
	}
	if !slices.Equal(refused, want) {
		t.Fatalf("the session counted the refused controls %q, want %q: the acknowledgement, the replay with no reply subject and the second acknowledgement, each once", refused, want)
	}
}

// Every position write is a compare-and-set on the revision the session holds: the first after
// the start at the revision its confirmation stored, each next at the revision the last stored. A
// write the bucket refuses because another writer moved the key reads the key again and goes again
// after Periods.Retry at the revision read. Catches: a session that writes without a revision, or
// at 0, which overwrites what another writer stored, or that never reads again after a refusal and
// so never writes again.
func TestAPositionWriteComparesAndSetsOnTheRevisionTheSessionHolds(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.connect(3, 3)
	first, revision, stores := r.positionAtLeast(3)
	if revision != 9 || stores != 2 || first.MailboxSeq != 3 || first.Outcome != native.OutcomeHandled {
		t.Fatalf("after copy 3 the bucket holds %+v at revision %d after %d stores; want mailbox_seq 3 handled at revision 9, the confirmation at 8 and this write", first, revision, stores)
	}

	foreign := *positionAt(r.ctx, 2, 2)
	foreign.Repeats = 99
	if moved := r.bucket.put(t, foreign); moved != 10 {
		t.Fatalf("the foreign write moved the key to %d, want 10", moved)
	}
	r.frame(r.liveCopyFor(4, 3))
	r.hostCall(2)
	if c := r.countOf(nativeclient.CountPositionConflict, 1); c.Detail != "revision 9" {
		t.Fatalf("the conflict names %q, want the revision the session held, 9", c.Detail)
	}
	if p, at, _ := r.bucket.held(t); at != 10 || p.Repeats != 99 {
		t.Fatalf("the refused write left %+v at %d, want the foreign write at 10", p, at)
	}
	r.clock.AwaitArmedAt(t, "the position write's retry", t0.Add(sessionPeriods.Retry))
	r.clock.Advance(sessionPeriods.Retry)
	p, at, _ := r.positionAtLeast(4)
	if at != 11 || p.MailboxSeq != 4 || p.Repeats == 99 {
		t.Fatalf("after the retry the bucket holds %+v at %d, want copy 4's position written at revision 10, stored at 11", p, at)
	}
}

// A position write of a context whose start read a record, refused because another writer moved
// the key, leaves the machine at its own position: the record the read after the refusal finds is
// no start for the machine to take in place of its own (PositionFound), so the machine holds copy
// 4's write for its retry. Catches: a session that hands the machine any record a refused write's
// read finds, so the context takes another writer's position, mailbox_seq 2 with 99 repeats, in
// place of its own after copy 4.
func TestARefusedWriteOfAContextThatStartedFromARecordKeepsTheMachinesPosition(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.connect(3, 3)
	r.positionAtLeast(3)
	foreign := *positionAt(r.ctx, 2, 2)
	foreign.Repeats = 99
	r.bucket.put(t, foreign)
	r.frame(r.liveCopyFor(4, 3))
	r.hostCall(2)
	r.countOf(nativeclient.CountPositionConflict, 1)
	v, err := r.s.View(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if v.MailboxSeq != 4 || v.ReadSeq != 4 || v.Repeats != 0 {
		t.Fatalf("after the refused write the machine holds mailbox_seq %d, read_seq %d and %d repeats; want its own position after copy 4, (4, 4) with no repeat, not the record the read found, (2, 2) with 99", v.MailboxSeq, v.ReadSeq, v.Repeats)
	}
}

// A position write whose answer was lost, though the bucket stored it, reads the key by its direct
// get and goes again at once on the revision its first attempt named: the bucket refuses that
// write, and the read, which found the first attempt's position, confirms it, so the machine is
// told it is durable and the bucket stores nothing more. Catches: a session that writes again
// before it reads, or on the revision it read, which stores the same position twice; one that
// waits for a retry period before it writes again; and one that never confirms the write and so
// stalls the context.
func TestAPositionWriteWhoseAnswerWasLostIsConfirmedByTheReadThatFollows(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.bucket.mu.Lock()
	r.bucket.loseAnswer = true
	r.bucket.mu.Unlock()
	r.connect(3, 3)
	if c := r.countOf(nativeclient.CountPositionConflict, 1); c.Detail != "revision 8" {
		t.Fatalf("the conflict names %q, want the revision copy 3's first attempt named, 8", c.Detail)
	}
	r.frame(r.liveCopyFor(4, 3))
	r.hostCall(2)
	p, at, stores := r.positionAtLeast(4)
	if p.MailboxSeq != 4 || at != 10 || stores != 3 {
		t.Fatalf("the bucket holds %+v at %d after %d stores; want copy 3's write stored once (9) and copy 4's next (10), after the confirmation (8)", p, at, stores)
	}
	want := []string{"read", "write at 7", "write at 8", "read", "write at 8", "write at 9"}
	if got := r.bucket.taken(); !slices.Equal(got, want) {
		t.Fatalf("the bucket took %q, want %q: the start's read and confirmation, copy 3's write whose answer was lost, the read after it, copy 3's write again on revision 8, which the bucket refuses, and copy 4's write", got, want)
	}
}

// The machine's timers and the session's own presence period run on the session's clock: the
// presence write comes again only when the clock reaches its period, and the heartbeat the machine
// arms fires only when the clock reaches it, its tail check going out then. Catches: a session
// that arms a timer or a period on the wall clock, so a test waits on a real period, or that drops
// the machine's timers.
func TestTheTimersAndPeriodsRunOnTheSessionsClock(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.connect(2)
	r.readDone()
	awaitRecorded(t, "the first presence write", r.presence, func(all []native.Presence) (int, bool) { return len(all), len(all) > 0 })
	awaitPresenceWritten(t, r.s)
	if n := len(r.presence.all()); n != 1 {
		t.Fatalf("the session wrote its presence %d times before its period, want once at its start", n)
	}
	r.clock.AwaitArmedAt(t, "the presence period", t0.Add(rigPresence))
	r.clock.Advance(rigPresence)
	awaitRecorded(t, "the second presence write", r.presence, func(all []native.Presence) (int, bool) { return len(all), len(all) == 2 })
	r.clock.AwaitArmedAt(t, "the heartbeat", t0.Add(sessionPeriods.Heartbeat))
	if n := len(r.published.all()); n != 2 {
		t.Fatalf("the session published %d requests before its heartbeat, want its tail and its read", n)
	}
	r.clock.Advance(sessionPeriods.Heartbeat - rigPresence)
	r.requestOf(listenerwire.CatchupVerbTail, 2)
}

// Each catch-up request id, and each reply subject's token, is 128 random bits as 32 lowercase hex
// characters, and 10,000 of them hold no repeat. Catches: an id derived from the session, the
// context and a counter, which another session can send first.
func TestRequestIDsAre128RandomBits(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool, 10000)
	for range 10000 {
		drawn := id.New()
		if len(drawn) != 32 || strings.Trim(drawn, "0123456789abcdef") != "" {
			t.Fatalf("the request id %q is not 32 lowercase hex characters", drawn)
		}
		if seen[drawn] {
			t.Fatalf("the request id %q came twice in 10,000", drawn)
		}
		seen[drawn] = true
	}
}

// A lost connection is dialled again after the reconnect period, on the session's clock; the new
// connection subscribes the same three subjects and the machine reads its tail again, and an
// answer to the old connection's request is dropped as one that names no request. Catches: a
// session that waits for nats.go to reconnect (it does not), that reconnects on the wall clock,
// that skips the tail read after a reconnect, or that takes an answer of the lost connection.
func TestALostConnectionIsDialledAgainAndReadsItsTailAgain(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	first := r.link()
	old := r.requestOf(listenerwire.CatchupVerbTail, 1)
	first.drop()
	r.clock.AwaitArmedAt(t, "the reconnect", t0.Add(rigReconnect))
	r.clock.Advance(rigReconnect)
	second := awaitRecorded(t, "the second connection", r.links, func(all []*fakeLink) (*fakeLink, bool) {
		if len(all) == 2 {
			return all[1], true
		}
		return nil, false
	})
	tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
	if tail.link != second {
		t.Fatal("the tail request after the reconnect went on the lost connection")
	}
	if got, want := second.subscribed(), []string{r.live, controlSubject(), r.replyPrefix + ".*"}; !slices.Equal(got, want) {
		t.Fatalf("the new connection subscribed %q, want %q", got, want)
	}
	stale, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(old), Result: &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: 2, TailAt: t0, Registration: tailRegistration(streamA, t0)}})
	if err != nil {
		t.Fatal(err)
	}
	r.inject(&nats.Msg{Subject: old.msg.Reply, Data: stale})
	r.countOf(nativeclient.CountReplyUnmatched, 1)
	r.answerTail(tail, 2)
	r.requestOf(listenerwire.CatchupVerbCatchup, 1)
}

// The session's end sends the retirement, asks again after an unavailable answer under the same
// change id and a new request id, reports both answers with their send and answer times on the
// session's clock, and closes the connection. Catches: a session end that hides an unavailable
// answer, that retries under a new change id, that returns before the final answer, or that leaves
// the connection open.
func TestEndSessionReportsEachRetirementAnswerAndCloses(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.requestOf(listenerwire.CatchupVerbTail, 1)
	ended := endOf(t, r.s)
	first := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	retry := uint64(1000)
	answerOn(r, first, native.ContextRefusal{Change: r.retireRequest(first).Change, Refused: native.ContextRefusalUnavailable, RetryAfterMs: retry}, native.EncodeContextRefusal)
	r.clock.AwaitArmedAt(t, "the retirement's retry", t0.Add(time.Second))
	r.clock.Advance(time.Second)
	second := r.requestOf(listenerwire.CatchupVerbRetire, 2)
	if a, b := r.retireRequest(first), r.retireRequest(second); a.Change != b.Change || a.RequestID == b.RequestID {
		t.Fatalf("the retirement went as %+v, then as %+v; want its change id again under a new request id", a, b)
	}
	answerOn(r, second, *retiredBy(r.retireRequest(second)), native.EncodeContextCommitAnswer)
	got := testwait.Receive(t, "the session's end", ended)
	if got.err != nil {
		t.Fatalf("EndSession: %v", got.err)
	}
	reports := got.report.Retirements
	if len(reports) != 2 || reports[0].Refusal == nil || reports[1].Result == nil ||
		!reports[0].SentAt.Equal(t0) || !reports[1].SentAt.Equal(t0.Add(time.Second)) || !reports[1].AnsweredAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("the end reported %+v, want the unavailable answer to the retirement sent at t0, then the result of the one sent a second later", reports)
	}
	if !r.link().isClosed() {
		t.Fatal("the session's end left its connection open")
	}
}

// registerRequest is registration request p as it decodes.
func (r *sessionRig) registerRequest(p published) listenerwire.CatchupRegisterRequest {
	r.t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](p.msg.Data)
	if err != nil {
		r.t.Fatalf("the registration request does not decode: %v", err)
	}
	return req
}

// positionStored waits until the bucket has taken stores stores, and returns the position it
// holds.
func (r *sessionRig) positionStored(stores int) native.NativePosition {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the bucket to take %d stores", stores), func() bool {
		r.bucket.mu.Lock()
		defer r.bucket.mu.Unlock()
		return r.bucket.stores >= stores
	})
	p, _, _ := r.bucket.held(r.t)
	return p
}

// samePosition says p is want, its accounted_at the same instant.
func samePosition(p, want native.NativePosition) bool {
	same := p.AccountedAt.Equal(want.AccountedAt)
	p.AccountedAt = want.AccountedAt
	return same && p == want
}

// A context with no position registers under a change id of 128 bits drawn from the session's
// random source; with no answer within R the same change goes again under a new request id, and an
// answer on the earlier attempt's reply subject is not taken. The commit answer of the retry puts
// the registration in force, and its first write, on the key the session's connection writes,
// carries outcome registered, mailbox_seq and read_seq 0, the empty source pair, the answer's first
// watermark and the registration_seq and registration_stream the commit answer names. Catches: a
// retry under a new change id, which the service stores as a second registration, a change id not
// drawn from the session's source, and a first write that lacks the registration_stream or takes
// its watermark from anything but the answer.
func TestARegistrationKeepsItsChangeIDAndItsCommitAnswerIsTheFirstWrite(t *testing.T) {
	t.Parallel()
	source := make([]byte, 16)
	for i := range source {
		source[i] = byte(i)
	}
	r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) {
		cfg.Random = bytes.NewReader(source)
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 20)
	first := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	r.clock.AwaitArmedAt(t, "the registration's answer wait", t0.Add(sessionPeriods.CatchupAnswer))
	r.clock.Advance(sessionPeriods.CatchupAnswer)
	second := r.requestOf(listenerwire.CatchupVerbRegister, 2)
	a, b := r.registerRequest(first), r.registerRequest(second)
	if a.Change != "000102030405060708090a0b0c0d0e0f" || b.Change != a.Change || b.RequestID == a.RequestID {
		t.Fatalf("the registration went as %+v, then as %+v; want the change id the session's source drew, again under a new request id", a, b)
	}
	commit := native.ContextCommitAnswer{
		Change: a.Change, Seq: 9, RegistrationSeq: 9, RegistrationStream: registrationStream,
		Watermark: native.ContextWatermark{Seq: 20, At: t0},
	}
	accountedAt := t0.Add(-time.Minute)
	answered := func(p published) {
		answerOn(r, p, listenerwire.CatchupRegisterResult{Commit: commit, MailboxStreamID: streamA, AccountedSeq: 18, AccountedAt: accountedAt},
			listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	}
	answered(first)
	r.countOf(nativeclient.CountReplyUnmatched, 1)
	answered(second)
	want := native.NativePosition{
		MailboxStreamID: streamA, MailboxSubject: r.mailbox, RegistrationSeq: 9, RegistrationStream: registrationStream,
		AccountedSeq: 18, AccountedAt: accountedAt, Outcome: native.OutcomeRegistered,
	}
	if p := r.positionStored(1); !samePosition(p, want) {
		t.Fatalf("the registration's first write stored %+v, want %+v", p, want)
	}
}

// A registration again, after a tail check's challenge and the host's report of it, whose commit
// answer names the registration_seq of the context's position under another registration_stream is
// a new registration: its write keeps none of the position's watermark or read_seq, only the
// answer's watermark, its registration_seq and registration_stream, read_seq 0 and the position's
// mailbox_seq and source pair. Catches: a library that binds the watermark to registration_seq
// alone, which takes such a registration for a retry of the position's and keeps its watermark.
func TestARegistrationUnderAnotherStreamTakesNoWatermarkOfThePosition(t *testing.T) {
	t.Parallel()
	start := activatedPosition(contextID(t, "scope-o"), 40)
	r := startSessionRig(t, start, nil)
	tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	answerOn(r, tail, listenerwire.CatchupTailAnswer{
		RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	if g := r.hostCall(1).gap; g == nil || g.Kind != nativeclient.GapContextUnknown || g.RecordKey != recordKeyOf(t, b) {
		t.Fatalf("the host was first shown %+v, want the challenge's context_unknown gap", r.hostCall(1))
	}
	if a := r.registerRequest(reg).Acknowledges; a == nil || !a.At.Equal(b.At) || a.State != b.State {
		t.Fatalf("the registration acknowledges %+v, want the challenge's binding %+v", a, b)
	}
	accountedAt := t0.Add(30 * time.Second)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{
		Commit: native.ContextCommitAnswer{
			Change: r.registerRequest(reg).Change, Seq: registrationSeq, RegistrationSeq: registrationSeq, RegistrationStream: restoredStream,
			Watermark: native.ContextWatermark{Seq: 40, At: t0},
		},
		MailboxStreamID: streamA, AccountedSeq: 35, AccountedAt: accountedAt,
	}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	want := *start
	want.RegistrationStream, want.ReadSeq, want.AccountedSeq, want.AccountedAt = restoredStream, 0, 35, accountedAt
	want.Outcome, want.Activated = native.OutcomeRegistered, false
	// The start's confirmation is the first store, the registration's write the second.
	if p := r.positionStored(2); !samePosition(p, want) {
		t.Fatalf("the registration again stored %+v, want %+v", p, want)
	}
}

// A suspension retires nothing: the session closes its connection with the context still
// registered. Catches: a suspension that sends a retirement.
func TestSuspendSendsNoRetirementAndClosesTheConnection(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.requestOf(listenerwire.CatchupVerbTail, 1)
	if err := r.s.Suspend(testwait.Context(t)); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if !r.link().isClosed() {
		t.Fatal("the suspension left the connection open")
	}
	retire, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRetire), session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.published.all() {
		if p.msg.Subject == retire {
			t.Fatal("the suspension sent a retirement")
		}
	}
	if _, err := r.s.View(testwait.Context(t)); err == nil {
		t.Fatal("a suspended session still answers View")
	}
}

// A suspension returns only once the session's teardown has ended: while the host still handles
// a copy, which holds the teardown, Suspend waits, and it returns once the host does, with the
// connection closed. Catches: a Suspend that returns while the session's connection, timers or
// host calls still run.
func TestSuspendReturnsOnlyOnceTheSessionsTeardownHasEnded(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.host.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(r.host.hold) })
	t.Cleanup(release)
	r.connect(3, 3)
	suspended := make(chan error, 1)
	go func() { suspended <- r.s.Suspend(testwait.Context(t)) }()
	testwait.Quiet(t, "Suspend while the host still handles a copy", suspended, 50*time.Millisecond,
		"the host call holds the teardown, and nothing the session does shows Suspend still waits for it")
	release()
	if err := testwait.Receive(t, "Suspend", suspended); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if !r.link().isClosed() {
		t.Fatal("Suspend returned with the connection open")
	}
}

// A session refuses, before it dials, a held role whose granted claim names another holder: another
// session, or this session at another client instance than its presence names.
// Catches: a session that reads role mailboxes under a lease another holder holds.
func TestStartRefusesAHeldRoleOfAnotherHolder(t *testing.T) {
	t.Parallel()
	for name, holder := range map[string]listenerwire.RoleClaimHolder{
		"another session":         {Session: "s2"},
		"another client instance": {Session: session, ClientInstanceID: "other-instance"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dialled := false
			held := nativeclient.HeldRole{Role: "triage", Claim: listenerwire.RoleClaimAnswer{Protocol: 1, Holder: holder, HolderGeneration: 1, HolderEpoch: 1,
				Projects: map[string]listenerwire.RoleClaimProject{"INFRA": {}}}}
			cfg := nativeclient.SessionConfig{
				Session: session,
				Token:   rigToken,
				Host:    newFakeHost(),
				Roles:   []nativeclient.HeldRole{held},
			}
			_, err := nativeclient.StartWith(testwait.Context(t), cfg, clocktest.New(t0), func(context.Context, string, func(), func(error)) (nativeclient.Link, error) {
				dialled = true
				return nil, errors.New("no connection")
			})
			if err == nil || !strings.Contains(err.Error(), "is held by session") || dialled {
				t.Fatalf("a session with %s's role started with %v, dialled %t; want it refused, naming the holder, before any dial", name, err, dialled)
			}
		})
	}
}

// A role receipt goes to the role service's receipt subject of the context, a lease read to its
// read subject, and an ordered role read to the context's role catch-up subject, each as its
// native body; the answer is taken only on the request's token, of its type and, for a receipt or
// a role read, naming its receipt_seq or its request. Catches: a request on another subject or
// body, or an answer of another request taken.
func TestRoleRequestsGoToTheRoleServiceAndTheirAnswersToTheMachine(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	request := native.RoleReceiptRequest{Role: "triage", Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 1, HolderEpoch: 2}
	if !nativeclient.Apply(r.s, nativeclient.SendReceipt{Context: r.ctx, Attempt: 1, Request: request}) {
		t.Fatal("the session took no effect")
	}
	receiptSubject, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	receipt := r.publishedOn(receiptSubject, 1)
	if want, _ := native.EncodeRoleReceiptRequest(request); string(receipt.msg.Data) != string(want) {
		t.Fatalf("the receipt's body is %s, want %s", receipt.msg.Data, want)
	}
	r.replyToken(receipt.msg.Reply)
	answerOn(r, receipt, native.RoleReceiptAnswer{Outcome: native.ReceiptOutcomeSuccess, ReceiptSeq: 31, Position: 31}, native.EncodeRoleReceiptAnswer)
	if c := r.countOf(nativeclient.CountReplyRefused, 1); c.Detail == "" {
		t.Fatal("the refused receipt answer names nothing")
	}
	answerOn(r, receipt, native.RoleReceiptAnswer{Outcome: native.ReceiptOutcomeSuccess, ReceiptSeq: 30, Position: 30}, native.EncodeRoleReceiptAnswer)
	if c := r.countOf(nativeclient.CountStaleAnswer, 1); c.Detail != "receipt" {
		t.Fatalf("the machine's first stale answer is %+v, want the receipt it holds none of", c)
	}

	read := native.RoleLeaseReadRequest{Role: "triage", Project: "INFRA"}
	if !nativeclient.Apply(r.s, nativeclient.ReadLease{Context: r.ctx, Attempt: 2, Request: read}) {
		t.Fatal("the session took no lease read")
	}
	readSubject, err := native.RoleSessionSubject(native.RoleSessionVerbRead, session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	lease := r.publishedOn(readSubject, 1)
	if want, _ := native.EncodeRoleLeaseReadRequest(read); string(lease.msg.Data) != string(want) {
		t.Fatalf("the lease read's body is %s, want %s", lease.msg.Data, want)
	}
	answerOn(r, lease, native.RoleLeaseRead{Result: native.LeaseResultNoLease}, native.EncodeRoleLeaseRead)
	if c := r.countOf(nativeclient.CountStaleAnswer, 2); c.Detail != "lease" {
		t.Fatalf("the machine's second stale answer is %+v, want the lease read", c)
	}

	role := native.RoleCatchupRequest{Request: "00000000000000000000000000000abc", Project: "INFRA", Role: "triage", Position: 10, MaxFrames: nativeclient.DefaultRolePageFrames, MaxBytes: nativeclient.DefaultRolePageBytes}
	if !nativeclient.Apply(r.s, nativeclient.SendRoleCatchup{Context: r.ctx, Request: role}) {
		t.Fatal("the session took no role read")
	}
	roleSubject, err := native.RoleCatchupSubject(session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	roleRead := r.publishedOn(roleSubject, 1)
	if want, _ := native.EncodeRoleCatchupRequest(role); string(roleRead.msg.Data) != string(want) {
		t.Fatalf("the role read's body is %s, want %s", roleRead.msg.Data, want)
	}
	other := role
	other.Request = "00000000000000000000000000000abd"
	answerOn(r, roleRead, native.RoleCatchupAnswer{Request: other.Request, MailboxStreamID: streamA, LastSeq: 10}, func(a native.RoleCatchupAnswer) ([]byte, error) {
		return native.EncodeRoleCatchupAnswer(a, other)
	})
	if c := r.countOf(nativeclient.CountReplyRefused, 2); !strings.HasPrefix(c.Detail, "role:") {
		t.Fatalf("the second refused answer is %+v, want the role read's answer naming another request", c)
	}
	answerOn(r, roleRead, native.RoleCatchupAnswer{Request: role.Request, MailboxStreamID: streamA, LastSeq: 10}, func(a native.RoleCatchupAnswer) ([]byte, error) {
		return native.EncodeRoleCatchupAnswer(a, role)
	})
	if c := r.countOf(nativeclient.CountStaleAnswer, 3); c.Detail != "role" {
		t.Fatalf("the machine's third stale answer is %+v, want the role read it holds none of", c)
	}
}

// HoldRole takes only a granted claim's canonical answer whose holder is this session at its
// presence's client instance: an answer missing a field of its holder or of a project, or naming
// another session or client instance, is refused and holds nothing. A canonical answer holds the
// role's mailbox with the handled position and the expiry floor it names, kept apart; one whose
// integers are spelled as decimals or exponents is read by value, as the shared decoder reads it,
// and a later answer at the same pair that names no project gives that mailbox up. Catches: a
// session that reads a claim through a codec of its own, takes another holder's lease, reads a
// missing bound as 0, makes one bound of the two, or keeps a mailbox the claim no longer names.
func TestHoldRoleTakesOnlyTheCanonicalClaimOfThisHolder(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	claim := func(holder, projects string) []byte {
		return []byte(`{"protocol":1,"holder":` + holder + `,"holder_generation":1,"holder_epoch":7,"projects":` + projects + `}`)
	}
	mine := fmt.Sprintf(`{"session":%q,"client_instance_id":"instance-1"}`, session)
	infra := `{"INFRA":{"handled_position":10,"expiry_floor":20}}`
	view := func() (nativeclient.RoleView, bool) {
		t.Helper()
		v, held, err := nativeclient.SessionRoleView(testwait.Context(t), r.s, r.ctx, "INFRA", "triage")
		if err != nil {
			t.Fatalf("the session's role view: %v", err)
		}
		return v, held
	}
	for name, answer := range map[string][]byte{
		"a holder without client_instance_id": claim(fmt.Sprintf(`{"session":%q}`, session), infra),
		"a project without handled_position":  claim(mine, `{"INFRA":{"expiry_floor":20}}`),
		"a project without expiry_floor":      claim(mine, `{"INFRA":{"handled_position":10}}`),
		"another session":                     claim(`{"session":"s2","client_instance_id":"instance-1"}`, infra),
		"another client instance":             claim(fmt.Sprintf(`{"session":%q,"client_instance_id":"instance-2"}`, session), infra),
	} {
		if err := r.s.HoldRole(testwait.Context(t), r.ctx, "triage", answer); err == nil {
			t.Errorf("HoldRole took %s", name)
		}
	}
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, "triage.a", claim(mine, infra)); err == nil {
		t.Error("HoldRole took a role that is no subject token")
	}
	if v, held := view(); held {
		t.Fatalf("after the refused claims the role's mailbox is held: %+v", v)
	}
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, "triage", claim(mine, infra)); err != nil {
		t.Fatalf("HoldRole of the canonical claim: %v", err)
	}
	if v, held := view(); !held || v.HolderGeneration != 1 || v.HolderEpoch != 7 || v.Committed != 10 || v.Passed != 10 || v.ExpiryFloor != 20 {
		t.Fatalf("role view %+v (held %t), want the pair (1, 7) with handled position 10 and expiry floor 20 apart", v, held)
	}
	spelled := `{"protocol":1.0,"holder":` + mine + `,"holder_generation":1e0,"holder_epoch":7.0,"projects":{"INFRA":{"handled_position":1.1e1,"expiry_floor":21.0}}}`
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, "triage", []byte(spelled)); err != nil {
		t.Fatalf("HoldRole of a claim whose integers are spelled as decimals and exponents: %v", err)
	}
	if v, held := view(); !held || v.HolderGeneration != 1 || v.HolderEpoch != 7 || v.Committed != 11 || v.Passed != 11 || v.ExpiryFloor != 21 {
		t.Fatalf("role view %+v (held %t), want the same pair raised to handled position 11 and expiry floor 21", v, held)
	}
	if err := r.s.HoldRole(testwait.Context(t), r.ctx, "triage", claim(mine, `{}`)); err != nil {
		t.Fatalf("HoldRole of a claim that names no project: %v", err)
	}
	if v, held := view(); held {
		t.Fatalf("role view %+v after a claim that names no project, want the mailbox given up", v)
	}
}

// HoldRole refuses a grant in a context that would never read under it, holds nothing and sends no
// role read, and returns the error Follow returns there: ErrContextLeaving while a scope change
// stops the context, here with its retirement in flight, an error naming the context once it has
// retired and closed, the service's refusal once it refused the context's registration for good,
// and ErrEnding once the session's end began. Catches: a HoldRole that returns nil for a hold the
// machine takes and never reads, so the host believes that it holds a role whose stored copies
// nobody brings.
func TestHoldRoleRefusesAGrantItsContextWouldNeverRead(t *testing.T) {
	t.Parallel()
	settled := func(t *testing.T) *sessionRig {
		t.Helper()
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
		r.connect(2)
		r.readDone()
		return r
	}
	// leaving is a rig whose context a scope change stops, and the retirement that context sent once
	// the new context's registration was in force.
	leaving := func(t *testing.T) (*sessionRig, published) {
		t.Helper()
		r := settled(t)
		n, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
		if err != nil {
			t.Fatalf("ChangeScope: %v", err)
		}
		r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, n), 1), 2)
		reg := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, n), 1)
		answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 2, t0), MailboxStreamID: streamA, AccountedSeq: 2, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
		return r, r.requestOf(listenerwire.CatchupVerbRetire, 1)
	}
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) *sessionRig
		want  func(cid string, err error) bool
	}{{
		name:  "a context a scope change stops",
		start: func(t *testing.T) *sessionRig { r, _ := leaving(t); return r },
		want:  func(_ string, err error) bool { return errors.Is(err, nativeclient.ErrContextLeaving) },
	}, {
		name: "a context that retired and closed",
		start: func(t *testing.T) *sessionRig {
			r, retire := leaving(t)
			answerOn(r, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
			testwait.Until(t, "the old context's connection to close", func() (bool, bool) { return retire.link.isClosed(), retire.link.isClosed() })
			return r
		},
		want: func(cid string, err error) bool {
			return err != nil && strings.Contains(err.Error(), "holds no context "+cid)
		},
	}, {
		name: "a context whose registration was refused for good",
		start: func(t *testing.T) *sessionRig {
			r := startSessionRig(t, nil, nil)
			reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
			reg.link.in <- &nats.Msg{Subject: reg.msg.Reply, Header: nats.Header{"Nats-Service-Error-Code": {"400"}, "Nats-Service-Error": {"bad_request"}}}
			r.countOf(nativeclient.CountRefusal, 1)
			return r
		},
		want: func(_ string, err error) bool {
			var refused *nativeclient.ServiceRefused
			return errors.As(err, &refused) && refused.Code == "bad_request"
		},
	}, {
		name: "a session that is ending",
		start: func(t *testing.T) *sessionRig {
			r := settled(t)
			endOf(t, r.s)
			r.requestOf(listenerwire.CatchupVerbRetire, 1)
			return r
		},
		want: func(_ string, err error) bool { return errors.Is(err, nativeclient.ErrEnding) },
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tc.start(t)
			err := r.s.HoldRole(testwait.Context(t), r.ctx, reasonsRole, triageClaim(map[string]uint64{projectA: 10}))
			if !tc.want(r.ctx, err) {
				t.Fatalf("HoldRole returned %v, want the refusal that names why the context takes no hold", err)
			}
			if follow := r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}); follow == nil || follow.Error() != err.Error() {
				t.Fatalf("Follow returned %v in the context whose hold was refused with %v, want one answer from both", follow, err)
			}
			if v, held, err := nativeclient.SessionRoleView(testwait.Context(t), r.s, r.ctx, projectA, reasonsRole); err != nil || held {
				t.Fatalf("after the refused hold the role view is %+v (held %t, %v), want no hold", v, held, err)
			}
			reads, err := native.RoleCatchupSubject(session, r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(r.published.all(), func(p published) bool { return p.msg.Subject == reads }) {
				t.Fatal("the refused hold sent a role read")
			}
		})
	}
}

// sessionRoleRead is an ordered role read the session published, as it decodes.
type sessionRoleRead struct {
	p   published
	req native.RoleCatchupRequest
}

// roleReadOf waits for the nth (from 1) ordered role read the session publishes.
func (r *sessionRig) roleReadOf(nth int) sessionRoleRead {
	r.t.Helper()
	subject, err := native.RoleCatchupSubject(session, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	p := r.publishedOn(subject, nth)
	req, err := native.DecodeRoleCatchupRequest(p.msg.Data)
	if err != nil {
		r.t.Fatalf("role read %d does not decode: %v", nth, err)
	}
	return sessionRoleRead{p: p, req: req}
}

// answerRoleRead puts a, as the canonical codec writes the answer to req, on read on's reply
// subject.
func (r *sessionRig) answerRoleRead(on published, a native.RoleCatchupAnswer, req native.RoleCatchupRequest) {
	r.t.Helper()
	answerOn(r, on, a, func(a native.RoleCatchupAnswer) ([]byte, error) { return native.EncodeRoleCatchupAnswer(a, req) })
}

// roleReading says the session's role mailbox of project and role triage reads in order.
func (r *sessionRig) roleReading(project string) bool {
	r.t.Helper()
	v, held, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, r.ctx, project, "triage")
	if err != nil || !held {
		r.t.Fatalf("the session's view of role mailbox %s: held %t, %v", project, held, err)
	}
	return v.Reading
}

// heldTriage is role triage held by the rig's session at (1, 7), each project at its position.
func heldTriage(positions map[string]uint64) nativeclient.HeldRole {
	projects := map[string]listenerwire.RoleClaimProject{}
	for project, position := range positions {
		projects[project] = listenerwire.RoleClaimProject{HandledPosition: position, ExpiryFloor: position}
	}
	return nativeclient.HeldRole{Role: "triage", Claim: listenerwire.RoleClaimAnswer{Protocol: 1,
		Holder: listenerwire.RoleClaimHolder{Session: session, ClientInstanceID: "instance-1"}, HolderGeneration: 1, HolderEpoch: 7, Projects: projects}}
}

// Each held role mailbox reads under a request slot of its own beside the context's own read, and
// an answer reaches the machine only on its read's own token, naming that read's request, in the
// role read's form and at or above its requested position: the other mailbox's answer on that
// token, an own-mailbox answer, and a last_seq below the position are refused and leave every read
// pending. Each right answer completes its own mailbox's read alone. A read sent again in a
// mailbox's slot ends its earlier token, whose late answer then names no request. Catches: a
// session that keys a role read's slot by kind, so one mailbox's read ends another's or the
// context's own; takes an answer of another request or form; or lets an ended token's answer reach
// the machine.
func TestARoleReadAnswerReachesOnlyItsOwnPendingMailbox(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{heldTriage(map[string]uint64{"DOCS": 4, "INFRA": 10, "OPS": 6})}
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 2)
	own := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
	reads := map[string]sessionRoleRead{}
	for n := 1; n <= 3; n++ {
		read := r.roleReadOf(n)
		reads[read.req.Project] = read
	}
	docs, infra, ops := reads["DOCS"], reads["INFRA"], reads["OPS"]
	if docs.req.Position != 4 || infra.req.Position != 10 || ops.req.Position != 6 || docs.p.msg.Reply == infra.p.msg.Reply || ops.p.msg.Reply == infra.p.msg.Reply {
		t.Fatalf("role reads %+v, %+v, %+v; want DOCS from 4, INFRA from 10 and OPS from 6 on separate reply subjects", docs.req, infra.req, ops.req)
	}

	r.answerRoleRead(infra.p, native.RoleCatchupAnswer{Request: docs.req.Request, MailboxStreamID: streamA, LastSeq: 4}, docs.req)
	r.countOf(nativeclient.CountReplyRefused, 1)
	answerOn(r, infra.p, listenerwire.CatchupCatchupAnswer{RequestID: infra.req.Request, Result: &listenerwire.CatchupFramesResult{
		MailboxStreamID: streamA, TailSeq: 10, TailAt: r.clock.Now(), LastFrameSeq: 10,
	}}, listenerwire.EncodeCatchup[listenerwire.CatchupCatchupAnswer])
	r.countOf(nativeclient.CountReplyRefused, 2)
	below := infra.req
	below.Position = 0
	r.answerRoleRead(infra.p, native.RoleCatchupAnswer{Request: infra.req.Request, MailboxStreamID: streamA, LastSeq: 9}, below)
	if c := r.countOf(nativeclient.CountReplyRefused, 3); !strings.Contains(c.Detail, "below the requested position") {
		t.Fatalf("the third refused answer is %+v, want the last_seq below INFRA's requested position", c)
	}
	if v, err := r.s.View(testwait.Context(t)); err != nil || !v.Reading || !r.roleReading("INFRA") || !r.roleReading("DOCS") || !r.roleReading("OPS") {
		t.Fatalf("after the refused answers the context reads %t (%v), INFRA %t, DOCS %t and OPS %t; want every read pending", v.Reading, err, r.roleReading("INFRA"), r.roleReading("DOCS"), r.roleReading("OPS"))
	}

	r.answerRoleRead(infra.p, native.RoleCatchupAnswer{Request: infra.req.Request, MailboxStreamID: streamA, LastSeq: 10}, infra.req)
	testwait.Until(t, "INFRA's read to end", func() (bool, bool) { return r.roleReading("INFRA"), !r.roleReading("INFRA") })
	if v, err := r.s.View(testwait.Context(t)); err != nil || !v.Reading || !r.roleReading("DOCS") {
		t.Fatalf("after INFRA's answer the context reads %t (%v) and DOCS %t; want both still pending", v.Reading, err, r.roleReading("DOCS"))
	}
	r.answerRoleRead(docs.p, native.RoleCatchupAnswer{Request: docs.req.Request, MailboxStreamID: streamA, LastSeq: 4}, docs.req)
	testwait.Until(t, "DOCS's first read to end", func() (bool, bool) {
		reading := r.roleReading("DOCS")
		return reading, !reading
	})
	r.read(own, 2)
	r.readDone()
	if !r.roleReading("OPS") {
		t.Fatal("another mailbox's answer ended OPS's role read")
	}

	r.clock.Advance(sessionPeriods.CatchupAnswer)
	retry := r.clock.Now().Add(sessionPeriods.Retry)
	r.clock.AwaitArmedAt(t, "OPS's read again from where it started, after its retry period", retry)
	for _, p := range r.published.all() {
		if p.msg.Subject == ops.p.msg.Subject && p.msg.Reply != ops.p.msg.Reply && p.msg.Reply != docs.p.msg.Reply && p.msg.Reply != infra.p.msg.Reply {
			t.Fatalf("OPS's read went again on %s before its retry period", p.msg.Reply)
		}
	}
	r.clock.Set(retry)
	again := r.roleReadOf(4)
	if again.req.Project != "OPS" || again.req.Position != 6 || again.req.Request == ops.req.Request {
		t.Fatalf("role read %+v after OPS's read went unanswered, want OPS again from 6 under a new request id", again.req)
	}
	r.answerRoleRead(ops.p, native.RoleCatchupAnswer{Request: ops.req.Request, MailboxStreamID: streamA, LastSeq: 6}, ops.req)
	r.countOf(nativeclient.CountReplyUnmatched, 1)
	if !r.roleReading("OPS") {
		t.Fatal("the ended token's answer ended OPS's read")
	}
	r.answerRoleRead(again.p, native.RoleCatchupAnswer{Request: again.req.Request, MailboxStreamID: streamA, LastSeq: 6}, again.req)
	testwait.Until(t, "OPS's read to end", func() (bool, bool) {
		reading := r.roleReading("OPS")
		return reading, !reading
	})
	if n := r.countsOf(nativeclient.CountStaleAnswer); n != 0 {
		t.Fatalf("the machine took %d answers that named no read of it", n)
	}
}

// A role read that no responder took is a local failure of that mailbox's read: the mailbox asks
// again after Periods.Retry under a new request id, and the context's own read stays pending and
// is not sent again. Catches: a session that takes the role read's failure for a failure of the
// context's own read, or leaves the mailbox unread.
func TestARoleReadNoResponderTookIsAskedAgainForItsMailboxAlone(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Roles = []nativeclient.HeldRole{heldTriage(map[string]uint64{"INFRA": 10})}
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 2)
	own := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
	first := r.roleReadOf(1)
	select {
	case first.p.link.in <- &nats.Msg{Subject: first.p.msg.Reply, Header: nats.Header{"Status": []string{"503"}}}:
	default:
		t.Fatal("the fake connection's buffer is full")
	}
	if c := r.countOf(nativeclient.CountNoResponders, 1); c.Detail != "role" {
		t.Fatalf("count %+v, want the role read no responder took", c)
	}
	retry := r.clock.Now().Add(sessionPeriods.Retry)
	r.clock.AwaitArmedAt(t, "the role read's retry", retry)
	r.clock.Set(retry)
	second := r.roleReadOf(2)
	if second.req.Project != "INFRA" || second.req.Position != 10 || second.req.Request == first.req.Request {
		t.Fatalf("role read %+v after no responder took %+v, want INFRA again from 10 under a new request id", second.req, first.req)
	}
	for _, p := range r.published.all() {
		if p.msg.Subject == own.msg.Subject && p.msg.Reply != own.msg.Reply {
			t.Fatalf("the context's own read went again on %s after the role read's failure", p.msg.Reply)
		}
	}
	if v, err := r.s.View(testwait.Context(t)); err != nil || !v.Reading {
		t.Fatalf("the context reads %t (%v) after the role read's failure, want its own read still pending", v.Reading, err)
	}
	if n := r.countsOf(nativeclient.CountStaleAnswer); n != 0 {
		t.Fatalf("the role read's failure reached no read of the machine (%d stale)", n)
	}
}

// A scope change connects the new context on a connection of its own, and the session's end
// retires every context it holds at once, each on its own connection as soon as it is up: a
// context whose connection is lost at the end retires on the connection its reconnect dials, which
// carries nothing but that retirement, no tail read and no registration. The end reports each
// answer and closes every connection. Catches: an end that skips a context, retires one after
// another's answer, recovers a reconnect as a running session does, or leaves a connection open.
func TestEndSessionRetiresEveryContextAtOnceAndAReconnectCarriesOnlyItsRetirement(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.requestOf(listenerwire.CatchupVerbTail, 1)
	token := native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}
	moved, err := r.s.ChangeScope(testwait.Context(t), token, []string{originTopic})
	if err != nil || moved != contextID(t, "scope-n") || r.s.Context() != moved {
		t.Fatalf("ChangeScope = %s, %v; the session's context %s; want %s", moved, err, r.s.Context(), contextID(t, "scope-n"))
	}
	register, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), session, moved)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.publishedOn(register, 1); p.link.cid != moved {
		t.Fatalf("the new context's registration went on context %s's connection", p.link.cid)
	}
	links := r.links.all()
	old := links[0]
	old.drop()
	r.clock.AwaitArmedAt(t, "the old context's reconnect", t0.Add(rigReconnect))

	ended := endOf(t, r.s)
	newRetire, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRetire), session, moved)
	if err != nil {
		t.Fatal(err)
	}
	first := r.publishedOn(newRetire, 1)
	r.clock.Advance(rigReconnect)
	oldRetire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	if oldRetire.link == old || oldRetire.link.cid != r.ctx {
		t.Fatal("the old context's retirement did not go on the connection its reconnect dialled")
	}
	for _, p := range []published{first, oldRetire} {
		answerOn(r, p, *retiredBy(r.retireRequest(p)), native.EncodeContextCommitAnswer)
	}
	got := testwait.Receive(t, "the session's end", ended)
	if got.err != nil || len(got.report.Retirements) != 2 {
		t.Fatalf("EndSession = %+v, %v; want both contexts' answers", got.report, got.err)
	}
	for _, p := range r.published.all() {
		if p.link == oldRetire.link && p.msg.Subject != oldRetire.msg.Subject {
			t.Fatalf("the reconnect at the end carried %s beside the retirement", p.msg.Subject)
		}
	}
	registrations := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == register {
			registrations++
		}
	}
	if registrations != 1 {
		t.Fatalf("the session sent %d registrations, want the new context's one before the end", registrations)
	}
	for _, l := range r.links.all() {
		if !l.isClosed() {
			t.Fatalf("the end left context %s's connection open", l.cid)
		}
	}
}

// A direct get's answer is read as the key's position and revision, a 404 as no key, and a delete
// marker as no position at its revision. Catches: a read that takes a 404 or a marker as a
// position, or an answer of another key as this one's.
func TestADirectGetAnswerIsReadAsTheKeysPositionAndRevision(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	key, err := native.NativePositionKeySubject(session, ctx)
	if err != nil {
		t.Fatal(err)
	}
	value, err := native.EncodeNativePosition(*positionAt(ctx, 2, 2))
	if err != nil {
		t.Fatal(err)
	}
	stored := func(subject string, data []byte, more ...string) *nats.Msg {
		h := nats.Header{native.HeaderNatsStream: {"KV_" + native.PositionsBucket}, native.HeaderNatsSubject: {subject}, native.HeaderNatsSequence: {"12"}, native.HeaderNatsTimeStamp: {"2026-12-01T12:00:00Z"}}
		for i := 0; i+1 < len(more); i += 2 {
			h.Set(more[i], more[i+1])
		}
		return &nats.Msg{Header: h, Data: data}
	}
	read, err := nativeclient.PositionAnswer(key, stored(key, value))
	if err != nil || read.Position == nil || *read.Position != *positionAt(ctx, 2, 2) || read.Revision != 12 {
		t.Fatalf("a stored position read as %+v (%v), want it at revision 12", read, err)
	}
	if read, err := nativeclient.PositionAnswer(key, &nats.Msg{Header: nats.Header{"Status": {"404"}, "Description": {"Message Not Found"}}}); err != nil || read.Position != nil || read.Revision != 0 {
		t.Fatalf("a 404 read as %+v (%v), want no key", read, err)
	}
	if read, err := nativeclient.PositionAnswer(key, stored(key, nil, "KV-Operation", "DEL")); err != nil || read.Position != nil || read.Revision != 12 {
		t.Fatalf("a delete marker read as %+v (%v), want no position at revision 12", read, err)
	}
	other, err := native.NativePositionKeySubject(session, contextID(t, "scope-n"))
	if err != nil {
		t.Fatal(err)
	}
	if read, err := nativeclient.PositionAnswer(key, stored(other, value)); err == nil {
		t.Fatalf("another key's message read as %+v", read)
	}
	if read, err := nativeclient.PositionAnswer(key, &nats.Msg{Header: nats.Header{"Status": {"408"}, "Description": {"Request Timeout"}}}); err == nil || !strings.Contains(err.Error(), "408") {
		t.Fatalf("an answer of status 408 read as %+v (%v), want an error naming the status", read, err)
	}
}

// liveCopyFor is the republished copy at seq of the rig's context's own mailbox, after last.
func (r *sessionRig) liveCopyFor(seq, last uint64) message {
	r.t.Helper()
	return republished(r.t, copyHeader(r.t, r.mailbox, streamA, seq), r.mailbox, seq, last, envelopeBody(r.t, seq))
}

// retireRequest is retirement request p as it decodes.
func (r *sessionRig) retireRequest(p published) listenerwire.CatchupRetireRequest {
	r.t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](p.msg.Data)
	if err != nil {
		r.t.Fatalf("the retirement request does not decode: %v", err)
	}
	return req
}

// go-v-missing-head, case 2's last run, on the session: over a missing head the session asks its
// host whether the context is new, passing the challenge's generation_seen unchanged; a question
// that gets no answer within HostAnswer has its ctx ended and is asked again after Periods.Retry,
// and the host's new then sends the registration acknowledging the challenge's binding, under a new
// change id, with no gap shown. Catches: a session that waits for ever on a host that does not
// answer, one that takes no answer as known or new, and one that drops generation_seen.
func TestASessionAsksItsHostOverAMissingHeadAgainAfterNoAnswer(t *testing.T) {
	t.Parallel()
	const hostAnswer = 30 * time.Second
	r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) {
		cfg.HostAnswer = hostAnswer
		cfg.Host.(*fakeHost).silent = 1
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 3)
	p := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	req := r.registerRequest(p)
	seen := t0.Add(-3 * time.Hour)
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, emptyState, t0)
	answerOn(r, p, native.ContextChallenge{Change: req.Change, Challenge: b, GenerationSeen: seen}, native.EncodeContextChallenge)
	first := awaitRecorded(t, "the first question", r.host.questions, func(qs []hostQuestion) (hostQuestion, bool) {
		if len(qs) == 0 {
			return hostQuestion{}, false
		}
		return qs[0], true
	})
	if first.session != session || first.context != r.ctx || first.seen == nil || !first.seen.Equal(seen) {
		t.Fatalf("question %+v, want session %s's context %s with generation_seen %s", first, session, r.ctx, seen)
	}
	r.clock.AwaitArmedAt(t, "the question's answer bound", t0.Add(hostAnswer))
	r.clock.Advance(hostAnswer)
	r.clock.AwaitArmedAt(t, "the question's retry", t0.Add(hostAnswer+sessionPeriods.Retry))
	r.clock.Advance(sessionPeriods.Retry)
	ack := r.registerRequest(r.requestOf(listenerwire.CatchupVerbRegister, 2))
	if ack.Change == req.Change || ack.Acknowledges == nil || !ack.Acknowledges.At.Equal(b.At) || ack.Acknowledges.State != b.State {
		t.Fatalf("registration %+v after %+v, want one acknowledging the challenge's binding under a new change id", ack, req)
	}
	if qs := r.host.questions.all(); len(qs) != 2 || !qs[0].silent || !qs[1].isNew {
		t.Fatalf("questions %+v, want one with no answer and then new", qs)
	}
	for _, c := range r.host.calls.all() {
		if c.gap != nil {
			t.Fatalf("the host was shown the gap %+v over a missing head it answered new", c.gap)
		}
	}
}

// go-v-report-before-replacement, case 6, on the session: a tail check's challenge whose binding's
// members come in another order than the canonical one is reported under the record key of the
// binding's canonical encoding, and the registration acknowledges the binding as it was decoded.
// Catches: a session that keys the report by the bytes as they arrived.
func TestAChallengesRecordKeyIsTheCanonicalBindings(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
	b := bindingOf(t, r.ctx, native.ContextChallengeRetired, lostState, t0)
	canonical, err := native.EncodeContextBinding(b)
	if err != nil {
		t.Fatal(err)
	}
	reversed := reversedMembers(t, canonical)
	if bytes.Equal(reversed, canonical) {
		t.Fatal("the reversed binding is the canonical one")
	}
	id := r.tailRequest(tail)
	body := `{"request_id":"` + id + `","challenge":{"v":1,"change":"` + id + `","challenge":` + string(reversed) + `}}`
	r.inject(&nats.Msg{Subject: tail.msg.Reply, Data: []byte(body)})
	g := r.hostCall(1).gap
	if g == nil || g.Kind != nativeclient.GapContextRetired || g.RecordKey != recordKeyOf(t, b) || g.Context != r.ctx {
		t.Fatalf("the host was shown %+v, want context_retired under the canonical binding's key %s", g, recordKeyOf(t, b))
	}
	if keyOfArrived, err := native.TextDigest(native.GapChallengeRecordKeyTag, string(reversed)); err == nil && keyOfArrived == g.RecordKey {
		t.Fatal("the record key is the digest of the binding's bytes as they arrived")
	}
	if a := r.registerRequest(r.requestOf(listenerwire.CatchupVerbRegister, 1)).Acknowledges; a == nil || !a.At.Equal(b.At) || a.History != b.History {
		t.Fatalf("the registration acknowledges %+v, want %+v", a, b)
	}
}

// reversedMembers is the JSON object raw holds with its members in reverse order, each value's text
// as it was.
func reversedMembers(t *testing.T, raw []byte) []byte {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var names []string
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	out := []byte{'{'}
	for i := len(names) - 1; i >= 0; i-- {
		if i < len(names)-1 {
			out = append(out, ',')
		}
		out = append(out, strconv.Quote(names[i])...)
		out = append(out, ':')
		out = append(out, members[names[i]]...)
	}
	return append(out, '}')
}

// The session hands its host each withheld count the machine gives it. Catches: a session that
// drops the effect, or names another session or context.
func TestASessionHandsItsHostWithheldCounts(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.requestOf(listenerwire.CatchupVerbTail, 1)
	if !nativeclient.Apply(r.s, nativeclient.WithheldCopies{Context: r.ctx, Count: 2}) {
		t.Fatal("the session took no effect")
	}
	got := awaitRecorded(t, "the withheld count", r.host.withheld, func(all []hostWithheld) (hostWithheld, bool) {
		if len(all) == 0 {
			return hostWithheld{}, false
		}
		return all[0], true
	})
	if got != (hostWithheld{session: session, context: r.ctx, count: 2}) {
		t.Fatalf("the host was told %+v, want 2 withheld copies of session %s's context %s", got, session, r.ctx)
	}
}

// lostLetters requires the counts of session sid and its log, JSON lines, to hold want once each and
// no other: one count of the refusal's code, and one error with want's facts.
func lostLetters(t *testing.T, sid string, counts *recorded[nativeclient.Count], logs *logtest.Buffer, want nativeclient.DeadLetterRefused) {
	t.Helper()
	counted := slices.DeleteFunc(counts.all(), func(c nativeclient.Count) bool { return c.Reason != nativeclient.CountDeadLetterRefused })
	if !slices.Equal(counted, []nativeclient.Count{{Context: want.Context, Reason: nativeclient.CountDeadLetterRefused, Detail: string(want.Code)}}) {
		t.Fatalf("the session counted %+v, want the code %s once", counted, want.Code)
	}
	lines := logtest.JSONLines(t, logs.String())
	if len(lines) != 1 {
		t.Fatalf("the session logged %d lines, want one: %s", len(lines), logs)
	}
	line := lines[0]
	delete(line, slog.TimeKey)
	delete(line, slog.MessageKey)
	if wanted := (map[string]any{
		slog.LevelKey: slog.LevelError.String(), "session": sid, "context": want.Context,
		"mailbox_subject": want.MailboxSubject, "mailbox_seq": float64(want.MailboxSeq), "mailbox_stream_id": want.MailboxStreamID,
		"publication_digest": want.PublicationDigest, "reason": want.Reason, "detail": want.Detail, "refusal": string(want.Code),
	}); !maps.Equal(line, wanted) {
		t.Fatalf("the session logged %v, want %v", line, wanted)
	}
}

// The session logs the copy of a dead letter that catch-up refused for good, once and as an error,
// on the logger its host gave it, and hands the host the next copy. Catches: a session that carries
// out the machine's word on that copy in silence, so nothing names a message with no dead letter,
// or that logs it on a logger the host does not read.
func TestASessionLogsTheCopyOfADeadLetterRefusedForGood(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	r.connect(2)
	r.readDone()
	header := copyHeader(t, r.mailbox, streamA, 3)
	r.frame(republished(t, header, r.mailbox, 3, 2, []byte("not json")))
	p := r.requestOf(listenerwire.CatchupVerbDeadLetter, 1)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](p.msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	answerOn(r, p, listenerwire.CatchupDeadLetterAnswer{RequestID: req.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}},
		listenerwire.EncodeCatchup[listenerwire.CatchupDeadLetterAnswer])
	r.frame(r.liveCopyFor(4, 3))
	if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 4 {
		t.Fatalf("the host was shown %+v, want copy 4 after the refused copy", call)
	}
	lostLetters(t, session, r.counts, logs, nativeclient.DeadLetterRefused{
		Context: r.ctx, MailboxSubject: r.mailbox, MailboxSeq: 3, MailboxStreamID: streamA, PublicationDigest: header[native.HeaderPublicationDigest][0],
		Reason: nativeclient.CountEnvelopeRefused, Detail: req.Detail, Code: listenerwire.CatchupRefusalBadRequest,
	})
}
