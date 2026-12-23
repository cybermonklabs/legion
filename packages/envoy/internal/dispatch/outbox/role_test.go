package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testnatsstream"
)

const roleHolder = "role-holder"

type heldRoles struct{ roles.Windows }

func (heldRoles) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: roleHolder}, nil
}

func (r heldRoles) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{SelfSubscribed: true, UpdatedAt: r.Now().UnixMilli()}, nil
}

func (heldRoles) LastSeen(string) int64 { return 0 }

func withHeldRoles(deps Deps) Deps {
	held := heldRoles{Windows: roles.Windows{Now: roleRigNow}}
	deps.RoleClaims, deps.Sessions = held, held
	return deps
}

var errRoleBucketUnreachable = errors.New("the role bucket is unreachable")

type unreadableRoleClaims struct{}

func (unreadableRoleClaims) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{}, errRoleBucketUnreachable
}

func (unreadableRoleClaims) ReleaseExpiredRoleClaim(context.Context, string, string, time.Duration) (envoystore.ExpiredRoleClaimRelease, error) {
	return envoystore.ExpiredRoleClaimMissing, nil
}

type roleRig struct {
	url      string
	client   *bus.Client
	conn     *natsgo.Conn
	registry *envoystore.Registry
	sessions *session.SessionRegistry
	database *store.Store
	broker   *events.Broker
}

func newRoleRig(t *testing.T) *roleRig {
	t.Helper()
	return newRoleRigWithAckClock(t, nil)
}

func newRoleRigWithAckClock(t *testing.T, acknowledgement *clocktest.Fake) *roleRig {
	t.Helper()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	var clientOptions []bus.ConnectOption
	if acknowledgement != nil {
		clientOptions = append(clientOptions, bus.WithPublishAcknowledgementClock(acknowledgement))
	}
	client, err := bus.Connect([]string{url}, clientOptions...)
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return newRoleRigOn(t, url, client, testnats.Connect(t, url))
}

func expireForwardAck(t *testing.T, ack *clocktest.Fake) {
	t.Helper()
	deadline := ack.Now().Add(roleForwardAckTimeout)
	ack.AwaitArmedAt(t, "the forward's acknowledgement deadline", deadline)
	crossDeadline(ack, deadline, func() {
		ack.AwaitArmedAt(t, "the forward still waiting one tick before its acknowledgement deadline", deadline)
	})
}

func crossDeadline(fake *clocktest.Fake, deadline time.Time, before func()) {
	fake.Set(deadline.Add(-time.Nanosecond))
	before()
	fake.Set(deadline)
}

func roleRigNow() time.Time { return fixtureTime }

func newRoleRigOn(t *testing.T, url string, client *bus.Client, conn *natsgo.Conn) *roleRig {
	t.Helper()
	bustest.Fixture(conn)
	registry := listenertest.OpenRoleRegistry(t, conn)
	sessions := listenertest.OpenSessionRegistry(t, conn, session.WithSessionClock(roleRigNow))
	return &roleRig{url: url, client: client, conn: conn, registry: registry, sessions: sessions,
		database: storetest.Open(t), broker: events.NewBroker()}
}

func (r *roleRig) deps() Deps {
	return r.depsJudgedBy(roles.Windows{})
}

func (r *roleRig) depsJudgedBy(windows roles.Windows) Deps {
	if windows.Now == nil {
		windows.Now = roleRigNow
	}
	holders := roles.NewBuckets(r.client, windows)
	return Deps{Store: r.database, Publisher: r.client, Broker: r.broker, RoleClaims: holders, Sessions: holders,
		KeptLanes: r.client}
}

func (r *roleRig) claim(t *testing.T, role, holder string, entry session.SessionEntry) {
	t.Helper()
	if err := r.claimUnder(role, holder, entry); err != nil {
		t.Fatal(err)
	}
}

func (r *roleRig) claimRegisteredAt(t *testing.T, role, holder string, age time.Duration) {
	t.Helper()
	if _, _, err := r.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	record, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, UpdatedAt: roleRigNow().Add(-age).UnixMilli()})
	if err != nil {
		t.Fatalf("encode the record of %s: %v", holder, err)
	}
	kv, err := r.sessionBucket(t)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := kv.Put(holder, record); err != nil {
		t.Fatalf("register %s as last seen %s ago: %v", holder, age, err)
	}
}

func (r *roleRig) sessionBucket(t *testing.T) (natsgo.KeyValue, error) {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js.KeyValue(bus.SessionBucket)
}

func (r *roleRig) roleClaim(t *testing.T, role string) envoystore.RoleClaim {
	t.Helper()
	claim, err := r.registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim
}

func (r *roleRig) countingDeps(t *testing.T) (Deps, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	deps := r.deps()
	deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
		"Destinations of an outbox publish attempt that were not reached")
	deps.RoleForwardsHeld = registry.NewCounter("envoy_dispatch_outbox_role_forwards_held_total",
		"Role forwards a holder's resolution held pending with nothing sent")
	return deps, registry
}

func failureReasons(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return response.Body.String()
}

func (r *roleRig) routedEvent(t *testing.T, key, role string, actor model.Actor) model.Event {
	t.Helper()
	return routedEvent(t, r.database, r.broker, key, role, actor)
}

func routedEvent(t *testing.T, database *store.Store, broker *events.Broker, key, role string, actor model.Actor) model.Event {
	t.Helper()
	return routedEvents(t, database, broker, key, role, actor, 1)[0]
}

func routedEvents(t *testing.T, database *store.Store, broker *events.Broker, key, role string, actor model.Actor, count int) []model.Event {
	t.Helper()
	route := "role:" + role
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	var number int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) + 1 from issues`).Scan(&number); err != nil {
		t.Fatalf("number the issue: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TT', $2, 'Routed', $3, '{"kind":"user","id":"alice"}', 'U')
	`, key, number, route); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
	written := make([]model.Event, 0, count)
	for index := range count {
		written = append(written, model.Event{
			IssueKey: new(key), Type: "message.created", Actor: actor,
			Payload: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-%04x-%012d", 0x9c1e+index, number), IssueKey: new(key), Body: "for the role"},
		})
	}
	return appendEvents(t, database, broker, written...)
}

func (r *roleRig) silent(t *testing.T, subject string) {
	t.Helper()
	arrived := subscribe(t, r.conn, subject)
	t.Cleanup(func() {
		flushSubscriber(t, r.conn)
		select {
		case message := <-arrived:
			t.Errorf("%s carried %s, want nothing", subject, message.Data)
		default:
		}
	})
}

type receiver struct {
	subject  string
	mu       sync.Mutex
	forwards []contracts.Envelope
	arrived  chan contracts.Envelope
	marks    markers
}

func (r *roleRig) receiver(t *testing.T, holder string) *receiver {
	t.Helper()
	recv := &receiver{subject: contracts.LegacyAgentSubject(holder), arrived: make(chan contracts.Envelope, 64)}
	sub, err := r.conn.Subscribe(recv.subject, func(msg *natsgo.Msg) {
		if recv.marks.took(msg) {
			return
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			return
		}
		recv.mu.Lock()
		recv.forwards = append(recv.forwards, item)
		recv.mu.Unlock()
		recv.arrived <- item
	})
	if err != nil {
		t.Fatalf("subscribe to %s: %v", holder, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	flushSubscriber(t, r.conn)
	return recv
}

type markers struct {
	mu    sync.Mutex
	sent  int
	taken map[string]bool
}

const markerHeader = "Envoy-Test-Marker"

func (m *markers) took(msg *natsgo.Msg) bool {
	id := msg.Header.Get(markerHeader)
	if id == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.taken == nil {
		m.taken = map[string]bool{}
	}
	m.taken[id] = true
	return true
}

func (m *markers) await(t *testing.T, client *bus.Client, subject string) {
	t.Helper()
	m.mu.Lock()
	m.sent++
	id := fmt.Sprint(m.sent)
	m.mu.Unlock()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(markerHeader, id)
	msg.Header.Set(natsgo.ExpectedStreamHdr, "no-stream-stores-a-test-marker")
	if err := client.Connection().PublishMsg(msg); err != nil {
		t.Fatalf("publish a marker to %s: %v", subject, err)
	}
	waitFor(t, fmt.Sprintf("the subscription to %s to take the marker published behind the outbox's sends", subject), func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.taken[id]
	})
}

func (r *roleRig) narrowAgentCapture(t *testing.T, holders ...string) func() {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	narrowed := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool {
		return subject == contracts.AgentTopicPrefix+">"
	})
	for _, holder := range holders {
		narrowed = append(narrowed, contracts.LegacyAgentSubject(holder))
	}
	capturing := bustest.SetStreamSubjects(t, js, narrowed)
	restore := sync.OnceFunc(func() { bustest.SetStreamSubjects(t, js, capturing.Subjects) })
	t.Cleanup(restore)
	return restore
}

func (recv *receiver) received() []contracts.Envelope {
	recv.mu.Lock()
	defer recv.mu.Unlock()
	return append([]contracts.Envelope(nil), recv.forwards...)
}

func (recv *receiver) receivedNow(t *testing.T, client *bus.Client) []contracts.Envelope {
	t.Helper()
	recv.marks.await(t, client, recv.subject)
	return recv.received()
}

func storedCopies(t *testing.T, client *bus.Client, filter string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var copies uint64
	for _, count := range info.State.Subjects {
		copies += count
	}
	return copies
}

func eventState(t *testing.T, database *store.Store, id int64) (attempts int, failure *string, destinations []string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select attempt_count, publish_error, published_destinations from events where id = $1`, id,
	).Scan(&attempts, &failure, &destinations); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return attempts, failure, destinations
}

func publishFailure(failure *string) string {
	if failure == nil {
		return "none"
	}
	return *failure
}

func settledState(t *testing.T, database *store.Store, id int64) (settled bool, state string) {
	t.Helper()
	attempts, failure, _ := eventState(t, database, id)
	published := publishedAt(t, database, id)
	return attempts != 0 || failure != nil || published != nil,
		fmt.Sprintf("attempts %d, publish error %s, published %t", attempts, publishFailure(failure), published != nil)
}

func dueNow(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update events set next_attempt_at = now() where id = $1`, id); err != nil {
		t.Fatalf("make event %d due: %v", id, err)
	}
}

func TestARoleRouteIsForwardedToASelfSubscribedHolderAndPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_self_subscribed"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	forward := testwait.Receive(t, "the holder's forward", recv.arrived)
	if forward.Topic != contracts.RoleTopicPrefix+role || forward.DedupeKey != contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID) ||
		forward.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the holder received topic %q dedupe key %q event id %q, want the role forward of event %d",
			forward.Topic, forward.DedupeKey, forward.EventID, event.ID)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event was not published though the stream stored its forward")
	}
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if attempts != 0 || failure != nil || !strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix+role) {
		t.Fatalf("attempt_count %d, publish_error %v, published_destinations %v: want no attempt, no error and the role route recorded",
			attempts, failure, destinations)
	}
	if got := len(recv.receivedNow(t, rig.client)); got != 1 {
		t.Fatalf("the holder received %d forwards, want the one", got)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 1 {
		t.Fatalf("the stream holds %d copies of the forward on %s, want one", copies, contracts.LegacyAgentSubject(holder))
	}
}

