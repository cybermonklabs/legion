//go:build unix

package roleservice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolenotice"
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

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type pendingNATSAuthority struct {
	mu       sync.Mutex
	versions map[string]rolegeneration.Version
	current  string
	next     uint64
}

func (a *pendingNATSAuthority) Address() string { return "postgres://authority.invalid/roles" }

func (a *pendingNATSAuthority) Current(ctx context.Context) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current == "" {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return a.versions[a.current], nil
}

func (a *pendingNATSAuthority) At(ctx context.Context, token string) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	version, ok := a.versions[token]
	if !ok {
		return rolegeneration.Version{}, rolegeneration.ErrNoObject
	}
	return version, nil
}

func (a *pendingNATSAuthority) Create(ctx context.Context, raw []byte) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current != "" {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return a.store(raw), nil
}

func (a *pendingNATSAuthority) Replace(ctx context.Context, token string, raw []byte) (rolegeneration.Version, error) {
	if err := ctx.Err(); err != nil {
		return rolegeneration.Version{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if token == "" || token != a.current {
		return rolegeneration.Version{}, rolegeneration.ErrPrecondition
	}
	return a.store(raw), nil
}

func (a *pendingNATSAuthority) store(raw []byte) rolegeneration.Version {
	a.next++
	version := rolegeneration.Version{Raw: slices.Clone(raw), Token: fmt.Sprint(a.next), Created: time.Now().UTC()}
	if a.versions == nil {
		a.versions = make(map[string]rolegeneration.Version)
	}
	a.versions[version.Token], a.current = version, version.Token
	return version
}

type pendingNATSRig struct {
	ctx       context.Context
	url       string
	proxy     *testnats.Proxy
	object    *authority.Object
	bucket    *jsstore.Bucket
	mail      *jsstore.Mailbox
	notes     *jsstore.Mailbox
	streams   [3]jetstream.Stream
	engine    *Engine
	driver    *generation.Driver
	conn      *nats.Conn
	stop      context.CancelFunc
	key       string
	leaseKey  string
	original  rolelease.SendRecord
	installed rolelease.Lease
	refusal   rolelease.PendingRefusal
	want      native.DeadLetter
}

type natsStores struct {
	conn    *nats.Conn
	js      jetstream.JetStream
	streams [3]jetstream.Stream
	bucket  *jsstore.Bucket
	mail    *jsstore.Mailbox
	notes   *jsstore.Mailbox
}

func newNATSStores(t *testing.T, ctx context.Context, url string) natsStores {
	t.Helper()
	var r natsStores
	conn := testnats.Connect(t, url, nats.NoReconnect(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	r.conn, r.js = conn, js
	for i, cfg := range []jetstream.StreamConfig{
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
			Name: bus.Stream, Subjects: []string{native.RoleDeadLetterPrefix + ">", bus.KeptTopicPrefix + ">", bus.LegionWakeTopic},
			Storage: jetstream.MemoryStorage, MaxBytes: 1 << 20, Discard: jetstream.DiscardNew,
			AllowMsgTTL: true, Duplicates: rolelease.CopyWindow, Metadata: map[string]string{bus.StreamIDMetadataKey: testStream},
		},
	} {
		r.streams[i], err = js.CreateStream(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
	}
	r.bucket, err = jsstore.NewBucket(ctx, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.mail, err = jsstore.NewMailbox(ctx, conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	r.notes, err = jsstore.NewMailbox(ctx, conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newPendingNATSRig(t *testing.T, reason native.DeadLetterReason, wakePending bool) *pendingNATSRig {
	t.Helper()
	r := &pendingNATSRig{ctx: testnats.Context(t), url: testnats.URL(t)}
	stores := newNATSStores(t, r.ctx, r.url)
	r.streams, r.bucket, r.mail, r.notes = stores.streams, stores.bucket, stores.mail, stores.notes
	object := rolegeneration.NewAuthority(&pendingNATSAuthority{})
	if _, err := object.Create(r.ctx, rolegeneration.Body{Generation: 1, RecoveryID: "bootstrap", State: rolegeneration.Moving}); err != nil {
		t.Fatal(err)
	}
	r.object = authority.New(object)
	r.proxy = testnats.StartProxy(t, r.url)
	r.start(t, r.proxy.URL())
	r.seed(t, reason, wakePending)
	return r
}

func (r *pendingNATSRig) start(t *testing.T, url string) {
	t.Helper()
	attempt, stop := context.WithCancel(r.ctx)
	t.Cleanup(stop)
	conn := testnats.Connect(t, url, nats.NoReconnect(), nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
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
	timer := clock.Real()
	driver := generation.New(r.object, bucket, mail, notes, timer)
	t.Cleanup(driver.Invalidate)
	started, err := driver.Start(r.ctx)
	if err != nil || !started.Serving() || started.Copy.Body.Generation != 1 {
		t.Fatalf("component generation start = %+v, %v", started, err)
	}
	engine, err := New(Config{
		Attempt: attempt, Generation: driver, Store: bucket, Mailbox: mail, Notifications: notes,
		Presence: leasetest.NewPresence(), Clock: timer, StoreTimeout: time.Second,
		Legacy: func(context.Context, string) (*rolelease.HolderSnapshot, error) {
			return nil, errors.New("pending drain unexpectedly read a legacy claim")
		},
		Budget: func(context.Context, string) (bool, time.Duration, error) {
			return false, 0, errors.New("pending drain unexpectedly admitted a send")
		},
		Execute: func(context.Context, native.RoleExecuteRequest) error {
			return errors.New("pending drain unexpectedly invoked a listener")
		},
		Wake: func(context.Context, rolelease.SendRecord) (string, []byte, error) {
			return bus.LegionWakeTopic, []byte(`{"wake":true}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.engine, r.driver, r.conn, r.stop = engine, driver, conn, stop
}

func (r *pendingNATSRig) apply(t *testing.T, batch rolelease.Batch) {
	t.Helper()
	if _, err := r.bucket.Apply(r.ctx, batch); err != nil {
		t.Fatal(err)
	}
}

func (r *pendingNATSRig) seed(t *testing.T, reason native.DeadLetterReason, wakePending bool) {
	t.Helper()
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: testSession, Session: testSession}
	var err error
	r.key, err = rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: 1, IDHash: rolelease.SendKeyHash(caller, "publication-one")})
	if err != nil {
		t.Fatal(err)
	}
	origin := "notifications.role.INFRA.reviewer"
	if reason.Kind == native.AgentInputRefused {
		origin, err = native.AgentInputSubject("infra", "ses_holder", native.AgentInputInstruction)
		if err != nil {
			t.Fatal(err)
		}
	}
	lease := rolelease.Lease{Generation: 1, Role: testRole, Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 1, Count: 4}, Side: rolelease.SideListener,
		Holder:   &rolelease.Holder{Session: "ses_holder", ClientInstanceID: "holder-process", LivePushContext: strings.Repeat("c", 64), ClaimedAt: rolelease.RecordTime(time.Now().UTC())},
		Projects: map[string]rolelease.ProjectState{"INFRA": {StreamID: testStream}},
	}}
	r.leaseKey, err = lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	r.apply(t, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.CreateOp(r.leaseKey, encoded)))
	body := []byte(`{"event_id":"e-1","source":"agent","source_event_id":"se-1","source_session":"ses_02sender","topic":"notifications.role.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581000,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`)
	_, record, admission := admitEngineSend(t, r.bucket, rolelease.CanonicalSend{
		PublicationID: "publication-one", OriginSubject: origin, StatedSender: native.StatedSender(body),
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteListener, Caller: &caller,
		Role: testRole, Project: "INFRA", Envelope: body, CreatedAt: time.Now().UTC(),
	}, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	r.apply(t, admission)
	publish, err := rolelease.SendCopy(record, testStream, 0)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.mail.Publish(r.ctx, publish)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := r.mail.Get(r.ctx, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if copy.Sequence != 1 || ack.Duplicate {
		t.Fatalf("initial role copy = %+v, %+v", copy, ack)
	}
	classified, originErr := native.ReadOrigin(copy.Subject, pendingHeader(copy.Headers, native.HeaderOriginSubject), pendingHeader(copy.Headers, native.HeaderOriginProject), "ses_holder")
	if reason.Kind == native.AgentInputRefused {
		var refusal *native.AgentInputRefusal
		if !errors.As(originErr, &refusal) || refusal.Case != "role_mailbox" {
			t.Fatalf("stored agent-input origin classification = %+v, %v", classified, originErr)
		}
	} else if originErr != nil || classified.AgentInput != nil || classified.Subject != origin {
		t.Fatalf("generic stored origin classification = %+v, %v", classified, originErr)
	}
	stored, err := rolelease.VerifyRoleCopy(record, ack, copy)
	if err != nil {
		t.Fatal(err)
	}
	index, err := rolelease.IndexWrite(r.key, record, stored)
	if err != nil {
		t.Fatal(err)
	}
	r.apply(t, index)
	indexed, err := r.bucket.Get(r.ctx, index.Ops[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	read, _ := r.record(t)
	_, mark, err := rolelease.MarkStored(r.key, read, stored, indexed, strings.Repeat("d", 32))
	if err != nil {
		t.Fatal(err)
	}
	r.apply(t, mark)
	read, record = r.record(t)
	held, err := rolelease.ReadRoleRecord(r.ctx, r.bucket, 1, record.Role)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := rolelease.ReadOwner(r.ctx, r.bucket, held, r.key, read)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := rolelease.AnswerSendRetry(r.key, read, rolelease.SendRetry{Projects: []string{"INFRA"}, Lease: held, Owner: owner}, time.Now().UTC())
	if err != nil || answer.Step != rolelease.RetryPersistAnswer || answer.Write == nil {
		t.Fatalf("anchor stored admission answer = %+v, %v", answer, err)
	}
	r.apply(t, *answer.Write)
	if !wakePending {
		read, record = r.record(t)
		wake, err := rolelease.RoleWake(record, bus.LegionWakeTopic, []byte(`{"wake":true}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.notes.Publish(r.ctx, wake); err != nil {
			t.Fatal(err)
		}
		_, clear, err := rolelease.ClearWake(r.key, read)
		if err != nil {
			t.Fatal(err)
		}
		r.apply(t, clear)
	}
	_, r.original = r.record(t)
	entry, lease := r.lease(t)
	scan, err := rolelease.NewPrefixScan(lease, "INFRA", copy.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := (rolelease.ReadCaller{Projects: []string{"INFRA"}}).Scope()
	if err != nil {
		t.Fatal(err)
	}
	decision, err := rolelease.DecideRefusal(rolelease.LeaseRead{Key: r.leaseKey, Found: true, Entry: entry}, rolelease.RefusalRequest{
		Receipt: rolelease.ReceiptRequest{Session: "ses_holder", ClientInstanceID: "holder-process", Pair: rolelease.Pair{Generation: 1, Count: 4},
			Scope: scope, Project: "INFRA", PublicationID: r.original.PublicationID, Sequence: copy.Sequence},
		Reason: reason.Kind,
	}, rolelease.CopyEvidence{Stored: &copy, Record: &r.original}, scan)
	if err != nil || decision.Outcome != rolelease.ReceiptRefusalInstalled || decision.Credit || decision.Write == nil {
		t.Fatalf("canonical refusal install = %+v, %v", decision, err)
	}
	r.apply(t, *decision.Write)
	_, r.installed = r.lease(t)
	slot := r.installed.Active.Projects["INFRA"].Pending
	if slot == nil || slot.Refusal == nil || slot.Refusal.Reason != reason.Kind || slot.Refusal.Holder != "ses_holder" || slot.Refusal.Pair != (rolelease.Pair{Generation: 1, Count: 4}) {
		t.Fatalf("stored refusal install = %+v", slot)
	}
	r.refusal = *slot.Refusal
	r.want = native.DeadLetter{
		Form:             native.DeadLetterFormRole,
		Identity:         native.DeadLetterCopyIdentity{MailboxSubject: "notifications.envoy.mailbox.role.INFRA.reviewer", MailboxSeq: 1},
		Recipient:        native.DeadLetterRecipient{Project: "INFRA", Role: "reviewer"},
		DeadLetterHolder: &native.DeadLetterHolder{Holder: "ses_holder", HolderGeneration: 1, HolderEpoch: 4},
		MailboxStreamID:  testStream, Reason: reason,
		SenderRouting: native.DeadLetterSenderRouting{SessionID: testSession, Subject: "notifications.envoy.kept.session.INFRA.ses_02sender"},
	}
}

func (r *pendingNATSRig) record(t *testing.T) (rolelease.Entry, rolelease.SendRecord) {
	t.Helper()
	entry, err := r.bucket.Get(r.ctx, r.key)
	if err != nil {
		t.Fatal(err)
	}
	record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
	if err != nil || entry.Deleted || record.Send == nil {
		t.Fatalf("stored admission = %+v, %v", record, err)
	}
	return entry, *record.Send
}

func (r *pendingNATSRig) lease(t *testing.T) (rolelease.Entry, rolelease.Lease) {
	t.Helper()
	entry, err := r.bucket.Get(r.ctx, r.leaseKey)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
	if err != nil || entry.Deleted || lease.Active == nil {
		t.Fatalf("stored Active lease = %+v, %v", lease, err)
	}
	return entry, lease
}

func (r *pendingNATSRig) raw(t *testing.T, stream int, sequence uint64) *jetstream.RawStreamMsg {
	t.Helper()
	stored, err := r.streams[stream].GetMsg(r.ctx, sequence)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func (r *pendingNATSRig) letter(t *testing.T, sequence uint64) *jetstream.RawStreamMsg {
	t.Helper()
	stored := r.raw(t, 2, sequence)
	letter, err := native.DecodeDeadLetter(stored.Data)
	if err != nil || stored.Subject != "notifications.envoy.deadletter.r.INFRA.reviewer" || !reflect.DeepEqual(letter, r.want) {
		t.Fatalf("actual JetStream dead letter = %+v, %v; want %+v", letter, err, r.want)
	}
	return stored
}

func (r *pendingNATSRig) heldPass(t *testing.T, sequence uint64, observe func()) {
	t.Helper()
	held := r.proxy.WithholdPublishAck(bus.Stream, sequence)
	defer held.Release()
	answered := make(chan error, 1)
	go func() { answered <- r.engine.Pass(r.ctx) }()
	select {
	case <-held.Held():
	case err := <-answered:
		t.Fatalf("Engine.Pass answered before notification %d was stored with its acknowledgement held: %v", sequence, err)
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	}
	observe()
	held.Release()
	if err := testwait.Receive(t, "Engine.Pass after the actual publication acknowledgement", answered); err != nil {
		t.Fatal(err)
	}
}

func (r *pendingNATSRig) complete(t *testing.T) {
	t.Helper()
	_, lease := r.lease(t)
	state := lease.Active.Projects["INFRA"]
	if state.Handled != 1 || state.Floor != 0 || state.Pending != nil || lease.Active.Pair != r.installed.Active.Pair || !reflect.DeepEqual(lease.Active.Holder, r.installed.Active.Holder) {
		t.Fatalf("completed real-store refusal lease = %+v", lease)
	}
	_, record := r.record(t)
	want := r.original
	want.State, want.WakePending, want.WakeID = rolelease.SendSettled, false, ""
	want.Decision = pendingTestDecision(*r.installed.Active.Projects["INFRA"].Pending)
	if !reflect.DeepEqual(record, want) {
		t.Fatalf("settled real admission = %+v; want %+v", record, want)
	}
	r.letter(t, 1)
	wake := r.raw(t, 2, 2)
	if wake.Subject != bus.LegionWakeTopic || wake.Header.Get(native.HeaderNatsMsgID) != r.original.WakeID {
		t.Fatalf("actual wake = %+v", wake)
	}
	r.notice(t, 3)
	original := r.raw(t, 1, 1)
	before := r.tails(t)
	if before[1] != 1 || before[2] != 3 {
		t.Fatalf("actual stream tails = %v; want one payload, one dead letter, one wake and one notice", before)
	}
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatal(err)
	}
	if after := r.tails(t); after != before || !reflect.DeepEqual(r.raw(t, 1, 1), original) {
		t.Fatalf("replayed completed Engine.Pass changed storage: before=%v after=%v", before, after)
	}
}

func (r *pendingNATSRig) notice(t *testing.T, sequence uint64) {
	t.Helper()
	stored := r.raw(t, 2, sequence)
	letter, err := rolenotice.DecodeSenderNotice(stored.Subject, stored.Data)
	id := "role-expired:publication-one:" + r.refusal.Nonce
	if err != nil || stored.Subject != "notifications.envoy.kept.session.INFRA.ses_02sender" || stored.Header.Get(native.HeaderNatsMsgID) != id ||
		letter.EventID != id || letter.DedupeKey != id || letter.SourceEventID != "e-1" || letter.Topic != "notifications.agent.ses_02sender" {
		t.Fatalf("actual sender notice = %+v, %v", letter, err)
	}
}

func (r *pendingNATSRig) tails(t *testing.T) [3]uint64 {
	t.Helper()
	var tails [3]uint64
	for i, stream := range r.streams {
		info, err := stream.Info(r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		tails[i] = info.State.LastSeq
		if i != 0 && info.State.Msgs != info.State.LastSeq {
			t.Fatalf("fixture lost retained messages in %s: %+v", info.Config.Name, info.State)
		}
	}
	return tails
}

func TestPendingDrainNATSCanonicalRefusal(t *testing.T) {
	for _, reason := range []native.DeadLetterReason{
		{Kind: "agent_input_refused", Case: "role_mailbox"},
		{Kind: "unsupported_input"},
	} {
		t.Run(reason.Kind, func(t *testing.T) {
			r := newPendingNATSRig(t, reason, true)
			before, _ := r.lease(t)
			r.heldPass(t, 1, func() {
				stored := r.letter(t, 1)
				if got := stored.Header.Get(native.HeaderNatsExpectedLastSubjectSequence); got != "0" {
					t.Fatalf("actual dead-letter predecessor = %q, want 0", got)
				}
				entry, lease := r.lease(t)
				_, record := r.record(t)
				if entry.Revision != before.Revision || !reflect.DeepEqual(lease, r.installed) || !reflect.DeepEqual(record, r.original) {
					t.Fatalf("unacknowledged dead letter allowed position/record progress: lease=%+v record=%+v", lease, record)
				}
			})
			_, lease := r.lease(t)
			state := lease.Active.Projects["INFRA"]
			_, record := r.record(t)
			if state.Handled != 1 || state.Pending == nil || !reflect.DeepEqual(state.Pending.Refusal, &r.refusal) || record.State != rolelease.SendStored || record.WakePending || r.tails(t)[2] != 2 {
				t.Fatalf("first pass failed the wake-before-notice barrier: state=%+v record=%+v", state, record)
			}
			r.heldPass(t, 3, func() {
				r.notice(t, 3)
				_, lease := r.lease(t)
				_, record := r.record(t)
				state := lease.Active.Projects["INFRA"]
				if state.Handled != 1 || state.Pending == nil || !reflect.DeepEqual(state.Pending.Refusal, &r.refusal) || record.State != rolelease.SendStored || record.WakePending {
					t.Fatalf("unacknowledged sender notice allowed clear/settlement: state=%+v record=%+v", state, record)
				}
			})
			r.complete(t)
		})
	}
}

func TestPendingDrainNATSRejectsValidWrongCase(t *testing.T) {
	r := newPendingNATSRig(t, native.DeadLetterReason{Kind: "agent_input_refused", Case: "role_mailbox"}, false)
	wrong := r.want
	wrong.Reason.Case = "other_session"
	body, err := native.EncodeDeadLetter(wrong)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := native.DecodeDeadLetter(body); err != nil || !reflect.DeepEqual(decoded, wrong) {
		t.Fatalf("wrong-case control must be a valid shared record: %+v, %v", decoded, err)
	}
	publish := rolelease.NewPublish(rolelease.WriteDeadLetter, "notifications.envoy.deadletter.r.INFRA.reviewer", "", nil, body).WithExpectedLastSubjectSequence(0)
	if _, err := r.notes.Publish(r.ctx, publish); err != nil {
		t.Fatal(err)
	}
	before := r.tails(t)
	entry, installed := r.lease(t)
	for range 2 {
		if err := r.engine.Pass(r.ctx); !errors.Is(err, rolelease.ErrRecordState) {
			t.Fatalf("valid same-copy wrong-case dead letter must refuse progress: %v", err)
		}
		after, lease := r.lease(t)
		_, record := r.record(t)
		if after.Revision != entry.Revision || !reflect.DeepEqual(lease, installed) || !reflect.DeepEqual(record, r.original) || r.tails(t) != before {
			t.Fatalf("valid wrong-case dead letter authorized progress: lease=%+v record=%+v", lease, record)
		}
	}
}

func TestPendingDrainNATSReusesDeadLetterAfterLostAcknowledgement(t *testing.T) {
	r := newPendingNATSRig(t, native.DeadLetterReason{Kind: "agent_input_refused", Case: "role_mailbox"}, true)
	held := r.proxy.WithholdPublishAck(bus.Stream, 1)
	defer held.Release()
	answered := make(chan error, 1)
	go func() { answered <- r.engine.Pass(r.ctx) }()
	select {
	case <-held.Held():
	case err := <-answered:
		t.Fatalf("Engine.Pass answered before its actual dead-letter store: %v", err)
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	}
	stored := r.letter(t, 1)
	_, lease := r.lease(t)
	if !reflect.DeepEqual(lease, r.installed) {
		t.Fatalf("withheld dead-letter answer allowed lease progress: %+v", lease)
	}
	old := r.conn
	r.proxy.Cut()
	r.stop()
	if err := testwait.Receive(t, "the connection-bound pass whose stored dead-letter answer was lost", answered); err == nil {
		t.Fatal("interrupted Engine.Pass unexpectedly succeeded")
	}
	r.driver.Invalidate()
	if old.Stats().Reconnects != 0 {
		t.Fatal("interrupted physical storage connection reconnected")
	}
	_, lease = r.lease(t)
	_, record := r.record(t)
	if !reflect.DeepEqual(lease, r.installed) || !reflect.DeepEqual(record, r.original) || r.tails(t)[2] != 1 {
		t.Fatalf("lost publication answer authorized progress: lease=%+v record=%+v", lease, record)
	}
	r.start(t, r.url)
	if r.conn == old {
		t.Fatal("new serving attempt reused the interrupted physical connection")
	}
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatal(err)
	}
	if r.tails(t)[2] != 2 {
		t.Fatal("resumed wake-before-notice pass stored another dead letter or an early notice")
	}
	if err := r.engine.Pass(r.ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.raw(t, 2, 1), stored) {
		t.Fatal("new attempt replaced the actual original dead letter")
	}
	r.complete(t)
}
