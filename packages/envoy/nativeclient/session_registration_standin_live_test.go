//go:build natslive

package nativeclient_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// A stand-in, not the real service, answers the registrations, so the answer can name a pair that
// no cached position, retained marker or current ENVOY_NOTIFICATIONS identity gives: the control
// answers the registration again with another pair P' while the mailbox still holds P's marker.
// Catches: a library that keeps a cached pair (the control), one that takes its pair from a
// marker or the current source identity, and one that activates at the first marker with the
// right Envoy-Source-Seq (wrong-first) or at the newest one (wrong-first=false).
func TestLibsVMergedViewTheRegistrationAnswerOwnsThePairOnAStandInCatchup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		wrongFirst    bool
		differentPair bool
	}{
		{name: "accepted-pair/wrong-first=false"},
		{name: "accepted-pair/wrong-first=true", wrongFirst: true},
		{name: "control-other-pair/wrong-first=true", wrongFirst: true, differentPair: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			originalIdentity := r.writer.NotificationsIdentity()
			seq := r.recordRegistration(r.ctx, liveToken)
			accepted := native.ContextCommitAnswer{
				Seq: seq, RegistrationSeq: seq, RegistrationStream: r.writer.RegistrationStream(),
				Watermark: native.ContextWatermark{At: time.Now().UTC()},
			}
			reanswer, reanswerIdentity := accepted, originalIdentity
			if tc.differentPair {
				reanswerIdentity = "other-accepted-head-" + id.New()
				stream, err := native.RegistrationStream(reanswerIdentity)
				if err != nil {
					t.Fatal(err)
				}
				reanswer.Seq, reanswer.RegistrationSeq, reanswer.RegistrationStream = seq+17, seq+17, stream
			}
			standIn := startRegistrationStandIn(t, r, accepted, reanswer)

			firstTap := newWireTap()
			first := r.startWith(r.cluster.URLs(), "nativeclient-first-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				firstTap.on(cfg)
			})
			before := standIn.view(t, r, first, "the first registration and its read", func(v nativeclient.ContextView) bool {
				return v.Registered && v.RegistrationSeq != 0 && !v.Reading
			})
			admittedPair(t, r, firstTap, before, accepted)
			awaitStoredPosition(t, r)
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}

			r.purgeRecords(r.ctx)
			r.writer.SetNotificationsIdentity("restored-notifications-" + id.New())
			if current := r.writer.RegistrationStream(); current == accepted.RegistrationStream || current == reanswer.RegistrationStream {
				t.Fatalf("the restored notifications digest %s equals an answered registration_stream", current)
			}
			positions, err := r.operator.Stream(testwait.Context(t), positionsStream)
			if err != nil {
				t.Fatal(err)
			}
			if err := positions.Purge(testwait.Context(t), jetstream.WithPurgeSubject(keySubject(t, r.ctx))); err != nil {
				t.Fatal(err)
			}

			var others []uint64
			if tc.differentPair {
				others = append(others, storeRegistrationMarkerUnder(t, r, originalIdentity, accepted.RegistrationSeq))
			}
			var correct, incorrect uint64
			if tc.wrongFirst {
				incorrect = r.writer.RegistrationMarker(liveSession, r.ctx, reanswer.RegistrationSeq)
				correct = storeRegistrationMarkerUnder(t, r, reanswerIdentity, reanswer.RegistrationSeq)
			} else {
				correct = storeRegistrationMarkerUnder(t, r, reanswerIdentity, reanswer.RegistrationSeq)
				incorrect = r.writer.RegistrationMarker(liveSession, r.ctx, reanswer.RegistrationSeq)
			}
			others = append(others, incorrect)
			stored := r.store(1)
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			live, _, _ := r.subjects()
			var held *testnats.Withheld
			if tc.wrongFirst {
				held = proxy.WithholdServerMessage(live, frameOf(correct))
			}
			tap := newWireTap()
			again := r.startWith([]string{proxy.URL()}, "nativeclient-again-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
			})
			registered := standIn.view(t, r, again, "the registration again", func(v nativeclient.ContextView) bool {
				return v.Registered && v.RegistrationSeq != 0
			})
			admittedPair(t, r, tap, registered, reanswer)
			requests := standIn.requests.all()
			changes := map[string]bool{}
			for _, q := range requests {
				changes[q.Change] = true
				if q.Scope != requests[0].Scope || q.ReadOnly != requests[0].ReadOnly || !slices.Equal(q.Projects, requests[0].Projects) || !slices.Equal(q.Topics, requests[0].Topics) {
					t.Fatalf("the registrations named different accepted sets: %+v", requests)
				}
			}
			if len(changes) != 2 {
				t.Fatalf("the stand-in got the changes %v, want the first registration's and the registration again's", changes)
			}
			if held != nil {
				testwait.Receive(t, "the answered pair's marker withheld", held.Held())
				v := standIn.view(t, r, again, "the other-identity marker passed, or an activation", func(v nativeclient.ContextView) bool {
					return v.ReadSeq >= incorrect || v.Activated
				})
				if v.Activated || len(r.host.calls.all()) != 0 {
					t.Fatalf("before marker %d of the answered pair arrived, view %+v and host %q; want no activation at the markers %v and no delivery", correct, v, shown(r.host.calls.all()), others)
				}
				held.Release()
			}
			after := standIn.view(t, r, again, "the activation and the read's end", func(v nativeclient.ContextView) bool {
				return v.Activated && v.ReadSeq >= stored && !v.Reading
			})
			admittedPair(t, r, tap, after, reanswer)
			if point, known := r.activation(again); !known || point != correct {
				t.Fatalf("the session activated at (%d,%t), want marker %d of the answered pair %d/%s, none of the markers %v", point, known, correct, reanswer.RegistrationSeq, reanswer.RegistrationStream, others)
			}
			r.hostShown(0, copyLine(stored, 1))
			if calls := shown(r.host.calls.all()); len(calls) != 1 {
				t.Fatalf("the host was shown %q, want its one copy after the answered pair's marker", calls)
			}
		})
	}
}