func TestARoleRouteToAHolderWithAServingPortIsPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_serving"
	rig.claim(t, role, holder, session.SessionEntry{Port: 40123})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event was not published on the stream's acknowledgement: attempt_count %d, publish_error %v", attempts, failure)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 1 {
		t.Fatalf("the stream holds %d copies of the forward, want one", copies)
	}
}

func TestARoleRouteToAHolderWithNoServingPortIsPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_consumer_delivery"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.claim(t, role, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, alice)
	second := rig.laterEvent(t, "T-1", alice)

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	for _, event := range []model.Event{first, second} {
		attempts, failure, destinations := eventState(t, rig.database, event.ID)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("event %d was not published: attempt_count %d, publish_error %v", event.ID, attempts, failure)
		}
		if attempts != 0 || failure != nil || !strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix+role) {
			t.Fatalf("event %d: attempt_count %d, publish_error %v, published_destinations %v: want no attempt, no error and the role route recorded",
				event.ID, attempts, failure, destinations)
		}
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 2 {
		t.Fatalf("the stream holds %d forwards on %s, want the owner's two", copies, contracts.LegacyAgentSubject(holder))
	}
}

func TestABatchWhoseOnlyRouteLeftIsAnUnclaimedRoleKeepsItForTheNextHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "unclaimed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.AgentTopicPrefix+">")
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	holder := holding(t, rig.deps()).instance

	first, err := scanBatch(ctx, Deps{Store: rig.database, Publisher: rig.client, Broker: rig.broker}, unfenced{}, holder)
	if err != nil {
		t.Fatalf("scan the first batch: %v", err)
	}
	want := []string{
		contracts.LegacyDispatchIssueSubject("T-1", "message.created"),
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"),
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); first.sent != 1 ||
		publishedAt(t, rig.database, event.ID) != nil || !slices.Equal(destinations, want) {
		t.Fatalf("the first batch %+v recorded %v, want one event sent to %v and the role route pending", first, destinations, want)
	}
	dueNow(t, rig.database, event.ID)

	second, err := scanBatch(ctx, rig.deps(), unfenced{}, holder)
	if err != nil {
		t.Fatalf("scan the second batch: %v", err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event whose only route left is an unclaimed role was not published")
	}
	if second.sent != 1 || second.firstID != event.ID || second.lastID != event.ID || second.published != 1 {
		t.Fatalf("the second batch = %+v, want it to keep the event for the role's next holder and publish it", second)
	}
}

func TestARoleRouteWhoseHolderIsGoneKeepsTheClaimAndIsPublished(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_gone"
	rig.claimRegisteredAt(t, role, holder, session.GoneHorizon+time.Minute)
	claimedAt := rig.roleClaim(t, role).ClaimedAt
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event was not published: attempt_count %d, publish_error %v", attempts, failure)
	}
	if claim := rig.roleClaim(t, role); claim.HolderSessionID != holder || claim.ClaimedAt != claimedAt {
		t.Fatalf("the claim after the scan is %+v, want %s's untouched, claimed at %d", claim, holder, claimedAt)
	}
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the outbox kept for its next holder", role, len(kept))
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if kept[0].Topic != contracts.RoleTopicPrefix+role || kept[0].DedupeKey != key || kept[0].EventID != key {
		t.Fatalf("the kept copy is topic %q dedupe key %q event id %q, want the envelope as its sender sent it under %q",
			kept[0].Topic, kept[0].DedupeKey, kept[0].EventID, key)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 0 {
		t.Fatalf("the stream holds %d messages on the gone holder's subject, want none: the copy was kept, not sent", copies)
	}
}

func TestARoleRouteToAnUnresponsiveHolderStaysPending(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_stale"
	rig.claimRegisteredAt(t, role, holder, session.LiveWindow+time.Minute)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event of an unresponsive holder was published")
	}
	var nextAttempt *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select next_attempt_at from events where id = $1`, event.ID).Scan(&nextAttempt); err != nil {
		t.Fatalf("read the event's next attempt: %v", err)
	}
	attempts, failure, _ := eventState(t, rig.database, event.ID)
	if attempts != 1 || nextAttempt == nil || failure == nil || !strings.Contains(*failure, "has not heartbeated") {
		t.Fatalf("attempt_count %d, next_attempt_at %v, publish_error %v: want it backed off naming the unresponsive holder", attempts, nextAttempt, failure)
	}
	if claimed, err := rig.registry.RoleHolder(role); err != nil || claimed != holder {
		t.Fatalf("the claim after the scan names %q (%v), want the unresponsive holder's kept", claimed, err)
	}
}

func TestARoleRouteIsJudgedOnTheWindowsDispatchWasGiven(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const silence = session.GoneHorizon + 30*time.Minute
	for _, tc := range []struct {
		name    string
		role    string
		holder  string
		windows roles.Windows
		pending bool
	}{
		{"the horizon the deployment raised", "reviewer", "ses_inside_raised_horizon", roles.Windows{Horizon: 3 * time.Hour}, true},
		{"the compiled windows", "scribe", "ses_past_compiled_horizon", roles.Windows{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig.claimRegisteredAt(t, tc.role, tc.holder, silence)
			claimedAt := rig.roleClaim(t, tc.role).ClaimedAt
			rig.silent(t, contracts.RoleTopicPrefix+tc.role)
			rig.silent(t, contracts.LegacyAgentSubject(tc.holder))
			event := rig.routedEvent(t, "T-"+tc.role, tc.role, model.Actor{Kind: "user", ID: "alice"})

			holding(t, rig.depsJudgedBy(tc.windows)).scan(context.Background(), unfenced{})

			published := publishedAt(t, rig.database, event.ID)
			attempts, failure, destinations := eventState(t, rig.database, event.ID)
			reached := strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix)
			switch {
			case tc.pending && published != nil:
				t.Fatalf("the event of a holder inside the raised horizon was published at %s with nothing sent; it is unresponsive, and its event waits for it", published)
			case tc.pending && (attempts != 1 || failure == nil || !strings.Contains(*failure, "unresponsive") || reached):
				t.Fatalf("attempt_count %d, publish_error %v, published_destinations %v: want it backed off naming the unresponsive holder with the role route still pending", attempts, failure, destinations)
			case !tc.pending && published == nil:
				t.Fatalf("the event of a holder past the compiled gone horizon was not published: attempt_count %d, publish_error %v", attempts, failure)
			case !tc.pending && !reached:
				t.Fatalf("published_destinations %v, want the gone holder's role route counted as reached", destinations)
			}
			if claim := rig.roleClaim(t, tc.role); claim.HolderSessionID != tc.holder || claim.ClaimedAt != claimedAt {
				t.Fatalf("the claim after the scan is %+v, want %s's untouched, claimed at %d", claim, tc.holder, claimedAt)
			}
		})
	}
}

func TestARoleRouteWhoseHolderSessionKeyExpiredKeepsTheClaimAndStaysPending(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_expired"
	rig.claimRegisteredAt(t, role, holder, session.LiveWindow+time.Minute)
	claimedAt := rig.roleClaim(t, role).ClaimedAt
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := kv.Get(holder); err != nil {
		t.Fatalf("read the session record before expiry: %v", err)
	}
	if err := js.PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{
		Subject: testnats.KVSubject(bus.SessionBucket, holder),
	}); err != nil {
		t.Fatalf("remove the expired session record: %v", err)
	}
	if _, err := kv.Get(holder); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the purged record reads %v, want key not found", err)
	}

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if published := publishedAt(t, rig.database, event.ID); published != nil {
		t.Fatalf("the event of a holder whose session key expired was published at %s with nothing sent", published)
	}
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if attempts != 1 || failure == nil || !strings.Contains(*failure, holder) {
		t.Fatalf("attempt_count %d, publish_error %v: want it backed off naming the holder", attempts, failure)
	}
	if strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
		t.Fatalf("published_destinations %v counts the role route reached, want it still pending", destinations)
	}
	if claim := rig.roleClaim(t, role); claim.HolderSessionID != holder || claim.ClaimedAt != claimedAt {
		t.Fatalf("the claim after the scan is %+v, want %s's untouched, claimed at %d", claim, holder, claimedAt)
	}
}

func TestARoleRouteWhoseHolderIsTheActorIsPublishedWithoutAForward(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_actor"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "session", ID: holder})
	if _, err := rig.database.Pool.Exec(context.Background(), `update events set notify = true where id = $1`, event.ID); err != nil {
		t.Fatalf("mark the event to notify: %v", err)
	}

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the holder's own event was not published")
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); !strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix+role) {
		t.Fatalf("published_destinations %v, want the role route counted as reached", destinations)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 0 {
		t.Fatalf("the stream holds %d forwards to the actor, want none", copies)
	}
}

func TestOneRefusedSubjectFailsOnlyItsOwnEvent(t *testing.T) {
	t.Parallel()
	const count, denied = 50, 17
	holderOf := func(index int) string { return fmt.Sprintf("ses_holder_%02d", index) }
	seed, public := testnats.User(t)
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: { allow: [\">\"], deny: [%q] } } } ]\n}\n",
		public, contracts.LegacyAgentSubject(holderOf(denied)))
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	urls := []string{url}
	environment := testnats.SeedOnly(seed)
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: environment})
	client, err := bus.Connect(urls, bus.WithEnvironment(environment))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	conn, err := testnats.AwaitConnectSeed(t, url, seed)
	if err != nil {
		t.Fatalf("connect the test's connection: %v", err)
	}
	t.Cleanup(conn.Close)
	bustest.Fixture(conn)
	rig := &roleRig{url: url, conn: conn, client: client, database: storetest.Open(t), broker: events.NewBroker()}
	rig.silent(t, contracts.RoleTopicPrefix+">")
	seedIssue(t, rig.database, "T-1", new("role:lane-00"))
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		select 'T-' || (i + 1), 'TT', i + 1, 'Routed', 'role:lane-' || lpad(i::text, 2, '0'),
		       '{"kind":"user","id":"alice"}', 'U'
		from generate_series(1, $1::int - 1) i
	`, count); err != nil {
		t.Fatalf("seed role-routed issues: %v", err)
	}
	holders := make(map[string]string, count)
	written := make([]model.Event, count)
	for i := range count {
		holders[fmt.Sprintf("lane-%02d", i)] = holderOf(i)
		key := fmt.Sprintf("T-%d", i+1)
		written[i] = model.Event{
			IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", i+1), IssueKey: new(key), Body: "for the role"},
		}
	}
	seedRoleHolders(t, client, holders)
	seeded := appendEvents(t, rig.database, rig.broker, written...)

	counter := &sendCounter{}
	deps := rig.deps()
	deps.Publisher = countingClient{Client: client, counter: counter}
	holding(t, deps).scan(context.Background(), unfenced{})

	for index, event := range seeded {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		if index == denied {
			denials := counter.forSubject(event.ID, contracts.RoleTopicPrefix+fmt.Sprintf("lane-%02d", index))
			if publishedAt(t, rig.database, event.ID) != nil || denials == 0 || attempts != denials || failure == nil ||
				!strings.Contains(*failure, bus.ErrPublishDenied.Error()) {
				t.Fatalf("the denied holder's event: published %v, attempt_count %d, publish_error %q; want one attempt per denied send (%d)",
					publishedAt(t, rig.database, event.ID) != nil, attempts, publishFailure(failure), denials)
			}
			continue
		}
		if publishedAt(t, rig.database, event.ID) == nil || attempts != 0 {
			t.Fatalf("event %d of holder %s: published %v, attempt_count %d, publish_error %v; want it published with no attempt",
				index, holderOf(index), publishedAt(t, rig.database, event.ID) != nil, attempts, failure)
		}
	}
}

