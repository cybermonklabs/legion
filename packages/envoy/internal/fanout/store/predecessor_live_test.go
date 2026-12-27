//go:build natslive

package store_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requirePredecessorChain fails the test unless the messages mailbox holds, read at its leader,
// chain predecessor to predecessor: the first names none, each other names the one before it, a
// term marker's predecessor names that message's stored time, and every other write's a time no
// earlier than that stored time. It returns the messages and, for each, its kind: a copy, a
// marker's Envoy-Marker or a gap marker's Envoy-Gap-Kind.
func requirePredecessorChain(t *testing.T, w *world, mailbox string) ([]bus.SubjectMessage, []string) {
	t.Helper()
	msgs := w.messagesOn(t, native.MailboxStream, mailbox)
	kinds := make([]string, len(msgs))
	for i, msg := range msgs {
		h := natsgo.Header(msg.Header)
		kinds[i] = "copy"
		if marker := h.Get(native.HeaderMarker); marker == native.MarkerGap {
			kinds[i] = h.Get(native.HeaderGapKind)
		} else if marker != "" {
			kinds[i] = marker
		}
		value, named := h[native.HeaderMailboxPredecessor]
		if i == 0 {
			if named {
				t.Fatalf("the first message of %s, a %s at %d, names the predecessor %q, want none", mailbox, kinds[i], msg.Sequence, value)
			}
			continue
		}
		prev := msgs[i-1]
		pred, ok := native.ParseMailboxPredecessor(h.Get(native.HeaderMailboxPredecessor))
		if !named || !ok || pred.Seq != prev.Sequence {
			t.Fatalf("the %s at %d names the predecessor %q, want the message before it, at %d (kinds %v)", kinds[i], msg.Sequence, value, prev.Sequence, kinds)
		}
		switch stored := prev.Time.Add(time.Millisecond - time.Nanosecond).UnixMilli(); {
		case kinds[i] == native.MarkerTerm && pred.UnixMs != stored:
			t.Fatalf("the term marker at %d names the write time %d, want its predecessor's stored time %d", msg.Sequence, pred.UnixMs, stored)
		case pred.UnixMs < stored:
			t.Fatalf("the %s at %d names the write time %d, before its predecessor's stored time %d", kinds[i], msg.Sequence, pred.UnixMs, stored)
		}
	}
	return msgs, kinds
}

// requireTermMarker fails the test unless msg is a term marker whose condition is its own mailbox
// subject's last sequence, the sequence of the message before it, expected.
func requireTermMarker(t *testing.T, msg bus.SubjectMessage, mailbox string, expected uint64) {
	t.Helper()
	h := natsgo.Header(msg.Header)
	if h.Get(native.HeaderMarker) != native.MarkerTerm || h.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != mailbox || h.Get(native.HeaderNatsExpectedLastSubjectSequence) != native.FormatSequence(expected) || h.Get(native.HeaderNatsTTL) == "" {
		t.Fatalf("the message at %d carries %v, want a term marker expecting %d on %s with its Nats-TTL", msg.Sequence, h, expected, mailbox)
	}
}

