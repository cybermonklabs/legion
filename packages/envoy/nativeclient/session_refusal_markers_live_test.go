//go:build natslive

package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-refusal-markers on real NATS: the live rig's session, whose host (refusalHost) records each
// refusal notice and answers the first wait and each later one applied once the test lets it, the
// catch-up stand-in built on the contracts (mailboxCatchup, session_withheld_live_test.go), and the
// test as fan-out's marker writer, which stores each refusal marker in ENVOY_MAILBOXES with the
// header native.BuildFanoutMarkerHeader builds (storeFanoutMarker), and its copies with the
// Envoy-Mailbox-Predecessor that skips the marker.

// The times of the first and the latest copy the tests' refusal marker counts refused, in
// milliseconds since the Unix epoch.
const (
	refusalFirstMs  = 1797047700000
	refusalLatestMs = 1797047990500
)

// liveRefusalMarker is the refusal marker fan-out writes into the live rig's mailbox under the
// mailbox stream identity identity: three copies refused at the copies limit, the first at
// refusalFirstMs and the latest at refusalLatestMs.
func liveRefusalMarker(r *liveRig, identity string) native.FanoutMarker {
	return native.FanoutMarker{
		Kind:            native.MarkerRefusal,
		MailboxSubject:  r.mailbox,
		MailboxStreamID: identity,
		RefusalCount:    3,
		RefusalFirstMs:  refusalFirstMs,
		RefusalLastMs:   refusalLatestMs,
		RefusalLimit:    native.RefusalLimitCopies,
		FencePartition:  1,
		FenceSeq:        1,
	}
}

// wantRefusalNotice is the notice the host gets of marker m: its mailbox subject, the id fan-out
// stored it under, read from the Nats-Msg-Id native.BuildFanoutMarkerHeader writes, its count,
// both times and its limit.
func wantRefusalNotice(t *testing.T, r *liveRig, m native.FanoutMarker) nativeclient.RefusalNotice {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(m)
	if err != nil {
		t.Fatal(err)
	}
	return nativeclient.RefusalNotice{
		Context:        r.ctx,
		MailboxSubject: r.mailbox,
		MarkerID:       strings.TrimPrefix(header.Map()[native.HeaderNatsMsgID][0], native.FanoutMsgIDPrefix),
		Count:          3,
		First:          time.UnixMilli(refusalFirstMs).UTC(),
		Latest:         time.UnixMilli(refusalLatestMs).UTC(),
		Limit:          native.RefusalLimitCopies,
	}
}

// refusalHost is the live rig's host with refusal notices of its own: it records each, with how
// many calls the rig's host had been shown when it came, answers the first wait, and answers each
// later one applied once the test closes release.
type refusalHost struct {
	*fakeHost
	notices *recorded[nativeclient.RefusalNotice]
	shown   *recorded[int]
	release chan struct{}
}

func (h *refusalHost) RefusalNotice(ctx context.Context, n nativeclient.RefusalNotice) (nativeclient.HostOutcome, error) {
	first := len(h.notices.all()) == 0
	h.shown.add(len(h.calls.all()))
	h.notices.add(n)
	if first {
		return nativeclient.HostWait, nil
	}
	select {
	case <-h.release:
		return nativeclient.HostApplied, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// refusalRig is the live rig at its position, mailbox_seq 0 under its registration in force, the
// stand-in serving it, the wire tap and the refusal host, with no session yet.
func refusalRig(t *testing.T) (*liveRig, *mailboxCatchup, *wireTap, *refusalHost) {
	t.Helper()
	r, c, tap := withheldStart(t)
	h := &refusalHost{fakeHost: r.host, notices: &recorded[nativeclient.RefusalNotice]{}, shown: &recorded[int]{}, release: make(chan struct{})}
	return r, c, tap, h
}

// start starts the rig's session with h as its host, holding roles, and the tap on its connection,
// and waits until a tail answer has bound it to the stream's identity and, where settled is true,
// its connect read has ended.
func (h *refusalHost) start(t *testing.T, r *liveRig, c *mailboxCatchup, tap *wireTap, settled bool, roles ...nativeclient.HeldRole) *nativeclient.Session {
	t.Helper()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = h
		cfg.Roles = roles
	})
	c.view(t, s, "the session's start", func(v nativeclient.ContextView) bool { return v.Held != "" && !(settled && v.Reading) })
	return s
}

