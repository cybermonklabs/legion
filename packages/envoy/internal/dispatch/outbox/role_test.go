package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/testnatsstream"
)

// roleHolder is the session heldRoles names as every role's holder.
const roleHolder = "role-holder"

// heldRoles is a role-claim store and session reader for a test publisher with no NATS: every role
// is claimed by roleHolder, a live self-subscribed session, so a role route is forwarded to it with
// a Request that the test publisher answers. It judges that session on the package's own windows,
// as roleresolution.Buckets does (roleresolution.Windows).
type heldRoles struct{ roleresolution.Windows }

func (heldRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: roleHolder}, nil
}

func (r heldRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: r.Now().UnixMilli()}, nil
}

func (heldRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

// withHeldRoles is deps whose role routes resolve to roleHolder (heldRoles).
func withHeldRoles(deps Deps) Deps {
	held := heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}
	deps.RoleClaims, deps.Sessions = held, held
	return deps
}

// errRoleBucketUnreachable is what unreadableRoleClaims answers every read of a claim with.
var errRoleBucketUnreachable = errors.New("the role bucket is unreachable")

// unreadableRoleClaims is a role-claim store whose every read of a claim fails, the shape of a
// role bucket the outbox cannot reach: the resolution answers a read error, and the role
// destination it resolves stays pending with nothing sent (roleresolution.ResolveHolder, forwardOf).
type unreadableRoleClaims struct{}

func (unreadableRoleClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{}, errRoleBucketUnreachable
}

// roleRig is a real NATS server whose stream captures agent subjects, the outbox's client on it,
// the role and session registries a session plugin registers through, and a migrated database.
type roleRig struct {
	url      string
	client   *envoybustest.Client
	conn     *natsgo.Conn
	registry *roleresolutiontest.Registry
	sessions *roleresolutiontest.SessionRegistry
	database *store.Store
	broker   *events.Broker
}

func newRoleRig(t *testing.T) *roleRig {
	t.Helper()
	return newRoleRigWithAckClock(t, nil)
}

// newRoleRigWithAckClock provisions the stream before connecting the outbox's non-owning client,
// so stream changes a row makes stay in place. A row can drive the acknowledgement clock.
func newRoleRigWithAckClock(t *testing.T, acknowledgement *clocktest.Fake) *roleRig {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	clientOptions := []envoybustest.ConnectOption{envoybustest.WithEnvironment(testnats.SeedOnly("")), envoybustest.WithLogger(envoybustest.Logger(t))}
	if acknowledgement != nil {
		clientOptions = append(clientOptions, envoybustest.WithPublishAcknowledgementClock(acknowledgement))
	}
	client, err := envoybustest.Connect([]string{url}, clientOptions...)
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return newRoleRigOn(t, url, client, testnats.Connect(t, url))
}

func newRoleRigAs(t *testing.T, adminURL, userURL, seed string) *roleRig {
	t.Helper()
	envoybustest.ProvisionStream(t, []string{adminURL}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{userURL}, envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect the outbox's client as the granted user: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return newRoleRigOn(t, adminURL, client, testnats.Connect(t, adminURL))
}

// expireForwardAck advances the bus's acknowledgement clock, leaving the flush on its own clock.
func expireForwardAck(t *testing.T, ack *clocktest.Fake) {
	t.Helper()
	deadline := ack.Now().Add(roleForwardAckTimeout)
	ack.AwaitArmedAt(t, "the forward's acknowledgement deadline", deadline)
	crossDeadline(ack, deadline, func() {
		ack.AwaitArmedAt(t, "the forward still waiting one tick before its acknowledgement deadline", deadline)
	})
}

// crossDeadline checks the last instant before an already-armed deadline, then fires it.
// The caller chooses how many timers to wait for and when to wait for them.
func crossDeadline(fake *clocktest.Fake, deadline time.Time, before func()) {
	fake.Set(deadline.Add(-time.Nanosecond))
	before()
	fake.Set(deadline)
}

// roleRigNow dates and judges registrations on the same fixed clock.
func roleRigNow() time.Time { return fixtureTime }

// newRoleRigOn is a roleRig on the server at url, with client as the outbox's client and conn as
// the test's own connection, which the registries write through. conn is marked as a fixture's
// (bustest.Fixture), so the registries create their buckets.
func newRoleRigOn(t *testing.T, url string, client *envoybustest.Client, conn *natsgo.Conn) *roleRig {
	t.Helper()
	envoybustest.Fixture(conn)
	registry := roleresolutiontest.OpenRoleRegistry(t, conn)
	sessions := roleresolutiontest.OpenSessionRegistry(t, conn, roleresolutiontest.WithSessionClock(roleRigNow))
	return &roleRig{url: url, client: client, conn: conn, registry: registry, sessions: sessions,
		database: storetest.Open(t), broker: events.NewBroker()}
}

// deps is the outbox's dependencies as cmd/dispatch wires them: role routes resolved through
// roleresolution.Buckets on the outbox's own client with the compiled window lengths and the rig's
// fixed session clock. That client also reads a role's kept lane and its drain cursor, which a
// keep's handover makes its pass over (Deps.KeptLanes).
func (r *roleRig) deps() Deps {
	return r.depsJudgedBy(roleresolution.Windows{})
}

// depsJudgedBy is deps whose role-route holders are judged by windows, as cmd/dispatch judges
// them by the two the deployment gave its listeners (roleHolderWindows, cmd/dispatch/boot_config_core.go).
func (r *roleRig) depsJudgedBy(windows roleresolution.Windows) Deps {
	if windows.Now == nil {
		windows.Now = roleRigNow
	}
	holders := roleresolution.NewBuckets(r.client, windows)
	return Deps{Store: r.database, Publisher: r.client, Broker: r.broker, RoleClaims: holders, Sessions: holders,
		KeptLanes: r.client}
}

// claim makes holder role's holder, registered with entry, as a session plugin's registration
// does (claimUnder), and fails the test when that did not come off.
func (r *roleRig) claim(t *testing.T, role, holder string, entry roleresolution.SessionEntry) {
	t.Helper()
	if err := r.claimUnder(role, holder, entry); err != nil {
		t.Fatal(err)
	}
}

// claimRegisteredAt makes holder role's holder with a session record whose last registration is
// age old: unresponsive past session.LiveWindow and gone past session.GoneHorizon, which is what
// the resolution judges it by. The record goes to the session bucket directly, since the
// registry stamps every entry it writes with now, and it is written now, so the bucket holds it
// whatever its registration says.
func (r *roleRig) claimRegisteredAt(t *testing.T, role, holder string, age time.Duration) {
	t.Helper()
	if _, _, err := r.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	r.registeredAt(t, holder, age)
}

func (r *roleRig) registeredAt(t *testing.T, holder string, age time.Duration) {
	t.Helper()
	record, err := json.Marshal(roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: roleRigNow().Add(-age).UnixMilli()})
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

func (r *roleRig) registerThenClaim(holder, role string) error {
	if err := r.sessions.Put(holder, roleresolution.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		return fmt.Errorf("register %s: %w", holder, err)
	}
	if _, _, err := r.registry.SetRole(holder, "test-machine", role, false); err != nil {
		return fmt.Errorf("claim %s for %s: %w", role, holder, err)
	}
	return nil
}

func (r *roleRig) lastStored(t *testing.T, subject string) contracts.Envelope {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stored, err := js.GetLastMsg(testnatsstream.NotificationsStream, subject)
	if err != nil {
		t.Fatalf("read the last message on %s: %v", subject, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the last message on %s: %v", subject, err)
	}
	return item
}

// sessionBucket is the session bucket on the test's own connection, which these tests read and
// write records through.
func (r *roleRig) sessionBucket(t *testing.T) (natsgo.KeyValue, error) {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js.KeyValue(envoybustest.SessionBucket)
}

// roleClaim is role's claim as the role bucket holds it now.
func (r *roleRig) roleClaim(t *testing.T, role string) roleresolution.RoleClaim {
	t.Helper()
	claim, err := r.registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	return claim
}

func (r *roleRig) release(t *testing.T, role, holder string) {
	t.Helper()
	if _, err := r.registry.Remove(context.Background(), holder, []string{contracts.RoleTopicPrefix + role}, roleresolutiontest.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
}

// countingDeps is the rig's dependencies with the outbox's two counters on a registry of its own,
// so a test can read which reason a send that was not reached was counted under, and which holder
// state a forward held pending was counted on.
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

// failureReasons is what /metrics serves of registry, the counted reasons and holder states among
// it.
func failureReasons(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return response.Body.String()
}

// routedEvent seeds issue key routed to role:role and appends a human message on it.
func (r *roleRig) routedEvent(t *testing.T, key, role string, actor model.Actor) model.Event {
	t.Helper()
	return routedEvent(t, r.database, r.broker, key, role, actor)
}

// routedEvent seeds issue key routed to role:role in database and appends a human message on it
// through broker.
func routedEvent(t *testing.T, database *store.Store, broker *events.Broker, key, role string, actor model.Actor) model.Event {
	t.Helper()
	return routedEvents(t, database, broker, key, role, actor, 1)[0]
}

// routedEvents seeds issue key routed to role:role in database and appends count human messages on
// it through broker, all in one transaction, so a batch that reads one of them reads them all.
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
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-%04x-%012d", 0x9c1e+index, number), IssueKey: new(key), Body: "for the role"}},
		})
	}
	return appendEvents(t, database, broker, written...)
}

