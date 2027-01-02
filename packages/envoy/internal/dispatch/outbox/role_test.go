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
// as roles.Buckets does (roles.Windows).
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

// withHeldRoles is deps whose every role roleHolder holds (heldRoles), and whose role service stores what it takes
// for that session through deps.Publisher (heldRoleSends).
func withHeldRoles(deps Deps) Deps {
	held := heldRoles{Windows: roleresolution.Windows{Now: roleRigNow}}
	deps.RoleClaims, deps.Sessions = held, held
	if deps.RoleSender == nil {
		deps.RoleSender = heldRoleSends{deps.Publisher}
	}
	if deps.Undelivered == nil {
		deps.Undelivered = nobodyTold{}
	}
	return deps
}

// errRoleBucketUnreachable is what unreadableRoleClaims answers every read of a claim with.
var errRoleBucketUnreachable = errors.New("the role bucket is unreachable")

// unreadableRoleClaims is a role-claim store whose every read of a claim fails, the shape of a
// role bucket the outbox cannot reach: the resolution answers a read error, and the role
// destination it resolves stays pending with nothing sent (roles.ResolveHolder, forwardOf).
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

// deps is the outbox's dependencies as cmd/dispatch wires them: a role's holder is read through roles.Buckets on
// the outbox's own client, and a copy for a role goes to the rig's role service.
func (r *roleRig) deps() Deps {
	holders := roleresolution.NewBuckets(r.client, roleresolution.Windows{Now: roleRigNow})
	return Deps{Store: r.database, Publisher: r.client, Broker: r.broker, RoleClaims: holders, Sessions: holders,
		KeptLanes: r.client, RoleSender: r.roleService(r.client), Undelivered: nobodyTold{}}
}

// roleService is the rig's role service, which stores through publisher.
func (r *roleRig) roleService(publisher Publisher) *rigRoleSends {
	return &rigRoleSends{publisher: publisher, holders: roleresolution.NewBuckets(r.client, roleresolution.Windows{Now: roleRigNow})}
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

// An event that its role's own holder wrote is not sent to the role: the route counts as reached and the event is
// published. The broker marks a session's own event as one that notifies nobody (events.Broker.Notify), which leaves
// it no route at all, so the row is marked to notify here. It is unmarked so that the batch reads that value and not
// the recipients recorded at the commit.
func TestARoleRouteWhoseHolderIsTheActorIsPublishedWithoutAForward(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, holder = "reviewer", "ses_actor"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "session", ID: holder})
	if _, err := rig.database.Pool.Exec(context.Background(), `update events set notify = true where id = $1`, event.ID); err != nil {
		t.Fatalf("mark the event to notify: %v", err)
	}
	unmark(t, rig.database, event.ID)
	deps, service := rig.deps(), rig.roleService(rig.client)
	deps.RoleSender = service

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the holder's own event was not published")
	}
	if _, _, destinations := eventState(t, rig.database, event.ID); !slices.Contains(destinations, subjectnamestest.RoleTopic(role)) {
		t.Fatalf("published_destinations %v, want the role route counted as reached", destinations)
	}
	if asked := service.requests(); len(asked) != 0 {
		t.Fatalf("the role service got %+v, want nothing for the actor's own event", asked)
	}
}

