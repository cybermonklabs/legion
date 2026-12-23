//go:build natslive

package nativeclient_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-gap-markers on real NATS, with fan-out's markers stored by the test with the headers the
// contracts build. Case 1 runs one machine of the library that serves several contexts of the
// session (sessionMachine), with the catch-up stand-in built on the contracts (mailboxCatchup,
// session_withheld_live_test.go); cases 2 and 3 run a Session with the scripted stand-in and host
// (session_standin_script_live_test.go).

// sessionMachine is one Machine of the live session's contexts, which the test drives on real NATS
// as a Session drives its own, one input at a time on the test's goroutine: each context's live
// subject comes on one connection of the session's user; the stand-in answers each tail check
// registered at the context's pair, and serves each catch-up read on the context's live subject
// before its answer; a follow waits unanswered; each position write is confirmed; and the host
// stand-in answers each copy applied and keeps one record of each gap report by its record key,
// answering already_applied for a key its record holds. No timer fires: the machine's clock
// holds. A Session serves one context at a time, so a library that serves several contexts of the
// session at once is this machine.
type sessionMachine struct {
	t       *testing.T
	catchup *mailboxCatchup
	m       *nativeclient.Machine
	now     time.Time
	pairs   map[string]native.ContextRetirementPair
	// lives is each context's live subject, contextOf the context of each, and order the contexts
	// in the order the machine was made with them.
	lives     map[string]string
	contextOf map[string]string
	order     []string
	msgs      chan *nats.Msg
	queue     []nativeclient.Input
	// record is the host's record of gap reports by record key, each the first report under it;
	// reports is every report the host was given, with the context that gave it.
	record  map[string]nativeclient.Gap
	reports []machineReport
}

// machineReport is one gap report the host was given, and the context that gave it.
type machineReport struct {
	reader string
	gap    nativeclient.Gap
}

// servedContext is the config of context cid of the live session, of token's scope, whose position
// is at mailbox_seq 0 under the registration at seq, its activation point 0 when activated, holding
// follows topics.
func servedContext(t *testing.T, r *liveRig, cid string, token native.TokenAnswer, seq uint64, activated bool, topics ...string) nativeclient.ContextConfig {
	t.Helper()
	return nativeclient.ContextConfig{
		ID: cid, Scope: token.Scope, ReadOnly: token.ReadOnly, Projects: token.Projects, Topics: topics, Activated: activated,
		Position: &native.NativePosition{
			MailboxSubject:     mailboxOfLive(t, cid),
			MailboxStreamID:    r.writer.MailboxIdentity(),
			RegistrationSeq:    seq,
			RegistrationStream: r.writer.RegistrationStream(),
			AccountedAt:        time.Now().UTC(),
			Outcome:            native.OutcomeRegistered,
		},
	}
}