func (r *roleRig) answerNamingRole(t *testing.T, key, role string) model.Event {
	t.Helper()
	seedIssue(t, r.database, key, new("role:"+role))
	return appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new(key), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: answeredPayload(model.Ask{ID: "3f0c9a52-7d1e-4b8a-9c64-2e5b8d1f0a37"}, "role:"+role),
	})
}

// silent fails t when anything arrives on either form of subject before the test ends.
func (r *roleRig) silent(t *testing.T, subject string) {
	t.Helper()
	for _, form := range contracts.TopicForms(subject) {
		arrived := subscribe(t, r.conn, form)
		t.Cleanup(func() {
			flushSubscriber(t, r.conn)
			select {
			case message := <-arrived:
				t.Errorf("%s carried %s, want nothing", form, message.Data)
			default:
			}
		})
	}
}

// receiver is a role holder's own subscription to its agent subject: it records every forward it
// receives and answers nothing, as a session does now that the stream's acknowledgement is a
// forward's whole answer. A scan or pass that has returned can have sent a copy this
// subscription has not taken yet, so a test reads it after one through receivedNow or handedNow.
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

// markers is what a test's subscription keeps of the markers sent to it (markers.await). Its zero
// value is ready to use.
type markers struct {
	mu    sync.Mutex
	sent  int
	taken map[string]bool
}

// markerHeader carries a marker's id. A subscription's callback hands every message to took
// first and drops the ones it reports as markers.
const markerHeader = "Envoy-Test-Marker"

// took records msg as taken when it is a marker, and reports whether it was one.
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

// await returns once the subscription has taken every message client sent to subject before the
// call. A scan returns once the stream has acknowledged each copy it sent to a
// session's agent subject: a role forward's request and a session copy's publish both answer
// with the stream's PubAck (roleForward.forward, bus's window.PublishAsync). The subscription is
// handed the same message on its own connection, which can arrive just after that
// acknowledgement on a busy machine (handedNow), so a read made the moment the outbox returns can
// miss a copy it sent.
//
// await publishes a marker on client's connection, the one the outbox's sends went out on, and
// waits under the shared bound for the subscription to take it. NATS hands one connection's
// messages to a subscription in the order they were published, and the subscription takes them
// one at a time, so once it has taken the marker it has taken every copy sent before it, a copy
// the outbox sent twice or out of order included. The marker names a stream that does not exist
// (Nats-Expected-Stream), so the stream, which captures the agent subjects, refuses to store it
// and a read of the stream does not see it; the subscription is handed it all the same.
func (m *markers) await(t *testing.T, client *envoybustest.Client, subject string) {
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

// narrowAgentCapture has the stream capture the agent subjects of holders alone, in place of every
// agent subject, and lets it capture them all again when the returned func is called or the test
// ends. A forward to any other holder is then stored nowhere, so nothing acknowledges it and
// nothing else answers one: that is the shape a role forward goes unanswered in, and the batch
// that sent it waits roleForwardAckTimeout. The holder's own subscription is handed the forward
// all the same, over core NATS. No client of the rig changes the narrowed list back.
func (r *roleRig) narrowAgentCapture(t *testing.T, holders ...string) func() {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	narrowed := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool {
		return subject == contracts.AgentTopicPrefix+">"
	})
	for _, holder := range holders {
		narrowed = append(narrowed, contracts.LegacyAgentSubject(holder))
	}
	capturing := envoybustest.SetStreamSubjects(t, js, narrowed)
	var restoreOnce sync.Once
	restore := func() {
		restoreOnce.Do(func() { envoybustest.SetStreamSubjects(t, js, capturing.Subjects) })
	}
	t.Cleanup(restore)
	return restore
}

func (recv *receiver) received() []contracts.Envelope {
	recv.mu.Lock()
	defer recv.mu.Unlock()
	return append([]contracts.Envelope(nil), recv.forwards...)
}

// receivedNow is every copy recv has taken of what client sent its holder before the call
// (markers.await).
func (recv *receiver) receivedNow(t *testing.T, client *envoybustest.Client) []contracts.Envelope {
	t.Helper()
	recv.marks.await(t, client, recv.subject)
	return recv.received()
}

// storedCopies is how many messages the stream holds on the subjects filter matches.
func storedCopies(t *testing.T, client *envoybustest.Client, filter string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: filter})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var copies uint64
	for _, count := range info.State.Subjects {
		copies += count
	}
	return copies
}

// eventState reads an event's attempts, error and destinations.
func eventState(t *testing.T, database *store.Store, id int64) (attempts int, failure *string, destinations []string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select attempt_count, publish_error, published_destinations from event_delivery where id = $1`, id,
	).Scan(&attempts, &failure, &destinations); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return attempts, failure, destinations
}

// publishFailure is an event's publish_error as a failure message must carry it: a *string
// printed with %v is its address, which tells the reader of a red nothing - the CI red that
// found this one read `publish_error 0x683b787c4e0`.
func publishFailure(failure *string) string {
	if failure == nil {
		return "none"
	}
	return *failure
}

// settledState is what the outbox has recorded of event id's sends: the attempts counted against
// it, why its last attempt failed and whether it is published, as a line for a failure message,
// and whether any of the three has been recorded at all. A forward still waiting for its holder's
// receipt has none of them, which is what the two rows that read the order of two forwards assert
// of the silent holder's event.
func settledState(t *testing.T, database *store.Store, id int64) (settled bool, state string) {
	t.Helper()
	attempts, failure, _ := eventState(t, database, id)
	published := publishedAt(t, database, id)
	return attempts != 0 || failure != nil || published != nil,
		fmt.Sprintf("attempts %d, publish error %s, published %t", attempts, publishFailure(failure), published != nil)
}

// dueNow makes a backed-off event due at once.
func dueNow(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update event_delivery_state set next_attempt_at = now() where id = $1`, id); err != nil {
		t.Fatalf("make event %d due: %v", id, err)
	}
}

// A self-subscribed holder gets the event forwarded to its own agent subject as a listener's role
// forward carries it - the role's topic, the forward's dedupe key, the event's id - and the event
// is published on the stream's acknowledgement of the copy it stored, which is a forward's whole
// answer: the holder answers nothing. The stream, which captures the holder's subject, holds that
// one copy, and nothing crosses the role's topic.
func TestARoleRouteIsForwardedToASelfSubscribedHolderAndPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_self_subscribed"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.guardedDeps(t, nil)).scan(context.Background(), unfenced{})

	forward := testwait.Receive(t, "the holder's forward", recv.arrived)
	if forward.Topic != subjectnamestest.RoleTopic(role) || forward.DedupeKey != contracts.RoleForwardDedupePrefix+fmt.Sprintf("dispatch-%d", event.ID) ||
		forward.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the holder received topic %q dedupe key %q event id %q, want the role forward of event %d",
			forward.Topic, forward.DedupeKey, forward.EventID, event.ID)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event was not published though the stream stored its forward")
	}
	attempts, failure, destinations := eventState(t, rig.database, event.ID)
	if attempts != 0 || failure != nil || !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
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

