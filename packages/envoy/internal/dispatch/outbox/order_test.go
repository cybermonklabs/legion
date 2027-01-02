package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

// holding returns an outbox on deps whose instance holds the publisher hold's row for the next
// hour, as a process the hold names does, for a test that scans it without running it: a record's
// back-offs are written only while the hold is its own (recordBatch).
func holding(t *testing.T, deps Deps) *Outbox {
	t.Helper()
	o := New(deps)
	holdRow(t, deps.Store, o.instance)
	return o
}

// holdRow writes the publisher hold's row naming holder, lapsing an hour from now on the database's
// clock (writePublisherHold).
func holdRow(t *testing.T, database *store.Store, holder uuid.UUID) {
	t.Helper()
	if err := writePublisherHold(context.Background(), database, holder); err != nil {
		t.Fatalf("write the publisher hold's row: %v", err)
	}
}

// writePublisherHold writes the publisher hold's row naming holder, lapsing an hour from now on the
// database's clock, as duty's takeHold writes it, and answers the write's error: a test makes its
// own outbox the holder with it (holdRow), and another process the holder - a takeover - with a
// fresh holder.
func writePublisherHold(ctx context.Context, database *store.Store, holder uuid.UUID) error {
	_, err := database.Pool.Exec(ctx, `
		insert into duty_holds (name, holder, expires_at, token_write) values ($1, $2, now() + interval '1 hour', $3)
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at, token_write = excluded.token_write
	`, publisherHold, holder, unfenced{}.TakeID())
	return err
}

// holdingProcess is the process the publisher hold's row names, whatever its lease says.
func holdingProcess(t *testing.T, database *store.Store) uuid.UUID {
	t.Helper()
	var holder uuid.UUID
	if err := database.Pool.QueryRow(context.Background(),
		`select holder from duty_holds where name = $1`, publisherHold).Scan(&holder); err != nil {
		t.Fatalf("read the process the publisher hold names: %v", err)
	}
	return holder
}

// statementTracer records every statement its pool's connections run, with its arguments.
type statementTracer struct {
	mu         sync.Mutex
	statements []tracedStatement
}

type tracedStatement struct {
	sql  string
	args []any
}

func (s *statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements = append(s.statements, tracedStatement{sql: data.SQL, args: slices.Clone(data.Args)})
	return ctx
}

func (s *statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *statementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		s.statements = append(s.statements, tracedStatement{sql: query.SQL, args: slices.Clone(query.Arguments)})
	}
	return ctx
}

func (s *statementTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *statementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// matching returns the statements recorded so far whose SQL holds every one of fragments.
func (s *statementTracer) matching(fragments ...string) []tracedStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []tracedStatement
	for _, statement := range s.statements {
		if !slices.ContainsFunc(fragments, func(fragment string) bool { return !strings.Contains(statement.sql, fragment) }) {
			found = append(found, statement)
		}
	}
	return found
}

// tracedStore opens a store on database's database whose every statement tracer sees: one that
// records them (statementTracer), or one that holds one of them up (heldRelease).
func tracedStore(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	config := database.Pool.Config().Copy()
	config.ConnConfig.Tracer = tracer
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a traced pool: %v", err)
	}
	pool := store.NewPool(opened)
	t.Cleanup(pool.Close)
	return &store.Store{Pool: pool}
}

// probeHook calls probing before each probe of its publisher's windows.
type probeHook struct {
	Publisher
	probing func()
}

func (c *probeHook) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return probeHookSender{Sender: c.Publisher.WindowUntil(deadline), probing: c.probing}
}

type probeHookSender struct {
	envoybustest.Sender
	probing func()
}

func (s probeHookSender) Probe(timeout time.Duration) error {
	s.probing()
	return s.Sender.Probe(timeout)
}

// An issue's events each go to its topic family and to session S. S's destination fails for the
// first event, and the first event is backed off. Two later events written while it waits reach
// the topic family at once, but S only after the first one does, and S takes all three in order.
// S is reached two ways: as a session route on its own subject, which fails when the stream stops
// capturing agent subjects, so NATS answers its publish with no responders; and as the holder of
// the issue's role, whose first forward fails because the stream, capturing no agent subject,
// acknowledges nothing of it.
func TestABackedOffEventHoldsBackOnlyItsDestination(t *testing.T) {
	t.Parallel()
	t.Run("a session route the stream does not take", holdsBackASessionRouteTheStreamRefuses)
	t.Run("a role holder whose forward the stream does not acknowledge", holdsBackARoleHolderWhoseForwardIsNotAcknowledged)
}

func holdsBackASessionRouteTheStreamRefuses(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	capturing := envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	reader := testnats.Connect(t, url)
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	notAgents := slices.DeleteFunc(slices.Clone(capturing.Subjects), func(subject string) bool {
		return subject == contracts.AgentTopicPrefix+">"
	})
	changeNotificationsStream(t, reader, func(config *jetstream.StreamConfig) { config.Subjects = notAgents })

	database := storetest.Open(t)
	broker := events.NewBroker()
	serveClientDeliveryAuthority(t, client, database)
	route := "session:S"
	seedIssue(t, database, "T-1", &route)
	write := func(body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: body}},
		})
	}
	first := write("first")
	outbox := wiredOutbox(t, database, client, client, broker)
	outbox.deps.ControllerDeliveryGate = true
	stop, retryNow := stageBlockedRetry(t, outbox, first.ID, nil)
	defer stop()
	changeNotificationsStream(t, reader, func(config *jetstream.StreamConfig) { config.Subjects = capturing.Subjects })
	second, third := write("second"), write("third")
	topic := "notifications.dispatch.issue.TT.T-1.message.created"
	waitFor(t, "the later events on the topic family while the session route is backed off", func() bool {
		bySubject, _ := streamOrder(t, reader)
		return slices.Contains(bySubject[topic], second.ID) && slices.Contains(bySubject[topic], third.ID)
	})
	retryNow(first.ID, second.ID, third.ID)

	waitFor(t, "all three events published", func() bool {
		return publishedAt(t, database, first.ID) != nil && publishedAt(t, database, second.ID) != nil &&
			publishedAt(t, database, third.ID) != nil
	})
	for _, event := range []model.Event{second, third} {
		if _, attempts := publishedDestinations(t, database, event.ID); attempts != 0 {
			t.Fatalf("event %d counted %d attempts, want none: it only waited on the first event", event.ID, attempts)
		}
	}
	session := contracts.LegacyAgentSubject("S")
	order := map[string][]int64{}
	sequence := map[string]uint64{}
	stream, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	for seq := stream.State.FirstSeq; seq <= stream.State.LastSeq; seq++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err != nil {
			t.Fatalf("read stream message %d: %v", seq, err)
		}
		if strings.HasPrefix(message.Subject, bus.ControllerDeliveryPermits) || strings.HasPrefix(message.Subject, bus.ControllerDeliveryDuplicates) {
			continue
		}
		id := envelopeEventID(t, message.Data)
		order[message.Subject] = append(order[message.Subject], id)
		sequence[fmt.Sprintf("%s %d", message.Subject, id)] = seq
	}
	want := []int64{first.ID, second.ID, third.ID}
	if !slices.Equal(order[topic], want) {
		t.Fatalf("%s holds %v, want %v", topic, order[topic], want)
	}
	if !slices.Equal(order[session], want) {
		t.Fatalf("S's subject holds %v, want %v: each event only after the one before it", order[session], want)
	}
	firstAtS := sequence[fmt.Sprintf("%s %d", session, first.ID)]
	for _, event := range []model.Event{second, third} {
		if at := sequence[fmt.Sprintf("%s %d", topic, event.ID)]; at > firstAtS {
			t.Fatalf("event %d reached the topic family at stream sequence %d, after the first event reached S at %d: it waited on S",
				event.ID, at, firstAtS)
		}
	}
}

func holdsBackARoleHolderWhoseForwardIsNotAcknowledged(t *testing.T) {
	t.Parallel()
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	const role, holder = "reviewer", "S"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	// The stream captures no agent subject until it is let capture them again, so nothing
	// acknowledges a forward to S and the first event's send runs out of time. S is handed every
	// forward over core NATS all the same, and answers none of them: nothing but the stream does.
	capturing := rig.narrowAgentCapture(t)
	var (
		mu       sync.Mutex
		arrivals []int64
		marks    markers
	)
	sub, err := rig.conn.Subscribe(contracts.LegacyAgentSubject(holder), func(msg *natsgo.Msg) {
		if marks.took(msg) {
			return
		}
		id := envelopeEventID(t, msg.Data)
		mu.Lock()
		arrivals = append(arrivals, id)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("subscribe S: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	flushSubscriber(t, rig.conn)
	taken := func() []int64 {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(arrivals)
	}
	first := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	write := func(body string) model.Event {
		return appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
		})
	}
	topic := contracts.DispatchIssueSubject("TT", "T-1", first.Type)
	topicAck := make(chan topicAnswer, 1)
	publisher := reportTopicAck{Publisher: rig.client, result: topicAck}
	outbox := wiredOutboxJudgedBy(t, rig.database, rig.client, publisher, rig.broker, roleresolution.Windows{Now: roleRigNow})
	outbox.deps.ControllerDeliveryGate = true
	rig.serveDeliveryAuthority(t, nil)
	stop, retryNow := stageBlockedRetry(t, outbox, first.ID, func() {
		awaitTopicAck(t, topicAck, topic)
		waitFor(t, "S handed the first event's forward", func() bool { return slices.Contains(taken(), first.ID) })
		expireForwardAck(t, ack)
	})
	defer stop()
	// A first event left owing the issue's subject holds the later events behind it on the topic
	// family (reportTopicAck), so the wait below would read stream snapshots until the binary's
	// give-up moment and fail inside a snapshot read; this check names that state at once.
	if destinations, _ := publishedDestinations(t, rig.database, first.ID); !slices.Equal(destinations, []string{topic}) {
		t.Fatalf("the first event reached %v, want the issue's subject acknowledged before its forward timed out: %s",
			destinations, topic)
	}
	second, third := write("second"), write("third")
	want := []int64{first.ID, second.ID, third.ID}

	waitFor(t, "all three events in order on the issue's subject while the role forward is backed off", func() bool {
		bySubject, _ := streamOrder(t, rig.conn)
		return slices.Equal(bySubject[topic], want)
	})
	for _, got := range taken() {
		if got != first.ID {
			t.Fatalf("S took event %d while the first event's forward was unacknowledged: %v", got, taken())
		}
	}
	for _, event := range []model.Event{first, second, third} {
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatalf("event %d was published before the stream stored its forward to S", event.ID)
		}
	}

	capturing()
	changeNotificationsStream(t, rig.conn, func(config *jetstream.StreamConfig) { config.AllowAtomicPublish = false })
	retryNow(first.ID, second.ID, third.ID)
	waitFor(t, "all three events published", func() bool {
		return publishedAt(t, rig.database, first.ID) != nil && publishedAt(t, rig.database, second.ID) != nil &&
			publishedAt(t, rig.database, third.ID) != nil
	})
	for _, event := range []model.Event{second, third} {
		if _, attempts := publishedDestinations(t, rig.database, event.ID); attempts != 0 {
			t.Fatalf("event %d counted %d attempts, want none: it only waited on the first event", event.ID, attempts)
		}
	}
	// Each event is marked published once the stream acknowledged its forward to S, and S is
	// handed the same message on its own connection, which can arrive just after that
	// acknowledgement on a busy machine: S is read once it has taken every forward sent to it
	// (markers.await).
	marks.await(t, rig.client, contracts.LegacyAgentSubject(holder))
	var order []int64
	for _, got := range taken() {
		if !slices.Contains(order, got) {
			order = append(order, got)
		}
	}
	if want := []int64{first.ID, second.ID, third.ID}; !slices.Equal(order, want) {
		t.Fatalf("S took events %v, want %v: each only after the one before it", order, want)
	}
}