func TestAForwardHeldByItsHoldersResolutionIsAWaitNotAFailure(t *testing.T) {
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_stale_counted"
	rig.claimRegisteredAt(t, role, holder, session.LiveWindow+time.Minute)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event whose role forward stayed pending was published")
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_role_forwards_held_total{holder_state="unresponsive"} 1`) {
		t.Fatalf("/metrics body = %q, want the pending forward counted a hold under its holder's state", body)
	}
	if strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{`) {
		t.Fatalf("/metrics body = %q counts a forward that sent nothing as a publish failure", body)
	}
	logged := logs.Lines(fmt.Sprintf("event_id=%d ", event.ID))
	if !strings.Contains(logged, `level=INFO msg="dispatch outbox: event waits for its role's holder"`) ||
		!strings.Contains(logged, " holder="+holder+" ") || !strings.Contains(logged, " holder_state=unresponsive ") {
		t.Fatalf("the held event logged %q, want its back-off below ERROR, naming its holder and that holder's state", logged)
	}
	if strings.Contains(logged, "level=ERROR") {
		t.Fatalf("the held event logged %q, want nothing of it at ERROR: a hold is a wait, not a failure", logged)
	}
}

func TestAForwardTheStreamDidNotAcknowledgeIsCountedUnanswered(t *testing.T) {
	t.Parallel()
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	const role, holder = "reviewer", "ses_unacknowledged"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.narrowAgentCapture(t)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	topicAck := make(chan topicAnswer, 1)
	deps.Publisher = reportTopicAck{Publisher: rig.client, result: topicAck}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outbox := holding(t, deps)
	done := make(chan struct{})
	go func() { defer close(done); outbox.scan(ctx, unfenced{}) }()
	awaitTopicAck(t, topicAck, contracts.DispatchIssueSubject("TT", "T-1", event.Type))
	expireForwardAck(t, ack)
	testwait.Receive(t, "the scan after its forward acknowledgement deadline", done)

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event whose role forward the stream did not acknowledge was published")
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="unanswered"} 1`) {
		t.Fatalf("/metrics body = %q, want the forward the stream did not acknowledge counted unanswered", body)
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a forward NATS took as a publish failure", body)
	}
}

type reportTopicAck struct {
	Publisher
	result chan<- topicAnswer
}

type topicAnswer struct {
	topic string
	err   error
}

func (p reportTopicAck) WindowUntil(deadline func() time.Time) bus.Sender {
	return reportedTopicWindow{Sender: p.Publisher.WindowUntil(deadline), result: p.result}
}

type reportedTopicWindow struct {
	bus.Sender
	result chan<- topicAnswer
}

func (w reportedTopicWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	if _, legacy, _ := contracts.IssueEventKey(item.Topic); legacy {
		return answer
	}
	relayed := make(chan error, 1)
	go func() {
		err := <-answer
		relayed <- err
		select {
		case w.result <- topicAnswer{topic: item.Topic, err: err}:
		default:
		}
	}()
	return relayed
}

func awaitTopicAck(t *testing.T, result <-chan topicAnswer, projectTopic string) {
	t.Helper()
	answer := testwait.Receive(t, "the stream acknowledging both issue subjects before the forward's deadline", result)
	if answer.topic != projectTopic {
		t.Fatalf("the wait ended on the stream's answer to %s, want its answer to %s, the issue subject sent last", answer.topic, projectTopic)
	}
	if answer.err != nil {
		t.Fatalf("publish to the issue subjects: %v", answer.err)
	}
}

func TestARoleForwardAFullStreamRefusesIsCountedFailedAndRetried(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{MaxBytes: limit})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
	const role, holder = "reviewer", "ses_stream_full"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	bustest.FillStream(t, client)

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event whose role forward the full stream refused was published: nothing will send it again, and the stream holds no copy for the holder's consumer")
	}
	attempts, failure, _ := eventState(t, rig.database, event.ID)
	if attempts != 1 {
		t.Errorf("attempt_count = %d, want the refused attempt counted once so the event is retried", attempts)
	}
	if failure == nil || !strings.Contains(*failure, bus.ErrStreamFull.Error()) {
		t.Errorf("publish_error = %v, want it naming %v", failure, bus.ErrStreamFull)
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 2`) {
		t.Fatalf("/metrics body = %q, want both sends the full stream refused counted failures", body)
	}
	if strings.Contains(body, `reason="refused"`) {
		t.Fatalf("/metrics body = %q counts a full stream's refusal as a destination's permanent refusal, which is recorded refused and never sent again", body)
	}

	if err := client.JS().PurgeStream(bus.Stream); err != nil {
		t.Fatalf("purge the stream: %v", err)
	}
	dueNow(t, rig.database, event.ID)

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event was not published by the retry that ran once the stream had room")
	}
	if copies := storedCopies(t, client, contracts.LegacyAgentSubject(holder)); copies != 1 {
		t.Errorf("the stream holds %d copies on %s, want the one copy the holder's consumer delivers",
			copies, contracts.LegacyAgentSubject(holder))
	}
}

func TestARoleForwardAnotherStreamWouldStoreStaysPending(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newRoleRigWithAckClock(t, clocktest.New(time.Time{}))
	const role, holder = "reviewer", "ses_wrong_stream"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	const topic = "notifications.dispatch.issue.T-1.message.created"
	if _, err := rig.database.Pool.Exec(ctx,
		`update events set published_destinations = array[$2::text] where id = $1`, event.ID, topic,
	); err != nil {
		t.Fatalf("record the event's topic reached: %v", err)
	}

	js := rig.client.JS()
	subject := contracts.LegacyAgentSubject(holder)
	bustest.RemoveStream(t, js)
	const other = "OTHER_ROLE_FORWARDS"
	bustest.TakeSubjectsInto(t, rig.client.Connection(), other, []string{subject})

	deps := rig.deps()
	instance := holding(t, deps).instance
	scan := func() batchResult {
		t.Helper()
		result, err := scanBatch(ctx, deps, unfenced{}, instance)
		if err != nil {
			t.Fatalf("scan the outbox: %v", err)
		}
		return result
	}
	first := scan()
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if first.sent != 1 || publishedAt(t, rig.database, event.ID) != nil || attempts != 1 ||
		!strings.Contains(publishFailure(failure), fmt.Sprintf("expected stream %q", bus.Stream)) ||
		!slices.Equal(destinations, []string{topic}) {
		t.Fatalf("after the wrong-stream forward: batch %+v, attempt_count %d, publish_error %q, published_destinations %v; want one attempted forward pending with the expected-stream refusal",
			first, attempts, publishFailure(failure), destinations)
	}
	info, err := js.StreamInfo(other)
	if err != nil {
		t.Fatalf("read %s after the refused forward: %v", other, err)
	}
	if info.State.Msgs != 0 {
		t.Fatalf("%s stored %d messages after the refused forward, want none", other, info.State.Msgs)
	}

	bustest.RemoveStreamNamed(t, js, other)
	bustest.ProvisionStream(t, []string{rig.url}, testnatsstream.Settings{})
	dueNow(t, rig.database, event.ID)
	if retry := scan(); retry.sent != 1 || publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("after restoring %s: batch %+v; want one forward and the event published", bus.Stream, retry)
	}
	if count := storedCopies(t, rig.client, subject); count != 1 {
		t.Fatalf("%s stores %d forwards on %s, want one", bus.Stream, count, subject)
	}
	message, err := js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the stored forward on %s: %v", subject, err)
	}
	if got := envelopeEventID(t, message.Data); got != event.ID {
		t.Fatalf("stored forward carries event %d, want %d", got, event.ID)
	}
}