// A holder with a serving port is delivered its stored copy by the listener and never answers a
// request, so the stream's acknowledgement of that copy is the forward's answer: the event is
// published with nobody subscribed to the holder's subject, and the stream holds the forward once.
func TestARoleRouteToAHolderWithAServingPortIsPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_serving"
	rig.claim(t, role, holder, roleresolution.SessionEntry{Port: 40123})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.guardedDeps(t, nil)).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event was not published on the stream's acknowledgement: attempt_count %d, publish_error %v", attempts, failure)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 1 {
		t.Fatalf("the stream holds %d copies of the forward, want one", copies)
	}
}

// A holder registered for consumer delivery is no different: every Oh My Pi and Claude Code
// session registers with no serving port and no subscription of its own
// (session.DeliveryConsumer), and answers no forward either, since it is delivered its stored
// copy from its own consumer by the listener's relay. Its forward counts as reached on the
// stream's acknowledgement too, so the event is published on its first attempt with the role
// recorded, and the owner's next event follows in the same batch rather than waiting behind it.
func TestARoleRouteToAHolderWithNoServingPortIsPublishedOnTheStreamsAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_consumer_delivery"
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig.claim(t, role, holder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, alice)
	second := rig.laterEvent(t, "T-1", alice)

	holding(t, rig.guardedDeps(t, nil)).scan(context.Background(), unfenced{})

	for _, event := range []model.Event{first, second} {
		attempts, failure, destinations := eventState(t, rig.database, event.ID)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("event %d was not published: attempt_count %d, publish_error %v", event.ID, attempts, failure)
		}
		if attempts != 0 || failure != nil || !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
			t.Fatalf("event %d: attempt_count %d, publish_error %v, published_destinations %v: want no attempt, no error and the role route recorded",
				event.ID, attempts, failure, destinations)
		}
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 2 {
		t.Fatalf("the stream holds %d forwards on %s, want the owner's two", copies, contracts.LegacyAgentSubject(holder))
	}
}

// The event's first batch, with no role reader, reaches the issue subject and leaves the role
// route pending; once the event is due again, the role, which nobody claims, is its only
// unreached destination, and the batch that publishes it keeps the copy for the role's next
// holder, the one send it makes. A role route reached with nothing to send at all is no send of
// its batch, which TestARoleTokenNoClaimCanNameIsSkippedWithNothingKept holds.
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
	want := []string{contracts.DispatchIssueSubject("TT", "T-1", "message.created")}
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

func TestAnOutboxHandoverSkipsARoutineCopyWhenAControllerClaimsTheRole(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "reviewer"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, feedHolder)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	})
	holding(t, rig.publisherOn(publisher)).scan(t.Context(), unfenced{})

	if err := testwait.Receive(t, "the controller's claim made under the keep", claimed); err != nil {
		t.Fatal(err)
	}
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 || kept[0].EventID != envelopeKey(event.ID) || publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("role received %v in its kept lane, want the routine copy of event %d", kept, event.ID)
	}
	if got := recv.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("Dispatch handed the controller %v, want no routine copy", got)
	}
}

type roleClaimsWithControllerJoin struct {
	*roleresolution.Buckets
	role string
	join func()
	once sync.Once
}

func (r *roleClaimsWithControllerJoin) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	if role == r.role {
		r.once.Do(r.join)
	}
	return r.Buckets.RoleClaim(ctx, role)
}

func TestALiveRoleForwardSkipsAControllerClaimedDuringResolution(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const role = "reviewer"
	const ordinaryRole, ordinaryHolder = "other-reviewer", "ses_other_review"
	const otherController = "ses_other_controller"
	entry := roleresolution.SessionEntry{SelfSubscribed: true}
	rig.claim(t, role, feedHolder, entry)
	rig.claim(t, "legion-other-controller", otherController, entry)
	rig.claim(t, ordinaryRole, ordinaryHolder, entry)
	gate := rig.serveDeliveryAuthority(t, map[string]string{"legion-other-controller": otherController})
	receiver := rig.receiver(t, feedHolder)
	ordinaryReceiver := rig.receiver(t, ordinaryHolder)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	ordinary := rig.routedEvent(t, "T-2", ordinaryRole, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.deps()
	deps.ControllerDeliveryGate = true
	buckets := deps.RoleClaims.(*roleresolution.Buckets)
	initial, err := buckets.ReadControllerHolders(ctx)
	if err != nil || len(initial) != 1 {
		t.Fatalf("read the initial controller holders, want the existing other controller: %v, %v", initial, err)
	}
	if _, becameController := initial[feedHolder]; becameController {
		t.Fatalf("the ordinary holder was already a controller: %v", initial)
	}
	claimed := make(chan error, 1)
	deps.RoleClaims = &roleClaimsWithControllerJoin{
		Buckets: buckets,
		role:    role,
		join:    func() { claimed <- rig.claimWithDeliveryAuthority(ctx, gate, feedRole, feedHolder, entry) },
	}
	holding(t, deps).scan(ctx, unfenced{})

	if err := testwait.Receive(t, "the ordinary role holder's new controller claim", claimed); err != nil {
		t.Fatal(err)
	}
	if got := ordinaryReceiver.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(ordinary.ID) {
		t.Fatalf("ordinary holder received %v, want the control event %d", got, ordinary.ID)
	}
	if got := receiver.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("Dispatch forwarded %d copies of event %d after the holder became a controller, want none", len(got), event.ID)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the event did not settle after the routine role copy was skipped")
	}
	_, _, destinations := eventState(t, rig.database, event.ID)
	if slices.Contains(destinations, contracts.RoleTopicPrefix+role) {
		t.Fatalf("published destinations %v claim delivery to the skipped role", destinations)
	}
}

func TestGateOffLeavesARoutineRoleCopyPendingAndDeliversADeliberateCopy(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const role, ordinaryHolder, addressed = "reviewer", "ses_gate_off_reviewer", "ses_gate_off_addressee"
	rig.claim(t, role, ordinaryHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	ordinaryReceiver := rig.receiver(t, ordinaryHolder)
	addressedReceiver := rig.receiver(t, addressed)
	author := model.Actor{Kind: "user", ID: "alice"}
	routine := rig.routedEvent(t, "TT-1", role, author)
	seedSecondIssue(t, rig.database, "TT-2")
	deliberate := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-2"), Type: "subscription.remove_requested", Actor: author, Notify: true,
		Payload: model.SubscriptionRemovedEventPayload{SessionID: addressed, Topics: []string{"notifications.dispatch.issue.TT-2.>"}},
	})

	holding(t, rig.deps()).scan(ctx, unfenced{})
	if got := ordinaryReceiver.receivedNow(t, rig.client); len(got) != 0 {
		t.Errorf("ordinary holder got %v, want no unreserved copy while the gate is off", got)
	}
	owed, next, _, _ := eventRecord(t, rig.database, routine.ID)
	if next == nil || !slices.Contains(owed, model.OwedRoutineTargetPrefix+contracts.RoleTopicPrefix+role) || publishedAt(t, rig.database, routine.ID) != nil {
		t.Errorf("routine role copy owes %v with next attempt %v, want an unpublished retry for role %s", owed, next, role)
	}
	got := addressedReceiver.receivedNow(t, rig.client)
	if len(got) != 1 || got[0].EventID != envelopeKey(deliberate.ID) ||
		got[0].DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate || publishedAt(t, rig.database, deliberate.ID) == nil {
		t.Errorf("addressee got %v, want deliberate event %d exactly once and settled", got, deliberate.ID)
	}
}

