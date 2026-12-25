//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// go-v-withheld on real NATS, after the contract of the withheld gap item: the live rig's session
// and host (fakeHost), which records each copy, gap and withheld count it gets, with a stand-in of
// the catch-up service built on the contracts (mailboxCatchup) that sends a withheld item in place
// of each copy the test withholds.

// mailboxCatchup is a stand-in of the catch-up service built on the contracts. It answers each
// tail check registered at the pair of the context it checks, and serves each catch-up read from
// ENVOY_MAILBOXES as the service does, each frame built by native.BuildServiceFrame and sent on the
// context's live subject before the answer, but for the two rules its tests script: a read sends a
// withheld item, which BuildServiceFrame builds, in place of each copy whose sequence the test
// withholds, with no body unless the test gives it one; and a read that would pass a stored message
// whose Envoy-Mailbox-Predecessor value native.ParseMailboxPredecessor refuses is answered
// unavailable, after readRetry, as catch-up answers it. Its handlers run on the connection's
// goroutines, which can outlive the test, so they record failures for the test goroutine.
type mailboxCatchup struct {
	r *liveRig
	// identity is ENVOY_MAILBOXES' identity when the stand-in was made, under which the registration
	// in force was captured.
	identity string
	leader   *bus.Client
	// frames is an answering user's connection, on which the stand-in sends its frames.
	frames   *nats.Conn
	failures *recorded[error]
	reads    *recorded[servedRead]
	// tails is the context of each tail check the stand-in answered, in order.
	tails *recorded[string]

	mu sync.Mutex
	// recovery is the restore the stand-in answers from, nil for none (restored).
	recovery *listenerwire.CatchupRecoveryRecord
	withheld map[uint64]bool
	body     []byte
	// limit is how many reads the stand-in serves; it answers each read past them unavailable
	// after an hour. 0 serves every read.
	limit int
}

// servedRead is one catch-up read the stand-in answered: its context, its request, the sequences
// of the frames it sent, whether it answered unavailable, and the session's clock as it answered.
type servedRead struct {
	ctx     string
	request listenerwire.CatchupCatchupRequest
	frames  []uint64
	refused bool
	at      time.Time
}

// readRetry is the retry interval of the stand-in's unavailable answer to a read past a predecessor
// value that does not parse.
const readRetry = 5 * time.Second

// newMailboxCatchup is the stand-in of r's cluster, serving no context yet.
func newMailboxCatchup(t *testing.T, r *liveRig) *mailboxCatchup {
	t.Helper()
	return &mailboxCatchup{
		r:        r,
		identity: r.writer.MailboxIdentity(),
		leader:   &bus.Client{Conn: r.operator.Conn()},
		frames:   r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser),
		failures: &recorded[error]{},
		reads:    &recorded[servedRead]{},
		tails:    &recorded[string]{},
		withheld: map[uint64]bool{},
	}
}

// withhold has each later read send a withheld item, with body as its body, in place of the copy at
// each of seqs.
func (s *mailboxCatchup) withhold(body []byte, seqs ...uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, seq := range seqs {
		s.withheld[seq] = true
	}
	s.body = body
}

// serve subscribes the stand-in to the tail and catch-up subjects of context cid, whose
// registration in force is at pair.
func (s *mailboxCatchup) serve(t *testing.T, cid string, pair native.ContextRetirementPair) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := s.r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	live, err := native.SessionLiveSubject(liveSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	subscribe := func(verb listenerwire.CatchupVerb, handle func(*nats.Msg) ([]byte, error)) {
		t.Helper()
		subject := serviceSubject(t, verb, cid)
		if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			body, err := handle(msg)
			if err == nil {
				err = msg.Respond(body)
			}
			if err != nil {
				s.failures.add(fmt.Errorf("%s: %w", verb, err))
			}
		}); err != nil {
			t.Fatalf("subscribe the stand-in to %s: %v", subject, err)
		}
		s.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
	subscribe(listenerwire.CatchupVerbTail, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		answer, err := s.tailAnswer(ctx, cid, req.RequestID, pair)
		if err != nil {
			return nil, err
		}
		s.tails.add(cid)
		return listenerwire.EncodeCatchup(answer)
	})
	subscribe(listenerwire.CatchupVerbCatchup, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		frames, answer, err := s.read(ctx, cid, req)
		if err != nil {
			return nil, err
		}
		for _, f := range frames {
			f.Subject = live
			if err := s.frames.PublishMsg(f); err != nil {
				return nil, err
			}
		}
		if err := s.frames.FlushWithContext(ctx); err != nil {
			return nil, err
		}
		return listenerwire.EncodeCatchup(answer)
	})
}

