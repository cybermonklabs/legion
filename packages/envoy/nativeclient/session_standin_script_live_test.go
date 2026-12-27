//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// A scripted stand-in of the catch-up service, built on the contracts, and a host stand-in, for
// the checks in session_report_live_test.go, session_missing_head_live_test.go,
// session_pair_change_live_test.go and session_returned_pair_live_test.go. The stand-in hands the
// test each tail check, registration, follow, unfollow and retirement of the rig's context, in the
// order it took them, and answers each with what the test gives it, encoded by the contracts' own
// encoders; it answers each catch-up read itself from ENVOY_MAILBOXES, with a retention gap where a
// copy above the watermark the context's position holds is gone. The host stand-in records each gap
// report and answers by a script; both write to one log of events, so a test reads the order in
// which the host recorded a report and the stand-in took a registration.

// scriptedCatchup is the stand-in. Its handlers run on the connection's goroutines, which can
// outlive the test, so they record failures for the test goroutine rather than report to t.
type scriptedCatchup struct {
	r        *liveRig
	calls    *recorded[*scriptedCall]
	events   *recorded[string]
	failures *recorded[error]

	mu    sync.Mutex
	taken map[*scriptedCall]bool
	// identity is the mailbox stream identity the stand-in serves, and restoredThrough the
	// restored_through that each tail answer names for it, nil for none.
	identity        string
	restoredThrough *uint64
	// reads is each read request the stand-in served.
	reads []listenerwire.CatchupCatchupRequest
	now   func() time.Time
}

// restore has the stand-in serve ENVOY_MAILBOXES as the stream identity, which a restore through
// restoredThrough made.
func (s *scriptedCatchup) restore(identity string, restoredThrough uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.identity, s.restoredThrough = identity, &restoredThrough
}

// served is the identity the stand-in serves and the restored_through its tail answers name.
func (s *scriptedCatchup) served() (string, *uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identity, s.restoredThrough
}

// scriptedCall is one request of context ctx the stand-in took, which waits for the test's answer.
type scriptedCall struct {
	ctx   string
	verb  listenerwire.CatchupVerb
	body  []byte
	reply chan []byte
}

// startScriptedCatchup subscribes the stand-in to the tail, register, follow, unfollow, retire and
// catch-up subjects of the rig's context and of each of others, with events as the shared log of
// events.
func startScriptedCatchup(t *testing.T, r *liveRig, events *recorded[string], others ...string) *scriptedCatchup {
	t.Helper()
	s := &scriptedCatchup{r: r, calls: &recorded[*scriptedCall]{}, events: events, failures: &recorded[error]{}, now: time.Now,
		identity: r.writer.MailboxIdentity(), taken: map[*scriptedCall]bool{}}
	ctx := testwait.Context(t)
	conn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	sender := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	leader := &bus.Client{Conn: r.operator.Conn()}
	for _, cid := range append([]string{r.ctx}, others...) {
		subscribe := func(verb listenerwire.CatchupVerb, handle func(*nats.Msg)) {
			t.Helper()
			subject := serviceSubject(t, verb, cid)
			if _, err := conn.Subscribe(subject, handle); err != nil {
				t.Fatalf("subscribe the stand-in to %s: %v", subject, err)
			}
			r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
		}
		for _, verb := range []listenerwire.CatchupVerb{listenerwire.CatchupVerbTail, listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow, listenerwire.CatchupVerbRetire} {
			subscribe(verb, func(msg *nats.Msg) {
				c := &scriptedCall{ctx: cid, verb: verb, body: msg.Data, reply: make(chan []byte, 1)}
				event := string(verb)
				if verb == listenerwire.CatchupVerbRegister {
					if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](msg.Data); err == nil {
						event = registerEvent(req.Change, req.Acknowledges != nil)
					}
				}
				s.events.add(event)
				s.calls.add(c)
				select {
				case body := <-c.reply:
					if body != nil {
						if err := msg.Respond(body); err != nil {
							s.failures.add(fmt.Errorf("%s: %w", verb, err))
						}
					}
				case <-ctx.Done():
				}
			})
		}
		live, err := native.SessionLiveSubject(liveSession, cid)
		if err != nil {
			t.Fatal(err)
		}
		mailbox := mailboxOfLive(t, cid)
		subscribe(listenerwire.CatchupVerbCatchup, func(msg *nats.Msg) {
			if err := s.serveRead(ctx, msg, leader, sender, cid, mailbox, live); err != nil {
				s.failures.add(fmt.Errorf("catchup: %w", err))
			}
		})
	}
	return s
}