func changeNotificationsStream(t *testing.T, conn *natsgo.Conn, change func(*jetstream.StreamConfig)) {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := stream.CachedInfo().Config
	change(&config)
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("update the stream: %v", err)
	}
}

// stageBlockedRetry records a failed first scan, then keeps that row backed off while later
// events arrive. Run takes its own hold with the same instance after the staged scan returns.
func stageBlockedRetry(t *testing.T, outbox *Outbox, id int64, driveAck func()) (stop func(), retryNow func(ids ...int64)) {
	t.Helper()
	database := outbox.deps.Store
	check := recordAttemptMoment(t, database)
	holdRow(t, database, outbox.instance)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scanned := make(chan scanEnd, 1)
	go func() { scanned <- outbox.scan(ctx, unfenced{}) }()
	if driveAck != nil {
		driveAck()
	}
	testwait.Receive(t, "the initial scan recording the failed attempt", scanned)
	check(id)
	// A real LISTEN wake after the one-second back-off must not retry the first event while
	// the test arranges the later events.
	backOffIn(t, database, id, 1, stagedAhead)
	timers := clocktest.New(time.Time{})
	stop, atRest := runResting(t, outbox, timers)
	return stop, func(ids ...int64) {
		t.Helper()
		atRest("the holder resting after reading the later events against the first's back-off")
		plantRetry(t, database, timers, ids...)
	}
}

// Session S holds issue T-1's route and follows T-1's topic family, so its relay hands it its own
// subject and T-1's topic family together, in stream order, and it drops a second copy of an event
// by its id: S takes T-1's events in the order sessionOrderRig.views reads them. Event 1 is an
// agent's message, which goes to the topic family alone, and the stream refuses its topic publish
// (no responders), so it backs off; event 2 is a person's message, which goes to the topic family
// and to S's own subject. S takes them in issue order, event 1 first, because event 2 reaches S's
// subject only once event 1 has reached the topic family: when event 2 is written while event 1
// waits out its back-off, and when both are due in one batch, where event 1's topic send is in
// flight beside it. The control sends both events to S's own subject, which refuses event 1 first,
// and S takes them in order there with or without the hold, which shows the rig reads S's view in
// stream order.
func TestASessionTakesAnOwnersEventsInOrderThroughAFailedTopicPublish(t *testing.T) {
	t.Parallel()
	t.Run("a later event written while the first backs off", func(t *testing.T) {
		t.Parallel()
		takesTheOwnersEventsInOrderThroughATopicFailure(t, false)
	})
	t.Run("both events due in one batch", func(t *testing.T) {
		t.Parallel()
		takesTheOwnersEventsInOrderThroughATopicFailure(t, true)
	})
	t.Run("control both events on the session subject", keepsTheOrderOnTheSessionsOwnSubject)
}

// sessionOrderRig is an outbox's stream with a reader of it, its original subjects, which refuse
// narrows and captureAgain puts back, and issue T-1, whose route is S.
type sessionOrderRig struct {
	client    *envoybustest.Client
	reader    *natsgo.Conn
	js        natsgo.JetStreamContext
	capturing []string
	database  *store.Store
	broker    *events.Broker
}

func newSessionOrderRig(t *testing.T) sessionOrderRig {
	t.Helper()
	_, url := testnats.Start(t)
	capturing := envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	reader := testnats.Connect(t, url)
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	database := storetest.Open(t)
	route := "session:S"
	seedIssue(t, database, "T-1", &route)
	return sessionOrderRig{client: client, reader: reader, js: js, capturing: capturing.Subjects, database: database, broker: events.NewBroker()}
}

// refuse has the stream capture no subject under prefix, so NATS answers a publish there with no
// responders.
func (r sessionOrderRig) refuse(t *testing.T, prefix string) {
	t.Helper()
	narrowed := slices.DeleteFunc(slices.Clone(r.capturing), func(subject string) bool {
		return strings.HasPrefix(subject, prefix)
	})
	if len(narrowed) == len(r.capturing) {
		t.Fatalf("no stream subject is under %q: %v", prefix, r.capturing)
	}
	changeNotificationsStream(t, r.reader, func(config *jetstream.StreamConfig) { config.Subjects = narrowed })
}

func (r sessionOrderRig) captureAgain(t *testing.T) {
	t.Helper()
	changeNotificationsStream(t, r.reader, func(config *jetstream.StreamConfig) { config.Subjects = r.capturing })
}

func (r sessionOrderRig) admittedOutbox(t *testing.T) *Outbox {
	t.Helper()
	outbox := wiredOutbox(t, r.database, r.client, r.client, r.broker)
	outbox.deps.ControllerDeliveryGate = true
	return outbox
}

func (r sessionOrderRig) write(t *testing.T, actor model.Actor, body string) model.Event {
	t.Helper()
	return appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: actor,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
	})
}

// settled reports whether a batch has written what event id came to: a hold-back or a back-off
// sets its next attempt, and a publish its published_at.
func (r sessionOrderRig) settled(t *testing.T, id int64) bool {
	t.Helper()
	var settled bool
	if err := r.database.Pool.QueryRow(context.Background(),
		`select next_attempt_at is not null or published_at is not null from events where id = $1`, id).Scan(&settled); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return settled
}

// views reads the session's own subject and the issue's in stream order. The combined view
// drops a repeated source ID, as the host does with its logical event ID.
func (r sessionOrderRig) views(t *testing.T, session string) (bySubject map[string][]int64, view []int64) {
	t.Helper()
	bySubject = map[string][]int64{}
	seen := map[int64]bool{}
	for _, message := range streamMessages(t, r.reader) {
		if !strings.HasPrefix(message.Subject, "notifications.dispatch.issue.TT.T-1.") && message.Subject != session {
			continue
		}
		id := envelopeEventID(t, message.Data)
		bySubject[message.Subject] = append(bySubject[message.Subject], id)
		if !seen[id] {
			seen[id] = true
			view = append(view, id)
		}
	}
	return bySubject, view
}

