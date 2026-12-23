//go:build natslive

package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-term-markers on real NATS: the live rig's session and host (fakeHost), which records each
// copy and gap it gets, the catch-up stand-in built on the contracts (mailboxCatchup,
// session_withheld_live_test.go), which answers unavailable to a read past a stored message whose
// Envoy-Mailbox-Predecessor value does not parse, and the test as the mailbox writer, which stores
// copies and term markers with the headers the contracts build and the predecessor value it names.

// badPredecessor is an Envoy-Mailbox-Predecessor value native.ParseMailboxPredecessor refuses: its
// sequence has a leading zero.
const badPredecessor = "07 1797048000123"

// predecessorOf is the Envoy-Mailbox-Predecessor value that names the message ENVOY_MAILBOXES
// stores at seq: its sequence and its stored time.
func predecessorOf(t *testing.T, c *mailboxCatchup, seq uint64) string {
	t.Helper()
	value, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: seq, UnixMs: c.stored(t, seq).StoredAt.UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// storeAfter stores the session's nth copy in the context's mailbox as fan-out writes one that
// follows another message on its mailbox subject, with predecessor as its Envoy-Mailbox-Predecessor
// value, less its mailbox fence, and returns its sequence.
func storeAfter(t *testing.T, r *liveRig, n int, predecessor string) uint64 {
	t.Helper()
	h := nats.Header(r.storedHeader(r.writer.MailboxIdentity(), uint64(n)))
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	h.Set(native.HeaderMailboxPredecessor, predecessor)
	return storeMessage(t, r, &nats.Msg{Subject: r.mailbox, Header: h, Data: r.envelope(n)})
}

// storeFanoutMarker stores marker m in its mailbox with the header fan-out writes
// (native.BuildFanoutMarkerHeader), with predecessor as its Envoy-Mailbox-Predecessor value where it
// is not empty, and returns its sequence. A term marker keeps the condition its header names, its
// mailbox subject's last sequence; any other marker goes less its mailbox fence, as
// catchuptest.Writer stores one.
func storeFanoutMarker(t *testing.T, r *liveRig, m native.FanoutMarker, predecessor string) uint64 {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(m)
	if err != nil {
		t.Fatalf("the header of a %s marker: %v", m.Kind, err)
	}
	h := nats.Header(header.Map())
	if m.Kind != native.MarkerTerm {
		h.Del(native.HeaderNatsExpectedLastSubjectSequence)
		h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	}
	if predecessor != "" {
		h.Set(native.HeaderMailboxPredecessor, predecessor)
	}
	return storeMessage(t, r, &nats.Msg{Subject: m.MailboxSubject, Header: h})
}

// storeMessage stores msg in ENVOY_MAILBOXES and returns its sequence.
func storeMessage(t *testing.T, r *liveRig, msg *nats.Msg) uint64 {
	t.Helper()
	ack, err := r.operator.PublishMsg(testwait.Context(t), msg)
	if err != nil || ack.Duplicate {
		t.Fatalf("store on %s: %+v, %v", msg.Subject, ack, err)
	}
	return ack.Sequence
}

// termMarker is the term marker of an owner term's first write to the context's mailbox, whose
// last sequence is expected, under the mailbox stream identity identity.
func termMarker(r *liveRig, identity string, expected uint64) native.FanoutMarker {
	return native.FanoutMarker{Kind: native.MarkerTerm, MailboxSubject: r.mailbox, MailboxStreamID: identity, ExpectedSeq: expected, Nonce: id.New()}
}

// termStart starts the live rig's session as withheldStart does, and waits until its connect read
// has ended.
func termStart(t *testing.T) (*liveRig, *mailboxCatchup, *wireTap, *nativeclient.Session) {
	t.Helper()
	r, c, tap := withheldStart(t)
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	c.view(t, s, "the connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	return r, c, tap, s
}

// retriedAfterRefusal waits until the stand-in has answered a read unavailable, moving the
// session's clock to each deadline it arms within the stand-in's retry interval, and then for the
// read after it, and fails t unless that read came at least the retry interval later on the
// session's clock, from the refused read's cursor.
func retriedAfterRefusal(t *testing.T, r *liveRig, c *mailboxCatchup) {
	t.Helper()
	var refused, again servedRead
	testwait.Until(t, "a refused read and the read after it", func() (struct{}, bool) {
		if failures := c.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		reads := c.reads.all()
		i := slices.IndexFunc(reads, func(read servedRead) bool { return read.refused })
		if i >= 0 && i+1 < len(reads) {
			refused, again = reads[i], reads[i+1]
			return struct{}{}, true
		}
		if i >= 0 {
			r.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				switch {
				case len(armed) == 0 || armed[0].After(now.Add(readRetry+time.Second)):
					return time.Time{}, false
				case armed[0].Before(now):
					return now, true
				}
				return armed[0], true
			})
		}
		return struct{}{}, false
	})
	if waited := again.at.Sub(refused.at); waited < readRetry {
		t.Fatalf("the read went again %s after its unavailable answer, want at least %s", waited, readRetry)
	}
	if cursorOf(again.request) != cursorOf(refused.request) {
		t.Fatalf("the read went again as %q after %q, want the same cursor", requestLines([]listenerwire.CatchupCatchupRequest{again.request}), requestLines([]listenerwire.CatchupCatchupRequest{refused.request}))
	}
}