// (dl17) Each copy, marker and gap marker of one session mailbox names, in
// Envoy-Mailbox-Predecessor, the message before it there, and the first names none. Owner A's first
// write to the empty mailbox comes after a term marker expecting 0 that names no predecessor; A
// stores a copy, a registration marker, a copy whose acknowledgement is lost, so its store again is
// a duplicate answer A confirms as its own, and a retention gap marker. Owner B takes the partition
// over, and its read of the mailbox's last message answers no message, as a deposed leader or a
// failed load answers it: B reads the mailbox through the guard's reads, whose index lists it and
// whose get answers A's gap marker, stores its marker expecting that marker, and B's first copy
// names its marker. Every message chains to the one before it, and the mailbox-fence pair the
// copies carry changes at the takeover.
func TestEachMailboxWriteNamesItsPredecessorAcrossATakeover(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	aProxy.SetLatency(90 * time.Millisecond)
	aw := writerOf(t, a, 0)
	notifications := w.streamID(t, bus.Stream)
	s1 := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, aw, s1.Seq-1)
	c1 := copyTo(s1, sid(p), ctxN(1))
	mailbox := c1.Mailbox
	storeOne(t, aw, c1, s1)
	storeOne(t, aw, copyTo(s1, sid(p), ctxN(2)), s1)
	if _, err := aw.StoreMarker(testnats.Context(t), store.Marker{Kind: native.MarkerRegistration, Mailbox: mailbox, Registration: s1.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1}); err != nil {
		t.Fatalf("A's registration marker: %v", err)
	}
	s2 := w.storedSource(t, w.source(t, p))
	c2 := copyTo(s2, sid(p), ctxN(1))
	lost := aProxy.LoseAnswers(mailbox, "", 1, 0)
	short, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	_, err := aw.Store(short, c2, s2)
	cancel()
	if err == nil {
		t.Fatal("A's copy whose acknowledgement was lost answered stored")
	}
	select {
	case <-lost.Lost():
	default:
		t.Fatal("the proxy dropped no acknowledgement of A's copy")
	}
	storeOne(t, aw, c2, s2)
	if _, err := aw.StoreMarker(testnats.Context(t), store.Marker{Kind: native.GapKindRetention, Mailbox: mailbox, Gap: protocol.Position{StreamID: notifications, Seq: s2.Seq + 1}}); err != nil {
		t.Fatalf("A's retention gap marker: %v", err)
	}
	aMsgs, aKinds := requirePredecessorChain(t, w, mailbox)
	if want := []string{native.MarkerTerm, "copy", native.MarkerRegistration, "copy", native.GapKindRetention}; !slices.Equal(aKinds, want) {
		t.Fatalf("A's writes left %v in %s, want %v", aKinds, mailbox, want)
	}
	requireTermMarker(t, aMsgs[0], mailbox, 0)

	b, _, bProxy := w.acquire(t, 1, config(p, holderB))
	bProxy.SetLatency(90 * time.Millisecond)
	bw := writerOf(t, b, 0)
	missing := bProxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.LastRead(mailbox), 1)
	if repeated := storeOne(t, bw, c2, s2); repeated != aMsgs[3].Sequence {
		t.Fatalf("B's repeat of A's post-checkpoint copy is at %d, want its original sequence %d", repeated, aMsgs[3].Sequence)
	}
	s3 := w.storedSource(t, w.source(t, p))
	storeOne(t, bw, copyTo(s3, sid(p), ctxN(1)), s3)
	fanouttest.RequireReplaced(t, "B's first read of the mailbox's last message", missing)

	msgs, kinds := requirePredecessorChain(t, w, mailbox)
	if want := append(aKinds, native.MarkerTerm, "copy"); !slices.Equal(kinds, want) {
		t.Fatalf("after B's first copy %s holds %v, want %v", mailbox, kinds, want)
	}
	marker, copied := msgs[len(aMsgs)], msgs[len(aMsgs)+1]
	requireTermMarker(t, marker, mailbox, aMsgs[len(aMsgs)-1].Sequence)
	aPair := natsgo.Header(aMsgs[1].Header).Get(native.HeaderNatsExpectedLastSubjectSequence)
	if bPair := natsgo.Header(copied.Header).Get(native.HeaderNatsExpectedLastSubjectSequence); bPair == aPair {
		t.Fatalf("B's copy expects the mailbox fence at %s, A's sequence, want B's own fence", bPair)
	}
}

// (dl17) A term marker counts as the mailbox's tip only by an acknowledgement that is not a
// duplicate: each of its publishes takes a fresh nonce, so a duplicate answer names no store of it
// and proves no tip. The answer to owner A's first term marker is replaced with a duplicate answer
// naming an older sequence, while the stream stores that marker: A reads the mailbox's last
// message again, finds the marker it stored, and stores another expecting it, and A's copy names the
// second marker. Every message chains to the one before it.
func TestATermMarkerTakesNoDuplicateAnswerAsItsTip(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	aProxy.SetLatency(90 * time.Millisecond)
	aw := writerOf(t, a, 0)
	s1 := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, aw, s1.Seq-1)
	c1 := copyTo(s1, sid(p), ctxN(1))
	forged := testnats.Answer{Data: []byte(`{"stream":"` + native.MailboxStream + `","seq":1,"duplicate":true}`)}
	duplicate := aProxy.StaleAnswers(c1.Mailbox, native.HeaderMarker+": "+native.MarkerTerm, 1, forged)
	storeOne(t, aw, c1, s1)
	fanouttest.RequireReplaced(t, "the answer to A's first term marker", duplicate)

	msgs, kinds := requirePredecessorChain(t, w, c1.Mailbox)
	if want := []string{native.MarkerTerm, native.MarkerTerm, "copy"}; !slices.Equal(kinds, want) {
		t.Fatalf("%s holds %v, want two term markers and the copy", c1.Mailbox, kinds)
	}
	requireTermMarker(t, msgs[1], c1.Mailbox, msgs[0].Sequence)
}

