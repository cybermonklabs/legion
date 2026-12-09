package topology_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/legiontasks"
)

// fileStoreLimit is the file store limit of each member of a test's cluster
// (testnats.FileStoreLimit): the revisions stream reserves its byte limit, about 47 GiB, on each of
// its three copies, past what a member that takes 75% of a test machine's free disk holds.
const fileStoreLimit = 1 << 40

// revisionsMaxBytes is R2's byte limit at the fixture's readings: ⌈3,600 × 10 × r × s ÷ 0.7⌉,
// rounded up to 48,424 MiB.
const revisionsMaxBytes = 50_776_244_224

// The table holds the four stores and one durable of R1, in R1's order and with R1's settings, each
// row naming its owner and the source of its settings; the revisions subjects lie outside the
// notification stream's.
func TestTheTableDeclaresExactlyTheFourStoresAndOneDurable(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	var names, consumers []string
	for i, store := range stores {
		if (store.Stream == nil) == (store.Bucket == nil) {
			t.Fatalf("row %d sets a stream (%t) and a bucket (%t); a row is exactly one of them", i, store.Stream != nil, store.Bucket != nil)
		}
		names = append(names, store.Name())
		if store.Owner == "" || store.Source == "" {
			t.Errorf("row %s names owner %q and source %q, want both", store.Name(), store.Owner, store.Source)
		}
		for _, consumer := range store.Consumers {
			consumers = append(consumers, store.Name()+"/"+consumer.Config.Durable)
			if consumer.Owner == "" || consumer.Source == "" {
				t.Errorf("consumer %s on %s names owner %q and source %q, want both", consumer.Config.Durable, store.Name(), consumer.Owner, consumer.Source)
			}
		}
	}
	if want := []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks"}; !slices.Equal(names, want) {
		t.Fatalf("Declared() names %v, want exactly %v", names, want)
	}
	if want := []string{"ENVOY_CI_REVISIONS/dispatch-ci-revisions"}; !slices.Equal(consumers, want) {
		t.Fatalf("Declared() declares the consumers %v, want exactly %v", consumers, want)
	}

	revisions, listener, measure, tasks := stores[0].Stream, stores[1].Bucket, stores[2].Stream, stores[3].Bucket
	durable := stores[0].Consumers[0].Config
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"ENVOY_CI_REVISIONS subjects", revisions.Subjects, []string{"envoy.ci.revisions.>"}},
		{"ENVOY_CI_REVISIONS retention", revisions.Retention, nats.InterestPolicy},
		{"ENVOY_CI_REVISIONS storage", revisions.Storage, nats.FileStorage},
		{"ENVOY_CI_REVISIONS replicas", revisions.Replicas, 3},
		{"ENVOY_CI_REVISIONS discard", revisions.Discard, nats.DiscardNew},
		{"ENVOY_CI_REVISIONS age", revisions.MaxAge, time.Duration(0)},
		{"ENVOY_CI_REVISIONS duplicate window", revisions.Duplicates, 2 * time.Minute},
		{"ENVOY_CI_REVISIONS byte limit", revisions.MaxBytes, int64(revisionsMaxBytes)},
		{"ENVOY_CI_REVISIONS metadata", revisions.Metadata, map[string]string{"envoy.topology.version": "1", "envoy.topology.inputs": inputsOfNone()}},
		{"dispatch-ci-revisions durable", durable.Durable, "dispatch-ci-revisions"},
		{"dispatch-ci-revisions deliver subject (a pull consumer)", durable.DeliverSubject, ""},
		{"dispatch-ci-revisions ack policy", durable.AckPolicy, nats.AckExplicitPolicy},
		{"dispatch-ci-revisions filter subject", durable.FilterSubject, "envoy.ci.revisions.>"},
		{"dispatch-ci-revisions ack wait", durable.AckWait, 2 * time.Minute},
		{"dispatch-ci-revisions redelivery limit (none)", durable.MaxDeliver <= 0, true},
		{"dispatch-ci-revisions replicas", durable.Replicas, 3},
		{"dispatch-ci-revisions memory storage", durable.MemoryStorage, false},
		{"envoy_listener bucket", listener.Bucket, "envoy_listener"},
		{"envoy_listener history", listener.History, uint8(1)},
		{"envoy_listener age", listener.TTL, 20 * time.Minute},
		{"envoy_listener storage", listener.Storage, nats.FileStorage},
		{"envoy_listener replicas", listener.Replicas, 3},
		{"ENVOY_MEASURE subjects", measure.Subjects, []string{"envoy-measure.>"}},
		{"ENVOY_MEASURE retention", measure.Retention, nats.LimitsPolicy},
		{"ENVOY_MEASURE storage", measure.Storage, nats.FileStorage},
		{"ENVOY_MEASURE replicas", measure.Replicas, 3},
		{"ENVOY_MEASURE byte limit", measure.MaxBytes, int64(1 << 20)},
		{"legion_tasks bucket", tasks.Bucket, legiontasks.Bucket},
		{"legion_tasks history", tasks.History, uint8(1)},
		{"legion_tasks storage", tasks.Storage, nats.FileStorage},
		{"legion_tasks replicas", tasks.Replicas, 3},
		{"legion_tasks byte limit (none)", tasks.MaxBytes, int64(0)},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %v, want %v", row.field, row.got, row.want)
		}
	}

	notifications := bus.NotificationTopicPrefix + ">"
	for _, subject := range append(slices.Clone(revisions.Subjects), durable.FilterSubject) {
		if subjectsOverlap(subject, notifications) {
			t.Errorf("revisions subject %s overlaps %s, the notification stream's", subject, notifications)
		}
	}
}

// subjectsOverlap reports whether some subject matches both filters a and b.
func subjectsOverlap(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == ">" || bs[i] == ">" {
			return true
		}
		if as[i] != bs[i] && as[i] != "*" && bs[i] != "*" {
			return false
		}
	}
	return len(as) == len(bs)
}

