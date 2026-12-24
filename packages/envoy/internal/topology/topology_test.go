package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// revisionsMaxBytes is R2's byte limit at the fixture's readings: ⌈3,600 × 10 × r × s ÷ 0.7⌉,
// rounded up to 48,424 MiB.
const revisionsMaxBytes = 50_776_244_224

// defaultDigest is the value of envoy.topology.inputs on every store of an apply that takes the
// default inputs, a session age of 2 hours.
func defaultDigest() string { return topology.InputsDigest(topology.DefaultInputs()) }

// revisionsRow is the table's row of ENVOY_CI_REVISIONS.
func revisionsRow(t *testing.T) topology.Store {
	t.Helper()
	return rowNamed(t, topology.CIRevisionsStream)
}

// rowNamed is the table's row whose stream is name.
func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	stores := topology.Declared()
	return stores[rowIndex(t, stores, name)]
}

// rowIndex is the index in stores of the row whose stream is name.
func rowIndex(t *testing.T, stores []topology.Store, name string) int {
	t.Helper()
	i := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == name })
	if i < 0 {
		t.Fatalf("the table holds no row %s", name)
	}
	return i
}

// literalSubject is a literal subject that pattern, a subject or a subject pattern, matches: each
// wildcard token, * or >, written as "settled".
func literalSubject(pattern string) string {
	tokens := strings.Split(pattern, ".")
	for i, token := range tokens {
		if token == "*" || token == ">" {
			tokens[i] = "settled"
		}
	}
	return strings.Join(tokens, ".")
}

// madeOnEmptyHub are the changes an apply of stores on an empty hub returns in the consumer-name
// mode names: each store made, in the table's order, followed by each of its declared consumers
// the mode makes, every one in the fixed mode and all but Dispatch's durable in the fresh mode.
func madeOnEmptyHub(stores []topology.Store, names reconcile.ConsumerNames) []reconcile.Change {
	var changes []reconcile.Change
	for _, store := range stores {
		changes = append(changes, reconcile.Change{Stream: store.Name()})
		for _, consumer := range store.Consumers {
			if names == reconcile.FreshNames && store.Name() == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
			}
			changes = append(changes, reconcile.Change{Stream: store.Name(), Consumer: consumer.Config.Durable})
		}
	}
	return changes
}

// hub is a test's own three-member cluster, each member taking testnats.LargeFileStoreLimit,
// with the connection the topology's calls take and the test's own admin connection.
type hub struct {
	cluster *testnats.Cluster
	// conn is the topology's connection, to member 0, where the write watch listens
	// (watchWrites): the connection whose server decides the copies (reconcile.Rows).
	conn *nats.Conn
	// js is the topology's connection's JetStream context.
	js nats.JetStreamContext
	// api sends the topology's raw JetStream API requests on conn.
	api reconcile.Requester
	// admin is the test's own JetStream context, through which it makes the state it starts from
	// and reads what the topology made.
	admin nats.JetStreamContext
}

// startHub starts a test's hub.
func startHub(t *testing.T) *hub {
	t.Helper()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return &hub{cluster: cluster, conn: conn, js: js, api: conn, admin: jetStreamOn(t, cluster.URL())}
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
func (h *hub) apply(t *testing.T, stores []topology.Store) ([]reconcile.Change, error) {
	t.Helper()
	return h.applyIn(t, stores, reconcile.FixedNames)
}

// applyIn applies stores to the hub in the consumer-name mode names.
func (h *hub) applyIn(t *testing.T, stores []topology.Store, names reconcile.ConsumerNames) ([]reconcile.Change, error) {
	t.Helper()
	return reconcile.Apply(testwait.Context(t), h.api, stores, names)
}

// applied applies stores to the hub, fails t on an error, and waits until every member answers
// for what the apply made (settle).
func (h *hub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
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
func (h *hub) check(t *testing.T, stores []topology.Store) []reconcile.Difference {
	t.Helper()
	differences, owed := h.checkIn(t, stores, reconcile.FixedNames)
	if len(owed) > 0 {
		t.Fatalf("Check in the fixed mode owed %v to another creator, want nothing owed", owed)
	}
	return differences
}

// checkIn checks the hub against stores in the consumer-name mode names, and fails t on an error.
func (h *hub) checkIn(t *testing.T, stores []topology.Store, names reconcile.ConsumerNames) ([]reconcile.Difference, []reconcile.Owed) {
	t.Helper()
	differences, owed, err := reconcile.Check(testwait.Context(t), h.api, stores, names)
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
		h.cluster.AwaitStream(t, store.Name(), literalSubject(config.Subjects[0]))
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumerCopies(store, consumer))
		}
	}
}