func TestALateAcknowledgementAndADuplicateNameTheStoredPredecessorTime(t *testing.T) {
	w := startWorld(t)
	now := clocktest.New(time.Now().Add(time.Second))
	cfg := config(0, holderA)
	cfg.Clock = clocktest.WithNow(clock.Real(), now.Now)
	a, _, proxy := w.acquire(t, 0, cfg)
	proxy.SetLatency(90 * time.Millisecond)
	cw := writerOf(t, a, 0)
	send := func(src protocol.Source) uint64 {
		t.Helper()
		return storeOne(t, cw, copyTo(src, sid(0), ctxN(1)), src)
	}
	s1 := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, cw, s1.Seq-1)
	send(s1)
	s2 := w.storedSource(t, w.source(t, 0))
	mailbox := copyTo(s2, sid(0), ctxN(1)).Mailbox
	last := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, mailbox)
	held := proxy.WithholdPublishAck(native.MailboxStream, last.Sequence+1)
	t.Cleanup(held.Release)
	type result struct {
		seq uint64
		err error
	}
	done := make(chan result, 1)
	go func() {
		seq, err := cw.Store(testnats.Context(t), copyTo(s2, sid(0), ctxN(1)), s2)
		done <- result{seq, err}
	}()
	testwait.Receive(t, "the second copy's held acknowledgement", held.Held())
	now.Advance(30 * time.Second)
	held.Release()
	answer := testwait.Receive(t, "the late acknowledgement's store", done)
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	stored := w.messageAt(t, native.MailboxStream, answer.seq)
	if stored == nil {
		t.Fatal("the acknowledged second copy is missing")
	}
	missing := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(answer.seq), 1)
	s3 := w.storedSource(t, w.source(t, 0))
	_, err := cw.Store(testnats.Context(t), copyTo(s3, sid(0), ctxN(1)), s3)
	if !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("the next copy after a missing stored-time read: %v, want undecided", err)
	}
	fanouttest.RequireReplaced(t, "the predecessor's stored-time read", missing)
	third := send(s3)
	requireHeader(t, "the copy after a late acknowledgement", w.messageAt(t, native.MailboxStream, third), native.HeaderMailboxPredecessor,
		native.FormatSequence(answer.seq)+" "+strconv.FormatInt(stored.Time.Add(time.Millisecond-time.Nanosecond).UnixMilli(), 10))

	now.Advance(time.Hour)
	if again := send(s3); again != third {
		t.Fatalf("the confirmed duplicate is at %d, want %d", again, third)
	}
	fourth := send(w.storedSource(t, w.source(t, 0)))
	previous := w.messageAt(t, native.MailboxStream, third)
	requireHeader(t, "the copy after a duplicate confirmed an hour later", w.messageAt(t, native.MailboxStream, fourth), native.HeaderMailboxPredecessor,
		native.FormatSequence(third)+" "+strconv.FormatInt(previous.Time.Add(time.Millisecond-time.Nanosecond).UnixMilli(), 10))
}