// mailboxOfLive is the session mailbox subject of the live session's context cid.
func mailboxOfLive(t *testing.T, cid string) string {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(liveSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox
}

// serveRead answers a catch-up read of context cid from ENVOY_MAILBOXES: an own-mailbox read with
// mailbox, a merged-view read with every mailbox of the session, each frame on live before the
// answer. As the catch-up service does, it reads the watermark of the context's position: where
// the stream no longer holds a sequence above its accounted_seq that the read passes, a copy gone
// by retention, the read reports a retention gap, on the frame of the first copy it returns above
// accounted_seq, or in its answer at the captured stream tail plus one where it returns none.
func (s *scriptedCatchup) serveRead(ctx context.Context, msg *nats.Msg, leader *bus.Client, sender *nats.Conn, cid, mailbox, live string) error {
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](msg.Data)
	if err != nil {
		return err
	}
	var last uint64
	merged := req.ReadSeq != nil
	switch {
	case req.MailboxSeq != nil:
		last = *req.MailboxSeq
	case merged:
		last = *req.ReadSeq
	default:
		return fmt.Errorf("the read %s names no cursor", req.RequestID)
	}
	tailSeq, at, err := s.tail(ctx)
	if err != nil {
		return err
	}
	accounted, err := s.accountedSeq(ctx, cid)
	if err != nil {
		return err
	}
	var items []bus.SubjectMessage
	filter := mailbox
	if merged {
		filter = native.SessionMailboxPrefix + liveSession + ".*"
	}
	lost, err := s.streamLostAbove(ctx, leader, last, tailSeq, accounted)
	if err != nil {
		return err
	}
	for next := last + 1; next <= tailSeq; {
		item, err := leader.NextBySubject(ctx, native.MailboxStream, filter, next)
		if errors.Is(err, bus.ErrNoMessage) || item.Sequence > tailSeq {
			break
		}
		if err != nil {
			return err
		}
		items = append(items, item)
		next = item.Sequence + 1
	}
	gapDue := lost
	identity, _ := s.served()
	for _, item := range items {
		carries := gapDue && item.Sequence > accounted && len(item.Header[native.HeaderMarker]) == 0
		header, err := native.BuildServiceFrame(native.ServiceFrame{
			Kind:         native.FrameKindCatchup,
			Stored:       native.StoredCopy{Subject: item.Subject, Sequence: item.Sequence, StoredAt: item.Time, Headers: item.Header},
			ReadStreamID: identity,
			RequestID:    req.RequestID,
			LastSequence: last,
			RetentionGap: carries,
		})
		if err != nil {
			return err
		}
		if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(header.Map()), Data: item.Data}); err != nil {
			return err
		}
		gapDue = gapDue && !carries
		last = item.Sequence
	}
	if err := sender.FlushWithContext(ctx); err != nil {
		return err
	}
	result := &listenerwire.CatchupFramesResult{MailboxStreamID: identity, TailSeq: last, TailAt: at, LastFrameSeq: last}
	if gapDue {
		result.Gap = &native.CatchupGap{Kind: native.GapKindRetention, FirstSeq: tailSeq + 1}
	}
	s.mu.Lock()
	s.reads = append(s.reads, req)
	s.mu.Unlock()
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Result: result})
	if err != nil {
		return err
	}
	return msg.Respond(body)
}

func (s *scriptedCatchup) streamLostAbove(ctx context.Context, leader *bus.Client, start, captured, accounted uint64) (bool, error) {
	from := max(start, accounted) + 1
	if from > captured {
		return false, nil
	}
	stream, err := s.r.operator.Stream(ctx, native.MailboxStream)
	if err != nil {
		return false, err
	}
	info, err := stream.Info(ctx, jetstream.WithDeletedDetails(true))
	if err != nil {
		return false, err
	}
	if info.State.Msgs == 0 || from < info.State.FirstSeq || slices.ContainsFunc(info.State.Deleted, func(seq uint64) bool { return seq >= from && seq <= captured }) {
		return true, nil
	}
	newest, err := leader.LastBySubject(ctx, native.MailboxStream, ">")
	if errors.Is(err, bus.ErrNoMessage) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return newest.Sequence < captured, nil
}