// consumerCopies is how many copies a declared consumer of store holds once settled: its own
// replica count, or its stream's where it declares none.
func consumerCopies(store topology.Store, consumer topology.Consumer) int {
	if consumer.Config.Replicas == 0 {
		return store.Config().Replicas
	}
	return consumer.Config.Replicas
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
		if strings.HasPrefix(key, topology.ServerMetadataPrefix) {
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
	var info *nats.ConsumerInfo
	err := testnats.AwaitReply(t, fmt.Sprintf("read consumer %s on %s", consumer, stream), func(wait time.Duration) error {
		var err error
		info, err = h.admin.ConsumerInfo(stream, consumer, nats.MaxWait(wait))
		return err
	})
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
// change the server makes on no update. Each of its requests waits testnats' readWait at most, and
// is sent again while it draws no answer (testnats.AwaitReply): its read of the consumer, the
// delete and AddConsumer, whose read of the consumer before its create (nats.go v1.55.0
// jsm.go:447-471) can draw no answer from any member. The consumer's leader answers the delete
// once it has applied the removal, and the meta leader can apply it later; until then the meta
// leader holds the assignment, and it leaves the read unanswered while its copy still names the
// deleted leader, and answers the 503 of error code 10008, which AwaitReply sends again too, once
// that copy knows no leader and its JetStream has run 10 s; the other members hold no assignment
// to answer for (nats-server v2.15.1 jsConsumerInfoRequest, isGroupLeaderless).
//
// A retry's not-found answer can mean only an in-flight tombstone, before the removal is
// committed or applied (jsClusteredConsumerDeleteRequest). On that path, read until the applied
// consumer is absent before AwaitMetaApplied snapshots the commit index and waits for every
// member, so AddConsumer cannot mistake the old configuration for a conflicting consumer.
func (h *hub) remakeConsumer(t *testing.T, stream, consumer string, change func(*nats.ConsumerConfig)) {
	t.Helper()
	config := h.consumer(t, stream, consumer)
	sends := 0
	err := testnats.AwaitReply(t, fmt.Sprintf("delete consumer %s on %s", consumer, stream), func(wait time.Duration) error {
		sends++
		return h.admin.DeleteConsumer(stream, consumer, nats.MaxWait(wait))
	})
	if sends > 1 && errors.Is(err, nats.ErrConsumerNotFound) {
		// Unlike a successful delete acknowledgement, this answer does not prove the removal
		// committed. ConsumerInfo prefers the applied assignment over the in-flight tombstone.
		testwait.Until(t, fmt.Sprintf("consumer %s on %s to be removed after an unanswered delete", consumer, stream), func() (string, bool) {
			err := testnats.AwaitReply(t, fmt.Sprintf("confirm removal of consumer %s on %s", consumer, stream), func(wait time.Duration) error {
				_, err := h.admin.ConsumerInfo(stream, consumer, nats.MaxWait(wait))
				return err
			})
			if errors.Is(err, nats.ErrConsumerNotFound) {
				return "consumer not found", true
			}
			if err != nil {
				t.Fatalf("confirm removal of consumer %s on %s: %v", consumer, stream, err)
			}
			return "the applied consumer is still present", false
		})
		h.cluster.AwaitMetaApplied(t)
	} else if err != nil {
		t.Fatalf("delete consumer %s on %s: %v", consumer, stream, err)
	}
	change(&config)
	err = testnats.AwaitReply(t, fmt.Sprintf("make consumer %s on %s again", consumer, stream), func(wait time.Duration) error {
		_, err := h.admin.AddConsumer(stream, &config, nats.MaxWait(wait))
		return err
	})
	if err != nil {
		t.Fatalf("make consumer %s on %s again: %v", consumer, stream, err)
	}
	// The new consumer's first leader answers the create, and a member can still lag behind the
	// meta log then, holding the deleted consumer's assignment; once its copy of the deleted group
	// knows no leader and its JetStream has run 10 s, it answers every read of the consumer at once
	// with the 503 of error code 10008 (nats-server v2.15.1 jsConsumerInfoRequest,
	// isGroupLeaderless). The row reads the consumer next, through check or reconcile, so the
	// remake ends once every member has applied the meta group's log (AwaitMetaApplied), as
	// docs/testing/a-request-after-a-delete-on-a-cluster.md has a request after a delete wait.
	h.cluster.AwaitMetaApplied(t)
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

// On an empty hub the apply makes the revisions stream and Dispatch's durable with the declared
// settings, field by field, and the topology metadata on the stream, and returns one change for
// each store and consumer it made, ClickHouse's durable on the CI events stream among them.
func TestApplyMakesTheRevisionsStreamAndDispatchsDurable(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	changes := h.applied(t, []topology.Store{revisionsRow(t)})
	want := []reconcile.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "ENVOY_CI_REVISIONS", Consumer: "dispatch-ci-revisions"},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
		{Stream: "ENVOY_CI_EVENTS"},
		{Stream: "ENVOY_CI_EVENTS", Consumer: "clickhouse-ci"},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
		{"stream metadata envoy.topology.version", stream.Metadata["envoy.topology.version"], topology.Version},
		{"stream metadata envoy.topology.inputs", stream.Metadata["envoy.topology.inputs"], defaultDigest()},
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

// On an empty three-member hub the apply makes every store the table declares, each stream, bucket
// and object store as a stream of its row's rendered configuration, a stream before its consumers,
// and returns one change for each store and consumer it made, in the table's order. Every store
// then carries the table's version and the default inputs' digest, the notification stream its
// generation and an identity, each bucket and object store opens through nats.go as one, and
// Check finds no difference. The members' file store limit, testnats.LargeFileStoreLimit, holds
// the table's byte limits (reconcile.FileStore).
func TestApplyMakesEveryDeclaredStoreOnAnEmptyHub(t *testing.T) {
	t.Parallel()
	stores := topology.Declared()
	if need := reconcile.FileStore(stores); need > int64(testnats.LargeFileStoreLimit) {
		t.Fatalf("the table needs a file store of %d bytes, above the %d of the test hub's members", need, int64(testnats.LargeFileStoreLimit))
	}
	h := startHub(t)
	changes := h.applied(t, stores)
	if want := madeOnEmptyHub(stores, reconcile.FixedNames); !slices.Equal(changes, want) {
		t.Fatalf("the apply returned %v, want %v", changes, want)
	}
	for _, store := range stores {
		config := h.stream(t, store.Name())
		for key, want := range map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: defaultDigest()} {
			if got := config.Metadata[key]; got != want {
				t.Errorf("stream %s holds metadata %s %q, want %q", store.Name(), key, got, want)
			}
		}
		switch {
		case store.Bucket != nil:
			if _, err := h.admin.KeyValue(store.Bucket.Bucket); err != nil {
				t.Errorf("open the bucket %s the apply made: %v", store.Bucket.Bucket, err)
			}
		case store.ObjectStore != nil:
			if _, err := h.admin.ObjectStore(store.ObjectStore.Bucket); err != nil {
				t.Errorf("open the object store %s the apply made: %v", store.ObjectStore.Bucket, err)
			}
		}
	}
	notifications := h.stream(t, topology.Stream)
	if got := notifications.Metadata[topology.StreamGenerationMetadataKey]; got != topology.StreamGeneration {
		t.Errorf("stream %s holds the generation %q, want the table's %q", topology.Stream, got, topology.StreamGeneration)
	}
	if notifications.Metadata[topology.StreamIDMetadataKey] == "" {
		t.Errorf("stream %s holds no identity under %s", topology.Stream, topology.StreamIDMetadataKey)
	}
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("after the apply Check returned %v, want nothing", differences)
	}
}

// After the apply, ENVOY_MEASURE and KV_legion_tasks are as #6707's declared set,
// internal/streamset's, gives them, read by its own Drift, so its streams check finds no
// difference on either.
func TestApplyMakesTheStoresOf6707sDeclaredSetAsItDeclaresThem(t *testing.T) {
	t.Parallel()
	names := []string{topology.MeasureStream, "KV_legion_tasks"}
	var stores []topology.Store
	for _, name := range names {
		stores = append(stores, rowNamed(t, name))
	}
	h := startHub(t)
	h.applied(t, stores)
	declared := streamset.Declared(streamset.Settings{Replicas: 3})
	for _, name := range names {
		want, ok := streamset.Find(declared, name)
		if !ok {
			t.Fatalf("#6707's declared set holds no stream %s", name)
		}
		info, err := h.admin.StreamInfo(name)
		if err != nil {
			t.Fatalf("read stream %s: %v", name, err)
		}
		if drift := streamset.Drift(want, streamset.Info{StreamInfo: *info}); len(drift) > 0 {
			t.Errorf("%s differs from #6707's declared stream: %+v", name, drift)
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Every key of each declared store's configuration, and of the durable's, as nats-server returns
// it after an apply, has a rule of Check's (StreamRules, ConsumerRules), and holds the value its
// rule gives: a declared key the row's value as the declared fields compare it, and a key no row
// declares the default, the value the server gives a create that omits it, since the rows omit
// those keys. Of the metadata, each key is the row's or the server's own ("_nats."). Every JSON
// key of nats-server's own stream and consumer configuration types has a rule too, so a
// nats-server upgrade that adds a key fails here until the key has one.
func TestEveryConfigKeyHasARule(t *testing.T) {
	t.Parallel()
	streamRules, consumerRules := reconcile.StreamRules(), reconcile.ConsumerRules()
	for _, table := range []struct {
		name  string
		typ   reflect.Type
		rules map[string]reconcile.Rule
	}{
		{"server.StreamConfig", reflect.TypeFor[server.StreamConfig](), streamRules},
		{"server.ConsumerConfig", reflect.TypeFor[server.ConsumerConfig](), consumerRules},
	} {
		for _, key := range configJSONKeys(t, table.typ) {
			if _, ok := table.rules[key]; !ok {
				t.Errorf("the key %s of nats-server's %s has no rule", key, table.name)
			}
		}
		for key, rule := range table.rules {
			if rule.Kind != reconcile.RuleDeclared && rule.Kind != reconcile.RuleServerDefault {
				t.Errorf("the rule of %s's key %s is of no kind (%d)", table.name, key, rule.Kind)
			}
		}
	}

	h := startHub(t)
	h.applied(t, topology.Declared())
	for _, store := range topology.Declared() {
		declared := streamAsCreated(store.Config())
		held := h.rawConfig(t, "$JS.API.STREAM.INFO."+store.Name())
		requireRules[nats.StreamConfig](t, describe(store.Name(), ""), held, streamRules, declared, declared.Metadata)
		for _, consumer := range store.Consumers {
			config := consumerAsCreated(consumer.Config)
			held := h.rawConfig(t, "$JS.API.CONSUMER.INFO."+store.Name()+"."+config.Durable)
			requireRules[nats.ConsumerConfig](t, describe(store.Name(), config.Durable), held, consumerRules, config, config.Metadata)
		}
	}
}

// configJSONKeys are the JSON keys encoding/json gives the fields of typ, a struct: each exported
// field's tag name, or its Go name where the tag names none, and none for a field tagged "-". It
// fails t on an embedded field, whose keys it does not read.
func configJSONKeys(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	var keys []string
	for field := range typ.Fields() {
		if field.Anonymous {
			t.Fatalf("%s embeds %s, whose keys this test does not read", typ, field.Type)
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
}

// rawConfig is the config object of the info answer on subject, as nats-server returns it, read
// through the topology's connection.
func (h *hub) rawConfig(t *testing.T, subject string) map[string]json.RawMessage {
	t.Helper()
	msg, err := h.api.RequestWithContext(testwait.Context(t), subject, nil)
	if err != nil {
		t.Fatalf("request %s: %v", subject, err)
	}
	var answer struct {
		Config map[string]json.RawMessage `json:"config"`
		Error  json.RawMessage            `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil || answer.Config == nil {
		t.Fatalf("the answer on %s is %s (%v), want a config", subject, msg.Data, err)
	}
	return answer.Config
}

// streamAsCreated is config, a row's stream configuration, with each field the row leaves at Go's
// zero value at the value nats-server v2.15.1 fills in on a create (checkStreamCfgLocked,
// server/stream.go:1915): one replica, -1 for an unset message, per-subject, byte or message-size
// limit, and a duplicate window of 2 minutes, or the age where that is shorter.
func streamAsCreated(config nats.StreamConfig) nats.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	for _, limit := range []*int64{&config.MaxMsgs, &config.MaxMsgsPerSubject, &config.MaxBytes} {
		if *limit <= 0 {
			*limit = -1
		}
	}
	if config.MaxMsgSize <= 0 {
		config.MaxMsgSize = -1
	}
	if config.Duplicates == 0 && config.Mirror == nil && len(config.Sources) == 0 {
		config.Duplicates = 2 * time.Minute
		if config.MaxAge > 0 && config.MaxAge < config.Duplicates {
			config.Duplicates = config.MaxAge
		}
	}
	return config
}

// consumerAsCreated is config, a row's consumer configuration, with each field the row leaves at
// Go's zero value at the value nats-server v2.15.1 fills in on a create (setConsumerConfigDefaults,
// server/consumer.go:611): the durable's name as its name, -1 for an unset redelivery limit, and an
// ack wait of 30 seconds and a limit of 1,000 deliveries not yet acknowledged for explicit
// acknowledgement. A replica count of 0 stays 0: the server keeps it and gives the consumer its
// stream's copies (ConsumerConfig.replicas, server/consumer.go:426).
func consumerAsCreated(config nats.ConsumerConfig) nats.ConsumerConfig {
	if config.Name == "" {
		config.Name = config.Durable
	}
	if config.MaxDeliver <= 0 {
		config.MaxDeliver = -1
	}
	if config.AckPolicy == nats.AckExplicitPolicy || config.AckPolicy == nats.AckAllPolicy {
		if config.AckWait == 0 {
			config.AckWait = 30 * time.Second
		}
		if config.MaxAckPending == 0 {
			config.MaxAckPending = 1000
		}
	}
	return config
}

// requireRules requires each key of held, the raw configuration of what on the hub, to have a rule
// of rules, and each key of held and of rules to hold the value its rule gives, absent counting as
// a value: for a declared key, the value declared, the row's configuration as created, holds, both
// read as nats.go's legacy type C; for a key of a server default, the default; and of the
// metadata, each key that declaredMetadata holds at its value, and every other key one that starts
// "_nats.", which the server sets itself. It names each key with its rule.
func requireRules[C any](t *testing.T, what string, held map[string]json.RawMessage, rules map[string]reconcile.Rule, declared C, declaredMetadata map[string]string) {
	t.Helper()
	heldLegacy := legacyObject[C](t, what, held)
	declaredLegacy := legacyObject[C](t, what, declared)
	keys := slices.Collect(maps.Keys(held))
	for key := range rules {
		if _, ok := held[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		rule, ok := rules[key]
		switch {
		case !ok:
			t.Errorf("%s holds the key %s at %s, which has no rule", what, key, held[key])
		case rule.Kind == reconcile.RuleDeclared && key == "metadata":
			var metadata map[string]string
			if held[key] != nil {
				if err := json.Unmarshal(held[key], &metadata); err != nil {
					t.Fatalf("decode the metadata of %s: %v", what, err)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(metadata)) {
				value, declared := declaredMetadata[name]
				switch {
				case declared && metadata[name] == value:
					t.Logf("%s: metadata.%s: declared, %q", what, name, value)
				case declared:
					t.Errorf("%s holds metadata.%s at %q, want the row's %q", what, name, metadata[name], value)
				case strings.HasPrefix(name, "_nats."):
					t.Logf("%s: metadata.%s: server-filled", what, name)
				default:
					t.Errorf("%s holds metadata.%s, which the row does not declare and the server does not set", what, name)
				}
			}
			for name := range declaredMetadata {
				if _, ok := metadata[name]; !ok {
					t.Errorf("%s lacks the declared metadata.%s", what, name)
				}
			}
		case rule.Kind == reconcile.RuleDeclared:
			if !sameJSONValue(heldLegacy[key], declaredLegacy[key]) {
				t.Errorf("%s holds the declared key %s at %s, want the row's %s", what, key, showJSON(heldLegacy[key]), showJSON(declaredLegacy[key]))
			}
			t.Logf("%s: %s: declared, %s", what, key, showJSON(declaredLegacy[key]))
		default:
			if !sameJSONValue(held[key], rule.Default) {
				t.Errorf("%s holds the key %s at %s, want its server default %s", what, key, showJSON(held[key]), showJSON(rule.Default))
			}
			t.Logf("%s: %s: server default, %s", what, key, showJSON(rule.Default))
		}
	}
}

// legacyObject is value, a raw configuration or a legacy one, read as nats.go's legacy type C and
// marshaled again: each key C holds with the JSON C gives it.
func legacyObject[C any](t *testing.T, what string, value any) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var legacy C
	if err := json.Unmarshal(data, &legacy); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	if data, err = json.Marshal(legacy); err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	return object
}

// sameJSONValue reports whether a and b, two JSON values or nil for an absent one, decode to the
// same value.
func sameJSONValue(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var va, vb any
	return json.Unmarshal(a, &va) == nil && json.Unmarshal(b, &vb) == nil && reflect.DeepEqual(va, vb)
}

// showJSON is value as a failure shows it, "absent" for nil.
func showJSON(value json.RawMessage) string {
	if value == nil {
		return "absent"
	}
	return string(value)
}

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Every key of each declared store's configuration, and of the durable's, as nats-server returns
// it after an apply, has a rule of Check's (StreamRules, ConsumerRules), and holds the value its
// rule gives: a declared key the row's value as the declared fields compare it, and a key no row
// declares the default, the value the server gives a create that omits it, since the rows omit
// those keys. Of the metadata, each key is the row's or the server's own ("_nats."). Every JSON
// key of nats-server's own stream and consumer configuration types has a rule too, so a
// nats-server upgrade that adds a key fails here until the key has one.
func TestEveryConfigKeyHasARule(t *testing.T) {
	t.Parallel()
	streamRules, consumerRules := reconcile.StreamRules(), reconcile.ConsumerRules()
	for _, table := range []struct {
		name  string
		typ   reflect.Type
		rules map[string]reconcile.Rule
	}{
		{"server.StreamConfig", reflect.TypeFor[server.StreamConfig](), streamRules},
		{"server.ConsumerConfig", reflect.TypeFor[server.ConsumerConfig](), consumerRules},
	} {
		for _, key := range configJSONKeys(t, table.typ) {
			if _, ok := table.rules[key]; !ok {
				t.Errorf("the key %s of nats-server's %s has no rule", key, table.name)
			}
		}
		for key, rule := range table.rules {
			if rule.Kind != reconcile.RuleDeclared && rule.Kind != reconcile.RuleServerDefault {
				t.Errorf("the rule of %s's key %s is of no kind (%d)", table.name, key, rule.Kind)
			}
		}
	}

	h := startHub(t)
	h.applied(t, topology.Declared())
	for _, store := range topology.Declared() {
		declared := streamAsCreated(store.Config())
		held := h.rawConfig(t, "$JS.API.STREAM.INFO."+store.Name())
		requireRules[nats.StreamConfig](t, describe(store.Name(), ""), held, streamRules, declared, declared.Metadata)
		for _, consumer := range store.Consumers {
			config := consumerAsCreated(consumer.Config, declared.Replicas)
			held := h.rawConfig(t, "$JS.API.CONSUMER.INFO."+store.Name()+"."+config.Durable)
			requireRules[nats.ConsumerConfig](t, describe(store.Name(), config.Durable), held, consumerRules, config, config.Metadata)
		}
	}
}

// configJSONKeys are the JSON keys encoding/json gives the fields of typ, a struct: each exported
// field's tag name, or its Go name where the tag names none, and none for a field tagged "-". It
// fails t on an embedded field, whose keys it does not read.
func configJSONKeys(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	var keys []string
	for field := range typ.Fields() {
		if field.Anonymous {
			t.Fatalf("%s embeds %s, whose keys this test does not read", typ, field.Type)
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
}

// rawConfig is the config object of the info answer on subject, as nats-server returns it, read
// through the topology's connection.
func (h *hub) rawConfig(t *testing.T, subject string) map[string]json.RawMessage {
	t.Helper()
	msg, err := h.api.RequestWithContext(testwait.Context(t), subject, nil)
	if err != nil {
		t.Fatalf("request %s: %v", subject, err)
	}
	var answer struct {
		Config map[string]json.RawMessage `json:"config"`
		Error  json.RawMessage            `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil || answer.Config == nil {
		t.Fatalf("the answer on %s is %s (%v), want a config", subject, msg.Data, err)
	}
	return answer.Config
}

// streamAsCreated is config, a row's stream configuration, with each field the row leaves at Go's
// zero value at the value nats-server v2.15.1 fills in on a create (checkStreamCfgLocked,
// server/stream.go:1915): one replica, -1 for an unset message, per-subject, byte or message-size
// limit, and a duplicate window of 2 minutes, or the age where that is shorter.
func streamAsCreated(config nats.StreamConfig) nats.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	for _, limit := range []*int64{&config.MaxMsgs, &config.MaxMsgsPerSubject, &config.MaxBytes} {
		if *limit <= 0 {
			*limit = -1
		}
	}
	if config.MaxMsgSize <= 0 {
		config.MaxMsgSize = -1
	}
	if config.Duplicates == 0 && config.Mirror == nil && len(config.Sources) == 0 {
		config.Duplicates = 2 * time.Minute
		if config.MaxAge > 0 && config.MaxAge < config.Duplicates {
			config.Duplicates = config.MaxAge
		}
	}
	return config
}

// consumerAsCreated is config, a row's consumer configuration, on a stream of streamReplicas
// copies, with each field the row leaves at Go's zero value at the value nats-server v2.15.1
// fills in on a create (setConsumerConfigDefaults, server/consumer.go:611): the durable's name as
// its name, -1 for an unset redelivery limit, an ack wait of 30 seconds for explicit
// acknowledgement, and the stream's replicas.
func consumerAsCreated(config nats.ConsumerConfig, streamReplicas int) nats.ConsumerConfig {
	if config.Name == "" {
		config.Name = config.Durable
	}
	if config.MaxDeliver <= 0 {
		config.MaxDeliver = -1
	}
	if config.AckWait == 0 && (config.AckPolicy == nats.AckExplicitPolicy || config.AckPolicy == nats.AckAllPolicy) {
		config.AckWait = 30 * time.Second
	}
	if config.Replicas == 0 {
		config.Replicas = streamReplicas
	}
	return config
}

// requireRules requires each key of held, the raw configuration of what on the hub, to have a rule
// of rules, and each key of held and of rules to hold the value its rule gives, absent counting as
// a value: for a declared key, the value declared, the row's configuration as created, holds, both
// read as nats.go's legacy type C; for a key of a server default, the default; and of the
// metadata, each key that declaredMetadata holds at its value, and every other key one that starts
// "_nats.", which the server sets itself. It names each key with its rule.
func requireRules[C any](t *testing.T, what string, held map[string]json.RawMessage, rules map[string]reconcile.Rule, declared C, declaredMetadata map[string]string) {
	t.Helper()
	heldLegacy := legacyObject[C](t, what, held)
	declaredLegacy := legacyObject[C](t, what, declared)
	keys := slices.Collect(maps.Keys(held))
	for key := range rules {
		if _, ok := held[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		rule, ok := rules[key]
		switch {
		case !ok:
			t.Errorf("%s holds the key %s at %s, which has no rule", what, key, held[key])
		case rule.Kind == reconcile.RuleDeclared && key == "metadata":
			var metadata map[string]string
			if held[key] != nil {
				if err := json.Unmarshal(held[key], &metadata); err != nil {
					t.Fatalf("decode the metadata of %s: %v", what, err)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(metadata)) {
				value, declared := declaredMetadata[name]
				switch {
				case declared && metadata[name] == value:
					t.Logf("%s: metadata.%s: declared, %q", what, name, value)
				case declared:
					t.Errorf("%s holds metadata.%s at %q, want the row's %q", what, name, metadata[name], value)
				case strings.HasPrefix(name, "_nats."):
					t.Logf("%s: metadata.%s: server-filled", what, name)
				default:
					t.Errorf("%s holds metadata.%s, which the row does not declare and the server does not set", what, name)
				}
			}
			for name := range declaredMetadata {
				if _, ok := metadata[name]; !ok {
					t.Errorf("%s lacks the declared metadata.%s", what, name)
				}
			}
		case rule.Kind == reconcile.RuleDeclared:
			if !sameJSONValue(heldLegacy[key], declaredLegacy[key]) {
				t.Errorf("%s holds the declared key %s at %s, want the row's %s", what, key, showJSON(heldLegacy[key]), showJSON(declaredLegacy[key]))
			}
			t.Logf("%s: %s: declared, %s", what, key, showJSON(declaredLegacy[key]))
		default:
			if !sameJSONValue(held[key], rule.Default) {
				t.Errorf("%s holds the key %s at %s, want its server default %s", what, key, showJSON(held[key]), showJSON(rule.Default))
			}
			t.Logf("%s: %s: server default, %s", what, key, showJSON(rule.Default))
		}
	}
}

// legacyObject is value, a raw configuration or a legacy one, read as nats.go's legacy type C and
// marshaled again: each key C holds with the JSON C gives it.
func legacyObject[C any](t *testing.T, what string, value any) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var legacy C
	if err := json.Unmarshal(data, &legacy); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	if data, err = json.Marshal(legacy); err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	return object
}

// sameJSONValue reports whether a and b, two JSON values or nil for an absent one, decode to the
// same value.
func sameJSONValue(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var va, vb any
	return json.Unmarshal(a, &va) == nil && json.Unmarshal(b, &vb) == nil && reflect.DeepEqual(va, vb)
}

// showJSON is value as a failure shows it, "absent" for nil.
func showJSON(value json.RawMessage) string {
	if value == nil {
		return "absent"
	}
	return string(value)
}

=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
		{"discard", updated(measure, func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }), measure, "", "discard", true},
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
		{"allow msg ttl, a bucket made before its row declared it", remade("KV_"+topology.SessionConsumersBucket, func(c *nats.StreamConfig) { c.AllowMsgTTL = false }), "KV_" + topology.SessionConsumersBucket, "", "allow_msg_ttl", true},
		{"metadata envoy.topology.version", updated(revisions, func(c *nats.StreamConfig) { c.Metadata["envoy.topology.version"] = "0" }), revisions, "", "metadata.envoy.topology.version", true},
		{"metadata envoy.topology.inputs", updated(revisions, func(c *nats.StreamConfig) { c.Metadata["envoy.topology.inputs"] = "sha256:00" }), revisions, "", "metadata.envoy.topology.inputs", true},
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
			// The stream's leader answered the delete once it applied the removal. Check's read of
			// the stream is its own, which the test cannot send again, and only the meta leader
			// answers it as not found, once it has applied the removal too.
			h.cluster.AwaitMetaApplied(t)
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
		i := rowIndex(t, stores, revisions)
		stores[i] = withStream(stores[i], func(c *nats.StreamConfig) { c.Retention = nats.LimitsPolicy })
		runCheckRow(t, checkRow{"consumer replicas", durableUpdated(func(c *nats.ConsumerConfig) { c.Replicas = 1 }), revisions, durable, "num_replicas", true}, stores)
	})
	t.Run("an undeclared metadata key whose name holds a newline", func(t *testing.T) {
		t.Parallel()
		got := runCheckRow(t, checkRow{"an undeclared metadata key whose name holds a newline", updated(revisions, func(c *nats.StreamConfig) { c.Metadata[forgedMetadataKey] = "set" }), revisions, "", "metadata." + forgedMetadataKey, true}, topology.Declared())
		if line := got.String(); strings.Contains(line, "\n") || !strings.Contains(line, forgedMetadataField) {
			t.Fatalf("Check printed %q, want one line that names the key as %s", line, forgedMetadataField)
		}
	})
	for _, row := range []checkRow{
		{"a declared consumer metadata key at another value", durableUpdated(func(c *nats.ConsumerConfig) { c.Metadata[durableMetadataKey] = "other" }), revisions, durable, "metadata." + durableMetadataKey, true},
		{"a declared consumer metadata key lacked", durableUpdated(func(c *nats.ConsumerConfig) { delete(c.Metadata, durableMetadataKey) }), revisions, durable, "metadata." + durableMetadataKey, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stores := topology.Declared()
			i := rowIndex(t, stores, revisions)
			stores[i] = withDurableMetadata(stores[i])
			runCheckRow(t, row, stores)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*nats.ConsumerConfig)
		fields []string
	}{
		{"durable name", func(c *nats.ConsumerConfig) {
			c.Durable, c.Name, c.InactiveThreshold = "", durable, time.Hour
		}, []string{"durable_name", "inactive_threshold"}},
		{"deliver subject", func(c *nats.ConsumerConfig) {
			c.DeliverSubject, c.MaxWaiting, c.MaxRequestBatch, c.MaxRequestExpires = "envoy-test.deliver", 0, 0, 0
		}, []string{"deliver_subject", "max_waiting"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.applied(t, topology.Declared())
			durableRemade(row.change)(t, h)
			watch := h.watchWrites(t)
			differences := h.check(t, topology.Declared())
			watch.requireNone(t, "Check")
			want := make([]changeKey, len(row.fields))
			for i, field := range row.fields {
				want[i] = changeKey{revisions, durable, field}
			}
			if got := differenceKeys(differences); !slices.Equal(got, want) {
				t.Fatalf("Check returned %v, want differences of exactly %v", differences, want)
			}
		})
	}
}

// runCheckRow applies stores to a hub of its own, makes row's change, and requires Check of stores
// to name row's difference alone and send no write.
func runCheckRow(t *testing.T, row checkRow, stores []topology.Store) reconcile.Difference {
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
		return reconcile.Difference{}
	}
	if len(differences) != 1 {
		t.Fatalf("Check returned %d differences %v, want exactly one, %s of %s", len(differences), differences, row.field, describe(row.stream, row.consumer))
	}
	got := differences[0]
	if got.Stream != row.stream || got.Consumer != row.consumer || got.Field != row.field {
		t.Fatalf("Check returned %v, naming field %q of %s, want field %q of %s", got, got.Field, describe(got.Stream, got.Consumer), row.field, describe(row.stream, row.consumer))
	}
	return got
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
	mirror := rowNamed(t, topology.MeasureStream).Config()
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
			if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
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

// Apply never lowers a message limit, a per-subject message limit, an age or a replica count: it
// returns an error naming the store, the field and both values, sends no update, and the deployed
// value stays. The control rows make each store with the field below the row's value, and Apply
// raises it and returns the change. A byte limit Apply sets wherever the stored bytes fit under
// it (TestApplyRefusesALimitBelowTheStoredBytes).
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
		{"per-message TTL turned off", tasks, func(c *nats.StreamConfig) { c.AllowMsgTTL = true }, "allow_msg_ttl", "true", "false", true,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.AllowMsgTTL) }},
		{"control: per-message TTL turned on", func(t *testing.T) topology.Store { return rowNamed(t, "KV_"+topology.SessionConsumersBucket) },
			func(c *nats.StreamConfig) { c.AllowMsgTTL = false }, "allow_msg_ttl", "false", "true", false,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.AllowMsgTTL) }},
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
				want := []reconcile.Change{{Stream: deployed.Name, Field: row.field, From: row.deployed, To: row.declared}}
				if !slices.Equal(changes, want) {
					t.Fatalf("apply returned %v, want %v", changes, want)
				}
				if got := row.held(after); got != row.declared {
					t.Fatalf("after the apply %s is %s, want it raised to %s", row.field, got, row.declared)
				}
				return
			}
			watch.requireNone(t, "an apply that would lower "+row.field)
			var refusal *reconcile.Refusal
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

