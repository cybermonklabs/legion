//go:build unix

package intaketest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Rig is one test's webhook intake on a NATS account of its own (testnats.URL): the stores of
// stores.Declared (MakeStores), the CI fold's bucket envoy_ci_state as its provisioning makes it,
// the notification stream the processors publish to, made as a listener makes it, and the
// receivers and processors the test starts on them. Every line they write goes to Logs, as JSON,
// and every CI observation the processors record to CI, but for a processor that records into the
// fold it hosts (ProcessorSetup.Fold).
type Rig struct {
	URL  string
	Conn *natsgo.Conn
	JS   natsgo.JetStreamContext
	// Notifications owns ENVOY_NOTIFICATIONS, as a listener does.
	Notifications *bus.Client
	Logs          *logtest.Buffer
	CI            *CIRecords
}

// NewRig is a rig on a NATS account of t's own, its stores made from the declaration changed by
// options.
func NewRig(t *testing.T, options ...Option) *Rig {
	t.Helper()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	r := &Rig{URL: url, Conn: conn, JS: js, Logs: &logtest.Buffer{}, CI: &CIRecords{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the lines the rig's receivers and processors wrote:\n%s", r.Logs.String())
		}
	})
	r.Notifications, err = bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithLogger(r.logger()))
	if err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	t.Cleanup(r.Notifications.Close)
	MakeStores(t, conn, options...)
	makeCIState(t, conn, options...)
	return r
}

// ciStateTTL is the age the fold's bucket removes a record at, as cistore.Open makes it.
const ciStateTTL = 7 * 24 * time.Hour

// makeCIState makes envoy_ci_state on conn as the hub's provisioning makes the CI fold's bucket,
// which the processor opens and never makes: file storage, one copy on the test's one-server NATS,
// the fold's age, a byte limit within the test server, changed by options (CIStateLimit).
func makeCIState(t testing.TB, conn *natsgo.Conn, options ...Option) {
	t.Helper()
	store := stores.Store{
		Name:     bus.CIStateBucket,
		KeyValue: &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, Replicas: 1, TTL: ciStateTTL},
	}
	withinTheTestServer(&store)
	for _, option := range options {
		option(&store)
	}
	testnats.CreateKeyValueOn(t, conn, store.KeyValue)
}

// logger is a JSON logger of the rig's Logs.
func (r *Rig) logger() *slog.Logger { return slog.New(slog.NewJSONHandler(r.Logs, nil)) }

// ReceiverSetup is what a row changes of the receiver it starts.
type ReceiverSetup struct {
	// Store wraps the receiver's NATS store, as a row that plants a kill, a refusal or a late
	// acknowledgement between the receiver and the store does.
	Store func(receiver.Store) receiver.Store
	// Clock is the receiver's clock; the wall clock where nil.
	Clock clock.Clock
	// GitHubBound and SlackBound are the receiver's bounds; the declared ones where zero.
	GitHubBound time.Duration
	SlackBound  time.Duration
}

// Receiver is a receiver the rig serves through httptest.
type Receiver struct {
	Server  *httptest.Server
	Metrics *metrics.Registry
}

// StartReceiver starts a receiver on the rig's stores, served until the test ends.
func (r *Rig) StartReceiver(t *testing.T, setup ReceiverSetup) *Receiver {
	t.Helper()
	store, err := receiver.NATSStore(r.JS)
	if err != nil {
		t.Fatalf("open the receiver's store: %v", err)
	}
	if setup.Store != nil {
		store = setup.Store(store)
	}
	registry := metrics.New()
	served, err := receiver.New(receiver.Config{
		GitHubSecret: GitHubSecret,
		SlackSecret:  SlackSecret,
		Store:        store,
		GitHubBound:  setup.GitHubBound,
		SlackBound:   setup.SlackBound,
		Clock:        orReal(setup.Clock),
		Logger:       r.logger(),
		Metrics:      registry,
	})
	if err != nil {
		t.Fatalf("start the receiver: %v", err)
	}
	server := httptest.NewServer(served.Handler())
	t.Cleanup(server.Close)
	return &Receiver{Server: server, Metrics: registry}
}

// URL is the address of route on the receiver.
func (r *Receiver) URL(t testing.TB, route delivery.Route) string {
	t.Helper()
	for _, served := range receiver.Routes() {
		if served.Route == route {
			return r.Server.URL + served.Path
		}
	}
	t.Fatalf("the receiver serves no route %s", route)
	return ""
}