func TestAnExpiredPredecessorNamesTimeZero(t *testing.T) {
	w := startWorld(t)
	now := clocktest.New(time.Now().Add(time.Second))
	cfg := config(0, holderA)
	cfg.Clock = clocktest.WithNow(clock.Real(), now.Now)
	a, _, proxy := w.acquire(t, 0, cfg)
	proxy.SetLatency(90 * time.Millisecond)
	cw := writerOf(t, a, time.Second)
	s1 := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, cw, s1.Seq-1)
	write := copyTo(s1, sid(0), ctxN(1))
	storeOne(t, cw, write, s1)
	s2 := w.storedSource(t, w.source(t, 0))
	last := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, write.Mailbox)
	held := proxy.WithholdPublishAck(native.MailboxStream, last.Sequence+1)
	t.Cleanup(held.Release)
	type result struct {
		seq uint64
		err error
	}
	ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
	defer cancel()
	done := make(chan result, 1)
	go func() {
		seq, err := cw.Store(ctx, copyTo(s2, sid(0), ctxN(1)), s2)
		done <- result{seq, err}
	}()
	testwait.Receive(t, "the predecessor's held acknowledgement", held.Held())
	seq := last.Sequence + 1
	testwait.Until(t, "the known predecessor's short TTL to expire", func() (bool, bool) {
		gone := w.messageAt(t, native.MailboxStream, seq) == nil
		return gone, gone
	})
	now.Advance(30 * time.Second)
	held.Release()
	answer := testwait.Receive(t, "the known predecessor's acknowledgement", done)
	if answer.err != nil || answer.seq != seq {
		t.Fatalf("the late store: %d, %v; want %d", answer.seq, answer.err, seq)
	}
	s3 := w.storedSource(t, w.source(t, 0))
	attempt, stop := context.WithTimeout(testnats.Context(t), 3*time.Second)
	next, err := cw.Store(attempt, copyTo(s3, sid(0), ctxN(1)), s3)
	stop()
	if err != nil {
		t.Fatalf("the next copy could not pass its known expired predecessor: %v", err)
	}
	requireHeader(t, "the known expired predecessor's time", w.messageAt(t, native.MailboxStream, next), native.HeaderMailboxPredecessor,
		native.FormatSequence(seq)+" 0")
	if keys := w.nonceKeys(t, 0); len(keys) != 0 {
		t.Fatalf("a known expired predecessor created nonce keys: %+v", keys)
	}
}

func TestAnExpiredUnconfirmedDuplicateIsRepublishedBeforeSettlement(t *testing.T) {
	w := startWorld(t)
	a, _, proxy := w.acquire(t, 0, config(0, holderA))
	proxy.SetLatency(90 * time.Millisecond)
	cw := writerOf(t, a, time.Second)
	warm := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, cw, warm.Seq-1)
	acknowledged := storeOne(t, cw, copyTo(warm, sid(0), ctxN(1)), warm)
	s1 := w.storedSource(t, w.source(t, 0))
	write := copyTo(s1, sid(0), ctxN(1))
	lost := proxy.LoseAnswers(write.Mailbox, native.HeaderPublicationDigest+": ", 1, 0)
	attempt, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	_, err := cw.Store(attempt, write, s1)
	cancel()
	if err == nil {
		t.Fatal("a lost acknowledgement settled an unidentified copy")
	}
	fanouttest.RequireLost(t, "the raw copy acknowledgement", lost)
	unknown := acknowledged + 1
	testwait.Until(t, "the unidentified raw copy to expire before its duplicate read", func() (bool, bool) {
		gone := w.messageAt(t, native.MailboxStream, unknown) == nil
		return gone, gone
	})
	replacement := storeOne(t, cw, write, s1)
	if replacement <= unknown {
		t.Fatalf("the expired unconfirmed duplicate settled at %d, want a republish past %d", replacement, unknown)
	}
	digest := digestOf(t, "", native.PositionPublicationID(s1.StreamID, s1.Seq), s1.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	keys := w.nonceKeys(t, 0)
	nonce, ok := keys[copyID]
	if len(keys) != 1 || !ok || len(nonce.Nonce) != 32 {
		t.Fatalf("the re-store lacks its persisted nonce: %+v", keys)
	}
	msg := w.messageAt(t, native.MailboxStream, replacement)
	requireHeader(t, "the replacement's deduplication id", msg, native.HeaderNatsMsgID, native.FanoutMsgIDPrefix+copyID+":"+nonce.Nonce)
	requireHeader(t, "the replacement's logical digest", msg, native.HeaderPublicationDigest, digest.String())
	pred, ok := native.ParseMailboxPredecessor(natsgo.Header(msg.Header).Get(native.HeaderMailboxPredecessor))
	if !ok || pred.Seq == unknown {
		t.Fatalf("the replacement moved its predecessor to the unidentified sequence: %+v", pred)
	}
	s2 := w.storedSource(t, w.source(t, 0))
	next := storeOne(t, cw, copyTo(s2, sid(0), ctxN(1)), s2)
	nextPred, ok := native.ParseMailboxPredecessor(natsgo.Header(w.messageAt(t, native.MailboxStream, next).Header).Get(native.HeaderMailboxPredecessor))
	if !ok || nextPred.Seq != replacement || nextPred.UnixMs == 0 {
		t.Fatalf("the next copy names %+v, want confirmed replacement %d with its acknowledgement time", nextPred, replacement)
	}
}