// takesTheOwnersEventsInOrderThroughATopicFailure is the case. The stream refuses the topic family
// until a batch has settled the second event, so that batch makes or holds the second event's send
// to S while the first event's topic send has not gone. oneBatch writes both events before the
// outbox starts, so its first batch reads both due and the first event's topic send is in flight
// beside the second event's. Otherwise the second is written once the first backed off, with the
// outbox stopped while the first is set not due for an hour, so no retry of it writes a sooner
// back-off and the batch that reads the second finds the first not due. Then, with the outbox
// stopped again, both are made due and the stream captures every subject, and an outbox started
// afresh publishes both in its first scan.
func takesTheOwnersEventsInOrderThroughATopicFailure(t *testing.T, oneBatch bool) {
	rig := newSessionOrderRig(t)
	serveClientDeliveryAuthority(t, rig.client, rig.database)
	rig.refuse(t, dispatchTopicPrefix)
	agent, person := model.Actor{Kind: "session", ID: "agent-other"}, model.Actor{Kind: "user", ID: "alice"}
	first := rig.write(t, agent, "first, by an agent")
	var second model.Event
	if oneBatch {
		second = rig.write(t, person, "second, by a person")
	}
	stop := runOn(t, rig.admittedOutbox(t))
	defer func() { stop() }()
	if !oneBatch {
		waitFor(t, "the first event backed off for the topic family", func() bool {
			_, attempts := publishedDestinations(t, rig.database, first.ID)
			return attempts > 0
		})
		stop()
		if _, err := rig.database.Pool.Exec(context.Background(),
			`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, first.ID); err != nil {
			t.Fatalf("hold the first event not due: %v", err)
		}
		second = rig.write(t, person, "second, by a person")
		stop = runOn(t, rig.admittedOutbox(t))
	}
	waitFor(t, "a batch settled the second event while the topic family was refused", func() bool {
		return rig.settled(t, second.ID)
	})
	stop()
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update events set next_attempt_at = null where id = any($1)`, []int64{first.ID, second.ID}); err != nil {
		t.Fatalf("make both events due: %v", err)
	}
	rig.captureAgain(t)
	stop = runOn(t, rig.admittedOutbox(t))
	waitFor(t, "both events published", func() bool {
		return publishedAt(t, rig.database, first.ID) != nil && publishedAt(t, rig.database, second.ID) != nil
	})

	topic := "notifications.dispatch.issue.TT.T-1.message.created"
	session := contracts.LegacyAgentSubject("S")
	firstTo, firstAttempts := publishedDestinations(t, rig.database, first.ID)
	secondTo, secondAttempts := publishedDestinations(t, rig.database, second.ID)
	bySubject, view := rig.views(t, session)
	want := []int64{first.ID, second.ID}
	t.Logf("event %d went to %v after %d attempts; event %d went to %v after %d attempts", first.ID, firstTo, firstAttempts, second.ID, secondTo, secondAttempts)
	t.Logf("the stream by subject: %v; S takes T-1's events as %v, want %v", bySubject, view, want)
	if want := []string{topic}; !slices.Equal(firstTo, want) {
		t.Fatalf("the first event went to %v, want only %v", firstTo, want)
	}
	if want := []string{topic, session}; !slices.Equal(secondTo, want) {
		t.Fatalf("the second event went to %v, want %v", secondTo, want)
	}
	if !slices.Equal(bySubject[topic], want) {
		t.Errorf("%s holds %v, want %v", topic, bySubject[topic], want)
	}
	if !slices.Equal(bySubject[session], []int64{second.ID}) {
		t.Errorf("S's subject holds %v, want only the second event %d", bySubject[session], second.ID)
	}
	if !slices.Equal(view, want) {
		t.Errorf("S takes T-1's events as %v, want %v: the second event reached S's subject before the first reached the topic family", view, want)
	}
}

// keepsTheOrderOnTheSessionsOwnSubject is the control: both events go to S's own subject, which
// refuses the first, and the second waits behind it on that key.
func keepsTheOrderOnTheSessionsOwnSubject(t *testing.T) {
	t.Parallel()
	rig := newSessionOrderRig(t)
	serveClientDeliveryAuthority(t, rig.client, rig.database)
	rig.refuse(t, contracts.AgentTopicPrefix)
	person := model.Actor{Kind: "user", ID: "alice"}
	first := rig.write(t, person, "first, by a person")
	stop, retryNow := stageBlockedRetry(t, rig.admittedOutbox(t), first.ID, nil)
	defer stop()
	rig.captureAgain(t)
	second := rig.write(t, person, "second, by a person")
	waitFor(t, "the second event settled behind the first", func() bool { return rig.settled(t, second.ID) })
	retryNow(first.ID, second.ID)
	waitFor(t, "both events published", func() bool {
		return publishedAt(t, rig.database, first.ID) != nil && publishedAt(t, rig.database, second.ID) != nil
	})

	session := contracts.LegacyAgentSubject("S")
	bySubject, view := rig.views(t, session)
	want := []int64{first.ID, second.ID}
	t.Logf("the stream by subject: %v; S takes T-1's events as %v, want %v", bySubject, view, want)
	if !slices.Equal(bySubject[session], want) {
		t.Errorf("S's subject holds %v, want %v", bySubject[session], want)
	}
	if !slices.Equal(view, want) {
		t.Errorf("S takes T-1's events as %v, want %v", view, want)
	}
}

// In one batch, an owner's send to a session is held back behind the owner's earlier topic send
// that failed (chainSend.after), whichever route makes it: the issue's session route, its
// claimant, or a role route's forward to the role's holder. The earlier events are agents'
// messages, which go to the topic family alone, and the last a person's, which goes to the topic
// family and to the session, all due in one scan's batch. The first event's topic send fails, so
// the last event's send to the session is never made: the first event backs off, and every later
// one is blocked behind it, with no attempt of its own and a next attempt, rather than sent or
// released. Once the topic family takes sends again, the retry reaches the session only after every
// earlier event reached the topic family. The last event's own two copies may go either way round:
// the order asked for is that each session takes an event once, a second copy dropped by its
// dedupe key, and takes one issue's events in order, so the session takes that event once
// whichever copy comes first and drops the other. Every copy the outbox sends of one event carries
// the event's event_id (dispatch-<event id>), which a host's dedupe (createDeliveryDedupe in
// envoy-client) drops a repeat by whatever its key. Its dedupe key names its event
// (contracts.DedupeKeyNamesTheUpstreamEvent) but is not always that one: it is dispatch-<event id>
// here, on the topic copy and on the session's, and on a role forward that key behind the forward
// prefix, while a new comment's copy for a session whose mention of it failed carries that
// mention's key (decidePostIntentCopy), as does a forward to a holder whose own mention failed. The
// last row has two earlier events, so the session send waits on the second's topic send, which the
// first's failure held back and which was never made.
func TestASendToASessionIsHeldBackBehindAFailedTopicSendOfItsBatch(t *testing.T) {
	t.Parallel()
	const topic = "notifications.dispatch.issue.TT.T-1.message.created"
	agent, person := model.Actor{Kind: "session", ID: "agent-other"}, model.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name  string
		route *string
		claim *model.Actor
		// copyTopic is the topic the publisher records the session's copy under: its agent
		// subject, or the role's topic for a forward to the role's holder.
		copyTopic string
		earlier   int
	}{
		{name: "the issue's session route", route: new("session:S"), copyTopic: contracts.LegacyAgentSubject("S"), earlier: 1},
		{name: "the issue's claimant", claim: &model.Actor{Kind: "session", ID: "S"}, copyTopic: contracts.LegacyAgentSubject("S"), earlier: 1},
		{name: "a role's holder by its forward", route: new("role:reviewer"), copyTopic: roleTopic, earlier: 1},
		{name: "behind a topic send that was held back itself", route: new("session:S"), copyTopic: contracts.LegacyAgentSubject("S"), earlier: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", tc.route)
			if tc.claim != nil {
				claimIssue(t, database, "T-1", *tc.claim)
			}
			write := func(actor model.Actor, body string) model.Event {
				return appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: actor,
					Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
				})
			}
			var written []model.Event
			for index := range tc.earlier {
				written = append(written, write(agent, fmt.Sprintf("earlier %d, by an agent", index+1)))
			}
			written = append(written, write(person, "last, by a person"))
			publisher := &recordingPublisher{failTopic: topic}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true})
			outbox := holding(t, deps)
			// The first attempt is one batch: a scan's wake from the owner it settles early runs
			// another batch, whose read a loaded machine delays past the first event's back-off.
			if _, err := scanBatch(ctx, deps, unfenced{}, outbox.instance); err != nil {
				t.Fatalf("scan the first attempt's batch: %v", err)
			}

			if got := topicsOf(publisher.all()); len(got) != 0 {
				t.Fatalf("the batch sent %v while the first event's topic send failed, want nothing: the last event's copy for the session went before the first event reached the topic family", got)
			}
			ids := make([]int64, 0, len(written))
			for index, event := range written {
				ids = append(ids, event.ID)
				want := 0
				if index == 0 {
					want = 1
				}
				if attempts, due := nextAttempt(t, database, event.ID); attempts != want || due == nil {
					t.Fatalf("event %d has %d attempts and next attempt %v, want %d and a next attempt: the first event backs off and each later one waits behind it, none released",
						event.ID, attempts, due, want)
				}
			}

			publisher.setFailTopic("")
			if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = null where id = any($1)`, ids); err != nil {
				t.Fatalf("make the retry due: %v", err)
			}
			outbox.scan(ctx, unfenced{})
			// All earlier events reach the issue's subject before the last event's session copy.
			// The session copy of the last event may come before or after its topic send.
			sent := publisher.all()
			prefix := slices.Repeat([]string{topic}, len(written)-1)
			if len(sent) != len(prefix)+2 || !slices.Equal(topicsOf(sent[:len(prefix)]), prefix) {
				t.Fatalf("the retry sent %v, want %v before the last event's two copies", topicsOf(sent), prefix)
			}
			last := sent[len(prefix):]
			lastTopics := topicsOf(last)
			ownerTopics := slices.DeleteFunc(slices.Clone(lastTopics), func(subject string) bool { return subject == tc.copyTopic })
			if !slices.Equal(ownerTopics, []string{topic}) {
				t.Fatalf("the last event went to %v, want the issue's subject once and one copy to %s", lastTopics, tc.copyTopic)
			}
			for _, copied := range last {
				if want := fmt.Sprintf("dispatch-%d", written[len(written)-1].ID); copied.EventID != want {
					t.Fatalf("the copy to %s carries event ID %q, want %q", copied.Topic, copied.EventID, want)
				}
				if !contracts.DedupeKeyNamesTheUpstreamEvent(copied) {
					t.Fatalf("the copy to %s carries dedupe key %q from source %q, which names no event: a host would not drop a second copy by it",
						copied.Topic, copied.DedupeKey, copied.Source)
				}
			}
			for _, copied := range last {
				if copied.Topic != roleTopic && copied.DedupeKey != copied.EventID {
					t.Fatalf("the copy to %s carries dedupe key %q, want its event ID %q", copied.Topic, copied.DedupeKey, copied.EventID)
				}
			}
			for _, event := range written {
				if publishedAt(t, database, event.ID) == nil {
					t.Fatalf("event %d is not published after the retry", event.ID)
				}
			}
		})
	}
}

// In one batch, an owner's send to a session waits for the owner's earlier topic send
// (chainSend.after). A topic send that NATS refuses for good ends that wait, as a topic send that
// reached the topic family does. NATS refused the envelope and then its stand-in
// (standInEnvelope), and the outbox never sends that subject again, so nothing of it can reach the
// session after the later event. The earlier events are agents' messages, which go to the topic
// family alone. The last is a person's message, which goes to the topic family and to S's own
// subject. All of them are due in one scan's batch, and NATS refuses every envelope to the
// issue's subject. That one scan sends the last event to S. Each event records the issue's subject
// in its refused_destinations and not in its published_destinations.
// With two earlier events, the session send waits for both earlier events' issue sends to settle.
func TestASendToASessionGoesOnPastARefusedTopicSendOfItsBatch(t *testing.T) {
	const topic = "notifications.dispatch.issue.TT.T-1.message.created"
	agent, person := model.Actor{Kind: "session", ID: "agent-other"}, model.Actor{Kind: "user", ID: "alice"}
	session := contracts.LegacyAgentSubject("S")
	for _, earlier := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d earlier events", earlier), func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(context.Background())
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", new("session:S"))
			write := func(actor model.Actor, body string) model.Event {
				return appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: actor,
					Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
				})
			}
			var written []model.Event
			for index := range earlier {
				written = append(written, write(agent, fmt.Sprintf("earlier %d, by an agent", index+1)))
			}
			last := write(person, "last, by a person")
			written = append(written, last)
			publisher := &refusingPublisher{refuse: topic, attempts: map[string]int{}}
			holding(t, withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, ControllerDeliveryGate: true})).scan(ctx, unfenced{})

			attempts, sent := publisher.snapshot()
			if attempts[topic] != 2*len(written) {
				t.Errorf("the topic family was attempted %d times, want %d: each event's envelope, then its stand-in",
					attempts[topic], 2*len(written))
			}
			if !slices.Equal(sent, []string{session}) {
				t.Fatalf("NATS took %v, want the last event's session copy alone", sent)
			}
			for _, event := range written {
				row := readRefusedRow(t, database, event.ID)
				if row.publishedAt == nil || row.attempts != 0 || row.nextAttempt != nil || row.failure != nil {
					t.Errorf("event %d has published_at %v, attempt_count %d, next_attempt_at %v and publish_error %s, want it published by the one scan: set, 0, none and none",
						event.ID, row.publishedAt, row.attempts, row.nextAttempt, publishFailure(row.failure))
				}
				reason, stored := row.refused[topic]
				if !stored || len(row.refused) != 1 || !strings.Contains(reason, envoybustest.ErrTooLarge.Error()) {
					t.Errorf("event %d has refused_destinations %v, want %s alone, with the refusal", event.ID, row.refused, topic)
				}
				want := []string{}
				if event.ID == last.ID {
					want = append(want, session)
				}
				if !slices.Equal(row.destinations, want) {
					t.Errorf("event %d has published_destinations %v, want %v", event.ID, row.destinations, want)
				}
			}
		})
	}
}

// In one batch, an owner's send to a session waits for the answers to the owner's earlier topic
// sends (chainSend.after), there the fast batch that carries the three events' topic sends.
func TestASendToASessionWaitsForTheAnswerToAnEarlierTopicSendOfItsBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:S"
	seedIssue(t, database, "T-1", &route)
	write := func(actor model.Actor, body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: actor,
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
		})
	}
	written := []model.Event{
		write(model.Actor{Kind: "session", ID: "agent-other"}, "first, by an agent"),
		write(model.Actor{Kind: "session", ID: "agent-other"}, "second, by an agent"),
		write(model.Actor{Kind: "user", ID: "alice"}, "third, by a person"),
	}
	publisher := &heldPublisher{}
	stop := scanOn(t, database, guardedOutboxOn(database, publisher, broker))
	defer stop()

	topic := "notifications.dispatch.issue.TT.T-1.message.created"
	session := contracts.LegacyAgentSubject("S")
	publisher.waitFor(t, "the topic family's batch", func() bool { return len(publisher.batched()) == 1 })
	if got, want := publisher.batched()[0], []string{topic, topic, topic}; !slices.Equal(got, want) {
		t.Fatalf("the batch holds %v, want the three events' topic sends %v", got, want)
	}
	publisher.coverThrough(0, 1)
	publisher.waitFor(t, "the first event's topic answer read", func() bool { return publisher.batchRead(0) == 1 })
	if got := publisher.sent(); len(got) != 0 {
		t.Fatalf("sent %v before the second event's topic send was answered, want nothing beside the batch", got)
	}
	publisher.coverThrough(0, 2)
	publisher.waitFor(t, "the third event's session send", func() bool { return len(publisher.sent()) >= 1 })
	if got, after := publisher.sent(), publisher.sentAfterBatchAnswers(); !slices.Equal(got, []string{session}) || after[0] != 2 {
		t.Fatalf("sent %v after %v answers of the batch were read, want the third event's session send after the topic answers of both events before it", got, after)
	}
	publisher.cover(0)
	publisher.accept(0, 1)
	waitFor(t, "the three events marked published", func() bool {
		return !slices.ContainsFunc(written, func(event model.Event) bool { return publishedAt(t, database, event.ID) == nil })
	})
	if got := publisher.sent(); len(got) != 1 {
		t.Fatalf("sent %v beside the batch, want the session send once", got)
	}
	if again := publisher.sentAgain(); len(again) > 0 {
		t.Logf("a batch read again after this one sent %v: the batch's record did not land in time (recordTimeout)", again)
	}
}

// frozenDatabaseClock answers a fixed now() on a second pool. An hour of skew also
// distinguishes a database stamp from a stamp on the process clock.
func frozenDatabaseClock(t *testing.T, database *store.Store) (*store.Store, time.Time) {
	t.Helper()
	var frozen time.Time
	if err := database.Pool.QueryRow(t.Context(), `select pg_catalog.now() + interval '1 hour'`).Scan(&frozen); err != nil {
		t.Fatalf("read the moment to freeze on the database: %v", err)
	}
	return storeWithClock(t, database, fmt.Sprintf(`
		create function testclock.now() returns timestamptz language sql stable
			as $$ select '%s'::timestamptz $$;
	`, frozen.UTC().Format(time.RFC3339Nano)), nil), frozen
}

// databaseMoment makes unqualified now() and clock_timestamp() on the returned store follow the
// hold clock: a renewal stamps its expiry with now() and reads whether the row is still live with
// clock_timestamp() (duty's renewHold). Move the database first so a renewal fired by the clock
// observes the new moment.
func databaseMoment(t *testing.T, database *store.Store, fake *clocktest.Fake) (*store.Store, func(time.Time)) {
	t.Helper()
	timed := storeWithClock(t, database, `
		create table testclock.moment (stamp timestamptz not null);
		create function testclock.now() returns timestamptz language sql stable
			as $$ select stamp from testclock.moment $$;
		create function testclock.clock_timestamp() returns timestamptz language sql stable
			as $$ select stamp from testclock.moment $$;
	`, func() {
		if _, err := database.Pool.Exec(t.Context(), `insert into testclock.moment values ($1)`, fake.Now()); err != nil {
			t.Fatalf("set the database clock's initial moment: %v", err)
		}
	})
	return timed, func(at time.Time) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update testclock.moment set stamp = $1`, at); err != nil {
			t.Fatalf("move the database clock to %s: %v", at, err)
		}
		fake.Set(at)
	}
}

