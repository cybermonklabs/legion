//go:build unix

package roleservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/authority"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type ownerMarksNATSRig struct {
	ctx         context.Context
	conn        *nats.Conn
	js          jetstream.JetStream
	marksStream jetstream.Stream
	notesStream jetstream.Stream
	bucket      *jsstore.Bucket
	marksReader *jsstore.MarksReader
	engine      *Engine
	caller      Caller
	request     native.RoleSendRequest
}

func newOwnerMarksNATSRig(t *testing.T, writeReconcile bool, wrapRecovery func(func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error)) func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error)) *ownerMarksNATSRig {
	t.Helper()
	ctx := testnats.Context(t)
	url := testnats.URL(t)
	conn := testnats.Connect(t, url, nats.NoReconnect(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const (
		marksStreamID  = "fedcba9876543210fedcba9876543210"
		fanoutStreamID = "00112233445566778899aabbccddeeff"
	)
	var marksStream, notesStream jetstream.Stream
	for _, cfg := range []jetstream.StreamConfig{
		{
			Name: "KV_" + rolelease.LeaseBucket, Subjects: []string{"$KV." + rolelease.LeaseBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{bus.StreamIDMetadataKey: testStream},
		},
		{
			Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, Discard: jetstream.DiscardNew,
			AllowMsgTTL: true, Duplicates: rolelease.CopyWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: testStream},
		},
		{
			Name: bus.Stream, Subjects: []string{native.RoleDeadLetterPrefix + ">", bus.KeptTopicPrefix + ">", bus.LegionWakeTopic, native.OwnerWakePrefix + ">"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, Discard: jetstream.DiscardNew,
			AllowMsgTTL: true, Duplicates: rolelease.CopyWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: testStream},
		},
		{
			Name: "KV_" + native.MarksBucket, Subjects: []string{"$KV." + native.MarksBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: marksStreamID},
		},
		{
			Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: fanoutStreamID},
		},
	} {
		stream, err := js.CreateStream(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Name == "KV_"+native.MarksBucket {
			marksStream = stream
		}
		if cfg.Name == bus.Stream {
			notesStream = stream
		}
	}
	if writeReconcile {
		genBytes, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 0, Ended: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.PublishMsg(ctx, &nats.Msg{Subject: "$KV." + native.MarksBucket + "." + native.ReconcileGenKey, Data: genBytes}); err != nil {
			t.Fatal(err)
		}
	}
	recBytes, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: marksStreamID, FanoutStreamID: fanoutStreamID, Generation: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishMsg(ctx, &nats.Msg{Subject: "$KV." + native.FanoutBucket + "." + native.MarksReconciledKey, Data: recBytes}); err != nil {
		t.Fatal(err)
	}

	attempt, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	bucket, err := jsstore.NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	mail, err := jsstore.NewMailbox(attempt, conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := jsstore.NewMailbox(attempt, conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	marksReader, err := jsstore.NewMarksReader(attempt, conn)
	if err != nil {
		t.Fatal(err)
	}
	object := rolegeneration.NewAuthority(&pendingNATSAuthority{})
	if _, err := object.Create(ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	driver := generation.New(authority.New(object), bucket, mail, notes, generation.Sources{
		Succession: leasetest.NewBucket(rolelease.SuccessionBucket, nil), Claims: leasetest.NewBucket(bus.RoleClaimBucket, nil), Presence: leasetest.NewPresence(),
		Action: func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
			return ActionEvidence(ctx, notes, key, record, now)
		},
		Unattributed: func(context.Context, string, uint64) {},
	}, clock.Real())
	t.Cleanup(driver.Invalidate)
	started, err := driver.Start(ctx)
	if err != nil || !started.Serving() {
		t.Fatalf("generation start = %+v, %v", started, err)
	}
	lease := rolelease.Lease{
		Generation: 1, Role: testRole,
		Active: &rolelease.Active{
			Pair: rolelease.Pair{Generation: 1, Count: 1}, Side: rolelease.SideRoleService,
			Holder: &rolelease.Holder{
				Session: ownerMarkTestSession, ClientInstanceID: "inst-1",
				LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(time.Now().UTC()),
			},
			Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
		},
	}
	leaseKey, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	leaseBody, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteClaim}, rolelease.CreateOp(leaseKey, leaseBody))); err != nil {
		t.Fatal(err)
	}
	recoveryFn := marksReader.ReadForWakeRecovery
	if wrapRecovery != nil {
		recoveryFn = wrapRecovery(recoveryFn)
	}
	engine, err := New(Config{
		Attempt: attempt, Generation: driver, Store: bucket, Mailbox: mail, Notifications: notes,
		Presence: leasetest.NewPresence(), Clock: clock.Real(), StoreTimeout: time.Second,
		Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) { return nil, nil },
		Budget: func(context.Context, string) (bool, time.Duration, error) { return true, 0, nil },
		Execute: func(context.Context, native.RoleExecuteRequest) error {
			return errors.New("unexpected legacy execution")
		},
		Wake: func(context.Context, rolelease.SendRecord) (string, []byte, error) {
			return bus.LegionWakeTopic, []byte(`{"wake":true}`), nil
		},
		MarkApplies: func(_ context.Context, session, project string) (rolelease.MarkApplicability, error) {
			return rolelease.MarkApplicability{Session: session, Project: project, State: rolelease.ApplicabilityIncluded}, nil
		},
		OwnerMarks: &OwnerMarksConfig{
			ReadMark:            marksReader.Read,
			ReadMarkForRecovery: recoveryFn,
			PutRolesFence:       bucket.PutRolesFence,
			LeaseStreamID: func(ctx context.Context) (string, error) {
				info, err := bucket.Info(ctx)
				return info.StreamID, err
			},
			WakeKey: func(context.Context) ([]byte, error) {
				return bytes.Repeat([]byte{0x42}, native.WakeKeyBytes), nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}}
	ctxID, err := native.ContextID(testSession, scope.Scope, false, scope.Projects, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	envBody, err := json.Marshal(map[string]any{
		"event_id": "evt-owner-nats", "source": "agent", "source_event_id": "se-owner-nats",
		"source_session": testSession, "topic": "notifications.role.INFRA.reviewer",
		"dedupe_key": "dk-owner-nats", "issued_at": time.Now().UnixMilli(),
		"payload_summary": "summary", "payload": "hello", "trace_id": "trace-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &ownerMarksNATSRig{
		ctx: ctx, conn: conn, js: js, marksStream: marksStream, notesStream: notesStream,
		bucket: bucket, marksReader: marksReader, engine: engine,
		caller: Caller{
			Outer:     native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: testSession, ContextID: ctxID},
			Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: testSession, Session: testSession, Scope: scope},
		},
		request: native.RoleSendRequest{
			PublicationID: "pub-owner-nats", Role: "reviewer", Project: "INFRA",
			Envelope: envBody, DeliveryMode: "ordinary", Authority: native.RoleRequestAuthority{Scope: &scope},
		},
	}
}

func (r *ownerMarksNATSRig) fillMarksStream(t *testing.T) jetstream.StreamState {
	t.Helper()
	info, err := r.marksStream.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	cfg.MaxBytes = max(int64(info.State.Bytes), 1)
	if _, err := r.js.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	return info.State
}

func (r *ownerMarksNATSRig) ownerLaneCount(t *testing.T) uint64 {
	t.Helper()
	info, err := r.notesStream.Info(r.ctx, jetstream.WithSubjectFilter(native.OwnerWakePrefix+">"))
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, count := range info.State.Subjects {
		total += count
	}
	return total
}

func (r *ownerMarksNATSRig) hideMarkAtLeader(t *testing.T) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	hidden, intercepted := new(atomic.Bool), new(atomic.Int32)
	markSubject := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + ownerMarkTestSession
	relay := testnats.StartPublishRewriteRelayOn(t, r.conn.ConnectedUrl(),
		"$JS.API.STREAM.MSG.GET.KV_"+native.MarksBucket, func(data []byte) ([]byte, error) {
			var request map[string]json.RawMessage
			if err := json.Unmarshal(data, &request); err != nil {
				return nil, err
			}
			var subject string
			if raw := request["last_by_subj"]; raw != nil {
				if err := json.Unmarshal(raw, &subject); err != nil {
					return nil, err
				}
			}
			if !hidden.Load() || subject != markSubject {
				return data, nil
			}
			intercepted.Add(1)
			request["last_by_subj"] = json.RawMessage(`"$KV.envoy_session_marks.mark.ses_never_written"`)
			return json.Marshal(request)
		})
	conn := testnats.Connect(t, relay.URL(), nats.NoReconnect(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	reader, err := jsstore.NewMarksReader(r.ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	r.engine.cfg.OwnerMarks.ReadMark = reader.Read
	r.engine.cfg.OwnerMarks.ReadMarkForRecovery = reader.ReadForWakeRecovery
	return hidden, intercepted
}

func (r *ownerMarksNATSRig) proxyNotifications(t *testing.T) *testnats.Proxy {
	t.Helper()
	proxy := testnats.StartProxy(t, r.conn.ConnectedUrl())
	conn := testnats.Connect(t, proxy.URL(), nats.NoReconnect(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	notes, err := jsstore.NewMailbox(r.ctx, conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	r.engine.cfg.Notifications = notes
	return proxy
}

func (r *ownerMarksNATSRig) marksInfo(t *testing.T) *jetstream.StreamInfo {
	t.Helper()
	info, err := r.marksStream.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func (r *ownerMarksNATSRig) putMarksKey(t *testing.T, key string, value []byte) uint64 {
	t.Helper()
	ack, err := r.js.Publish(r.ctx, "$KV."+native.MarksBucket+"."+key, value)
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (r *ownerMarksNATSRig) putReconcileGen(t *testing.T, ended bool) {
	t.Helper()
	body, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 0, Ended: ended})
	if err != nil {
		t.Fatal(err)
	}
	r.putMarksKey(t, native.ReconcileGenKey, body)
}

func (r *ownerMarksNATSRig) putMark(t *testing.T, owner string, n uint64, ended bool) {
	t.Helper()
	record := native.MarkRecord{
		Owner: owner, Actor: "actor-1", BindingGeneration: 1, N: n,
		PublicationID: "0123456789abcdef0123456789abcdef", Lane: native.OwnerWakePrefix + owner,
		Source:   native.MarkPosition{StreamID: testStream, Seq: 19},
		MarkedAt: time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC),
		Version:  1, Term: native.MarkTerm{Counter: 1, StreamID: "00112233445566778899aabbccddeeff"},
	}
	if ended {
		record.Ended = &native.MarkEnded{
			Case: native.MarkEndCaseA, N: n, Applied: record.Source,
			At: record.MarkedAt.Add(time.Second), Snapshot: record.Source,
		}
	}
	body, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	r.putMarksKey(t, native.MarkRecordKeyPrefix+ownerMarkTestSession, body)
}

func (r *ownerMarksNATSRig) padMarks(t *testing.T, through uint64) uint64 {
	t.Helper()
	for {
		if sequence := r.putMarksKey(t, "fixture", nil); sequence >= through {
			return sequence
		}
	}
}

func (r *ownerMarksNATSRig) adoptMarksHistory(t *testing.T) MarksHistory {
	t.Helper()
	info := r.marksInfo(t)
	return r.engine.AdoptMarksHistory(info.Config.Metadata[bus.StreamIDMetadataKey], info.Created)
}

func (r *ownerMarksNATSRig) replaceMarks(t *testing.T, write func()) MarksHistory {
	t.Helper()
	before := r.marksInfo(t)
	cfg := before.Config
	cfg.Metadata = map[string]string{bus.StreamIDMetadataKey: before.Config.Metadata[bus.StreamIDMetadataKey]}
	if err := r.js.DeleteStream(r.ctx, cfg.Name); err != nil {
		t.Fatal(err)
	}
	stream, err := r.js.CreateStream(r.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.marksStream = stream
	write()
	after := r.marksInfo(t)
	if after.Config.Metadata[bus.StreamIDMetadataKey] != ownerMarkMarksStream || after.Created.Equal(before.Created) || after.State.LastSeq >= before.State.LastSeq {
		t.Fatalf("replacement = identity %q created %v tail %d, want the same identity, a creation other than %v and a tail below %d",
			after.Config.Metadata[bus.StreamIDMetadataKey], after.Created, after.State.LastSeq, before.Created, before.State.LastSeq)
	}
	return r.adoptMarksHistory(t)
}

func (r *ownerMarksNATSRig) learn(history MarksHistory, answer bool, sequence uint64) error {
	observed := native.MarkPosition{StreamID: ownerMarkMarksStream, Seq: sequence}
	if answer {
		return r.engine.ReconcileNoneWaits(r.ctx, ownerMarkTestSession, history, observed)
	}
	return r.engine.ReconcileMarkLearned(r.ctx, ownerMarkTestSession, history, observed)
}

func (r *ownerMarksNATSRig) ownerLaneMessages(t *testing.T) []native.LaneMessage {
	t.Helper()
	info, err := r.notesStream.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var messages []native.LaneMessage
	for sequence := max(info.State.FirstSeq, 1); sequence <= info.State.LastSeq; sequence++ {
		stored, err := r.notesStream.GetMsg(r.ctx, sequence)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(stored.Subject, native.OwnerWakePrefix) {
			continue
		}
		if stored.Subject != ownerMarkTestLane {
			t.Fatalf("owner message on %s, want only the current mark's lane %s", stored.Subject, ownerMarkTestLane)
		}
		message, err := native.DecodeLaneMessage(stored.Data)
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, message)
	}
	return messages
}

func (r *ownerMarksNATSRig) requireNoneWaits(t *testing.T, n uint64, want int) {
	t.Helper()
	messages := r.ownerLaneMessages(t)
	if owed := r.engine.MarkDecisionsOwed(); owed != 0 || len(messages) != want {
		t.Fatalf("owed = %d with %d owner messages, want 0 and %d", owed, len(messages), want)
	}
	for _, message := range messages {
		if message.NoneWaits == nil || message.NoneWaits.Session != ownerMarkTestSession || message.NoneWaits.N != n || message.NoneWaits.Order == 0 {
			t.Fatalf("owner message = %+v, want none waits for %s at N=%d", message, ownerMarkTestSession, n)
		}
	}
}

func (r *ownerMarksNATSRig) requireAnswered(t *testing.T, marks ...uint64) {
	t.Helper()
	var answered []uint64
	var order uint64
	for _, message := range r.ownerLaneMessages(t) {
		answer := message.NoneWaits
		if answer == nil || answer.Session != ownerMarkTestSession || answer.Order <= order {
			t.Fatalf("owner message = %+v, want none waits for %s behind a fence after %d", answer, ownerMarkTestSession, order)
		}
		answered, order = append(answered, answer.N), answer.Order
	}
	if !slices.Equal(answered, marks) {
		t.Fatalf("none waits stored for the marks at N=%v, want N=%v", answered, marks)
	}
}

func (r *ownerMarksNATSRig) requireWake(t *testing.T) {
	t.Helper()
	messages := r.ownerLaneMessages(t)
	if owed := r.engine.MarkDecisionsOwed(); owed != 0 || len(messages) != 1 || messages[0].Wake == nil || messages[0].Wake.Session != ownerMarkTestSession {
		t.Fatalf("owed = %d with owner messages %+v, want 0 and one wake", owed, messages)
	}
}

func TestOwnerMarkReconcileRealProviderRecoveryQualifiesLeaderAbsenceWithoutFence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		writeReconcile bool
		hiddenMark     bool
	}{
		{name: "never-written mark", writeReconcile: true},
		{name: "all-four-keys-missing", writeReconcile: false},
		{name: "leader-hidden standing mark", writeReconcile: true, hiddenMark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnerMarksNATSRig(t, tc.writeReconcile, nil)
			answer, err := r.engine.HandleSend(r.ctx, r.caller, r.request)
			if err != nil || answer.Outcome != "stored" {
				t.Fatalf("send to unmarked holder = %+v, %v", answer, err)
			}
			if got := r.engine.MarkDecisionsOwed(); got != 1 {
				t.Fatalf("owed after MarkReadWithhold omission = %d, want 1", got)
			}
			hidden, intercepted := r.hideMarkAtLeader(t)
			hidden.Store(tc.hiddenMark)
			markSubject := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + ownerMarkTestSession
			var markBody []byte
			if tc.hiddenMark {
				markBody, err = native.EncodeMarkRecord(native.MarkRecord{
					Owner: ownerMarkTestOwner, Actor: "actor-1", BindingGeneration: 1, N: 7,
					PublicationID: "0123456789abcdef0123456789abcdef", Lane: ownerMarkTestLane,
					Source:   native.MarkPosition{StreamID: testStream, Seq: 19},
					MarkedAt: time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC),
					Version:  1, Term: native.MarkTerm{Counter: 1, StreamID: "00112233445566778899aabbccddeeff"},
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.js.Publish(r.ctx, markSubject, markBody); err != nil {
					t.Fatal(err)
				}
			}
			before := r.fillMarksStream(t)
			err = r.engine.Pass(r.ctx)
			wantOwed := int64(0)
			if tc.hiddenMark {
				wantOwed = 1
				if !errors.Is(err, jsstore.ErrMarksUnavailable) || intercepted.Load() == 0 {
					t.Fatalf("leader-hidden mark recovery = %v, intercepted=%d; want unavailable after real leader lookup", err, intercepted.Load())
				}
				stored, err := r.marksStream.GetLastMsgForSubject(r.ctx, markSubject)
				if err != nil || !bytes.Equal(stored.Data, markBody) {
					t.Fatalf("hidden standing mark changed: stored=%+v err=%v", stored, err)
				}
			} else if err != nil {
				t.Fatalf("recovery pass failed on confirmed leader absence: %v", err)
			}
			if got := r.engine.MarkDecisionsOwed(); got != wantOwed {
				t.Fatalf("owed after qualified recovery = %d, want %d", got, wantOwed)
			}
			if got := r.ownerLaneCount(t); got != 0 {
				t.Fatalf("owner lane messages = %d, want 0", got)
			}
			info, err := r.marksStream.Info(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if info.State.LastSeq != before.LastSeq || info.State.Bytes != before.Bytes {
				t.Fatalf("recovery wrote to marks stream: before=%d/%d after=%d/%d",
					before.LastSeq, before.Bytes, info.State.LastSeq, info.State.Bytes)
			}
			if tc.hiddenMark {
				hidden.Store(false)
				if err := r.engine.Pass(r.ctx); err != nil {
					t.Fatalf("recovery after restoring the real mark lookup: %v", err)
				}
				if got := r.engine.MarkDecisionsOwed(); got != 0 {
					t.Fatalf("owed after the standing mark becomes readable = %d, want 0", got)
				}
				if got := r.ownerLaneCount(t); got != 1 {
					t.Fatalf("owner wake count after restoring mark lookup = %d, want 1", got)
				}
			}
		})
	}
}

func TestOwnerMarkReconcileRealProviderRecoveryAbsencePreservesOwedNoneWaits(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	r.fillMarksStream(t)
	if err := r.engine.ReconcileNoneWaits(r.ctx, ownerMarkTestSession, 0, native.MarkPosition{}); err == nil {
		t.Fatal("ReconcileNoneWaits succeeded on full marks store without a fence")
	}
	answer, err := r.engine.HandleSend(r.ctx, r.caller, r.request)
	if err != nil || answer.Outcome != "stored" {
		t.Fatalf("send = %+v, %v", answer, err)
	}
	if got := r.engine.MarkDecisionsOwed(); got != 2 {
		t.Fatalf("owed before pass (wake + none-waits) = %d, want 2", got)
	}
	if err := r.engine.Pass(r.ctx); err == nil {
		t.Fatal("pass cleared owed none-waits on a no-fence recovery read")
	}
	if got := r.engine.MarkDecisionsOwed(); got != 1 {
		t.Fatalf("owed after no-fence recovery absence = %d, want 1 (wake cleared, none-waits preserved)", got)
	}
	if got := r.ownerLaneCount(t); got != 0 {
		t.Fatalf("owner lane messages = %d, want 0", got)
	}
	info, err := r.marksStream.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	cfg.MaxBytes = 1 << 20
	if _, err := r.js.UpdateStream(r.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatalf("fenced MarkReadCached pass after room restored = %v", err)
	}
	if got := r.engine.MarkDecisionsOwed(); got != 0 {
		t.Fatalf("owed after fenced MarkReadCached confirmed absence = %d, want 0", got)
	}
	if got := r.ownerLaneCount(t); got != 0 {
		t.Fatalf("owner lane messages after absent none-waits retirement = %d, want 0", got)
	}
}

func TestOwnerMarkReconcileRealProviderConcurrentLearnSurvivesRecoveryAbsence(t *testing.T) {
	t.Parallel()
	var r *ownerMarksNATSRig
	triggered := false
	r = newOwnerMarksNATSRig(t, true, func(next func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error)) func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error) {
		return func(ctx context.Context, sid string, observed native.MarkPosition) (jsstore.MarkEvidence, error) {
			ev, err := next(ctx, sid, observed)
			if err == nil && !triggered {
				triggered = true
				_ = r.engine.ReconcileMarkLearned(ctx, sid, 0, native.MarkPosition{StreamID: "fedcba9876543210fedcba9876543210", Seq: 99})
			}
			return ev, err
		}
	})
	answer, err := r.engine.HandleSend(r.ctx, r.caller, r.request)
	if err != nil || answer.Outcome != "stored" {
		t.Fatalf("send = %+v, %v", answer, err)
	}
	r.fillMarksStream(t)
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatalf("pass = %v", err)
	}
	if !triggered {
		t.Fatal("concurrent learn hook did not run during recovery")
	}
	if got := r.engine.MarkDecisionsOwed(); got != 1 {
		t.Fatalf("concurrently learned mark debt cleared by earlier recovery: owed=%d, want 1", got)
	}
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementRebasesOwedPosition(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer bool
		hidden bool
	}{
		{name: "none waits", answer: true},
		{name: "wake"},
		{name: "wake for a mark hidden at the leader", hidden: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnerMarksNATSRig(t, true, nil)
			hidden, intercepted := r.hideMarkAtLeader(t)
			replaced := r.adoptMarksHistory(t)
			r.putMark(t, "replaced-owner", 7, false)
			r.putReconcileGen(t, false)
			if !tc.answer {
				answer, err := r.engine.HandleSend(r.ctx, r.caller, r.request)
				if err != nil || answer.Outcome != "stored" {
					t.Fatalf("send = %+v, %v", answer, err)
				}
			}
			high := r.padMarks(t, 40)
			if err := r.learn(replaced, tc.answer, high); !errors.Is(err, jsstore.ErrMarksUnavailable) {
				t.Fatalf("read at %d before the reconcile ended = %v, want unavailable", high, err)
			}
			current := r.replaceMarks(t, func() {
				r.putReconcileGen(t, false)
				r.putMark(t, ownerMarkTestOwner, 8, false)
			})
			low := r.marksInfo(t).State.LastSeq
			if err := r.learn(current, tc.answer, low); !errors.Is(err, jsstore.ErrMarksUnavailable) {
				t.Fatalf("first read of the replacement at %d = %v, want unavailable", low, err)
			}
			if owed := r.engine.MarkDecisionsOwed(); owed != 1 {
				t.Fatalf("owed after the failed reads = %d, want 1", owed)
			}
			r.putReconcileGen(t, true)
			if tc.hidden {
				hidden.Store(true)
				if err := r.engine.Pass(r.ctx); !errors.Is(err, jsstore.ErrMarksUnavailable) || intercepted.Load() == 0 {
					t.Fatalf("pass over the hidden mark = %v after %d hidden lookups, want unavailable from the lookup", err, intercepted.Load())
				}
				if owed, messages := r.engine.MarkDecisionsOwed(), r.ownerLaneMessages(t); owed != 1 || len(messages) != 0 {
					t.Fatalf("hidden mark left %d owed and %d owner messages, want 1 and 0", owed, len(messages))
				}
				hidden.Store(false)
			}
			tail := r.marksInfo(t).State.LastSeq
			if tail >= high {
				t.Fatalf("replacement tail %d reached the replaced position %d", tail, high)
			}
			if err := r.engine.Pass(r.ctx); err != nil {
				t.Fatalf("pass at replacement tail %d after a replaced position %d = %v", tail, high, err)
			}
			if tc.answer {
				r.requireNoneWaits(t, 8, 1)
				return
			}
			r.requireWake(t)
		})
	}
}

func TestOwnerMarkReconcileRealProviderHistoryReplacedDuringReadLeavesNoOldPosition(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	replaced := r.adoptMarksHistory(t)
	r.putMark(t, "replaced-owner", 7, false)
	high := r.padMarks(t, 40)
	read := r.engine.cfg.OwnerMarks.ReadMark
	reading := false
	var current MarksHistory
	var low uint64
	r.engine.cfg.OwnerMarks.ReadMark = func(ctx context.Context, sid string, options jsstore.MarkReadOptions) (jsstore.MarkEvidence, error) {
		if !reading {
			reading = true
			current = r.replaceMarks(t, func() {
				r.putReconcileGen(t, true)
				r.putMark(t, ownerMarkTestOwner, 8, false)
			})
			low = r.marksInfo(t).State.LastSeq
			if err := r.learn(current, true, low); err != nil {
				t.Fatalf("answer from the replacement = %v", err)
			}
			r.requireNoneWaits(t, 8, 1)
		}
		return read(ctx, sid, options)
	}
	if err := r.learn(replaced, true, high); !errors.Is(err, jsstore.ErrMarksUnavailable) {
		t.Fatalf("read at the replaced position %d = %v, want unavailable", high, err)
	}
	if owed := r.engine.MarkDecisionsOwed(); owed != 1 {
		t.Fatalf("owed after the replaced read failed = %d, want 1", owed)
	}
	r.putReconcileGen(t, false)
	if err := r.learn(current, true, low); !errors.Is(err, jsstore.ErrMarksUnavailable) {
		t.Fatalf("read of the replacement at %d before its reconcile ended = %v, want unavailable", low, err)
	}
	if owed := r.engine.MarkDecisionsOwed(); owed != 1 {
		t.Fatalf("owed after both reads failed = %d, want 1", owed)
	}
	r.putReconcileGen(t, true)
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatalf("pass after failed reads at the replaced position %d and then at %d = %v", high, low, err)
	}
	r.requireNoneWaits(t, 8, 2)
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementOutlivesOldEvidence(t *testing.T) {
	t.Parallel()
	var r *ownerMarksNATSRig
	read := false
	r = newOwnerMarksNATSRig(t, true, func(next func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error)) func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error) {
		return func(ctx context.Context, sid string, observed native.MarkPosition) (jsstore.MarkEvidence, error) {
			evidence, err := next(ctx, sid, observed)
			if err == nil && !read {
				read = true
				r.replaceMarks(t, func() {
					r.putReconcileGen(t, true)
					r.putMark(t, ownerMarkTestOwner, 8, false)
				})
			}
			return evidence, err
		}
	})
	replaced := r.adoptMarksHistory(t)
	r.putMark(t, "replaced-owner", 7, true)
	r.putReconcileGen(t, false)
	if err := r.learn(replaced, true, r.marksInfo(t).State.LastSeq); !errors.Is(err, jsstore.ErrMarksUnavailable) {
		t.Fatalf("read before the reconcile ended = %v, want unavailable", err)
	}
	r.putReconcileGen(t, true)
	if err := r.engine.Pass(r.ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pass that read the replaced history's ended mark = %v, want that evidence refused", err)
	}
	if !read {
		t.Fatal("the pass read no evidence from the replaced history")
	}
	r.requireNoneWaits(t, 8, 1)
}