// A mailbox restored from a snapshot starts below the tip its restore discarded. It keeps its
// stores on disk: its claim rests on a snapshot and restore.
func TestARestoredMailboxStartsBelowItsDiscardedTip(t *testing.T) {
	r := startRestoreRig(t)
	a, conn, proxy := r.acquireReconnecting(t, 0, config(0, holderA))
	cw := writerOf(t, a, 0)
	first := r.storedSource(t, r.source(t, 0))
	r.advanceTo(t, a, cw, first.Seq-1)
	mailbox := copyTo(first, sid(0), ctxN(1)).Mailbox
	storeOne(t, cw, copyTo(first, sid(0), ctxN(1)), first)
	r.commit(t, a, cw, first.Seq)
	before := r.messagesOn(t, native.MailboxStream, mailbox)
	snapshot := r.snapshot(t, native.MailboxStream)
	second := r.storedSource(t, r.source(t, 0))
	storeOne(t, cw, copyTo(second, sid(0), ctxN(1)), second)
	r.commit(t, a, cw, second.Seq)
	third := r.storedSource(t, r.source(t, 0))
	oldTip := storeOne(t, cw, copyTo(third, sid(0), ctxN(1)), third)
	r.commit(t, a, cw, third.Seq)
	last := before[len(before)-1].Sequence
	if oldTip < last+2 {
		t.Fatalf("the discarded tip %d is less than two copies above restored tail %d", oldTip, last)
	}
	fourth := r.storedSource(t, r.source(t, 0))
	term := a.Term()
	reconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "the direct writer's storage connection to drop", func() (bool, bool) {
		return conn.IsConnected(), !conn.IsConnected()
	})
	const identity = "mailbox-direct-writer-restored"
	fanouttest.RestoreMailbox(t, r.ops, snapshot, identity)
	proxy.Restore()
	testwait.Until(t, "the direct writer's storage connection to reconnect", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
	})
	ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
	defer cancel()
	if _, err := cw.Store(ctx, copyTo(fourth, sid(0), ctxN(1)), fourth); !errors.Is(err, store.ErrRecoverInPlace) {
		t.Fatalf("the copy before recovery answered %v, want ErrRecoverInPlace", err)
	}
	rec, err := cw.RecoverInPlace(ctx, third.Position())
	if err != nil {
		t.Fatal(err)
	}
	// This direct writer has no registered contexts; the real rebuild has no mailbox markers to owe.
	arm := r.arm(t, cw, rec.Chain, protocol.State{Applied: rec.After})
	if err := cw.Rebuild(ctx, rec, arm); err != nil {
		t.Fatal(err)
	}
	if a.Term() != term {
		t.Fatalf("the restore changed owner term %d to %d, want in-place recovery", term, a.Term())
	}
	if held := r.messagesOn(t, native.MailboxStream, mailbox); len(held) != len(before) {
		t.Fatalf("the unregistered mailbox gained %d writes during recovery, want none", len(held)-len(before))
	}
	copySeq := storeOne(t, cw, copyTo(fourth, sid(0), ctxN(1)), fourth)
	messages, _ := requirePredecessorChain(t, r.world, mailbox)
	if len(messages) != len(before)+2 {
		t.Fatalf("the restored mailbox holds %d writes, want %d plus its new term marker and copy", len(messages), len(before))
	}
	marker, copied := messages[len(before)], messages[len(before)+1]
	requireTermMarker(t, marker, mailbox, last)
	pred, ok := native.ParseMailboxPredecessor(natsgo.Header(copied.Header).Get(native.HeaderMailboxPredecessor))
	if marker.Sequence >= oldTip || copied.Sequence != copySeq || !ok || pred.Seq != marker.Sequence || pred.Seq == oldTip {
		t.Fatalf("the restored copy at %d names %+v after marker %d, want that marker below discarded tip %d", copySeq, pred, marker.Sequence, oldTip)
	}
	requireHeader(t, "the restored direct copy", &copied, native.HeaderMailboxStreamID, identity)
}