// A stream Apply leaves partly as the hub holds it keeps the topology stamps of the inputs it was
// last applied for: the listener state bucket at an age above the row's and with an older version
// and inputs digest is refused its age and keeps both stamps, so its stamps read as stale rather
// than as the inputs this apply could not carry out. The control is the same bucket at the row's
// age, whose stamps Apply moves to the row's.
func TestApplyKeepsTheStampsOfAStreamItRefusesToChange(t *testing.T) {
	t.Parallel()
	older := map[string]string{topology.VersionMetadataKey: "1", topology.InputsMetadataKey: "sha256:older-inputs"}
	for _, row := range []struct {
		name    string
		age     time.Duration
		refused bool
	}{
		{"an age above the row's", 30 * time.Minute, true},
		{"control: the row's age", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			store := rowNamed(t, "KV_envoy_listener")
			declared := store.Config()
			deployed := declared
			if row.age > 0 {
				deployed.MaxAge = row.age
			}
			deployed.Metadata = maps.Clone(declared.Metadata)
			maps.Copy(deployed.Metadata, older)
			h.cluster.CreateStream(t, deployed)
			h.cluster.AwaitStream(t, deployed.Name, strings.TrimSuffix(deployed.Subjects[0], ">")+"a")

			_, err := h.apply(t, []topology.Store{store})
			after := h.stream(t, deployed.Name)
			want := older
			if !row.refused {
				if err != nil {
					t.Fatalf("apply: %v", err)
				}
				want = map[string]string{topology.VersionMetadataKey: declared.Metadata[topology.VersionMetadataKey], topology.InputsMetadataKey: declared.Metadata[topology.InputsMetadataKey]}
			} else if !strings.Contains(fmt.Sprint(err), "max_age") {
				t.Fatalf("apply returned %v, want the refusal of max_age", err)
			}
			for key, value := range want {
				if got := after.Metadata[key]; got != value {
					t.Fatalf("after the apply %s's metadata %s is %q, want %q", deployed.Name, key, got, value)
				}
			}
		})
	}
}

// changeKey is what TestApplyUpdatesTowardTheDeclaredValues compares of a change: what it changed.
type changeKey struct{ stream, consumer, field string }

func changeKeys(changes []reconcile.Change) []changeKey {
	keys := make([]changeKey, len(changes))
	for i, change := range changes {
		keys[i] = changeKey{change.Stream, change.Consumer, change.Field}
	}
	return keys
}

func differenceKeys(differences []reconcile.Difference) []changeKey {
	keys := make([]changeKey, len(differences))
	for i, difference := range differences {
		keys[i] = changeKey{difference.Stream, difference.Consumer, difference.Field}
	}
	return keys
}

// Apply moves each state the admin makes toward the row's declared values: it makes a missing
// durable alone, updates an existing durable in fresh mode, raises a byte limit, removes a planted
// source, republish or mirror, the last in place with every message the mirror copied, and restores
// the declared subjects, returning one change for each field it set; Check then returns nothing.
func TestApplyUpdatesTowardTheDeclaredValues(t *testing.T) {
	t.Parallel()
	const measure = topology.MeasureStream
	for _, row := range []struct {
		name  string
		store func(t *testing.T) topology.Store
		names reconcile.ConsumerNames
		// make makes the state the apply starts from; it returns how many messages the stream
		// holds, which the apply must keep.
		make func(t *testing.T, h *hub) uint64
		want []changeKey
	}{
		{"a stream whose durable is missing", revisionsRow, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, revisionsRow(t).Config())
			return 0
		}, []changeKey{{topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, ""}}},
		{"a byte limit below and a planted source", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, rowNamed(t, "KV_legion_tasks").Config())
			made := rowNamed(t, measure).Config()
			made.MaxBytes = 512 << 10
			made.Duplicates = 2 * time.Minute
			made.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "max_bytes"}, {measure, "", "sources"}}},
		{"a planted republish", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "republish"}}},
		{"a mirror", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			h.measureMirror(t, 3)
			return 3
		}, []changeKey{{measure, "", "subjects"}, {measure, "", "duplicate_window"}, {measure, "", "mirror"}}},
		{"other subjects", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.Subjects = []string{"envoy-measure-other.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "subjects"}}},
		{"an existing durable in fresh mode", revisionsRow, reconcile.FreshNames, func(t *testing.T, h *hub) uint64 {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
			return 0
		}, []changeKey{{topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, "ack_wait"}}},
		{"a durable's declared metadata key at another value", func(t *testing.T) topology.Store { return withDurableMetadata(revisionsRow(t)) }, reconcile.FixedNames, func(t *testing.T, h *hub) uint64 {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.Metadata = map[string]string{durableMetadataKey: "other"} })
			return 0
		}, []changeKey{{topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, "metadata." + durableMetadataKey}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			store := row.store(t)
			stored := row.make(t, h)
			var created time.Time
			if row.names == reconcile.FreshNames {
				before, err := h.admin.ConsumerInfo(store.Name(), store.Consumers[0].Config.Durable)
				if err != nil {
					t.Fatalf("read the durable before Apply: %v", err)
				}
				created = before.Created
			}
			changes, err := h.applyIn(t, []topology.Store{store}, row.names)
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
			if !created.IsZero() {
				after, err := h.admin.ConsumerInfo(store.Name(), store.Consumers[0].Config.Durable)
				if err != nil {
					t.Fatalf("read the durable after Apply: %v", err)
				}
				if !after.Created.Equal(created) {
					t.Fatalf("Apply recreated the durable: created at %s before, %s afterwards", created, after.Created)
				}
			}
			if differences, owed := h.checkIn(t, []topology.Store{store}, row.names); len(differences) > 0 || len(owed) > 0 {
				t.Fatalf("after the apply Check returned differences %v and owed %v, want neither", differences, owed)
			}
		})
	}
}