func mailboxPosition(ctx context.Context, leader *bus.Client, cid string) (native.NativePosition, error) {
	key, err := native.NativePositionKeySubject(liveSession, cid)
	if err != nil {
		return native.NativePosition{}, err
	}
	msg, err := leader.LastBySubject(ctx, positionsStream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return native.NativePosition{}, nil
	}
	if err != nil {
		return native.NativePosition{}, err
	}
	if op := nats.Header(msg.Header).Get("KV-Operation"); op == "DEL" || op == "PURGE" {
		return native.NativePosition{}, nil
	}
	return native.DecodeNativePosition(msg.Data)
}

func mailboxTail(ctx context.Context, leader *bus.Client, cid string, ownOnly bool, captured uint64) (uint64, error) {
	filter := native.SessionMailboxPrefix + liveSession + ".*"
	if ownOnly {
		var err error
		filter, err = native.SessionMailboxSubject(liveSession, cid)
		if err != nil {
			return 0, err
		}
	}
	item, err := leader.LastBySubject(ctx, native.MailboxStream, filter)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if item.Sequence <= captured {
		return item.Sequence, nil
	}
	var last uint64
	for last < captured {
		item, err = leader.NextBySubject(ctx, native.MailboxStream, filter, last+1)
		if errors.Is(err, bus.ErrNoMessage) || item.Sequence > captured {
			break
		}
		if err != nil {
			return 0, err
		}
		last = item.Sequence
	}
	return last, nil
}

func tailMailbox(ctx context.Context, leader *bus.Client, cid, identity string, pair native.ContextRetirementPair, captured uint64) (uint64, error) {
	p, err := mailboxPosition(ctx, leader, cid)
	if err != nil {
		return 0, err
	}
	ownOnly := p.Activated && p.MailboxStreamID == identity && p.RegistrationSeq == pair.Seq && p.RegistrationStream == pair.Stream
	return mailboxTail(ctx, leader, cid, ownOnly, captured)
}

// accountedSeq is the accounted_seq of the watermark that context cid's position holds at the
// positions stream's leader, 0 for no position or one under another mailbox stream identity, whose
// watermark the catch-up service does not take.
func (s *scriptedCatchup) accountedSeq(ctx context.Context, cid string) (uint64, error) {
	p, err := mailboxPosition(ctx, &bus.Client{Conn: s.r.operator.Conn()}, cid)
	if identity, _ := s.served(); err != nil || p.MailboxStreamID != identity {
		return 0, err
	}
	return p.AccountedSeq, nil
}

// tail is ENVOY_MAILBOXES's last sequence and the time read just before it.
func (s *scriptedCatchup) tail(ctx context.Context) (uint64, time.Time, error) {
	s.mu.Lock()
	now := s.now
	s.mu.Unlock()
	at := now().UTC()
	mailboxes, err := s.r.operator.Stream(ctx, native.MailboxStream)
	if err != nil {
		return 0, time.Time{}, err
	}
	info, err := mailboxes.Info(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	return info.State.LastSeq, at, nil
}

// next is nextOf the rig's context.
func (s *scriptedCatchup) next(t *testing.T, verb listenerwire.CatchupVerb) *scriptedCall {
	t.Helper()
	return s.nextOf(t, s.r.ctx, verb)
}

// nextOf waits for the first call of verb of context cid the test has not taken yet, moving the
// session's clock to each retry it arms meanwhile, and takes it.
func (s *scriptedCatchup) nextOf(t *testing.T, cid string, verb listenerwire.CatchupVerb) *scriptedCall {
	t.Helper()
	var found *scriptedCall
	s.r.until("the stand-in's next "+string(verb), func() bool {
		if failures := s.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, c := range s.calls.all() {
			if c.ctx == cid && c.verb == verb && !s.taken[c] {
				s.taken[c] = true
				found = c
				return true
			}
		}
		return false
	})
	return found
}

// untaken is how many calls of verb of the rig's context the test has not taken.
func (s *scriptedCatchup) untaken(verb listenerwire.CatchupVerb) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls.all() {
		if c.ctx == s.r.ctx && c.verb == verb && !s.taken[c] {
			n++
		}
	}
	return n
}

