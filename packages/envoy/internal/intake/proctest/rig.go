//go:build unix

// Package proctest is the test support of webhook intake's processor: intaketest's rig with what
// processors need beside the declaration's stores, the processors a test starts on it, and the
// example Apps of the processor's hook list. A test of the processor, of its held records or of
// its sweeps takes these rather than writing them again; a test of the receiver takes intaketest
// alone.
package proctest

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// Rig is one test's webhook intake (intaketest.Rig) with the CI fold's bucket envoy_ci_state as
// its provisioning makes it, the notification stream the processors publish to, made as a
// listener makes it, the CI lane's stream ENVOY_CI_EVENTS (CIEvents), and the processors the test
// starts on them. Every CI observation the processors record goes to CI, but for a processor that
// records into the fold it hosts (ProcessorSetup.Fold).
type Rig struct {
	*intaketest.Rig
	// Notifications owns ENVOY_NOTIFICATIONS, as a listener does.
	Notifications *bus.Client
	CI            *CIRecords
}

// NewRig is a rig on a NATS account of t's own (intaketest.NewRig), its stores and the fold's
// bucket made from the declaration changed by options.
func NewRig(t *testing.T, options ...intaketest.Option) *Rig {
	t.Helper()
	return completeRig(t, intaketest.NewRig(t, options...), 1, options...)
}

func completeRig(t *testing.T, base *intaketest.Rig, copies int, options ...intaketest.Option) *Rig {
	t.Helper()
	r := &Rig{Rig: base, CI: &CIRecords{}}
	var err error
	r.Notifications, err = bus.ConnectOwningStream([]string{r.URL}, bus.WithReplicas(copies), bus.WithLogger(r.Logger()))
	if err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	t.Cleanup(r.Notifications.Close)
	makeCIState(t, r.Conn, options...)
	testnats.CreateStreamOn(t, r.Conn, CIEvents(copies))
	ProvisionCIRevisions(t, r.Conn, copies)
	return r
}

// ciStateTTL is the age the fold's bucket removes a record at, as cistore.Open makes it.
const ciStateTTL = 7 * 24 * time.Hour

// makeCIState makes envoy_ci_state on conn as the hub's provisioning makes the CI fold's bucket,
// which the processor opens and never makes: file storage, one copy on the test's one-server NATS,
// the fold's age, changed by options (CIStateLimit).
func makeCIState(t testing.TB, conn *natsgo.Conn, options ...intaketest.Option) {
	t.Helper()
	store := stores.Store{
		Name:     bus.CIStateBucket,
		KeyValue: &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage, Replicas: 1, TTL: ciStateTTL},
	}
	for _, option := range options {
		option(&store)
	}
	testnats.CreateKeyValueOn(t, conn, store.KeyValue)
}