func seedHeldRoleFallbackCopy(ctx context.Context, t *testing.T, deps Deps, role string) string {
	t.Helper()
	route := "role:" + role
	seedIssue(t, deps.Store, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, deps.Store, "T-1", alice, "@s1 are you there?", nil)
	appendEvent(t, deps.Store, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf("s1"),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new("s1"),
		},
	})
	seedMentionDelivery(t, deps.Store, commentID, "s1", "resumed")
	holding(t, deps).scan(ctx, unfenced{})
	if held := readHeldCopy(t, deps.Store, commentID, contracts.RoleTopicPrefix+role); held.settled {
		t.Fatalf("the scan left the role route's held copy %+v, want it unsettled for the pass", held)
	}
	if _, err := deps.Store.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed' where comment_id = $1
	`, commentID); err != nil {
		t.Fatalf("fail the resend: %v", err)
	}
	return commentID
}

func seedHeldRoleFallbackCopyMentioningTwo(
	ctx context.Context, t *testing.T, deps Deps, role, first, second, secondOutcome string,
) string {
	t.Helper()
	route := "role:" + role
	seedIssue(t, deps.Store, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	body := "@" + first + " @" + second + " are you there?"
	commentID := seedComment(t, deps.Store, "T-1", alice, body, nil)
	appendEvent(t, deps.Store, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: body,
				Mentions: append(mentionOf(first), mentionOf(second)...),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(first),
		},
	})
	seedMentionDelivery(t, deps.Store, commentID, first, "resumed")
	seedMentionDelivery(t, deps.Store, commentID, second, secondOutcome)
	holding(t, deps).scan(ctx, unfenced{})
	if held := readHeldCopy(t, deps.Store, commentID, contracts.RoleTopicPrefix+role); held.settled {
		t.Fatalf("the scan left the role route's held copy %+v, want it unsettled for the pass", held)
	}
	if _, err := deps.Store.Pool.Exec(ctx, `
		update comment_deliveries set state = 'failed' where comment_id = $1 and target = $2
	`, commentID, "session:"+first); err != nil {
		t.Fatalf("fail the resend: %v", err)
	}
	return commentID
}

func TestAHeldCopyOfARoleRouteReachesTheRolesHolder(t *testing.T) {
	t.Parallel()
	const role = "reviewer"
	roleTopic := contracts.RoleTopicPrefix + role

	t.Run("the holder is forwarded the copy", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		database := storetest.Open(t)
		publisher := &recordingPublisher{}
		deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()})
		commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)

		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

		held := readHeldCopy(t, database, commentID, roleTopic)
		if !held.published || !held.settled || held.attempts != 0 {
			t.Fatalf("the role route's held copy is attempts=%d settled=%v published=%v, want it published by the one pass",
				held.attempts, held.settled, held.published)
		}
		var forwarded []contracts.Envelope
		for _, item := range publisher.all() {
			if item.Topic == roleTopic {
				forwarded = append(forwarded, item)
			}
		}
		if len(forwarded) != 1 {
			t.Fatalf("the pass sent %v, want the held copy forwarded once to %s's holder", topicsOf(publisher.all()), role)
		}
		if !strings.HasPrefix(forwarded[0].DedupeKey, contracts.RoleForwardDedupePrefix) {
			t.Fatalf("the forwarded copy's dedupe key is %q, want a role forward's", forwarded[0].DedupeKey)
		}
	})

	t.Run("a role nobody claims keeps the copy for the role's next holder", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		database := storetest.Open(t)
		publisher := &keepRecorder{}
		deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(),
			RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
		commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)

		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

		held := readHeldCopy(t, database, commentID, roleTopic)
		if !held.settled || !held.published || held.attempts != 0 {
			t.Fatalf("the held copy of an unclaimed role is attempts=%d settled=%v published=%v, want it settled by the keep's acknowledgement",
				held.attempts, held.settled, held.published)
		}
		kept := publisher.keeps()
		if len(kept) != 1 {
			t.Fatalf("the pass made %d kept publishes, want the one copy kept for %s's next holder: %+v", len(kept), role, kept)
		}
		if kept[0].subject != bus.KeptRoleSubject(role) || kept[0].item.Topic != roleTopic {
			t.Fatalf("the keep went to %q with topic %q, want %q with the role's own topic",
				kept[0].subject, kept[0].item.Topic, bus.KeptRoleSubject(role))
		}
		if want := bus.KeptMsgID(kept[0].item.DedupeKey, role); kept[0].msgID != want {
			t.Fatalf("the keep was made under %q, want %q, the id every writer of the lane keeps it under", kept[0].msgID, want)
		}
	})
}

func TestAFallbackPassForwardsARoleCopyToItsOwnMentionedHolderUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder, target = "reviewer", "s1", "session:s1"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	deps := rig.deps()
	commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)

	bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

	held := readHeldCopy(t, rig.database, commentID, contracts.RoleTopicPrefix+role)
	if !held.published || !held.settled || held.attempts != 0 {
		t.Fatalf("the role route's held copy is attempts=%d settled=%v published=%v, want it forwarded to %s by the one pass",
			held.attempts, held.settled, held.published, holder)
	}
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 {
		t.Fatalf("%s was sent %d copies, want the held one: %+v", holder, len(forwards), forwards)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	if forwards[0].DedupeKey != want {
		t.Fatalf("the copy forwarded to %s is keyed %q, want the mention's own key %q, which its host drops",
			holder, forwards[0].DedupeKey, want)
	}
	if strings.HasPrefix(forwards[0].DedupeKey, contracts.RoleForwardDedupePrefix) {
		t.Fatalf("the copy forwarded to the session its own mention names carries %q, want no role forward's prefix",
			forwards[0].DedupeKey)
	}
}

func TestAKeptFallbackCopyHandedToItsOwnMentionedHolderCarriesTheMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder, target = "reviewer", "s1", "session:s1"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	commentID := seedHeldRoleFallbackCopy(ctx, t, rig.deps(), role)
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true})
	})

	bareOutbox(rig.publisherOn(publisher), holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	held := readHeldCopy(t, rig.database, commentID, contracts.RoleTopicPrefix+role)
	if !held.published || !held.settled || held.attempts != 0 {
		t.Fatalf("the role route's held copy is attempts=%d settled=%v published=%v, want it kept and settled by the one pass",
			held.attempts, held.settled, held.published)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	handed := handedNow(t, recv, "the copy kept for a role its own mentioned session claimed under the keep")
	if handed.DedupeKey != want {
		t.Fatalf("the handover carried %q to %s, want the mention's own key %q, which its host drops",
			handed.DedupeKey, holder, want)
	}
	if strings.HasPrefix(handed.DedupeKey, contracts.RoleForwardDedupePrefix) {
		t.Fatalf("the copy handed to the session its own mention names carries %q, want no role forward's prefix",
			handed.DedupeKey)
	}
	subject := contracts.LegacyAgentSubject(holder)
	stored := storedMsgIDs(t, rig.conn, subject)
	if len(stored) != 1 || stored[0] != bus.ForwardMsgID(want, subject) {
		t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
			stored, subject, bus.ForwardMsgID(want, subject))
	}
}

func TestARoleCopyToTheHolderWhoseOwnMentionFailedCarriesTheMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder, target = "reviewer", "s1", "session:s1"
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	deps := rig.deps()
	route := "role:" + role
	seedIssue(t, deps.Store, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, deps.Store, "T-1", alice, "@s1 are you there?", nil)
	appendEvent(t, deps.Store, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf(holder),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(holder),
		},
	})
	seedMentionDelivery(t, deps.Store, commentID, holder, "failed")

	holding(t, deps).scan(ctx, unfenced{})

	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 {
		t.Fatalf("%s was sent %d copies, want the route's one copy: %+v", holder, len(forwards), forwards)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	if forwards[0].DedupeKey != want {
		t.Fatalf("the role route's copy forwarded to %s, whose own mention failed, is keyed %q, want the mention's own key %q, which its host drops",
			holder, forwards[0].DedupeKey, want)
	}
}

func TestARoleCopyKeptForARoleNobodyHoldsCarriesTheFailedMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	const role, mentioned, target = "unclaimed-mentioned", "s1", "session:s1"
	database := storetest.Open(t)
	broker := events.NewBroker()
	publisher := &keepRecorder{}
	deps := Deps{Store: database, Publisher: publisher, Broker: broker,
		RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
	route := "role:" + role
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, database, "T-1", alice, "@s1 are you there?", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf(mentioned),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(mentioned),
		},
	})
	seedMentionDelivery(t, database, commentID, mentioned, "failed")

	holding(t, deps).scan(ctx, unfenced{})

	if publishedAt(t, database, event.ID) == nil {
		_, failure, _ := eventState(t, database, event.ID)
		t.Fatalf("the event whose only route is the unclaimed role was not published: publish_error %v", failure)
	}
	kept := publisher.keeps()
	if len(kept) != 1 {
		t.Fatalf("the outbox made %d kept publishes, want the one copy kept for %s's next holder: %+v", len(kept), role, kept)
	}
	want := contracts.AgentSendDedupeKey(mentioned, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	if kept[0].item.DedupeKey != want {
		t.Fatalf("the copy kept for %s's next holder is keyed %q, want the failed mention's own key %q, which the holder it names drops",
			role, kept[0].item.DedupeKey, want)
	}
	if kept[0].msgID != bus.KeptMsgID(want, role) {
		t.Fatalf("the keep was made under %q, want %q, the id every writer of the lane keeps that copy under",
			kept[0].msgID, bus.KeptMsgID(want, role))
	}
}

func TestAKeptCopyHandedToTheSecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, key = "kept-for-two-mentioned-sessions", "T-1"
	const first, second = "ses_a_mentioned_first", "ses_b_mentioned_second"
	const target = "session:" + second
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, second)
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	body := "@" + first + " @" + second + " are you there?"
	commentID := seedComment(t, rig.database, key, alice, body, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(key), Body: body,
				Mentions: append(mentionOf(first), mentionOf(second)...),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(first),
		},
	})
	seedMentionDelivery(t, rig.database, commentID, first, "failed")
	seedMentionDelivery(t, rig.database, commentID, second, "failed")
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, second, session.SessionEntry{SelfSubscribed: true})
	})

	holding(t, rig.publisherOn(publisher)).scan(ctx, unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event whose only route is the unheld role was not published: attempt_count %d, publish_error %v",
			attempts, failure)
	}
	want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	handed := handedNow(t, recv, "the copy kept for a role the comment's second mentioned session claimed under the keep")
	if handed.DedupeKey != want {
		t.Fatalf("the handover carried %q to %s, whose own mention's send landed before its attempt failed, want that mention's own key %q, which its host drops",
			handed.DedupeKey, second, want)
	}
	if strings.HasPrefix(handed.DedupeKey, contracts.RoleForwardDedupePrefix) {
		t.Fatalf("the copy handed to the session whose own mention it repeats carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
			handed.DedupeKey)
	}
	subject := contracts.LegacyAgentSubject(second)
	stored := storedMsgIDs(t, rig.conn, subject)
	if len(stored) != 1 || stored[0] != bus.ForwardMsgID(want, subject) {
		t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
			stored, subject, bus.ForwardMsgID(want, subject))
	}
}

func TestAKeptCopyHandedToAHolderWhoseMentionLandedCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, key = "kept-for-two-delivered-mentions", "T-1"
	const first, second = "ses_a_mention_landed", "ses_b_mention_landed"
	const target = "session:" + second
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, second)
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	body := "@" + first + " @" + second + " are you there?"
	commentID := seedComment(t, rig.database, key, alice, body, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(key), Body: body,
				Mentions: append(mentionOf(first), mentionOf(second)...),
			},
		},
	})
	seedMentionDelivery(t, rig.database, commentID, first, "sent")
	seedMentionDelivery(t, rig.database, commentID, second, "sent")
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, second, session.SessionEntry{SelfSubscribed: true})
	})

	holding(t, rig.publisherOn(publisher)).scan(ctx, unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event whose only route is the unheld role was not published: attempt_count %d, publish_error %v",
			attempts, failure)
	}
	want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	handed := handedNow(t, recv, "the copy kept for a role a session the comment mentioned claimed under the keep")
	if handed.DedupeKey != want {
		t.Fatalf("the handover carried %q to %s, whose own mention of the comment was delivered, want that mention's own key %q, which its host drops",
			handed.DedupeKey, second, want)
	}
	if strings.HasPrefix(handed.DedupeKey, contracts.RoleForwardDedupePrefix) {
		t.Fatalf("the copy handed to the session whose own mention delivered the comment carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
			handed.DedupeKey)
	}
	subject := contracts.LegacyAgentSubject(second)
	stored := storedMsgIDs(t, rig.conn, subject)
	if len(stored) != 1 || stored[0] != bus.ForwardMsgID(want, subject) {
		t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
			stored, subject, bus.ForwardMsgID(want, subject))
	}
}

func roleRoutedMentioningComment(
	t *testing.T, database *store.Store, broker *events.Broker, role, outcome string, mentioned ...string,
) (commentID string, event model.Event) {
	t.Helper()
	const key = "T-1"
	route := "role:" + role
	seedIssue(t, database, key, &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	body, mentions := "", []model.Mention(nil)
	for _, sessionID := range mentioned {
		body += "@" + sessionID + " "
		mentions = append(mentions, mentionOf(sessionID)...)
	}
	body += "are you there?"
	commentID = seedComment(t, database, key, alice, body, nil)
	event = appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new(key), Body: body, Mentions: mentions},
		},
	})
	for _, sessionID := range mentioned {
		seedMentionDelivery(t, database, commentID, sessionID, outcome)
	}
	return commentID, event
}

func TestACopyKeptForARoleWaitsForTheCommentsLiveMentions(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	const first, second = "ses_mentioned_first", "ses_mentioned_second"
	mentionKey := func(commentID, sessionID string) string {
		return contracts.AgentSendDedupeKey(sessionID,
			model.CommentMentionIdempotencyKey(commentID, "session:"+sessionID, "steer"))
	}
	keptFor := func(t *testing.T, outcome string) (*store.Store, *keepRecorder, string, model.Event, Deps) {
		t.Helper()
		database := storetest.Open(t)
		broker := events.NewBroker()
		publisher := &keepRecorder{}
		deps := Deps{Store: database, Publisher: publisher, Broker: broker,
			RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
		commentID, event := roleRoutedMentioningComment(t, database, broker, "unheld-"+outcome, outcome, first, second)
		return database, publisher, commentID, event, deps
	}

	t.Run("a live mention holds the keep until it settles", func(t *testing.T) {
		database, publisher, commentID, event, deps := keptFor(t, "pending")

		before := databaseNow(t, database)
		holding(t, deps).scan(ctx, unfenced{})
		after := databaseNow(t, database)

		if kept := publisher.keeps(); len(kept) > 0 {
			t.Fatalf("the outbox kept %d copies while the comment's mentions were still being sent, the first on %s under %q carrying mention_dedupe_keys %v, want none kept yet: a copy naming no mentioned session shows the comment a second time to whichever of them claims the role",
				len(kept), kept[0].subject, kept[0].item.DedupeKey, kept[0].item.MentionDedupeKeys)
		}
		if at := publishedAt(t, database, event.ID); at != nil {
			t.Fatalf("published_at = %v while the keep waits on the comment's mentions", at)
		}
		attempts, due := nextAttempt(t, database, event.ID)
		if attempts != 0 {
			t.Fatalf("attempt_count = %d while the keep waits on a mention, want 0: a wait is no failure", attempts)
		}
		if !waitsFromScan(due, before, after) {
			t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
		}

		if _, err := database.Pool.Exec(ctx,
			`update comment_deliveries set state = 'sent' where comment_id = $1`, commentID); err != nil {
			t.Fatalf("settle the comment's mentions: %v", err)
		}
		dueNow(t, database, event.ID)

		holding(t, deps).scan(ctx, unfenced{})

		if publishedAt(t, database, event.ID) == nil {
			attempts, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("the event whose only route is the unheld role was not published once its mentions settled: attempt_count %d, publish_error %v",
				attempts, failure)
		}
		kept := publisher.keeps()
		if len(kept) != 1 {
			t.Fatalf("the outbox made %d kept publishes once the mentions settled, want the one copy kept for the role's next holder: %+v",
				len(kept), kept)
		}
		want := map[string]string{first: mentionKey(commentID, first), second: mentionKey(commentID, second)}
		if !maps.Equal(kept[0].item.MentionDedupeKeys, want) {
			t.Fatalf("the copy kept for the role's next holder carries mention_dedupe_keys %v, want %v: each mentioned session's own settled mention, which is what keys the copy for whichever of them claims the role",
				kept[0].item.MentionDedupeKeys, want)
		}
	})

	t.Run("an attempt live past its lease lets the keep proceed", func(t *testing.T) {
		database, publisher, _, event, deps := keptFor(t, "resumed")

		holding(t, deps).scan(ctx, unfenced{})

		kept := publisher.keeps()
		if len(kept) != 1 {
			attempts, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("the outbox made %d kept publishes for a comment whose attempts are pending past model.DeliveryClaimLapse = %v, want the one copy kept for the role's next holder: attempt_count %d, publish_error %v",
				len(kept), model.DeliveryClaimLapse, attempts, failure)
		}
		if len(kept[0].item.MentionDedupeKeys) != 0 {
			t.Fatalf("the copy kept past the mentions' lease carries mention_dedupe_keys %v, want none: no mention of the comment settled, and the keep waits for no attempt past its own lease",
				kept[0].item.MentionDedupeKeys)
		}
		if publishedAt(t, database, event.ID) == nil {
			attempts, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("the event whose only route is the unheld role was not published though no attempt of its mentions is live: attempt_count %d, publish_error %v",
				attempts, failure)
		}
	})
}

func TestALaterEventIsNotKeptBeforeACopyWaitingOnACommentsMentions(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	const mentioned = "ses_mentioned_before_the_update"
	database := storetest.Open(t)
	broker := events.NewBroker()
	publisher := &keepRecorder{}
	deps := Deps{Store: database, Publisher: publisher, Broker: broker,
		RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
	_, comment := roleRoutedMentioningComment(t, database, broker, "unheld-ordered", "pending", mentioned)
	update := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"title": "Renamed while the mention was in flight"},
	})
	if !update.Notify {
		t.Fatalf("the later event does not notify, so it takes no role route and proves nothing: %#v", update)
	}

	before := databaseNow(t, database)
	holding(t, deps).scan(ctx, unfenced{})
	after := databaseNow(t, database)

	if kept := publisher.keeps(); len(kept) > 0 {
		t.Fatalf("the outbox kept %d copies while the comment's copy waited on its mention, the first of event %s under %q, want none: the role's next holder would be handed the issue's later event first",
			len(kept), kept[0].item.EventID, kept[0].msgID)
	}
	for _, event := range []model.Event{comment, update} {
		if at := publishedAt(t, database, event.ID); at != nil {
			t.Fatalf("event %d (%s) is published at %v while the comment's role copy waits on its mention", event.ID, event.Type, at)
		}
		attempts, due := nextAttempt(t, database, event.ID)
		if attempts != 0 {
			t.Fatalf("event %d (%s) counts attempt_count = %d while a copy waits on a mention, want 0: a wait is no failure",
				event.ID, event.Type, attempts)
		}
		if !waitsFromScan(due, before, after) {
			t.Fatalf("event %d (%s) is due at %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes",
				event.ID, event.Type, due, mentionPendingDelay)
		}
	}

	if _, err := database.Pool.Exec(ctx,
		`update comment_deliveries set state = 'sent'`); err != nil {
		t.Fatalf("settle the comment's mention: %v", err)
	}
	dueNow(t, database, comment.ID)
	dueNow(t, database, update.ID)

	holding(t, deps).scan(ctx, unfenced{})

	kept := publisher.keeps()
	eventIDs := make([]string, 0, len(kept))
	for _, copy := range kept {
		eventIDs = append(eventIDs, copy.item.EventID)
	}
	want := []string{fmt.Sprintf("dispatch-%d", comment.ID), fmt.Sprintf("dispatch-%d", update.ID)}
	if !slices.Equal(eventIDs, want) {
		t.Fatalf("the outbox kept %v once the mention settled, want %v: the issue's events reach the role's next holder in the order they were written",
			eventIDs, want)
	}
	for _, event := range []model.Event{comment, update} {
		if publishedAt(t, database, event.ID) == nil {
			attempts, failure, _ := eventState(t, database, event.ID)
			t.Fatalf("event %d (%s) was not published once the mention settled: attempt_count %d, publish_error %v",
				event.ID, event.Type, attempts, failure)
		}
	}
}

func TestAForwardToALiveHolderWaitsForThatHoldersOwnMention(t *testing.T) {
	t.Parallel()
	const role = "forwarded-to-a-live-mentioned-holder"
	const holder = "ses_holds_the_role_and_is_mentioned"
	roleTopic := contracts.RoleTopicPrefix + role
	mentionKey := func(commentID string) string {
		return contracts.AgentSendDedupeKey(holder,
			model.CommentMentionIdempotencyKey(commentID, "session:"+holder, "steer"))
	}
	heldBy := func(t *testing.T, outcome string) (*roleRig, *receiver, Deps, string, model.Event) {
		t.Helper()
		rig := newRoleRig(t)
		if outcome == "resumed" {
			rig.database, _ = frozenDatabaseClock(t, rig.database)
		}
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, roleTopic)
		recv := rig.receiver(t, holder)
		commentID, event := roleRoutedMentioningComment(t, rig.database, rig.broker, role, outcome, holder)
		return rig, recv, rig.deps(), commentID, event
	}

	t.Run("the holder's live mention holds the forward until it settles", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, recv, deps, commentID, event := heldBy(t, "pending")

		before := databaseNow(t, rig.database)
		holding(t, deps).scan(ctx, unfenced{})
		after := databaseNow(t, rig.database)

		if forwards := recv.receivedNow(t, rig.client); len(forwards) > 0 {
			t.Fatalf("the batch sent %s %d copies while that holder's own mention of the comment was still being sent, the first under %q, want none yet: a copy under a key its host never claimed shows it the comment a second time beside the mention",
				holder, len(forwards), forwards[0].DedupeKey)
		}
		if at := publishedAt(t, rig.database, event.ID); at != nil {
			t.Fatalf("published_at = %v while the forward waits on the holder's own mention", at)
		}
		attempts, due := nextAttempt(t, rig.database, event.ID)
		if attempts != 0 {
			t.Fatalf("attempt_count = %d while the forward waits on a mention, want 0: a wait is no failure", attempts)
		}
		if !waitsFromScan(due, before, after) {
			t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
		}

		if _, err := rig.database.Pool.Exec(ctx, `
			update comment_deliveries set state = 'sent' where comment_id = $1 and target = $2
		`, commentID, "session:"+holder); err != nil {
			t.Fatalf("settle the holder's mention: %v", err)
		}
		dueNow(t, rig.database, event.ID)

		holding(t, deps).scan(ctx, unfenced{})

		if publishedAt(t, rig.database, event.ID) == nil {
			attempts, failure, _ := eventState(t, rig.database, event.ID)
			t.Fatalf("the comment was not published once the holder's mention settled: attempt_count %d, publish_error %v",
				attempts, failure)
		}
		forwards := recv.receivedNow(t, rig.client)
		if len(forwards) != 1 {
			t.Fatalf("%s was sent %d copies, want the role route's once its own mention settled: %+v", holder, len(forwards), forwards)
		}
		if want := mentionKey(commentID); forwards[0].DedupeKey != want {
			t.Fatalf("the copy forwarded to %s, whose own mention of the comment settled while the event waited, is keyed %q, want that mention's own key %q, which its host drops",
				holder, forwards[0].DedupeKey, want)
		}
	})

	t.Run("an attempt live past its lease lets the forward proceed", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, recv, deps, _, event := heldBy(t, "resumed")

		holding(t, deps).scan(ctx, unfenced{})

		forwards := recv.receivedNow(t, rig.client)
		if len(forwards) != 1 {
			attempts, failure, _ := eventState(t, rig.database, event.ID)
			t.Fatalf("%s was sent %d copies though its own mention is pending past model.DeliveryClaimLapse = %v, want the role route's: attempt_count %d, publish_error %v",
				holder, len(forwards), model.DeliveryClaimLapse, attempts, failure)
		}
		if !strings.HasPrefix(forwards[0].DedupeKey, contracts.RoleForwardDedupePrefix) {
			t.Fatalf("the copy forwarded past the holder's own attempt's lease is keyed %q, want a role forward's prefixed key: no mention of this comment settled for that holder, and the forward waits for no attempt past its lease",
				forwards[0].DedupeKey)
		}
		if publishedAt(t, rig.database, event.ID) == nil {
			attempts, failure, _ := eventState(t, rig.database, event.ID)
			t.Fatalf("the comment was not published though no attempt of its mention is live: attempt_count %d, publish_error %v",
				attempts, failure)
		}
	})
}

func TestAWaitingRoleForwardHoldsNoCopyOfItsOwnEvent(t *testing.T) {
	ctx := poolguard.WithTransactionTracking(context.Background())
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	const role = "routed-to-the-issues-claimant"
	const holder = "ses_claims_the_issue_and_holds_the_role"
	const bystander = "ses_mentioned_by_name"
	const unanswered = "role:unanswered-when-the-comment-was-written"
	roleTopic := contracts.RoleTopicPrefix + role
	holderSubject := contracts.LegacyAgentSubject(holder)

	rig := newRoleRig(t)
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, roleTopic)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	issue := new("T-1")
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	body := "@" + bystander + " @" + unanswered + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	mentions := append(mentionOf(bystander), model.Mention{Target: unanswered, Delivery: "steer"})
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: issue, Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: issue, Body: body, Mentions: mentions}},
	})
	seedMentionDelivery(t, rig.database, commentID, bystander, "sent")
	seedDelivery(t, rig.database, commentID, unanswered, holder, "pending")
	messageID := seedMessage(t, rig.database, "T-1", alice, "the message of the same issue", nil)
	var later []model.Event
	for _, write := range []struct {
		eventType string
		payload   any
	}{
		{"comment.edited", model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: issue, Body: body + " (edited)"}}},
		{"comment.deleted", model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: issue}}},
		{"message.edited", model.MessageEventPayload{Message: model.Message{
			ID: messageID, IssueKey: issue, Body: "the message, edited"}}},
		{"message.deleted", model.MessageEventPayload{Message: model.Message{
			ID: messageID, IssueKey: issue}}},
	} {
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: issue, Type: write.eventType, Actor: alice, Payload: write.payload,
		})
		if !event.Notify {
			t.Fatalf("%s does not notify: an event that does not notify takes neither the route nor the claimant route and proves nothing",
				write.eventType)
		}
		later = append(later, event)
	}
	if !comment.Notify {
		t.Fatalf("comment.created notifies %v, want it to: an event that does not notify takes neither the route nor the claimant route and proves nothing",
			comment.Notify)
	}

	before := databaseNow(t, rig.database)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	released := 0
	var firstReleased string
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if strings.Contains(line, "NATS is unreachable") {
			released++
			if firstReleased == "" {
				firstReleased = line
			}
		}
	}
	if released > 0 {
		t.Fatalf("the batch logged %d released outcomes with NATS up, the first %q: the claimant copy of this very event was held by the wait its own role forward to %s wrote, a blocker carrying the event itself (planChains, blocker.event), and holdBack read that event's unwritten outcome as released",
			released, firstReleased, holder)
	}
	_, _, reached := eventState(t, rig.database, comment.ID)
	if slices.Contains(reached, holderSubject) || slices.Contains(reached, roleTopic) {
		t.Fatalf("the comment reached %v, want neither %s nor %s among them: the role forward waits for the holder's live mention, and the claimant copy of the same holder is left to that very mention",
			reached, holderSubject, roleTopic)
	}
	attempts, due := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while the forward waits on a mention, want 0: a wait is no failure", attempts)
	}
	if !waitsFromScan(due, before, after) {
		t.Fatalf("next_attempt_at = %v, want mentionPendingDelay = %v from the scan, the wait a blocked event takes", due, mentionPendingDelay)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while the role forward waits on the holder's own mention", at)
	}
	if forwards := recv.receivedNow(t, rig.client); len(forwards) > 0 {
		t.Fatalf("%s was sent %+v while its own mention of the comment was still being sent, want nothing: the forward waits for that mention and the claimant copy is left to it",
			holder, forwards)
	}

	for _, event := range later {
		_, _, reached := eventState(t, rig.database, event.ID)
		if slices.Contains(reached, holderSubject) {
			t.Fatalf("the %s reached %v, want %s not among them: the owner's later events bound for that holder wait behind the forward, so that the holder is not shown them before the comment",
				event.Type, reached, holderSubject)
		}
		if at := publishedAt(t, rig.database, event.ID); at != nil {
			t.Fatalf("the %s is published at %v while the comment's forward waits on the holder's own mention", event.Type, at)
		}
		attempts, due = nextAttempt(t, rig.database, event.ID)
		if attempts != 0 {
			t.Fatalf("the %s counts attempt_count = %d while it waits behind the comment's forward, want 0: a wait is no failure", event.Type, attempts)
		}
		if !waitsFromScan(due, before, after) {
			t.Fatalf("the %s is due at %v, want mentionPendingDelay = %v from the scan, the wait its blocker takes", event.Type, due, mentionPendingDelay)
		}
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent' where comment_id = $1 and target = $2
	`, commentID, unanswered); err != nil {
		t.Fatalf("settle the holder's mention: %v", err)
	}
	dueNow(t, rig.database, comment.ID)
	for _, event := range later {
		dueNow(t, rig.database, event.ID)
	}

	holding(t, rig.deps()).scan(ctx, unfenced{})

	for _, event := range append([]model.Event{comment}, later...) {
		if publishedAt(t, rig.database, event.ID) == nil {
			attempts, failure, destinations := eventState(t, rig.database, event.ID)
			t.Fatalf("event %d (%s) was not published once the holder's mention settled: attempt_count %d, publish_error %v, reached %v",
				event.ID, event.Type, attempts, failure, destinations)
		}
	}
	var order []string
	for _, item := range recv.receivedNow(t, rig.client) {
		order = append(order, item.EventID)
	}
	laterIDs := map[string]bool{}
	for _, event := range later {
		laterIDs[fmt.Sprintf("dispatch-%d", event.ID)] = true
	}
	seenLater := false
	for _, id := range order {
		if laterIDs[id] {
			seenLater = true
		} else if seenLater {
			t.Fatalf("%s was sent %v, want every copy of the comment before the copies of the events after it: all of them ride that holder's one chain, in the order the events were written",
				holder, order)
		}
	}
	if !seenLater {
		t.Fatalf("%s was sent %v, want the later events' copies once the comment's forward had gone", holder, order)
	}
}