// storeWithClock creates a test now() and reopens the pool with that clock first in its search path.
func storeWithClock(t *testing.T, database *store.Store, setup string, initialize func()) *store.Store {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), "create schema testclock;\n"+setup); err != nil {
		t.Fatalf("install the database's test clock: %v", err)
	}
	if initialize != nil {
		initialize()
	}
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "testclock, pg_catalog, public"
	})
}

// The bus's publish acknowledgement and initial connection pin use the same five-second bound.
const windowAckWait = 5 * time.Second

// NATS that does not acknowledge an event's envelope on a connection still current backs it off:
// no responders (no stream captures the subject) and a stream that never answers (the relay
// frozen, the connection still current) each count an attempt and record the error, and the
// event's next attempt is set on the database's clock, so it is not sent again before then. A
// connection that is lost instead releases the event with no attempt, and it is sent once NATS is
// back.
func TestAnEventNATSNeverAcknowledgesIsBackedOffAndRecorded(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, database *store.Store) model.Event {
		t.Helper()
		seedIssue(t, database, "T-1", nil)
		return appendEvent(t, database, events.NewBroker(), model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "acknowledge me"}},
		})
	}
	backedOff := func(t *testing.T, database *store.Store, event model.Event, cause string) {
		t.Helper()
		var attempts int
		var failure *string
		if err := database.Pool.QueryRow(context.Background(),
			`select attempt_count, publish_error from events where id = $1`, event.ID).Scan(&attempts, &failure); err != nil {
			t.Fatalf("read the event: %v", err)
		}
		if attempts != 1 || failure == nil || !strings.Contains(*failure, cause) || publishedAt(t, database, event.ID) != nil {
			t.Fatalf("attempt_count %d, publish_error %v, published %v: want one attempt and an error naming %q",
				attempts, failure, publishedAt(t, database, event.ID) != nil, cause)
		}
	}

	// Each case has its own NATS server and database; seed and backedOff use only their arguments.
	t.Run("no responders", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		// A client that owns no stream, on a server that has none: no stream captures the subject.
		client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { envoybustest.Close(t, client) })
		database := storetest.Open(t)
		event := seed(t, database)
		shifted, frozen := frozenDatabaseClock(t, database)
		// Freeze SQL time, not the test goroutine: even a delayed second scan is still before due.
		counter := &sendCounter{}
		outbox := holding(t, Deps{Store: shifted, Publisher: countingClient{Client: client, counter: counter}})
		outbox.scan(context.Background(), unfenced{})

		backedOff(t, database, event, "no responders")
		var nextAttempt time.Time
		if err := shifted.Pool.QueryRow(context.Background(),
			`select next_attempt_at from events where id = $1`, event.ID).Scan(&nextAttempt); err != nil {
			t.Fatalf("read the event's next attempt: %v", err)
		}
		if want := frozen.Add(retry.Delay(1)); !nextAttempt.Equal(want) {
			t.Fatalf("the next attempt is at %s, want %s on the frozen database clock", nextAttempt, want)
		}
		sent, _ := counter.of(event.ID)
		outbox.scan(context.Background(), unfenced{})
		if again, _ := counter.of(event.ID); again != sent {
			t.Fatalf("the backed-off event was sent %d more times by the next scan, want none before its back-off", again-sent)
		}
	})

	t.Run("a stream that never answers", func(t *testing.T) {
		t.Parallel()
		server, url := testnats.Start(t)
		envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
		ack := clocktest.New(time.Time{})
		client, err := envoybustest.Connect([]string{url}, envoybustest.WithPublishAcknowledgementClock(ack), envoybustest.WithLogger(envoybustest.Logger(t)))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { envoybustest.Close(t, client) })
		database := storetest.Open(t)
		event := seed(t, database)
		checkBackOff := recordAttemptMoment(t, database)
		// Thaw only when the post-acknowledgement probe starts so it can answer.
		publisher := &probeHook{Publisher: client, probing: sync.OnceFunc(server.Freeze(t))}
		outbox := holding(t, Deps{Store: database, Publisher: publisher})
		done := make(chan scanEnd, 1)
		go func() { done <- outbox.scan(t.Context(), unfenced{}) }()
		deadline := ack.Now().Add(windowAckWait)
		ack.AwaitArmedAt(t, "the stream's unanswered acknowledgement", deadline)
		crossDeadline(ack, deadline, func() {
			if publishedAt(t, database, event.ID) != nil {
				t.Fatal("the event was marked published before its acknowledgement wait ended")
			}
		})
		testwait.Receive(t, "the scan after the stream's acknowledgement deadline", done)
		backedOff(t, database, event, envoybustest.ErrNotAcknowledged.Error())
		checkBackOff(event.ID)
	})

	t.Run("a lost connection", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.Start(t)
		envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
		proxy := testnats.StartProxy(t, url)
		windows := clocktest.New(time.Time{})
		client, err := envoybustest.Connect([]string{proxy.URL()}, envoybustest.WithPromptReconnect(), envoybustest.WithWindowClock(windows), envoybustest.WithLogger(envoybustest.Logger(t)))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(func() { envoybustest.Close(t, client) })
		database := storetest.Open(t)
		event := seed(t, database)
		proxy.Cut()
		waitFor(t, "the client noticing the cut", func() bool { return !client.Connected() })
		outbox := holding(t, Deps{Store: database, Publisher: client})
		done := make(chan scanEnd, 1)
		go func() { done <- outbox.scan(t.Context(), unfenced{}) }()
		pinEnd := windows.Now().Add(windowAckWait)
		windows.AwaitArmedAt(t, "the disconnected window's connection pin", pinEnd)
		windows.Set(pinEnd)
		probeEnd := pinEnd.Add(probeTimeout)
		windows.AwaitArmedAt(t, "the disconnected window's probe pin", probeEnd)
		windows.Set(probeEnd)
		testwait.Receive(t, "the scan releasing the event after the cut", done)
		var attempts int
		var nextAttempt *time.Time
		var failure *string
		if err := database.Pool.QueryRow(context.Background(),
			`select attempt_count, next_attempt_at, publish_error from events where id = $1`, event.ID).Scan(&attempts, &nextAttempt, &failure); err != nil {
			t.Fatalf("read the event: %v", err)
		}
		if attempts != 0 || nextAttempt != nil || failure != nil || publishedAt(t, database, event.ID) != nil {
			t.Fatalf("attempt_count %d, next_attempt_at %v, publish_error %v after a lost connection, want it released untouched",
				attempts, nextAttempt, failure)
		}
		proxy.Restore()
		waitFor(t, "the client reconnecting", client.Connected)
		outbox.scan(context.Background(), unfenced{})
		if publishedAt(t, database, event.ID) == nil {
			t.Fatal("the released event was not published once NATS was back")
		}
	})
}

type cutDuringControllerRead struct {
	proxy   *testnats.Proxy
	once    sync.Once
	cut     chan struct{}
	noticed chan struct{}
}

func (r *cutDuringControllerRead) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{}, nil
}