// modernAdmin is the admin's jetstream client, on a connection of its own to the cluster: nats.go's
// legacy configuration types have no field for a consumer's priority policy or a stream's atomic
// and batched publish, which this client sets and reads.
func (h *hub) modernAdmin(t *testing.T) jetstream.JetStream {
	t.Helper()
	conn := testnats.Connect(t, h.cluster.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the admin's jetstream client: %v", err)
	}
	return js
}

// modernStreamSendWait bounds one send of modernStreamMade's create, as testnats bounds one send
// of a stream's create through a legacy JetStream context.
const modernStreamSendWait = 10 * time.Second

// modernStreamMade has admin make config, sending the create until the cluster answers it
// (testnats.SendCreate), as testnats.Cluster.CreateStream does for a legacy configuration, and
// waits until every member answers for the stream.
func (h *hub) modernStreamMade(t *testing.T, admin jetstream.JetStream, config jetstream.StreamConfig) {
	t.Helper()
	parent := testwait.Context(t)
	err := testnats.SendCreate(t, admin.Conn(), "create stream "+config.Name, modernStreamSendWait, []string{"$JS.API.STREAM.CREATE." + config.Name}, func() error {
		ctx, cancel := context.WithTimeout(parent, modernStreamSendWait)
		defer cancel()
		_, err := admin.CreateStream(ctx, config)
		return err
	})
	if err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
	h.cluster.AwaitStream(t, config.Name, strings.TrimSuffix(config.Subjects[0], ">")+"settled")
}

// modernConfig is legacy, the legacy configuration of the stream or consumer name, as the jetstream
// client's type M holds it: both types speak the server's wire names.
func modernConfig[M any](t *testing.T, name string, legacy any) M {
	t.Helper()
	var modern M
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal %s's configuration: %v", name, err)
	}
	if err := json.Unmarshal(data, &modern); err != nil {
		t.Fatalf("decode %s's configuration as the jetstream client's: %v", name, err)
	}
	return modern
}

// An update resets undeclared modern settings while it updates the declared ack wait or byte limit.
func TestApplyResetsUndeclaredSettingsWhileUpdatingDeclaredFields(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		measure   = topology.MeasureStream
	)
	t.Run("a durable with a pinned-client priority policy", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		admin := h.modernAdmin(t)
		row := revisionsRow(t)
		h.cluster.CreateStream(t, row.Config())
		made := modernConfig[jetstream.ConsumerConfig](t, durable, row.Consumers[0].Config)
		made.AckWait = time.Minute
		made.PriorityPolicy, made.PriorityGroups, made.PinnedTTL = jetstream.PriorityPolicyPinned, []string{"dispatch"}, 3*time.Minute
		if _, err := admin.CreateConsumer(testwait.Context(t), revisions, made); err != nil {
			t.Fatalf("make consumer %s on %s: %v", durable, revisions, err)
		}
		h.settle(t, []topology.Store{row})
		read := func(when string, reset bool) jetstream.ConsumerConfig {
			t.Helper()
			consumer, err := admin.Consumer(testwait.Context(t), revisions, durable)
			if err != nil {
				t.Fatalf("read the durable %s: %v", when, err)
			}
			c := consumer.CachedInfo().Config
			want := made
			if reset {
				want.PriorityPolicy, want.PriorityGroups, want.PinnedTTL = 0, nil, 0
			}
			if c.PriorityPolicy != want.PriorityPolicy || !slices.Equal(c.PriorityGroups, want.PriorityGroups) || c.PinnedTTL != want.PinnedTTL {
				t.Fatalf("%s the durable holds priority policy %d, groups %v and pinned TTL %s, want %d, %v and %s",
					when, c.PriorityPolicy, c.PriorityGroups, c.PinnedTTL, want.PriorityPolicy, want.PriorityGroups, want.PinnedTTL)
			}
			return c
		}
		read("before the apply", false)

		changes, err := h.apply(t, []topology.Store{row})
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		want := []changeKey{
			{revisions, durable, "ack_wait"},
			{revisions, durable, "priority_groups"},
			{revisions, durable, "priority_policy"},
			{revisions, durable, "priority_timeout"},
		}
		if !slices.Equal(changeKeys(changes), want) || changes[0].From != "1m0s" || changes[0].To != "2m0s" {
			t.Fatalf("apply returned %v, want changes of %v and the declared ack wait", changes, want)
		}
		if after := read("after the apply", true); after.AckWait != 2*time.Minute {
			t.Fatalf("after the apply the durable's ack wait is %s, want the row's 2m0s", after.AckWait)
		}
	})
	t.Run("a stream with atomic and batched publish", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		admin := h.modernAdmin(t)
		row := rowNamed(t, measure)
		made := modernConfig[jetstream.StreamConfig](t, measure, row.Config())
		made.MaxBytes = 512 << 10
		made.AllowAtomicPublish, made.AllowBatchPublish = true, true
		h.modernStreamMade(t, admin, made)
		read := func(when string, want bool) jetstream.StreamConfig {
			t.Helper()
			stream, err := admin.Stream(testwait.Context(t), measure)
			if err != nil {
				t.Fatalf("read stream %s %s: %v", measure, when, err)
			}
			c := stream.CachedInfo().Config
			if c.AllowAtomicPublish != want || c.AllowBatchPublish != want {
				t.Fatalf("%s %s allows atomic publish %t and batched publish %t, want both %t", when, measure, c.AllowAtomicPublish, c.AllowBatchPublish, want)
			}
			return c
		}
		read("before the apply", true)

		changes, err := h.apply(t, []topology.Store{row})
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		want := []reconcile.Change{
			{Stream: measure, Field: "max_bytes", From: "524288", To: "1048576"},
			{Stream: measure, Field: "allow_atomic", From: "true", To: "absent"},
			{Stream: measure, Field: "allow_batched", From: "true", To: "absent"},
		}
		if !slices.Equal(changes, want) {
			t.Fatalf("apply returned %v, want exactly %v", changes, want)
		}
		if after := read("after the apply", false); after.MaxBytes != 1<<20 {
			t.Fatalf("after the apply %s's byte limit is %d, want the row's 1048576", measure, after.MaxBytes)
		}
	})
}

// A row that declares atomic batch publishes (topology.Store.AllowAtomic), a test's copy of
// ENVOY_MEASURE's row and no row of the table, is made with allow_atomic, which its create carries
// beside the configuration nats.go's StreamConfig cannot hold, and Check then names nothing; Apply
// raises its byte limit, after the admin halved it, and keeps the flag. On its stream made without
// the flag, Check names allow_atomic and Apply sets it, never back to absent. The control is the
// row without the flag, whose apply sets allow_atomic back to absent
// (TestApplyResetsUndeclaredSettingsWhileUpdatingDeclaredFields).
func TestApplyMakesAndKeepsADeclaredAllowAtomic(t *testing.T) {
	t.Parallel()
	const measure = topology.MeasureStream
	row := rowNamed(t, measure)
	row.AllowAtomic = true
	stores := []topology.Store{row}
	read := func(t *testing.T, admin jetstream.JetStream, when string) jetstream.StreamConfig {
		t.Helper()
		stream, err := admin.Stream(testwait.Context(t), measure)
		if err != nil {
			t.Fatalf("read stream %s %s: %v", measure, when, err)
		}
		c := stream.CachedInfo().Config
		if !c.AllowAtomicPublish {
			t.Fatalf("%s %s allows no atomic publish, which its row declares", when, measure)
		}
		return c
	}
	t.Run("made by the apply", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		admin := h.modernAdmin(t)
		h.applied(t, stores)
		halved := read(t, admin, "after the make")
		if differences := h.check(t, stores); len(differences) > 0 {
			t.Fatalf("after the make Check returned %v, want nothing", differences)
		}
		halved.MaxBytes /= 2
		if _, err := admin.UpdateStream(testwait.Context(t), halved); err != nil {
			t.Fatalf("halve %s's byte limit: %v", measure, err)
		}
		read(t, admin, "after the admin's halving")
		changes, err := h.apply(t, stores)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		want := []reconcile.Change{{Stream: measure, Field: "max_bytes", From: "524288", To: "1048576"}}
		if !slices.Equal(changes, want) {
			t.Fatalf("apply returned %v, want exactly %v", changes, want)
		}
		if after := read(t, admin, "after the raise"); after.MaxBytes != 1<<20 {
			t.Fatalf("after the raise %s's byte limit is %d, want the row's 1048576", measure, after.MaxBytes)
		}
	})
	t.Run("made without it by the admin", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.cluster.CreateStream(t, row.Config())
		h.settle(t, stores)
		want := []changeKey{{measure, "", "allow_atomic"}}
		if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), want) {
			t.Fatalf("Check returned %v, want differences of exactly %v", differences, want)
		}
		changes, err := h.apply(t, stores)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		if set := []reconcile.Change{{Stream: measure, Field: "allow_atomic", From: "absent", To: "true"}}; !slices.Equal(changes, set) {
			t.Fatalf("apply returned %v, want exactly %v", changes, set)
		}
		read(t, h.modernAdmin(t), "after the apply")
		if differences := h.check(t, stores); len(differences) > 0 {
			t.Fatalf("after the apply Check returned %v, want nothing", differences)
		}
	})
}