func TestACommentAnUnansweredRoleMentionPinnedReachesThatSessionOnce(t *testing.T) {
	t.Parallel()
	const role = "routed-to-the-session-its-mention-pinned"
	const holder = "ses_claims_the_issue_and_holds_the_role"
	const bystander = "ses_claims_the_other_issue"
	const elsewhere = "ses_mentioned_on_the_other_issue"
	target := "role:" + role
	roleTopic := contracts.RoleTopicPrefix + role
	holderSubject := contracts.LegacyAgentSubject(holder)
	mentionKey := func(commentID string) string {
		return contracts.AgentSendDedupeKey(holder,
			model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	}
	staged := func(t *testing.T, outcome string) (
		rig *roleRig, pinned, other *receiver, commentID string, comment, apart model.Event,
	) {
		t.Helper()
		rig = newRoleRig(t)
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, roleTopic)
		pinned = rig.receiver(t, holder)
		other = rig.receiver(t, bystander)

		alice := model.Actor{Kind: "user", ID: "alice"}
		route := target
		seedIssue(t, rig.database, "T-1", &route)
		claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
		body := "@" + target + " are you there?"
		commentID = seedComment(t, rig.database, "T-1", alice, body, nil)
		comment = appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{
				Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body,
					Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
				SuppressRoute: true, SuppressedRoute: route,
			},
		})
		seedDelivery(t, rig.database, commentID, target, holder, outcome)

		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('T-2', 'TT', 2, 'The other owner', null, '{"kind":"user","id":"alice"}', 'V')
		`); err != nil {
			t.Fatalf("create the other owner's issue: %v", err)
		}
		claimIssue(t, rig.database, "T-2", model.Actor{Kind: "session", ID: bystander})
		apartBody := "@" + elsewhere + " and you?"
		apartID := seedComment(t, rig.database, "T-2", alice, apartBody, nil)
		apart = appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-2"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{
				Comment: model.Comment{ID: apartID, IssueKey: new("T-2"), Body: apartBody,
					Mentions: mentionOf(elsewhere)},
			},
		})
		seedMentionDelivery(t, rig.database, apartID, elsewhere, "sent")
		return rig, pinned, other, commentID, comment, apart
	}

	claimantCopyOf := func(t *testing.T, rig *roleRig, other *receiver, apart model.Event) {
		t.Helper()
		if at := publishedAt(t, rig.database, apart.ID); at == nil {
			attempts, failure, reached := eventState(t, rig.database, apart.ID)
			t.Fatalf("the other owner's comment was not published: attempt_count %d, publish_error %s, reached %v",
				attempts, publishFailure(failure), reached)
		}
		_, _, reached := eventState(t, rig.database, apart.ID)
		if !slices.Contains(reached, contracts.LegacyAgentSubject(bystander)) {
			t.Fatalf("the other owner's comment reached %v, want %s among them: a session no attempt of that comment names takes its claimant copy as if it had not been mentioned",
				reached, contracts.LegacyAgentSubject(bystander))
		}
		copies := other.receivedNow(t, rig.client)
		if len(copies) != 1 || copies[0].EventID != fmt.Sprintf("dispatch-%d", apart.ID) ||
			copies[0].DedupeKey != fmt.Sprintf("dispatch-%d", apart.ID) {
			t.Fatalf("%s was sent %+v, want the claimant copy of event %d alone, under the event's own key",
				bystander, copies, apart.ID)
		}
	}

	t.Run("the pinned session's own copies are left to its mention", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, pinned, other, commentID, comment, apart := staged(t, "sent")

		holding(t, rig.deps()).scan(ctx, unfenced{})

		if at := publishedAt(t, rig.database, comment.ID); at == nil {
			attempts, failure, reached := eventState(t, rig.database, comment.ID)
			t.Fatalf("the comment was not published though its mention delivered it: attempt_count %d, publish_error %s, reached %v",
				attempts, publishFailure(failure), reached)
		}
		_, _, reached := eventState(t, rig.database, comment.ID)
		if slices.Contains(reached, holderSubject) {
			t.Fatalf("the comment reached %v, want %s not among them: %s is the issue's claimant and the session the mention of %s was pinned to, so its claimant copy - under dispatch-%d, a key no mention of this comment claimed - shows it the comment a second time beside that mention",
				reached, holderSubject, holder, target, comment.ID)
		}
		claimantCopyOf(t, rig, other, apart)
		for _, item := range pinned.receivedNow(t, rig.client) {
			t.Fatalf("%s was sent %+v, want nothing of the comment: its mention of %s delivered it, and every copy of the comment bound for that session's own topic is left to that mention (want no copy, or one under %q)",
				holder, item, target, mentionKey(commentID))
		}
	})

	t.Run("a pinned session whose mention failed is published to under that mention's key", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, pinned, other, commentID, comment, apart := staged(t, "failed")

		holding(t, rig.deps()).scan(ctx, unfenced{})

		if at := publishedAt(t, rig.database, comment.ID); at == nil {
			attempts, failure, reached := eventState(t, rig.database, comment.ID)
			t.Fatalf("the comment was not published though its mention failed: attempt_count %d, publish_error %s, reached %v",
				attempts, publishFailure(failure), reached)
		}
		_, _, reached := eventState(t, rig.database, comment.ID)
		if !slices.Contains(reached, holderSubject) {
			t.Fatalf("the comment reached %v, want %s among them: the mention of %s failed, so the session it was pinned to is owed the outbox's copy and nothing else delivers it",
				reached, holderSubject, target)
		}
		copies := pinned.receivedNow(t, rig.client)
		if len(copies) == 0 {
			t.Fatal("the session whose mention failed received no copy")
		}
		for _, item := range copies {
			if item.DedupeKey != mentionKey(commentID) {
				t.Fatalf("%s was sent a copy keyed %q, want its failed mention's own key %q: a send that landed before its attempt failed gave that host this key, which is what has it drop the copy",
					holder, item.DedupeKey, mentionKey(commentID))
			}
		}
		claimantCopyOf(t, rig, other, apart)
	})
}

func TestAFallbackRoleCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	const role = "held-for-two-mentioned-sessions"
	const first, second = "ses_a_mentioned_first", "ses_b_mentioned_second"
	const target = "session:" + second
	roleTopic := contracts.RoleTopicPrefix + role

	t.Run("the holder the pass resolves", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig := newRoleRig(t)
		rig.claim(t, role, second, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, roleTopic)
		recv := rig.receiver(t, second)
		deps := rig.deps()
		commentID := seedHeldRoleFallbackCopyMentioningTwo(ctx, t, deps, role, first, second, "failed")

		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

		held := readHeldCopy(t, rig.database, commentID, roleTopic)
		if !held.published || !held.settled || held.attempts != 0 {
			t.Fatalf("the role route's held copy is attempts=%d settled=%v published=%v, want it forwarded to %s by the one pass",
				held.attempts, held.settled, held.published, second)
		}
		forwards := recv.receivedNow(t, rig.client)
		if len(forwards) != 1 {
			t.Fatalf("%s was sent %d copies, want the held one: %+v", second, len(forwards), forwards)
		}
		want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
		if forwards[0].DedupeKey != want {
			t.Fatalf("the copy forwarded to %s, whose own mention of the comment settled, is keyed %q, want that mention's own key %q, which its host drops",
				second, forwards[0].DedupeKey, want)
		}
		if strings.HasPrefix(forwards[0].DedupeKey, contracts.RoleForwardDedupePrefix) {
			t.Fatalf("the copy forwarded to the session whose own mention it repeats carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
				forwards[0].DedupeKey)
		}
	})

	t.Run("the holder that claims the role under the keep", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig := newRoleRig(t)
		rig.silent(t, roleTopic)
		recv := rig.receiver(t, second)
		commentID := seedHeldRoleFallbackCopyMentioningTwo(ctx, t, rig.deps(), role, first, second, "failed")
		claimed := make(chan error, 1)
		publisher := claimedUnderTheKeep(rig.client, func() {
			claimed <- rig.claimUnder(role, second, session.SessionEntry{SelfSubscribed: true})
		})

		bareOutbox(rig.publisherOn(publisher), holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})

		if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
			t.Fatalf("the claim made under the keep: %v", err)
		}
		held := readHeldCopy(t, rig.database, commentID, roleTopic)
		if !held.published || !held.settled || held.attempts != 0 {
			t.Fatalf("the role route's held copy is attempts=%d settled=%v published=%v, want it kept and settled by the one pass",
				held.attempts, held.settled, held.published)
		}
		want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
		handed := handedNow(t, recv, "the copy kept for a role the comment's second mentioned session claimed under the keep")
		if handed.DedupeKey != want {
			t.Fatalf("the handover carried %q to %s, whose own mention of the comment settled, want that mention's own key %q, which its host drops",
				handed.DedupeKey, second, want)
		}
		if strings.HasPrefix(handed.DedupeKey, contracts.RoleForwardDedupePrefix) {
			t.Fatalf("the copy handed to the session whose own mention it repeats carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
				handed.DedupeKey)
		}
		subject := contracts.LegacyAgentSubject(second)
		stored := storedMsgIDs(t, rig.conn, subject)
		if len(stored) != 1 || stored[0] != bus.ForwardMsgID(want, subject) {
			t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
				stored, subject, bus.ForwardMsgID(want, subject))
		}
	})
}

func TestAFallbackCopyKeptForARoleWaitsForTheCommentsLiveMentions(t *testing.T) {
	t.Parallel()
	const role = "kept-while-a-mention-is-live"
	const first, second = "ses_a_mentioned_first", "ses_b_mentioned_second"
	roleTopic := contracts.RoleTopicPrefix + role
	mentionKey := func(commentID, sessionID string) string {
		return contracts.AgentSendDedupeKey(sessionID,
			model.CommentMentionIdempotencyKey(commentID, "session:"+sessionID, "steer"))
	}
	keptFor := func(ctx context.Context, t *testing.T, outcome string) (*store.Store, *keepRecorder, Deps, string) {
		t.Helper()
		database := storetest.Open(t)
		publisher := &keepRecorder{}
		deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(),
			RoleClaims: unclaimedRoles, Sessions: unclaimedRoles}
		return database, publisher, deps,
			seedHeldRoleFallbackCopyMentioningTwo(ctx, t, deps, role, first, second, outcome)
	}

	t.Run("a live mention holds the keep until it settles", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		database, publisher, deps, commentID := keptFor(ctx, t, "pending")

		before := databaseNow(t, database)
		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})
		after := databaseNow(t, database)

		if kept := publisher.keeps(); len(kept) > 0 {
			t.Fatalf("the pass kept %d copies while the comment's mention of %s was still being sent, the first on %s under %q carrying mention_dedupe_keys %v, want none kept yet: a copy naming that session nowhere shows it the comment a second time when it claims the role",
				len(kept), second, kept[0].subject, kept[0].item.DedupeKey, kept[0].item.MentionDedupeKeys)
		}
		row := readHeldCopy(t, database, commentID, roleTopic)
		if row.attempts != 0 || row.settled || row.published || row.due == nil {
			t.Fatalf("the held copy is attempts=%d settled=%v published=%v next_attempt_at=%v, want no attempt counted, unsettled, unpublished and due again: a wait is no failure",
				row.attempts, row.settled, row.published, row.due)
		}
		if row.due.Before(before.Add(mentionPendingDelay)) || row.due.After(after.Add(mentionPendingDelay)) {
			t.Fatalf("the held copy is due at %v, want mentionPendingDelay = %v from the pass, the wait a row whose mention is in flight takes",
				*row.due, mentionPendingDelay)
		}

		if _, err := database.Pool.Exec(ctx, `
			update comment_deliveries set state = 'sent' where comment_id = $1 and target = $2
		`, commentID, "session:"+second); err != nil {
			t.Fatalf("settle the second mention: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
			where comment_id = $1 and settled_at is null
		`, commentID); err != nil {
			t.Fatalf("pass the held copy's wait: %v", err)
		}

		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

		if settled := readHeldCopy(t, database, commentID, roleTopic); !settled.settled || !settled.published ||
			settled.attempts != 0 {
			t.Fatalf("once the mentions had settled the held copy is attempts=%d settled=%v published=%v, want it kept and settled by that pass",
				settled.attempts, settled.settled, settled.published)
		}
		kept := publisher.keeps()
		if len(kept) != 1 {
			t.Fatalf("the passes made %d kept publishes, want the one copy kept for the role's next holder once the mentions settled: %+v",
				len(kept), kept)
		}
		want := map[string]string{first: mentionKey(commentID, first), second: mentionKey(commentID, second)}
		if !maps.Equal(kept[0].item.MentionDedupeKeys, want) {
			t.Fatalf("the copy kept for the role's next holder carries mention_dedupe_keys %v, want %v: each mentioned session's own settled mention, which is what keys the copy for whichever of them claims the role",
				kept[0].item.MentionDedupeKeys, want)
		}
	})

	t.Run("an attempt live past its lease lets the keep proceed", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		database, publisher, deps, commentID := keptFor(ctx, t, "resumed")

		bareOutbox(deps, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

		row := readHeldCopy(t, database, commentID, roleTopic)
		kept := publisher.keeps()
		if len(kept) != 1 {
			t.Fatalf("the pass made %d kept publishes for a comment whose second mention is pending past model.DeliveryClaimLapse = %v, want the one copy kept for the role's next holder: the held copy is attempts=%d settled=%v published=%v",
				len(kept), model.DeliveryClaimLapse, row.attempts, row.settled, row.published)
		}
		if !row.settled || !row.published || row.attempts != 0 {
			t.Fatalf("the held copy is attempts=%d settled=%v published=%v, want it kept and settled by the one pass",
				row.attempts, row.settled, row.published)
		}
		want := map[string]string{first: mentionKey(commentID, first)}
		if !maps.Equal(kept[0].item.MentionDedupeKeys, want) {
			t.Fatalf("the copy kept past the second mention's lease carries mention_dedupe_keys %v, want %v: the row's own failed mention alone, no attempt past its lease being waited on",
				kept[0].item.MentionDedupeKeys, want)
		}
	})
}