func (r *cutDuringControllerRead) ReadControllerHolders(ctx context.Context) (map[string]struct{}, error) {
	r.once.Do(func() {
		r.proxy.Cut()
		close(r.cut)
		select {
		case <-r.noticed:
		case <-ctx.Done():
		}
	})
	return map[string]struct{}{}, nil
}

func TestABatchWhoseConnectionIsLostWhileItReadsItsDestinationsEndsAsNATSLostAtOnce(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	windows := clocktest.New(time.Time{})
	client, err := envoybustest.Connect([]string{proxy.URL()}, envoybustest.WithPromptReconnect(), envoybustest.WithWindowClock(windows))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	parent := seedMessage(t, database, "T-1", model.Actor{Kind: "user", ID: "alice"}, "the thread's first message", nil)
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "0b6f3c1e-5d0a-4c55-9a43-2f7d0f2a9c11", IssueKey: new("T-1"), Body: "a reply", InReplyTo: &parent}},
	})
	claims := &cutDuringControllerRead{proxy: proxy, cut: make(chan struct{}), noticed: make(chan struct{})}
	outbox := holding(t, Deps{Store: database, Publisher: client, RoleClaims: claims})
	done := make(chan scanEnd, 1)
	go func() { done <- outbox.scan(t.Context(), unfenced{}) }()
	var end scanEnd
	ended := false
	waitFor(t, "the batch's controller-claims read or the scan's end", func() bool {
		select {
		case <-claims.cut:
			return true
		case end = <-done:
			ended = true
			return true
		default:
			return false
		}
	})
	if ended {
		t.Fatalf("the scan ended %+v without reading the controller claims", end)
	}
	waitFor(t, "the client noticing the cut", func() bool { return !client.Connected() })
	close(claims.noticed)
	var waits []time.Time
	waitFor(t, "the scan's end or a wait of its window on the clock", func() bool {
		select {
		case end = <-done:
			ended = true
			return true
		default:
		}
		waits = windows.Armed()
		return len(waits) != 0
	})
	if !ended {
		windows.MoveAtEachArm(t)
		testwait.Receive(t, "the scan once its window's waits ran out", done)
		t.Fatalf("the batch's window waited on the clock until %v for a connection lost while the batch read its destinations, want its sends failed at once", waits)
	}
	if !end.natsLost {
		t.Fatalf("the scan ended %+v, want NATS lost", end)
	}
	var attempts int
	var nextAttempt *time.Time
	var failure *string
	if err := database.Pool.QueryRow(context.Background(),
		`select attempt_count, next_attempt_at, publish_error from events where id = $1`, event.ID).Scan(&attempts, &nextAttempt, &failure); err != nil {
		t.Fatalf("read the event: %v", err)
	}
	if attempts != 0 || nextAttempt != nil || failure != nil || publishedAt(t, database, event.ID) != nil {
		t.Fatalf("attempt_count %d, next_attempt_at %v, publish_error %v after a lost connection, want it released untouched",
			attempts, nextAttempt, failure)
	}
	proxy.Restore()
	waitFor(t, "the client reconnecting", client.Connected)
	outbox.scan(context.Background(), unfenced{})
	if publishedAt(t, database, event.ID) == nil {
		t.Fatal("the released event was not published once NATS was back")
	}
}

// countingQueryer counts every statement loadLookups sends and keeps its SQL.
type countingQueryer struct {
	store.Queryer
	statements int
	sql        map[string]struct{}
}

func (c *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	if c.sql == nil {
		c.sql = map[string]struct{}{}
	}
	c.sql[sql] = struct{}{}
	return c.Queryer.Query(ctx, sql, args...)
}

// A batch of events of every kind whose destinations need a lookup - replies to comments that
// mention their thread's author, resolutions of those threads, ask answers, replies to messages,
// comments on documents and a person's settled edits of documents, on an issue a session holds the
// claim of, and comments on an issue nobody routes or claims, whose primary document a session
// wrote, with the edit of one that mentions a session - runs eleven lookup statements, one per kind,
// and publishes every one of them. The statements are the ask followers, the ask authors, the
// issues' architects, the thread root authors a
// resolution reads, the message authors, the document authors, the outcomes of the mentions,
// which an edit reads (loadMentionOutcomes), the sessions of the threads the replies are in
// (loadCommentRecipients), the sessions of the unclaimed issues' primary documents
// (loadPrimaryDocumentAuthors), the leaves of the threads the replies, resolutions and the edit are
// in (loadThreadLeaves), and the delivery intents of the events that can carry one - a comment with
// a mention, a targeted message (loadEventIntents). The claimant costs no statement: the batch's own
// read carries the issue's claim (readBatch). A document's writers are one kind, whether a comment
// on it or an edit of it asks for them, so the edits add no statement. The statements are counted
// twice. Once where loadLookups hands each one to its queryer, for the batch the scan reads, so
// that count is of every statement one call of loadLookups runs, whatever its SQL: one more, or a
// kind the batch stops reading, fails it. And once among every statement a real scan of that
// batch runs (tracedStore), counting each whose SQL is one of the statements loadLookups ran: a
// scan that read the lookups more than once - per event, per owner, or once again - fails it. The
// second issue's events ask a kind the first's ask too (a reply to a message on it), so a read per
// owner runs that kind's statement twice.
// Unmark these events so the batch must read recipients rather than committed rows.
func TestABatchThatAsksEveryLookupKindRunsOneStatementPerKind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "claimant"})
	seedSecondIssue(t, database, "T-2")
	seedSpec(t, database, "T-2", model.Actor{Kind: "session", ID: "primary-author"})
	// Seven events of each index and the two on the second issue below: at most batchSize, so one
	// batch reads them all whatever batchSize is.
	const each = (batchSize - 2) / 7
	var seeded []model.Event
	replies := map[int]string{}
	alice := model.Actor{Kind: "user", ID: "alice"}
	for index := range each {
		writer := model.Actor{Kind: "session", ID: fmt.Sprintf("writer-%d", index)}
		root := seedComment(t, database, "T-1", writer, "Draft", nil)
		reply := uuid.NewString()
		// Every other reply's mention of its thread's author reached the author; the rest failed,
		// so their author route still carries the reply.
		delivery := "failed"
		if index%2 == 0 {
			delivery = "sent"
		}
		seedMentionDelivery(t, database, reply, writer.ID, delivery)
		replies[len(seeded)] = reply
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{
				Comment: model.Comment{
					ID: reply, IssueKey: new("T-1"), Body: "@" + writer.ID + " reviewed", ReplyTo: &root,
					Mentions: mentionOf(writer.ID),
				},
			},
		})
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "comment.resolved", Actor: alice,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: root}},
		})
		askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: fmt.Sprintf("asker-%d", index)}, "Ship it?")
		seedFollower(t, database, askID, fmt.Sprintf("follower-%d", index))
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
			Payload: answeredPayload(model.Ask{ID: askID, Question: "Ship it?"}),
		})
		message := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: fmt.Sprintf("sender-%d", index)}, "Status?", nil)
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: alice,
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Fine", InReplyTo: &message}},
		})
		document := seedDocument(t, database, new("T-1"), fmt.Sprintf("notes-%d", index), model.Actor{Kind: "session", ID: fmt.Sprintf("author-%d", index)})
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), Body: "A note", Anchor: anchorOn(document)}},
		})
		edited := seedDocument(t, database, new("T-1"), fmt.Sprintf("spec-%d", index), model.Actor{Kind: "session", ID: fmt.Sprintf("spec-author-%d", index)})
		seeded = append(seeded, model.Event{
			IssueKey: new("T-1"), Type: "artifact.human_edited", Actor: alice,
			Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: edited, Name: "spec.md", FromVersion: 1, ToVersion: 2, Editors: []string{alice.ID}},
		})
		seeded = append(seeded, model.Event{
			IssueKey: new("T-2"), Type: "comment.created", Actor: alice,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), Body: "On the second issue"}},
		})
	}
	// A reply on the second issue to a message there: the message authors are a kind the first
	// issue's events ask too, so a scan that read the lookups once per owner would run it twice.
	otherMessage := seedMessage(t, database, "T-2", model.Actor{Kind: "session", ID: "other-sender"}, "Status?", nil)
	seeded = append(seeded, model.Event{
		IssueKey: new("T-2"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-2"), Body: "Fine", InReplyTo: &otherMessage}},
	}, model.Event{
		IssueKey: new("T-2"), Type: "comment.edited", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: seedComment(t, database, "T-2", alice, "@s1 look", nil), IssueKey: new("T-2"), Body: "@s1 look again",
			Mentions: mentionOf("s1"),
		}},
	})
	seeded = appendEvents(t, database, broker, seeded...)
	for _, event := range seeded {
		unmark(t, database, event.ID)
	}
	for at, reply := range replies {
		seedIntents(t, database, seeded[at], reply)
	}

	// The batch the scan is about to read, read the same way, with its lookups run through a
	// queryer that counts them (resolveDestinations): the scan's own statements are many more than
	// its lookups, and no reading of their SQL tells a lookup from the rest.
	ctx := context.Background()
	reading := Deps{Store: database}
	reading.lanes = newLanes(func() {})
	pending, stopped, _, err := readBatch(ctx, reading, holding(t, reading).instance)
	if err != nil || stopped {
		t.Fatalf("read the batch: stopped %v, %v", stopped, err)
	}
	if len(pending) != len(seeded) {
		t.Fatalf("the batch read %d events, want all %d", len(pending), len(seeded))
	}
	want := newWanted()
	for _, read := range pending {
		item, err := envelope(read.event, read.slug, read.record)
		if err != nil {
			t.Fatalf("build event %d's envelope: %v", read.event.ID, err)
		}
		_, _ = eventDestinations(&batchEvent{pendingEvent: read, item: item}, want)
	}
	counted := &countingQueryer{Queryer: database.Pool}
	if _, err := loadLookups(ctx, counted, nil, want); err != nil {
		t.Fatalf("read the batch's lookups: %v", err)
	}
	const lookupKinds = 11
	_, readsArchitects := counted.sql[issueArchitectRoutesSQL]
	_, readsAskAuthors := counted.sql[askSessionAuthorsSQL]
	if counted.statements != lookupKinds || !readsArchitects || !readsAskAuthors {
		t.Fatalf("the batch of %d events ran %d lookup statements, architect lookup present=%t, ask author lookup present=%t; want %d including both",
			len(seeded), counted.statements, readsArchitects, readsAskAuthors, lookupKinds)
	}
	t.Logf("the batch of %d events ran %d lookup statements", len(seeded), counted.statements)

	tracer := &statementTracer{}
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: publisher, ControllerDeliveryGate: true}).scan(ctx, unfenced{})
	scanned := 0
	for _, statement := range tracer.matching() {
		if _, ok := counted.sql[statement.sql]; ok {
			scanned++
		}
	}
	if scanned != lookupKinds {
		t.Fatalf("the scan of the batch ran %d lookup statements, want %d: one per kind", scanned, lookupKinds)
	}
	t.Logf("the scan of the batch ran %d lookup statements", scanned)

	for _, event := range seeded {
		if publishedAt(t, database, event.ID) == nil {
			t.Fatalf("event %d (%s) was not published", event.ID, event.Type)
		}
	}
	agents, claimant := 0, 0
	for _, item := range publisher.all() {
		if strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) {
			agents++
		}
		if item.Topic == contracts.LegacyAgentSubject("claimant") {
			claimant++
		}
	}
	// Each comment reply whose mention failed reaches its thread's author, each resolution its
	// thread root's author, each ask answer its two followers, each message reply its parent's
	// sender, each person's edit the edited document's author, each comment on the unclaimed
	// issue and the one edit of a comment there its spec's author, and the one reply on it its
	// parent's sender; and every reply, resolution, answer, message and comment on the claimed
	// issue - a person's - reaches the claimant, which an edit, no claimant event, does not. Each
	// comment on a document of the claimed issue reaches that document's author no more: on an
	// issue a session claims, the credits of a document are no second reason to deliver what the
	// claimant already hears on its own topic (addAuthorRoutes). The read of those credits is made
	// all the same, so the statement count above is unchanged.
	if want := each * 5; claimant != want {
		t.Fatalf("the batch reached the claimant %d times, want %d", claimant, want)
	}
	if want := each/2 + each*6 + each*5 + 2; agents != want {
		t.Fatalf("the batch reached %d sessions' own subjects, want %d", agents, want)
	}
}