// noticeApplied waits for the host's first notice of marker, stored at m, which it answers wait,
// moves the session's clock to the notice's retry, within Periods.Retry, and waits for the notice
// again. It fails t unless each notice is wantRefusalNotice's, the first came once the host had
// been shown the one copy below the marker, and, while the host holds the second, no position is
// written at or past m. It then lets the host answer applied, and fails t unless the first position
// written past the marker has mailbox_seq and read_seq at m with outcome accounted.
func noticeApplied(t *testing.T, r *liveRig, tap *wireTap, h *refusalHost, marker native.FanoutMarker, m uint64) {
	t.Helper()
	notices := testwait.Until(t, "the notice given again after the host's wait", func() ([]nativeclient.RefusalNotice, bool) {
		if past := writtenFrom(positionsWritten(t, tap.carried.all(), r.ctx), m); len(past) != 0 {
			t.Fatalf("before the host's applied answer the session wrote %q, at or past the marker %d", writeLines(past), m)
		}
		notices := h.notices.all()
		if len(notices) == 1 {
			r.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				switch {
				case len(armed) == 0 || armed[0].After(now.Add(sessionPeriods.Retry)):
					return time.Time{}, false
				case armed[0].Before(now):
					return now, true
				}
				return armed[0], true
			})
		}
		return notices, len(notices) >= 2
	})
	want := wantRefusalNotice(t, r, marker)
	for i, n := range notices {
		if n != want {
			t.Fatalf("notice %d is %+v, want %+v", i+1, n, want)
		}
	}
	if shown := h.shown.all(); shown[0] != 1 {
		t.Fatalf("the first notice came once the host had been shown %d calls, want the one copy below the marker", shown[0])
	}
	if past := writtenFrom(positionsWritten(t, tap.carried.all(), r.ctx), m); len(past) != 0 {
		t.Fatalf("before the host's applied answer the session wrote %q, at or past the marker %d", writeLines(past), m)
	}
	close(h.release)
	past := awaitRecorded(t, "the position written past the marker", tap.carried, func(all []carried) ([]native.NativePosition, bool) {
		past := writtenFrom(positionsWritten(t, all, r.ctx), m)
		return past, len(past) > 0
	})
	if p := past[0]; p.MailboxSeq != m || p.ReadSeq != m || p.Outcome != native.OutcomeAccounted {
		t.Fatalf("the session wrote %q past the marker, want mailbox_seq and read_seq at %d with outcome accounted", writeLine(p), m)
	}
}

// writtenFrom is each of written whose mailbox_seq is at least seq.
func writtenFrom(written []native.NativePosition, seq uint64) []native.NativePosition {
	return slices.DeleteFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq < seq })
}

// deliveredLast is the Nats-Last-Sequence of the republished frame of the message stored at seq, as
// the session's connections were delivered it on the context's live subject.
func deliveredLast(t *testing.T, r *liveRig, tap *wireTap, seq uint64) string {
	t.Helper()
	live, _, _ := r.subjects()
	return awaitRecorded(t, fmt.Sprintf("the republished frame of %d", seq), tap.carried, func(all []carried) (string, bool) {
		for _, m := range messagesOf(all, false) {
			if m.subject == live && headerValue(m.header, native.HeaderFrame) == "" && headerValue(m.header, native.HeaderNatsSequence) == native.FormatSequence(seq) {
				return headerValue(m.header, native.HeaderNatsLastSequence), true
			}
		}
		return "", false
	})
}

