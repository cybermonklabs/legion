//go:build natslive

package nativeclient_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
)

// A gap is evidence from an accepted frame, not an inference from the client's clock or
// watermark. The fresh local watermark deliberately predicts no gap in these cases.
func TestARetentionGapFrameReportsOnlyAfterMailboxIdentityAndChainAcceptance(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{"mailbox", "identity", "request", "chain"} {
		t.Run(refusal, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			request := r.connect(3).Request.RequestID
			frame := r.catchCopy(request, r.mailbox, 4, 3)
			frame.header[native.HeaderGapKind] = []string{native.GapKindRetention}
			frame.header[native.HeaderGapFirstSeq] = []string{native.FormatSequence(4)}
			want := nativeclient.CountStaleFrame
			switch refusal {
			case "mailbox":
				other, err := native.SessionMailboxSubject("another-session", r.ctx)
				if err != nil {
					t.Fatal(err)
				}
				frame.header[native.HeaderNatsSubject] = []string{other}
				want = nativeclient.CountWrongMailbox
			case "identity":
				frame.header[native.HeaderMailboxStreamID] = []string{streamB}
				want = nativeclient.CountWrongIdentity
			case "request":
				frame.header[native.HeaderFrameRequest] = []string{fmt.Sprintf("%032x", 999)}
			case "chain":
				frame.header[native.HeaderNatsLastSequence] = []string{native.FormatSequence(2)}
				want = nativeclient.CountChainBreak
			}
			effects := r.live(frame)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.WritePosition](t, effects)
			if refusal == "identity" {
				tail := one[nativeclient.SendTail](t, effects)
				effects = r.tailOK(tail.Request.RequestID, streamA, 3)
				none[nativeclient.ReportGap](t, effects)
				none[nativeclient.Deliver](t, effects)
			}
			wantCounts(t, effects, want)
			if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.Repeats != 0 {
				t.Fatalf("rejected gap frame moved the position: %+v", v)
			}
		})
	}
}

func TestARetentionGapCarrierPrecedesItsCopyOncePerAttempt(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	request := r.connect(3).Request.RequestID
	withGap := func(request string, seq, last uint64) message {
		f := r.catchCopy(request, r.mailbox, seq, last)
		f.header[native.HeaderGapKind] = []string{native.GapKindRetention}
		f.header[native.HeaderGapFirstSeq] = []string{native.FormatSequence(seq)}
		return f
	}
	effects := r.live(withGap(request, 4, 3))
	none[nativeclient.Deliver](t, effects)
	gap := one[nativeclient.ReportGap](t, effects)
	if gap.Gap.Kind != native.GapKindRetention || gap.Gap.FirstSeq != 4 {
		t.Fatalf("reported %+v, want the frame's retention gap from 4", gap.Gap)
	}
	if v := r.view(); v.MailboxSeq != 3 || v.ReadSeq != 3 || v.Repeats != 0 || v.AccountedSeq != 3 {
		t.Fatalf("reporting the gap moved a receipt or watermark: %+v", v)
	}
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	r.handled(effects)
	effects = r.live(withGap(request, 5, 4))
	none[nativeclient.ReportGap](t, effects)
	r.handled(effects)
	effects = r.live(r.catchCopy(request, r.mailbox, 7, 6))
	wantCounts(t, effects, nativeclient.CountChainBreak)
	next := one[nativeclient.SendCatchup](t, effects)
	if next.Request.RequestID == request {
		t.Fatal("the new attempt reused the ended request id")
	}
	effects = r.live(withGap(next.Request.RequestID, 6, 5))
	none[nativeclient.Deliver](t, effects)
	gap = one[nativeclient.ReportGap](t, effects)
	if gap.Gap.FirstSeq != 6 {
		t.Fatalf("the new attempt reported %+v, want its first copy 6", gap.Gap)
	}
	effects = r.host(gap.Ticket, nativeclient.HostApplied)
	none[nativeclient.WritePosition](t, effects)
	r.handled(effects)
}