// One row no recipient read can take, among a batch's many ids of that read, fails only the event
// that asked it, and costs the batch a run of each half of the refused statement's ids, and of each
// refused half's halves down to that id alone (loadRecipients): at most 2*ceil(log2(n)) more
// statements for n ids, where a run of each id alone would cost n.
// Unmark the edits so the batch must read the broken credit.
func TestOneBrokenRowOfARecipientReadCostsTheBatchAboutTwoStatementsPerHalving(t *testing.T) {
	t.Parallel()
	const n = 64
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	edits := make([]model.Event, n)
	var broken string
	for index := range n {
		issueKey := fmt.Sprintf("T-%d", index+1)
		if index > 0 {
			if _, err := database.Pool.Exec(context.Background(), `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ($1, 'TT', $2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
			`, issueKey, index+1); err != nil {
				t.Fatalf("create issue %s: %v", issueKey, err)
			}
		}
		author := model.Actor{Kind: "session", ID: fmt.Sprintf("author-%d", index)}
		document := seedDocument(t, database, new(issueKey), "spec", author, []model.Actor{author})
		if index == n/3 {
			broken = document
		}
		edits[index] = model.Event{
			IssueKey: new(issueKey), Type: "artifact.human_edited", Actor: alice,
			Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: document, Name: "spec.md", FromVersion: 1, ToVersion: 2, Editors: []string{alice.ID}},
		}
	}
	edits = appendEvents(t, database, broker, edits...)
	for _, edit := range edits {
		unmark(t, database, edit.ID)
	}
	breakDocumentCredits(t, database, broken)

	tracer := &statementTracer{}
	deps := Deps{Store: tracedStore(t, database, tracer), Publisher: &recordingPublisher{}, ControllerDeliveryGate: true}
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for index, edit := range edits {
		row := readEventRow(t, database, edit.ID)
		if index == n/3 {
			if row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil {
				t.Fatalf("the edit of the broken document has published_at %v, attempt_count %d and next_attempt_at %v, want it backed off",
					row.publishedAt, row.attempts, row.nextAttempt)
			}
			continue
		}
		want := []string{contracts.LegacyAgentSubject(fmt.Sprintf("author-%d", index))}
		if row.publishedAt == nil || row.attempts != 0 || !slices.Equal(agentTopics(row.destinations), want) {
			t.Fatalf("edit %d has published_at %v, attempt_count %d and published_destinations %v, want it published to %v",
				index, row.publishedAt, row.attempts, row.destinations, want)
		}
	}
	reads := len(tracer.matching("artifact_versions"))
	if limit := 1 + 2*int(math.Ceil(math.Log2(n))); reads > limit {
		t.Fatalf("the batch ran %d document credit reads for %d documents, one broken, want at most %d", reads, n, limit)
	}
	t.Logf("the batch ran %d document credit reads for %d documents, one broken", reads, n)
}

// eventUpdates is how many rows of events the test's database has updated, as its statistics count
// them. A backend's pending counters are local to that connection, so it has each idle connection
// flush its own first. A caller reads it once the writes it counts have returned, so every
// connection that could have written is idle.
func eventUpdates(t *testing.T, database *store.Store) int64 {
	t.Helper()
	ctx := context.Background()
	func() {
		for _, conn := range storetest.IdleConnections(t, ctx, database.Pool) {
			defer conn.Release()
			// Force a flush when this statement's transaction ends.
			if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
				t.Fatalf("flush this session's statistics: %v", err)
			}
		}
	}()
	var count int64
	if err := database.Pool.QueryRow(ctx,
		`select n_tup_upd from pg_stat_user_tables where relid = 'events'::regclass`).Scan(&count); err != nil {
		t.Fatalf("read the events table's updates: %v", err)
	}
	return count
}

// An event is written once, when its batch records it: reading the batch writes nothing, so however
// many destinations it has, a published event costs its row exactly one update. Each event goes to
// T-1's issue subject first, then to its routes.
func TestAPublishedEventIsWrittenOnce(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		destinations int
		seed         func(t *testing.T, database *store.Store, broker *events.Broker) model.Event
	}{
		{1, func(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
			return appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "no route"}},
			})
		}},
		{3, func(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
			root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
			return appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
				}},
			})
		}},
		{7, func(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
			askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "asker"}, "Ship it?")
			for index := range 4 {
				seedFollower(t, database, askID, fmt.Sprintf("follower-%d", index))
			}
			return appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
				Payload: answeredPayload(model.Ask{ID: askID, Question: "Ship it?"}),
			})
		}},
	} {
		t.Run(fmt.Sprintf("%d destinations", tc.destinations), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "role:reviewer"
			seedIssue(t, database, "T-1", &route)
			if tc.destinations == 1 {
				if _, err := database.Pool.Exec(ctx, `update issues set route = null where key = 'T-1'`); err != nil {
					t.Fatalf("clear the route: %v", err)
				}
			}
			const published = 3
			var seeded []model.Event
			for range published {
				seeded = append(seeded, tc.seed(t, database, broker))
			}
			before := eventUpdates(t, database)
			holding(t, withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{}, ControllerDeliveryGate: true})).scan(ctx, unfenced{})
			for _, event := range seeded {
				if publishedAt(t, database, event.ID) == nil {
					t.Fatalf("event %d was not published", event.ID)
				}
				issue := contracts.DispatchIssueSubject("TT", "T-1", event.Type)
				if destinations, _ := publishedDestinations(t, database, event.ID); len(destinations) != tc.destinations || destinations[0] != issue {
					t.Fatalf("event %d reached %v, want %d destinations, T-1's issue subject %s first", event.ID, destinations, tc.destinations, issue)
				}
			}
			if written := eventUpdates(t, database) - before; written != published {
				t.Fatalf("publishing %d events of %d destinations each updated events %d times, want %d: one write per event",
					published, tc.destinations, written, published)
			}
		})
	}
}

// planNode is one node of EXPLAIN (FORMAT JSON)'s plan.
type planNode struct {
	NodeType         string     `json:"Node Type"`
	Relation         string     `json:"Relation Name"`
	Index            string     `json:"Index Name"`
	ActualLoops      float64    `json:"Actual Loops"`
	RemovedByFilter  float64    `json:"Rows Removed by Filter"`
	RemovedByRecheck float64    `json:"Rows Removed by Index Recheck"`
	SharedHit        int64      `json:"Shared Hit Blocks"`
	SharedRead       int64      `json:"Shared Read Blocks"`
	Plans            []planNode `json:"Plans"`
}

func (n planNode) walk(visit func(planNode)) {
	if n.ActualLoops > 0 {
		visit(n)
	}
	for _, child := range n.Plans {
		child.walk(visit)
	}
}

// eventsBlocks sums the shared blocks, hit and read, of each node under n that scans events. A
// node's count holds its children's, so the sum takes such a node and nothing below it.
func (n planNode) eventsBlocks() int64 {
	if n.Relation == "events" || n.Relation == "event_delivery_state" || n.Relation == "event_delivery_queue" {
		return n.SharedHit + n.SharedRead
	}
	var blocks int64
	for _, child := range n.Plans {
		blocks += child.eventsBlocks()
	}
	return blocks
}

// explainedPlan is one EXPLAIN of the claim: the plan's root node, and the JSON body the failure
// messages print.
type explainedPlan struct {
	root planNode
	body []byte
}

// claimCost is what the claim costs at one backlog size: the rows Postgres read from events while
// it ran, the blocks its scans of events fetched from events and its indexes as it ran, the ids it
// returned, and the plans it was explained with.
type claimCost struct {
	backlog     int
	rowsRead    int64
	seqRead     int64
	blocks      int64
	kept        []int64
	unpublished []int64
	plans       []explainedPlan
	fastest     float64
}