// A durable the hub holds as a push consumer, which the jetstream client reads apart from a pull
// consumer, differs from its row in its deliver subject, a difference Apply refuses, and Apply
// still sets each field it may set: it updates the ack wait in place and keeps the deliver subject.
func TestApplyRefusesThePushDurablesDeliverSubject(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		deliver   = "envoy-test.deliver"
	)
	h := startHub(t)
	h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait, c.DeliverSubject = time.Minute, deliver })
	changes, err := h.apply(t, []topology.Store{revisionsRow(t)})
	var refusal *reconcile.Refusal
	if !errors.As(err, &refusal) || refusal.Stream != revisions || refusal.Consumer != durable || refusal.Field != "deliver_subject" {
		t.Fatalf("apply returned the error %v, want a refusal of the deliver_subject of %s", err, describe(revisions, durable))
	}
	want := []reconcile.Change{{Stream: revisions, Consumer: durable, Field: "ack_wait", From: "1m0s", To: "2m0s"}}
	if !slices.Equal(changes, want) {
		t.Fatalf("apply returned %v, want exactly %v", changes, want)
	}
	if after := h.consumer(t, revisions, durable); after.DeliverSubject != deliver || after.AckWait != 2*time.Minute {
		t.Fatalf("after the apply the durable delivers to %q with ack wait %s, want %q kept and the row's 2m0s", after.DeliverSubject, after.AckWait, deliver)
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// withoutFreshlyNamed is stores with no declared consumer their creators name afresh in the fresh
// consumer-name mode, for a wait (settle) on what an apply in that mode made, which holds none of
// them.
func withoutFreshlyNamed(stores []topology.Store) []topology.Store {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// withoutConsumers is stores with no declared consumer, for a wait (settle) on what an apply in the
// fresh consumer-name mode made, which holds no consumer.
func withoutConsumers(stores []topology.Store) []topology.Store {
=======
// withoutDispatchsDurable is stores with no durable of Dispatch's, for a wait (settle) on what an
// apply in the fresh consumer-name mode made, which holds every other declared consumer.
func withoutDispatchsDurable(stores []topology.Store) []topology.Store {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	bare := slices.Clone(stores)
	for i := range bare {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		bare[i].Consumers = slices.DeleteFunc(slices.Clone(bare[i].Consumers), func(c topology.Consumer) bool { return c.FreshlyNamed })
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		bare[i].Consumers = nil
=======
		bare[i].Consumers = slices.DeleteFunc(slices.Clone(bare[i].Consumers), func(consumer topology.Consumer) bool {
			return bare[i].Name() == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable
		})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	return bare
}

// consumersOn is the admin's list of the consumers on stream. It waits for the stream info's count
// to agree: a clustered delete can answer before the stream leader removes its consumer, and a
// list the server never answered must not read as an empty one while the stream still holds one.
func (h *hub) consumersOn(t *testing.T, stream string) []string {
	t.Helper()
	var names []string
	for name := range h.admin.ConsumerNames(stream, nats.Context(testwait.Context(t))) {
		names = append(names, name)
	}
	testwait.Until(t, fmt.Sprintf("stream %s's consumer count to agree with its consumer list %v", stream, names), func() (int, bool) {
		info, err := h.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read stream %s: %v", stream, err)
		}
		return info.State.Consumers, info.State.Consumers == len(names)
	})
	return names
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The fresh-mode apply omits only Dispatch's durable; Check owes it to Dispatch.
// A missing fixed-name durable is a difference, not owed.
func TestApplyMakesNoFreshlyNamedDurableInTheFreshMode(t *testing.T) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// In the fresh consumer-name mode Dispatch makes its durable under a fresh name, so the apply on an
// empty hub makes the four stores and no consumer, and returns exactly the four; Check then owes
// the durable to Dispatch on one line and counts no difference.
func TestApplyMakesNoDurableInTheFreshMode(t *testing.T) {
=======
// In the fresh consumer-name mode Dispatch makes its durable under a fresh name, so the apply on an
// empty hub makes every store and every declared consumer but Dispatch's durable, intake's
// durables among them, and returns exactly those; Check then owes the durable to Dispatch on one
// line and counts no difference.
func TestApplyMakesNoDurableInTheFreshMode(t *testing.T) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	t.Parallel()
	h := startHub(t)
	changes, err := h.applyIn(t, topology.Declared(), reconcile.FreshNames)
	if err != nil {
		t.Fatalf("the fresh-mode apply: %v", err)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	want := []reconcile.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
		{Stream: "ENVOY_CI_EVENTS"},
		{Stream: "ENVOY_CI_EVENTS", Consumer: "clickhouse-ci"},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	want := []reconcile.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
=======
	if want := madeOnEmptyHub(topology.Declared(), reconcile.FreshNames); !slices.Equal(changes, want) {
		t.Fatalf("the fresh-mode apply returned %v, want exactly %v", changes, want)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if !slices.Equal(changes, want) {
		t.Fatalf("the fresh-mode apply returned %v, want %v", changes, want)
	}
	h.settle(t, withoutFreshlyNamed(topology.Declared()))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	if !slices.Equal(changes, want) {
		t.Fatalf("the fresh-mode apply returned %v, want exactly the four stores %v", changes, want)
	}
	h.settle(t, withoutConsumers(topology.Declared()))
=======
	h.settle(t, withoutDispatchsDurable(topology.Declared()))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if consumers := h.consumersOn(t, topology.CIRevisionsStream); len(consumers) > 0 {
		t.Fatalf("after the fresh-mode apply %s holds the consumers %v, want none", topology.CIRevisionsStream, consumers)
	}

	watch := h.watchWrites(t)
	changes, err = h.applyIn(t, topology.Declared(), reconcile.FreshNames)
	if err != nil || len(changes) > 0 {
		t.Fatalf("a second fresh-mode apply returned changes %v and error %v, want neither", changes, err)
	}
	watch.requireNone(t, "a fresh-mode apply with Dispatch's durable missing")

	differences, owed := h.checkIn(t, topology.Declared(), reconcile.FreshNames)
	if len(differences) > 0 {
		t.Fatalf("Check in the fresh mode returned the differences %v, want none", differences)
	}
	wantOwed := []reconcile.Owed{{Stream: "ENVOY_CI_REVISIONS", Consumer: "dispatch-ci-revisions"}}
	if !slices.Equal(owed, wantOwed) {
		t.Fatalf("Check in the fresh mode owed %v, want exactly %v", owed, wantOwed)
	}
	if line, want := owed[0].String(), "consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch"; line != want {
		t.Fatalf("the owed line reads %q, want %q", line, want)
	}

	if err := h.admin.DeleteConsumer(topology.CIEventsStream, topology.ClickHouseCIDurable, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete %s: %v", topology.ClickHouseCIDurable, err)
	}
	h.cluster.AwaitMetaApplied(t)
	differences, owed = h.checkIn(t, topology.Declared(), reconcile.FreshNames)
	if wantMissing := []reconcile.Difference{{Stream: "ENVOY_CI_EVENTS", Consumer: "clickhouse-ci"}}; !slices.Equal(differences, wantMissing) || !slices.Equal(owed, wantOwed) {
		t.Fatalf("Check in the fresh mode without ClickHouse's durable returned the differences %v and owed %v, want exactly %v and %v", differences, owed, wantMissing, wantOwed)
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// In the fresh consumer-name mode Check compares an existing fixed-name durable as in the fixed
// mode, every key of it. Apply reconciles a differing ack wait, a lower limit of deliveries not yet
// acknowledged than the row's, which it raises, and each setting no row declares in place, moving
// each back to the row's value or the server's default and keeping the consumer's creation time and
// every other setting, and Check then reports neither a difference nor an owed consumer.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// In the fresh consumer-name mode Check compares an existing fixed-name durable as in the fixed
// mode, every key of it. Apply reconciles a differing ack wait and each setting no row declares in
// place, moving each back to the server's default and keeping the consumer's creation time and
// every other setting, and Check then reports neither a difference nor an owed consumer.
=======
// Fresh mode reconciles permitted keys in place, preserving unknown metadata and creation time.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestTheFreshModeChecksAnExistingFixedNameDurable(t *testing.T) {
	t.Parallel()
	t.Run("the row's settings", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.durableMade(t, func(*nats.ConsumerConfig) {})
		watch := h.watchWrites(t)
		differences, owed := h.checkIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		watch.requireNone(t, "Check in the fresh mode")
		if len(differences) > 0 || len(owed) > 0 {
			t.Fatalf("Check in the fresh mode returned the differences %v and owed %v, want neither", differences, owed)
		}
	})
	t.Run("an ack wait of 1 minute, a lower limit of unacknowledged deliveries and settings no row declares", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.durableMade(t, func(c *nats.ConsumerConfig) {
			c.AckWait = time.Minute
			c.Description = "moved back through an in-place update"
			c.MaxAckPending = 23
			c.MaxRequestBatch, c.MaxRequestMaxBytes = 31, 4096
			c.MaxRequestExpires = time.Minute
			c.HeadersOnly = true
			c.Metadata = map[string]string{"topology-test": "moved back"}
		})
		watch := h.watchWrites(t)
		differences, owed := h.checkIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		watch.requireNone(t, "Check in the fresh mode")
		if len(owed) > 0 {
			t.Fatalf("Check in the fresh mode owed %v, want nothing owed for a durable the hub holds", owed)
		}
		ackWait := reconcile.Difference{
			Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable,
			Field: "ack_wait", Declared: "2m0s", Deployed: "1m0s",
		}
		var want []changeKey
		for _, field := range []string{"ack_wait", "max_ack_pending", "description", "headers_only", "max_batch", "max_bytes", "max_expires", "metadata.topology-test"} {
			want = append(want, changeKey{topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, field})
		}
		if !slices.Equal(differenceKeys(differences), want) || differences[0] != ackWait {
			t.Fatalf("Check returned %v, want %v, first %v", differences, want, ackWait)
		}

		before, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
		if err != nil {
			t.Fatalf("read the durable before Apply: %v", err)
		}
		changes, err := h.applyIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		metadataDifference := reconcile.Difference{
			Stream: ackWait.Stream, Consumer: ackWait.Consumer, Field: "metadata.topology-test",
			Declared: "absent", Deployed: strconv.Quote("moved back"),
		}
		var refusal *reconcile.Refusal
		if !errors.As(err, &refusal) || refusal.Difference != metadataDifference {
			t.Fatalf("Apply in the fresh mode returned %v, want a refusal of %v", err, metadataDifference)
		}
		wantChange := reconcile.Change{
			Stream: ackWait.Stream, Consumer: ackWait.Consumer, Field: ackWait.Field,
			From: ackWait.Deployed, To: ackWait.Declared,
		}
		wantChanges := want[:len(want)-1]
		if !slices.Equal(changeKeys(changes), wantChanges) || changes[0] != wantChange {
			t.Fatalf("Apply returned %v, want changes of %v, first %v", changes, wantChanges, wantChange)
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
		wantConfig.Description, wantConfig.HeadersOnly, wantConfig.MaxAckPending = "", false, 1000
		wantConfig.MaxRequestBatch, wantConfig.MaxRequestMaxBytes, wantConfig.MaxRequestExpires = 0, 0, 0
		if !reflect.DeepEqual(after.Config, wantConfig) {
			t.Fatalf("after Apply the durable holds %+v, want the row's ack wait and the server's defaults with every other field kept: %+v", after.Config, wantConfig)
		}
		differences, owed = h.checkIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		if !slices.Equal(differences, []reconcile.Difference{metadataDifference}) || len(owed) > 0 {
			t.Fatalf("after Apply Check returned differences %v and owed %v, want only %v and nothing owed", differences, owed, metadataDifference)
		}
	})
}

// deleteBeforeUpdate removes the durable immediately before the update-only request.
type deleteBeforeUpdate struct {
	reconcile.Requester
	admin  nats.JetStreamContext
	called bool
}

func (u *deleteBeforeUpdate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	var update struct {
		Stream string              `json:"stream_name"`
		Config nats.ConsumerConfig `json:"config"`
		Action string              `json:"action"`
	}
	if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.") && json.Unmarshal(data, &update) == nil && update.Action == "update" {
		u.called = true
		if err := u.admin.DeleteConsumer(update.Stream, update.Config.Durable, nats.Context(ctx)); err != nil {
			return nil, fmt.Errorf("delete the durable before its update: %w", err)
		}
	}
	return u.Requester.RequestWithContext(ctx, subject, data)
}

const consumerDoesNotExist = 10149

// A fresh-mode consumer update never recreates a durable that vanishes at the read/update
// boundary. The fixed-mode row enforces the same update-only behavior; a subsequent fresh-mode
// Check owes the durable to Dispatch and reports no difference.
func TestFreshConsumerUpdateDoesNotRecreateALostDurable(t *testing.T) {
	t.Parallel()
	for _, names := range []reconcile.ConsumerNames{reconcile.FreshNames, reconcile.FixedNames} {
		t.Run(names.String(), func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
			hook := &deleteBeforeUpdate{Requester: h.api, admin: h.admin}
			h.api = hook
			stores := []topology.Store{revisionsRow(t)}
			changes, err := h.applyIn(t, stores, names)
			if !hook.called {
				t.Errorf("Apply never sent the update-only request: changes %v, error %v", changes, err)
			}
			var refused *reconcile.APIError
			if !errors.As(err, &refused) || refused.ErrCode != consumerDoesNotExist || !strings.Contains(err.Error(), topology.DispatchCIRevisionsDurable) ||
				!strings.Contains(err.Error(), "vanished") || !strings.Contains(err.Error(), "nothing was made under its name") {
				t.Errorf("Apply returned %v, want the vanished-consumer error naming %s and saying nothing was made under its name", err, topology.DispatchCIRevisionsDurable)
			}
			if len(changes) > 0 {
				t.Errorf("Apply returned changes %v for a vanished durable, want none", changes)
			}
			// The meta leader answered Apply's update from the removal it holds in flight
			// (jsClusteredConsumerRequest), and may not have applied it yet: the consumer list below
			// is its applied assignments, and Check's read of the durable is Check's own.
			h.cluster.AwaitMetaApplied(t)
			if consumers := h.consumersOn(t, topology.CIRevisionsStream); len(consumers) > 0 {
				t.Errorf("after Apply the stream holds consumers %v, want none", consumers)
			}
			differences, owed := h.checkIn(t, stores, reconcile.FreshNames)
			wantOwed := []reconcile.Owed{{Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable}}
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

// The file store a hub member needs is the sum of every row's byte limit with RaftHeadroom, 10%,
// above it, rounded up to a byte: ⌈sum × 1.1⌉, read here in integers. The control drops each row in
// turn, and the file store falls to that of the other rows' limits, so every row counts.
func TestTheFileStoreHoldsEveryLimitAndItsHeadroom(t *testing.T) {
	t.Parallel()
	withHeadroom := func(sum int64) int64 { return sum + (sum+9)/10 }
	stores := topology.Declared()
	var sum int64
	for _, store := range stores {
		limit := store.Config().MaxBytes
		if limit <= 0 {
			t.Fatalf("the row %s has no byte limit, so no file store holds it", store.Name())
		}
		sum += limit
	}
	all := reconcile.FileStore(stores)
	if want := withHeadroom(sum); all != want {
		t.Fatalf("the file store for %d rows of %d bytes is %d bytes, want %d", len(stores), sum, all, want)
	}
	t.Logf("the hub's file store: %d bytes (%.2f GiB) for %d rows of %d bytes", all, float64(all)/(1<<30), len(stores), sum)
	for i, store := range stores {
		dropped := slices.Delete(slices.Clone(stores), i, i+1)
		got, want := reconcile.FileStore(dropped), withHeadroom(sum-store.Config().MaxBytes)
		if got != want || got >= all {
			t.Errorf("control: without %s the file store is %d bytes, want %d, below the whole table's %d", store.Name(), got, want, all)
		}
	}
}

// Apply refuses a table two of whose streams' subjects overlap before it sends any request: on an
// empty hub it makes nothing, and its error names both streams and both subjects. The plants: a
// copy of ENVOY_MEASURE under another name, on envoy-measure.*.copy, placed after every row of the
// table, so an apply that wrote first would make every other store before nats-server refused it;
// and ENVOY_NOTIFICATIONS given notifications.ci.>, the CI events stream's one subject (R11), so an
// apply that wrote first would make the notification stream with it and be refused the CI events
// stream. The control gives the copy a subject of its own, and Apply makes both streams.
func TestApplyRefusesATopologyWhoseStreamsOverlap(t *testing.T) {
	t.Parallel()
	const copied = "ENVOY_MEASURE_COPY"
	copyOn := func(subject string) topology.Store {
		return withStream(rowNamed(t, topology.MeasureStream), func(c *nats.StreamConfig) { c.Name, c.Subjects = copied, []string{subject} })
	}
	ci := topology.CIEventsSubjectPrefix + ">"
	for _, plant := range []struct {
		name   string
		stores func(t *testing.T) []topology.Store
		want   reconcile.Overlap
	}{
		{
			"a copy of ENVOY_MEASURE on envoy-measure.*.copy",
			func(*testing.T) []topology.Store { return append(topology.Declared(), copyOn("envoy-measure.*.copy")) },
			reconcile.Overlap{Stream: topology.MeasureStream, Subject: "envoy-measure.>", Other: copied, OtherSubject: "envoy-measure.*.copy"},
		},
		{
			"ENVOY_NOTIFICATIONS given notifications.ci.>",
			func(t *testing.T) []topology.Store {
				stores := topology.Declared()
				i := rowIndex(t, stores, topology.Stream)
				stores[i] = withStream(stores[i], func(c *nats.StreamConfig) { c.Subjects = append(slices.Clone(c.Subjects), ci) })
				return stores
			},
			reconcile.Overlap{Stream: topology.Stream, Subject: ci, Other: topology.CIEventsStream, OtherSubject: ci},
		},
	} {
		t.Run(plant.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			watch := h.watchWrites(t)
			changes, err := h.apply(t, plant.stores(t))
			watch.requireNone(t, "an apply of a table whose streams overlap")
			var overlap *reconcile.Overlap
			if !errors.As(err, &overlap) || *overlap != plant.want {
				t.Fatalf("apply returned the error %v, want an overlap of %s's %s and %s's %s", err, plant.want.Stream, plant.want.Subject, plant.want.Other, plant.want.OtherSubject)
			}
			for _, named := range []string{plant.want.Stream, plant.want.Subject, plant.want.Other, plant.want.OtherSubject} {
				if !strings.Contains(err.Error(), named) {
					t.Fatalf("apply's error %q does not name %s", err, named)
				}
			}
			if len(changes) > 0 {
				t.Fatalf("apply returned the changes %v with its refusal, want none", changes)
			}
			info, err := h.admin.AccountInfo()
			if err != nil {
				t.Fatalf("read the account: %v", err)
			}
			if info.Streams != 0 {
				t.Fatalf("after the refused apply the hub holds %d streams, want none", info.Streams)
			}
		})
	}
	t.Run("control: a subject of its own", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		stores := []topology.Store{rowNamed(t, topology.MeasureStream), copyOn("envoy-measure-copy.>")}
		if changes := h.applied(t, stores); !slices.Equal(changes, madeOnEmptyHub(stores, reconcile.FixedNames)) {
			t.Fatalf("the apply returned %v, want both streams made", changes)
		}
	})
}

// storedMessageBytes is the size of each message TestApplyRefusesALimitBelowTheStoredBytes stores:
// one fits under ENVOY_MEASURE's byte limit of 1 MiB, and three do not.
const storedMessageBytes = 512 << 10

// Apply sets no byte limit below the bytes a stream stores: where ENVOY_MEASURE, made with no byte
// limit or one of 4 MiB, stores more than its row's 1 MiB, Apply returns a refusal naming the
// stream, the field, both limits and the stored bytes, sends no update, and the stream keeps its
// limit and every message. The controls store less than 1 MiB, and Apply lowers the limit to the
// row's, returns the change and keeps every message.
func TestApplyRefusesALimitBelowTheStoredBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deployed int64
		messages int
		refused  bool
	}{
		{"no byte limit", -1, 3, true},
		{"a byte limit of 4 MiB", 4 << 20, 3, true},
		{"control: no byte limit and less stored", -1, 1, false},
		{"control: a byte limit of 4 MiB and less stored", 4 << 20, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			store := rowNamed(t, topology.MeasureStream)
			made := store.Config()
			made.MaxBytes = row.deployed
			h.cluster.CreateStream(t, made)
			h.cluster.AwaitStream(t, made.Name, "envoy-measure.stored")
			for i := range row.messages {
				if _, err := h.admin.Publish(fmt.Sprintf("envoy-measure.stored.%d", i), slices.Repeat([]byte{'s'}, storedMessageBytes)); err != nil {
					t.Fatalf("store message %d: %v", i, err)
				}
			}
			before, err := h.admin.StreamInfo(made.Name)
			if err != nil {
				t.Fatalf("read stream %s: %v", made.Name, err)
			}
			stored := before.State.Bytes
			declared := fmt.Sprint(store.Config().MaxBytes)
			watch := h.watchWrites(t)
			changes, err := h.apply(t, []topology.Store{store})
			after, readErr := h.admin.StreamInfo(made.Name)
			if readErr != nil {
				t.Fatalf("read stream %s: %v", made.Name, readErr)
			}
			if after.State.Msgs != uint64(row.messages) {
				t.Fatalf("after the apply %s holds %d messages, want the %d it stored", made.Name, after.State.Msgs, row.messages)
			}
			if !row.refused {
				if err != nil {
					t.Fatalf("apply: %v", err)
				}
				want := []reconcile.Change{{Stream: made.Name, Field: "max_bytes", From: fmt.Sprint(row.deployed), To: declared}}
				if !slices.Equal(changes, want) {
					t.Fatalf("apply returned %v, want %v", changes, want)
				}
				if got := fmt.Sprint(after.Config.MaxBytes); got != declared {
					t.Fatalf("after the apply the byte limit is %s, want the row's %s", got, declared)
				}
				return
			}
			watch.requireNone(t, "an apply of a byte limit below the stored bytes")
			var refusal *reconcile.Refusal
			if !errors.As(err, &refusal) || refusal.Stream != made.Name || refusal.Field != "max_bytes" ||
				refusal.Deployed != fmt.Sprint(row.deployed) || refusal.Declared != declared {
				t.Fatalf("apply returned the error %v, want a refusal of the max_bytes of %s", err, made.Name)
			}
			for _, named := range []string{made.Name, declared, fmt.Sprint(stored)} {
				if !strings.Contains(err.Error(), named) {
					t.Fatalf("apply's error %q does not name %s", err, named)
				}
			}
			if len(changes) > 0 {
				t.Fatalf("apply returned the changes %v with its refusal, want none", changes)
			}
			if after.Config.MaxBytes != row.deployed {
				t.Fatalf("after the apply the byte limit is %d, want it kept at %d", after.Config.MaxBytes, row.deployed)
			}
		})
	}
}

// A subject transform, a source or a republish that no row declares, planted on a declared stream
// the apply made, is removed in place by the next apply: it returns the one change naming the
// field, the stream holds none of them afterwards and keeps every stored message, and Check finds
// no difference.
func TestApplyRemovesATransformASourceOrARepublishNoRowDeclares(t *testing.T) {
	t.Parallel()
	const measure = topology.MeasureStream
	for _, row := range []struct {
		name, field string
		plant       func(*nats.StreamConfig)
	}{
		{"a subject transform", "subject_transform", func(c *nats.StreamConfig) {
			c.SubjectTransform = &nats.SubjectTransformConfig{Source: "envoy-measure.>", Destination: "envoy-measure.moved.>"}
		}},
		{"a source", "sources", func(c *nats.StreamConfig) { c.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}} }},
		{"a republish", "republish", func(c *nats.StreamConfig) {
			c.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			stores := []topology.Store{rowNamed(t, "KV_legion_tasks"), rowNamed(t, measure)}
			h.applied(t, stores)
			for i := range 2 {
				if _, err := h.admin.Publish(fmt.Sprintf("envoy-measure.kept.%d", i), []byte("kept")); err != nil {
					t.Fatalf("store message %d: %v", i, err)
				}
			}
			h.updateStream(t, measure, row.plant)
			changes, err := h.apply(t, stores)
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			got := make([]changeKey, len(changes))
			for i, change := range changes {
				got[i] = changeKey{change.Stream, change.Consumer, change.Field}
			}
			if want := []changeKey{{measure, "", row.field}}; !slices.Equal(got, want) {
				t.Fatalf("apply returned %v, want changes of %v", changes, want)
			}
			h.settle(t, stores)
			info, err := h.admin.StreamInfo(measure)
			if err != nil {
				t.Fatalf("read stream %s: %v", measure, err)
			}
			if c := info.Config; len(c.Sources) > 0 || c.Mirror != nil || c.RePublish != nil || c.SubjectTransform != nil {
				t.Fatalf("after the apply %s holds sources %v, mirror %v, republish %v and subject transform %v, want none", measure, c.Sources, c.Mirror, c.RePublish, c.SubjectTransform)
			}
			if info.State.Msgs != 2 {
				t.Fatalf("after the apply %s holds %d messages, want the 2 it stored", measure, info.State.Msgs)
			}
			if differences := h.check(t, stores); len(differences) > 0 {
				t.Fatalf("after the apply Check returned %v, want nothing", differences)
			}
		})
	}
}

// buildGeneration is the retired owning build's notification-stream generation.
// That build checked the stored generation before changing a stream and left a higher one alone.
const buildGeneration = 5

// The apply stamps topology.StreamGeneration, 1000 plus the table's version, on the notification
// stream, a generation above every build's. On a stream an owning build made at its own
// generation, with its identity, the apply sets the generation, the inputs' digest and the table's
// version, a change for each, makes each consumer the row declares, keeps the runtime identity and
// refuses and preserves undeclared metadata; on an empty hub it makes the stream at that
// generation.
func TestApplyStampsAGenerationAboveEveryBuild(t *testing.T) {
	t.Parallel()
	generation, err := strconv.Atoi(topology.StreamGeneration)
	if err != nil {
		t.Fatalf("the table's generation %q is no number: %v", topology.StreamGeneration, err)
	}
	version, err := strconv.Atoi(topology.Version)
	if err != nil {
		t.Fatalf("the table's version %q is no number: %v", topology.Version, err)
	}
	if generation != 1000+version || generation <= buildGeneration {
		t.Fatalf("the table's generation is %d, want 1000 plus its version %d, above the build's %d", generation, version, buildGeneration)
	}
	row := rowNamed(t, topology.Stream)
	t.Run("a stream a build made", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		made := *row.Stream
		made.Metadata = map[string]string{
			topology.StreamGenerationMetadataKey: strconv.Itoa(buildGeneration),
			topology.StreamIDMetadataKey:         "the-builds-stream",
			"envoy-test.kept":                    "kept",
		}
		h.cluster.CreateStream(t, made)
		h.cluster.AwaitStream(t, made.Name, literalSubject(made.Subjects[0]))
		changes, err := h.apply(t, []topology.Store{row})
		metadataDifference := reconcile.Difference{
			Stream: topology.Stream, Field: "metadata.envoy-test.kept",
			Declared: "absent", Deployed: strconv.Quote("kept"),
		}
		var refusal *reconcile.Refusal
		if !errors.As(err, &refusal) || refusal.Difference != metadataDifference {
			t.Fatalf("apply returned %v, want a refusal of %v", err, metadataDifference)
		}
		want := []changeKey{
			{topology.Stream, "", "metadata." + topology.StreamGenerationMetadataKey},
			{topology.Stream, "", "metadata." + topology.InputsMetadataKey},
			{topology.Stream, "", "metadata." + topology.VersionMetadataKey},
		}
		for _, consumer := range row.Consumers {
			want = append(want, changeKey{topology.Stream, consumer.Config.Durable, ""})
		}
		if got := changeKeys(changes); !slices.Equal(got, want) {
			t.Fatalf("apply returned %v, want changes of %v", changes, want)
		}
		metadata := h.stream(t, topology.Stream).Metadata
		for key, want := range map[string]string{
			topology.StreamGenerationMetadataKey: topology.StreamGeneration,
			topology.StreamIDMetadataKey:         "the-builds-stream",
			topology.VersionMetadataKey:          topology.Version,
			topology.InputsMetadataKey:           defaultDigest(),
			"envoy-test.kept":                    "kept",
		} {
			if metadata[key] != want {
				t.Errorf("after the apply %s holds metadata %s %q, want %q", topology.Stream, key, metadata[key], want)
			}
		}
		if differences := h.check(t, []topology.Store{row}); !slices.Equal(differences, []reconcile.Difference{metadataDifference}) {
			t.Fatalf("after the apply Check returned %v, want only %v", differences, metadataDifference)
		}
	})
	t.Run("an empty hub", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		h.applied(t, []topology.Store{row})
		metadata := h.stream(t, topology.Stream).Metadata
		if metadata[topology.StreamGenerationMetadataKey] != topology.StreamGeneration || metadata[topology.StreamIDMetadataKey] == "" {
			t.Fatalf("the apply made %s with the metadata %v, want the generation %s and an identity", topology.Stream, metadata, topology.StreamGeneration)
		}
	})
}