func TestOwnerMarkReconcileRealProviderHistoryKeepsItsNewestPosition(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	history := r.adoptMarksHistory(t)
	r.putMark(t, ownerMarkTestOwner, 8, false)
	r.putReconcileGen(t, false)
	earlier := r.marksInfo(t).State.LastSeq
	newest := earlier + 20
	for _, sequence := range []uint64{newest, earlier} {
		if err := r.learn(history, true, sequence); !errors.Is(err, jsstore.ErrMarksUnavailable) {
			t.Fatalf("read at %d before the reconcile ended = %v, want unavailable", sequence, err)
		}
	}
	r.putReconcileGen(t, true)
	if again := r.adoptMarksHistory(t); again != history {
		t.Fatalf("the unchanged history was adopted as %d, want %d", again, history)
	}
	if err := r.engine.Pass(r.ctx); !errors.Is(err, jsstore.ErrMarksUnavailable) {
		t.Fatalf("pass below the newest position %d = %v, want unavailable", newest, err)
	}
	if owed, messages := r.engine.MarkDecisionsOwed(), r.ownerLaneMessages(t); owed == 0 || len(messages) != 0 {
		t.Fatalf("below the newest position: %d owed and %d owner messages, want some and 0", owed, len(messages))
	}
	r.padMarks(t, newest)
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatalf("pass at the newest position %d = %v", newest, err)
	}
	r.requireNoneWaits(t, 8, 1)
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementIgnoresAnEarlierPosition(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	replaced := r.adoptMarksHistory(t)
	r.putMark(t, "replaced-owner", 7, false)
	high := r.padMarks(t, 40)
	r.replaceMarks(t, func() {
		r.putReconcileGen(t, true)
		r.putMark(t, ownerMarkTestOwner, 8, false)
	})
	if err := r.learn(replaced, true, high); err != nil {
		t.Fatalf("a call after the replacement with the earlier position %d = %v", high, err)
	}
	r.requireNoneWaits(t, 8, 1)
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementAnswersForItsOwnMark(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	replaced := r.adoptMarksHistory(t)
	r.putMark(t, "replaced-owner", 7, false)
	high := r.padMarks(t, 40)
	wakeKey := r.engine.cfg.OwnerMarks.WakeKey
	unreadable := errors.New("wake-key unreadable")
	r.engine.cfg.OwnerMarks.WakeKey = func(context.Context) ([]byte, error) { return nil, unreadable }
	if err := r.learn(replaced, true, high); !errors.Is(err, unreadable) {
		t.Fatalf("answer without its wake key = %v, want %v", err, unreadable)
	}
	r.engine.cfg.OwnerMarks.WakeKey = wakeKey
	r.replaceMarks(t, func() {
		r.putReconcileGen(t, true)
		r.putMark(t, ownerMarkTestOwner, 8, false)
	})
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatalf("pass after a replaced position %d and no newer one = %v", high, err)
	}
	r.requireNoneWaits(t, 8, 1)
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementWithoutMarkOrFenceSettlesOnlyWake(t *testing.T) {
	t.Parallel()
	r := newOwnerMarksNATSRig(t, true, nil)
	replaced := r.adoptMarksHistory(t)
	r.putMark(t, "replaced-owner", 7, false)
	r.putReconcileGen(t, false)
	high := r.padMarks(t, 40)
	for _, answer := range []bool{false, true} {
		if err := r.learn(replaced, answer, high); !errors.Is(err, jsstore.ErrMarksUnavailable) {
			t.Fatalf("read at %d before the reconcile ended = %v, want unavailable", high, err)
		}
	}
	r.replaceMarks(t, func() { r.putReconcileGen(t, true) })
	before := r.fillMarksStream(t)
	if err := r.engine.Pass(r.ctx); !errors.Is(err, rolelease.ErrStoreFull) {
		t.Fatalf("pass with no room for the answer's fence = %v, want a full store", err)
	}
	if owed, messages := r.engine.MarkDecisionsOwed(), r.ownerLaneMessages(t); owed != 1 || len(messages) != 0 {
		t.Fatalf("unfenced absence left %d owed and %d owner messages, want the answer owed and 0", owed, len(messages))
	}
	if tail := r.marksInfo(t).State.LastSeq; tail != before.LastSeq {
		t.Fatalf("recovery moved the marks tail from %d to %d", before.LastSeq, tail)
	}
}

func TestOwnerMarkReconcileRealProviderHistoryReplacementStopsOldPublication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer bool
	}{
		{name: "none waits", answer: true},
		{name: "wake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnerMarksNATSRig(t, true, nil)
			replaced := r.adoptMarksHistory(t)
			if !tc.answer {
				answer, err := r.engine.HandleSend(r.ctx, r.caller, r.request)
				if err != nil || answer.Outcome != "stored" {
					t.Fatalf("send = %+v, %v", answer, err)
				}
			}
			r.putMark(t, "replaced-owner", 7, false)
			high := r.padMarks(t, 40)
			wakeKey := r.engine.cfg.OwnerMarks.WakeKey
			emitting := false
			r.engine.cfg.OwnerMarks.WakeKey = func(ctx context.Context) ([]byte, error) {
				if !emitting {
					emitting = true
					r.replaceMarks(t, func() {
						r.putReconcileGen(t, true)
						r.putMark(t, ownerMarkTestOwner, 8, false)
					})
				}
				return wakeKey(ctx)
			}
			if err := r.learn(replaced, tc.answer, high); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("message for the replaced mark = %v, want it refused", err)
			}
			if owed, messages := r.engine.MarkDecisionsOwed(), r.ownerLaneMessages(t); owed != 1 || len(messages) != 0 {
				t.Fatalf("refused message left %d owed and %d owner messages, want 1 and 0", owed, len(messages))
			}
			if err := r.engine.Pass(r.ctx); err != nil {
				t.Fatalf("pass after the refused message = %v", err)
			}
			if tc.answer {
				r.requireNoneWaits(t, 8, 1)
			} else {
				r.requireWake(t)
			}
		})
	}
}