// answer sends body as the call's answer; lose drops the call with no answer.
func (c *scriptedCall) answer(body []byte) { c.reply <- body }
func (c *scriptedCall) lose()              { c.reply <- nil }

// tailID is the tail check's request id.
func (c *scriptedCall) tailID(t *testing.T) string {
	t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](c.body)
	if err != nil {
		t.Fatalf("the tail check %q: %v", c.body, err)
	}
	return req.RequestID
}

// register is the registration's request.
func (c *scriptedCall) register(t *testing.T) listenerwire.CatchupRegisterRequest {
	t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](c.body)
	if err != nil {
		t.Fatalf("the registration %q: %v", c.body, err)
	}
	return req
}

// change is the change id of a follow, an unfollow or a retirement.
func (c *scriptedCall) change(t *testing.T) string {
	t.Helper()
	switch c.verb {
	case listenerwire.CatchupVerbFollow:
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](c.body)
		if err != nil {
			t.Fatal(err)
		}
		return req.Change
	case listenerwire.CatchupVerbUnfollow:
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](c.body)
		if err != nil {
			t.Fatal(err)
		}
		return req.Change
	default:
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](c.body)
		if err != nil {
			t.Fatal(err)
		}
		return req.Change
	}
}

// tailRegistered answers tail check c registered at pair, its triple captured on the stand-in's
// mailbox identity, with first watermark (accountedSeq, accountedAt) and the restored_through of
// that identity.
func (s *scriptedCatchup) tailRegistered(t *testing.T, c *scriptedCall, pair native.ContextRetirementPair, accountedSeq uint64, accountedAt time.Time) {
	t.Helper()
	last, at, err := s.tail(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	identity, restoredThrough := s.served()
	last, err = tailMailbox(testwait.Context(t), &bus.Client{Conn: s.r.operator.Conn()}, c.ctx, identity, pair, last)
	if err != nil {
		t.Fatal(err)
	}
	reg := tailRegistrationOf(pair, identity, at)
	reg.AccountedSeq, reg.AccountedAt = accountedSeq, accountedAt
	c.answer(encoded(t, listenerwire.CatchupTailAnswer{RequestID: c.tailID(t), Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: identity, TailSeq: last, TailAt: at, RestoredThrough: restoredThrough, Registration: reg,
	}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer]))
}

// tailChallenge answers tail check c with the challenge of b, generation_seen seen (zero for none).
func (s *scriptedCatchup) tailChallenge(t *testing.T, c *scriptedCall, b native.ContextBinding, seen time.Time) {
	t.Helper()
	id := c.tailID(t)
	c.answer(encoded(t, listenerwire.CatchupTailAnswer{RequestID: id, Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: id, Challenge: b, GenerationSeen: seen}}},
		listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer]))
}

// challenge answers registration c with the challenge of b under its change id.
func (s *scriptedCatchup) challenge(t *testing.T, c *scriptedCall, b native.ContextBinding, seen time.Time) {
	t.Helper()
	c.answer(encoded(t, native.ContextChallenge{Change: c.register(t).Change, Challenge: b, GenerationSeen: seen}, native.EncodeContextChallenge))
}

// registered answers registration c with its commit at pair, named by change, its record at seq,
// its triple captured on the stand-in's mailbox identity, and first watermark (accountedSeq,
// accountedAt).
func (s *scriptedCatchup) registered(t *testing.T, c *scriptedCall, change string, pair native.ContextRetirementPair, accountedSeq uint64, accountedAt time.Time) {
	t.Helper()
	last, at, err := s.tail(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	commit := native.ContextCommitAnswer{Change: change, Seq: pair.Seq, RegistrationSeq: pair.Seq, RegistrationStream: pair.Stream,
		Watermark: native.ContextWatermark{Seq: last, At: at}}
	identity, _ := s.served()
	c.answer(encoded(t, listenerwire.CatchupRegisterResult{Commit: commit, MailboxStreamID: identity, AccountedSeq: accountedSeq, AccountedAt: accountedAt},
		listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult]))
}