// Existing identities survive updates on streams, backed-up buckets and object stores.
func TestApplyKeepsEveryStreamsIdentity(t *testing.T) {
	t.Parallel()
	names := []string{
		topology.Stream,
		topology.CIRevisionsStream,
		"KV_" + topology.SessionBucket,
		topology.ObjectStoreStream(topology.IntakeBodiesObjectStore),
	}
	var stores []topology.Store
	for _, name := range names {
		stores = append(stores, rowNamed(t, name))
	}
	h := startHub(t)
	h.applied(t, stores)
	var wantDifferences []reconcile.Difference
	var wantChanges []reconcile.Change
	for _, name := range names {
		h.updateStream(t, name, func(c *nats.StreamConfig) {
			c.Metadata[topology.StreamIDMetadataKey] = "restored-" + name
			c.Metadata[topology.VersionMetadataKey] = "1"
		})
		field := "metadata." + topology.VersionMetadataKey
		wantDifferences = append(wantDifferences, reconcile.Difference{
			Stream: name, Field: field, Declared: strconv.Quote(topology.Version), Deployed: strconv.Quote("1"),
		})
		wantChanges = append(wantChanges, reconcile.Change{
			Stream: name, Field: field, From: strconv.Quote("1"), To: strconv.Quote(topology.Version),
		})
	}
	watch := h.watchWrites(t)
	if differences := h.check(t, stores); !slices.Equal(differences, wantDifferences) {
		t.Fatalf("Check returned %v, want only version differences %v", differences, wantDifferences)
	}
	watch.requireNone(t, "Check of existing stream identities")
	changes, err := h.apply(t, stores)
	if err != nil || !slices.Equal(changes, wantChanges) {
		t.Fatalf("Apply returned %v, %v, want only version changes %v", changes, err, wantChanges)
	}
	for _, name := range names {
		if identity := h.stream(t, name).Metadata[topology.StreamIDMetadataKey]; identity != "restored-"+name {
			t.Errorf("%s's identity changed to %q", name, identity)
		}
	}
	watch = h.watchWrites(t)
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("Check after the version updates returned %v, want nothing", differences)
	}
	changes, err = h.apply(t, stores)
	if err != nil || len(changes) > 0 {
		t.Fatalf("the second Apply returned %v, %v, want no change or error", changes, err)
	}
	watch.requireNone(t, "Check and Apply of current stores with existing identities")
}