// refusedBelow waits until session s has counted a frame it refused, and returns that count,
// failing t at once when the session's position has reached seq, the frame whose predecessor does
// not parse, or its host has been shown more than before calls. A session whose position passed
// that frame never reads past it, so the wait for its retried read would only reach its bound:
// the position is checked here. The view is read after the counts and the host's calls, so it
// holds every step that made them.
func refusedBelow(t *testing.T, r *liveRig, s *nativeclient.Session, seq uint64, before int) nativeclient.Count {
	t.Helper()
	return testwait.Until(t, "a count of "+nativeclient.CountFrameRefused, func() (nativeclient.Count, bool) {
		calls, counts := r.host.calls.all(), r.counts.all()
		v, err := s.View(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's view: %v", err)
		}
		if v.MailboxSeq >= seq || v.ReadSeq >= seq {
			t.Fatalf("waiting for a count of %s, the session moved its position to mailbox_seq %d and read_seq %d, past the frame %d whose predecessor does not parse", nativeclient.CountFrameRefused, v.MailboxSeq, v.ReadSeq, seq)
		}
		if len(calls) > before {
			t.Fatalf("waiting for a count of %s, the host was shown %q", nativeclient.CountFrameRefused, shown(calls))
		}
		for _, n := range counts {
			if n.Reason == nativeclient.CountFrameRefused {
				return n, true
			}
		}
		return nativeclient.Count{}, false
	})
}

// go-v-term-markers, case 1: on a live frame, a session-mailbox copy whose Envoy-Mailbox-Predecessor
// value does not parse, followed by a valid copy that names it as its predecessor; the catch-up
// stand-in answers unavailable to a read past the first. The library counts the first copy, gives
// its host nothing from it and moves no position past it, so mailbox_seq stays below it and the copy
// after it waits, and on the unavailable answer asks the read again after the retry interval.
// Catches: a library that moves its position past the copy whose header does not parse, or gives
// its host that copy.
func TestGoVTermMarkersCase1ACopyWhosePredecessorDoesNotParseIsDropped(t *testing.T) {
	t.Parallel()
	r, c, _, s := termStart(t)
	bad := storeAfter(t, r, 1, badPredecessor)
	storeAfter(t, r, 2, predecessorOf(t, c, bad))
	if got := refusedBelow(t, r, s, bad, 0); got.Detail != native.RefusalInvalidHeader {
		t.Fatalf("the copy whose predecessor does not parse was counted %+v, want a frame refused for an invalid header", got)
	}
	retriedAfterRefusal(t, r, c)
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq >= bad || v.ReadSeq >= bad {
		t.Fatalf("the session moved its position to mailbox_seq %d and read_seq %d, past the copy %d whose predecessor does not parse", v.MailboxSeq, v.ReadSeq, bad)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %q, want nothing", shown(calls))
	}
}