// startSessionMachine subscribes the live subject of each of contexts and makes their machine, whose
// subscriptions connect confirms.
func startSessionMachine(t *testing.T, r *liveRig, catchup *mailboxCatchup, contexts ...nativeclient.ContextConfig) *sessionMachine {
	t.Helper()
	m, err := nativeclient.NewMachine(nativeclient.Config{
		Session:      liveSession,
		Contexts:     contexts,
		Periods:      sessionPeriods,
		NewRequestID: id.New,
		NewChangeID:  func() (string, error) { return id.New(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	sm := &sessionMachine{
		t: t, catchup: catchup, m: m, now: time.Now().UTC(),
		pairs: map[string]native.ContextRetirementPair{}, lives: map[string]string{}, contextOf: map[string]string{},
		msgs: make(chan *nats.Msg, 1024), record: map[string]nativeclient.Gap{},
	}
	conn := r.cluster.Connect(t, 0, r.cluster.Session(t, liveSession, r.ctx))
	for _, cc := range contexts {
		live, err := native.SessionLiveSubject(liveSession, cc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ChanSubscribe(live, sm.msgs); err != nil {
			t.Fatalf("subscribe %s: %v", live, err)
		}
		sm.lives[cc.ID], sm.contextOf[live] = live, cc.ID
		sm.order = append(sm.order, cc.ID)
		sm.pairs[cc.ID] = native.ContextRetirementPair{Seq: cc.Position.RegistrationSeq, Stream: cc.Position.RegistrationStream}
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, live := range sm.lives {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	}
	return sm
}

// connect confirms each context's live subscription to the machine, in the order the machine was
// made with them.
func (sm *sessionMachine) connect() {
	sm.t.Helper()
	for _, cid := range sm.order {
		sm.step(nativeclient.Subscribed{Now: sm.now, Context: cid})
	}
}

// step takes in, and each input the effects it calls for bring, in order.
func (sm *sessionMachine) step(in nativeclient.Input) {
	sm.queue = append(sm.queue, in)
	for len(sm.queue) > 0 {
		next := sm.queue[0]
		sm.queue = sm.queue[1:]
		for _, e := range sm.m.Step(next) {
			sm.apply(e)
		}
	}
}

// apply carries out effect e, queueing the input that answers it.
func (sm *sessionMachine) apply(e nativeclient.Effect) {
	t := sm.t
	t.Helper()
	switch e := e.(type) {
	case nativeclient.SendTail:
		answer, err := sm.catchup.tailAnswer(testwait.Context(t), e.Request.RequestID, sm.pairs[e.Context])
		if err != nil {
			t.Fatal(err)
		}
		sm.queue = append(sm.queue, nativeclient.TailAnswer{Now: sm.now, Context: e.Context, Answer: answer})
	case nativeclient.SendCatchup:
		sm.serveRead(e)
	case nativeclient.Deliver:
		sm.queue = append(sm.queue, nativeclient.HostAnswer{Now: sm.now, Context: e.Context, Ticket: e.Ticket, Outcome: nativeclient.HostApplied})
	case nativeclient.ReportGap:
		outcome := nativeclient.HostApplied
		if _, held := sm.record[e.Gap.RecordKey]; held {
			outcome = nativeclient.HostAlreadyApplied
		} else {
			sm.record[e.Gap.RecordKey] = e.Gap
		}
		sm.reports = append(sm.reports, machineReport{reader: e.Context, gap: e.Gap})
		sm.queue = append(sm.queue, nativeclient.HostAnswer{Now: sm.now, Context: e.Context, Ticket: e.Ticket, Outcome: outcome})
	case nativeclient.WritePosition:
		sm.queue = append(sm.queue, nativeclient.PositionWritten{Now: sm.now, Context: e.Context, Write: e.Write})
	case nativeclient.SendFollow, nativeclient.Arm, nativeclient.Disarm, nativeclient.Count:
	default:
		t.Fatalf("the machine called for %T %+v, which no case of this test brings", e, e)
	}
}

// serveRead has the stand-in serve read e on its context's live subject, takes each live message
// until the read's last frame, and queues the read's answer after them.
func (sm *sessionMachine) serveRead(e nativeclient.SendCatchup) {
	t := sm.t
	t.Helper()
	ctx := testwait.Context(t)
	frames, answer, err := sm.catchup.read(ctx, e.Context, e.Request)
	if err != nil {
		t.Fatal(err)
	}
	live := sm.lives[e.Context]
	for _, f := range frames {
		f.Subject = live
		if err := sm.catchup.frames.PublishMsg(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := sm.catchup.frames.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(frames); n > 0 {
		last := frames[n-1].Header[native.HeaderNatsSequence]
		for {
			msg := testwait.Receive(t, "the frames of read "+e.Request.RequestID, sm.msgs)
			sm.queue = append(sm.queue, sm.live(msg))
			if msg.Subject == live && slices.Equal(msg.Header[native.HeaderFrameRequest], []string{e.Request.RequestID}) && slices.Equal(msg.Header[native.HeaderNatsSequence], last) {
				break
			}
		}
	}
	sm.queue = append(sm.queue, nativeclient.CatchupAnswer{Now: sm.now, Context: e.Context, Answer: answer})
}

// live is msg as the live message of the context whose live subject it came on.
func (sm *sessionMachine) live(msg *nats.Msg) nativeclient.LiveMessage {
	return nativeclient.LiveMessage{Now: sm.now, Context: sm.contextOf[msg.Subject], Header: msg.Header, Data: msg.Data}
}

// until takes each live message as it comes until holds reports true.
func (sm *sessionMachine) until(what string, holds func() bool) {
	sm.t.Helper()
	testwait.Until(sm.t, what, func() (struct{}, bool) {
		for {
			select {
			case msg := <-sm.msgs:
				sm.step(sm.live(msg))
				continue
			default:
			}
			return struct{}{}, holds()
		}
	})
}

// view is the machine's view of context cid.
func (sm *sessionMachine) view(cid string) nativeclient.ContextView {
	v, ok := sm.m.View(cid)
	if !ok {
		sm.t.Fatalf("the machine holds no context %s", cid)
	}
	return v
}

// storeLossMarker stores in context cid's mailbox fan-out's context_unknown marker naming the context
// named and loss, under nonce where a rebuild stores it again ("" for its first store), and returns
// its sequence.
func storeLossMarker(t *testing.T, r *liveRig, cid, named, loss, nonce string) uint64 {
	t.Helper()
	return storeFanoutMarker(t, r, native.FanoutMarker{
		Kind: native.GapKindContextUnknown, MailboxSubject: mailboxOfLive(t, cid), MailboxStreamID: r.writer.MailboxIdentity(),
		GapContext: named, GapLoss: loss, Nonce: nonce,
	}, "")
}

// pendingIssueHints are the reload hints of the follows of pendingIssue alone.
var pendingIssueHints = []nativeclient.IssueState{{Kind: "issue", Project: "INFRA", Key: "INFRA-34"}}

// go-v-gap-markers, case 1: the library serves two contexts A and B of the session, whose
// registrations carry the host's follow of one issue subject, and each also holds a pending follow
// of another; it holds no registration of a third context C. Fan-out's marker stand-in stores a
// context_unknown marker naming C, for one loss, into A's and into B's mailbox, two copies with ids
// of their own, and a rebuild stores A's copy again. In the first run A and B read the markers in
// merged reads, before their activation points; in the second they are past them, so the markers
// reach them only on their own live subjects; in the third the library also serves C, whose
// registration carries only the follow pending in A and B, and C's mailbox gets the marker too, only
// once the host holds the report from A's copy. In each run the host holds one record of the loss,
// under the record key native.GapLossRecordKey derives from Envoy-Gap-Loss, naming C, whose reload
// hints are an empty list in the first two runs and C's applied follows in the third, and every
// copy gives the host that one report. Catches: a library that keys the report by the marker's copy
// id, which gives the host more than one record; one that reports the marker only from live frames,
// which gives no record in the first run, or only from merged reads, none in the second; one that
// computes the hints from the host's, A's or B's applied follows or the pending follow, which fails
// the first two runs; and one that gives the empty list for a context it serves, or the reading
// context's applied follows or the follows the host holds, which fails the third.
func TestGoVGapMarkersCase1EveryCopyOfOneLossGivesTheHostOneRecord(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"merged reads", "live subjects", "named context served"} {
		t.Run(run, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			docs := tokenOf("DOCS")
			named := contextOf(t, "DOCS", "INFRA")
			a, b := r.ctx, contextOf(t, "DOCS")
			loss := stateOf("the loss of context " + named)
			key, err := native.GapLossRecordKey(loss)
			if err != nil {
				t.Fatal(err)
			}
			live := run != "merged reads"
			served := run == "named context served"
			contexts := []nativeclient.ContextConfig{
				servedContext(t, r, a, liveToken, 7, live, heldIssue),
				servedContext(t, r, b, docs, 8, live, heldIssue),
			}
			var hints []nativeclient.IssueState
			if served {
				contexts = append(contexts, servedContext(t, r, named, tokenOf("DOCS", "INFRA"), 9, live, pendingIssue))
				hints = pendingIssueHints
			}
			last := map[string]uint64{}
			if !live {
				storeLossMarker(t, r, a, named, loss, "")
				storeLossMarker(t, r, b, named, loss, "")
				last[a] = storeLossMarker(t, r, a, named, loss, id.New())
				last[b] = last[a]
			}
			sm := startSessionMachine(t, r, newMailboxCatchup(t, r), contexts...)
			for ticket, cid := range []string{a, b} {
				sm.step(nativeclient.ChangeTopics{Now: sm.now, Context: cid, Ticket: uint64(ticket + 1), Verb: listenerwire.CatchupVerbFollow, Topics: []string{pendingIssue}})
			}
			sm.connect()
			if live {
				sm.until("each connect read", func() bool {
					for _, cc := range contexts {
						if v := sm.view(cc.ID); v.Held == "" || v.Reading {
							return false
						}
					}
					return true
				})
				first := storeLossMarker(t, r, a, named, loss, "")
				if served {
					sm.until("the host's record of A's copy, or A past it", func() bool { return len(sm.record) > 0 || sm.view(a).MailboxSeq >= first })
					if len(sm.record) == 0 {
						t.Fatalf("context %s passed its copy %d of the loss, and the host holds no record of it", a, first)
					}
				}
				last[b] = storeLossMarker(t, r, b, named, loss, "")
				last[a] = storeLossMarker(t, r, a, named, loss, id.New())
				if served {
					last[named] = storeLossMarker(t, r, named, named, loss, "")
				}
			}
			sm.until("each marker copy passed", func() bool {
				for cid, seq := range last {
					if v := sm.view(cid); v.ReadSeq < seq || v.Reading {
						return false
					}
				}
				return true
			})
			if len(sm.record) != 1 {
				t.Fatalf("the host holds %d records, want one of the loss: %+v", len(sm.record), sm.record)
			}
			g, ok := sm.record[key]
			if !ok || g.Kind != nativeclient.GapContextUnknown || g.Context != named || g.MailboxSeq != 0 || len(g.ReloadableIssueState) != len(hints) ||
				(len(hints) != 0 && !reflect.DeepEqual(g.ReloadableIssueState, hints)) {
				t.Fatalf("the host holds %+v, want one context_unknown record of %s with no position under %s with hints %+v", sm.record, named, key, hints)
			}
			readers := map[string]bool{}
			for _, report := range sm.reports {
				readers[report.reader] = true
				if !reflect.DeepEqual(report.gap, g) {
					t.Fatalf("context %s gave the host the report %+v, want every copy's report as the record %+v", report.reader, report.gap, g)
				}
			}
			for cid := range last {
				if !readers[cid] {
					t.Fatalf("the host was given reports by %v, want one from %s, which read a copy", readers, cid)
				}
			}
			if live {
				if reads := sm.catchup.reads.all(); len(reads) != len(contexts) {
					t.Fatalf("the stand-in served %d reads, want each context's connect read alone: %+v", len(reads), reads)
				}
			}
		})
	}
}

// go-v-gap-markers, case 2: the library is active at the registration of its position's pair; a
// registration marker under the current mailbox_stream_id names another pair, that of a registration
// after a restore of ENVOY_NOTIFICATIONS. The library sends a tail check, takes the new pair from
// catch-up's answer, writes registered with it before it handles the marker, keeping mailbox_seq
// below the marker, and activates at the marker. In a second run the marker names the context's own
// pair, and changes nothing: no tail check and no registered write. Catches: a library that takes the
// new pair from the marker alone, and one that writes registered after it handles the marker.
func TestGoVGapMarkersCase2AMarkerOfAnotherPairIsCheckedBeforeItIsHandled(t *testing.T) {
	t.Parallel()
	t.Run("another pair", func(t *testing.T) {
		t.Parallel()
		x := pairRig(t, 35)
		tap := newWireTap()
		s := x.start(t, "s", tap.on, heldIssue)
		x.connect(t, s)
		restored := "restored-notifications-" + id.New()
		newPair := pairOf(t, restored, 40)
		marker := storeRegistrationMarkerUnder(t, x.liveRig, restored, newPair.Seq)
		v := x.awaitView(s, "the marker's tail check, or a pair taken without one", func(v nativeclient.ContextView) bool {
			return x.s.untaken(listenerwire.CatchupVerbTail) > 0 || v.RegistrationSeq != x.pair.Seq
		})
		if v.RegistrationSeq != x.pair.Seq {
			t.Fatalf("the session took the pair %d/%s before catch-up answered a tail check", v.RegistrationSeq, v.RegistrationStream)
		}
		x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), newPair, 0, time.Time{})
		var p native.NativePosition
		x.until("the registered write", func() bool {
			writes := registeredWrites(t, tap, x.ctx)
			if len(writes) > 0 {
				p = writes[0]
			}
			return len(writes) > 0
		})
		if p.RegistrationSeq != newPair.Seq || p.RegistrationStream != newPair.Stream || p.ReadSeq != 0 || p.MailboxSeq >= marker {
			t.Fatalf("the session wrote registered as %q, want the pair %+v catch-up answered at read_seq 0 with mailbox_seq below the marker %d", writeLine(p), newPair, marker)
		}
		x.awaitView(s, "the activation at the new pair's marker", func(v nativeclient.ContextView) bool {
			return v.Activated && !v.Reading && v.RegistrationSeq == newPair.Seq
		})
		if point, known := nativeclient.SessionActivationPoint(s, x.ctx); !known || point != marker {
			t.Fatalf("activation (%d, %t), want the new pair's marker %d", point, known, marker)
		}
		// The first write confirms at the start the position pairRig planted (confirmPosition).
		written := positionsWritten(t, tap.carried.all(), x.ctx)[1:]
		registered := slices.IndexFunc(written, func(p native.NativePosition) bool { return p.Outcome == native.OutcomeRegistered })
		handled := slices.IndexFunc(written, func(p native.NativePosition) bool { return p.MailboxSeq >= marker || p.ReadSeq >= marker })
		if registered < 0 || handled < 0 || registered > handled {
			t.Fatalf("the session wrote %q, want registered with the new pair before the write that passes the marker %d", writeLines(written), marker)
		}
	})
	t.Run("own pair", func(t *testing.T) {
		t.Parallel()
		x := pairRig(t, 35)
		tap := newWireTap()
		s := x.start(t, "s", tap.on, heldIssue)
		x.connect(t, s)
		marker := storeRegistrationMarkerUnder(t, x.liveRig, x.writer.NotificationsIdentity(), x.pair.Seq)
		x.awaitView(s, "the marker passed", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= marker })
		if writes := registeredWrites(t, tap, x.ctx); len(writes) != 0 || x.s.untaken(listenerwire.CatchupVerbTail) != 0 {
			t.Fatalf("the marker of the pair in force wrote registered positions %+v and sent %d tail checks, want none", writes, x.s.untaken(listenerwire.CatchupVerbTail))
		}
	})
}

// go-v-gap-markers, case 3: after a restore of ENVOY_NOTIFICATIONS a context is first registered,
// at a pair of the restored stream, and fan-out's stream_replaced marker, which names no loss, comes
// right after its registration marker in its mailbox. The library activates at the registration
// marker and gives its host the stream_replaced gap of the marker after it. Catches: a library that
// drops a stream_replaced marker for a context registered after the restore.
func TestGoVGapMarkersCase3AStreamReplacedMarkerAfterTheFirstRegistrationIsReported(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, false)
	restored := "restored-notifications-" + id.New()
	pair := pairOf(t, restored, 40)
	marker := storeRegistrationMarkerUnder(t, x.liveRig, restored, pair.Seq)
	identity := x.writer.MailboxIdentity()
	replaced := storeFanoutMarker(t, x.liveRig, native.FanoutMarker{
		Kind: native.GapKindStreamReplaced, MailboxSubject: x.mailbox, MailboxStreamID: identity, GapStreamID: restored, GapFirstSeq: 1,
	}, "")
	s := x.start(t, "s", nil, heldIssue)
	reg := x.s.next(t, listenerwire.CatchupVerbRegister)
	x.s.registered(t, reg, reg.register(t).Change, pair, 0, time.Time{})
	x.s.tailRegistered(t, x.s.next(t, listenerwire.CatchupVerbTail), pair, 0, time.Time{})
	x.awaitView(s, "the marker after the registration's passed", func(v nativeclient.ContextView) bool {
		return v.Activated && v.MailboxSeq >= replaced && !v.Reading
	})
	if point, known := nativeclient.SessionActivationPoint(s, x.ctx); !known || point != marker {
		t.Fatalf("activation (%d, %t), want the registration's marker %d", point, known, marker)
	}
	want := nativeclient.Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: identity, MailboxSubject: x.mailbox, MailboxSeq: replaced, ReloadableIssueState: heldIssueHints}
	if gaps := x.h.gaps(); len(gaps) != 1 || !reflect.DeepEqual(gaps[0], want) {
		t.Fatalf("the host recorded %+v, want the stream_replaced gap %+v", gaps, want)
	}
}