// restored has each later answer name the identity and the restored_through of recovery, the record
// of a restore of ENVOY_MAILBOXES.
func (s *mailboxCatchup) restored(recovery listenerwire.CatchupRecoveryRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recovery = &recovery
}

// current is ENVOY_MAILBOXES' identity now, and the restored_through of the restore that gave it,
// nil for none.
func (s *mailboxCatchup) current() (string, *uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recovery == nil {
		return s.identity, nil
	}
	return s.recovery.StreamID, &s.recovery.RestoredThrough
}

// tail is ENVOY_MAILBOXES's last sequence and the time read just before it.
func (s *mailboxCatchup) tail(ctx context.Context) (uint64, time.Time, error) {
	at := time.Now().UTC()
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

// tailAnswer is the answer of tail check id: registered at pair, its triple captured now.
func (s *mailboxCatchup) tailAnswer(ctx context.Context, cid, id string, pair native.ContextRetirementPair) (listenerwire.CatchupTailAnswer, error) {
	last, at, err := s.tail(ctx)
	if err != nil {
		return listenerwire.CatchupTailAnswer{}, err
	}
	identity, through := s.current()
	last, err = tailMailbox(ctx, s.leader, cid, identity, pair, last)
	if err != nil {
		return listenerwire.CatchupTailAnswer{}, err
	}
	return listenerwire.CatchupTailAnswer{RequestID: id, Result: &listenerwire.CatchupTailResult{
		MailboxStreamID: identity, RestoredThrough: through, TailSeq: last, TailAt: at, Registration: tailRegistrationOf(pair, s.identity, at),
	}}, nil
}

// read serves catch-up read req of context cid: the frames it sends, each its header block and its
// body with no subject yet, and its answer. An own-mailbox read reads the context's mailbox, a
// merged read every mailbox of the session.
func (s *mailboxCatchup) read(ctx context.Context, cid string, req listenerwire.CatchupCatchupRequest) ([]*nats.Msg, listenerwire.CatchupCatchupAnswer, error) {
	mailbox, err := native.SessionMailboxSubject(liveSession, cid)
	if err != nil {
		return nil, listenerwire.CatchupCatchupAnswer{}, err
	}
	var last uint64
	merged := req.ReadSeq != nil
	switch {
	case req.MailboxSeq != nil:
		last = *req.MailboxSeq
	case merged:
		last = *req.ReadSeq
	default:
		return nil, listenerwire.CatchupCatchupAnswer{}, fmt.Errorf("the read %s names no cursor", req.RequestID)
	}
	served := servedRead{ctx: cid, request: req, at: s.r.clock.Now()}
	s.mu.Lock()
	withheld, body := maps.Clone(s.withheld), s.body
	over := s.limit > 0 && len(s.reads.all()) >= s.limit
	s.mu.Unlock()
	unavailable := func(after time.Duration) ([]*nats.Msg, listenerwire.CatchupCatchupAnswer, error) {
		served.refused = true
		s.reads.add(served)
		retry := uint64(after.Milliseconds())
		return nil, listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Refusal: &listenerwire.CatchupRefusal{
			Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry,
		}}, nil
	}
	if over {
		return unavailable(time.Hour)
	}
	tailSeq, at, err := s.tail(ctx)
	if err != nil {
		return nil, listenerwire.CatchupCatchupAnswer{}, err
	}
	prefix := native.SessionMailboxPrefix + liveSession + "."
	identity, _ := s.current()
	var frames []*nats.Msg
	for seq := last + 1; seq <= tailSeq; seq++ {
		item, err := s.leader.MessageAt(ctx, native.MailboxStream, seq)
		if errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return nil, listenerwire.CatchupCatchupAnswer{}, err
		}
		if item.Subject != mailbox && (!merged || !strings.HasPrefix(item.Subject, prefix)) {
			continue
		}
		if values := item.Header[native.HeaderMailboxPredecessor]; len(values) > 0 {
			if _, ok := native.ParseMailboxPredecessor(values[0]); !ok {
				return unavailable(readRetry)
			}
		}
		frame := native.ServiceFrame{
			Kind:         native.FrameKindCatchup,
			Stored:       native.StoredCopy{Subject: item.Subject, Sequence: item.Sequence, StoredAt: item.Time, Headers: item.Header},
			ReadStreamID: identity,
			RequestID:    req.RequestID,
			LastSequence: last,
			Withheld:     withheld[seq],
		}
		header, err := native.BuildServiceFrame(frame)
		if err != nil {
			return nil, listenerwire.CatchupCatchupAnswer{}, err
		}
		data := item.Data
		if frame.Withheld {
			data = body
		}
		frames = append(frames, &nats.Msg{Header: nats.Header(header.Map()), Data: data})
		served.frames = append(served.frames, seq)
		last = seq
	}
	s.reads.add(served)
	return frames, listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupFramesResult{
		MailboxStreamID: identity, TailSeq: last, TailAt: at, LastFrameSeq: last,
	}}, nil
}