// refuse answers change c with refusal word, retry after retryMs.
func (s *scriptedCatchup) refuse(t *testing.T, c *scriptedCall, word string, retryMs uint64) {
	t.Helper()
	change := c.change(t)
	if c.verb == listenerwire.CatchupVerbRegister {
		change = c.register(t).Change
	}
	c.answer(encoded(t, native.ContextRefusal{Change: change, Refused: word, RetryAfterMs: retryMs}, native.EncodeContextRefusal))
}

// commit answers follow, unfollow or retirement c with its commit, its record at seq, under pair.
func (s *scriptedCatchup) commit(t *testing.T, c *scriptedCall, seq uint64, pair native.ContextRetirementPair) {
	t.Helper()
	c.answer(encoded(t, native.ContextCommitAnswer{Change: c.change(t), Seq: seq, RegistrationSeq: pair.Seq, RegistrationStream: pair.Stream,
		Watermark: native.ContextWatermark{Seq: 1, At: time.Now().UTC()}}, native.EncodeContextCommitAnswer))
}

func encoded[T any](t *testing.T, v T, encode func(T) ([]byte, error)) []byte {
	t.Helper()
	body, err := encode(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return body
}

// liveBinding is the binding of a challenge of the live session's context cid for reason, over a
// head whose value hashes to state, read at at; a retired one names the retirement record at
// retirement.
func liveBinding(t *testing.T, r *liveRig, cid, reason, state string, retirement native.ContextRetirementPair, at time.Time) native.ContextBinding {
	t.Helper()
	ckey, err := native.ContextCkey(liveSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	history, err := native.ContextHistory(r.writer.NotificationsIdentity(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := native.ContextBinding{Context: ckey, Generation: "generation-1", Revision: 4, State: state, History: history, Reason: reason, At: at.UTC()}
	if reason == native.ContextChallengeRetired {
		b.Retirement = &retirement
	}
	return b
}

// scriptedHost is the host stand-in: it records each gap report with its reload hints in the
// shared log of events before it answers, answers each report by its script (outcomes, taken in
// order, then applied), already_applied for a record key its record holds, and the question over a
// missing head by its four conditions (ContextIsNew) on its record of the session ids it minted and
// the contexts whose registration it began, on its own clock with a declared margin. It shows its
// agent each copy once, by its publication, and answers already_applied for one the agent was shown.
type scriptedHost struct {
	events  *recorded[string]
	calls   *recorded[hostCall]
	sources *recorded[savedSourceCall]

	mu        sync.Mutex
	outcomes  []string
	record    map[string]bool
	minted    map[string]time.Time
	begun     map[string]bool
	now       time.Time
	margin    time.Duration
	questions []hostQuestion
	asked     []error
	// agent is the event id of each copy the agent was shown, in order, and applied their
	// publication digests. waits is the event id of a copy the host answers wait for, "" for none.
	agent   []string
	applied map[string]bool
	waits   string
	// gate, when not nil, holds each question until it closes: a test writes the record from what
	// the session was challenged with first.
	gate chan struct{}
}

// The script's words beside the host's outcomes: no answer until the call's ctx ends, and an error.
const (
	scriptSilent = "silent"
	scriptError  = "error"
)

func newScriptedHost(events *recorded[string]) *scriptedHost {
	return &scriptedHost{events: events, calls: &recorded[hostCall]{}, sources: &recorded[savedSourceCall]{}, record: map[string]bool{}, minted: map[string]time.Time{}, begun: map[string]bool{}, margin: time.Minute, applied: map[string]bool{}}
}

func (h *scriptedHost) Handle(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	h.calls.add(hostCall{copy: &c})
	h.events.add(fmt.Sprintf("copy %d", c.MailboxSeq))
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.waits != "" && c.Envelope.EventID == h.waits:
		return nativeclient.HostWait, nil
	case h.applied[c.PublicationDigest]:
		return nativeclient.HostAlreadyApplied, nil
	}
	h.applied[c.PublicationDigest] = true
	h.agent = append(h.agent, c.Envelope.EventID)
	return nativeclient.HostApplied, nil
}

// waitFor has the host answer wait for the copy of event from now on, and for none once event is "".
func (h *scriptedHost) waitFor(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.waits = event
}

// agentShown is the event id of each copy the agent was shown, in order.
func (h *scriptedHost) agentShown() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.agent)
}

func (h *scriptedHost) ReportGap(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	h.mu.Lock()
	var next string
	if len(h.outcomes) > 0 {
		next, h.outcomes = h.outcomes[0], h.outcomes[1:]
	}
	h.mu.Unlock()
	switch next {
	case scriptSilent:
		h.events.add("report " + g.RecordKey + " silent")
		<-ctx.Done()
		return nativeclient.HostError, ctx.Err()
	case scriptError:
		h.events.add("report " + g.RecordKey + " error")
		return nativeclient.HostError, errors.New("the host's record is unreadable")
	case string(nativeclient.HostWait):
		h.events.add("report " + g.RecordKey + " wait")
		return nativeclient.HostWait, nil
	}
	h.mu.Lock()
	held := g.RecordKey != "" && h.record[g.RecordKey]
	h.record[g.RecordKey] = true
	h.mu.Unlock()
	h.calls.add(hostCall{gap: &g})
	if held {
		h.events.add("report " + g.RecordKey + " already_applied")
		return nativeclient.HostAlreadyApplied, nil
	}
	h.events.add("report " + g.RecordKey + " applied")
	return nativeclient.HostApplied, nil
}

// ContextIsNew answers new where the record holds the session id's minting, less than 48 hours
// before the host's now, more than an hour and the margin after generation_seen, and no registration
// of the context begun before this one (begun, which a test sets); known otherwise. A question
// again within the same registration gets the same answer.
func (h *scriptedHost) ContextIsNew(ctx context.Context, session, cid string, seen *time.Time) (bool, error) {
	if h.gate != nil {
		select {
		case <-h.gate:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.asked) > 0 {
		err := h.asked[0]
		h.asked = h.asked[1:]
		h.questions = append(h.questions, hostQuestion{session: session, context: cid, seen: seen, silent: true})
		h.events.add("question error")
		return false, err
	}
	minted, ok := h.minted[session]
	isNew := ok && h.now.Sub(minted) < 48*time.Hour && seen != nil && minted.After(seen.Add(time.Hour+h.margin)) && !h.begun[cid]
	h.questions = append(h.questions, hostQuestion{session: session, context: cid, seen: seen, isNew: isNew})
	h.events.add(fmt.Sprintf("question %t", isNew))
	return isNew, nil
}

func (h *scriptedHost) WithheldCopies(context.Context, string, string, uint64) error { return nil }

func (h *scriptedHost) WaitsForNewerReader(context.Context, nativeclient.NewerFormatCopy) error {
	return nil
}

func (h *scriptedHost) AgentStream(context.Context, nativeclient.AgentStreamControl) ([]byte, error) {
	return nil, nil
}

func (h *scriptedHost) SavedSourcePlace(_ context.Context, session, cid string, source *nativeclient.SourcePlace) {
	h.sources.add(savedSourceCall{session: session, context: cid, source: source})
}

// gaps is each gap the host recorded, in order.
func (h *scriptedHost) gaps() []nativeclient.Gap {
	var out []nativeclient.Gap
	for _, c := range h.calls.all() {
		if c.gap != nil {
			out = append(out, *c.gap)
		}
	}
	return out
}

// before fails t unless the shared log holds first before then, each the first event with its text.
func before(t *testing.T, events *recorded[string], first, then string) {
	t.Helper()
	all := events.all()
	i, j := slices.Index(all, first), slices.Index(all, then)
	if i < 0 || j < 0 || i > j {
		t.Fatalf("the events %q, want %q before %q", all, first, then)
	}
}

// registerEvent is the event of a registration under change, acknowledging a binding or not.
func registerEvent(change string, acknowledges bool) string {
	if acknowledges {
		return "register " + change + " acknowledging"
	}
	return "register " + change
}