// forgedRefusalFrame is a republished frame of marker m at seq, whose predecessor on its mailbox
// subject is last, with stream as its Nats-Stream: the header native.BuildFanoutMarkerHeader builds
// and the lines NATS adds on a republish.
func forgedRefusalFrame(t *testing.T, m native.FanoutMarker, stream string, seq, last uint64) nats.Header {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(m)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := native.FormatNatsTimeStamp(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h := nats.Header(header.Map())
	h[native.HeaderNatsStream] = []string{stream}
	h[native.HeaderNatsSubject] = []string{m.MailboxSubject}
	h[native.HeaderNatsSequence] = []string{native.FormatSequence(seq)}
	h[native.HeaderNatsTimeStamp] = []string{stamp}
	h[native.HeaderNatsLastSequence] = []string{native.FormatSequence(last)}
	return h
}

// go-v-refusal-markers, case 1: a refusal marker at m, stored in the context's mailbox in
// ENVOY_MAILBOXES above a copy at p, reaches the session on a live frame whose Nats-Stream is
// ENVOY_MAILBOXES. The host answers its notice wait once and then applied. The next copy is stored
// while the marker stands, so its Nats-Last-Sequence is m, and in a second run after the stand-in
// deletes the marker, so its Nats-Last-Sequence is p. The host gets the notice with the marker's
// mailbox subject, the id native.FanoutMarkerID gives over the kind, Nats-Subject,
// Envoy-Refusal-Count and Envoy-Refusal-First, the count, both times and the limit, again after its
// wait; the session writes accounted past the marker, mailbox_seq at m, only after the applied
// answer, takes no receipt of the marker, starts no catch-up read and gives the host the next copy.
// Catches: a library that gives no notice, writes past the marker before the host's answer, receipts
// it as a gap, leaves mailbox_seq below it, takes it as a link of the chain or accepts only m as the
// next frame's Nats-Last-Sequence, which starts a read in the second run, or only p, which starts
// one in the first.
func TestGoVRefusalMarkersCase1ALiveRefusalMarkerIsANoticeAndTheNextCopyFollowsIt(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		deleted bool
	}{
		{"the next copy stored while the marker stands", false},
		{"the next copy stored after the stand-in deletes the marker", true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			r, c, tap, h := refusalRig(t)
			s := h.start(t, r, c, tap, true)
			reads := len(c.served(t, 1))
			p := r.store(1)
			r.copies(1)
			marker := liveRefusalMarker(r, c.identity)
			m := storeFanoutMarker(t, r, marker, "")
			noticeApplied(t, r, tap, h, marker, m)

			last := native.FormatSequence(m)
			if run.deleted {
				mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				if err := mailboxes.DeleteMsg(testwait.Context(t), m); err != nil {
					t.Fatalf("delete the marker %d: %v", m, err)
				}
				last = native.FormatSequence(p)
			}
			next := storeAfter(t, r, 2, predecessorOf(t, c, p))
			if got := deliveredLast(t, r, tap, next); got != last {
				t.Fatalf("the next copy's republished Nats-Last-Sequence is %q, want %s", got, last)
			}
			if got := r.copies(2); !slices.Equal(got, []uint64{p, next}) {
				t.Fatalf("the host was shown copies %v, want %d and %d", got, p, next)
			}
			if v := r.view(s, "the next copy written", func(v nativeclient.ContextView) bool { return v.MailboxSeq == next }); v.Reading {
				t.Fatalf("the session reads after the next copy: %+v", v)
			}
			if got := len(c.reads.all()); got != reads {
				t.Fatalf("the stand-in served %d reads, want only the %d before the marker", got, reads)
			}
		})
	}
}