// pairOfRig is the pair of the registration in force that the rig's position names.
func pairOfRig(r *liveRig) native.ContextRetirementPair {
	r.t.Helper()
	return native.ContextRetirementPair{Seq: r.registration, Stream: r.writer.RegistrationStream()}
}

// served waits until the stand-in has served n reads and returns them, failing t at once when it
// has failed to answer.
func (s *mailboxCatchup) served(t *testing.T, n int) []servedRead {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("%d reads the stand-in served", n), s.reads, func(all []servedRead) ([]servedRead, bool) {
		if failures := s.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		return all, len(all) >= n
	})
}

// view is liveRig.awaitView, failing t at once when the stand-in has failed to answer.
func (s *mailboxCatchup) view(t *testing.T, session *nativeclient.Session, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	t.Helper()
	return s.r.awaitView(session, what, func(v nativeclient.ContextView) bool {
		if failures := s.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		return holds(v)
	})
}

// withheldStart starts the live rig's session at its position, mailbox_seq 0 under its registration
// in force, with the stand-in serving it and the wire tap on its connection.
func withheldStart(t *testing.T) (*liveRig, *mailboxCatchup, *wireTap) {
	t.Helper()
	r := newLiveRig(t, false)
	r.position()
	c := newMailboxCatchup(t, r)
	c.serve(t, r.ctx, pairOfRig(r))
	return r, c, newWireTap()
}

// copiesShown is the mailbox sequence of each copy the host was shown, failing t at a gap or any
// other call.
func copiesShown(t *testing.T, calls []hostCall) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, c := range calls {
		if c.copy == nil {
			t.Fatalf("the host was shown %q, which holds no copy's place", shown(calls))
		}
		seqs = append(seqs, c.copy.MailboxSeq)
	}
	return seqs
}

// withheldTold waits until the host has been told at least total withheld copies, and returns each
// count it was told.
func withheldTold(t *testing.T, r *liveRig, total uint64) []hostWithheld {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("%d withheld copies told to the host", total), r.host.withheld, func(all []hostWithheld) ([]hostWithheld, bool) {
		var told uint64
		for _, w := range all {
			told += w.count
		}
		return all, told >= total
	})
}