// ProvisionCIRevisions makes the revisions stream from its topology row with fixed consumers,
// and the evidence bucket from the contract's settings. Only capacity is reduced for the rig.
func ProvisionCIRevisions(t testing.TB, conn *natsgo.Conn, copies int) {
	t.Helper()
	var rows []topology.Store
	for _, row := range topology.Declared() {
		if row.Name() != cievidence.RevisionsStream {
			continue
		}
		row.Stream.Replicas = copies
		row.Stream.MaxBytes = 16 << 20
		for i := range row.Consumers {
			row.Consumers[i].Config.Replicas = copies
		}
		rows = append(rows, row)
	}
	if len(rows) != 1 {
		t.Fatalf("topology.Declared holds %d CI revisions rows, want one", len(rows))
	}
	if _, err := reconcile.Apply(testwait.Context(t), conn, rows, reconcile.FixedNames); err != nil {
		t.Fatalf("apply the CI revisions topology row: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	bucket := cistore.EvidenceBucketConfig()
	bucket.Replicas, bucket.MaxBytes = copies, 16<<20
	if _, err := js.CreateKeyValue(testwait.Context(t), bucket); err != nil {
		t.Fatalf("make the CI evidence bucket: %v", err)
	}
}

// CIStateLimit is the byte limit of the CI fold's bucket envoy_ci_state, which the rig makes beside
// the declaration's stores (NewRig), so a test can fill it.
func CIStateLimit(bytes int64) intaketest.Option {
	return func(store *stores.Store) {
		if store.KeyValue != nil && store.KeyValue.Bucket == bus.CIStateBucket {
			store.KeyValue.MaxBytes = bytes
		}
	}
}

// ProcessorSetup is what a row changes of the processor it starts.
type ProcessorSetup struct {
	// Holder names the process in its leases and its lines; the test's name where empty.
	Holder string
	// Publisher wraps the processor's publisher, as a row that plants a kill or a refusal between
	// two publishes does.
	Publisher func(processor.Publisher) processor.Publisher
	// CIPublisher wraps the processor's CI-lane publisher, as a row that records each try of the
	// lane does.
	CIPublisher func(pending.Publisher) pending.Publisher
	// CI records the processor's CI observations in place of the rig's CI, as a row that plants a
	// refused record does.
	CI processor.CIRecorder
	// Fold has the processor record its CI observations into the fold it hosts on envoy_ci_state,
	// as in production, rather than into the rig's CI.
	Fold bool
	// Verify and MergeWindowApp are the listener's ENVOY_CI_VERIFY and ENVOY_MERGE_WINDOW_APP_ID,
	// which the fold the processor hosts takes (processor.Config).
	Verify         bool
	MergeWindowApp string
	// URL routes this processor through a wire proxy; the rig's URL where empty.
	URL string
	// Clock is the processor's clock; the wall clock where nil.
	Clock clock.Clock
	// Seed connects the processor as the NATS user of this seed, with the processor's own reply
	// inbox, as a processor on a granted server connects (Granted.Setup).
	Seed string
	// GitHub and GitHubAPI are the transport and the API base the processor's sweep of its hook
	// calls GitHub through (processor.Config); the processor sweeps no hook where GitHub and
	// Cipher are nil.
	GitHub    http.RoundTripper
	GitHubAPI string
	// Cipher, Installations, ReadProfile and Covered are the processor's grants: its route to
	// Cipher, the App's installations, the read entry and the covered list it asks read grants of
	// (processor.Config). DispatchURL and Dispatch are Dispatch's covered-repositories route the
	// processor reads where Covered is nil, and ReadGitHub the stand-in a test gives for the read
	// grants of the reconcile and the reads, which names every repository.
	Cipher        *github.Cipher
	Installations map[string]string
	ReadProfile   string
	Covered       func(ctx context.Context) ([]string, error)
	DispatchURL   string
	Dispatch      http.RoundTripper
	ReadGitHub    http.RoundTripper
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
	uri := setup.URL
	if uri == "" {
		uri = r.URL
	}
	connect := []bus.ConnectOption{bus.WithStreamMessageReads(), bus.WithLogger(r.Logger().With("holder", holder))}
	if setup.Seed != "" {
		connect = append(connect, bus.WithInboxPrefix(bus.IntakeProcessorInbox), bus.WithEnvironment(testnats.SeedOnly(setup.Seed)))
	}
	client, err := bus.Connect([]string{uri}, connect...)
	if err != nil {
		t.Fatalf("connect the processor %s: %v", holder, err)
	}
	t.Cleanup(client.Close)
	logger := logging.NewWithWriter(holder, r.Logs)
	var publisher processor.Publisher = ghrename.Publishing(client, ghrename.Renames{}, logger)
	if setup.Publisher != nil {
		publisher = setup.Publisher(publisher)
	}
	var ciPublisher pending.Publisher = client
	if setup.CIPublisher != nil {
		ciPublisher = setup.CIPublisher(ciPublisher)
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
		Bus:            client,
		Publisher:      publisher,
		CIPublisher:    ciPublisher,
		CI:             ci,
		Hooks:          HookList(),
		Holder:         holder,
		Verify:         setup.Verify,
		MergeWindowApp: setup.MergeWindowApp,
		Clock:          setup.Clock,
		GitHub:         setup.GitHub,
		GitHubAPI:      setup.GitHubAPI,
		Cipher:         setup.Cipher,
		Installations:  setup.Installations,
		ReadProfile:    setup.ReadProfile,
		Covered:        setup.Covered,
		DispatchURL:    setup.DispatchURL,
		Dispatch:       setup.Dispatch,
		ReadGitHub:     setup.ReadGitHub,
		Logger:         logger,
		Metrics:        registry,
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
func (c *CIRecords) Record(_ context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runs = append(c.runs, observation)
	return cistore.DecisionNew, nil
}

// RecordSuite records a suite's observation.
func (c *CIRecords) RecordSuite(_ context.Context, observation contracts.CIObservation) (cistore.Decision, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.suites = append(c.suites, observation)
	return cistore.DecisionNew, nil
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