// Send sends request and answers its status, the body read and closed; an answer that never
// came, as from a receiver a row killed, is 0.
func Send(t testing.TB, request *http.Request) int {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// ProcessorSetup is what a row changes of the processor it starts.
type ProcessorSetup struct {
	// Holder names the process in its leases and its lines; the test's name where empty.
	Holder string
	// Publisher wraps the processor's publisher, as a row that plants a kill or a refusal between
	// two publishes does.
	Publisher func(processor.Publisher) processor.Publisher
	// CI records the processor's CI observations in place of the rig's CI, as a row that plants a
	// refused record does.
	CI processor.CIRecorder
	// Fold has the processor record its CI observations into the fold it hosts on envoy_ci_state,
	// as in production, rather than into the rig's CI.
	Fold bool
	// Clock is the processor's clock; the wall clock where nil.
	Clock clock.Clock
}

// Processor is a processor the rig runs, on a NATS client of its own.
type Processor struct {
	*processor.Processor
	Metrics *metrics.Registry
	client  *bus.Client
	cancel  context.CancelFunc
	ran     chan error
}

// NewProcessor is a processor on the rig's stores, on a client of its own built as the program
// builds its one client (bus.WithStreamMessageReads), with the listener's publisher over it, not
// yet running: a row that drives its reclaim or its held records' timer pass by pass calls them
// itself.
func (r *Rig) NewProcessor(t *testing.T, setup ProcessorSetup) *Processor {
	t.Helper()
	holder := setup.Holder
	if holder == "" {
		holder = t.Name()
	}
	client, err := bus.Connect([]string{r.URL}, bus.WithStreamMessageReads(), bus.WithLogger(r.logger().With("holder", holder)))
	if err != nil {
		t.Fatalf("connect the processor %s: %v", holder, err)
	}
	t.Cleanup(client.Close)
	logger := logging.NewWithWriter(holder, r.Logs)
	var publisher processor.Publisher = ghrename.Publishing(client, ghrename.Renames{}, logger)
	if setup.Publisher != nil {
		publisher = setup.Publisher(publisher)
	}
	var ci processor.CIRecorder = r.CI
	switch {
	case setup.Fold:
		ci = nil
	case setup.CI != nil:
		ci = setup.CI
	}
	registry := metrics.New()
	running, err := processor.New(processor.Config{
		Bus:       client,
		Publisher: publisher,
		CI:        ci,
		Hooks:     HookList(),
		Holder:    holder,
		Clock:     orReal(setup.Clock),
		Logger:    logger,
		Metrics:   registry,
	})
	if err != nil {
		t.Fatalf("start the processor %s: %v", holder, err)
	}
	return &Processor{Processor: running, Metrics: registry, client: client}
}

// StartProcessor is NewProcessor running until the test ends or the row kills it.
func (r *Rig) StartProcessor(t *testing.T, setup ProcessorSetup) *Processor {
	t.Helper()
	p := r.NewProcessor(t, setup)
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel, p.ran = cancel, make(chan error, 1)
	go func() { p.ran <- p.Run(ctx) }()
	t.Cleanup(func() { p.Kill(t) })
	return p
}

// Kill stops the processor as a kill does: its run ends and its connection closes, with no
// acknowledgement of what it holds. A run that ended with an error fails the test.
func (p *Processor) Kill(t testing.TB) {
	t.Helper()
	if p.cancel == nil {
		return
	}
	p.cancel()
	p.client.Close()
	if err := testwait.Receive(t, "the killed processor's run to return", p.ran); err != nil {
		t.Errorf("the processor's run ended: %v", err)
	}
	p.cancel = nil
}

// CIRecords is the fold a rig's processors record into: each observation, in order.
type CIRecords struct {
	mu     sync.Mutex
	runs   []contracts.CIObservation
	suites []contracts.CIObservation
}

// Record records a run's observation.
func (c *CIRecords) Record(_ context.Context, observation contracts.CIObservation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs = append(c.runs, observation)
	return nil
}

// RecordSuite records a suite's observation.
func (c *CIRecords) RecordSuite(_ context.Context, observation contracts.CIObservation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suites = append(c.suites, observation)
	return nil
}

// Runs is every run's observation recorded so far.
func (c *CIRecords) Runs() []contracts.CIObservation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]contracts.CIObservation(nil), c.runs...)
}

// Published is each message of the notification stream under notifications.>, in stream order.
func (r *Rig) Published(t testing.TB) []*natsgo.Msg {
	t.Helper()
	const subjects = "notifications.>"
	info, err := r.JS.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subjects})
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	var held uint64
	for _, count := range info.State.Subjects {
		held += count
	}
	if held == 0 {
		return nil
	}
	sub, err := r.JS.SubscribeSync(subjects, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read %s: %v", subjects, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	messages := make([]*natsgo.Msg, 0, held)
	for range held {
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read message %d of %d of the notification stream: %v", len(messages)+1, held, err)
		}
		messages = append(messages, msg)
	}
	return messages
}

