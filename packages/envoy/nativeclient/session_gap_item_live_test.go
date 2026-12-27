//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-gap-markers, case 4, on real NATS with the real catch-up service. It needs a catch-up whose
// tail check offers predecessor mail while a predecessor holds a retention gap item due for the
// successor, and whose inherited read sends that item, built through the contracts frame builder's
// option beside Withheld (native.ServiceFrame.RetentionGapItem), in place of the predecessor's copy
// that is not for the successor and whose stored predecessor retention removed.

// gapItemTopic is the topic of the predecessor's copy that is not for the successor: it is none of
// the predecessor's direct mail, so catch-up inherits none of it.
const gapItemTopic = "notifications.team.alpha"

// gapItemHost is the host stand-in of case 4: the durable stand-in for everything but gaps, and a
// ReportGap that records each report it gets, holds its answer until release closes, and keeps one
// record of each session gap by the fields its report carries, as a host keys a session gap,
// answering already_applied for a gap its record holds. Each answer is recorded with its outcome.
type gapItemHost struct {
	*standIn
	reports *recorded[nativeclient.Gap]
	answers *recorded[hostAnswer]
	release chan struct{}
}

// newGapItemHost is a gapItemHost over run, one run of the host process, whose answers wait for
// release when held and go at once otherwise.
func newGapItemHost(run *standIn, held bool) *gapItemHost {
	h := &gapItemHost{standIn: run, reports: &recorded[nativeclient.Gap]{}, answers: &recorded[hostAnswer]{}, release: make(chan struct{})}
	if !held {
		close(h.release)
	}
	return h
}

func (h *gapItemHost) ReportGap(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	h.reports.add(g)
	select {
	case <-h.release:
	case <-ctx.Done():
		return nativeclient.HostError, ctx.Err()
	}
	outcome := nativeclient.HostApplied
	if h.record.recordGap(liveSession, fmt.Sprintf("%s %s %s %d", g.Kind, g.MailboxStreamID, g.MailboxSubject, g.MailboxSeq), func() {}) {
		outcome = nativeclient.HostAlreadyApplied
	}
	h.answers.add(hostAnswer{call: hostCall{gap: &g}, outcome: outcome})
	return outcome, nil
}

// gapItemSetup is removedSetup whose C is a copy of gapItemTopic and so not for the successor; no
// later copy is for the successor.
func gapItemSetup(t *testing.T) (*liveRig, string, uint64) {
	t.Helper()
	return removedSetup(t, func(r *liveRig, mailbox, pctx string, pred native.MailboxPredecessor) uint64 {
		return storeAfterRemoved(t, r, mailbox, pctx, pred)
	})
}

// removedSetup starts the rig, its context's position and the real catch-up service, whose chain
// links the session to predecessor P (inheritedP), gone. P's mailbox gets B, P's direct copy, which
// is for the successor, then C, the copy store stores, whose Envoy-Mailbox-Predecessor names B. B is
// then deleted, which leaves the stream as retention would leave it, with no wait for an age. It
// returns the rig, P's mailbox and C's sequence.
func removedSetup(t *testing.T, store func(r *liveRig, mailbox, pctx string, pred native.MailboxPredecessor) uint64) (*liveRig, string, uint64) {
	t.Helper()
	r := newLiveRig(t, false)
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	pctx := inheritedContext(t, inheritedP)
	mailbox, err := native.SessionMailboxSubject(inheritedP, pctx)
	if err != nil {
		t.Fatal(err)
	}
	operator := &bus.Client{Conn: r.operator.Conn()}
	removed := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(1)})
	item := store(r, mailbox, pctx, native.MailboxPredecessor{Seq: removed})
	mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := mailboxes.DeleteMsg(testwait.Context(t), removed); err != nil {
		t.Fatalf("delete P's copy at %d: %v", removed, err)
	}
	if _, err := operator.MessageAt(testwait.Context(t), native.MailboxStream, removed); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("P's copy at %d is still stored after its delete: %v", removed, err)
	}
	return r, mailbox, item
}