// registrationStandIn answers the context's tail checks, registrations and catch-up reads in
// place of the catch-up service. Its handlers run on the connection's goroutines, which can
// outlive the test, so they record failures for the test goroutine rather than report to t.
type registrationStandIn struct {
	requests *recorded[listenerwire.CatchupRegisterRequest]
	failures *recorded[error]
}

// startRegistrationStandIn answers the first registration change with accepted and every later
// change with reanswer; a retry of a change gets that change's answer again.
func startRegistrationStandIn(t *testing.T, r *liveRig, accepted, reanswer native.ContextCommitAnswer) *registrationStandIn {
	t.Helper()
	s := &registrationStandIn{requests: &recorded[listenerwire.CatchupRegisterRequest]{}, failures: &recorded[error]{}}
	ctx := testwait.Context(t)
	conn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	sender := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	leader := &bus.Client{Conn: r.operator.Conn()}
	mailboxes, err := r.operator.Stream(ctx, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	identity := r.writer.MailboxIdentity()
	live, _, _ := r.subjects()
	tail := func() (uint64, time.Time, error) {
		at := time.Now().UTC()
		info, err := mailboxes.Info(ctx)
		if err != nil {
			return 0, time.Time{}, err
		}
		return info.State.LastSeq, at, nil
	}
	serve := func(verb listenerwire.CatchupVerb, answer func(*nats.Msg) ([]byte, error)) {
		t.Helper()
		subject := serviceSubject(t, verb, r.ctx)
		if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			body, err := answer(msg)
			if err == nil {
				err = msg.Respond(body)
			}
			if err != nil {
				s.failures.add(fmt.Errorf("%s: %w", verb, err))
			}
		}); err != nil {
			t.Fatalf("subscribe the stand-in to %s: %v", subject, err)
		}
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}

	// inForce is the commit of the registration in force, whose pair each tail check answers: the
	// first registration's until a registration commits.
	var mu sync.Mutex
	inForce := accepted
	serve(listenerwire.CatchupVerbTail, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		last, at, err := tail()
		if err != nil {
			return nil, err
		}
		mu.Lock()
		pair := native.ContextRetirementPair{Seq: inForce.RegistrationSeq, Stream: inForce.RegistrationStream}
		mu.Unlock()
		last, err = tailMailbox(ctx, leader, r.ctx, identity, pair, last)
		if err != nil {
			return nil, err
		}
		return listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupTailResult{
			MailboxStreamID: identity, TailSeq: last, TailAt: at, Registration: tailRegistrationOf(pair, identity, at),
		}})
	})

	commits := map[string]native.ContextCommitAnswer{}
	serve(listenerwire.CatchupVerbRegister, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		commit, ok := commits[req.Change]
		if !ok {
			commit = reanswer
			if len(commits) == 0 {
				commit = accepted
			}
			commit.Change = req.Change
			commits[req.Change] = commit
		}
		inForce = commit
		mu.Unlock()
		s.requests.add(req)
		return listenerwire.EncodeCatchup(listenerwire.CatchupRegisterResult{
			Commit: commit, MailboxStreamID: identity, AccountedSeq: commit.Watermark.Seq, AccountedAt: commit.Watermark.At,
		})
	})

	serve(listenerwire.CatchupVerbCatchup, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		var last uint64
		switch {
		case req.MailboxSeq != nil:
			last = *req.MailboxSeq
		case req.ReadSeq != nil:
			last = *req.ReadSeq
		default:
			return nil, fmt.Errorf("the read %s names no cursor", req.RequestID)
		}
		tailSeq, at, err := tail()
		if err != nil {
			return nil, err
		}
		for seq := last + 1; seq <= tailSeq; seq++ {
			item, err := leader.MessageAt(ctx, native.MailboxStream, seq)
			if errors.Is(err, bus.ErrNoMessage) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if item.Subject != r.mailbox && (req.ReadSeq == nil || !strings.HasPrefix(item.Subject, native.SessionMailboxPrefix+liveSession+".")) {
				continue
			}
			header, err := native.BuildServiceFrame(native.ServiceFrame{
				Kind:         native.FrameKindCatchup,
				Stored:       native.StoredCopy{Subject: item.Subject, Sequence: item.Sequence, StoredAt: item.Time, Headers: item.Header},
				ReadStreamID: identity,
				RequestID:    req.RequestID,
				LastSequence: last,
			})
			if err != nil {
				return nil, err
			}
			if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(header.Map()), Data: item.Data}); err != nil {
				return nil, err
			}
			last = item.Sequence
		}
		// The answer goes on another connection, so the frames must reach the server first.
		if err := sender.FlushWithContext(ctx); err != nil {
			return nil, err
		}
		return listenerwire.EncodeCatchup(listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupFramesResult{
			MailboxStreamID: identity, TailSeq: last, TailAt: at, LastFrameSeq: last,
		}})
	})
	return s
}

