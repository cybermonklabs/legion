//go:build unix

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/authority"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	intakeMarksStream = "KV_envoy_session_marks"
	intakeDurable     = "envoy-roles-envoy_session_marks"
	intakeFilter      = "$KV.envoy_session_marks.mark.>"
	intakeNext        = "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_session_marks.envoy-roles-envoy_session_marks"
	intakeMarksID     = "fedcba9876543210fedcba9876543210"
	intakeFanoutID    = "00112233445566778899aabbccddeeff"
	intakeOwner       = "intake-owner"
	intakeSession     = "ses_intake"
)

type intakeMarkRead struct {
	session  string
	options  jsstore.MarkReadOptions
	evidence jsstore.MarkEvidence
	err      error
}

type intakeTestRig struct {
	ctx    context.Context
	cancel context.CancelFunc
	url    string
	seed   string
	admin  *nats.Conn
	js     nats.JetStreamContext
	modern jetstream.JetStream
	conn   *nats.Conn
	reader *jsstore.MarksReader
	bucket *jsstore.Bucket
	engine *roleservice.Engine
	reads  testwait.Stream[intakeMarkRead]
}

func newIntakeTestRig(t *testing.T, route func(string) string) *intakeTestRig {
	t.Helper()
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: serverGrant(natsgrant.RoleStorage())})
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	modern, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testnats.Context(t))
	t.Cleanup(cancel)
	r := &intakeTestRig{ctx: ctx, cancel: cancel, url: hub.URL(), seed: seed, admin: admin, js: js, modern: modern}
	for _, cfg := range []jetstream.StreamConfig{
		{
			Name: "KV_" + rolelease.LeaseBucket, Subjects: []string{"$KV." + rolelease.LeaseBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, AllowAtomicPublish: true, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
		{
			Name: native.MailboxStream, Subjects: []string{native.RoleMailboxPrefix + ">"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, Discard: jetstream.DiscardNew,
			AllowMsgTTL: true, Duplicates: rolelease.CopyWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
		{
			Name: bus.Stream, Subjects: []string{native.RoleDeadLetterPrefix + ">", bus.KeptTopicPrefix + ">", bus.LegionWakeTopic, native.OwnerWakePrefix + ">"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, Discard: jetstream.DiscardNew,
			AllowMsgTTL: true, Duplicates: rolelease.CopyWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: serverStreamID},
		},
		{
			Name: intakeMarksStream, Subjects: []string{"$KV." + native.MarksBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: intakeMarksID},
		},
		{
			Name: "KV_" + native.FanoutBucket, Subjects: []string{"$KV." + native.FanoutBucket + ".>"},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, MaxMsgsPerSubject: 1, Discard: jetstream.DiscardNew,
			AllowDirect: true, Metadata: map[string]string{bus.StreamIDMetadataKey: intakeFanoutID},
		},
	} {
		if _, err := modern.CreateStream(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	gen, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: 0, Ended: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("$KV."+native.MarksBucket+"."+native.ReconcileGenKey, gen, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	reconciled, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: intakeMarksID, FanoutStreamID: intakeFanoutID, Generation: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("$KV."+native.FanoutBucket+"."+native.MarksReconciledKey, reconciled, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	url := r.url
	if route != nil {
		url = route(url)
	}
	r.conn, err = testnats.ConnectSeed(t, url, seed, nats.ReconnectBufSize(-1), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.conn.Close)
	r.bucket, err = jsstore.NewBucket(ctx, r.conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	mailbox, err := jsstore.NewMailbox(ctx, r.conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := jsstore.NewMailbox(ctx, r.conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	r.reader, err = jsstore.NewMarksReader(ctx, r.conn)
	if err != nil {
		t.Fatal(err)
	}
	object := rolegeneration.NewAuthority(&memoryAuthority{})
	if _, err := object.Create(ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	driver := generation.New(authority.New(object), r.bucket, mailbox, notifications, generation.Sources{
		Succession: leasetest.NewBucket(rolelease.SuccessionBucket, nil), Claims: leasetest.NewBucket(bus.RoleClaimBucket, nil), Presence: leasetest.NewPresence(),
		Action: func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
			return roleservice.ActionEvidence(ctx, notifications, key, record, now)
		},
		Unattributed: func(context.Context, string, uint64) {},
	}, clock.Real())
	t.Cleanup(driver.Invalidate)
	started, err := driver.Start(ctx)
	if err != nil || !started.Serving() {
		t.Fatalf("actual generation start = %+v, %v", started, err)
	}
	r.engine, err = roleservice.New(roleservice.Config{
		Attempt: ctx, Generation: driver, Store: r.bucket, Mailbox: mailbox, Notifications: notifications,
		Presence: leasetest.NewPresence(), Clock: clock.Real(), StoreTimeout: time.Second,
		Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) { return nil, nil },
		Budget: func(context.Context, string) (bool, time.Duration, error) { return true, 0, nil },
		Execute: func(context.Context, native.RoleExecuteRequest) error {
			return errors.New("unexpected legacy execution")
		},
		Wake: roleWake,
		OwnerMarks: &roleservice.OwnerMarksConfig{
			ReadMark: func(ctx context.Context, sid string, options jsstore.MarkReadOptions) (jsstore.MarkEvidence, error) {
				evidence, err := r.reader.Read(ctx, sid, options)
				r.reads.Add(intakeMarkRead{session: sid, options: options, evidence: evidence, err: err})
				return evidence, err
			},
			ReadMarkForRecovery: r.reader.ReadForWakeRecovery,
			PutRolesFence:       r.bucket.PutRolesFence,
			LeaseStreamID:       func(ctx context.Context) (string, error) { info, err := r.bucket.Info(ctx); return info.StreamID, err },
			WakeKey:             func(context.Context) ([]byte, error) { return bytes.Repeat([]byte{0x42}, native.WakeKeyBytes), nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *intakeTestRig) provision(t *testing.T, mutate func(*nats.ConsumerConfig)) *nats.ConsumerInfo {
	t.Helper()
	cfg := nats.ConsumerConfig{Durable: intakeDurable, DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy, FilterSubject: intakeFilter, ReplayPolicy: nats.ReplayInstantPolicy}
	if mutate != nil {
		mutate(&cfg)
	}
	info, err := r.js.AddConsumer(intakeMarksStream, &cfg, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func (r *intakeTestRig) intake(t *testing.T) *ownerMarksIntake {
	t.Helper()
	intake, err := newOwnerMarksIntake(r.ctx, r.conn, r.reader, r.engine, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return intake
}

func (r *intakeTestRig) run(t *testing.T, intake *ownerMarksIntake) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() { done <- intake.Run(); close(joined) }()
	t.Cleanup(func() { r.cancel(); testwait.ReceiveInCleanup(t, "the marks intake and its worker to join", joined) })
	return done
}

func (r *intakeTestRig) mark(t *testing.T, sid string, n uint64, ended bool) uint64 {
	t.Helper()
	record := native.MarkRecord{
		Owner: intakeOwner, Actor: "intake-actor", BindingGeneration: 1, N: n,
		PublicationID: "0123456789abcdef0123456789abcdef", Lane: native.OwnerWakePrefix + intakeOwner,
		Source: native.MarkPosition{StreamID: serverStreamID, Seq: n}, MarkedAt: time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC),
		Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: intakeFanoutID},
	}
	if ended {
		record.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: n, Applied: record.Source, At: record.MarkedAt.Add(time.Second), Snapshot: record.Source}
	}
	body, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.js.Publish("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, body, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (r *intakeTestRig) consumeElsewhere(t *testing.T, sequence uint64) {
	t.Helper()
	inbox := r.admin.NewInbox()
	sub, err := r.admin.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := r.admin.PublishRequest(intakeNext, inbox, []byte(`{"batch":1,"expires":1000000000}`)); err != nil {
		t.Fatal(err)
	}
	msg, err := sub.NextMsgWithContext(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := msg.Metadata()
	if err != nil || metadata.Sequence.Stream != sequence {
		t.Fatalf("other replica delivery = %+v, %v; want sequence %d", metadata, err, sequence)
	}
}

func (r *intakeTestRig) messages(t *testing.T) []native.LaneMessage {
	t.Helper()
	info, err := r.js.StreamInfo(bus.Stream, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	var messages []native.LaneMessage
	for sequence := info.State.FirstSeq; sequence != 0 && sequence <= info.State.LastSeq; sequence++ {
		msg, err := r.js.GetMsg(bus.Stream, sequence, nats.Context(testnats.Context(t)))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(msg.Subject, native.OwnerWakePrefix) {
			continue
		}
		if msg.Subject != native.OwnerWakePrefix+intakeOwner {
			t.Fatalf("publication escaped the qualified owner lane: %q", msg.Subject)
		}
		decoded, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(msg.Header.Get(nats.MsgIdHdr), "envoy-roles:") {
			t.Fatalf("non-role owner publication id: %v", msg.Header)
		}
		messages = append(messages, decoded)
	}
	return messages
}

func (r *intakeTestRig) noneWaits(t *testing.T, sid string, n uint64) native.RoleNoneWaits {
	t.Helper()
	answer := testwait.Until(t, fmt.Sprintf("the real Engine to store nonewaits for %s N=%d", sid, n), func() (native.RoleNoneWaits, bool) {
		for _, msg := range r.messages(t) {
			if msg.NoneWaits != nil && msg.NoneWaits.Session == sid && msg.NoneWaits.N == n {
				return *msg.NoneWaits, true
			}
		}
		return native.RoleNoneWaits{}, false
	})
	fence, err := r.js.GetLastMsg("KV_"+rolelease.LeaseBucket, "$KV."+rolelease.LeaseBucket+"."+rolelease.RolesFenceKey, nats.Context(r.ctx))
	if err != nil || answer.Order == 0 || fence.Sequence < answer.Order || len(fence.Data) != 0 {
		t.Fatalf("nonewaits order %d is ahead of the real plain lease fence: %+v, %v", answer.Order, fence, err)
	}
	return answer
}

func (r *intakeTestRig) requireRead(t *testing.T, sid string, observed native.MarkPosition) intakeMarkRead {
	t.Helper()
	read := testwait.Next(t, "the actual qualified mark read", &r.reads, func(read intakeMarkRead) bool { return read.session == sid && read.options.Observed == observed })
	if read.options.Mode != jsstore.MarkReadCached {
		t.Fatalf("intake read mode = %v, want the actual nonewaits decision path", read.options.Mode)
	}
	if read.err != nil {
		t.Fatalf("actual mark read = %v", read.err)
	}
	return read
}

func TestOwnerMarksIntakeStartupDiscoversBeforeWatchAfterAnotherReplicaConsumed(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	r.provision(t, nil)
	sequence := r.mark(t, intakeSession, 7, false)
	r.consumeElsewhere(t, sequence)
	intake := r.intake(t)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.messages(t); len(got) != 0 {
		t.Fatalf("Discover synchronously reconciled instead of enqueuing: %+v", got)
	}
	r.run(t, intake)
	r.noneWaits(t, intakeSession, 7)
	r.requireRead(t, intakeSession, native.MarkPosition{StreamID: intakeMarksID, Seq: sequence})
}

func TestOwnerMarksIntakeStartupSchedulesHeldOnlySessionWithoutAnAnswer(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	r.provision(t, nil)
	ack, err := r.js.Publish("$KV."+native.MarksBucket+"."+native.HeldKeyPrefix+intakeSession, nil, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	intake := r.intake(t)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	done := r.run(t, intake)
	read := testwait.Next(t, "the held-only startup session to reach the actual reader", &r.reads, func(read intakeMarkRead) bool {
		return read.session == intakeSession && read.options.Observed == (native.MarkPosition{StreamID: intakeMarksID, Seq: ack.Sequence})
	})
	if read.err == nil {
		t.Fatal("the held-only session became qualified mark state")
	}
	testwait.Eventually(t, "the Engine to retain the refused held-session decision", func() bool { return r.engine.MarkDecisionsOwed() > 0 })
	r.cancel()
	_ = testwait.Receive(t, "the held-session intake to join", done)
	if got := r.messages(t); len(got) != 0 {
		t.Fatalf("held-only session fabricated an owner answer: %+v", got)
	}
}

func TestOwnerMarksIntakeMinuteDiscoversSameKeyRewriteMissedBySharedDurable(t *testing.T) {
	var proxy *testnats.Proxy
	r := newIntakeTestRig(t, func(url string) string { proxy = testnats.StartProxy(t, url); return proxy.URL() })
	r.provision(t, nil)
	first := r.mark(t, intakeSession, 7, false)
	r.consumeElsewhere(t, first)
	held := proxy.Withhold(intakeNext, "")
	defer held.Release()
	intake := r.intake(t)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.run(t, intake)
	r.noneWaits(t, intakeSession, 7)
	testwait.Receive(t, "the local watch pull to remain withheld", held.Held())
	second := r.mark(t, intakeSession, 8, false)
	r.consumeElsewhere(t, second)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.noneWaits(t, intakeSession, 8)
	r.requireRead(t, intakeSession, native.MarkPosition{StreamID: intakeMarksID, Seq: second})
}

func TestOwnerMarksIntakeConsumesProvisionedInfoNextWithoutConsumerMutation(t *testing.T) {
	var proxy *testnats.Proxy
	r := newIntakeTestRig(t, func(url string) string { proxy = testnats.StartProxy(t, url); return proxy.URL() })
	before := r.provision(t, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, intakeMarksStream)
	api, err := r.admin.SubscribeSync("$JS.API.CONSUMER.>")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = api.Unsubscribe() }()
	acks, err := r.admin.SubscribeSync("$JS.ACK.>")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = acks.Unsubscribe() }()
	if err := r.admin.FlushWithContext(r.ctx); err != nil {
		t.Fatal(err)
	}
	sequence := r.mark(t, intakeSession, 7, false)
	done := r.run(t, r.intake(t))
	r.noneWaits(t, intakeSession, 7)
	r.requireRead(t, intakeSession, native.MarkPosition{StreamID: intakeMarksID, Seq: sequence})
	r.cancel()
	_ = testwait.Receive(t, "the bound durable intake to join", done)
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	pending, _, err := api.Pending()
	if err != nil {
		t.Fatal(err)
	}
	infoSeen, nextSeen := false, false
	for range pending {
		msg, err := api.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		switch msg.Subject {
		case "$JS.API.CONSUMER.INFO." + intakeMarksStream + "." + intakeDurable:
			infoSeen = true
		case intakeNext:
			nextSeen = true
		default:
			t.Fatalf("marks intake made a consumer call other than INFO/NEXT: %s", msg.Subject)
		}
	}
	if !infoSeen || !nextSeen {
		t.Fatalf("bound intake calls: INFO=%t NEXT=%t", infoSeen, nextSeen)
	}
	if pending, _, err := acks.Pending(); err != nil || pending != 0 {
		t.Fatalf("ack-none intake published acknowledgements: %d, %v", pending, err)
	}
	if got := creates.Take(t); len(got) != 0 {
		t.Fatalf("intake created or changed a consumer: %+v", got)
	}
	for _, pull := range proxy.Traffic().PullRequests {
		if pull.Subject != intakeNext || !strings.HasPrefix(pull.Inbox, natsgrant.RoleStorageInbox+".") {
			t.Fatalf("pull escaped the exact durable/storage inbox: %+v", pull)
		}
	}
	after, err := r.js.ConsumerInfo(intakeMarksStream, intakeDurable, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	if !before.Created.Equal(after.Created) || !reflect.DeepEqual(before.Config, after.Config) || after.NumAckPending != 0 || after.Delivered.Stream < sequence {
		t.Fatalf("intake changed provisioned consumer: before=%+v after=%+v", before, after)
	}
}

func TestOwnerMarksIntakeWatchStandingBodyCannotOverrideCurrentEndedMark(t *testing.T) {
	var proxy *testnats.Proxy
	r := newIntakeTestRig(t, func(url string) string { proxy = testnats.StartProxy(t, url); return proxy.URL() })
	r.provision(t, nil)
	r.mark(t, intakeSession, 7, false)
	held := proxy.Withhold("$JS.API.DIRECT.GET."+intakeMarksStream, "")
	defer held.Release()
	done := r.run(t, r.intake(t))
	testwait.Receive(t, "the watch-triggered current-state read to be withheld", held.Held())
	r.mark(t, intakeSession, 7, true)
	held.Release()
	read := testwait.Next(t, "the real reader to observe the current ended mark", &r.reads, func(read intakeMarkRead) bool {
		return read.session == intakeSession && read.err == nil && read.evidence.Record != nil && read.evidence.Record.Ended != nil
	})
	if read.options.Mode != jsstore.MarkReadCached {
		t.Fatalf("watch bypassed actual nonewaits reconciliation: %+v", read.options)
	}
	r.cancel()
	_ = testwait.Receive(t, "the stale-watch intake to join", done)
	if got := r.messages(t); len(got) != 0 {
		t.Fatalf("stale standing watch body fabricated an owner answer: %+v", got)
	}
}

func TestOwnerMarksIntakeSlowDecisionKeepsPullingAndPreservesNewerObservation(t *testing.T) {
	var proxy *testnats.Proxy
	r := newIntakeTestRig(t, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	r.provision(t, nil)
	lease := rolelease.Lease{Generation: 1, Role: "INFRA.reviewer", Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 1}, Side: rolelease.SideRoleService,
		Holder:   &rolelease.Holder{Session: "ses_sendholder", ClientInstanceID: "intake-instance", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(time.Now().UTC())},
		Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: serverStreamID}},
	}}
	key, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	body, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.bucket.Apply(r.ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteClaim}, rolelease.CreateOp(key, body))); err != nil {
		t.Fatal(err)
	}
	history, err := r.bucket.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.WithholdPublishAck("KV_"+rolelease.LeaseBucket, history.LastSequence+1)
	defer held.Release()
	r.mark(t, intakeSession, 7, false)
	r.run(t, r.intake(t))
	testwait.Receive(t, "the current decision to wait for its real lease fence acknowledgement", held.Held())
	pullsBefore := len(proxy.Traffic().PullRequests)
	newer := r.mark(t, intakeSession, 8, false)
	other := r.mark(t, "ses_otherintake", 9, false)
	testwait.UntilChanged(t, "the pull loop to continue while reconciliation is blocked", func() (int, bool, <-chan struct{}) {
		traffic := proxy.Traffic()
		return len(traffic.PullRequests), len(traffic.PullRequests) > pullsBefore, traffic.Changed
	})
	testwait.Eventually(t, "the shared durable to deliver another mark while reconciliation is blocked", func() bool {
		info, err := r.js.ConsumerInfo(intakeMarksStream, intakeDurable, nats.Context(r.ctx))
		return err == nil && info.Delivered.Stream >= other
	})
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}}
	contextID, err := native.ContextID("ses_intakesender", scope.Scope, false, scope.Projects, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	caller := roleservice.Caller{
		Outer:     native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: "ses_intakesender", ContextID: contextID},
		Effective: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: "ses_intakesender", Session: "ses_intakesender", Scope: scope},
	}
	request := native.RoleSendRequest{
		PublicationID: "intake-stored-send", Role: "reviewer", Project: "INFRA", DeliveryMode: "ordinary", Authority: native.RoleRequestAuthority{Scope: &scope},
		Envelope: []byte(`{"event_id":"intake-send","source":"agent","source_event_id":"intake-send","source_session":"ses_intakesender","topic":"notifications.role.INFRA.reviewer","dedupe_key":"intake-send","issued_at":1766597581000,"payload_summary":"summary","payload":"hello","trace_id":"intake-send"}`),
	}
	answer, err := r.engine.HandleSend(r.ctx, caller, request)
	if err != nil || answer.Outcome != "stored" || answer.Sequence == 0 {
		t.Fatalf("slow mark decision blocked a real stored SEND reply: %+v, %v", answer, err)
	}
	if _, err := r.js.GetMsg(native.MailboxStream, answer.Sequence, nats.Context(r.ctx)); err != nil {
		t.Fatalf("SEND answer named no real stored mailbox copy: %v", err)
	}
	held.Release()
	r.noneWaits(t, intakeSession, 7)
	r.noneWaits(t, intakeSession, 8)
	r.noneWaits(t, "ses_otherintake", 9)
	r.requireRead(t, intakeSession, native.MarkPosition{StreamID: intakeMarksID, Seq: newer})
}

func TestOwnerMarksIntakeMissingDurableRetainsErrorAndDiscoveryKeepsWorking(t *testing.T) {
	r := newIntakeTestRig(t, nil)
	r.mark(t, intakeSession, 7, false)
	intake := r.intake(t)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	done := r.run(t, intake)
	r.noneWaits(t, intakeSession, 7)
	r.mark(t, intakeSession, 8, false)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.noneWaits(t, intakeSession, 8)
	r.cancel()
	if err := testwait.Receive(t, "the missing-durable intake to return its failure after joining", done); err == nil {
		t.Fatal("missing provisioned durable was reported as success")
	}
	info, err := r.js.StreamInfo(intakeMarksStream, nats.Context(testnats.Context(t)))
	if err != nil || info.State.Consumers != 0 {
		t.Fatalf("missing durable was created: %+v, %v", info, err)
	}
}

func TestOwnerMarksIntakeRefusesMismatchedConsumerWithoutRepairingIt(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(*nats.ConsumerConfig)
	}{
		{"ack-explicit", func(cfg *nats.ConsumerConfig) { cfg.AckPolicy = nats.AckExplicitPolicy }},
		{"wrong-filter", func(cfg *nats.ConsumerConfig) { cfg.FilterSubject = "$KV.envoy_session_marks.held.>" }},
		{"deliver-new", func(cfg *nats.ConsumerConfig) { cfg.DeliverPolicy = nats.DeliverNewPolicy }},
		{"push", func(cfg *nats.ConsumerConfig) { cfg.DeliverSubject = "fixture.marks.push" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newIntakeTestRig(t, nil)
			before := r.provision(t, row.mutate)
			r.mark(t, intakeSession, 7, false)
			intake := r.intake(t)
			if err := intake.Discover(r.ctx); err != nil {
				t.Fatal(err)
			}
			done := r.run(t, intake)
			r.noneWaits(t, intakeSession, 7)
			r.mark(t, intakeSession, 8, false)
			if err := intake.Discover(r.ctx); err != nil {
				t.Fatal(err)
			}
			r.noneWaits(t, intakeSession, 8)
			r.cancel()
			if err := testwait.Receive(t, "the mismatched-durable intake to return its failure after joining", done); err == nil {
				t.Fatal("mismatched provisioned durable was admitted")
			}
			after, err := r.js.ConsumerInfo(intakeMarksStream, intakeDurable, nats.Context(testnats.Context(t)))
			if err != nil || !before.Created.Equal(after.Created) || !reflect.DeepEqual(before.Config, after.Config) {
				t.Fatalf("intake repaired or replaced a mismatched durable: before=%+v after=%+v error=%v", before, after, err)
			}
		})
	}
}

func TestOwnerMarksIntakeCancellationAndDisconnectJoinWorkerAndPull(t *testing.T) {
	for _, which := range []string{"attempt", "physical-connection"} {
		t.Run(which, func(t *testing.T) {
			var proxy *testnats.Proxy
			r := newIntakeTestRig(t, func(url string) string {
				proxy = testnats.StartProxy(t, url)
				return proxy.URL()
			})
			r.provision(t, nil)
			history, err := r.bucket.Info(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			held := proxy.WithholdPublishAck("KV_"+rolelease.LeaseBucket, history.LastSequence+1)
			defer held.Release()
			r.mark(t, intakeSession, 7, false)
			intake := r.intake(t)
			done := r.run(t, intake)
			testwait.Receive(t, "the decision worker to hold a real in-flight fence", held.Held())
			testwait.UntilChanged(t, "the watch to own an in-flight pull", func() (int, bool, <-chan struct{}) {
				traffic := proxy.Traffic()
				return len(traffic.PullRequests), len(traffic.PullRequests) > 0, traffic.Changed
			})
			if which == "attempt" {
				r.cancel()
			} else {
				r.conn.Close()
			}
			_ = testwait.Receive(t, "the ended intake to join its worker and pull", done)
			before := r.conn.Stats().OutMsgs
			if err := intake.Discover(testnats.Context(t)); err == nil {
				t.Fatal("ended attempt accepted discovery on its old physical connection")
			}
			if after := r.conn.Stats().OutMsgs; after != before {
				t.Fatalf("ended attempt reused its connection: before=%d after=%d", before, after)
			}
			held.Release()
			if got := r.messages(t); len(got) != 0 {
				t.Fatalf("ended worker published from a late fence acknowledgement: %+v", got)
			}
		})
	}
}

func TestOwnerMarksIntakeSameIdentityReplacementDiscardsOldQueuedPosition(t *testing.T) {
	var proxy *testnats.Proxy
	r := newIntakeTestRig(t, func(url string) string {
		proxy = testnats.StartProxy(t, url)
		return proxy.URL()
	})
	r.provision(t, nil)
	for range 4 {
		if _, err := r.js.Publish("$KV."+native.MarksBucket+".fixture", nil, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	r.mark(t, "ses_intakeblocker", 7, false)
	intake := r.intake(t)
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	history, err := r.bucket.Info(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.WithholdPublishAck("KV_"+rolelease.LeaseBucket, history.LastSequence+1)
	defer held.Release()
	r.run(t, intake)
	testwait.Receive(t, "the worker to hold the first session's fence", held.Held())
	for range 10 {
		if _, err := r.js.Publish("$KV."+native.MarksBucket+".fixture", nil, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	oldPosition := r.mark(t, intakeSession, 8, false)
	testwait.Eventually(t, "the real watch to queue the old history's higher observation", func() bool {
		intake.mu.Lock()
		defer intake.mu.Unlock()
		work, exists := intake.pending[intakeSession]
		return exists && work.observed.Seq == oldPosition && work.pending
	})
	before, err := r.js.StreamInfo(intakeMarksStream, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(intakeMarksStream, nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.AddStream(&before.Config, nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish("$KV."+native.MarksBucket+"."+native.ReconcileGenKey, []byte(`{"generation":0,"ended":true}`), nats.Context(r.ctx)); err != nil {
		t.Fatal(err)
	}
	r.mark(t, intakeSession, 9, false)
	for range 6 {
		if _, err := r.js.Publish("$KV."+native.MarksBucket+".fixture", nil, nats.Context(r.ctx)); err != nil {
			t.Fatal(err)
		}
	}
	after, err := r.js.StreamInfo(intakeMarksStream, nats.Context(r.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if before.Created.Equal(after.Created) || after.State.LastSeq < 6 || after.State.LastSeq >= oldPosition {
		t.Fatalf("replacement did not isolate the same-id lower observation: before=%+v after=%+v old=%d", before, after, oldPosition)
	}
	if err := intake.Discover(r.ctx); err != nil {
		t.Fatal(err)
	}
	held.Release()
	read := testwait.Next(t, "the target session's actual read in the new stream history", &r.reads, func(read intakeMarkRead) bool { return read.session == intakeSession })
	want := native.MarkPosition{StreamID: intakeMarksID, Seq: after.State.LastSeq}
	if read.options.Observed != want || read.err != nil {
		t.Fatalf("old history suppressed rediscovery: observed=%+v error=%v, want %+v", read.options.Observed, read.err, want)
	}
	r.noneWaits(t, intakeSession, 9)
}