// A session's copy that Dispatch's grant denies fails only its own event: in a batch of 50 events on distinct
// issues, each routed to a session of its own, the 49 others are published with no attempt counted, and the denied
// one is backed off.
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
	rig := &roleRig{url: url, conn: conn, client: client, database: storetest.Open(t), broker: events.NewBroker()}
	seedIssue(t, rig.database, "T-1", new("session:"+holderOf(0)))
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		select 'T-' || (i + 1), 'TT', i + 1, 'Routed', 'session:ses_holder_' || lpad(i::text, 2, '0'),
		       '{"kind":"user","id":"alice"}', 'U'
		from generate_series(1, $1::int - 1) i
	`, count); err != nil {
		t.Fatalf("seed the routed issues: %v", err)
	}
	written := make([]model.Event, count)
	for i := range count {
		key := fmt.Sprintf("T-%d", i+1)
		written[i] = model.Event{
			IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", i+1), IssueKey: new(key), Body: "for the session"}},
		}
	}
	seeded := appendEvents(t, rig.database, rig.broker, written...)

	counter := &sendCounter{}
	deps := rig.deps()
	deps.Publisher = countingClient{Client: client, counter: counter}
	holding(t, deps).scan(context.Background(), unfenced{})

	for index, event := range seeded {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		if index == denied {
			// A slow scan may retry; every denied copy must count exactly one attempt.
			denials := counter.forSubject(event.ID, contracts.LegacyAgentSubject(holderOf(index)))
			if publishedAt(t, rig.database, event.ID) != nil || denials == 0 || attempts != denials || failure == nil ||
				!strings.Contains(*failure, envoybustest.ErrPublishDenied.Error()) {
				t.Fatalf("the denied session's event: published %v, attempt_count %d, publish_error %q; want one attempt per denied send (%d)",
					publishedAt(t, rig.database, event.ID) != nil, attempts, publishFailure(failure), denials)
			}
			continue
		}
		if publishedAt(t, rig.database, event.ID) == nil || attempts != 0 {
			t.Fatalf("event %d of session %s: published %v, attempt_count %d, publish_error %v; want it published with no attempt",
				index, holderOf(index), publishedAt(t, rig.database, event.ID) != nil, attempts, failure)
		}
	}
}

// A controller's copy that waits for its role's holder is a wait, not a failure. It is counted on the outbox's hold
// counter under the holder's state, never on the publish-failure counter, and its event's back-off is logged below
// ERROR, naming that holder and that state. A publish failure and an ERROR line are what tell an operator that a send
// failed, and nothing was sent here.
func TestAForwardHeldByItsHoldersResolutionIsAWaitNotAFailure(t *testing.T) {
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claimRegisteredAt(t, feedRole, feedHolder, sessiontiming.LiveWindow+time.Minute)
	rig.silent(t, contracts.LegacyAgentSubject(feedHolder))
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	deps, registry := rig.countingDeps(t)
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))

	holding(t, deps).scan(context.Background(), unfenced{})

	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the feed whose controller does not answer was published")
	}
	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_role_forwards_held_total{holder_state="unresponsive"} 1`) {
		t.Fatalf("/metrics body = %q, want the pending copy counted a hold under its holder's state", body)
	}
	if strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{`) {
		t.Fatalf("/metrics body = %q counts a copy that was not sent as a publish failure", body)
	}
	logged := logs.Lines(fmt.Sprintf("event_id=%d ", event.ID))
	if !strings.Contains(logged, `level=INFO msg="dispatch outbox: event waits for its role's holder"`) ||
		!strings.Contains(logged, " holder="+feedHolder+" ") || !strings.Contains(logged, " holder_state=unresponsive ") {
		t.Fatalf("the held event logged %q, want its back-off below ERROR, naming its holder and that holder's state", logged)
	}
	if strings.Contains(logged, "level=ERROR") {
		t.Fatalf("the held event logged %q, want nothing of it at ERROR: a hold is a wait, not a failure", logged)
	}
}

// A comment mentions the session that holds the role its issue is routed to, and that mention's send failed after the
// message had gone out, so the session may have it. The copy for the role names the key of that mention, under which
// Envoy forwards it to this holder, whose host has claimed the key and drops the copy. Under the event's own key the
// session would be shown the comment a second time.
func TestARoleCopyToTheHolderWhoseOwnMentionFailedCarriesTheMentionsKey(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	rig := newRoleRig(t)
	const role, holder, target = "reviewer", "s1", "session:s1"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	deps, service := rig.deps(), rig.roleService(rig.client)
	deps.RoleSender = service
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

	asked := service.requests()
	if len(asked) != 1 || asked[0].Role != role {
		t.Fatalf("the role service was asked %+v, want the route's one copy", asked)
	}
	want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1))
	if got := asked[0].Envelope.MentionDedupeKeys[holder]; got != want {
		t.Fatalf("the role's copy names the key %q for %s, whose own mention failed, want that mention's key %q, which its host drops",
			got, holder, want)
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

	before := databaseNow(t, rig.database)
	holding(t, rig.deps()).scan(ctx, unfenced{})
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