// A term marker's tip read is a leader read whose "no message" answer starts a write expecting the
// mailbox subject to hold nothing, so it follows the guard's reader rule: after a "no message", the
// subject is read in ENVOY_MAILBOXES' index and again (bus.ReadSubjectMessage). A mailbox holding a
// message its leader lists and does not hand over, which the rig's proxy stands in for by answering
// "no message" to every get of the mailbox's last message, ends the copy's store unavailable
// (store.ErrKeyUnavailable) with no term marker and no copy published, counted once under writer
// fanout, and the owner goes on. Once the mailbox reads again, the copy's store comes after a term
// marker that expects the message the mailbox held and names it.
func TestATermMarkerOverAListedUnreadableTipAnswersUnavailable(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	const p = 0
	cfg, registry := guarded(p, holderA)
	conn, _, proxy := w.fanout(t, 0)
	owner, err := store.Acquire(ctx, conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition %d: %v", p, err)
	}
	cw := writerOf(t, owner, 0)
	src := w.storedSource(t, w.source(t, p))
	write := copyTo(src, sid(p), ctxN(1))
	held := w.publish(t, write.Mailbox, native.MailboxStream)
	read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), lastBySubject(write.Mailbox), testnats.UntilReleased)
	proxy.TakeSubjects(t)
	_, err = cw.Store(ctx, write, src)
	requireUnavailable(t, "the copy's term marker", err, registry, native.MailboxStream, 1, proxy, write.Mailbox)
	if err := owner.Err(); err != nil {
		t.Fatalf("the owner stopped at a mailbox its leader cannot read: %v", err)
	}
	read.Release()
	copied := storeOne(t, cw, write, src)
	msgs := w.messagesOn(t, native.MailboxStream, write.Mailbox)
	if len(msgs) != 3 || msgs[0].Sequence != held || msgs[2].Sequence != copied {
		t.Fatalf("the mailbox holds %d messages, want the one at %d, the copy's term marker and the copy at %d", len(msgs), held, copied)
	}
	requireTermMarker(t, msgs[1], write.Mailbox, held)
}

// A term marker the stream answers as a wrong last sequence, 10164, may still be stored: the
// writer reads the mailbox again, finds its own marker there under the marker's own Nats-Msg-Id,
// and takes it as the tip, storing no second marker. The proxy answers 10164 to A's first term
// marker while the stream stores it: the mailbox holds that one marker, expecting 0, and A's copy
// naming it.
func TestATermMarkerRefusedAsAWrongLastSequenceTakesItsOwnStoredMarker(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	s1 := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, aw, s1.Seq-1)
	c1 := copyTo(s1, sid(p), ctxN(1))
	refused := proxy.StaleAnswers(c1.Mailbox, native.HeaderMarker+": "+native.MarkerTerm, 1, wrongLastSequence(10164))
	copied := storeOne(t, aw, c1, s1)
	fanouttest.RequireReplaced(t, "the answer to A's term marker", refused)

	msgs, kinds := requirePredecessorChain(t, w, c1.Mailbox)
	if want := []string{native.MarkerTerm, "copy"}; !slices.Equal(kinds, want) || msgs[1].Sequence != copied {
		t.Fatalf("%s holds %v, the copy at %d; want %v, the copy at %d", c1.Mailbox, kinds, msgs[len(msgs)-1].Sequence, want, copied)
	}
	requireTermMarker(t, msgs[0], c1.Mailbox, 0)
}