// A notification stream replacement can reuse a source sequence, so marker order cannot
// identify the registration in force.
func TestARegistrationMarkerMatchesBothCommittedFieldsInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, wrongFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrong-first=%t", wrongFirst), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(3, 3))
			request := r.connect(3).Request.RequestID
			correct := uint64(4)
			if wrongFirst {
				correct = 6
			}
			for seq := uint64(4); seq <= 6; seq++ {
				if seq == 5 {
					effects := r.live(r.catchCopy(request, r.siblingMailbox, seq, seq-1))
					if wrongFirst {
						r.handled(effects)
					} else {
						none[nativeclient.Deliver](t, effects)
					}
					continue
				}
				frame := r.catchRegistration(request, r.mailbox, seq, seq-1, registrationSeq)
				if seq != correct {
					frame.header[native.HeaderSourceStreamID] = []string{"other-source-identity"}
				}
				effects := r.live(frame)
				if seq != correct {
					// A marker of another pair than the position's waits for the tail check that
					// says which pair is in force; the position's pair passes it.
					effects = r.inForce(effects, native.ContextRetirementPair{Seq: registrationSeq, Stream: registrationStream}, 0, time.Time{})
				}
				none[nativeclient.Deliver](t, effects)
				none[nativeclient.ReportGap](t, effects)
				r.accounted(effects)
				point, known := nativeclient.ActivationPoint(r.m, r.ctx)
				if wantKnown := seq >= correct; known != wantKnown || (known && point != correct) {
					t.Fatalf("after marker %d activation is (%d,%t), want (%d,%t) for the committed pair", seq, point, known, correct, wantKnown)
				}
			}
		})
	}
}

func TestARegistrationMarkerWithoutItsSourcePairIsRefused(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{native.HeaderSourceSeq, native.HeaderSourceStreamID} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, withPosition(3, 3))
			request := r.connect(3).Request.RequestID
			frame := r.catchRegistration(request, r.mailbox, 4, 3, registrationSeq)
			delete(frame.header, missing)
			effects := r.live(frame)
			wantCounts(t, effects, nativeclient.CountFrameRefused)
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			if v := r.view(); v.Activated || v.ReadSeq != 3 {
				t.Fatalf("source-less marker activated or moved the context: %+v", v)
			}
		})
	}
}