func TestGateOffRoutineDebtDoesNotHoldDeliberateMail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		routineFirst bool
	}{
		{name: "routine first", routineFirst: true},
		{name: "deliberate first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			ctx := t.Context()
			const issue, role, holder = "TT-1", "reviewer", "ses_gate_off_same_recipient"
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			recv := rig.receiver(t, holder)
			seedIssue(t, rig.database, issue, new("role:"+role))
			author := model.Actor{Kind: "user", ID: "alice"}
			routine := model.Event{
				IssueKey: new(issue), Type: "message.created", Actor: author,
				Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new(issue), Body: "for the role"}},
			}
			deliberate := model.Event{
				IssueKey: new(issue), Type: "subscription.remove_requested", Actor: model.Actor{Kind: "session", ID: holder},
				Payload: model.SubscriptionRemovedEventPayload{SessionID: holder, Topics: []string{"notifications.dispatch.issue.TT-1.>"}},
			}
			first, second := deliberate, routine
			if tc.routineFirst {
				first, second = routine, deliberate
			}
			events := appendEvents(t, rig.database, rig.broker, first, second, deliberate)
			routineEvent, firstDeliberate := events[1], events[0]
			if tc.routineFirst {
				routineEvent, firstDeliberate = events[0], events[1]
			}
			outbox := holding(t, rig.deps())
			requireDelivered := func(want ...model.Event) {
				t.Helper()
				copies := recv.receivedNow(t, rig.client)
				var got []string
				for _, copy := range copies {
					got = append(got, copy.EventID)
					if copy.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
						t.Errorf("event %s carried class %q, want deliberate", copy.EventID, copy.DispatchDeliveryClass())
					}
				}
				var ids []string
				for _, event := range want {
					ids = append(ids, envelopeKey(event.ID))
					if publishedAt(t, rig.database, event.ID) == nil {
						t.Errorf("deliberate event %d did not settle", event.ID)
					}
				}
				if !slices.Equal(got, ids) {
					t.Errorf("holder received %v, want %v in order without the unreserved routine copy", got, ids)
				}
			}

			outbox.scan(ctx, unfenced{})
			requireDelivered(firstDeliberate, events[2])
			owed, retry, attempts, _ := eventRecord(t, rig.database, routineEvent.ID)
			if retry == nil || attempts != 1 || len(owed) == 0 || publishedAt(t, rig.database, routineEvent.ID) != nil {
				t.Errorf("routine event %d has debt %v, retry %v, attempts %d, want one unsettled attempt", routineEvent.ID, owed, retry, attempts)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
			`, routineEvent.ID); err != nil {
				t.Fatalf("keep the routine event in backoff for the next scan: %v", err)
			}
			later := appendEvent(t, rig.database, rig.broker, deliberate)
			outbox.scan(ctx, unfenced{})
			requireDelivered(firstDeliberate, events[2], later)
			_, _, attempts, _ = eventRecord(t, rig.database, routineEvent.ID)
			if attempts != 1 {
				t.Errorf("routine event has %d attempts, want 1 while it is in backoff", attempts)
			}
			subject := contracts.LegacyAgentSubject(holder)
			holds := sessionHoldsRole(rig.deps(), subject)
			by, err := copyrule.Holder(ctx, rig.database.Pool, later.ID, subject, holds)
			if err != nil || by != nil {
				t.Errorf("adopting a deliberate intent reads blocker %v, error %v, want no blocker", by, err)
			}
			by, err = copyrule.Holder(ctx, rig.database.Pool, later.ID, "routine-target:"+subject, holds)
			if err != nil || by == nil || by.EventID != routineEvent.ID {
				t.Errorf("adopting a routine intent reads blocker %v, error %v, want event %d", by, err, routineEvent.ID)
			}
		})
	}
}

// TestGateOffRefusesARoutineSessionCopyBeforeItsPublisher pins the refusal in publishAutomaticCopy:
// with DISPATCH_CONTROLLER_DELIVERY_GATE off, a routine copy to a session's subject is refused
// before the publisher is asked, and its event keeps one attempt whose error names the gate, while
// the issue's topic copy still goes out. The role tests above cannot tell this refusal from a
// delivery authority that does not answer, since both leave the role's copy pending.
func TestGateOffRefusesARoutineSessionCopyBeforeItsPublisher(t *testing.T) {
	t.Parallel()
	const session = "ses_gate_off_route"
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", new("session:"+session))
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000002", IssueKey: new("T-1"), Body: "for the route"}},
	})
	publisher := &countingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker})
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan the batch: %v", err)
	}
	subject := contracts.LegacyAgentSubject(session)
	if attempted := publisher.attempted(); slices.Contains(attempted, subject) {
		t.Errorf("the publisher was asked for %v, want no copy to %s while the gate is off", attempted, subject)
	}
	topic := contracts.DispatchIssueSubject("TT", "T-1", event.Type)
	attempts, failure, destinations := eventState(t, database, event.ID)
	if attempts != 1 || failure == nil || !strings.Contains(*failure, "DISPATCH_CONTROLLER_DELIVERY_GATE is off") || !slices.Equal(destinations, []string{topic}) {
		t.Errorf("event %d has attempt_count %d, publish_error %s and published_destinations %v, want one attempt refused while the gate is off and %s reached",
			event.ID, attempts, publishFailure(failure), destinations, topic)
	}
	if publishedAt(t, database, event.ID) != nil {
		t.Errorf("event %d was published with its route's copy refused", event.ID)
	}
}

func TestUnreadableControllerClaimsDoNotHoldDeliberateMail(t *testing.T) {
	t.Parallel()
	for _, corrupt := range []bool{false, true} {
		name := "healthy_claims"
		if corrupt {
			name = "unrelated_corrupt_claim"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			const holder = "ses_unreadable_claim_route"
			subject := contracts.LegacyAgentSubject(holder)
			target := "session:" + holder
			rig := newRoleRig(t)
			seedIssue(t, rig.database, relayIssue, &target)
			receiver := rig.receiver(t, holder)
			deps := rig.deps()
			claims := deps.RoleClaims.(*roleresolution.Buckets)
			controller := contracts.ControllerRoleToken("unrelated")
			if corrupt {
				js, err := rig.conn.JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				kv, err := js.KeyValue(envoybustest.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := kv.Put(controller, []byte(`{"holder_session_id":7}`)); err != nil {
					t.Fatal(err)
				}
			}
			if holders, err := claims.ReadControllerHolders(ctx); corrupt {
				if err == nil || !strings.Contains(err.Error(), "read claim of "+controller) {
					t.Fatalf("controller scan = %v, %v, want error from unrelated claim %s", holders, err, controller)
				}
			} else if err != nil || len(holders) != 0 {
				t.Fatalf("controller scan = %v, %v, want a healthy scan with no controller holders", holders, err)
			}
			listener := newStandInListener(t, map[string]string{holder: answersStored}, nil)
			handler, background := relayAPI(t, rig.database, rig.broker, listener.url)
			deps.Intents = background.RelayIntent
			actor := model.Actor{Kind: "user", ID: "alice"}
			routine := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "issue.updated", Actor: actor, Notify: true,
				Payload: model.IssueEventPayload{Issue: model.Issue{Title: "A routine issue update."}, Changed: []string{"title"}},
			})
			batched := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(relayIssue), Type: "subscription.remove_requested", Actor: model.Actor{Kind: "session", ID: holder},
				Payload: model.SubscriptionRemovedEventPayload{SessionID: holder, Topics: []string{"notifications.dispatch.issue.T-1.>"}},
			})

			post := createdID(t, "a later deliberate message", dispatchAs(t, handler, http.MethodPost,
				"/api/v1/issues/"+relayIssue+"/messages", map[string]any{
					"body": "A deliberate message for the dedicated relay pass.", "target": target, "delivery": "steer",
				}))
			intent := requireCommittedIntents(t, rig.database, post, 1)[0]
			if intent.EventID == nil {
				t.Fatal("the deliberate intent did not record its issue event")
			}
			if _, err := rig.database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, *intent.EventID); err != nil {
				t.Fatalf("make the deliberate event eligible for the dedicated pass: %v", err)
			}
			box := holding(t, deps)
			if end, err := scanBatch(ctx, box.deps, unfenced{}, box.instance); err != nil || end.fenced || end.natsLost {
				t.Fatalf("scan batch = %+v, %v", end, err)
			}
			if got := receiver.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(batched.ID) ||
				got[0].DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
				t.Errorf("session received %v, want the deliberate batch event %d once and no routine copy", got, batched.ID)
			}
			owed, retry, attempts, _ := eventRecord(t, rig.database, routine.ID)
			if retry == nil || attempts != 1 || !slices.Equal(owed, []string{"routine-target:" + subject}) {
				t.Errorf("routine event recorded keys %v, retry %v, attempts %d, want only its known routine recipient owed", owed, retry, attempts)
			}
			_, failed, fenced, _ := box.relayDueIntents(ctx, unfenced{}, false)
			if failed || fenced {
				t.Fatalf("dedicated intent pass failed=%t fenced=%t", failed, fenced)
			}
			if got := intentByID(t, rig.database, intent.ID); got.State != model.IntentSent || len(listener.sendsUnder(intent.DedupeID)) != 1 {
				t.Errorf("dedicated pass left the deliberate intent %s with sends %v, want one sent copy",
					got.State, listener.sendsUnder(intent.DedupeID))
			}
		})
	}
}

// A holder whose own record is past the gone horizon is gone, and the role route counts as
// reached: the event is published with nothing sent to that holder, its copy kept for the role's
// next holder as an unclaimed role's is, rather than being retried for a session that will not
// answer. The claim is not touched - releasing it is the listener's role-claim reaper's alone,
// and a resolution that released it here would take an unresponsive holder's role on the next
// event (dispatch://INFRA-392).
// The copy on the role's kept lane is the envelope as its sender sent it, kept for the holder the
// role-claim reaper's release of this claim lets claim the role next.
func TestARoleRouteWhoseHolderIsGoneKeepsTheClaimAndIsPublished(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_gone"
	rig.claimRegisteredAt(t, role, holder, roleresolution.GoneHorizon+time.Minute)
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
	if kept[0].Topic != subjectnamestest.RoleTopic(role) || kept[0].DedupeKey != key || kept[0].EventID != key {
		t.Fatalf("the kept copy is topic %q dedupe key %q event id %q, want the envelope as its sender sent it under %q",
			kept[0].Topic, kept[0].DedupeKey, kept[0].EventID, key)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 0 {
		t.Fatalf("the stream holds %d messages on the gone holder's subject, want none: the copy was kept, not sent", copies)
	}
}

// A holder whose record is there but whose last registration is past the live window is
// unresponsive, not gone: the event stays unpublished, backed off with its attempt and the
// reason, to be retried when the session answers again, and the claim stands.
func TestARoleRouteToAnUnresponsiveHolderStaysPending(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_stale"
	rig.claimRegisteredAt(t, role, holder, sessiontiming.LiveWindow+time.Minute)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})

	holding(t, rig.deps()).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event of an unresponsive holder was published")
	}
	var nextAttempt *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select next_attempt_at from event_delivery where id = $1`, event.ID).Scan(&nextAttempt); err != nil {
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

// A role route's holder is judged by the windows Dispatch was given, never by the package's
// compiled ones. Raising the gone horizon is the answer this change names for a stall longer
// than an hour, and a deployment raises it in Dispatch as well as in its listeners
// (ENVOY_SESSION_GONE_HORIZON, cmd/dispatch's roleHolderWindows): a holder silent for longer
// than the compiled hour but inside the raised horizon is unresponsive, so its event stays
// pending with the claim untouched, where the compiled windows call the same holder gone and
// publish the event with nothing sent.
//
// That publish is the harm, not a slower delivery: the listener, carrying the operator's
// horizon, still calls the holder unresponsive and keeps its role, so an event Dispatch marks
// reached with nothing sent reaches the holder never, however long it stalled
// (dispatch://INFRA-392).
func TestARoleRouteIsJudgedOnTheWindowsDispatchWasGiven(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	// Silent for longer than the compiled gone horizon, and well inside a horizon raised to
	// three hours for a deployment whose sessions stall for longer than one.
	const silence = roleresolution.GoneHorizon + 30*time.Minute
	for _, tc := range []struct {
		name    string
		role    string
		holder  string
		windows roleresolution.Windows
		pending bool
	}{
		{"the horizon the deployment raised", "reviewer", "ses_inside_raised_horizon", roleresolution.Windows{Horizon: 3 * time.Hour}, true},
		{"the compiled windows", "scribe", "ses_past_compiled_horizon", roleresolution.Windows{}, false},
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

// A holder whose session record has expired keeps its role and holds its events back.
// The test removes the record the way expiry does, without a delete marker. A missing key says
// the bucket forgot the holder, not that the holder died. The event stays pending for the
// role-claim reaper or the holder's own return to settle,
// and is not published with nothing sent. This is the case that cost a stalled Legion architect
// its role: the resolution read the expired key as a session that is gone and released the claim
// on the next event routed to the role (dispatch://INFRA-392).
func TestARoleRouteWhoseHolderSessionKeyExpiredKeepsTheClaimAndStaysPending(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_expired"
	rig.claimRegisteredAt(t, role, holder, sessiontiming.LiveWindow+time.Minute)
	claimedAt := rig.roleClaim(t, role).ClaimedAt
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(envoybustest.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := kv.Get(holder); err != nil {
		t.Fatalf("read the session record before expiry: %v", err)
	}
	// Expiry removes the record without leaving a delete marker.
	if err := js.PurgeStream("KV_"+envoybustest.SessionBucket, &natsgo.StreamPurgeRequest{
		Subject: testnats.KVSubject(envoybustest.SessionBucket, holder),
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

// An event its role's own holder acted is not forwarded back to it, as the listener skips a role
// echo: the route counts as reached and the event is published. The broker marks a session's own
// event as one that notifies nobody (events.Broker.Notify), which leaves it no route at all, so the
// row is marked to notify here: the echo is what keeps such a row from reaching its own actor.
// Unmark it so the batch reads the injected notify value rather than committed recipients.
func TestARoleRouteWhoseHolderIsTheActorIsPublishedWithoutAForward(t *testing.T) {
	t.Parallel()
	t.Run("at listener", func(t *testing.T) {
		t.Parallel()
		requireNoForwardToTheActor(t, nil)
	})
	t.Run("at service", func(t *testing.T) {
		t.Parallel()
		// Stored settles the event, so that only the list of requests tells one from none.
		served := &toldRoles{rest: rolesend.Answer{Outcome: rolesend.Stored}}
		requireNoForwardToTheActor(t, served)
		if asked := served.requests(); len(asked) != 0 {
			t.Fatalf("the role service got %+v, want nothing for the actor's own event", asked)
		}
	})
}

func requireNoForwardToTheActor(t *testing.T, sender rolesend.Sender) {
	t.Helper()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_actor"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.LegacyAgentSubject(holder))
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "session", ID: holder})
	if _, err := rig.database.Pool.Exec(context.Background(), `update events set notify = true where id = $1`, event.ID); err != nil {
		t.Fatalf("mark the event to notify: %v", err)
	}
	unmark(t, rig.database, event.ID)

	deps := rig.deps()
	deps.RoleSender = sender
	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the holder's own event was not published")
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
		t.Fatalf("published_destinations %v, want the role route counted as reached", destinations)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); copies != 0 {
		t.Fatalf("the stream holds %d forwards to the actor, want none", copies)
	}
}

// One holder's forward that Dispatch's grant denies fails only its own event: in a batch of 50
// role-routed events on distinct issues, each with a live self-subscribed holder whose forward
// the stream stores, the 49 others are published with no attempt counted, and the denied one is
// backed off.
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
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: environment})
	client, err := envoybustest.Connect(urls, envoybustest.WithEnvironment(environment), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	conn, err := testnats.AwaitConnectSeed(t, url, seed)
	if err != nil {
		t.Fatalf("connect the test's connection: %v", err)
	}
	t.Cleanup(conn.Close)
	// Mark the connection so seedRoleHolders can create missing role and session buckets.
	envoybustest.Fixture(conn)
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
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", i+1), IssueKey: new(key), Body: "for the role"}},
		}
	}
	seedRoleHolders(t, client, holders)
	seeded := appendEvents(t, rig.database, rig.broker, written...)

	counter := &sendCounter{}
	deps := rig.guardedDeps(t, nil)
	deps.Publisher = countingAdmissions{countingClient{Client: client, counter: counter}}
	holding(t, deps).scan(context.Background(), unfenced{})

	for index, event := range seeded {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		if index == denied {
			// A slow scan may retry; every denied forward must count exactly one attempt.
			denials := counter.forSubject(event.ID, subjectnamestest.RoleTopic(fmt.Sprintf("lane-%02d", index)))
			if publishedAt(t, rig.database, event.ID) != nil || denials == 0 || attempts != denials || failure == nil ||
				!strings.Contains(*failure, envoybustest.ErrPublishDenied.Error()) {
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

type countingAdmissions struct{ countingClient }

func (c countingAdmissions) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	c.counter.add(item)
	return c.Client.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
}

// A role forward its holder's resolution held pending is a wait, not a failure: it is counted on
// the outbox's hold counter under the state its holder was held on, never on the publish-failure
// counter, and its event's back-off is logged below ERROR naming that holder and that state.
// Nothing was sent, so NATS neither refused nor dropped it, while a publish failure and an ERROR
// line are what tell an operator the bus failed a send. The holder here is registered and past the
// live window; a holder nothing dates and a read that failed hold a forward pending the same way
// (forwardOf), and the event is backed off as TestARoleRouteToAnUnresponsiveHolderStaysPending
// holds.
func TestAForwardHeldByItsHoldersResolutionIsAWaitNotAFailure(t *testing.T) {
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_stale_counted"
	rig.claimRegisteredAt(t, role, holder, sessiontiming.LiveWindow+time.Minute)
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

// A role forward NATS took whose stored copy the stream did not acknowledge is counted
// unanswered, not failed: the flush confirmed the publish, so what is missing is the
// acknowledgement and not the bus. The holder here is registered and live, as a session plugin
// registers it, and the stream captures no agent subject while the batch runs, so nothing
// acknowledges the forward - and no session answers one. The forward is of an answer that names
// the role, a deliberate copy, which goes to the holder by a Request: an ordinary forward goes
// through the controller delivery gate's admission (publishAutomaticCopy), whose commit settles
// an unacknowledged write itself.
func TestAForwardTheStreamDidNotAcknowledgeIsCountedUnanswered(t *testing.T) {
	t.Parallel()
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	const role, holder = "reviewer", "ses_unacknowledged"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.serveDeliveryAuthority(t, nil)
	rig.narrowAgentCapture(t)
	event := rig.answerNamingRole(t, "T-1", role)
	deps, registry := rig.countingDeps(t)
	deps.ControllerDeliveryGate = true
	topicAck := make(chan topicAnswer, 1)
	deps.Publisher = reportTopicAck{Publisher: rig.client, result: topicAck}

	// Drive the deadline while the scan is waiting for the stream's answer.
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

// reportTopicAck observes the issue subject's ordinary send before the test expires a role
// forward. The same clock drives the topic's acknowledgement and the forward, but only the
// forward should time out. Expired with the forward, the topic send fails as not acknowledged
// ("timeout waiting for ack"), and its event keeps the owner's topic family unreached while it
// backs off, which holds every later event of that owner behind it (planChains).
type reportTopicAck struct {
	Publisher
	result chan<- topicAnswer
}

type topicAnswer struct {
	topic string
	err   error
}

func (p reportTopicAck) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return reportedTopicWindow{Sender: p.Publisher.WindowUntil(deadline), result: p.result}
}

func (p reportTopicAck) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	publisher, ok := p.Publisher.(interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, envoybustest.Keep) (envoybustest.StoredAck, error)
	})
	if !ok {
		return envoybustest.StoredAck{}, fmt.Errorf("the wrapped publisher cannot reserve delivery for %s", holder)
	}
	return publisher.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
}

func (p reportTopicAck) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	if publisher, ok := p.Publisher.(interface {
		PublishAutomaticEnvelopeUntil(context.Context, string, string, contracts.Envelope, string, envoybustest.Keep, func() time.Time) (envoybustest.StoredAck, error)
	}); ok {
		return publisher.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
	}
	return p.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
}