// inputsOfNone is the value of envoy.topology.inputs for an apply that takes no inputs: "sha256:"
// and the lowercase hex SHA-256 of the bytes `{}`.
func inputsOfNone() string {
	sum := sha256.Sum256([]byte("{}"))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// measuredReading is one reading of testdata/revisions-measured.json.
type measuredReading struct {
	Name            string `json:"name"`
	TakenByLimit    bool   `json:"takenByLimit"`
	Query           string `json:"query"`
	EvaluatedAtUnix int64  `json:"evaluatedAtUnix"`
	EvaluatedAt     string `json:"evaluatedAt"`
	Value           string `json:"value"`
}

// measuredReadings are the fixture's readings by name.
func measuredReadings(t *testing.T) map[string]measuredReading {
	t.Helper()
	raw, err := os.ReadFile("testdata/revisions-measured.json")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	var fixture struct {
		Readings []measuredReading `json:"readings"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	readings := map[string]measuredReading{}
	for _, reading := range fixture.Readings {
		readings[reading.Name] = reading
	}
	for _, name := range []string{"size", "rate", "meanRate", "meanSize"} {
		if _, ok := readings[name]; !ok {
			t.Fatalf("the fixture holds no reading %q", name)
		}
	}
	return readings
}

// exact is value, a decimal as Prometheus writes it, as an exact rational number.
func exact(t *testing.T, value string) *big.Rat {
	t.Helper()
	rat, ok := new(big.Rat).SetString(value)
	if !ok {
		t.Fatalf("the fixture's value %q is no decimal number", value)
	}
	return rat
}

// limitOf is R2's byte limit for rate and size: ⌈3,600 × 10 × rate × size ÷ 0.7⌉ bytes, rounded up
// to a whole MiB, computed exactly.
func limitOf(rate, size *big.Rat) int64 {
	mib := new(big.Rat).Mul(rate, size)
	mib.Mul(mib, big.NewRat(3600*10*10, 7))
	mib.Quo(mib, big.NewRat(1<<20, 1))
	whole := new(big.Int).Quo(mib.Num(), mib.Denom())
	if new(big.Int).Mul(whole, mib.Denom()).Cmp(mib.Num()) != 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64() << 20
}

// The revisions stream's byte limit is R2's, computed from the fixture's size and rate with every
// digit; one sized at half the fixture's rate is another value, so the comparison tells them apart.
func TestTheRevisionsLimitHoldsTenTimesTheMeasuredRate(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	rate, size := exact(t, readings["rate"].Value), exact(t, readings["size"].Value)
	declared := revisionsRow(t).Stream.MaxBytes
	if want := limitOf(rate, size); declared != want {
		t.Fatalf("ENVOY_CI_REVISIONS declares a byte limit of %d bytes, want ⌈3,600 × 10 × %s × %s ÷ 0.7⌉ rounded up to a MiB, %d bytes (%d MiB)", declared, readings["rate"].Value, readings["size"].Value, want, want>>20)
	}
	halfRate := new(big.Rat).Quo(rate, big.NewRat(2, 1))
	if half := limitOf(halfRate, size); half == declared {
		t.Fatalf("a limit sized at half the fixture's rate is %d bytes, the declared one too: the comparison cannot tell them apart", half)
	}
}

// The revisions row states the size, the rate, ten times and the 1-hour budget its limit takes:
// the size and the rate are the fixture's, each with its query and evaluation time, and the
// multiplier, budget and fill are R2's, with their source.
func TestTheRevisionsRowNamesEachInputWithItsSource(t *testing.T) {
	t.Parallel()
	readings := measuredReadings(t)
	limit := revisionsRow(t).Limit
	if limit == nil {
		t.Fatal("ENVOY_CI_REVISIONS states no input of its byte limit")
	}
	for name, stated := range map[string]topology.Reading{"size": limit.Size, "rate": limit.Rate} {
		fixture := readings[name]
		if !fixture.TakenByLimit {
			t.Errorf("the fixture's %s reading is not marked as one the limit takes", name)
		}
		evaluated, err := time.Parse(time.RFC3339, fixture.EvaluatedAt)
		if err != nil || evaluated.Unix() != fixture.EvaluatedAtUnix {
			t.Fatalf("the fixture's %s reading was evaluated at %s and Unix %d, which disagree (%v)", name, fixture.EvaluatedAt, fixture.EvaluatedAtUnix, err)
		}
		if stated.Value != fixture.Value || stated.Query != fixture.Query || !stated.EvaluatedAt.Equal(evaluated) {
			t.Errorf("the row states its %s as %q by %q at %s, want the fixture's %q by %q at %s", name, stated.Value, stated.Query, stated.EvaluatedAt.Format(time.RFC3339), fixture.Value, fixture.Query, fixture.EvaluatedAt)
		}
	}
	for _, name := range []string{"meanRate", "meanSize"} {
		if readings[name].TakenByLimit {
			t.Errorf("the fixture marks its %s reading as one the limit takes; the limit takes the size and the rate alone", name)
		}
	}
	if limit.Multiplier != 10 || limit.Budget != time.Hour || limit.Fill != 0.7 {
		t.Errorf("the row states %d times the rate for %s filling %v of the limit, want R2's 10 times for 1h0m0s filling 0.7", limit.Multiplier, limit.Budget, limit.Fill)
	}
	if limit.Source == "" {
		t.Error("the row names no source of its multiplier, budget and fill")
	}
}

// revisionsRow is the table's row of ENVOY_CI_REVISIONS.
func revisionsRow(t *testing.T) topology.Store {
	t.Helper()
	return rowNamed(t, topology.CIRevisionsStream)
}

// rowNamed is the table's row whose stream is name.
func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return topology.Store{}
}

// hub is a test's own three-member cluster, each member taking fileStoreLimit, with the
// connection the topology's calls take and the test's own admin connection.
type hub struct {
	cluster *testnats.Cluster
	// js is the topology's connection's JetStream context. Its connection is to member 0, where
	// the write watch listens (watchWrites).
	js nats.JetStreamContext
	// updater sends update-only consumer requests on the same connection as js.
	updater topology.ConsumerUpdater
	// admin is the test's own JetStream context, through which it makes the state it starts from
	// and reads what the topology made.
	admin nats.JetStreamContext
}

// startHub starts a test's hub.
func startHub(t *testing.T) *hub {
	t.Helper()
	cluster := testnats.FileStoreLimit(fileStoreLimit).StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	updater, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open update-only JetStream: %v", err)
	}
	return &hub{cluster: cluster, js: js, updater: updater, admin: jetStreamOn(t, cluster.URL())}
}

// jetStreamOn is a JetStream context of a connection of its own to url, closed when t ends.
func jetStreamOn(t *testing.T, url string) nats.JetStreamContext {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// apply applies stores to the hub in the fixed consumer-name mode.
func (h *hub) apply(t *testing.T, stores []topology.Store) ([]topology.Change, error) {
	t.Helper()
	return h.applyIn(t, stores, topology.FixedNames)
}

// applyIn applies stores to the hub in the consumer-name mode names.
func (h *hub) applyIn(t *testing.T, stores []topology.Store, names topology.ConsumerNames) ([]topology.Change, error) {
	t.Helper()
	return topology.Apply(testwait.Context(t), h.js, h.updater, stores, names)
}

// applied applies stores to the hub, fails t on an error, and waits until every member answers
// for what the apply made (settle).
func (h *hub) applied(t *testing.T, stores []topology.Store) []topology.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	h.settle(t, stores)
	return changes
}

// check checks the hub against stores in the fixed consumer-name mode, and fails t on an error or
// on a consumer Check owes another creator, which the fixed mode never does.
func (h *hub) check(t *testing.T, stores []topology.Store) []topology.Difference {
	t.Helper()
	differences, owed := h.checkIn(t, stores, topology.FixedNames)
	if len(owed) > 0 {
		t.Fatalf("Check in the fixed mode owed %v to another creator, want nothing owed", owed)
	}
	return differences
}

// checkIn checks the hub against stores in the consumer-name mode names, and fails t on an error.
func (h *hub) checkIn(t *testing.T, stores []topology.Store, names topology.ConsumerNames) ([]topology.Difference, []topology.Owed) {
	t.Helper()
	differences, owed, err := topology.Check(testwait.Context(t), h.js, stores, names)
	if err != nil {
		t.Fatalf("check in the %s mode: %v", names, err)
	}
	return differences, owed
}

// settle waits until every member answers for each of stores' streams and routes a publish to it
// (testnats.Cluster.AwaitStream), and each declared consumer holds its settled copies: a create's
// answer proves neither, and a read the topology or the test sends next relies on both.
func (h *hub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		config := store.Config()
		h.cluster.AwaitStream(t, store.Name(), strings.TrimSuffix(config.Subjects[0], ">")+"settled")
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
		}
	}
}

// stream is the admin's read of stream's configuration.
func (h *hub) stream(t *testing.T, stream string) nats.StreamConfig {
	t.Helper()
	info, err := h.admin.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info.Config
}

// updateStream has the admin update stream in place with change.
func (h *hub) updateStream(t *testing.T, stream string, change func(*nats.StreamConfig)) {
	t.Helper()
	config := h.stream(t, stream)
	change(&config)
	testnats.UpdateStream(t, h.admin, config)
}

// remakeStream has the admin delete stream and make it again with change, for a change the server
// makes on no update, and waits until every member answers for it.
func (h *hub) remakeStream(t *testing.T, stream string, change func(*nats.StreamConfig)) {
	t.Helper()
	config := h.stream(t, stream)
	if err := h.admin.DeleteStream(stream); err != nil {
		t.Fatalf("delete stream %s: %v", stream, err)
	}
	for key := range config.Metadata {
		if strings.HasPrefix(key, "_nats.") {
			delete(config.Metadata, key)
		}
	}
	change(&config)
	h.cluster.CreateStream(t, config)
	h.cluster.AwaitStream(t, stream, strings.TrimSuffix(config.Subjects[0], ">")+"settled")
}

// consumer is the admin's read of consumer's configuration on stream.
func (h *hub) consumer(t *testing.T, stream, consumer string) nats.ConsumerConfig {
	t.Helper()
	info, err := h.admin.ConsumerInfo(stream, consumer)
	if err != nil {
		t.Fatalf("read consumer %s on %s: %v", consumer, stream, err)
	}
	return info.Config
}

// updateConsumer has the admin update consumer on stream in place with change.
func (h *hub) updateConsumer(t *testing.T, stream, consumer string, change func(*nats.ConsumerConfig)) {
	t.Helper()
	config := h.consumer(t, stream, consumer)
	change(&config)
	if _, err := h.admin.UpdateConsumer(stream, &config); err != nil {
		t.Fatalf("update consumer %s on %s: %v", consumer, stream, err)
	}
}

// remakeConsumer has the admin delete consumer on stream and make it again with change, for a
// change the server makes on no update.
func (h *hub) remakeConsumer(t *testing.T, stream, consumer string, change func(*nats.ConsumerConfig)) {
	t.Helper()
	config := h.consumer(t, stream, consumer)
	if err := h.admin.DeleteConsumer(stream, consumer); err != nil {
		t.Fatalf("delete consumer %s on %s: %v", consumer, stream, err)
	}
	change(&config)
	if _, err := h.admin.AddConsumer(stream, &config); err != nil {
		t.Fatalf("make consumer %s on %s again: %v", consumer, stream, err)
	}
}

// writeSubjects are the JetStream API's subjects of every create, update and delete of a stream or
// a consumer.
var writeSubjects = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>",
	"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>",
}

// writeWatch is a subscriber of writeSubjects on member 0, the member the topology's connection
// sends through.
type writeWatch struct {
	conn   *nats.Conn
	writes chan *nats.Msg
}

// watchWrites starts the write watch, once the server holds its subscriptions. A test starts it
// after its admin's own writes, which it would otherwise receive.
func (h *hub) watchWrites(t *testing.T) *writeWatch {
	t.Helper()
	conn := testnats.Connect(t, h.cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	writes := make(chan *nats.Msg, 256)
	for _, subject := range writeSubjects {
		if _, err := conn.ChanSubscribe(subject, writes); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start the write watch: %v", err)
	}
	return &writeWatch{conn: conn, writes: writes}
}

// requireNone fails t naming each write request the watch received during call. Member 0 sends the
// watch a copy of each request the topology's connection sends as it takes the request, before
// JetStream answers it, and the call returned only after every answer it waited for. So a flush
// of the watch's connection, which member 0 answers after every copy it queued for it, leaves
// each copy in the channel.
func (w *writeWatch) requireNone(t *testing.T, call string) {
	t.Helper()
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the write watch: %v", err)
	}
	var subjects []string
	for {
		select {
		case msg := <-w.writes:
			subjects = append(subjects, msg.Subject)
			continue
		default:
		}
		break
	}
	if len(subjects) > 0 {
		t.Fatalf("%s sent %d write requests: %v", call, len(subjects), subjects)
	}
}

// On an empty hub the apply makes the revisions stream and Dispatch's durable with R1's settings,
// field by field, and the topology metadata on the stream, and returns one change for each store
// and consumer it made.
func TestApplyMakesTheRevisionsStreamAndDispatchsDurable(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	changes := h.applied(t, topology.Declared())
	want := []topology.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "ENVOY_CI_REVISIONS", Consumer: "dispatch-ci-revisions"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("the apply returned %v, want %v", changes, want)
	}

	stream := h.stream(t, "ENVOY_CI_REVISIONS")
	consumer := h.consumer(t, "ENVOY_CI_REVISIONS", "dispatch-ci-revisions")
	for _, row := range []struct {
		field     string
		got, want any
	}{
		{"stream subjects", stream.Subjects, []string{"envoy.ci.revisions.>"}},
		{"stream retention", stream.Retention, nats.InterestPolicy},
		{"stream storage", stream.Storage, nats.FileStorage},
		{"stream replicas", stream.Replicas, 3},
		{"stream discard", stream.Discard, nats.DiscardNew},
		{"stream max age", stream.MaxAge, time.Duration(0)},
		{"stream duplicate window", stream.Duplicates, 2 * time.Minute},
		{"stream max bytes", stream.MaxBytes, int64(revisionsMaxBytes)},
		{"stream metadata envoy.topology.version", stream.Metadata["envoy.topology.version"], "1"},
		{"stream metadata envoy.topology.inputs", stream.Metadata["envoy.topology.inputs"], inputsOfNone()},
		{"stream mirror", stream.Mirror, (*nats.StreamSource)(nil)},
		{"stream sources", len(stream.Sources), 0},
		{"consumer durable", consumer.Durable, "dispatch-ci-revisions"},
		{"consumer deliver subject", consumer.DeliverSubject, ""},
		{"consumer ack policy", consumer.AckPolicy, nats.AckExplicitPolicy},
		{"consumer filter subject", consumer.FilterSubject, "envoy.ci.revisions.>"},
		{"consumer ack wait", consumer.AckWait, 2 * time.Minute},
		{"consumer max deliver", consumer.MaxDeliver, -1},
		{"consumer replicas", consumer.Replicas, 3},
		{"consumer memory storage", consumer.MemoryStorage, false},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s = %v, want %v", row.field, row.got, row.want)
		}
	}
}

// The configurations of ENVOY_MEASURE and KV_legion_tasks that #6707's streamset.Declared gives at
// a51db471 (internal/streamset/streamset.go:93-96, and BucketStreamConfig at :165-199 of
// legiontasks.Config(3), history 1 on file storage at 3 replicas). Until #6707 is on main the test
// below compares with these copies.
var (
	measureAt6707 = nats.StreamConfig{
		Name: "ENVOY_MEASURE", Subjects: []string{"envoy-measure.>"}, Retention: nats.LimitsPolicy,
		MaxBytes: 1 << 20, Storage: nats.FileStorage, Replicas: 3,
	}
	legionTasksAt6707 = nats.StreamConfig{
		Name: "KV_legion_tasks", Subjects: []string{"$KV.legion_tasks.>"}, MaxMsgsPerSubject: 1,
		MaxBytes: -1, MaxAge: 0, MaxMsgSize: -1, Storage: nats.FileStorage, Replicas: 3,
		AllowRollup: true, DenyDelete: true, Duplicates: 2 * time.Minute, MaxMsgs: -1,
		MaxConsumers: -1, AllowDirect: true, Discard: nats.DiscardNew,
	}
)

// driftAt6707 is each setting in which got, a deployed stream, differs from want as #6707's Drift
// reads them at a51db471 (internal/streamset/streamset.go:322-368 and bucketDrift at :408-439): the
// copies below want's; a source, a mirror, a republish or a subject transform; a sealed stream or
// a per-message TTL; the storage and retention; and, for a bucket's stream, its subjects, age,
// per-subject, byte, size and message limits, roll-ups, deletes, purges, direct gets and discard,
// and for another stream its subjects and byte limit. A message schedule, which Drift also reads,
// is a setting nats.go v1.55.0 does not decode.
func driftAt6707(want, got nats.StreamConfig, bucket bool) []string {
	var drift []string
	add := func(setting string, wantValue, gotValue any) {
		drift = append(drift, fmt.Sprintf("%s is %v, want %v", setting, gotValue, wantValue))
	}
	if got.Replicas < want.Replicas {
		add("num_replicas", want.Replicas, got.Replicas)
	}
	if len(got.Sources) > 0 || got.Mirror != nil || got.RePublish != nil || got.SubjectTransform != nil {
		add("server writes", "none", fmt.Sprintf("sources %d, mirror %v, republish %v, subject transform %v", len(got.Sources), got.Mirror, got.RePublish, got.SubjectTransform))
	}
	if got.Sealed {
		add("sealed", false, true)
	}
	if got.AllowMsgTTL {
		add("allow_msg_ttl", false, true)
	}
	if got.Storage != want.Storage {
		add("storage", want.Storage, got.Storage)
	}
	if got.Retention != want.Retention {
		add("retention", want.Retention, got.Retention)
	}
	if !slices.Equal(got.Subjects, want.Subjects) {
		add("subjects", want.Subjects, got.Subjects)
	}
	if got.MaxBytes != want.MaxBytes {
		add("max_bytes", want.MaxBytes, got.MaxBytes)
	}
	if !bucket {
		return drift
	}
	for _, field := range []struct {
		setting   string
		want, got any
	}{
		{"max_age", want.MaxAge, got.MaxAge},
		{"max_msgs_per_subject", want.MaxMsgsPerSubject, got.MaxMsgsPerSubject},
		{"max_msg_size", want.MaxMsgSize, got.MaxMsgSize},
		{"max_msgs", want.MaxMsgs, got.MaxMsgs},
		{"allow_rollup_hdrs", want.AllowRollup, got.AllowRollup},
		{"deny_delete", want.DenyDelete, got.DenyDelete},
		{"deny_purge", want.DenyPurge, got.DenyPurge},
		{"allow_direct", want.AllowDirect, got.AllowDirect},
		{"mirror_direct", want.MirrorDirect, got.MirrorDirect},
		{"discard", want.Discard, got.Discard},
	} {
		if field.want != field.got {
			add(field.setting, field.want, field.got)
		}
	}
	return drift
}

// After the apply, ENVOY_MEASURE and KV_legion_tasks are as #6707's declared set gives them, read
// as its Drift reads them, so its streams check finds no difference on either. The configurations
// are copied from #6707 at a51db471 (measureAt6707, legionTasksAt6707).
func TestApplyMakesTheStoresOf6707sDeclaredSetAsItDeclaresThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.applied(t, topology.Declared())
	for _, row := range []struct {
		want   nats.StreamConfig
		bucket bool
	}{{measureAt6707, false}, {legionTasksAt6707, true}} {
		if drift := driftAt6707(row.want, h.stream(t, row.want.Name), row.bucket); len(drift) > 0 {
			t.Errorf("%s differs from #6707's declared stream at a51db471: %s", row.want.Name, strings.Join(drift, "; "))
		}
	}
}

// A second apply on a hub the first made sends no create, update or delete, and returns no change:
// every declared zero and the server's default for it compare equal.
func TestASecondApplySendsNoRequest(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.applied(t, topology.Declared())
	watch := h.watchWrites(t)
	changes, err := h.apply(t, topology.Declared())
	if err != nil {
		t.Fatalf("the second apply: %v", err)
	}
	watch.requireNone(t, "the second apply")
	if len(changes) > 0 {
		t.Fatalf("the second apply returned %v, want no change", changes)
	}
}

// checkRow is one row of TestCheckNamesEachDifferenceAndSendsNoWrite: a change the admin makes
// after an apply, and the one difference Check must name, by its stream, its consumer ("" for the
// stream itself) and its field ("" for a missing store); want false for a change after which Check
// names nothing.
type checkRow struct {
	name                    string
	change                  func(t *testing.T, h *hub)
	stream, consumer, field string
	want                    bool
}

// updated is a checkRow change that updates stream in place.
func updated(stream string, change func(*nats.StreamConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) { h.updateStream(t, stream, change) }
}

// remade is a checkRow change that deletes stream and makes it again with change.
func remade(stream string, change func(*nats.StreamConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) { h.remakeStream(t, stream, change) }
}

// durableUpdated is a checkRow change that updates Dispatch's durable in place.
func durableUpdated(change func(*nats.ConsumerConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) {
		h.updateConsumer(t, topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, change)
	}
}

// durableRemade is a checkRow change that deletes Dispatch's durable and makes it again with change.
func durableRemade(change func(*nats.ConsumerConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) {
		h.remakeConsumer(t, topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, change)
	}
}

// Each field Check compares, changed alone after an apply, is the one difference Check returns,
// naming its store and field, and Check sends no write. A change of the server's own metadata is
// none; a deleted store is named missing; a store just made differs in nothing. nats-server keeps
// a consumer of an interest stream at the stream's replicas ("consumer config replicas must match
// interest retention stream's replicas"), so the row of the durable's replicas applies and checks
// the table with ENVOY_CI_REVISIONS at limits retention, where the durable's replicas change alone.
func TestCheckNamesEachDifferenceAndSendsNoWrite(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		listener  = "KV_envoy_listener"
		measure   = topology.MeasureStream
		tasks     = "KV_legion_tasks"
	)
	rows := []checkRow{
		{"subjects", updated(measure, func(c *nats.StreamConfig) { c.Subjects = []string{"envoy-measure-other.>"} }), measure, "", "subjects", true},
		{"retention", updated(measure, func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }), measure, "", "retention", true},
		{"storage", remade(measure, func(c *nats.StreamConfig) { c.Storage = nats.MemoryStorage }), measure, "", "storage", true},
		{"replicas", updated(measure, func(c *nats.StreamConfig) { c.Replicas = 1 }), measure, "", "num_replicas", true},
		{"discard", updated(measure, func(c *nats.StreamConfig) { c.Discard = nats.DiscardNew }), measure, "", "discard", true},
		{"max age, a bucket's TTL", updated(listener, func(c *nats.StreamConfig) { c.MaxAge = 30 * time.Minute }), listener, "", "max_age", true},
		{"max bytes", updated(measure, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 }), measure, "", "max_bytes", true},
		{"max messages", updated(measure, func(c *nats.StreamConfig) { c.MaxMsgs = 1000 }), measure, "", "max_msgs", true},
		{"max messages per subject, a bucket's history", updated(tasks, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }), tasks, "", "max_msgs_per_subject", true},
		{"max message size", updated(measure, func(c *nats.StreamConfig) { c.MaxMsgSize = 1024 }), measure, "", "max_msg_size", true},
		{"duplicate window", updated(revisions, func(c *nats.StreamConfig) { c.Duplicates = time.Minute }), revisions, "", "duplicate_window", true},
		{"allow rollup", updated(tasks, func(c *nats.StreamConfig) { c.AllowRollup = false }), tasks, "", "allow_rollup_hdrs", true},
		{"deny delete", remade(tasks, func(c *nats.StreamConfig) { c.DenyDelete = false }), tasks, "", "deny_delete", true},
		{"deny purge", updated(measure, func(c *nats.StreamConfig) { c.DenyPurge = true }), measure, "", "deny_purge", true},
		{"allow direct", updated(listener, func(c *nats.StreamConfig) { c.AllowDirect = false }), listener, "", "allow_direct", true},
		{"mirror direct", updated(measure, func(c *nats.StreamConfig) { c.MirrorDirect = true }), measure, "", "mirror_direct", true},
		{"metadata envoy.topology.version", updated(revisions, func(c *nats.StreamConfig) { c.Metadata["envoy.topology.version"] = "0" }), revisions, "", "metadata.envoy.topology.version", true},
		{"metadata envoy.topology.inputs", updated(revisions, func(c *nats.StreamConfig) { c.Metadata["envoy.topology.inputs"] = "sha256:00" }), revisions, "", "metadata.envoy.topology.inputs", true},
		{"durable name", durableRemade(func(c *nats.ConsumerConfig) {
			c.Durable, c.Name, c.InactiveThreshold = "", durable, time.Hour
		}), revisions, durable, "durable_name", true},
		{"deliver subject", durableRemade(func(c *nats.ConsumerConfig) {
			c.DeliverSubject, c.MaxWaiting, c.MaxRequestBatch, c.MaxRequestExpires = "envoy-test.deliver", 0, 0, 0
		}), revisions, durable, "deliver_subject", true},
		{"ack policy", durableRemade(func(c *nats.ConsumerConfig) { c.AckPolicy = nats.AckAllPolicy }), revisions, durable, "ack_policy", true},
		{"filter subject", durableUpdated(func(c *nats.ConsumerConfig) { c.FilterSubject = "envoy.ci.revisions.other.>" }), revisions, durable, "filter_subject", true},
		{"ack wait", durableUpdated(func(c *nats.ConsumerConfig) { c.AckWait = time.Minute }), revisions, durable, "ack_wait", true},
		{"max deliver", durableUpdated(func(c *nats.ConsumerConfig) { c.MaxDeliver = 5 }), revisions, durable, "max_deliver", true},
		{"consumer storage", durableRemade(func(c *nats.ConsumerConfig) { c.MemoryStorage = true }), revisions, durable, "mem_storage", true},
		{"the server's own metadata", updated(revisions, func(c *nats.StreamConfig) { c.Metadata["_nats.envoy.test"] = "set" }), "", "", "", false},
		{"a deleted store", func(t *testing.T, h *hub) {
			if err := h.admin.DeleteStream(tasks); err != nil {
				t.Fatalf("delete stream %s: %v", tasks, err)
			}
		}, tasks, "", "", true},
		{"a store just made", func(*testing.T, *hub) {}, "", "", "", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row, topology.Declared())
		})
	}
	t.Run("consumer replicas", func(t *testing.T) {
		t.Parallel()
		stores := topology.Declared()
		limited := *stores[0].Stream
		limited.Retention = nats.LimitsPolicy
		stores[0].Stream = &limited
		runCheckRow(t, checkRow{"consumer replicas", durableUpdated(func(c *nats.ConsumerConfig) { c.Replicas = 1 }), revisions, durable, "num_replicas", true}, stores)
	})
}

// runCheckRow applies stores to a hub of its own, makes row's change, and requires Check of stores
// to name row's difference alone and send no write.
func runCheckRow(t *testing.T, row checkRow, stores []topology.Store) {
	t.Helper()
	h := startHub(t)
	h.applied(t, stores)
	row.change(t, h)
	watch := h.watchWrites(t)
	differences := h.check(t, stores)
	watch.requireNone(t, "Check")
	if !row.want {
		if len(differences) > 0 {
			t.Fatalf("Check returned %v, want nothing", differences)
		}
		return
	}
	if len(differences) != 1 {
		t.Fatalf("Check returned %d differences %v, want exactly one, %s of %s", len(differences), differences, row.field, describe(row.stream, row.consumer))
	}
	got := differences[0]
	if got.Stream != row.stream || got.Consumer != row.consumer || got.Field != row.field {
		t.Fatalf("Check returned %v, naming field %q of %s, want field %q of %s", got, got.Field, describe(got.Stream, got.Consumer), row.field, describe(row.stream, row.consumer))
	}
}

// describe names a stream, or a consumer on it, as a failure names it.
func describe(stream, consumer string) string {
	if consumer == "" {
		return "stream " + stream
	}
	return "consumer " + consumer + " on stream " + stream
}

// measureOrigin is the stream a row makes ENVOY_MEASURE a mirror of: its subjects do not overlap
// envoy-measure.>, so nats-server takes the update that promotes the mirror (the clustered update
// refuses a promotion whose subjects overlap the origin's, jetstream_cluster.go:11285), and it
// allows no direct gets, so the mirror takes none (stream.go:2221).
var measureOrigin = nats.StreamConfig{
	Name: "MEASURE_ORIGIN", Subjects: []string{"measure-origin.>"}, Storage: nats.FileStorage, Replicas: 3,
}

// measureMirror makes ENVOY_MEASURE, in the place of the one the apply made, a mirror of
// measureOrigin, which holds messages messages, with every other setting of ENVOY_MEASURE's row,
// and waits until the mirror holds them all.
func (h *hub) measureMirror(t *testing.T, messages int) {
	t.Helper()
	if _, err := h.admin.StreamInfo(topology.MeasureStream); err == nil {
		if err := h.admin.DeleteStream(topology.MeasureStream); err != nil {
			t.Fatalf("delete stream %s: %v", topology.MeasureStream, err)
		}
	}
	h.cluster.CreateStream(t, measureOrigin)
	h.cluster.AwaitStream(t, measureOrigin.Name, "measure-origin.a")
	for i := range messages {
		if _, err := h.admin.Publish(fmt.Sprintf("measure-origin.%d", i), []byte("measured")); err != nil {
			t.Fatalf("publish to %s: %v", measureOrigin.Name, err)
		}
	}
	mirror := *rowNamed(t, topology.MeasureStream).Stream
	mirror.Subjects = nil
	mirror.Mirror = &nats.StreamSource{Name: measureOrigin.Name}
	h.cluster.CreateStream(t, mirror)
	testwait.Until(t, fmt.Sprintf("the mirror %s to hold the %d messages of %s", topology.MeasureStream, messages, measureOrigin.Name), func() (string, bool) {
		info, err := h.admin.StreamInfo(topology.MeasureStream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d messages", info.State.Msgs), info.State.Msgs == uint64(messages)
	})
}

// A source, a mirror, a republish or a subject transform planted on a declared stream is a
// difference Check names, and Check sends no write.
func TestCheckNamesASourceAMirrorARepublishOrATransform(t *testing.T) {
	t.Parallel()
	measure := topology.MeasureStream
	for _, row := range []struct {
		name, field string
		plant       func(t *testing.T, h *hub)
	}{
		{"a source", "sources", updated(measure, func(c *nats.StreamConfig) {
			c.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
		})},
		{"a mirror", "mirror", func(t *testing.T, h *hub) { h.measureMirror(t, 3) }},
		{"a republish", "republish", updated(measure, func(c *nats.StreamConfig) {
			c.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
		})},
		{"a subject transform", "subject_transform", updated(measure, func(c *nats.StreamConfig) {
			c.SubjectTransform = &nats.SubjectTransformConfig{Source: "envoy-measure.>", Destination: "envoy-measure.moved.>"}
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.applied(t, topology.Declared())
			row.plant(t, h)
			watch := h.watchWrites(t)
			differences := h.check(t, topology.Declared())
			watch.requireNone(t, "Check")
			if !slices.ContainsFunc(differences, func(d topology.Difference) bool {
				return d.Stream == measure && d.Consumer == "" && d.Field == row.field
			}) {
				t.Fatalf("Check returned %v, naming no %s of stream %s", differences, row.field, measure)
			}
		})
	}
}

// withStream is a copy of row whose stream configuration change has changed.
func withStream(row topology.Store, change func(*nats.StreamConfig)) topology.Store {
	config := *row.Stream
	change(&config)
	row.Stream = &config
	return row
}

// withBucket is a copy of row whose bucket configuration change has changed.
func withBucket(row topology.Store, change func(*nats.KeyValueConfig)) topology.Store {
	config := *row.Bucket
	change(&config)
	row.Bucket = &config
	return row
}

// Apply never lowers a byte limit, a message limit, a per-subject message limit, an age or a replica
// count: it returns an error naming the store, the field and both values, sends no update, and the
// deployed value stays. The control rows make each store with the field below the row's value,
// and Apply raises it and returns the change.
func TestApplyNeverLowersALimitOrAReplicaCount(t *testing.T) {
	t.Parallel()
	measure := func(t *testing.T) topology.Store { return rowNamed(t, topology.MeasureStream) }
	listener := func(t *testing.T) topology.Store { return rowNamed(t, "KV_envoy_listener") }
	tasks := func(t *testing.T) topology.Store { return rowNamed(t, "KV_legion_tasks") }
	for _, row := range []struct {
		name string
		// row is the row Apply takes, and made the stream the admin makes in its place.
		row  func(t *testing.T) topology.Store
		made func(*nats.StreamConfig)
		// field, deployed and declared are the field and the two values; refused is whether Apply
		// refuses the change.
		field              string
		deployed, declared string
		refused            bool
		// held reads the field from the stream after the apply.
		held func(nats.StreamConfig) string
	}{
		{"byte limit", measure, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 }, "max_bytes", "2097152", "1048576", true,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxBytes) }},
		{"message limit", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.MaxMsgs = 1000 })
		}, func(c *nats.StreamConfig) { c.MaxMsgs = 2000 }, "max_msgs", "2000", "1000", true,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgs) }},
		{"per-subject message limit, a bucket's history", tasks, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }, "max_msgs_per_subject", "2", "1", true,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgsPerSubject) }},
		{"age", listener, func(c *nats.StreamConfig) { c.MaxAge = 30 * time.Minute }, "max_age", "30m0s", "20m0s", true,
			func(c nats.StreamConfig) string { return c.MaxAge.String() }},
		{"replica count", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.Replicas = 1 })
		}, func(c *nats.StreamConfig) { c.Replicas = 3 }, "num_replicas", "3", "1", true,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.Replicas) }},
		{"control: a byte limit below", measure, func(c *nats.StreamConfig) { c.MaxBytes = 512 << 10 }, "max_bytes", "524288", "1048576", false,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxBytes) }},
		{"control: a message limit below", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.MaxMsgs = 1000 })
		}, func(c *nats.StreamConfig) { c.MaxMsgs = 500 }, "max_msgs", "500", "1000", false,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgs) }},
		{"control: a history below", func(t *testing.T) topology.Store {
			return withBucket(tasks(t), func(c *nats.KeyValueConfig) { c.History = 2 })
		}, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 1 }, "max_msgs_per_subject", "1", "2", false,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgsPerSubject) }},
		{"control: an age below", listener, func(c *nats.StreamConfig) { c.MaxAge = 10 * time.Minute }, "max_age", "10m0s", "20m0s", false,
			func(c nats.StreamConfig) string { return c.MaxAge.String() }},
		{"control: a replica count below", measure, func(c *nats.StreamConfig) { c.Replicas = 1 }, "num_replicas", "1", "3", false,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.Replicas) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			store := row.row(t)
			deployed := store.Config()
			row.made(&deployed)
			h.cluster.CreateStream(t, deployed)
			h.cluster.AwaitStream(t, deployed.Name, strings.TrimSuffix(deployed.Subjects[0], ">")+"a")
			stored := uint64(0)
			if store.Bucket != nil && deployed.MaxMsgsPerSubject > 1 {
				// Two values of one key, which a lower per-subject limit would cut to one.
				for _, value := range []string{"first", "second"} {
					if _, err := h.admin.Publish("$KV."+store.Bucket.Bucket+".key", []byte(value)); err != nil {
						t.Fatalf("put %s: %v", value, err)
					}
					stored++
				}
			}
			watch := h.watchWrites(t)
			changes, err := h.apply(t, []topology.Store{store})
			after := h.stream(t, deployed.Name)
			if !row.refused {
				if err != nil {
					t.Fatalf("apply: %v", err)
				}
				want := []topology.Change{{Stream: deployed.Name, Field: row.field, From: row.deployed, To: row.declared}}
				if !slices.Equal(changes, want) {
					t.Fatalf("apply returned %v, want %v", changes, want)
				}
				if got := row.held(after); got != row.declared {
					t.Fatalf("after the apply %s is %s, want it raised to %s", row.field, got, row.declared)
				}
				return
			}
			watch.requireNone(t, "an apply that would lower "+row.field)
			var refusal *topology.Refusal
			if !errors.As(err, &refusal) || refusal.Stream != deployed.Name || refusal.Field != row.field || refusal.Deployed != row.deployed || refusal.Declared != row.declared {
				t.Fatalf("apply returned the error %v, want a refusal naming %s, %s, %s and %s", err, deployed.Name, row.field, row.deployed, row.declared)
			}
			for _, named := range []string{deployed.Name, row.field, row.deployed, row.declared} {
				if !strings.Contains(err.Error(), named) {
					t.Fatalf("apply's error %q does not name %s", err, named)
				}
			}
			if len(changes) > 0 {
				t.Fatalf("apply returned the changes %v with its refusal, want none", changes)
			}
			if got := row.held(after); got != row.deployed {
				t.Fatalf("after the apply %s is %s, want it kept at %s", row.field, got, row.deployed)
			}
			info, err := h.admin.StreamInfo(deployed.Name)
			if err != nil {
				t.Fatalf("read stream %s: %v", deployed.Name, err)
			}
			if stored > 0 && info.State.Msgs != stored {
				t.Fatalf("after the apply %s holds %d messages, want the %d it stored", deployed.Name, info.State.Msgs, stored)
			}
		})
	}
}

// changeKey is what TestApplyUpdatesTowardTheDeclaredValues compares of a change: what it changed.
type changeKey struct{ stream, consumer, field string }

// Apply moves each state the admin makes toward the row's declared values: it makes a missing
// durable alone, raises a byte limit, removes a planted source, republish or mirror, the last in
// place with every message the mirror copied, and restores the declared subjects, returning one
// change for each field it set; Check then returns nothing.
func TestApplyUpdatesTowardTheDeclaredValues(t *testing.T) {
	t.Parallel()
	const measure = topology.MeasureStream
	for _, row := range []struct {
		name  string
		store func(t *testing.T) topology.Store
		// make makes the state the apply starts from; it returns how many messages the stream
		// holds, which the apply must keep.
		make func(t *testing.T, h *hub) uint64
		want []changeKey
	}{
		{"a stream whose durable is missing", revisionsRow, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, revisionsRow(t).Config())
			return 0
		}, []changeKey{{topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, ""}}},
		{"a byte limit below and a planted source", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, rowNamed(t, "KV_legion_tasks").Config())
			made := rowNamed(t, measure).Config()
			made.MaxBytes = 512 << 10
			made.Duplicates = 2 * time.Minute
			made.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "max_bytes"}, {measure, "", "sources"}}},
		{"a planted republish", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "republish"}}},
		{"a mirror", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, func(t *testing.T, h *hub) uint64 {
			h.measureMirror(t, 3)
			return 3
		}, []changeKey{{measure, "", "subjects"}, {measure, "", "duplicate_window"}, {measure, "", "mirror"}}},
		{"other subjects", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.Subjects = []string{"envoy-measure-other.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "subjects"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			store := row.store(t)
			stored := row.make(t, h)
			changes, err := h.apply(t, []topology.Store{store})
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			got := make([]changeKey, len(changes))
			for i, change := range changes {
				got[i] = changeKey{change.Stream, change.Consumer, change.Field}
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("apply returned %v, want changes of %v", changes, row.want)
			}
			h.settle(t, []topology.Store{store})
			info, err := h.admin.StreamInfo(store.Name())
			if err != nil {
				t.Fatalf("read stream %s: %v", store.Name(), err)
			}
			if info.State.Msgs != stored {
				t.Fatalf("after the apply %s holds %d messages, want the %d it held", store.Name(), info.State.Msgs, stored)
			}
			if differences := h.check(t, []topology.Store{store}); len(differences) > 0 {
				t.Fatalf("after the apply Check returned %v, want nothing", differences)
			}
		})
	}
}

// withoutConsumers is stores with no declared consumer, for a wait (settle) on what an apply in the
// fresh consumer-name mode made, which holds no consumer.
func withoutConsumers(stores []topology.Store) []topology.Store {
	bare := slices.Clone(stores)
	for i := range bare {
		bare[i].Consumers = nil
	}
	return bare
}

// consumersOn is the admin's list of the consumers on stream. The stream info's count of them must
// agree, so that a list the server never answered does not read as an empty one.
func (h *hub) consumersOn(t *testing.T, stream string) []string {
	t.Helper()
	var names []string
	for name := range h.admin.ConsumerNames(stream, nats.Context(testwait.Context(t))) {
		names = append(names, name)
	}
	info, err := h.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	if info.State.Consumers != len(names) {
		t.Fatalf("stream %s counts %d consumers, and its consumer list names %v", stream, info.State.Consumers, names)
	}
	return names
}

// In the fresh consumer-name mode Dispatch makes its durable under a fresh name, so the apply on an
// empty hub makes the four stores and no consumer, and returns exactly the four; Check then owes
// the durable to Dispatch on one line and counts no difference.
func TestApplyMakesNoDurableInTheFreshMode(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	changes, err := h.applyIn(t, topology.Declared(), topology.FreshNames)
	if err != nil {
		t.Fatalf("the fresh-mode apply: %v", err)
	}
	want := []topology.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("the fresh-mode apply returned %v, want exactly the four stores %v", changes, want)
	}
	h.settle(t, withoutConsumers(topology.Declared()))
	if consumers := h.consumersOn(t, topology.CIRevisionsStream); len(consumers) > 0 {
		t.Fatalf("after the fresh-mode apply %s holds the consumers %v, want none", topology.CIRevisionsStream, consumers)
	}

	watch := h.watchWrites(t)
	changes, err = h.applyIn(t, topology.Declared(), topology.FreshNames)
	if err != nil || len(changes) > 0 {
		t.Fatalf("a second fresh-mode apply returned changes %v and error %v, want neither", changes, err)
	}
	watch.requireNone(t, "a fresh-mode apply with every declared consumer missing")

	differences, owed := h.checkIn(t, topology.Declared(), topology.FreshNames)
	if len(differences) > 0 {
		t.Fatalf("Check in the fresh mode returned the differences %v, want none", differences)
	}
	wantOwed := []topology.Owed{{Stream: "ENVOY_CI_REVISIONS", Consumer: "dispatch-ci-revisions"}}
	if !slices.Equal(owed, wantOwed) {
		t.Fatalf("Check in the fresh mode owed %v, want exactly %v", owed, wantOwed)
	}
	if line, want := owed[0].String(), "consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch"; line != want {
		t.Fatalf("the owed line reads %q, want %q", line, want)
	}
}

// durableMade has the admin make the revisions stream as its row declares it and, under its fixed
// name, Dispatch's durable with the row's settings as change leaves them, and waits until every
// member answers for both.
func (h *hub) durableMade(t *testing.T, change func(*nats.ConsumerConfig)) {
	t.Helper()
	row := revisionsRow(t)
	h.cluster.CreateStream(t, row.Config())
	config := row.Consumers[0].Config
	change(&config)
	if _, err := h.admin.AddConsumer(topology.CIRevisionsStream, &config); err != nil {
		t.Fatalf("make consumer %s on %s: %v", config.Durable, topology.CIRevisionsStream, err)
	}
	h.settle(t, []topology.Store{row})
}

// In the fresh consumer-name mode Check compares an existing fixed-name durable as in the fixed
// mode. Apply reconciles a differing ack wait in place, keeping the consumer's creation time and
// every other setting, and Check then reports neither a difference nor an owed consumer.
func TestTheFreshModeChecksAnExistingFixedNameDurable(t *testing.T) {
	t.Parallel()
	t.Run("the row's settings", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.durableMade(t, func(*nats.ConsumerConfig) {})
		watch := h.watchWrites(t)
		differences, owed := h.checkIn(t, []topology.Store{revisionsRow(t)}, topology.FreshNames)
		watch.requireNone(t, "Check in the fresh mode")
		if len(differences) > 0 || len(owed) > 0 {
			t.Fatalf("Check in the fresh mode returned the differences %v and owed %v, want neither", differences, owed)
		}
	})
	t.Run("an ack wait of 1 minute", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.durableMade(t, func(c *nats.ConsumerConfig) {
			c.AckWait = time.Minute
			c.Description = "kept through an in-place update"
			c.MaxWaiting, c.MaxAckPending = 17, 23
			c.MaxRequestBatch, c.MaxRequestMaxBytes = 31, 4096
			c.MaxRequestExpires = time.Minute
			c.HeadersOnly = true
			c.Metadata = map[string]string{"topology-test": "kept"}
		})
		watch := h.watchWrites(t)
		differences, owed := h.checkIn(t, []topology.Store{revisionsRow(t)}, topology.FreshNames)
		watch.requireNone(t, "Check in the fresh mode")
		if len(owed) > 0 {
			t.Fatalf("Check in the fresh mode owed %v, want nothing owed for a durable the hub holds", owed)
		}
		want := topology.Difference{
			Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable,
			Field: "ack_wait", Declared: "2m0s", Deployed: "1m0s",
		}
		if len(differences) != 1 || differences[0] != want {
			t.Fatalf("Check in the fresh mode returned the differences %v, want exactly %v", differences, want)
		}

		before, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
		if err != nil {
			t.Fatalf("read the durable before Apply: %v", err)
		}
		changes, err := h.applyIn(t, []topology.Store{revisionsRow(t)}, topology.FreshNames)
		if err != nil {
			t.Fatalf("Apply in the fresh mode: %v", err)
		}
		wantChange := topology.Change{
			Stream: want.Stream, Consumer: want.Consumer, Field: want.Field,
			From: want.Deployed, To: want.Declared,
		}
		if !slices.Equal(changes, []topology.Change{wantChange}) {
			t.Fatalf("Apply in the fresh mode returned %v, want only %v", changes, wantChange)
		}
		after, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
		if err != nil {
			t.Fatalf("read the durable after Apply: %v", err)
		}
		if !after.Created.Equal(before.Created) {
			t.Fatalf("Apply recreated the durable: created at %s before, %s afterwards", before.Created, after.Created)
		}
		wantConfig := before.Config
		wantConfig.AckWait = revisionsRow(t).Consumers[0].Config.AckWait
		if !reflect.DeepEqual(after.Config, wantConfig) {
			t.Fatalf("after Apply the durable holds %+v, want the row's ack wait with every other field kept: %+v", after.Config, wantConfig)
		}
		differences, owed = h.checkIn(t, []topology.Store{revisionsRow(t)}, topology.FreshNames)
		if len(differences) > 0 || len(owed) > 0 {
			t.Fatalf("after Apply Check returned differences %v and owed %v, want neither", differences, owed)
		}
	})
}

// deleteBeforeUpdate removes the durable after Apply's read and before forwarding its update.
// The admin's acknowledged delete fixes the order without a sleep or a scheduling race.
type deleteBeforeUpdate struct {
	topology.ConsumerUpdater
	admin  nats.JetStreamContext
	called bool
}

func (u *deleteBeforeUpdate) UpdateConsumer(ctx context.Context, stream string, cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	u.called = true
	if err := u.admin.DeleteConsumer(stream, cfg.Durable, nats.Context(ctx)); err != nil {
		return nil, fmt.Errorf("delete the durable before its update: %w", err)
	}
	return u.ConsumerUpdater.UpdateConsumer(ctx, stream, cfg)
}

// An existing durable that vanishes before its update is not recreated, in either naming mode.
// A subsequent fresh-mode Check owes it to Dispatch and reports no difference.
func TestAnUpdateOfAVanishedDurableMakesNothing(t *testing.T) {
	t.Parallel()
	for _, names := range []topology.ConsumerNames{topology.FreshNames, topology.FixedNames} {
		t.Run(names.String(), func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
			updater := &deleteBeforeUpdate{ConsumerUpdater: h.updater, admin: h.admin}
			h.updater = updater
			stores := []topology.Store{revisionsRow(t)}
			changes, err := h.applyIn(t, stores, names)
			if !updater.called {
				t.Errorf("Apply never called the update-only client: changes %v, error %v", changes, err)
			}
			if !errors.Is(err, jetstream.ErrConsumerDoesNotExist) || !strings.Contains(err.Error(), topology.DispatchCIRevisionsDurable) ||
				!strings.Contains(err.Error(), "vanished") || !strings.Contains(err.Error(), "nothing was made under its name") {
				t.Errorf("Apply returned %v, want the vanished-consumer error naming %s and saying nothing was made under its name", err, topology.DispatchCIRevisionsDurable)
			}
			if len(changes) > 0 {
				t.Errorf("Apply returned changes %v for a vanished durable, want none", changes)
			}
			if consumers := h.consumersOn(t, topology.CIRevisionsStream); len(consumers) > 0 {
				t.Errorf("after Apply the stream holds consumers %v, want none", consumers)
			}
			differences, owed := h.checkIn(t, stores, topology.FreshNames)
			wantOwed := []topology.Owed{{Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable}}
			if len(differences) > 0 || !slices.Equal(owed, wantOwed) {
				t.Errorf("after Apply fresh-mode Check returned differences %v and owed %v, want no difference and owed %v", differences, owed, wantOwed)
			}
		})
	}
}

// revisionSubject is the subject of the revision of pull request number n of a test repository.
func revisionSubject(n int) string {
	return fmt.Sprintf("%sexample.widgets.%d", topology.CIRevisionsSubjectPrefix, n)
}

// publishRevisions publishes revisions first to last through the topology's connection, once every
// member routes the stream's subjects, and fails t on a refusal.
func (h *hub) publishRevisions(t *testing.T, first, last int) {
	t.Helper()
	h.cluster.AwaitStream(t, topology.CIRevisionsStream, revisionSubject(first))
	for n := first; n <= last; n++ {
		if _, err := h.js.Publish(revisionSubject(n), fmt.Appendf(nil, "revision %d", n)); err != nil {
			t.Fatalf("publish revision %d: %v", n, err)
		}
	}
}

// dispatchReader is a reader's own connection to Dispatch's durable, made once it is needed.
func (h *hub) dispatchReader(t *testing.T) jetstream.Consumer {
	t.Helper()
	conn := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream for the reader: %v", err)
	}
	consumer, err := js.Consumer(testwait.Context(t), topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
	if err != nil {
		t.Fatalf("the reader binds %s on %s: %v", topology.DispatchCIRevisionsDurable, topology.CIRevisionsStream, err)
	}
	return consumer
}

// pull pulls n revisions from consumer with one waiting pull, until the test's own deadline.
func pull(t *testing.T, consumer jetstream.Consumer, n int) []jetstream.Msg {
	t.Helper()
	batch, err := consumer.Fetch(n, jetstream.FetchContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("pull %d revisions: %v", n, err)
	}
	var msgs []jetstream.Msg
	for msg := range batch.Messages() {
		msgs = append(msgs, msg)
	}
	if len(msgs) != n {
		t.Fatalf("the pull brought %d revisions, want %d (%v)", len(msgs), n, batch.Error())
	}
	return msgs
}

// awaitStored waits until the revisions stream holds n messages, and returns its state then.
func (h *hub) awaitStored(t *testing.T, n uint64) nats.StreamState {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s to hold %d messages", topology.CIRevisionsStream, n), func() (storedRead, bool) {
		info, err := h.admin.StreamInfo(topology.CIRevisionsStream)
		if err != nil {
			return storedRead{err: err}, false
		}
		return storedRead{state: info.State}, info.State.Msgs == n
	}).state
}

// storedRead is one read of awaitStored's wait, as its failure prints it.
type storedRead struct {
	state nats.StreamState
	err   error
}

func (r storedRead) String() string {
	if r.err != nil {
		return r.err.Error()
	}
	return fmt.Sprintf("%d messages, sequences %d to %d", r.state.Msgs, r.state.FirstSeq, r.state.LastSeq)
}

// Revisions published after the apply, while no reader is connected, stay on the stream, and a
// reader that connects afterwards pulls every one from Dispatch's durable.
func TestARevisionPublishedBeforeDispatchReadsIsKept(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.applied(t, []topology.Store{revisionsRow(t)})
	h.publishRevisions(t, 1, 10)
	msgs := pull(t, h.dispatchReader(t), 10)
	for i, msg := range msgs {
		if want := revisionSubject(i + 1); msg.Subject() != want {
			t.Fatalf("revision %d pulled is on %s, want %s", i+1, msg.Subject(), want)
		}
	}
}

// A revision the reader acknowledges leaves the stream, and one it has not acknowledged stays: of
// two pulled, the first acknowledged leaves while the second stays, and the second leaves at its
// own acknowledgement.
func TestAnAcknowledgedRevisionLeavesTheStream(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.applied(t, []topology.Store{revisionsRow(t)})
	h.publishRevisions(t, 1, 2)
	msgs := pull(t, h.dispatchReader(t), 2)
	if err := msgs[0].DoubleAck(testwait.Context(t)); err != nil {
		t.Fatalf("acknowledge the first revision: %v", err)
	}
	state := h.awaitStored(t, 1)
	if state.FirstSeq != 2 {
		t.Fatalf("after the first revision's acknowledgement the stream holds sequence %d, want the unacknowledged second, 2", state.FirstSeq)
	}
	if err := msgs[1].DoubleAck(testwait.Context(t)); err != nil {
		t.Fatalf("acknowledge the second revision: %v", err)
	}
	h.awaitStored(t, 0)
}

// revisionBytes is the size of each revision TestAFullRevisionsStreamRefusesARevisionAndKeepsTheStoredOnes
// publishes, and fullAfter how many such revisions its stream's byte limit holds: a stored
// message takes its data, its subject and a few dozen bytes of the file store's own.
const (
	revisionBytes = 1000
	fullAfter     = 3
)

// At its byte limit the revisions stream, with every setting of its row but a byte limit of a few
// revisions, refuses the next publish with nats-server's answer, and keeps every revision it
// stored, each at its sequence.
func TestAFullRevisionsStreamRefusesARevisionAndKeepsTheStoredOnes(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	small := withStream(revisionsRow(t), func(c *nats.StreamConfig) { c.MaxBytes = (fullAfter + 1) * (revisionBytes + 64) })
	h.applied(t, []topology.Store{small})
	h.cluster.AwaitStream(t, topology.CIRevisionsStream, revisionSubject(1))
	stored := map[uint64][]byte{}
	var refusal error
	for n := 1; n <= 4*fullAfter && refusal == nil; n++ {
		data := slices.Repeat([]byte{byte('a' + n)}, revisionBytes)
		ack, err := h.js.Publish(revisionSubject(n), data)
		if err != nil {
			refusal = err
			break
		}
		stored[ack.Sequence] = data
	}
	if refusal == nil || !strings.Contains(refusal.Error(), "maximum bytes exceeded") {
		t.Fatalf("after %d stored revisions the publish answered %v, want nats-server's refusal, maximum bytes exceeded", len(stored), refusal)
	}
	if len(stored) == 0 {
		t.Fatal("the stream refused the first revision")
	}
	info, err := h.admin.StreamInfo(topology.CIRevisionsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.State.Msgs != uint64(len(stored)) {
		t.Fatalf("the full stream holds %d revisions, want the %d it stored", info.State.Msgs, len(stored))
	}
	for sequence, data := range stored {
		msg, err := h.admin.GetMsg(topology.CIRevisionsStream, sequence)
		if err != nil {
			t.Fatalf("read stored revision %d: %v", sequence, err)
		}
		if !slices.Equal(msg.Data, data) {
			t.Fatalf("stored revision %d holds other bytes than it was published with", sequence)
		}
	}
}
