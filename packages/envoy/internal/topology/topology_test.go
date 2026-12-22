package topology_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// revisionsMaxBytes is R2's byte limit at the fixture's readings: ⌈3,600 × 10 × r × s ÷ 0.7⌉,
// rounded up to 48,424 MiB.
const revisionsMaxBytes = 50_776_244_224

// inputsOfNone is the value of envoy.topology.inputs for an apply that takes no inputs: "sha256:"
// and the lowercase hex SHA-256 of the bytes `{}`.
func inputsOfNone() string {
	sum := sha256.Sum256([]byte("{}"))
	return "sha256:" + hex.EncodeToString(sum[:])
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

// hub is a test's own three-member cluster, each member taking testnats.LargeFileStoreLimit,
// with the connection the topology's calls take and the test's own admin connection.
type hub struct {
	cluster *testnats.Cluster
	// js is the topology's connection's JetStream context. Its connection is to member 0, where
	// the write watch listens (watchWrites).
	js nats.JetStreamContext
	// api is the same connection as js, through which the topology sends its JetStream API
	// requests.
	api reconcile.Requester
	// admin is the test's own JetStream context, through which it makes the state it starts from
	// and reads what the topology made.
	admin nats.JetStreamContext
}

// startHub starts a test's hub.
func startHub(t *testing.T) *hub {
	t.Helper()
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.Servers[0].URL(), nats.CustomInboxPrefix(natsgrant.TopologyInbox))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return &hub{cluster: cluster, js: js, api: conn, admin: jetStreamOn(t, cluster.URL())}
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
		h.cluster.AwaitStream(t, store.Name(), strings.TrimSuffix(config.Subjects[0], ">")+"settled")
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

// watchWrites starts the write watch, once the server holds its subscriptions.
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

// requireNone fails t naming each write request of the topology's connection that the watch
// received during call: each request whose reply is under natsgrant.TopologyInbox, the inbox
// prefix of that connection. nats-server's own requests carry other replies, and a stream's leader
// itself sends the consumer create that sets up a source on the JetStream API's subjects
// (nats-server's stream.go, trySetupSourceConsumer), which is no write of the topology's. Member
// 0 sends the watch a copy of each request the topology's connection sends as it takes the
// request, before JetStream answers it, and the call returned only after every answer it waited
// for. So a flush of the watch's connection, which member 0 answers after every copy it queued for
// it, leaves each copy in the channel.
func (w *writeWatch) requireNone(t *testing.T, call string) {
	t.Helper()
	if err := w.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the write watch: %v", err)
	}
	var subjects []string
	for {
		select {
		case msg := <-w.writes:
			if strings.HasPrefix(msg.Reply, natsgrant.TopologyInbox+".") {
				subjects = append(subjects, msg.Subject)
			}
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
	changes := h.applied(t, topology.Declared())
	want := []reconcile.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "ENVOY_CI_REVISIONS", Consumer: "dispatch-ci-revisions"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
		{Stream: "KV_envoy_private_projects"},
		{Stream: "ENVOY_CI_EVENTS"},
		{Stream: "ENVOY_CI_EVENTS", Consumer: "clickhouse-ci"},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
		{Stream: "KV_envoy_merge_state"},
		{Stream: "KV_envoy_webhook_redelivery"},
		{Stream: "KV_envoy_presence"},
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

// The configurations of ENVOY_MEASURE and KV_legion_tasks that the declared set of the package
// internal/streamset gives, as each row's Source names it: KV_legion_tasks is the stream of the
// bucket legion_tasks, history 1 on file storage at 3 replicas. internal/streamset is not on main,
// so the test below compares with these copies of the values of its declared set.
var (
	measureAsDeclared = nats.StreamConfig{
		Name: "ENVOY_MEASURE", Subjects: []string{"envoy-measure.>"}, Retention: nats.LimitsPolicy,
		MaxBytes: 1 << 20, Storage: nats.FileStorage, Replicas: 3,
	}
	legionTasksAsDeclared = nats.StreamConfig{
		Name: "KV_legion_tasks", Subjects: []string{"$KV.legion_tasks.>"}, MaxMsgsPerSubject: 1,
		MaxBytes: -1, MaxAge: 0, MaxMsgSize: -1, Storage: nats.FileStorage, Replicas: 3,
		AllowRollup: true, DenyDelete: true, Duplicates: 2 * time.Minute, MaxMsgs: -1,
		MaxConsumers: -1, AllowDirect: true, Discard: nats.DiscardNew,
	}
)

// declaredDrift is each setting in which got, a deployed stream, differs from want as the drift
// check of the declared set of internal/streamset reads them: the copies below want's; a source, a
// mirror, a republish or a subject transform; a sealed stream or a per-message TTL; the storage and
// retention; and, for a bucket's stream, its subjects, age, per-subject, byte, size and message
// limits, roll-ups, deletes, purges, direct gets and discard, and for another stream its subjects
// and byte limit. A message schedule, which that check also reads, is a setting nats.go v1.55.0
// does not decode.
func declaredDrift(want, got nats.StreamConfig, bucket bool) []string {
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

// After the apply, ENVOY_MEASURE and KV_legion_tasks are as the declared set of internal/streamset
// gives them, read as that package's drift check reads them, so its streams check finds no
// difference on either. The configurations are copies of that set's values (measureAsDeclared,
// legionTasksAsDeclared).
func TestApplyMakesTheStoresOf6707sDeclaredSetAsItDeclaresThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.applied(t, topology.Declared())
	for _, row := range []struct {
		want   nats.StreamConfig
		bucket bool
	}{{measureAsDeclared, false}, {legionTasksAsDeclared, true}} {
		if drift := declaredDrift(row.want, h.stream(t, row.want.Name), row.bucket); len(drift) > 0 {
			t.Errorf("%s differs from the declared set of internal/streamset: %s", row.want.Name, strings.Join(drift, "; "))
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

// forgedMetadataKey is the name of a metadata key no row declares that holds a newline, which a
// line that printed the name raw would split into a second, forged line; forgedMetadataField is
// the field as a line shows it, the name escaped.
const (
	forgedMetadataKey   = "envoy.test\nforged"
	forgedMetadataField = `metadata."envoy.test\nforged"`
)

// Each field Check compares, changed alone after an apply, is the one difference Check returns,
// naming its store and field, and Check sends no write. A change of the server's own metadata is
// none; a deleted store is named missing; a store just made differs in nothing. nats-server keeps
// a consumer of an interest stream at the stream's replicas ("consumer config replicas must match
// interest retention stream's replicas"), so the row of the durable's replicas applies and checks
// the table with ENVOY_CI_REVISIONS at limits retention, where the durable's replicas change alone.
// No row of the table declares a consumer's metadata, so the rows of a durable's declared metadata
// key, held at another value or lacked, apply and check the table with Dispatch's durable declaring
// one (withDurableMetadata).
// A metadata key no row declares whose name holds a newline is one difference too, and the line
// that names it shows the name escaped, on one line.
// A consumer of another kind than the declared pull durable also holds a key the declared durable
// holds at its default, which Check names beside the field: a consumer that is not durable carries
// an inactive threshold, past which the server deletes it, and a push consumer no waiting-request
// limit, which the server gives a pull consumer alone.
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
		limited := *stores[0].Stream
		limited.Retention = nats.LimitsPolicy
		stores[0].Stream = &limited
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
			stores[0] = withDurableMetadata(stores[0])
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

// A drift of a field the table leaves at its default, through which a revision can leave the
// stream unacknowledged or reach Dispatch without its body, is a difference Check names, alone and
// with no write: per-message TTLs on the revisions stream, which let a publisher's Nats-TTL header
// expire a revision no reader has acknowledged; no publish acknowledgement, so a publisher sees
// neither the stored sequence nor a full stream's refusal; an inactive threshold on Dispatch's
// durable, past which nats-server deletes the durable and the interest stream drops every revision
// it held; and headers only on the durable, which delivers each revision without its body.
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

// runCheckRow applies stores to a hub of its own, makes row's change, requires Check of stores to
// name row's difference alone and send no write, and returns that difference, the zero Difference
// where row wants none.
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

// durableMetadataKey is the metadata key withDurableMetadata declares on Dispatch's durable, at
// "declared".
const durableMetadataKey = "envoy.test.declared"

// withDurableMetadata is a copy of row, the revisions row, whose durable, Dispatch's, declares the
// metadata key durableMetadataKey, which no row of the table does.
func withDurableMetadata(row topology.Store) topology.Store {
	row.Consumers = slices.Clone(row.Consumers)
	row.Consumers[0].Config.Metadata = map[string]string{durableMetadataKey: "declared"}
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

// changeKey is what a test compares of a change or a difference: the stream, the consumer and the
// field it names.
type changeKey struct{ stream, consumer, field string }

// changeKeys are the keys of changes, in their order.
func changeKeys(changes []reconcile.Change) []changeKey {
	keys := make([]changeKey, len(changes))
	for i, change := range changes {
		keys[i] = changeKey{change.Stream, change.Consumer, change.Field}
	}
	return keys
}

// differenceKeys are the keys of differences, in their order.
func differenceKeys(differences []reconcile.Difference) []changeKey {
	keys := make([]changeKey, len(differences))
	for i, difference := range differences {
		keys[i] = changeKey{difference.Stream, difference.Consumer, difference.Field}
	}
	return keys
}

// Apply moves each state the admin makes toward the row's declared values: it makes a missing
// durable alone, updates an existing durable in fresh mode, sets a durable's declared metadata key
// that the hub holds at another value, raises a byte limit, removes a planted source, republish or
// mirror, the last in place with every message the mirror copied, and restores the declared
// subjects, returning one change for each field it set; Check then returns nothing.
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
			if got := changeKeys(changes); !slices.Equal(got, row.want) {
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
// and batched publish, which this client sets.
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

// appliedThen is a state that applies stores and then makes change.
func appliedThen(change func(*testing.T, *hub)) func(*testing.T, *hub, []topology.Store) {
	return func(t *testing.T, h *hub, stores []topology.Store) {
		h.applied(t, stores)
		change(t, h)
	}
}

// Each key no row declares that the hub holds at another value than nats-server gives a create
// that omits it is a difference Check names, and Apply moves each such key back to that default,
// one change for each, after which Check names nothing: a stream's atomic and batched publish and a
// durable's pinned-client priority policy with its groups and pinned TTL, which nats.go's legacy
// configuration types have no field for; no publish acknowledgement on the revisions stream; the
// durable's inactive threshold and headers only; and a metadata key of the revisions stream whose
// name holds a newline, which the line of Apply's change shows escaped, on one line. nats-server
// v2.15.1 turns a stream's per-message TTLs on in place but never off (configUpdateCheckLocked,
// server/stream.go:2607-2609), so Apply refuses that key with the server's reason, sends nothing,
// and Check still names it.
func TestApplyMovesAnUndeclaredKeyBackToItsDefault(t *testing.T) {
	t.Parallel()
	const (
		revisions = topology.CIRevisionsStream
		durable   = topology.DispatchCIRevisionsDurable
		measure   = topology.MeasureStream
	)
	measureRow := func(t *testing.T) topology.Store { return rowNamed(t, measure) }
	for _, row := range []struct {
		name string
		// store is the row Apply and Check take, and make makes the state they start from.
		store func(t *testing.T) topology.Store
		make  func(t *testing.T, h *hub, stores []topology.Store)
		// consumer is the consumer whose keys differ, "" for the stream's, and keys are the keys
		// in Check's order.
		consumer string
		keys     []string
		// refusal is nats-server's refusal of the change in place, "" where Apply makes it.
		refusal string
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
			"", []string{"metadata." + forgedMetadataKey}, ""},
		{"per-message TTLs", revisionsRow, appliedThen(updated(revisions, func(c *nats.StreamConfig) { c.AllowMsgTTL = true })),
			"", []string{"allow_msg_ttl"}, "message TTL status can not be disabled"},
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
				watch.requireNone(t, "an apply of a key nats-server does not change in place")
				var refusal *reconcile.Refusal
				if !errors.As(err, &refusal) || (changeKey{refusal.Stream, refusal.Consumer, refusal.Field}) != want[0] || !strings.Contains(refusal.Reason, row.refusal) {
					t.Fatalf("apply returned the error %v, want a refusal of %v quoting nats-server's %q", err, want[0], row.refusal)
				}
				if len(changes) > 0 {
					t.Fatalf("apply returned the changes %v with its refusal, want none", changes)
				}
				if differences := h.check(t, stores); !slices.Equal(differenceKeys(differences), want) {
					t.Fatalf("after the refused apply Check returned %v, want differences of exactly %v", differences, want)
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

// A durable the hub holds as a push consumer differs from its row in its deliver subject, a
// difference Apply refuses, and Apply still sets each field it may set: it updates the ack wait in
// place and keeps the deliver subject.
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

// withoutFreshlyNamed is stores with no declared consumer their creators name afresh in the fresh
// consumer-name mode, for a wait (settle) on what an apply in that mode made, which holds none of
// them.
func withoutFreshlyNamed(stores []topology.Store) []topology.Store {
	bare := slices.Clone(stores)
	for i := range bare {
		bare[i].Consumers = slices.DeleteFunc(slices.Clone(bare[i].Consumers), func(c topology.Consumer) bool { return c.FreshlyNamed })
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

// The fresh-mode apply omits only Dispatch's durable; Check owes it to Dispatch.
// A missing fixed-name durable is a difference, not owed.
func TestApplyMakesNoFreshlyNamedDurableInTheFreshMode(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	changes, err := h.applyIn(t, topology.Declared(), reconcile.FreshNames)
	if err != nil {
		t.Fatalf("the fresh-mode apply: %v", err)
	}
	want := []reconcile.Change{
		{Stream: "ENVOY_CI_REVISIONS"},
		{Stream: "KV_envoy_listener"},
		{Stream: "ENVOY_MEASURE"},
		{Stream: "KV_legion_tasks"},
		{Stream: "KV_envoy_private_projects"},
		{Stream: "ENVOY_CI_EVENTS"},
		{Stream: "ENVOY_CI_EVENTS", Consumer: "clickhouse-ci"},
		{Stream: "ENVOY_INTAKE_DELIVERIES"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-github"},
		{Stream: "ENVOY_INTAKE_DELIVERIES", Consumer: "envoy-intake-slack"},
		{Stream: "OBJ_envoy_intake_bodies"},
		{Stream: "KV_envoy_merge_state"},
		{Stream: "KV_envoy_webhook_redelivery"},
		{Stream: "KV_envoy_presence"},
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("the fresh-mode apply returned %v, want %v", changes, want)
	}
	h.settle(t, withoutFreshlyNamed(topology.Declared()))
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

// In the fresh consumer-name mode Check compares an existing fixed-name durable as in the fixed
// mode, every key of it. Apply reconciles a differing ack wait, a lower limit of deliveries not yet
// acknowledged than the row's, which it raises, and each setting no row declares in place, moving
// each back to the row's value or the server's default and keeping the consumer's creation time and
// every other setting, and Check then reports neither a difference nor an owed consumer.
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
			t.Fatalf("Check in the fresh mode returned the differences %v, want %v, first %v", differences, want, ackWait)
		}

		before, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable)
		if err != nil {
			t.Fatalf("read the durable before Apply: %v", err)
		}
		changes, err := h.applyIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		if err != nil {
			t.Fatalf("Apply in the fresh mode: %v", err)
		}
		wantChange := reconcile.Change{
			Stream: ackWait.Stream, Consumer: ackWait.Consumer, Field: ackWait.Field,
			From: ackWait.Deployed, To: ackWait.Declared,
		}
		if !slices.Equal(changeKeys(changes), want) || changes[0] != wantChange {
			t.Fatalf("Apply in the fresh mode returned %v, want changes of %v, first %v", changes, want, wantChange)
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
		wantConfig.Metadata = maps.Clone(before.Config.Metadata)
		delete(wantConfig.Metadata, "topology-test")
		if !reflect.DeepEqual(after.Config, wantConfig) {
			t.Fatalf("after Apply the durable holds %+v, want the row's ack wait and the server's defaults with every other field kept: %+v", after.Config, wantConfig)
		}
		differences, owed = h.checkIn(t, []topology.Store{revisionsRow(t)}, reconcile.FreshNames)
		if len(differences) > 0 || len(owed) > 0 {
			t.Fatalf("after Apply Check returned differences %v and owed %v, want neither", differences, owed)
		}
	})
}

// deleteBeforeUpdate removes the durable after Apply's read and before forwarding its update, the
// consumer request whose action is "update". The admin's acknowledged delete fixes the order
// without a sleep or a scheduling race.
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

// consumerDoesNotExist is nats-server v2.15.1's error code JSConsumerDoesNotExist, its answer to
// an update of a consumer the hub lacks (server/errors.json).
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
