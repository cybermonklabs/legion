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
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// Rig is one test's webhook intake on a NATS account of its own (testnats.URL): the stores of
// stores.Declared (MakeStores), the notification stream the processors publish to, made as a
// listener makes it, and the receivers and processors the test starts on them. Every line they
// write goes to Logs, and every CI observation the processors record to CI.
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
	notifications, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	t.Cleanup(notifications.Close)
	MakeStores(t, conn, options...)
	return &Rig{URL: url, Conn: conn, JS: js, Notifications: notifications, Logs: &logtest.Buffer{}, CI: &CIRecords{}}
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
	// Holder names the process in its leases; the test's name where empty.
	Holder string
	// Publisher wraps the processor's publisher, as a row that plants a kill or a refusal between
	// two publishes does.
	Publisher func(processor.Publisher) processor.Publisher
	// Clock is the processor's clock; the wall clock where nil.
	Clock clock.Clock
}

// Processor is a processor the rig runs, on NATS connections of its own.
type Processor struct {
	*processor.Processor
	Metrics *metrics.Registry
	conn    *natsgo.Conn
	client  *bus.Client
	cancel  context.CancelFunc
	ran     chan error
}

// NewProcessor is a processor on the rig's stores, on connections of its own, not yet running:
// a row that drives its reclaim or its held records' timer pass by pass calls them itself.
func (r *Rig) NewProcessor(t *testing.T, setup ProcessorSetup) *Processor {
	t.Helper()
	holder := setup.Holder
	if holder == "" {
		holder = t.Name()
	}
	conn := testnats.Connect(t, r.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the processor's JetStream: %v", err)
	}
	client, err := bus.Connect([]string{r.URL})
	if err != nil {
		t.Fatalf("connect the processor's publisher: %v", err)
	}
	t.Cleanup(client.Close)
	var publisher processor.Publisher = ghrename.Publishing(client, ghrename.Renames{}, logging.NewWithWriter(holder, r.Logs))
	if setup.Publisher != nil {
		publisher = setup.Publisher(publisher)
	}
	registry := metrics.New()
	running, err := processor.New(processor.Config{
		JS:        js,
		Publisher: publisher,
		CI:        r.CI,
		Hooks:     HookList(),
		Holder:    holder,
		Clock:     orReal(setup.Clock),
		Logger:    r.logger().With("holder", holder),
		Metrics:   registry,
	})
	if err != nil {
		t.Fatalf("start the processor %s: %v", holder, err)
	}
	return &Processor{Processor: running, Metrics: registry, conn: conn, client: client}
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

// Kill stops the processor as a kill does: its run ends and its connections close, with no
// acknowledgement of what it holds.
func (p *Processor) Kill(t testing.TB) {
	t.Helper()
	if p.cancel == nil {
		return
	}
	p.cancel()
	p.conn.Close()
	p.client.Close()
	testwait.Receive(t, "the killed processor's run to return", p.ran)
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
	info, err := r.JS.StreamInfo(natsgrant.IntakeDeliveriesStream)
	if err != nil {
		t.Fatalf("read the delivery stream: %v", err)
	}
	return info.State.Msgs
}

// Durable is route's durable as the server reads it.
func (r *Rig) Durable(t testing.TB, route delivery.Route) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := r.JS.ConsumerInfo(natsgrant.IntakeDeliveriesStream, delivery.Durable(route))
	if err != nil {
		t.Fatalf("read the durable %s: %v", delivery.Durable(route), err)
	}
	return info
}

// Objects is the name of each object the body store holds.
func (r *Rig) Objects(t testing.TB) []string {
	t.Helper()
	store, err := r.JS.ObjectStore(natsgrant.IntakeBodiesBucket)
	if err != nil {
		t.Fatalf("open the body store: %v", err)
	}
	listed, err := store.List()
	if errors.Is(err, natsgo.ErrNoObjectsFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("list the body store: %v", err)
	}
	names := make([]string, 0, len(listed))
	for _, object := range listed {
		names = append(names, object.Name)
	}
	return names
}

// HeldKeys is each key the held bucket holds.
func (r *Rig) HeldKeys(t testing.TB) []string {
	t.Helper()
	kv, err := r.JS.KeyValue(natsgrant.IntakeHeldBucket)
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