// Start reaches both nats.go's request mux (the direct get) and the library's longer custom
// reply builder (the tail). Inspect the actual wire, without the rig's fixed-size token parser.
func TestLibsVSendDialRepliesRespectTheImportedBounds(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{native.PositionsBucket, native.PresenceBucket} {
		if _, err := js.CreateKeyValue(testwait.Context(t), jetstream.KeyValueConfig{Bucket: bucket}); err != nil {
			t.Fatal(err)
		}
	}
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("bound+%d", extra), func(t *testing.T) {
			sid := strings.Repeat("s", native.NativeSessionIDMaxBytes+extra)
			tap := newWireTap()
			cfg := nativeclient.SessionConfig{
				Session: sid, Token: liveToken, Host: newFakeHost(),
				Servers: []string{uri}, NATS: []nats.Option{nats.Name("nativeclient-" + t.Name())},
				Clock: nativeclient.AdaptClock(clocktest.New(t0)), Dialer: tap,
				Plan:     natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
				Presence: native.Presence{ClientInstanceID: liveInstance, Plugin: "bound-test", PluginVersion: "1"},
				Periods:  sessionPeriods,
			}
			s, err := nativeclient.Start(testwait.Context(t), cfg)
			if s != nil {
				t.Cleanup(func() { _ = s.Close() })
			}
			if extra != 0 {
				if tap.conns.Load() != 0 || len(messagesOf(tap.carried.all(), true)) != 0 {
					t.Fatalf("an id above NativeSessionIDMaxBytes caused %d dials and sent messages; want no dial or publish", tap.conns.Load())
				}
				if err == nil || s != nil || !strings.Contains(err.Error(), "not a session id of the native path") {
					t.Fatalf("Start above the bound = %v, %v; want the session-id refusal and no session", s, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cid, err := liveToken.ContextID(sid)
			if err != nil {
				t.Fatal(err)
			}
			prefix, err := native.SessionReplyPrefix(sid, cid)
			if err != nil {
				t.Fatal(err)
			}
			tail, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), sid, cid)
			if err != nil {
				t.Fatal(err)
			}
			all := awaitRecorded(t, "the session's actual tail request", tap.carried, func(all []carried) ([]wireMessage, bool) {
				messages := messagesOf(all, true)
				for _, msg := range messages {
					if msg.subject == tail {
						return messages, true
					}
				}
				return nil, false
			})
			longest, tailBytes := 0, 0
			for _, msg := range all {
				if msg.reply == "" {
					continue
				}
				suffix, ok := strings.CutPrefix(msg.reply, prefix)
				if !ok || !strings.HasPrefix(suffix, ".") {
					t.Fatalf("reply %q is not under the session's exact prefix %q", msg.reply, prefix)
				}
				if len(suffix) > native.NativeReplySuffixMaxBytes {
					t.Fatalf("actual reply suffix is %d bytes including its leading dot, above NativeReplySuffixMaxBytes %d", len(suffix), native.NativeReplySuffixMaxBytes)
				}
				longest = max(longest, len(suffix))
				if msg.subject == tail {
					tailBytes = len(suffix)
				}
			}
			if tailBytes == 0 || tailBytes != longest {
				t.Fatalf("the custom tail reply is %d bytes, want the longest observed suffix %d", tailBytes, longest)
			}
		})
	}
}

func TestLibsVMergedViewRegistrationMarkerIdentityInBothOrders(t *testing.T) {
	t.Parallel()
	for _, wrongFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrong-first=%t", wrongFirst), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			wrong := func() uint64 {
				header, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
					Kind: native.MarkerRegistration, MailboxSubject: r.mailbox,
					MailboxStreamID: r.writer.MailboxIdentity(), SourceStreamID: "other-notifications-identity", SourceSeq: r.registration,
					RegistrationOrigin: "other-notifications-identity", RegistrationRevision: 1, NotificationsStreamID: "other-notifications-identity",
				})
				if err != nil {
					t.Fatal(err)
				}
				h := nats.Header(header.Map())
				h.Del(native.HeaderNatsExpectedLastSubjectSequence)
				h.Del(native.HeaderNatsExpectedLastSubjectSequenceSubject)
				ack, err := r.operator.PublishMsg(testwait.Context(t), &nats.Msg{Subject: r.mailbox, Header: h})
				if err != nil || ack.Duplicate {
					t.Fatalf("store the wrong-stream marker: %+v, %v", ack, err)
				}
				return ack.Sequence
			}
			var correct, incorrect uint64
			if wrongFirst {
				incorrect = wrong()
				correct = r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
			} else {
				correct = r.writer.RegistrationMarker(liveSession, r.ctx, r.registration)
				incorrect = wrong()
			}
			copy := r.store(1)
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			live, _, _ := r.subjects()
			var held *testnats.Withheld
			if wrongFirst {
				held = proxy.WithholdServerMessage(live, frameOf(correct))
			}
			s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Activated = false })
			if held != nil {
				testwait.Receive(t, "the correct registration marker withheld", held.Held())
				v := r.awaitView(s, "the wrong marker passed or incorrectly activated", func(v nativeclient.ContextView) bool {
					return v.ReadSeq >= incorrect || v.Activated
				})
				if v.Activated || len(r.host.calls.all()) != 0 {
					t.Fatalf("before the correct marker arrived, view %+v and host %q; want no activation or delivery", v, shown(r.host.calls.all()))
				}
				held.Release()
			}
			r.awaitView(s, "the correct marker activated and the read ended", func(v nativeclient.ContextView) bool {
				return v.Activated && v.ReadSeq >= copy && !v.Reading
			})
			if point, known := nativeclient.SessionActivationPoint(s, r.ctx); !known || point != correct {
				t.Fatalf("the real session activated at (%d,%t), want the committed pair's marker %d, not the equal-sequence wrong-stream marker %d", point, known, correct, incorrect)
			}
			r.hostShown(0, copyLine(copy, 1))
			if calls := shown(r.host.calls.all()); len(calls) != 1 {
				t.Fatalf("the host was shown %q, want its one copy after the correct marker", calls)
			}
		})
	}
}