type reportedTopicWindow struct {
	envoybustest.Sender
	result chan<- topicAnswer
}

func (w reportedTopicWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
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

func (w reportedTopicWindow) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	sends := w.Sender.PublishBatchAsync(ctx, items)
	relayed := make(chan envoybustest.BatchOutcome, 1)
	go func() {
		answered := <-sends.Outcome
		relayed <- answered
		for i, item := range items {
			select {
			case w.result <- topicAnswer{topic: item.Subject, err: envoybustest.BatchItemAnswer(i, answered)}:
			default:
			}
		}
	}()
	return envoybustest.BatchSends{Answers: sends.Answers, Outcome: relayed}
}

func awaitTopicAck(t *testing.T, result <-chan topicAnswer, topic string) {
	t.Helper()
	answer := testwait.Receive(t, "the stream acknowledging the issue subject before the forward's deadline", result)
	if answer.topic != topic {
		t.Fatalf("the wait ended on the stream's answer to %s, want its answer to %s", answer.topic, topic)
	}
	if answer.err != nil {
		t.Fatalf("publish to the issue subject: %v", answer.err)
	}
}

// A role forward a full stream refuses is counted a failure and left to be retried. The stream
// answered, and what it answered is that it stored nothing, so the holder's consumer has no copy
// to deliver and the event is not published: its attempt is counted, its failure names the
// refusal, and the next scan, once the stream has room, forwards it again and publishes it.
// Taking that refusal for one no retry changes, which is what adding bus.ErrStreamFull to the
// ErrRefused case of sendChains' settle would do, finishes the event with no copy anywhere.
func TestARoleForwardAFullStreamRefusesIsCountedFailedAndRetried(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{MaxBytes: limit})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
	const role, holder = "reviewer", "ses_stream_full"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	rig.serveDeliveryAuthority(t, nil)
	deps.ControllerDeliveryGate = true
	envoybustest.FillStream(t, client)

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event whose role forward the full stream refused was published: nothing will send it again, and the stream holds no copy for the holder's consumer")
	}
	attempts, failure, _ := eventState(t, rig.database, event.ID)
	if attempts != 1 {
		t.Errorf("attempt_count = %d, want the refused attempt counted once so the event is retried", attempts)
	}
	if failure == nil || !strings.Contains(*failure, envoybustest.ErrStreamFull.Error()) {
		t.Errorf("publish_error = %v, want it naming %v", failure, envoybustest.ErrStreamFull)
	}
	body := failureReasons(t, registry)
	// Both destinations of the event - the role forward and the issue topic - were refused by the
	// full stream, and a refusal the stream answered is a failure the scan retries.
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 2`) {
		t.Fatalf("/metrics body = %q, want both sends the full stream refused counted failures", body)
	}
	if strings.Contains(body, `reason="refused"`) {
		t.Fatalf("/metrics body = %q counts a full stream's refusal as a destination's permanent refusal, which is recorded refused and never sent again", body)
	}

	// With room on the stream again, the retry stores the copy the holder's consumer delivers and
	// the event is published.
	if err := client.JS().PurgeStream(testnatsstream.NotificationsStream); err != nil {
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

// The outbox owes a role forward to the notification stream, not to any stream that captures
// the holder's subject. The expected-stream header must prevent the wrong stream from storing
// the request, not just keep its acknowledgement from settling the event. The forward is of an
// answer that names the role, a deliberate copy, which goes to the holder by a Request: an
// ordinary forward goes through the controller delivery gate's admission (publishAutomaticCopy),
// which stores nothing for the holder before the notification stream stores its permit.
func TestARoleForwardAnotherStreamWouldStoreStaysPending(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newRoleRigWithAckClock(t, clocktest.New(time.Time{}))
	const role, holder = "reviewer", "ses_wrong_stream"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	event := rig.answerNamingRole(t, "T-1", role)
	topic := contracts.DispatchIssueSubject("TT", "T-1", event.Type)
	if _, err := rig.database.Pool.Exec(ctx,
		`update event_delivery_state set published_destinations = array[$2::text] where id = $1`, event.ID, topic,
	); err != nil {
		t.Fatalf("record the event's topic reached: %v", err)
	}

	js := rig.client.JS()
	subject := contracts.LegacyAgentSubject(holder)
	deps := rig.guardedDeps(t, nil)
	envoybustest.RemoveStream(t, js)
	const other = "OTHER_ROLE_FORWARDS"
	envoybustest.TakeSubjectsInto(t, rig.client.Connection(), other, []string{subject})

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
		!strings.Contains(publishFailure(failure), fmt.Sprintf("expected stream %q", testnatsstream.NotificationsStream)) ||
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

	envoybustest.RemoveStreamNamed(t, js, other)
	envoybustest.ProvisionStream(t, []string{rig.url}, testnatsstream.Settings{})
	dueNow(t, rig.database, event.ID)
	if retry := scan(); retry.sent != 1 || publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("after restoring %s: batch %+v; want one forward and the event published", testnatsstream.NotificationsStream, retry)
	}
	if count := storedCopies(t, rig.client, subject); count != 1 {
		t.Fatalf("%s stores %d forwards on %s, want one", testnatsstream.NotificationsStream, count, subject)
	}
	message, err := js.GetLastMsg(testnatsstream.NotificationsStream, subject)
	if err != nil {
		t.Fatalf("read the stored forward on %s: %v", subject, err)
	}
	if got := envelopeEventID(t, message.Data); got != event.ID {
		t.Fatalf("stored forward carries event %d, want %d", got, event.ID)
	}
}

// A role route whose holder is the session the comment mentions, when that mention's send failed
// before the event was published - a receipt timeout, whose message the listener had already
// published, so the session has it - is forwarded to that holder under the mention's own key, as
// a session route's copy of a failed mention is
// (TestTheCopyOfAFailedMentionCarriesTheMentionsDedupeKey): the host has claimed that key and
// drops the copy, so the session is shown the comment once. Forwarded under the event's key, the
// holder is shown it a second time - observed on the real binaries with a role route held by the
// session a comment mentions and the listener's send answer held past Dispatch's 5 s window: the
// session received agent.<s>.<comment>:session:<s>:steer and envoy.role.forward.dispatch-<event>.
func TestARoleCopyToTheHolderWhoseOwnMentionFailedCarriesTheMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder, target = "reviewer", "s1", "session:s1"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	recv := rig.receiver(t, holder)
	deps := rig.guardedDeps(t, nil)
	route := "role:" + role
	seedIssue(t, deps.Store, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, deps.Store, "T-1", alice, "@s1 are you there?", nil)
	event := appendEvent(t, deps.Store, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new("T-1"), Body: "@s1 are you there?", Mentions: mentionOf(holder),
			},
			SuppressRoute: true, SuppressedRoute: route, SuppressedRouteSessionID: new(holder),
		},
	})
	seedMentionDelivery(t, deps.Store, commentID, holder, "failed")
	seedIntents(t, deps.Store, event, commentID)

	holding(t, deps).scan(ctx, unfenced{})

	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != 1 {
		t.Fatalf("%s was sent %d copies, want the route's one copy: %+v", holder, len(forwards), forwards)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1))
	if forwards[0].DedupeKey != want {
		t.Fatalf("the role route's copy forwarded to %s, whose own mention failed, is keyed %q, want the mention's own key %q, which its host drops",
			holder, forwards[0].DedupeKey, want)
	}
}

// A comment that mentions two sessions, both of whose mentions landed and were then recorded
// failed, is kept for the role nobody holds under the event's own key, and either of them may be
// the session that claims the role next. The copy the handover behind the keep hands to the one
// that does (handOverKept) must carry that holder's own failed mention, not the key the copy was
// stored under: a host drops only a key it has claimed itself, so a mentioned session handed the
// event's key with contracts.RoleForwardDedupePrefix in front of it is shown the comment a second
// time - its own mention's send having landed before the attempt failed.
//
// The keep cannot know which session claims the role. The kept copy therefore carries every mentioned
// session's own key (contracts.Envelope.MentionDedupeKeys) and whoever forwards it picks the
// holder's, here the outbox's own handover, and under the listener's drain the same copy reaches
// the same holder under the same key
// (TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey in cmd/listener).
//
// Nothing drains the lane here - no listener runs in this test - so the keep's handover is the
// one path the copy has to the holder, and the stream holds its one forward of it under the id
// bus.ForwardMsgID makes of that holder's key, which is what the listener's own drain would
// forward it under.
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
	// The route resolved to the first mentioned session when the comment was written, so the
	// comment names that route suppressed by it; a failed mention suppresses nothing, so the
	// event's own publish carries the role route.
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
	seedIntents(t, rig.database, event, commentID)
	// The second mentioned session, not the first, is the one that claims the role, and it claims
	// it inside the window the keep's own race leaves open.
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, second, roleresolution.SessionEntry{SelfSubscribed: true})
	})

	deps := rig.guardedDeps(t, nil)
	deps.Publisher = publisher
	holding(t, deps).scan(ctx, unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event whose only route is the unheld role was not published: attempt_count %d, publish_error %v",
			attempts, failure)
	}
	want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1))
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
	if len(stored) != 1 || stored[0] != envoybustest.ForwardMsgID(want, subject) {
		t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
			stored, subject, envoybustest.ForwardMsgID(want, subject))
	}
}

// A comment on an issue routed to a role nobody holds, both of whose mentions were delivered,
// is kept for the role's next holder under the event's own key. The map the copy carries is what
// keys it for the session that claims the role afterwards, and a session this comment mentioned
// claimed that mention's key at its host when the send landed, so a copy handed to it under the
// event's key with contracts.RoleForwardDedupePrefix in front - a key no host has claimed -
// shows it the comment a second time, beside the mention it already has.
//
// It is TestAKeptCopyHandedToTheSecondMentionedHolderCarriesItsOwnMentionsKey with the mentions
// delivered rather than failed, which is why the map the keep stores holds every settled
// mention of the comment and not its failed ones alone (decideRoleIntentCopy,
// contracts.Envelope.MentionDedupeKeys).
//
// Nothing drains the lane here - no listener runs in this test - so the keep's handover is the
// one path the copy has to the holder, and the stream holds its one forward of it under the id
// bus.ForwardMsgID makes of that holder's key.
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
	// The route is the role itself and no mention of it, so the comment suppresses nothing and
	// the role route's copy is kept for the role no session holds.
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
	seedIntents(t, rig.database, event, commentID)
	// The second mentioned session claims the role inside the window the keep's own race leaves
	// open, so the handover behind the keep is what hands it the copy.
	claimed := make(chan error, 1)
	publisher := claimedUnderTheKeep(rig.client, func() {
		claimed <- rig.claimUnder(role, second, roleresolution.SessionEntry{SelfSubscribed: true})
	})

	deps := rig.guardedDeps(t, nil)
	deps.Publisher = publisher
	holding(t, deps).scan(ctx, unfenced{})

	if err := testwait.Receive(t, "the claim made under the keep", claimed); err != nil {
		t.Fatalf("the claim made under the keep: %v", err)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("the event whose only route is the unheld role was not published: attempt_count %d, publish_error %v",
			attempts, failure)
	}
	want := contracts.AgentSendDedupeKey(second, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1))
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
	if len(stored) != 1 || stored[0] != envoybustest.ForwardMsgID(want, subject) {
		t.Fatalf("the stream holds %v on %s, want the handover's one copy under %q, the id a drain's forward of it would carry too",
			stored, subject, envoybustest.ForwardMsgID(want, subject))
	}
}

// A copy that waits on a mention holds the owner's later events back and holds no copy of its
// own event: the copies of one event have no order among themselves, the order the outbox keeps
// being the one between an owner's successive events (planChains).
//
// The staging is the one a comment written on a routed issue the role's holder claims falls
// into. The holder of the role the issue is routed to is also the session that claims the
// issue, and the comment mentions another @role:Y, which the payload pins to no session and
// whose attempt is pinned to that holder. So the holder's own mention is still being sent while
// nothing in the payload names that session: the event's role forward and its claimant copy are
// both bound for that session, on one chain, and both wait for that mention
// (decidePostIntentCopy). The holder is sent nothing of the comment in that pass; the mention
// delivers it.
//
// No copy of the event may read that wait as another event's. Held by a blocker carrying its own
// event, the event settles on an outcome settleEvent has not written yet, whose zero state
// holdBack reads as released: no delay, no mentionPendingDelay clamp, and the event read again at
// once for as long as the mention is being sent. The event settles blocked for
// mentionPendingDelay.
//
// The owner's later events are held still, which is what the wait is for: the same comment's
// edit and delete, and the edit and the delete of a message of that issue, are each bound for
// that holder on that same key, wait behind the forward, and reach the holder only once the
// comment's own copy has.
func TestAWaitingRoleForwardHoldsNoCopyOfItsOwnEvent(t *testing.T) {
	ctx := poolguard.WithTransactionTracking(context.Background())
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	const role = "routed-to-the-issues-claimant"
	const holder = "ses_claims_the_issue_and_holds_the_role"
	const bystander = "ses_mentioned_by_name"
	const unanswered = "role:unanswered-when-the-comment-was-written"
	roleTopic := subjectnamestest.RoleTopic(role)
	holderSubject := contracts.LegacyAgentSubject(holder)

	rig := newRoleRig(t)
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, roleTopic)
	recv := rig.receiver(t, holder)

	alice := model.Actor{Kind: "user", ID: "alice"}
	issue := new("T-1")
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: holder})
	body := "@" + bystander + " @" + unanswered + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	// The payload names the bystander alone: the other mention is the holder's, pinned to it by its
	// attempt and by nothing the payload carries.
	mentions := append(mentionOf(bystander), model.Mention{Target: unanswered, Delivery: "steer"})
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: issue, Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: issue, Body: body, Mentions: mentions}},
	})
	seedMentionDelivery(t, rig.database, commentID, bystander, "sent")
	seedRetriedDelivery(t, rig.database, commentID, unanswered, holder)
	seedIntents(t, rig.database, comment, commentID)
	// The owner's later events: the comment's own edit and delete, and the edit and the delete
	// of a message of the same issue. Each takes the claimant route and the issue's role route,
	// so each is bound for that holder and waits behind the forward.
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

	deps := rig.guardedDeps(t, nil)
	before := databaseNow(t, rig.database)
	holding(t, deps).scan(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	// The defect's own signature: an event held by a blocker carrying itself reads an outcome
	// settleEvent has not written, whose zero state holdBack takes for a released one.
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
		t.Fatalf("the batch logged %d released outcomes with NATS up, the first %q: the claimant copy of this very event was held by the wait of its own role forward to %s, a blocker carrying the event itself (chainSend.heldBy, settleEvent), and holdBack read that event's unwritten outcome as released",
			released, firstReleased, holder)
	}
	_, _, reached := eventState(t, rig.database, comment.ID)
	if slices.Contains(reached, holderSubject) || strings.Contains(strings.Join(reached, ","), contracts.RoleTopicPrefix) {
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

	// Round 15's finding: the owner's later events bound for that holder still wait behind the
	// waiting forward. Each kind of correction is one of them, so each is proven to take that
	// holder's destinations and to keep the order its owner's events are written in.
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

	settleMentions(t, rig.database, commentID, "sent")
	dueNow(t, rig.database, comment.ID)
	for _, event := range later {
		dueNow(t, rig.database, event.ID)
	}

	holding(t, deps).scan(ctx, unfenced{})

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

// A session that a mention of a role is pinned to is shown the comment once. The session that
// claims the issue holds the role the issue is routed to, and the comment mentions that role and
// nothing else. The payload's mention names no session: its comment_deliveries row is pinned to one
// when the mention is sent (model.MentionSessionSQL).
//
// So every copy of the comment bound for that session's own topic asks the attempt rows
// (decidePostIntentCopy). Read from the payload alone, the claimant's copy would go out under
// dispatch-<event id>, a key no mention claimed, beside the mention its host had taken under
// agent.<session>.<comment>:role:<role>:steer.
//
// A mention that failed leaves the session its copy, under that mention's own key, which is the
// second case here. The host drops that copy only when the failed send had landed after all, and
// a session no mention reached is left with nothing.
//
// Nothing else of the event is lost either: the other owner's comment in the same batch reaches
// the session that claims that issue, whom no mention of it names, under the event's own key.
func TestACommentAnUnansweredRoleMentionPinnedReachesThatSessionOnce(t *testing.T) {
	t.Parallel()
	const role = "routed-to-the-session-its-mention-pinned"
	const holder = "ses_claims_the_issue_and_holds_the_role"
	const bystander = "ses_claims_the_other_issue"
	const elsewhere = "ses_mentioned_on_the_other_issue"
	target := "role:" + role
	roleTopic := subjectnamestest.RoleTopic(role)
	holderSubject := contracts.LegacyAgentSubject(holder)
	mentionKey := func(commentID string) string {
		return contracts.AgentSendDedupeKey(holder,
			model.CommentMentionIdempotencyKey(commentID, target, "steer", 1))
	}
	// staged is that comment, with its mention's attempt in outcome, and another owner's
	// comment beside it in the same batch, mentioning a session of its own and claimed by one
	// no mention names.
	staged := func(t *testing.T, outcome string) (
		rig *roleRig, pinned, other *receiver, commentID string, comment, apart model.Event,
	) {
		t.Helper()
		rig = newRoleRig(t)
		rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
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
				// What the creating transaction records of a mention whose lookup went
				// unanswered and whose target is the issue's route: the route string alone,
				// no session.
				SuppressRoute: true, SuppressedRoute: route,
			},
		})
		seedDelivery(t, rig.database, commentID, target, holder, outcome)
		seedIntents(t, rig.database, comment, commentID)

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
		seedIntents(t, rig.database, apart, apartID)
		return rig, pinned, other, commentID, comment, apart
	}

	// claimantCopyOf fails t unless the session that claims the other owner's issue was sent
	// that comment's claimant copy, which no mention of it names it for.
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

		holding(t, rig.guardedDeps(t, nil)).scan(ctx, unfenced{})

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

		holding(t, rig.guardedDeps(t, nil)).scan(ctx, unfenced{})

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

// unconfirmedForwardSender answers every forward with the error a request returns whose publish
// the connection could not confirm: bus.ErrNotAcknowledged wrapped with bus.ErrPublishUnconfirmed,
// which is what internal/bus builds when the stream gave no answer and the flush could not
// confirm the publish either (bus's async request, "bus: request to %q: %w: %w"). Every other
// send is taken, so the forward under test is the only thing that fails. A full stream's refusal
// is no such error and never wraps ErrNotAcknowledged, which is why that case cannot hold this
// half of the rule.
type unconfirmedForwardSender struct{ publishOnly }

func (unconfirmedForwardSender) Publish(contracts.Envelope) error { return nil }

func (p unconfirmedForwardSender) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (unconfirmedForwardSender) PublishAsync(contracts.Envelope) <-chan error { return answered(nil) }

func (unconfirmedForwardSender) Request(subject string, _ contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return answered(fmt.Errorf("bus: request to %q: %w: %w", subject, envoybustest.ErrNotAcknowledged, envoybustest.ErrPublishUnconfirmed))
}

// A forward whose publish the connection could not confirm is counted failed, not unanswered,
// even though the stream did not acknowledge it either: both sentinels are on that one error, and
// unanswered means the copy stands and may yet be delivered, which an unconfirmed publish does not
// say. That is the !errors.Is(err, bus.ErrPublishUnconfirmed) half of forwardUnanswered, and this
// is the case that holds it - TestAForwardTheStreamDidNotAcknowledgeIsCountedUnanswered holds the
// other.
func TestAForwardWhosePublishWasNotConfirmedIsCountedFailed(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_unconfirmed"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	deps.Publisher = unconfirmedForwardSender{}

	holding(t, deps).scan(ctx, unfenced{})

	if at := publishedAt(t, rig.database, event.ID); at != nil {
		t.Fatalf("the event whose forward was not confirmed was published at %v, want it left for a later try", at)
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`) {
		t.Fatalf("/metrics body = %q, want the forward whose publish was not confirmed counted failed", body)
	}
	if strings.Contains(body, `reason="unanswered"`) {
		t.Fatalf("/metrics body = %q counts a forward whose publish was not confirmed as one the stream may yet have stored", body)
	}
}