// claimReads measures one run of the claim on conn, inside a transaction it rolls back: the rows
// Postgres read from events, all of them and the ones a sequential scan read, the blocks the
// claim's scans of events fetched from events and its indexes as it ran, and the ids it returned.
// The counted statement is one EXPLAIN (ANALYZE, BUFFERS) of the claim, and the ids come from a run
// of the claim after it, since EXPLAIN discards the rows. The rows are what
// pg_stat_xact_user_tables counted across that statement: a counter counts for the whole backend
// until the backend reports it, which it does only between transactions, so each figure is the
// counter's difference across the statement rather than the counter itself. The blocks are the
// shared hits and reads of each node of the statement's plan that scans events
// (planNode.eventsBlocks), which EXPLAIN counts apart from the reads of planning
// (explain.c:348-369): the figure is the claim's run and nothing of its planning, and it adds a hit
// and a read alike, so whether a block was in the shared buffers does not move it.
//
// No reset of this backend's caches reaches the blocks. Postgres resets the caches of a backend that
// falls too far behind the server's one queue of catalog changes, which holds 4,096 of them and
// takes every database's (SICleanupQueue, sinvaladt.c:599-621), and the backend takes the reset
// where it next accepts invalidation messages (sinval.c:100-105, inval.c:916-918 and 791). A reset
// drops every index's copy of its btree metapage (relcache.c:3084-3087 and 3143-3149, then
// 2585-2588), so the next descent into the index reads the metapage again (nbtpage.c:361-402).
// Taken before the statement's planning, a reset costs planning alone: the planner reads the
// metapage of each btree index of each table the claim names where the backend holds no copy, and
// keeps one (plancat.c:491-494, nbtree.c:1788-1791, nbtpage.c:679-703), so the run's descents read
// none. After its parse, the claim's planning and run accept invalidation messages only where they
// take a lock on a relation (lmgr.c:107-305), which passes by a lock the transaction holds already
// (lmgr.c:134, lock.c:939-945), and where they call a function whose calls are tracked
// (pgstat_function.c:79-84 and 110-112), which no built-in function is (fmgr.c:174), the only kind
// the claim calls. The transaction holds each such lock before the statement. An explain of the
// claim takes its tables, at parse analysis, and every index of each, in planning
// (plancat.c:240-256), which the run opens under the same locks (execUtils.c:851,
// nodeIndexscan.c:977-978, nodeBitmapIndexscan.c:276-277); it plans the claim without running it,
// and the counted statement's own planning leaves the caches and metapage copies as the explain
// does, so the figure does not depend on it. claimLocksSQL takes each catalog and each of its
// indexes, which a cache miss in planning or in the run opens and closes again
// (catcache.c:1554-1598, genam.c:400 and 614), and the toast tables this role may read. A role that
// is not a superuser may not read a catalog's toast table, which a miss opens only for a catalog
// value stored out of line: after a reset taken just before it, the counted statement read no row
// of a toast table, on this pod's PostgreSQL 18.7 on 2026-12-19. Before planning, parse analysis
// accepts invalidation messages whatever locks the transaction holds (relation.c:181-182, from
// parse_relation.c:1473), and so does a backend reading from the client (postgres.c:512-513), so a
// reset is taken there or after the statement.
//
// A reset moves neither row figure: what it makes the backend read again is catalogs and btree
// metapages, and neither is a row of events.
func claimReads(t *testing.T, conn *pgxpool.Conn, claim tracedStatement) (rowsRead, seqRead, blocks int64, kept []int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "explain "+claim.sql, claim.args...); err != nil {
		t.Fatalf("lock the tables the claim reads and their indexes: %v\n%s", err, claim.sql)
	}
	if _, err := tx.Exec(ctx, claimLocksSQL); err != nil {
		t.Fatalf("lock the catalogs and the toast tables: %v", err)
	}
	before := readEventsRows(t, tx)
	var explained []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+claim.sql, claim.args...).Scan(&explained); err != nil {
		t.Fatalf("count what the claim read from events: %v\n%s", err, claim.sql)
	}
	after := readEventsRows(t, tx)
	var plan []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(explained, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the counted plan: %v\n%s", err, explained)
	}
	blocks = plan[0].Plan.eventsBlocks()

	claimed, err := tx.Query(ctx, claim.sql, claim.args...)
	if err != nil {
		t.Fatalf("run the claim: %v\n%s", err, claim.sql)
	}
	columns := make([]any, len(claimed.FieldDescriptions()))
	var id int64
	columns[0] = &id
	for claimed.Next() {
		if err := claimed.Scan(columns...); err != nil {
			t.Fatalf("read the claim's event id: %v", err)
		}
		kept = append(kept, id)
	}
	if err := claimed.Err(); err != nil {
		t.Fatalf("run the claim: %v\n%s", err, claim.sql)
	}
	seqRead = after.seq - before.seq
	return seqRead + after.fetched - before.fetched, seqRead, blocks, kept
}

// eventsRows is what pg_stat_xact_user_tables has counted of events in this backend so far: the
// rows sequential scans read and the rows index scans fetched. It holds no row for events until
// the transaction has read it, so each sum answers 0 rather than no row at all.
type eventsRows struct {
	seq, fetched int64
}

func readEventsRows(t *testing.T, tx pgx.Tx) (counted eventsRows) {
	t.Helper()
	if err := tx.QueryRow(context.Background(), `
		select coalesce(sum(seq_tup_read), 0), coalesce(sum(idx_tup_fetch), 0)
		from pg_stat_xact_user_tables where relname in ('events', 'event_delivery_state', 'event_delivery_queue')`,
	).Scan(&counted.seq, &counted.fetched); err != nil {
		t.Fatalf("read what Postgres counted of events: %v", err)
	}
	return counted
}

// claimLocksSQL takes an access share lock, for the rest of its transaction, on each catalog and
// each of its indexes: an explain of a select from a table plans it, which takes the table and
// every index of it (plancat.c:240-256). It explains a select from each catalog this role may read
// and, for pg_statistic, pg_statistic_ext_data, pg_authid and pg_user_mapping, which only a
// superuser may read, from the view every role may read it through; that leaves pg_largeobject,
// which only the large-object functions read, to a superuser. Then it does the same for the toast
// table of each relation the transaction holds a lock on, where this role may read it: the claim's
// tables', and each catalog's, which only a superuser may read.
const claimLocksSQL = `
	do $$
	declare
		relation regclass;
	begin
		for relation in
			select oid from pg_class
			where relnamespace = 'pg_catalog'::regnamespace and relkind = 'r' and has_any_column_privilege(oid, 'select')
			union all
			select unnest(array['pg_stats', 'pg_stats_ext', 'pg_roles', 'pg_user_mappings']::regclass[])
		loop
			execute format('explain select from %s', relation);
		end loop;
		for relation in
			select distinct c.reltoastrelid from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.reltoastrelid <> 0
			  and has_schema_privilege('pg_toast', 'usage') and has_table_privilege(c.reltoastrelid, 'select')
		loop
			execute format('explain select from %s', relation);
		end loop;
	end
	$$`

func vacuumUntilAllVisible(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	flush, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the synchronous commit: %v", err)
	}
	defer flush.Rollback(ctx)
	for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
		if _, err := flush.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var commits, defaultCommits string
	if err := flush.QueryRow(ctx, `select setting, reset_val from pg_settings where name = 'synchronous_commit'`).Scan(&commits, &defaultCommits); err != nil {
		t.Fatalf("read the transaction's synchronous_commit: %v", err)
	}
	if err := flush.Commit(ctx); err != nil {
		t.Fatalf("commit synchronously: %v", err)
	}
	named := strings.Join(tables, ", ")
	visible := testwait.Until(t, "every page of "+named+" all-visible", func() (string, bool) {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum (index_cleanup on) "+named); err != nil {
			t.Fatalf("vacuum %s: %v", named, err)
		}
		var pages string
		var every bool
		if err := database.Pool.QueryRow(ctx, `
			select string_agg(format('%s %s of %s pages', relname, relallvisible, relpages), ', ' order by relname),
			       bool_and(relpages > 0 and relallvisible = relpages)
			from pg_class
			where oid in (select name::regclass from unnest($1::text[]) as name)`, tables,
		).Scan(&pages, &every); err != nil {
			t.Fatalf("read the visibility of %s: %v", named, err)
		}
		return pages, every
	})
	t.Logf("the fixture committed once with synchronous_commit %s, where the session's default is %s, and its vacuum left all-visible: %s",
		commits, defaultCommits, visible)
}