// The head, not the retained notifications record or the current source identity, owns the
// admitted registration pair. Losing the position must not invent a new pair for the same set.
// The restore attaches the head source's next epoch, which lands every current head again, as
// storage attaches it: the service reads a head subject that holds no record at all as a read
// that failed, and answers unavailable.
func TestLibsVMergedViewARegistrationPairSurvivesRecordExpiryAndNotificationsRestore(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	first := r.startWith(r.cluster.URLs(), "nativeclient-first-"+t.Name(), func(cfg *nativeclient.SessionConfig) { cfg.Activated = false })
	before := r.awaitView(first, "the initial registration read ended", func(v nativeclient.ContextView) bool {
		return v.Registered && v.RegistrationSeq != 0 && !v.Reading
	})
	r.writer.RegistrationMarker(liveSession, r.ctx, before.RegistrationSeq)
	r.awaitView(first, "the original registration activated", func(v nativeclient.ContextView) bool { return v.Activated && !v.Reading })
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	r.purgeRecords(r.ctx)
	notifications, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := notifications.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if restored.State.LastSeq < before.RegistrationSeq {
		t.Fatalf("%s's last sequence %d is below the registration's %d", bus.Stream, restored.State.LastSeq, before.RegistrationSeq)
	}
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID:       "restore-" + id.New(),
		PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID:         "restored-notifications-" + id.New(),
		RestoredThrough:  restored.State.LastSeq,
	})
	if r.writer.RegistrationStream() == before.RegistrationStream {
		t.Fatal("the restored source identity did not change its shared registration digest")
	}
	head := r.writer.Head(liveSession, r.ctx)
	catchuptest.AttachHeadSource(t, r.cluster, 2, head.Revision)
	testwait.Until(t, "the new epoch's source to land the head again", func() (uint64, bool) {
		for _, record := range r.writer.Records(liveSession, r.ctx) {
			if record.Revision == head.Revision && record.Seq > restored.State.LastSeq {
				return record.Seq, true
			}
		}
		return 0, false
	})
	stream, err := r.operator.Stream(testwait.Context(t), positionsStream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSubject(keySubject(t, r.ctx))); err != nil {
		t.Fatal(err)
	}
	tap := newWireTap()
	again := r.startWith(r.cluster.URLs(), "nativeclient-again-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Activated = false
		tap.on(cfg)
	})
	r.awaitView(again, "the context registered again", func(v nativeclient.ContextView) bool {
		return v.Registered && v.RegistrationSeq != 0
	})
	admitted := r.registrationOn(tap)
	if admitted.Commit.RegistrationSeq != before.RegistrationSeq || admitted.Commit.RegistrationStream != before.RegistrationStream {
		t.Fatalf("registration after expiry/restore was answered %+v, want the original pair %d/%s", admitted.Commit, before.RegistrationSeq, before.RegistrationStream)
	}
	after := r.awaitView(again, "the original marker activated the re-registered context", func(v nativeclient.ContextView) bool {
		return v.Registered && v.Activated && !v.Reading
	})
	if after.RegistrationSeq != admitted.Commit.RegistrationSeq || after.RegistrationStream != admitted.Commit.RegistrationStream {
		t.Fatalf("the library kept %+v instead of commit %+v", after, admitted.Commit)
	}
}