func TestOwnerMarkReconcileRealProviderPublicationSettlesOnlyItsOwnHistory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replaced bool
		owed     int64
		answered []uint64
	}{
		{name: "replaced history", replaced: true, owed: 1, answered: []uint64{7, 8}},
		{name: "same history", answered: []uint64{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnerMarksNATSRig(t, true, nil)
			proxy := r.proxyNotifications(t)
			history := r.adoptMarksHistory(t)
			r.putMark(t, ownerMarkTestOwner, 7, false)
			r.putReconcileGen(t, false)
			if err := r.learn(history, true, r.marksInfo(t).State.LastSeq); !errors.Is(err, jsstore.ErrMarksUnavailable) {
				t.Fatalf("read before the reconcile ended = %v, want unavailable", err)
			}
			r.putReconcileGen(t, true)
			notes, err := r.notesStream.Info(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			held := proxy.WithholdPublishAck(bus.Stream, notes.State.LastSeq+1)
			defer held.Release()
			passed := make(chan error, 1)
			go func() { passed <- r.engine.Pass(r.ctx) }()
			select {
			case <-held.Held():
			case err := <-passed:
				t.Fatalf("pass ended before the acknowledgement of its answer was held: %v", err)
			case <-r.ctx.Done():
				t.Fatal(r.ctx.Err())
			}
			r.requireAnswered(t, 7)
			if owed := r.engine.MarkDecisionsOwed(); owed != 1 {
				t.Fatalf("owed while the answer for N=7 is unacknowledged = %d, want 1", owed)
			}
			if tc.replaced {
				r.replaceMarks(t, func() {
					r.putReconcileGen(t, true)
					r.putMark(t, ownerMarkTestOwner, 8, false)
				})
			} else {
				r.adoptMarksHistory(t)
			}
			held.Release()
			if err := testwait.Receive(t, "the pass whose answer for N=7 was acknowledged", passed); err != nil {
				t.Fatalf("pass after the acknowledgement of its answer for N=7 = %v", err)
			}
			if owed := r.engine.MarkDecisionsOwed(); owed != tc.owed {
				t.Errorf("owed after the acknowledged answer for N=7 = %d, want %d", owed, tc.owed)
			}
			if err := r.engine.Pass(r.ctx); err != nil {
				t.Fatalf("pass after the acknowledged answer for N=7 = %v", err)
			}
			r.requireAnswered(t, tc.answered...)
			if owed := r.engine.MarkDecisionsOwed(); owed != 0 {
				t.Fatalf("owed after the current history's pass = %d, want 0", owed)
			}
		})
	}
}