// go-v-term-markers, case 2, on live frames: a term marker that names its stored predecessor Q,
// followed by a copy that names the marker. The host gets nothing for the marker and gets the copy
// after it, and the library's write past the marker has outcome accounted. In a second run the
// term marker carries an Envoy-Mailbox-Stream-Id other than the identity catch-up's tail answer
// then names: the library drops and counts it, as every buffered frame that names another identity,
// and gives its host nothing for it. In a third run its Envoy-Mailbox-Predecessor value does not
// parse: the library drops and counts it, moves no position past it, and on the stand-in's
// unavailable answer to a read past it asks the read again after the retry interval. Catches: a
// library that gives its host the term marker, or never passes it so that the copy after it waits;
// one that takes a term marker without the checks a copy must pass, which takes the marker of the
// second run; and one that checks the predecessor header on data copies only, which passes the
// marker of the third run.
func TestGoVTermMarkersCase2ATermMarkerIsCheckedLikeACopy(t *testing.T) {
	t.Parallel()
	t.Run("passed", func(t *testing.T) {
		t.Parallel()
		r, c, tap, _ := termStart(t)
		q := r.store(1)
		r.copies(1)
		term := storeFanoutMarker(t, r, termMarker(r, c.identity, q), predecessorOf(t, c, q))
		after := storeAfter(t, r, 2, predecessorOf(t, c, term))
		if got := r.copies(2); !slices.Equal(got, []uint64{q, after}) {
			t.Fatalf("the host was shown copies %v, want %d and %d", got, q, after)
		}
		written := awaitRecorded(t, "the position written past the copy after the marker", tap.carried, func(all []carried) ([]native.NativePosition, bool) {
			written := positionsWritten(t, all, r.ctx)
			return written, slices.ContainsFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq >= after })
		})
		if !slices.ContainsFunc(written, func(p native.NativePosition) bool {
			return p.MailboxSeq == term && p.Outcome == native.OutcomeAccounted
		}) {
			t.Fatalf("the session wrote %q, want a write past the term marker %d with outcome accounted", writeLines(written), term)
		}
	})
	t.Run("another identity", func(t *testing.T) {
		t.Parallel()
		r, c, _, s := termStart(t)
		q := r.store(1)
		r.copies(1)
		other := "other-identity-" + id.New()
		storeFanoutMarker(t, r, termMarker(r, other, q), predecessorOf(t, c, q))
		var dropped *nativeclient.Count
		v := r.awaitView(s, "the term marker of another identity dropped, or passed", func(v nativeclient.ContextView) bool {
			for _, c := range r.counts.all() {
				if c.Reason == nativeclient.CountWrongIdentity {
					dropped = &c
				}
			}
			return dropped != nil || v.MailboxSeq > q
		})
		if dropped == nil || dropped.Detail != other || v.MailboxSeq != q {
			t.Fatalf("the session counted %+v and moved mailbox_seq to %d, want the marker of identity %s dropped and mailbox_seq kept at %d", dropped, v.MailboxSeq, other, q)
		}
		if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{q}) {
			t.Fatalf("the host was shown copies %v, want only %d", got, q)
		}
	})
	t.Run("predecessor that does not parse", func(t *testing.T) {
		t.Parallel()
		r, c, _, s := termStart(t)
		q := r.store(1)
		r.copies(1)
		term := storeFanoutMarker(t, r, termMarker(r, c.identity, q), badPredecessor)
		storeAfter(t, r, 2, predecessorOf(t, c, term))
		if got := refusedBelow(t, r, s, term, 1); got.Detail != native.RefusalInvalidHeader {
			t.Fatalf("the term marker whose predecessor does not parse was counted %+v, want a frame refused for an invalid header", got)
		}
		retriedAfterRefusal(t, r, c)
		if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != q || v.ReadSeq != q {
			t.Fatalf("the session moved its position to mailbox_seq %d and read_seq %d, want both at %d below the marker", v.MailboxSeq, v.ReadSeq, q)
		}
		if got := copiesShown(t, r.host.calls.all()); !slices.Equal(got, []uint64{q}) {
			t.Fatalf("the host was shown copies %v, want only %d", got, q)
		}
	})
}