// view is liveRig.awaitView, failing t at once when the stand-in has failed to answer.
func (s *registrationStandIn) view(t *testing.T, r *liveRig, session *nativeclient.Session, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	t.Helper()
	return r.awaitView(session, what, func(v nativeclient.ContextView) bool {
		if failures := s.failures.all(); len(failures) != 0 {
			t.Fatalf("the stand-in failed: %v", failures)
		}
		return holds(v)
	})
}

// storeRegistrationMarkerUnder stores in the context's mailbox fan-out's registration marker of
// the record at seq that landed, and was resolved, under the ENVOY_NOTIFICATIONS identity identity.
func storeRegistrationMarkerUnder(t *testing.T, r *liveRig, identity string, seq uint64) uint64 {
	t.Helper()
	header, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind: native.MarkerRegistration, MailboxSubject: r.mailbox,
		MailboxStreamID: r.writer.MailboxIdentity(), SourceStreamID: identity, SourceSeq: seq, Nonce: id.New(),
		RegistrationOrigin: identity, RegistrationRevision: 1, NotificationsStreamID: identity,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := nats.Header(header.Map())
	h.Del(native.HeaderNatsExpectedLastSubjectSequence)
	h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
	ack, err := r.operator.PublishMsg(testwait.Context(t), &nats.Msg{Subject: r.mailbox, Header: h})
	if err != nil || ack.Duplicate {
		t.Fatalf("store the registration marker of %d under %s: %+v, %v", seq, identity, ack, err)
	}
	return ack.Sequence
}

// admittedPair fails t unless the session's registration was answered with want's pair on its
// wire, and its view and every position it has written carry that answer's pair, a registered
// write among them.
func admittedPair(t *testing.T, r *liveRig, tap *wireTap, view nativeclient.ContextView, want native.ContextCommitAnswer) {
	t.Helper()
	answered := r.registrationOn(tap).Commit
	if answered.RegistrationSeq != want.RegistrationSeq || answered.RegistrationStream != want.RegistrationStream {
		t.Fatalf("the registration was answered %+v on the session's wire, want the stand-in's pair %d/%s", answered, want.RegistrationSeq, want.RegistrationStream)
	}
	if view.RegistrationSeq != answered.RegistrationSeq || view.RegistrationStream != answered.RegistrationStream {
		t.Fatalf("the session holds the pair %d/%s, want the answer's %d/%s", view.RegistrationSeq, view.RegistrationStream, answered.RegistrationSeq, answered.RegistrationStream)
	}
	written := awaitRecorded(t, "the registered position on the session's wire", tap.carried, func(all []carried) ([]native.NativePosition, bool) {
		positions := positionsWritten(t, all, r.ctx)
		return positions, slices.ContainsFunc(positions, func(p native.NativePosition) bool { return p.Outcome == native.OutcomeRegistered })
	})
	for _, p := range written {
		if p.RegistrationSeq != answered.RegistrationSeq || p.RegistrationStream != answered.RegistrationStream {
			t.Fatalf("the session wrote %+v, want the answer's pair %d/%s", p, answered.RegistrationSeq, answered.RegistrationStream)
		}
	}
}

// awaitStoredPosition waits until the context's position key holds a record. Purging the key
// before the session's write lands would leave that write to restore the position.
func awaitStoredPosition(t *testing.T, r *liveRig) {
	t.Helper()
	key, err := native.NativePositionKey(liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	positions, err := r.operator.KeyValue(testwait.Context(t), native.PositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the session's position stored", func() (jetstream.KeyValueEntry, bool) {
		entry, err := positions.Get(testwait.Context(t), key)
		return entry, err == nil
	})
}