// storeAfterRemoved stores on mailbox, context pctx's of the predecessor, a copy of gapItemTopic
// with the header fan-out writes, less its mailbox fence as catchuptest.Writer writes it, and an
// Envoy-Mailbox-Predecessor that names pred, and returns the sequence the stream stored it at.
func storeAfterRemoved(t *testing.T, r *liveRig, mailbox, pctx string, pred native.MailboxPredecessor) uint64 {
	t.Helper()
	headers, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   gapItemTopic,
		SourceStreamID:  r.writer.NotificationsIdentity(),
		SourceSeq:       2,
		Sender:          "ses_catchup_sender",
		PublicationID:   native.MsgIDPublicationID(id.New()),
		MailboxSubject:  mailbox,
		MailboxStreamID: r.writer.MailboxIdentity(),
		SessionContexts: []string{pctx},
		ContextCap:      catchuptest.ContextCap,
	})
	if err != nil {
		t.Fatalf("the header of the predecessor's copy: %v", err)
	}
	header := nats.Header(headers.Map())
	header.Del(native.HeaderNatsExpectedLastSubjectSequence)
	header.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	value, err := native.FormatMailboxPredecessor(pred)
	if err != nil {
		t.Fatal(err)
	}
	header.Set(native.HeaderMailboxPredecessor, value)
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ack, err := js.PublishMsg(testwait.Context(t), &nats.Msg{Subject: mailbox, Header: header, Data: r.envelope(2)})
	if err != nil {
		t.Fatalf("store the predecessor's copy: %v", err)
	}
	return ack.Sequence
}

// itemFrame is the catch-up frame of the item at seq of mailbox that the server delivered to the
// session on tap under inherited read request, or under any request for "", and whether there is
// one.
func itemFrame(r *liveRig, tap *wireTap, mailbox string, seq uint64, request string) (wireMessage, bool) {
	live, _, _ := r.subjects()
	for _, m := range messagesOf(tap.carried.all(), false) {
		if m.subject == live && headerValue(m.header, native.HeaderFrame) == native.FrameKindCatchup &&
			headerValue(m.header, native.HeaderNatsSubject) == mailbox && headerValue(m.header, native.HeaderNatsSequence) == native.FormatSequence(seq) &&
			(request == "" || headerValue(m.header, native.HeaderFrameRequest) == request) {
			return m, true
		}
	}
	return wireMessage{}, false
}

// awaitItemFrame waits for itemFrame, moving the session's clock to each retry it arms meanwhile
// (moveRetries).
func awaitItemFrame(t *testing.T, r *liveRig, tap *wireTap, mailbox string, seq uint64, request string) wireMessage {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a catch-up frame of %d of %s on the session's wire", seq, mailbox), func() (wireMessage, bool) {
		r.moveRetries()
		return itemFrame(r, tap, mailbox, seq, request)
	})
}

// inheritedAnswered says whether the server has delivered to the session on tap catch-up's answer
// to inherited read request.
func inheritedAnswered(tap *wireTap, request string) bool {
	for _, m := range messagesOf(tap.carried.all(), false) {
		if !strings.Contains(string(m.body), request) {
			continue
		}
		if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](m.body); err == nil && answer.RequestID == request {
			return true
		}
	}
	return false
}

// progressReports is the progress each tail check and inherited read on tap carried, in the order
// the session sent them; the session's own catch-up reads carry none.
func progressReports(t *testing.T, tap *wireTap, ctx string) []native.ProgressReport {
	t.Helper()
	tail, inherited := serviceSubject(t, listenerwire.CatchupVerbTail, ctx), serviceSubject(t, listenerwire.CatchupVerbInherited, ctx)
	var out []native.ProgressReport
	for _, m := range messagesOf(tap.carried.all(), true) {
		switch m.subject {
		case tail:
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](m.body)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, inheritedTailProgress(req))
		case inherited:
			req, err := native.DecodeInheritedReadRequest(m.body)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, req.Progress)
		}
	}
	return out
}

// wireHeaderNames is the name of each header line of header as it crossed the wire, sorted.
func wireHeaderNames(header string) []string {
	var names []string
	lines := strings.Split(header, "\r\n")
	for _, line := range lines[min(1, len(lines)):] {
		if name, _, ok := strings.Cut(line, ":"); ok {
			names = append(names, strings.TrimSpace(name))
		}
	}
	slices.Sort(names)
	return names
}

// checkItemReport fails t unless g is a retention gap of mailbox, under the mailbox stream's
// identity, at item, naming no context and no record key.
func checkItemReport(t *testing.T, r *liveRig, g nativeclient.Gap, mailbox string, item uint64) {
	t.Helper()
	if g.Kind != native.GapKindRetention || g.MailboxStreamID != r.writer.MailboxIdentity() || g.MailboxSubject != mailbox || g.MailboxSeq != item || g.Context != "" || g.RecordKey != "" {
		t.Fatalf("the gap item was reported as %+v, want a retention gap of %s under %s at %d", g, mailbox, r.writer.MailboxIdentity(), item)
	}
}