// A term marker whose publish got no answer may still be stored, so before the writer stores
// another on the mailbox it reads the mailbox at its leader: where the last message is that marker,
// under its own Nats-Msg-Id and the writer's ENVOY_MAILBOXES identity, it is the tip, and no other
// marker is stored. A marker the writer stores after such a read expects the last message the read
// found, so where the unanswered one lands first that expectation refuses the second, and the read
// before the next attempt takes the first as the tip. On each of three mailboxes, the answer to
// owner A's first term marker is lost in its own way: the stream stores the marker and the proxy
// drops its answer; the proxy drops the publish, so it never reaches the server; the proxy holds
// the publish until A's next attempt has sent its own marker, and then sends both. A's write fails
// and is stored again, and the mailbox holds one term marker, expecting the empty mailbox, and the
// copy naming it.
func TestATermMarkerWhoseAnswerIsLostIsReadBackNotStoredAgain(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	s1 := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, aw, s1.Seq-1)
	term := native.HeaderMarker + ": " + native.MarkerTerm
	type rig struct {
		write   protocol.Write
		markers *testnats.RecordedPublishes
	}
	for i, row := range []struct {
		name      string
		lose      func(t *testing.T, r rig) uint64
		published int
		standing  int
	}{
		{
			name: "the stream stores the marker and its answer is lost",
			lose: func(t *testing.T, r rig) uint64 {
				lost := proxy.LoseAnswers(r.write.Mailbox, term, 1, 0)
				abandonStore(t, aw, r.write, s1, "the proxy's drop of the answer to A's first term marker", lost.Lost())
				return storeOne(t, aw, r.write, s1)
			},
			published: 1,
			standing:  0,
		},
		{
			name: "the marker never reaches the server",
			lose: func(t *testing.T, r rig) uint64 {
				held := proxy.Withhold(r.write.Mailbox, term)
				t.Cleanup(held.Release)
				abandonStore(t, aw, r.write, s1, "A's first term marker, held at the proxy", held.Held())
				held.Drop()
				return storeOne(t, aw, r.write, s1)
			},
			published: 2,
			standing:  1,
		},
		{
			name: "the marker reaches the server only after the next attempt sends another",
			lose: func(t *testing.T, r rig) uint64 {
				held := proxy.Withhold(r.write.Mailbox, term)
				t.Cleanup(held.Release)
				abandonStore(t, aw, r.write, s1, "A's first term marker, held at the proxy", held.Held())
				type result struct {
					seq uint64
					err error
				}
				done := make(chan result, 1)
				go func() {
					seq, err := aw.Store(testnats.Context(t), r.write, s1)
					done <- result{seq, err}
				}()
				testwait.UntilBeforeAnswer(t, "A's second term marker, held behind its first", "A's write again", done, func() (int, bool) {
					n := len(termMarkerIDs(t, r.markers))
					return n, n == 2
				})
				held.Release()
				stored := testwait.Receive(t, "A's write once both markers reach the server", done)
				if stored.err != nil {
					t.Fatalf("A's write again: %v", stored.err)
				}
				return stored.seq
			},
			published: 2,
			standing:  0,
		},
	} {
		c := copyTo(s1, sid(p), ctxN(i+1))
		t.Run(row.name, func(t *testing.T) {
			markers := proxy.RecordPublishes(c.Mailbox)
			copied := row.lose(t, rig{write: c, markers: markers})

			msgs, kinds := requirePredecessorChain(t, w, c.Mailbox)
			if want := []string{native.MarkerTerm, "copy"}; !slices.Equal(kinds, want) || msgs[1].Sequence != copied {
				t.Fatalf("%s holds %v, the copy at %d; want %v, the copy at %d", c.Mailbox, kinds, msgs[len(msgs)-1].Sequence, want, copied)
			}
			requireTermMarker(t, msgs[0], c.Mailbox, 0)
			ids := termMarkerIDs(t, markers)
			if stored := natsgo.Header(msgs[0].Header).Get(native.HeaderNatsMsgID); len(ids) != row.published || ids[row.standing] != stored {
				t.Fatalf("A published the term markers %q and %s holds %s; want %d published, the one at %d stored", ids, c.Mailbox, stored, row.published, row.standing)
			}
		})
	}
}