// Only the exact stream identity key is exempt, never a lookalike or a consumer's identity key.
func TestApplyRefusesIdentityLookalikesAndConsumerIdentityMetadata(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key, consumer string
	}{
		{"a stream identity suffix", topology.StreamIDMetadataKey + "2", ""},
		{"a stream identity dotted suffix", topology.StreamIDMetadataKey + ".x", ""},
		{"a consumer identity key", topology.StreamIDMetadataKey, topology.DispatchCIRevisionsDurable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			stores := []topology.Store{revisionsRow(t)}
			h.applied(t, stores)
			if row.consumer == "" {
				h.updateStream(t, topology.CIRevisionsStream, func(c *nats.StreamConfig) {
					c.Metadata[row.key] = "kept"
				})
			} else {
				h.updateConsumer(t, topology.CIRevisionsStream, row.consumer, func(c *nats.ConsumerConfig) {
					c.Metadata = map[string]string{row.key: "kept"}
				})
			}
			want := reconcile.Difference{
				Stream: topology.CIRevisionsStream, Consumer: row.consumer, Field: "metadata." + row.key,
				Declared: "absent", Deployed: strconv.Quote("kept"),
			}
			watch := h.watchWrites(t)
			if differences := h.check(t, stores); !slices.Equal(differences, []reconcile.Difference{want}) {
				t.Fatalf("Check returned %v, want only %v", differences, want)
			}
			changes, err := h.apply(t, stores)
			var refusal *reconcile.Refusal
			if !errors.As(err, &refusal) || refusal.Difference != want || len(changes) > 0 {
				t.Fatalf("Apply returned %v, %v, want no change and a refusal of %v", changes, err, want)
			}
			watch.requireNone(t, "Check and refused Apply of unowned metadata")
			metadata := h.stream(t, topology.CIRevisionsStream).Metadata
			if row.consumer != "" {
				metadata = h.consumer(t, topology.CIRevisionsStream, row.consumer).Metadata
			}
			if metadata[row.key] != "kept" {
				t.Fatalf("Apply changed metadata %q to %q", row.key, metadata[row.key])
			}
			if differences := h.check(t, stores); !slices.Equal(differences, []reconcile.Difference{want}) {
				t.Fatalf("Check after the refused Apply returned %v, want only %v", differences, want)
			}
		})
	}
}

// Declared metadata is corrected while server-owned keys are ignored and unknown keys are refused.
func TestApplyCorrectsDeclaredMetadataAndKeepsUnknownKeys(t *testing.T) {
	t.Parallel()
	for _, consumer := range []string{"", topology.DispatchCIRevisionsDurable} {
		name := "stream"
		if consumer != "" {
			name = "consumer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const unknownKey = "envoy.test.unknown"
			row := withDurableMetadata(revisionsRow(t))
			row.Stream.Metadata = maps.Clone(row.Stream.Metadata)
			if row.Stream.Metadata == nil {
				row.Stream.Metadata = map[string]string{}
			}
			row.Stream.Metadata[durableMetadataKey] = "declared"
			stores := []topology.Store{row}
			h := startHub(t)
			h.applied(t, stores)
			readMetadata := func() map[string]string {
				if consumer == "" {
					return h.stream(t, row.Name()).Metadata
				}
				return h.consumer(t, row.Name(), consumer).Metadata
			}
			before := readMetadata()
			serverKey := ""
			for _, key := range slices.Sorted(maps.Keys(before)) {
				if strings.HasPrefix(key, topology.ServerMetadataPrefix) {
					serverKey = key
					break
				}
			}
			if serverKey == "" {
				t.Fatal("the server supplied no metadata key, so its exemption would not be exercised")
			}
			if consumer == "" {
				row.Stream.Metadata[serverKey] = "not-the-server-value"
				h.updateStream(t, row.Name(), func(c *nats.StreamConfig) {
					c.Metadata[durableMetadataKey], c.Metadata[unknownKey] = "drift", "kept"
				})
			} else {
				row.Consumers[0].Config.Metadata[serverKey] = "not-the-server-value"
				h.updateConsumer(t, row.Name(), consumer, func(c *nats.ConsumerConfig) {
					c.Metadata[durableMetadataKey], c.Metadata[unknownKey] = "drift", "kept"
				})
			}
			want := []reconcile.Difference{
				{Stream: row.Name(), Consumer: consumer, Field: "metadata." + durableMetadataKey, Declared: strconv.Quote("declared"), Deployed: strconv.Quote("drift")},
				{Stream: row.Name(), Consumer: consumer, Field: "metadata." + unknownKey, Declared: "absent", Deployed: strconv.Quote("kept")},
			}
			watch := h.watchWrites(t)
			if differences := h.check(t, stores); !slices.Equal(differences, want) {
				t.Fatalf("Check returned %v, want only declared and unknown metadata differences %v", differences, want)
			}
			watch.requireNone(t, "Check of declared, server-owned and unknown metadata")
			changes, err := h.apply(t, stores)
			var refusal *reconcile.Refusal
			if !errors.As(err, &refusal) || refusal.Difference != want[1] {
				t.Fatalf("Apply returned %v, want a refusal of %v", err, want[1])
			}
			wantChanges := []reconcile.Change{{
				Stream: row.Name(), Consumer: consumer, Field: "metadata." + durableMetadataKey,
				From: strconv.Quote("drift"), To: strconv.Quote("declared"),
			}}
			if !slices.Equal(changes, wantChanges) {
				t.Fatalf("Apply returned %v, want only the declared metadata correction %v", changes, wantChanges)
			}
			after := readMetadata()
			for key, value := range map[string]string{
				durableMetadataKey: "declared",
				unknownKey:         "kept",
				serverKey:          before[serverKey],
			} {
				if after[key] != value {
					t.Errorf("metadata %q is %q after Apply, want %q", key, after[key], value)
				}
			}
			if differences := h.check(t, stores); !slices.Equal(differences, want[1:]) {
				t.Fatalf("Check after Apply returned %v, want only the preserved unknown metadata %v", differences, want[1:])
			}
		})
	}
}

// recordBytes is the size of each record the limit tests below write, and recordsFullAfter how
// many such records the limit they set holds: a stored record takes its data, its subject and a
// few dozen bytes of the file store's own.
const (
	recordBytes      = 1000
	recordsFullAfter = 3
)

// A bucket the apply made, with every setting of its row but a byte limit of a few values,
// refuses the put past its limit with nats-server's answer, which a program's bucket handle
// (bus.KeyValue) names bus.ErrStoreFull for that bucket, and keeps every key it took, each with
// its value.
func TestABucketTheProvisioningStepMadeRefusesAPutAtItsByteLimitAndKeepsEveryKey(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	bucket := topology.InterestBucket
	row := withBucket(rowNamed(t, "KV_"+bucket), func(c *nats.KeyValueConfig) { c.MaxBytes = (recordsFullAfter + 1) * (recordBytes + 64) })
	h.applied(t, []topology.Store{row})
	conn := testnats.Connect(t, h.cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := bus.OpenKeyValue(t.Context(), conn, js, bucket)
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	stored := map[string][]byte{}
	var refusal error
	for n := 1; n <= 4*recordsFullAfter; n++ {
		key, value := fmt.Sprintf("session-%d", n), slices.Repeat([]byte{byte('a' + n)}, recordBytes)
		if _, err := kv.Put(key, value); err != nil {
			refusal = err
			break
		}
		stored[key] = value
	}
	if refusal == nil || !strings.Contains(refusal.Error(), "maximum bytes exceeded") || !errors.Is(refusal, bus.ErrStoreFull) || errors.Is(refusal, bus.ErrRefused) {
		t.Fatalf("after %d stored keys the put answered %v, want bus.ErrStoreFull over nats-server's refusal, maximum bytes exceeded, and no bus.ErrRefused", len(stored), refusal)
	}
	if store, full := bus.FullStoreName(refusal); !full || store != row.Name() {
		t.Fatalf("the refusal %v names the store %q (full %t), want %s", refusal, store, full, row.Name())
	}
	if len(stored) == 0 {
		t.Fatal("the bucket refused the first key")
	}
	info, err := h.admin.StreamInfo(row.Name())
	if err != nil {
		t.Fatalf("read stream %s: %v", row.Name(), err)
	}
	if info.State.Msgs != uint64(len(stored)) {
		t.Fatalf("the full bucket holds %d records, want the %d keys it took", info.State.Msgs, len(stored))
	}
	reader, err := h.admin.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	for key, value := range stored {
		entry, err := reader.Get(key)
		if err != nil {
			t.Fatalf("read stored key %s: %v", key, err)
		}
		if !slices.Equal(entry.Value(), value) {
			t.Fatalf("stored key %s holds another value than it was put with", key)
		}
	}
}

// At its message limit ENVOY_INTAKE_DELIVERIES, with every setting of its row, discard new among
// them, but a message limit of a few deliveries, refuses the next publish with nats-server's
// answer, and keeps every delivery it stored, each at its sequence: its durables, which the apply
// made, have acknowledged none.
func TestAStreamAtItsCountLimitRefusesAPublishAndKeepsEveryMessage(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.IntakeDeliveriesStream)
	if row.Stream.MaxMsgs <= 0 || row.Stream.Discard != nats.DiscardNew {
		t.Fatalf("the row of %s declares a message limit of %d with discard %v, want a limit that refuses the next write", row.Name(), row.Stream.MaxMsgs, row.Stream.Discard)
	}
	h := startHub(t)
	small := withStream(row, func(c *nats.StreamConfig) { c.MaxMsgs = recordsFullAfter })
	h.applied(t, []topology.Store{small})
	stored := map[uint64][]byte{}
	var refusal error
	for n := 1; n <= 4*recordsFullAfter; n++ {
		data := slices.Repeat([]byte{byte('a' + n)}, recordBytes)
		ack, err := h.js.Publish(fmt.Sprintf("envoy.intake.deliveries.github.sender.attempt-%d", n), data)
		if err != nil {
			refusal = err
			break
		}
		stored[ack.Sequence] = data
	}
	if refusal == nil || !strings.Contains(refusal.Error(), "maximum messages exceeded") {
		t.Fatalf("after %d stored deliveries the publish answered %v, want nats-server's refusal, maximum messages exceeded", len(stored), refusal)
	}
	if len(stored) != recordsFullAfter {
		t.Fatalf("the stream took %d deliveries, want its limit of %d", len(stored), recordsFullAfter)
	}
	info, err := h.admin.StreamInfo(row.Name())
	if err != nil {
		t.Fatalf("read stream %s: %v", row.Name(), err)
	}
	if info.State.Msgs != uint64(len(stored)) {
		t.Fatalf("the full stream holds %d deliveries, want the %d it stored", info.State.Msgs, len(stored))
	}
	for sequence, data := range stored {
		msg, err := h.admin.GetMsg(row.Name(), sequence)
		if err != nil {
			t.Fatalf("read stored delivery %d: %v", sequence, err)
		}
		if !slices.Equal(msg.Data, data) {
			t.Fatalf("stored delivery %d holds other bytes than it was published with", sequence)
		}
	}
}

const (
	forgedMetadataKey   = "envoy.test\nforged"
	forgedMetadataField = `metadata."envoy.test\nforged"`
	durableMetadataKey  = "envoy.test.declared"
)

func withDurableMetadata(row topology.Store) topology.Store {
	row.Consumers = slices.Clone(row.Consumers)
	row.Consumers[0].Config.Metadata = map[string]string{durableMetadataKey: "declared"}
	return row
}