// PublicationIDs is the publication id (Nats-Msg-Id) of each message Published holds, with how
// many messages carry it.
func (r *Rig) PublicationIDs(t testing.TB) map[string]int {
	t.Helper()
	ids := map[string]int{}
	for _, msg := range r.Published(t) {
		ids[msg.Header.Get(natsgo.MsgIdHdr)]++
	}
	return ids
}

// Stored is how many deliveries the delivery stream holds.
func (r *Rig) Stored(t testing.TB) uint64 {
	t.Helper()
	info, err := r.JS.StreamInfo(bus.IntakeDeliveriesStream)
	if err != nil {
		t.Fatalf("read the delivery stream: %v", err)
	}
	return info.State.Msgs
}

// Durable is route's durable as the server reads it.
func (r *Rig) Durable(t testing.TB, route delivery.Route) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.JS.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(route))
	if err != nil {
		t.Fatalf("read the durable %s: %v", delivery.Durable(route), err)
	}
	return info
}

// Objects is the name of each object the body store holds, in order. It reads the store's meta
// subjects from the stream's state and each one's meta record with the stream's message get, and
// no consumer: nats.go's List watches the meta subjects with an ordered consumer and returns only
// once that consumer has delivered the meta records its creation counted, with no deadline, so a
// delete that purges a meta record between the two holds a List for good, which a test that
// lists while a processor deletes would meet. A meta record that is a delete marker names no
// object, as List leaves it out.
func (r *Rig) Objects(t testing.TB) []string {
	t.Helper()
	stream, metas := "OBJ_"+bus.IntakeBodiesBucket, "$O."+bus.IntakeBodiesBucket+".M.>"
	info, err := r.JS.StreamInfo(stream, &natsgo.StreamInfoRequest{SubjectsFilter: metas})
	if err != nil {
		t.Fatalf("read the body store's meta subjects: %v", err)
	}
	var names []string
	for subject := range info.State.Subjects {
		record, err := r.JS.GetLastMsg(stream, subject)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read the meta record on %s: %v", subject, err)
		}
		var object natsgo.ObjectInfo
		if err := json.Unmarshal(record.Data, &object); err != nil {
			t.Fatalf("decode the meta record on %s: %v", subject, err)
		}
		if !object.Deleted {
			names = append(names, object.Name)
		}
	}
	slices.Sort(names)
	return names
}

// HeldKeys is each key the held bucket holds.
func (r *Rig) HeldKeys(t testing.TB) []string {
	t.Helper()
	kv, err := r.JS.KeyValue(bus.IntakeHeldBucket)
	if err != nil {
		t.Fatalf("open the held bucket: %v", err)
	}
	keys, err := kv.Keys()
	if errors.Is(err, natsgo.ErrNoKeysFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list the held bucket: %v", err)
	}
	return keys
}

// Count is the sum of the series of the counter or gauge name in registry whose labels hold each
// of labels, whatever their order and whatever other labels they carry; 0 where the registry
// holds no such series. A nil labels sums every series of name.
func Count(registry *metrics.Registry, name string, labels map[string]string) int64 {
	var total int64
	for line := range strings.Lines(string(registry.Text(name))) {
		line = strings.TrimSpace(line)
		series, value, ok := strings.Cut(line, " ")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		got := map[string]string{}
		if open := strings.IndexByte(series, '{'); open >= 0 {
			if series[:open] != name {
				continue
			}
			for _, pair := range strings.Split(strings.TrimSuffix(series[open+1:], "}"), ",") {
				key, quoted, _ := strings.Cut(pair, "=")
				got[key], _ = strconv.Unquote(quoted)
			}
		} else if series != name {
			continue
		}
		if !holds(got, labels) {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err == nil {
			total += n
		}
	}
	return total
}

// holds reports whether got carries each label of want with its value.
func holds(got, want map[string]string) bool {
	for key, value := range want {
		if got[key] != value {
			return false
		}
	}
	return true
}

// LinesOf is each JSON line of logs whose msg is msg, decoded.
func LinesOf(t testing.TB, logs *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(logs.String()) {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) != nil || decoded["msg"] != msg {
			continue
		}
		found = append(found, decoded)
	}
	return found
}

// orReal is c, or the wall clock where c is nil.
func orReal(c clock.Clock) clock.Clock {
	if c == nil {
		return clock.Real()
	}
	return c
}