// awaitItemReport waits until host has a report, or the session's inherited read has ended,
// and fails t unless the host got exactly one report, a retention gap of mailbox at item.
func awaitItemReport(t *testing.T, r *liveRig, s *nativeclient.Session, host *gapItemHost, mailbox string, item uint64) {
	t.Helper()
	r.until("the gap item reported, or the session's inherited read ended", func() bool {
		if len(host.reports.all()) > 0 {
			return true
		}
		v, err := s.View(testwait.Context(t))
		return err == nil && v.Held != "" && !r.inheritedPending(s)
	})
	reports := host.reports.all()
	if len(reports) != 1 {
		t.Fatalf("the host got %d reports of the gap item at %d, want one: %+v", len(reports), item, reports)
	}
	checkItemReport(t, r, reports[0], mailbox, item)
}

// checkItemFrame fails t unless frame is the contracts' gap item in place of the copy stored at
// item of mailbox: the headers and values native.BuildServiceFrame writes for it, and no body.
func checkItemFrame(t *testing.T, r *liveRig, frame wireMessage, mailbox string, item uint64) {
	t.Helper()
	kept, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, item)
	if err != nil {
		t.Fatal(err)
	}
	last, ok := native.ParseSequence(headerValue(frame.header, native.HeaderNatsLastSequence))
	if !ok {
		t.Fatalf("the frame of %d names no Nats-Last-Sequence: %q", item, frame.header)
	}
	want, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:             native.FrameKindCatchup,
		Stored:           native.StoredCopy{Subject: mailbox, Sequence: item, StoredAt: kept.Time, Headers: kept.Header},
		ReadStreamID:     r.writer.MailboxIdentity(),
		RequestID:        headerValue(frame.header, native.HeaderFrameRequest),
		LastSequence:     last,
		RetentionGapItem: true,
	})
	if err != nil {
		t.Fatalf("the contracts' gap item in place of %d: %v", item, err)
	}
	var names []string
	for _, f := range want {
		names = append(names, f.Name)
		if got := headerValue(frame.header, f.Name); got != f.Value {
			t.Fatalf("the frame in place of %d carries %s %q, want the gap item's %q: %q", item, f.Name, got, f.Value, frame.header)
		}
	}
	slices.Sort(names)
	if got := wireHeaderNames(frame.header); !slices.Equal(got, names) || len(frame.body) != 0 {
		t.Fatalf("the frame in place of %d carries headers %q and a %d-byte body, want the gap item's %q and none", item, got, len(frame.body), names)
	}
}

// awaitAnswered waits until host has answered a report, and returns the answers it gave.
func awaitAnswered(t *testing.T, r *liveRig, host *gapItemHost) []hostAnswer {
	t.Helper()
	r.until("the host answers the gap item's report", func() bool { return len(host.answers.all()) > 0 })
	return host.answers.all()
}

func releaseReport(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, host *gapItemHost) {
	t.Helper()
	ownAnswered := func(w wireRead) bool { return !w.inherited && w.answered() }
	before := readsOnWire(t, tap, r.ctx)
	owed := r.view(s, "the view while the host holds the gap item's report", func(nativeclient.ContextView) bool { return true }).Reading
	if !owed && !slices.ContainsFunc(before, ownAnswered) {
		t.Fatalf("the session owes no own read while the host holds the gap's report, and catch-up answered none: %+v", before)
	}
	close(host.release)
	if answers := awaitAnswered(t, r, host); len(answers) != 1 || answers[0].outcome != nativeclient.HostApplied {
		t.Fatalf("the host answered %+v, want applied once", answers)
	}
	if owed {
		r.until("catch-up's answer to an own read sent after the host answered the gap's report", func() bool {
			return slices.ContainsFunc(readsOnWire(t, tap, r.ctx)[len(before):], ownAnswered)
		})
	}
}