// Every server configuration key has a rule, and every applied value satisfies it.
func TestEveryConfigKeyHasARule(t *testing.T) {
	t.Parallel()
	streamRules, consumerRules := reconcile.StreamRules(), reconcile.ConsumerRules()
	for _, table := range []struct {
		name  string
		typ   reflect.Type
		rules map[string]reconcile.Rule
	}{
		{"server.StreamConfig", reflect.TypeFor[server.StreamConfig](), streamRules},
		{"server.ConsumerConfig", reflect.TypeFor[server.ConsumerConfig](), consumerRules},
	} {
		for _, key := range configJSONKeys(t, table.typ) {
			if _, ok := table.rules[key]; !ok {
				t.Errorf("the key %s of nats-server's %s has no rule", key, table.name)
			}
		}
		for key, rule := range table.rules {
			if rule.Kind != reconcile.RuleDeclared && rule.Kind != reconcile.RuleServerDefault {
				t.Errorf("the rule of %s's key %s is of no kind (%d)", table.name, key, rule.Kind)
			}
		}
	}

	h := startHub(t)
	h.applied(t, topology.Declared())
	h.updateStream(t, "KV_"+topology.SessionBucket, func(c *nats.StreamConfig) {
		c.Metadata[topology.StreamIDMetadataKey] = "restored-bucket"
	})
	for _, store := range topology.Declared() {
		declared := streamAsCreated(store.Config())
		held := h.rawConfig(t, "$JS.API.STREAM.INFO."+store.Name())
		var metadata map[string]string
		if err := json.Unmarshal(held["metadata"], &metadata); err != nil {
			t.Fatal(err)
		}
		identity, hasIdentity := metadata[topology.StreamIDMetadataKey]
		if store.Name() == topology.Stream && identity == "" {
			t.Fatal("the notification stream has no runtime identity")
		}
		if hasIdentity {
			declared.Metadata = maps.Clone(declared.Metadata)
			declared.Metadata[topology.StreamIDMetadataKey] = identity
		}
		requireRules[nats.StreamConfig](t, describe(store.Name(), ""), held, streamRules, declared, declared.Metadata)
		for _, consumer := range store.Consumers {
			config := consumerAsCreated(consumer.Config, declared.Replicas)
			held := h.rawConfig(t, "$JS.API.CONSUMER.INFO."+store.Name()+"."+config.Durable)
			rules := consumerRules
			if config.MaxAckPending != 0 {
				rules = maps.Clone(rules)
				rule := rules["max_ack_pending"]
				rule.Default = json.RawMessage(fmt.Appendf(nil, "%d", config.MaxAckPending))
				rules["max_ack_pending"] = rule
			}
			requireRules[nats.ConsumerConfig](t, describe(store.Name(), config.Durable), held, rules, config, config.Metadata)
		}
	}
}

func configJSONKeys(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	var keys []string
	for field := range typ.Fields() {
		if field.Anonymous {
			t.Fatalf("%s embeds %s, whose keys this test does not read", typ, field.Type)
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
}

func (h *hub) rawConfig(t *testing.T, subject string) map[string]json.RawMessage {
	t.Helper()
	msg, err := h.api.RequestWithContext(testwait.Context(t), subject, nil)
	if err != nil {
		t.Fatalf("request %s: %v", subject, err)
	}
	var answer struct {
		Config map[string]json.RawMessage `json:"config"`
		Error  json.RawMessage            `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil || answer.Config == nil {
		t.Fatalf("the answer on %s is %s (%v), want a config", subject, msg.Data, err)
	}
	return answer.Config
}

func streamAsCreated(config nats.StreamConfig) nats.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	for _, limit := range []*int64{&config.MaxMsgs, &config.MaxMsgsPerSubject, &config.MaxBytes} {
		if *limit <= 0 {
			*limit = -1
		}
	}
	if config.MaxMsgSize <= 0 {
		config.MaxMsgSize = -1
	}
	if config.MaxConsumers <= 0 {
		config.MaxConsumers = -1
	}
	if config.Duplicates == 0 && config.Mirror == nil && len(config.Sources) == 0 {
		config.Duplicates = 2 * time.Minute
		if config.MaxAge > 0 && config.MaxAge < config.Duplicates {
			config.Duplicates = config.MaxAge
		}
	}
	return config
}

func consumerAsCreated(config nats.ConsumerConfig, streamReplicas int) nats.ConsumerConfig {
	if config.Name == "" {
		config.Name = config.Durable
	}
	if config.MaxDeliver <= 0 {
		config.MaxDeliver = -1
	}
	if config.AckWait == 0 && (config.AckPolicy == nats.AckExplicitPolicy || config.AckPolicy == nats.AckAllPolicy) {
		config.AckWait = 30 * time.Second
	}
	if config.Replicas == 0 {
		config.Replicas = streamReplicas
	}
	return config
}

func requireRules[C any](t *testing.T, what string, held map[string]json.RawMessage, rules map[string]reconcile.Rule, declared C, declaredMetadata map[string]string) {
	t.Helper()
	heldLegacy := legacyObject[C](t, what, held)
	declaredLegacy := legacyObject[C](t, what, declared)
	keys := slices.Collect(maps.Keys(held))
	for key := range rules {
		if _, ok := held[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		rule, ok := rules[key]
		switch {
		case !ok:
			t.Errorf("%s holds the key %s at %s, which has no rule", what, key, held[key])
		case rule.Kind == reconcile.RuleDeclared && key == "metadata":
			var metadata map[string]string
			if held[key] != nil {
				if err := json.Unmarshal(held[key], &metadata); err != nil {
					t.Fatalf("decode the metadata of %s: %v", what, err)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(metadata)) {
				value, declared := declaredMetadata[name]
				switch {
				case declared && metadata[name] == value:
					t.Logf("%s: metadata.%s: declared, %q", what, name, value)
				case declared:
					t.Errorf("%s holds metadata.%s at %q, want the row's %q", what, name, metadata[name], value)
				case strings.HasPrefix(name, topology.ServerMetadataPrefix):
					t.Logf("%s: metadata.%s: server-filled", what, name)
				default:
					t.Errorf("%s holds metadata.%s, which the row does not declare and the server does not set", what, name)
				}
			}
			for name := range declaredMetadata {
				if _, ok := metadata[name]; !ok {
					t.Errorf("%s lacks the declared metadata.%s", what, name)
				}
			}
		case rule.Kind == reconcile.RuleDeclared:
			if !sameJSONValue(heldLegacy[key], declaredLegacy[key]) {
				t.Errorf("%s holds the declared key %s at %s, want the row's %s", what, key, showJSON(heldLegacy[key]), showJSON(declaredLegacy[key]))
			}
			t.Logf("%s: %s: declared, %s", what, key, showJSON(declaredLegacy[key]))
		default:
			if !sameJSONValue(held[key], rule.Default) {
				t.Errorf("%s holds the key %s at %s, want its server default %s", what, key, showJSON(held[key]), showJSON(rule.Default))
			}
			t.Logf("%s: %s: server default, %s", what, key, showJSON(rule.Default))
		}
	}
}

func legacyObject[C any](t *testing.T, what string, value any) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var legacy C
	if err := json.Unmarshal(data, &legacy); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	if data, err = json.Marshal(legacy); err != nil {
		t.Fatalf("marshal the configuration of %s: %v", what, err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("decode the configuration of %s: %v", what, err)
	}
	return object
}

func sameJSONValue(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var va, vb any
	return json.Unmarshal(a, &va) == nil && json.Unmarshal(b, &vb) == nil && reflect.DeepEqual(va, vb)
}

func showJSON(value json.RawMessage) string {
	if value == nil {
		return "absent"
	}
	return string(value)
}

func TestCheckNamesADriftThroughWhichARevisionLeavesUnacknowledged(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
	)
	rows := []checkRow{
		{"per-message TTLs", updated(revisions, func(c *nats.StreamConfig) { c.AllowMsgTTL = true }), revisions, "", "allow_msg_ttl", true},
		{"no publish acknowledgement", updated(revisions, func(c *nats.StreamConfig) { c.NoAck = true }), revisions, "", "no_ack", true},
		{"inactive threshold", durableUpdated(func(c *nats.ConsumerConfig) { c.InactiveThreshold = time.Hour }), revisions, durable, "inactive_threshold", true},
		{"headers only", durableUpdated(func(c *nats.ConsumerConfig) { c.HeadersOnly = true }), revisions, durable, "headers_only", true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runCheckRow(t, row, []topology.Store{revisionsRow(t)})
		})
	}
}

func appliedThen(change func(*testing.T, *hub)) func(*testing.T, *hub, []topology.Store) {
	return func(t *testing.T, h *hub, stores []topology.Store) {
		h.applied(t, stores)
		change(t, h)
	}
}

// Undeclared raw keys return to their defaults, or are refused without any write.
func TestApplyMovesAnUndeclaredKeyBackToItsDefault(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		measure   = topology.MeasureStream
	)
	measureRow := func(t *testing.T) topology.Store { return rowNamed(t, measure) }
	for _, row := range []struct {
		name     string
		store    func(t *testing.T) topology.Store
		make     func(t *testing.T, h *hub, stores []topology.Store)
		consumer string
		keys     []string
		refusal  string
	}{
		{"atomic and batched publish", measureRow, func(t *testing.T, h *hub, _ []topology.Store) {
			made := modernConfig[jetstream.StreamConfig](t, measure, rowNamed(t, measure).Config())
			made.AllowAtomicPublish, made.AllowBatchPublish = true, true
			h.modernStreamMade(t, h.modernAdmin(t), made)
		}, "", []string{"allow_atomic", "allow_batched"}, ""},
		{"a pinned-client priority policy", revisionsRow, func(t *testing.T, h *hub, stores []topology.Store) {
			h.cluster.CreateStream(t, stores[0].Config())
			made := modernConfig[jetstream.ConsumerConfig](t, durable, stores[0].Consumers[0].Config)
			made.PriorityPolicy, made.PriorityGroups, made.PinnedTTL = jetstream.PriorityPolicyPinned, []string{"dispatch"}, 3*time.Minute
			if _, err := h.modernAdmin(t).CreateConsumer(testwait.Context(t), revisions, made); err != nil {
				t.Fatalf("make consumer %s on %s: %v", durable, revisions, err)
			}
			h.settle(t, stores)
		}, durable, []string{"priority_groups", "priority_policy", "priority_timeout"}, ""},
		{"no publish acknowledgement", revisionsRow, appliedThen(updated(revisions, func(c *nats.StreamConfig) { c.NoAck = true })),
			"", []string{"no_ack"}, ""},
		{"an inactive threshold", revisionsRow, appliedThen(durableUpdated(func(c *nats.ConsumerConfig) { c.InactiveThreshold = time.Hour })),
			durable, []string{"inactive_threshold"}, ""},
		{"headers only", revisionsRow, appliedThen(durableUpdated(func(c *nats.ConsumerConfig) { c.HeadersOnly = true })),
			durable, []string{"headers_only"}, ""},
		{"a metadata key whose name holds a newline", revisionsRow, appliedThen(updated(revisions, func(c *nats.StreamConfig) { c.Metadata[forgedMetadataKey] = "set" })),
			"", []string{"metadata." + forgedMetadataKey}, "declared metadata"},
		{"per-message TTLs", revisionsRow, appliedThen(updated(revisions, func(c *nats.StreamConfig) { c.AllowMsgTTL = true })),
			"", []string{"allow_msg_ttl"}, "message TTL status can not be disabled"},
		{"waiting requests", revisionsRow, func(t *testing.T, h *hub, _ []topology.Store) {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.MaxWaiting = 17 })
		}, durable, []string{"max_waiting"}, "max waiting can not be updated"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			stores := []topology.Store{row.store(t)}
			row.make(t, h, stores)
			want := make([]changeKey, len(row.keys))
			for i, key := range row.keys {
				want[i] = changeKey{stores[0].Name(), row.consumer, key}
			}
			watch := h.watchWrites(t)
			if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), want) {
				t.Fatalf("Check returned %v, want differences of exactly %v", differences, want)
			}
			changes, err := h.apply(t, stores)
			if row.refusal != "" {
				watch.requireNone(t, "an apply of a refused key")
				var refusal *reconcile.Refusal
				if !errors.As(err, &refusal) || (changeKey{refusal.Stream, refusal.Consumer, refusal.Field}) != want[0] || !strings.Contains(refusal.Reason, row.refusal) {
					t.Fatalf("apply returned the error %v, want a refusal of %v with reason containing %q", err, want[0], row.refusal)
				}
				if len(changes) > 0 {
					t.Fatalf("apply returned the changes %v with its refusal, want none", changes)
				}
				if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), want) {
					t.Fatalf("after the refused apply Check returned %v, want differences of exactly %v", differences, want)
				}
				if row.keys[0] == "metadata."+forgedMetadataKey {
					if value := h.stream(t, stores[0].Name()).Metadata[forgedMetadataKey]; value != "set" {
						t.Fatalf("the refused apply changed metadata %q to %q", forgedMetadataKey, value)
					}
					if line := refusal.Error(); strings.Contains(line, "\n") || !strings.Contains(line, forgedMetadataField) {
						t.Fatalf("the refusal printed %q, want one line naming %s", line, forgedMetadataField)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			if !slices.Equal(changeKeys(changes), want) {
				t.Fatalf("apply returned %v, want changes of exactly %v", changes, want)
			}
			for _, change := range changes {
				if change.To != "absent" {
					t.Fatalf("apply set %s to %s, want it removed, its server default", change.Field, change.To)
				}
				if line := change.String(); strings.Contains(line, "\n") || (change.Field == "metadata."+forgedMetadataKey && !strings.Contains(line, forgedMetadataField)) {
					t.Fatalf("apply printed %q, want one line, a metadata key %q shown as %s", line, forgedMetadataKey, forgedMetadataField)
				}
			}
			h.settle(t, stores)
			if differences := h.check(t, stores); len(differences) > 0 {
				t.Fatalf("after the apply Check returned %v, want nothing", differences)
			}
		})
	}
}