// go-v-withheld, case 1: one catch-up read of the context's own mailbox returns its first copy,
// withheld items in place of the two copies after it, which the context's token no longer sees, and
// its last copy. The host gets the first and last copies through its handling record and one
// withheld-count call with the count 2; the library writes a receipt with outcome gap for each
// withheld item, so mailbox_seq reaches the last copy in the position the catch-up service's
// oldest-owed age reads; no handled record and no delivered copy names a withheld sequence.
// Catches: a library that skips a withheld item without its receipt, which leaves mailbox_seq below
// the last copy, one that delivers the item or writes a handled record for it, and one that does not
// tell the host the count or tells it once for each item.
func TestGoVWithheldCase1WithheldItemsAreReceiptedAsGapsAndCountedOnce(t *testing.T) {
	t.Parallel()
	r, c, tap := withheldStart(t)
	host := r.durableHost()
	first, hidden, hiddenToo, last := r.store(10), r.store(11), r.store(12), r.store(13)
	c.withhold(nil, hidden, hiddenToo)
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	c.view(t, s, "the read past the last copy", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= last && !v.Reading })
	if reads := c.reads.all(); len(reads) != 1 || !slices.Equal(reads[0].frames, []uint64{first, hidden, hiddenToo, last}) {
		t.Fatalf("the stand-in served %+v, want one read of the four frames", reads)
	}
	if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{first, last}) {
		t.Fatalf("the host was shown copies %v, want %d and %d", got, first, last)
	}
	applied := map[string]int{}
	for _, message := range host.shown.all() {
		applied[message.event]++
	}
	if !maps.Equal(applied, map[string]int{"live-event-10": 1, "live-event-13": 1}) {
		t.Fatalf("the durable host applied %v, want copies 10 and 13 once each", applied)
	}
	if told := withheldTold(t, r, 2); !slices.Equal(told, []hostWithheld{{session: liveSession, context: r.ctx, count: 2}}) {
		t.Fatalf("the host was told %+v, want one call of 2 withheld copies of the context", told)
	}
	written := awaitRecorded(t, "the position written past the last copy", tap.carried, func(all []carried) ([]native.NativePosition, bool) {
		written := positionsWritten(t, all, r.ctx)
		return written, slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq >= last })
	})
	for _, seq := range []uint64{hidden, hiddenToo} {
		if !slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seq && p.Outcome == native.OutcomeGap }) {
			t.Fatalf("the session wrote %q, want a receipt with outcome gap at the withheld %d", writeLines(written), seq)
		}
		if slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq == seq && p.Outcome == native.OutcomeHandled }) {
			t.Fatalf("the session wrote %q, a handled record at the withheld %d", writeLines(written), seq)
		}
	}
	r.positionOf(r.ctx, "the stored position past the last copy", func(p native.NativePosition) bool { return p.MailboxSeq >= last })
}

// go-v-withheld, case 2: the mailbox's last stored message is withheld, and the next heartbeat's
// tail check follows the read. The host gets the copy before it and one withheld-count call with the
// count 1, mailbox_seq reaches the withheld item, and the tail check reads nothing more: the copy
// stored after it comes on the live subject, and the stand-in serves no second read. Catches: a
// library that skips the item without its receipt, which leaves mailbox_seq below it, and one that
// reads again after the heartbeat's tail check.
func TestGoVWithheldCase2ALastWithheldItemLeavesNothingToRead(t *testing.T) {
	t.Parallel()
	r, c, tap := withheldStart(t)
	first, hidden := r.store(1), r.store(2)
	c.withhold(nil, hidden)
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	v := c.view(t, s, "the read past the withheld item", func(v nativeclient.ContextView) bool { return v.ReadSeq >= hidden && !v.Reading })
	if v.MailboxSeq < hidden {
		t.Fatalf("the read left mailbox_seq at %d, below the withheld item %d", v.MailboxSeq, hidden)
	}
	if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{first}) {
		t.Fatalf("the host was shown copies %v, want only %d", got, first)
	}
	if told := withheldTold(t, r, 1); !slices.Equal(told, []hostWithheld{{session: liveSession, context: r.ctx, count: 1}}) {
		t.Fatalf("the host was told %+v, want one call of 1 withheld copy of the context", told)
	}
	r.clock.Advance(sessionPeriods.Heartbeat)
	awaitRecorded(t, "the heartbeat's tail check", c.tails, func(all []string) (int, bool) { return len(all), len(all) >= 2 })
	after := r.store(3)
	r.copies(2)
	if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{first, after}) {
		t.Fatalf("the host was shown copies %v, want %d and %d", got, first, after)
	}
	if reads := c.reads.all(); len(reads) != 1 {
		t.Fatalf("the stand-in served %d reads, want the one before the heartbeat: %+v", len(reads), reads)
	}
}