// heldThenPassed checks, while host holds its answer to the gap item's report, that a heartbeat
// tail check goes and that neither it nor any earlier tail check or inherited read carries P's
// progress at or past item, nor has catch-up stored it. Then it releases the answer and checks that
// the first tail check or inherited read after it carries P's progress at item, which catch-up
// stores, and that the host got one report and was shown the copies at shown, none of them before
// it answered.
func heldThenPassed(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap, host *gapItemHost, item uint64, shown ...uint64) {
	t.Helper()
	copies := func() []uint64 {
		var seqs []uint64
		for _, c := range r.host.calls.all() {
			if c.copy != nil {
				seqs = append(seqs, c.copy.MailboxSeq)
			}
		}
		return seqs
	}
	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	sent := len(sentOn(tap.carried.all(), tail))
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.until("a tail check while the host holds the gap item's report", func() bool { return len(sentOn(tap.carried.all(), tail)) > sent })
	r.until("the end of that tail check, which catch-up can refuse and the session then sends again", func() bool {
		pending, err := nativeclient.SessionTailPending(testwait.Context(t), s, r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	before := progressReports(t, tap, r.ctx)
	for _, report := range before {
		for _, p := range report {
			if p.Session == inheritedP && p.LastSeq >= item {
				t.Fatalf("progress %+v passed the gap item at %d before the host answered its report", report, item)
			}
		}
	}
	if got := inheritedProgress(t, r, inheritedP).Progress; got >= item {
		t.Fatalf("catch-up stored P's progress %d through the gap item at %d before the host answered its report", got, item)
	}
	if got := copies(); len(got) != 0 {
		t.Fatalf("the host was shown the copies at %v before it answered the gap's report", got)
	}
	releaseReport(t, r, s, tap, host)
	r.inheritedReadsEnded(s, "the own read after the inherited read")
	inheritedTailReports(t, r, tap, inheritedP, item)
	after := progressReports(t, tap, r.ctx)
	if want := (native.ProgressReport{{Session: inheritedP, LastSeq: item}}); len(after) <= len(before) || !slices.Equal(after[len(before)], want) {
		t.Fatalf("the tail checks and inherited reads after the host answered carry %+v, want the first to carry %+v", after[len(before):], want)
	}
	if got := host.reports.all(); len(got) != 1 {
		t.Fatalf("the host got %d reports of the gap item at %d, want one: %+v", len(got), item, got)
	}
	if got := copies(); !slices.Equal(got, shown) {
		t.Fatalf("the host was shown the copies at %v, want %v", got, shown)
	}
	inheritedNoNativeReceipts(t, r, tap)
}

// The library reads P's mailbox through the inherited read, whose frame at C's sequence is the
// contracts' gap item. In each run the host stand-in records each report it gets.
//
//   - first read: the host gets one report, a retention gap of P's mailbox at C's sequence. While
//     it holds its answer no tail check or inherited read carries P's progress through C; the first
//     one after its answer carries P's progress at C's sequence, and catch-up stores it.
//   - answer withheld: catch-up's answer to the first inherited read is held back until the read is
//     asked again, which sends the item again before an answer covers it; a read asked again that
//     catch-up refuses, while the first still holds the context's queue, is asked again in turn.
//     The host has no report before that answer and gets one report in all. A run in which no read
//     asked again sends the item fails.
//   - restart: the session is stopped as a crash stops it, with its contexts left registered, after
//     the host answers applied and while every tail check and inherited read is held back, so no
//     report of P's progress reaches catch-up. The restarted session's read sends the item again, it
//     tells the host again, the host answers already_applied, and the next report carries P's
//     progress at C's sequence: the library tells the host once within a run.
//
// Catches: a library that drops the item, which tells no gap; one that reports it at another
// sequence or mailbox; one that passes P's progress before the host's answer; one whose first report
// to catch-up after the host's answer leaves C's sequence out; and one that tells the host again
// when the item is sent again in the same run.
func TestGoVGapMarkersCase4APredecessorsRetentionGapItemIsToldOnceWithinARun(t *testing.T) {
	t.Parallel()
	t.Run("first read", func(t *testing.T) {
		t.Parallel()
		r, mailbox, item := gapItemSetup(t)
		host := newGapItemHost(r.durableHost().run(nil), true)
		tap := newWireTap()
		s := r.startWith(r.cluster.URLs(), "inherited-gap-item", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
		frame := awaitItemFrame(t, r, tap, mailbox, item, "")
		awaitItemReport(t, r, s, host, mailbox, item)
		checkItemFrame(t, r, frame, mailbox, item)
		heldThenPassed(t, r, s, tap, host, item)
	})
	t.Run("answer withheld", func(t *testing.T) {
		t.Parallel()
		r, mailbox, item := gapItemSetup(t)
		host := newGapItemHost(r.durableHost().run(nil), true)
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		answers := proxy.WithholdServerMessage("", `"covered":`)
		tap := newWireTap()
		s := r.startWith([]string{proxy.URL()}, "inherited-gap-item-withheld", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
		r.until("catch-up's answer to the first inherited read held back", func() bool {
			select {
			case <-answers.Held():
				return true
			default:
				return false
			}
		})
		asked := inheritedRequests(t, tap, r.ctx)
		first := asked[len(asked)-1].Request
		awaitItemFrame(t, r, tap, mailbox, item, first)
		r.clock.Advance(sessionPeriods.CatchupAnswer)
		var retried string
		frame := testwait.Until(t, fmt.Sprintf("a gap item at %d sent again by an inherited read asked again", item), func() (wireMessage, bool) {
			r.moveRetries()
			for _, req := range inheritedRequests(t, tap, r.ctx)[len(asked):] {
				if m, ok := itemFrame(r, tap, mailbox, item, req.Request); ok {
					retried = req.Request
					return m, true
				}
			}
			return wireMessage{}, false
		})
		if got := host.reports.all(); len(got) != 0 {
			t.Fatalf("the host got %+v before an answer covered the gap item at %d", got, item)
		}
		answers.Release()
		r.until("catch-up's answer to the inherited read asked again", func() bool { return inheritedAnswered(tap, retried) })
		awaitItemReport(t, r, s, host, mailbox, item)
		checkItemFrame(t, r, frame, mailbox, item)
		heldThenPassed(t, r, s, tap, host, item)
	})
	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		r, mailbox, item := gapItemSetup(t)
		durable := r.durableHost()
		host := newGapItemHost(durable.run(nil), true)
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		tap := newWireTap()
		s := r.startWith([]string{proxy.URL()}, "inherited-gap-item-before-stop", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
		awaitItemFrame(t, r, tap, mailbox, item, "")
		awaitItemReport(t, r, s, host, mailbox, item)
		proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), "")
		proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbInherited, r.ctx), "")
		releaseReport(t, r, s, tap, host)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if got := inheritedProgress(t, r, inheritedP).Progress; got >= item {
			t.Fatalf("not exercised: catch-up stored P's progress %d through the gap item at %d before the stop", got, item)
		}

		again := newGapItemHost(durable.run(nil), false)
		restarted := newWireTap()
		s = r.startWith(r.cluster.URLs(), "inherited-gap-item-after-stop", func(cfg *nativeclient.SessionConfig) { restarted.on(cfg); cfg.Host = again })
		frame := awaitItemFrame(t, r, restarted, mailbox, item, "")
		awaitItemReport(t, r, s, again, mailbox, item)
		checkItemFrame(t, r, frame, mailbox, item)
		if answers := awaitAnswered(t, r, again); len(answers) != 1 || answers[0].outcome != nativeclient.HostAlreadyApplied {
			t.Fatalf("the restarted session's report was answered %+v, want already_applied once", answers)
		}
		r.inheritedReadsEnded(s, "the restarted session's own read after the inherited read")
		inheritedTailReports(t, r, restarted, inheritedP, item)
		if first, second := host.reports.all(), again.reports.all(); len(first) != 1 || len(second) != 1 {
			t.Fatalf("the host got %d reports before the stop and %d after, want one in each run", len(first), len(second))
		}
		inheritedNoNativeReceipts(t, r, restarted)
	})
}

// P's next copy after the removed one is for the successor, so catch-up tells the gap on that copy's
// own frame. The host gets the report a gap item in the copy's place would give, and only after its
// answer the copy, and P's progress passes the copy after both. Catches: a library that gives the
// host the copy and never says that mail before it was lost.
func TestGoVGapMarkersCase4AGapBeforeAPredecessorsCopyIsToldBeforeIt(t *testing.T) {
	t.Parallel()
	r, mailbox, seq := removedSetup(t, func(r *liveRig, _, pctx string, pred native.MailboxPredecessor) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Predecessor: &pred, Data: r.envelope(2)})
	})
	host := newGapItemHost(r.durableHost().run(nil), true)
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "inherited-gap-before-copy", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host })
	frame := awaitItemFrame(t, r, tap, mailbox, seq, "")
	if headerValue(frame.header, native.HeaderGapKind) != native.GapKindRetention || headerValue(frame.header, native.HeaderMarker) != "" || len(frame.body) == 0 {
		t.Fatalf("the frame of %d is no copy with a retention gap before it: %q", seq, frame.header)
	}
	awaitItemReport(t, r, s, host, mailbox, seq)
	heldThenPassed(t, r, s, tap, host, seq, seq)
}