func TestAFallbackCopyForwardedToALiveHolderWaitsForThatHoldersOwnMention(t *testing.T) {
	t.Parallel()
	const role = "held-for-a-live-mentioned-holder"
	const first, second = "ses_a_mentioned_first", "ses_b_holds_the_role"
	roleTopic := contracts.RoleTopicPrefix + role
	mentionKey := func(commentID, sessionID string) string {
		return contracts.AgentSendDedupeKey(sessionID,
			model.CommentMentionIdempotencyKey(commentID, "session:"+sessionID, "steer"))
	}
	heldFor := func(ctx context.Context, t *testing.T, outcome string) (*roleRig, *receiver, Deps, string) {
		t.Helper()
		rig := newRoleRig(t)
		if outcome == "resumed" {
			rig.database, _ = frozenDatabaseClock(t, rig.database)
		}
		rig.claim(t, role, second, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, roleTopic)
		recv := rig.receiver(t, second)
		deps := rig.deps()
		return rig, recv, deps,
			seedHeldRoleFallbackCopyMentioningTwo(ctx, t, deps, role, first, second, outcome)
	}

	t.Run("the holder's live mention holds the forward until it settles", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, recv, deps, commentID := heldFor(ctx, t, "pending")

		before := databaseNow(t, rig.database)
		bareOutbox(deps, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
		after := databaseNow(t, rig.database)

		if forwards := recv.receivedNow(t, rig.client); len(forwards) > 0 {
			t.Fatalf("the pass sent %s %d copies while that holder's own mention of the comment was still being sent, the first under %q, want none yet: a copy under a key its host never claimed shows it the comment a second time beside the mention",
				second, len(forwards), forwards[0].DedupeKey)
		}
		row := readHeldCopy(t, rig.database, commentID, roleTopic)
		if row.attempts != 0 || row.settled || row.published || row.due == nil {
			t.Fatalf("the held copy is attempts=%d settled=%v published=%v next_attempt_at=%v, want no attempt counted, unsettled, unpublished and due again: a wait is no failure",
				row.attempts, row.settled, row.published, row.due)
		}
		if row.due.Before(before.Add(mentionPendingDelay)) || row.due.After(after.Add(mentionPendingDelay)) {
			t.Fatalf("the held copy is due at %v, want mentionPendingDelay = %v from the pass, the wait a row whose mention is in flight takes",
				*row.due, mentionPendingDelay)
		}

		if _, err := rig.database.Pool.Exec(ctx, `
			update comment_deliveries set state = 'sent' where comment_id = $1 and target = $2
		`, commentID, "session:"+second); err != nil {
			t.Fatalf("settle the holder's mention: %v", err)
		}
		if _, err := rig.database.Pool.Exec(ctx, `
			update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
			where comment_id = $1 and settled_at is null
		`, commentID); err != nil {
			t.Fatalf("pass the held copy's wait: %v", err)
		}

		bareOutbox(deps, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})

		if settled := readHeldCopy(t, rig.database, commentID, roleTopic); !settled.settled ||
			!settled.published || settled.attempts != 0 {
			t.Fatalf("once the holder's mention had settled the held copy is attempts=%d settled=%v published=%v, want it forwarded to %s by that pass",
				settled.attempts, settled.settled, settled.published, second)
		}
		forwards := recv.receivedNow(t, rig.client)
		if len(forwards) != 1 {
			t.Fatalf("%s was sent %d copies, want the held one once its own mention settled: %+v", second, len(forwards), forwards)
		}
		want := mentionKey(commentID, second)
		if forwards[0].DedupeKey != want {
			t.Fatalf("the copy forwarded to %s, whose own mention of the comment settled while the row waited, is keyed %q, want that mention's own key %q, which its host drops",
				second, forwards[0].DedupeKey, want)
		}
	})

	t.Run("an attempt live past its lease lets the forward proceed", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		rig, recv, deps, commentID := heldFor(ctx, t, "resumed")

		bareOutbox(deps, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})

		row := readHeldCopy(t, rig.database, commentID, roleTopic)
		forwards := recv.receivedNow(t, rig.client)
		if len(forwards) != 1 {
			t.Fatalf("%s was sent %d copies though its own mention is pending past model.DeliveryClaimLapse = %v, want the held one: the held copy is attempts=%d settled=%v published=%v",
				second, len(forwards), model.DeliveryClaimLapse, row.attempts, row.settled, row.published)
		}
		if !row.settled || !row.published || row.attempts != 0 {
			t.Fatalf("the held copy is attempts=%d settled=%v published=%v, want it forwarded and settled by the one pass",
				row.attempts, row.settled, row.published)
		}
		if !strings.HasPrefix(forwards[0].DedupeKey, contracts.RoleForwardDedupePrefix) {
			t.Fatalf("the copy forwarded past the holder's own attempt's lease is keyed %q, want a role forward's prefixed key: no mention of this comment settled for that holder, and the forward waits for no attempt past its lease",
				forwards[0].DedupeKey)
		}
	})
}