// A term marker that got no answer is the mailbox's tip only under the ENVOY_MAILBOXES identity it
// was sent under: after a restore that gave the stream another identity, the next write to the
// mailbox comes after a term marker under the new identity. Owner A's first term marker on a
// mailbox loses its answer while the stream stores it, so the mailbox holds that marker alone;
// ENVOY_MAILBOXES is restored from a snapshot that holds it, under another identity, and A recovers
// in place. A's write then comes after a second term marker, under the new identity, that expects
// the first and names it.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestAnUnansweredTermMarkerIsNoTipUnderARestoredMailboxIdentity(t *testing.T) {
	r := startRestoreRig(t)
	a, conn, proxy := r.acquireReconnecting(t, 0, config(0, holderA))
	cw := writerOf(t, a, 0)
	first := r.storedSource(t, r.source(t, 0))
	r.advanceTo(t, a, cw, first.Seq-1)
	write := copyTo(first, sid(0), ctxN(1))
	lost := proxy.LoseAnswers(write.Mailbox, native.HeaderMarker+": "+native.MarkerTerm, 1, 0)
	abandonStore(t, cw, write, first, "the proxy's drop of the answer to A's first term marker", lost.Lost())
	before := r.messagesOn(t, native.MailboxStream, write.Mailbox)
	if len(before) != 1 {
		t.Fatalf("%s holds %d messages before the restore, want A's unanswered term marker alone", write.Mailbox, len(before))
	}
	snapshot := r.snapshot(t, native.MailboxStream)
	reconnects := conn.Stats().Reconnects
	proxy.Cut()
	testwait.Until(t, "A's storage connection to drop", func() (bool, bool) {
		return conn.IsConnected(), !conn.IsConnected()
	})
	const identity = "mailbox-unanswered-marker-restored"
	fanouttest.RestoreMailbox(t, r.ops, snapshot, identity)
	proxy.Restore()
	testwait.Until(t, "A's storage connection to reconnect", func() (uint64, bool) {
		return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
	})
	ctx := testnats.Context(t)
	if _, err := cw.Store(ctx, write, first); !errors.Is(err, store.ErrRecoverInPlace) {
		t.Fatalf("A's write before its recovery answered %v, want ErrRecoverInPlace", err)
	}
	rec, err := cw.RecoverInPlace(ctx, protocol.Position{StreamID: first.StreamID, Seq: first.Seq - 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := cw.Rebuild(ctx, rec, r.arm(t, cw, rec.Chain, protocol.State{Applied: rec.After})); err != nil {
		t.Fatal(err)
	}
	copied := storeOne(t, cw, write, first)

	msgs, kinds := requirePredecessorChain(t, r.world, write.Mailbox)
	if want := []string{native.MarkerTerm, native.MarkerTerm, "copy"}; !slices.Equal(kinds, want) || msgs[2].Sequence != copied {
		t.Fatalf("%s holds %v, the copy at %d; want %v, the copy at %d", write.Mailbox, kinds, msgs[len(msgs)-1].Sequence, want, copied)
	}
	requireTermMarker(t, msgs[1], write.Mailbox, before[0].Sequence)
	requireHeader(t, "the term marker after the restore", &msgs[1], native.HeaderMailboxStreamID, identity)
}

func abandonStore(t *testing.T, cw *store.CopyWriter, write protocol.Write, src protocol.Source, what string, sent <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := cw.Store(ctx, write, src)
		done <- err
	}()
	testwait.Receive(t, what, sent)
	cancel()
	if err := testwait.Receive(t, "the write once its context ends", done); err == nil {
		t.Fatal("a write whose term marker got no answer answered stored")
	}
}

func termMarkerIDs(t *testing.T, recorded *testnats.RecordedPublishes) []string {
	t.Helper()
	var ids []string
	for _, publish := range recorded.Publishes() {
		h, err := natsgo.DecodeHeadersMsg(publish.Header)
		if err != nil {
			t.Fatalf("decode the header block of the publish on %s: %v", publish.Subject, err)
		}
		if h.Get(native.HeaderMarker) == native.MarkerTerm {
			ids = append(ids, h.Get(native.HeaderNatsMsgID))
		}
	}
	return ids
}