// go-v-refusal-markers, case 2: a frame that carries a refusal marker reaches the session on its
// live subject: a republished frame of the context's own mailbox with ENVOY_NOTIFICATIONS as its
// Nats-Stream, and in a second run, with ENVOY_MAILBOXES, a role frame, as the role service sends
// one, of a refusal marker stored on the mailbox of a role the session holds, the lane fan-out
// writes no refusal marker on. The session drops and counts each as a frame the decoder refuses for
// an invalid header, gives its host no notice and moves no position. Catches: a library that takes
// a refusal marker from a frame of another stream, or from another lane, so that a forged marker
// could pass a real one.
func TestGoVRefusalMarkersCase2AMarkerOfAnotherStreamOrLaneIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		roles []nativeclient.HeldRole
		frame func(t *testing.T, r *liveRig, c *mailboxCatchup, p uint64) nats.Header
	}{
		{"another stream", nil, func(t *testing.T, r *liveRig, c *mailboxCatchup, p uint64) nats.Header {
			return forgedRefusalFrame(t, liveRefusalMarker(r, c.identity), "ENVOY_NOTIFICATIONS", p+1, p)
		}},
		{"a role mailbox", []nativeclient.HeldRole{liveHeldRole(1, 7, 0)}, func(t *testing.T, r *liveRig, c *mailboxCatchup, _ uint64) nats.Header {
			roleMailbox, err := native.RoleMailboxSubject(roleProject, roleName)
			if err != nil {
				t.Fatal(err)
			}
			header, err := native.BuildFanoutMarkerHeader(liveRefusalMarker(r, c.identity))
			if err != nil {
				t.Fatal(err)
			}
			stored := nats.Header(header.Map())
			stored.Del(native.HeaderNatsExpectedLastSubjectSequence)
			stored.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
			seq := storeMessage(t, r, &nats.Msg{Subject: roleMailbox, Header: stored})
			return nats.Header(roleRefusalFrame(t, stored, roleMailbox, c.identity, liveSession+".1.7", seq, 0))
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			r, c, tap, h := refusalRig(t)
			s := h.start(t, r, c, tap, true, run.roles...)
			p := r.store(1)
			r.copies(1)
			r.view(s, "the copy written", func(v nativeclient.ContextView) bool { return v.MailboxSeq == p })
			live, _, _ := r.subjects()
			if err := c.frames.PublishMsg(&nats.Msg{Subject: live, Header: run.frame(t, r, c, p)}); err != nil {
				t.Fatalf("publish the frame: %v", err)
			}
			got := testwait.Until(t, "the frame counted, or its notice", func() (nativeclient.Count, bool) {
				if notices := h.notices.all(); len(notices) != 0 {
					t.Fatalf("the host got the notices %+v, want none", notices)
				}
				for _, count := range r.counts.all() {
					if count.Reason == nativeclient.CountFrameRefused {
						return count, true
					}
				}
				return nativeclient.Count{}, false
			})
			if got.Detail != native.RefusalInvalidHeader {
				t.Fatalf("the frame was counted %+v, want a frame refused for an invalid header", got)
			}
			if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != p || v.ReadSeq != p {
				t.Fatalf("the session moved its position to mailbox_seq %d and read_seq %d, want both kept at %d", v.MailboxSeq, v.ReadSeq, p)
			}
			if calls := r.host.calls.all(); len(calls) != 1 {
				t.Fatalf("the host was shown %q, want only the copy %d", shown(calls), p)
			}
		})
	}
}

// go-v-refusal-markers, case 3: the context's mailbox holds a copy at a, a refusal marker at m, and
// a copy whose Envoy-Mailbox-Predecessor names a, when the session starts; its connect read, on the
// catch-up stand-in, brings the marker in a catch-up frame whose Nats-Stream is ENVOY_MAILBOXES,
// each frame chained to the one before it in the read. The host answers the notice wait once and
// then applied. The host gets the notice case 1 gives the same marker, from a frame that carries no
// Nats-Msg-Id; the session releases the marker in mailbox order, once the copy below it is handled,
// with no predecessor of it to wait for; it finds no gap between the two copies, neither breaking
// the read's chain nor reading again nor reporting one; and it writes accounted past the marker
// only after the applied answer. Catches: a library that takes a refusal marker only from live
// frames or gives no notice, reads its id from Nats-Msg-Id, waits for a predecessor of it, or takes
// it as a link of the predecessor chain.
func TestGoVRefusalMarkersCase3ACatchupFrameOfTheMarkerIsReleasedInMailboxOrder(t *testing.T) {
	t.Parallel()
	r, c, tap, h := refusalRig(t)
	a := r.store(1)
	marker := liveRefusalMarker(r, c.identity)
	m := storeFanoutMarker(t, r, marker, "")
	after := storeAfter(t, r, 2, predecessorOf(t, c, a))
	h.start(t, r, c, tap, false)
	noticeApplied(t, r, tap, h, marker, m)
	if got := r.copies(2); !slices.Equal(got, []uint64{a, after}) {
		t.Fatalf("the host was shown copies %v, want %d and %d", got, a, after)
	}
	reads := c.served(t, 1)
	if len(reads) != 1 || !slices.Equal(reads[0].frames, []uint64{a, m, after}) {
		t.Fatalf("the stand-in served %+v, want one read of %d, %d and %d", reads, a, m, after)
	}
	for _, count := range r.counts.all() {
		if count.Reason == nativeclient.CountChainBreak {
			t.Fatalf("the session broke the read's chain at the marker: %+v", count)
		}
	}
}