func heldPendingCopy(t *testing.T, rig *roleRig, registry *metrics.Registry, logged *lockedBuffer,
	commentID, destination, why string, before, after time.Time,
) {
	t.Helper()
	held := readHeldCopy(t, rig.database, commentID, destination)
	if held.attempts != 1 || held.settled || held.published || held.due == nil {
		t.Fatalf("the held copy is attempts=%d settled=%v published=%v next_attempt_at=%v, "+
			"want one attempt, unsettled and unpublished", held.attempts, held.settled, held.published, held.due)
	}
	if held.due.Before(before.Add(retry.Delay(1))) || held.due.After(after.Add(retry.Delay(1))) {
		t.Fatalf("the held copy is due at %v, want retry.Delay(1) = %v from the pass", *held.due, retry.Delay(1))
	}
	var failures []string
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if strings.Contains(line, "dispatch outbox: publish fallback copy") {
			failures = append(failures, line)
		}
	}
	if len(failures) != 1 || !strings.Contains(failures[0], why) {
		t.Fatalf("the pass logged %q, want the one held copy's failure naming %q", failures, why)
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="holder"} 1`) {
		t.Fatalf("/metrics body = %q, want the copy its resolution held pending counted under its holder", body)
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a copy that sent nothing as a publish failure", body)
	}
}

func TestAFallbackCopyWhoseRoleHolderIsNotReachedStaysPendingUnderItsHolder(t *testing.T) {
	const role = "reviewer"
	roleTopic := contracts.RoleTopicPrefix + role

	t.Run("the holder has not heartbeated", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		var logged lockedBuffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		rig := newRoleRig(t)
		const holder = "ses_stale_fallback"
		rig.claimRegisteredAt(t, role, holder, session.LiveWindow+time.Minute)
		rig.silent(t, roleTopic)
		rig.silent(t, contracts.AgentTopicPrefix+">")
		deps, registry := rig.countingDeps(t)
		commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)

		before := databaseNow(t, rig.database)
		bareOutbox(deps, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
		after := databaseNow(t, rig.database)

		heldPendingCopy(t, rig, registry, &logged, commentID, roleTopic, "has not heartbeated", before, after)
		if claimed, err := rig.registry.RoleHolder(role); err != nil || claimed != holder {
			t.Fatalf("the claim after the pass names %q (%v), want the stale holder's kept", claimed, err)
		}
	})

	t.Run("the role's claim could not be read", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		var logged lockedBuffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		rig := newRoleRig(t)
		const holder = "ses_unread_claim"
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		rig.silent(t, roleTopic)
		rig.silent(t, contracts.AgentTopicPrefix+">")
		deps, registry := rig.countingDeps(t)
		commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)
		unreadable := deps
		unreadable.RoleClaims = unreadableRoleClaims{}

		before := databaseNow(t, rig.database)
		bareOutbox(unreadable, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
		after := databaseNow(t, rig.database)

		heldPendingCopy(t, rig, registry, &logged, commentID, roleTopic, "resolve the role's holder", before, after)
	})
}

func TestAFallbackCopyTheStreamDidNotAcknowledgeIsCountedUnanswered(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	const role, holder = "reviewer", "ses_fallback_unacknowledged"
	roleTopic := contracts.RoleTopicPrefix + role
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, roleTopic)
	deps, registry := rig.countingDeps(t)
	commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)
	rig.narrowAgentCapture(t)

	holderID := holdingProcess(t, deps.Store)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); bareOutbox(deps, holderID).publishFallbackCopies(ctx, unfenced{}) }()
	expireForwardAck(t, ack)
	testwait.Receive(t, "the fallback pass after its forward acknowledgement deadline", done)

	if held := readHeldCopy(t, rig.database, commentID, roleTopic); held.published || held.settled {
		t.Fatalf("the copy whose forward the stream did not acknowledge is published=%v settled=%v, want it left unsettled for a later pass",
			held.published, held.settled)
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="unanswered"} 1`) {
		t.Fatalf("/metrics body = %q, want the fallback forward the stream did not acknowledge counted unanswered", body)
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a fallback forward NATS took as a publish failure", body)
	}
}