// measureClaim seeds a database of its own with backlog backed-off events and backlog pending
// commands, ten events the publisher has sent and ten it has not, and reports what the statement
// choosing a batch costs there. Each size needs its own database: events.id is a sequence, so rows
// added to a seeded database after the fresh events carry higher ids, which the plan never walks.
func measureClaim(t *testing.T, backlog int) claimCost {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	// Postgres takes several statements in one round trip only over the simple protocol, so the
	// backlog's size goes into the text rather than into a bound parameter.
	seed := strings.ReplaceAll(`
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'O-' || n, 'TT', 100 + n, 'Waiting', '{"kind":"user","id":"alice"}', 'W'
		from generate_series(1, 50) as n;
		insert into events (issue_key, seq, type, actor, payload, notify, attempt_count, next_attempt_at)
		select 'O-' || (n % 50 + 1), n, 'message.created', '{"kind":"user","id":"alice"}', '{"body":"backed off"}', true,
		       1, now() + interval '1 hour'
		from generate_series(1, $1) as n;
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'T-1', 100000 + n, 'subscription.remove_requested', '{"kind":"user","id":"alice"}',
		       '{"session_id":"gone","pending":true}', true
		from generate_series(1, $1) as n;
	`, "$1", strconv.Itoa(backlog))
	seeding := testwait.Context(t)
	if err := storetest.WithoutStatementTimeout(seeding, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(seeding, seed)
		return err
	}); err != nil {
		t.Fatalf("seed the backed-off events and the pending commands: %v", err)
	}
	fresh := func() []int64 {
		written := make([]model.Event, 10)
		for index := range written {
			written[index] = model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: fmt.Sprintf("fresh %d", index)}},
			}
		}
		appended := appendEvents(t, database, broker, written...)
		ids := make([]int64, len(appended))
		for i, event := range appended {
			ids[i] = event.ID
		}
		return ids
	}
	fresh()
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze events, event_delivery_state, event_delivery_queue`); err != nil {
		t.Fatalf("analyze events and delivery state: %v", err)
	}

	tracer := &statementTracer{}
	holding(t, Deps{Store: tracedStore(t, database, tracer), Publisher: &recordingPublisher{}}).scan(ctx, unfenced{})
	claims := tracer.matching("from event_delivery_outstanding", "limit")
	if len(claims) == 0 {
		t.Fatal("the scan ran no statement choosing a batch")
	}
	claim := claims[0]
	// Ten more due events, so the statement measured and explained has a batch to choose.
	unpublished := fresh()
	// The scan's publish left the old versions of the events it published dead, with their
	// entries in the indexes of events. The first claim to step over such an entry once no
	// snapshot can see its row marks it dead and reads its page again to do it, and whether a
	// snapshot can still see the row is judged from the oldest transaction on the whole server,
	// not on this database alone. On a Postgres other packages' tests share, a transaction open
	// in another database keeps the explains below from marking those entries, and the first
	// measured run pays for the marking instead. A vacuum removes the dead rows and their index
	// entries outright, judging by this database's own transactions, so the runs below measure
	// the claim and none of that cleanup.
	vacuumUntilAllVisible(t, database, "events", "event_delivery_state", "event_delivery_queue")

	// The fastest of several runs: the box is small and shared, and a run another test's work
	// delayed says nothing about the statement.
	const runs = 20
	fastest := math.Inf(1)
	plans := make([]explainedPlan, 0, runs)
	for range runs {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		var plan []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+claim.sql, claim.args...).Scan(&plan); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("explain the claim: %v\n%s", err, claim.sql)
		}
		_ = tx.Rollback(ctx)
		var explained []struct {
			Plan          planNode `json:"Plan"`
			ExecutionTime float64  `json:"Execution Time"`
		}
		if err := json.Unmarshal(plan, &explained); err != nil || len(explained) != 1 {
			t.Fatalf("decode the plan: %v\n%s", err, plan)
		}
		plans = append(plans, explainedPlan{root: explained[0].Plan, body: plan})
		fastest = min(fastest, explained[0].ExecutionTime)
	}
	// The measurement comes after the explains, not before them: a pooled connection this
	// function holds while they run adds about 0.2 ms to each of them, 0.65 ms against 0.43 ms
	// here, and the logged time would report that delay as the claim's own.
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection the counters are read on: %v", err)
	}
	defer conn.Release()
	rowsRead, seqRead, blocks, kept := claimReads(t, conn, claim)
	secondRowsRead, _, secondBlocks, _ := claimReads(t, conn, claim)
	if rowsRead != secondRowsRead {
		t.Errorf("the claim read %d rows from events on the first run and %d on the second, want one figure twice: a measurement that reads pg_stat_xact_user_tables' counter rather than its difference across the claim gives the second run as twice the first",
			rowsRead, secondRowsRead)
	}
	// The blocks are as steady as the rows once the vacuum above has removed the dead entries the
	// scan's publish left, and no reset of this backend's caches reaches them (claimReads).
	if blocks != secondBlocks {
		t.Errorf("the claim fetched %d blocks from events and its indexes as it ran in the first measurement and %d in the second, want one figure twice: claimReads says why no reset of this backend's caches reaches the figure, so two figures differ only where the claim's own reads do",
			blocks, secondBlocks)
	}
	if rowsRead == 0 && secondRowsRead == 0 {
		t.Errorf("the claim read 0 rows from events on both runs: track_counts must be on for pg_stat_xact_user_tables to count a row")
	}

	return claimCost{
		backlog:     backlog,
		rowsRead:    rowsRead,
		seqRead:     seqRead,
		blocks:      blocks,
		kept:        kept,
		unpublished: unpublished,
		plans:       plans,
		fastest:     fastest,
	}
}

// someIDs renders ids as how many there are and at most the first twelve of them, so a message
// about a claim that returned thousands of rows stays short enough to read.
func someIDs(ids []int64) string {
	const most = 12
	shown, tail := ids, ""
	if len(shown) > most {
		shown, tail = shown[:most], " …"
	}
	text := make([]string, 0, len(shown))
	for _, id := range shown {
		text = append(text, strconv.FormatInt(id, 10))
	}
	return fmt.Sprintf("%d events: [%s%s]", len(ids), strings.Join(text, " "), tail)
}

// The statement that chooses a batch reads neither the pending subscription commands, which are
// never published, nor the backed-off events of owners that have nothing due: with 1,000 of each
// in the table it reads at most eight rows of events and its delivery tables for each event it
// returns, no node of its plan that reads them removes a row by filter or recheck, none scans them
// in full, and with 16,000 of each it reads the same number of rows and fetches about as many
// blocks from those tables and their indexes as it runs.
//
// The row counts two things, because each is blind to work the other sees.
//
// seq_tup_read + idx_tup_fetch of pg_stat_xact_user_tables counts the heap tuples the claim read,
// taken inside the claim's own transaction, as api/tests/documents/suggestion_outcomes_test.go's
// TestOldPendingSuggestionsOnOtherIssuesCostAPassNothing counts them. It misses a scan that walks
// a btree and fetches no heap row, which is what an index whose leading column is not the one the
// claim's predicate names gives: rebuild event_delivery_queue_retry as (id, next_attempt_at) and the
// claim's retry node becomes an index scan of it with next_attempt_at <= now() as its index
// condition, which walks every entry of the index, returns none of them and touches no heap row.
// On 2026-12-19 in this pod that claim read the same 30 rows at both sizes, removed no row by
// filter or recheck and returned the right ten ids, so every other clause here passed it.
//
// The blocks the claim's scans of events fetched from events and its indexes as it ran
// (claimReads) see that walk, and the bound below gives the counts at both sizes. The tuples an
// index returned do not separate the two cases: the access method skips the entries without
// returning them.
//
// A count is the same on a loaded machine as on an idle one, which no wall clock is: on
// 2026-11-08 the claim, unchanged and healthy, ran in 0.434 to 0.448 ms on an idle pod and in
// 0.749 to 0.799 ms on the same pod under 48 busy loops. No one wall-clock bound separates a
// healthy claim from a broken one on every machine that runs this row, so the row asserts the
// counts and only logs the time.
//
//nolint:paralleltest // building both backlogs occupies the same Postgres server as the other tests. Run this fixture before the parallel tests resume.
func TestTheClaimSkipsPendingCommandsAndBackedOffRows(t *testing.T) {
	costs := make([]claimCost, 2)
	// measured counts the sizes measureClaim returned from. A size whose database storetest.Open
	// skips ends its subtest inside measureClaim, since a skip stops the subtest's goroutine, so
	// the count's line runs only for a size that measured. The subtests run one after another,
	// and each t.Run returns once its subtest has ended, so the count needs no lock.
	measured := 0
	t.Run("measure", func(t *testing.T) {
		// Keep the sizes far enough apart to catch a walk of the retry index
		// even when the claim reads other indexes for a fixed cost.
		for i, rows := range []int{1000, 16000} {
			t.Run(strconv.Itoa(rows), func(t *testing.T) {
				costs[i] = measureClaim(t, rows)
				measured++
			})
		}
	})
	if t.Failed() {
		return
	}
	// A skipped subtest does not fail its parent, so a size that skipped leaves its zero claimCost
	// here: no plan to log and no figure to compare.
	if measured < len(costs) {
		t.Skipf("measured %d of the %d backlog sizes, so there are no two figures to compare: each size that did not measure skipped, and its own skip says why",
			measured, len(costs))
	}
	small, big := costs[0], costs[1]
	for _, cost := range costs {
		t.Logf("with %d backed-off events and %d pending commands the claim read %d rows from events, %d of them sequentially, fetched %d blocks from events and its indexes as it ran, and returned %d of the %d events waiting; it ran in %.3f ms at its fastest of %d:\n%s",
			cost.backlog, cost.backlog, cost.rowsRead, cost.seqRead, cost.blocks, len(cost.kept), len(cost.unpublished),
			cost.fastest, len(cost.plans), cost.plans[0].body)
	}
	for _, cost := range costs {
		if !slices.Equal(cost.kept, cost.unpublished) {
			t.Errorf("with a backlog of %d the claim returned %s, want the events no one has published, in id order: %s",
				cost.backlog, someIDs(cost.kept), someIDs(cost.unpublished))
		}
		if cost.seqRead != 0 {
			t.Errorf("with a backlog of %d the claim read %d rows of events sequentially, want none",
				cost.backlog, cost.seqRead)
		}
	}
	if big.rowsRead != small.rowsRead {
		t.Errorf("the claim read %d rows of events with a backlog of %d and %d with a backlog of %d, want the same figure at both sizes",
			big.rowsRead, big.backlog, small.rowsRead, small.backlog)
	}
	if bound := 8 * int64(len(small.kept)); small.rowsRead > bound {
		t.Errorf("the claim read %d rows of events to return %d events, want at most %d: eight for each event it returns",
			small.rowsRead, len(small.kept), bound)
	}
	// The blocks the claim's run fetches from events and its indexes must not grow with the
	// backlog: work that grows with the rows it skips is the regression this figure is here for.
	// Measured on 2026-12-19 in a Legion pod (PostgreSQL 18.7, CI's version), not a build Job: 39
	// blocks at 1,000 rows of each population and 37 at 16,000, in the 6 readings of 3 runs of the
	// healthy claim at each size, against 42 and 98 for a claim whose retry index leads on id. The
	// half is for a btree that gains a level as the table grows, which costs one more block for each
	// descent the claim makes, around a dozen of them; half of 39 is 19, and the mutated claim is 35
	// blocks past its own bound of 63.
	if bound := small.blocks + small.blocks/2; big.blocks > bound {
		t.Errorf("the claim fetched %d blocks from events and its indexes as it ran with a backlog of %d and %d with a backlog of %d, want at most %d at the larger size: what the claim does inside an index must not grow with the rows it skips",
			big.blocks, big.backlog, small.blocks, small.backlog, bound)
	}
	for _, cost := range costs {
		for _, explained := range cost.plans {
			explained.root.walk(func(node planNode) {
				if node.Relation != "events" && node.Relation != "event_delivery_state" && node.Relation != "event_delivery_queue" {
					return
				}
				if node.NodeType == "Seq Scan" || node.RemovedByFilter != 0 || node.RemovedByRecheck != 0 {
					t.Fatalf("the claim's %s of %s (%s) removed %.0f rows by filter and %.0f by recheck, want none:\n%s",
						node.NodeType, node.Relation, node.Index, node.RemovedByFilter, node.RemovedByRecheck, explained.body)
				}
			})
		}
	}
}

// A process that lost the publisher hold mid-batch records what is true whoever holds it - the
// destinations its events reached, and the events that reached all of them published - and
// schedules nothing: no back-off, no attempt, no error, no hold-back.
func TestARecordFromAProcessThatLostTheHoldWritesNoBackOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('T-2', 'TT', 2, 'Routed', 'role:reviewer', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the routed issue: %v", err)
	}
	message := func(issue string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(issue), Body: "lost"}},
		})
	}
	done, failing, behind := message("T-1"), message("T-2"), message("T-2")
	publisher := &recordingPublisher{failTopic: roleTopic}
	formerRegistry, former := publishedCounter()
	newHolder := uuid.New()
	outbox := holding(t, withHeldRoles(Deps{
		Store: database, Publisher: takenOverPublisher{publisher, func() { holdRow(t, database, newHolder) }}, EventsPublished: former,
	}))

	end := outbox.scan(ctx, unfenced{})
	if !end.fenced {
		t.Fatalf("the scan ended %+v, want it stopped as one whose hold is another's", end)
	}
	if publishedAt(t, database, done.ID) == nil {
		t.Fatal("the event that reached every destination was not marked published")
	}
	if got := publishedTotal(t, formerRegistry); got != 1 {
		t.Fatalf("the former holder's record counted %v events published, want the 1 it closed", got)
	}
	laterRegistry, later := publishedCounter()
	if _, _, err := recordBatch(ctx, Deps{Store: database, EventsPublished: later}, []outcome{{id: done.ID, state: published}}, newHolder, graphWrite{}); err != nil {
		t.Fatalf("the new holder's record of the published event: %v", err)
	}
	if got := publishedTotal(t, laterRegistry); got != 0 {
		t.Fatalf("the new holder's record of an event already published counted %v, want 0", got)
	}
	for _, event := range []model.Event{failing, behind} {
		var attempts int
		var nextAttempt *time.Time
		var failure *string
		var destinations []string
		if err := database.Pool.QueryRow(ctx,
			`select attempt_count, next_attempt_at, publish_error, published_destinations from events where id = $1`, event.ID,
		).Scan(&attempts, &nextAttempt, &failure, &destinations); err != nil {
			t.Fatalf("read event %d: %v", event.ID, err)
		}
		if attempts != 0 || nextAttempt != nil || failure != nil {
			t.Fatalf("event %d: attempt_count %d, next_attempt_at %v, publish_error %v, want nothing scheduled by a process without the hold",
				event.ID, attempts, nextAttempt, failure)
		}
		want := []string{"notifications.dispatch.issue.TT.T-2.message.created"}
		if !slices.Equal(destinations, want) {
			t.Fatalf("event %d recorded %v, want %v", event.ID, destinations, want)
		}
	}
}