// go-v-withheld, case 3: a withheld item arrives on a live frame, and in a second run as a catch-up
// frame that carries a body. The library drops each as a frame it may not take, counts it among the
// frames it refused, adds nothing to the withheld count and moves no position. Catches: a library
// that takes a withheld item from a live frame, or from a frame with a body.
func TestGoVWithheldCase3AWithheldItemOnALiveFrameOrWithABodyIsDropped(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		r, c, _ := withheldStart(t)
		first := r.store(1)
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), nil)
		c.view(t, s, "the read of the first copy", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= first && !v.Reading })
		header, err := native.BuildServiceFrame(native.ServiceFrame{
			Kind:         native.FrameKindCatchup,
			Stored:       c.stored(t, first),
			ReadStreamID: c.identity,
			RequestID:    "0f0e0d0c0b0a09080706050403020100",
			Withheld:     true,
		})
		if err != nil {
			t.Fatal(err)
		}
		// The item as a live frame of the sequence after the first copy, which NATS republished.
		next := native.FormatSequence(first + 1)
		live := nats.Header(header.Map())
		live.Del(native.HeaderFrame)
		live.Del(native.HeaderFrameRequest)
		live.Set(native.HeaderNatsSequence, next)
		live.Set(native.HeaderGapFirstSeq, next)
		live.Set(native.HeaderNatsLastSequence, native.FormatSequence(first))
		subject, _, _ := r.subjects()
		if err := c.frames.PublishMsg(&nats.Msg{Subject: subject, Header: live}); err != nil {
			t.Fatal(err)
		}
		if got := refusedOrTaken(t, r, s, first); got.Detail != native.RefusalForbiddenHeader {
			t.Fatalf("the live withheld item was counted %+v, want a frame refused for its forbidden header", got)
		}
		droppedUntouched(t, r, s, first)
	})
	t.Run("body", func(t *testing.T) {
		t.Parallel()
		r, c, _ := withheldStart(t)
		first, hidden := r.store(1), r.store(2)
		c.withhold([]byte(`{"withheld":"body"}`), hidden)
		c.limit = 1
		s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), nil)
		if got := refusedOrTaken(t, r, s, first); got.Detail != native.RefusalForbiddenBody {
			t.Fatalf("the withheld item with a body was counted %+v, want a frame refused for its forbidden body", got)
		}
		c.served(t, 2)
		droppedUntouched(t, r, s, first)
	})
}

// stored is the copy ENVOY_MAILBOXES stores at seq, as a service reads it.
func (s *mailboxCatchup) stored(t *testing.T, seq uint64) native.StoredCopy {
	t.Helper()
	item, err := s.leader.MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatal(err)
	}
	return native.StoredCopy{Subject: item.Subject, Sequence: item.Sequence, StoredAt: item.Time, Headers: item.Header}
}

// refusedOrTaken waits until session s has counted a frame it refused, and returns that count,
// failing t at once when it took the withheld item instead: its host was shown more than the first
// copy or told of a withheld copy, or its position moved past the first copy.
func refusedOrTaken(t *testing.T, r *liveRig, s *nativeclient.Session, first uint64) nativeclient.Count {
	t.Helper()
	return testwait.Until(t, "a frame refused", func() (nativeclient.Count, bool) {
		calls, told := r.host.calls.all(), r.host.withheld.all()
		v, err := s.View(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's view: %v", err)
		}
		if len(calls) > 1 || len(told) != 0 || v.MailboxSeq > first || v.ReadSeq > first {
			t.Fatalf("waiting for a frame refused, the host was shown %q and told %+v, and the session moved to mailbox_seq %d and read_seq %d", shown(calls), told, v.MailboxSeq, v.ReadSeq)
		}
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountFrameRefused {
				return c, true
			}
		}
		return nativeclient.Count{}, false
	})
}

// droppedUntouched fails t unless session s holds its position at the first copy, the one copy its
// host was shown, and the host was told no withheld copy.
func droppedUntouched(t *testing.T, r *liveRig, s *nativeclient.Session, first uint64) {
	t.Helper()
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != first || v.ReadSeq != first {
		t.Fatalf("the session moved its position to mailbox_seq %d and read_seq %d, want both at the first copy %d", v.MailboxSeq, v.ReadSeq, first)
	}
	if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{first}) {
		t.Fatalf("the host was shown copies %v, want only %d", got, first)
	}
	if told := r.host.withheld.all(); len(told) != 0 {
		t.Fatalf("the host was told %+v withheld copies, want none", told)
	}
}

// writeLines is each position write as writeLine writes it.
func writeLines(written []native.NativePosition) []string {
	lines := make([]string, 0, len(written))
	for _, p := range written {
		lines = append(lines, writeLine(p))
	}
	return lines
}