type unconfirmedForwardSender struct{ publishOnly }

func (unconfirmedForwardSender) Publish(contracts.Envelope) error { return nil }

func (p unconfirmedForwardSender) WindowUntil(func() time.Time) bus.Sender { return p }

func (unconfirmedForwardSender) PublishAsync(contracts.Envelope) <-chan error { return answered(nil) }

func (unconfirmedForwardSender) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return answered(fmt.Errorf("bus: request to %q: %w: %w", subject, bus.ErrNotAcknowledged, bus.ErrPublishUnconfirmed))
}

func TestAFallbackForwardWhosePublishWasNotConfirmedIsCountedFailed(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_fallback_unconfirmed"
	roleTopic := contracts.RoleTopicPrefix + role
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, roleTopic)
	deps, registry := rig.countingDeps(t)
	commentID := seedHeldRoleFallbackCopy(ctx, t, deps, role)
	unconfirmed := deps
	unconfirmed.Publisher = unconfirmedForwardSender{}

	bareOutbox(unconfirmed, holdingProcess(t, deps.Store)).publishFallbackCopies(ctx, unfenced{})

	if held := readHeldCopy(t, rig.database, commentID, roleTopic); held.published || held.settled {
		t.Fatalf("the copy whose forward was not confirmed is published=%v settled=%v, want it left unsettled for a later pass",
			held.published, held.settled)
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`) {
		t.Fatalf("/metrics body = %q, want the forward whose publish was not confirmed counted failed", body)
	}
	if strings.Contains(body, `reason="unanswered"`) {
		t.Fatalf("/metrics body = %q counts a forward whose publish was not confirmed as one the stream may yet have stored", body)
	}
}
