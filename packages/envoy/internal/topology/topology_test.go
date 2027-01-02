package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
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

func eventsRow(t *testing.T) topology.Store {
	t.Helper()
	return rowNamed(t, topology.CIEventsStream)
}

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

type hub struct {
	cluster *testnats.Cluster
	js      nats.JetStreamContext
	api     reconcile.Requester
	admin   nats.JetStreamContext
	modern  jetstream.JetStream
}

func startHub(t *testing.T) *hub {
	t.Helper()
	return hubOn(t, testnats.LargeFileStoreLimit.StartCluster(t, 3))
}

func hubOn(t *testing.T, cluster *testnats.Cluster) *hub {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			for _, member := range cluster.Servers {
				t.Logf("server %s log:\n%s", member.StoreDir(), member.Log())
			}
		}
	})
	conn := testnats.Connect(t, cluster.Servers[0].URL(), nats.CustomInboxPrefix(natsgrant.TopologyInbox))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	h := &hub{cluster: cluster, js: js, api: conn, admin: jetStreamOn(t, cluster.URL())}
	h.modern = h.modernAdmin(t)
	return h
}

type hubRow struct {
	name string
	run  func(t *testing.T, h *hub)
}

func onHubs(t *testing.T, lanes int, rows []hubRow) {
	t.Helper()
	rows = shuffled(t, rows)
	lanes = min(lanes, len(rows))
	for lane := range lanes {
		t.Run(fmt.Sprintf("hub %d", lane+1), func(t *testing.T) {
			t.Parallel()
			shared := startHub(t)
			for i := lane; i < len(rows); i += lanes {
				t.Run(rows[i].name, func(t *testing.T) {
					shared.clear(t)
					h := *shared
					rows[i].run(t, &h)
				})
			}
		})
	}
}

type declaredRow struct {
	name  string
	store string
	run   func(t *testing.T, h *hub)
}

func onDeclaredHubs(t *testing.T, lanes int, rows []declaredRow) {
	t.Helper()
	rows = shuffled(t, rows)
	lanes = min(lanes, len(rows))
	for lane := range lanes {
		t.Run(fmt.Sprintf("hub %d", lane+1), func(t *testing.T) {
			t.Parallel()
			shared := startHub(t)
			shared.applied(t, topology.Declared())
			unclean := ""
			for i := lane; i < len(rows); i += lanes {
				row := rows[i]
				t.Run(row.name, func(t *testing.T) {
					if unclean != "" {
						t.Fatalf("the hub is not as declared: %s", unclean)
					}
					h := *shared
					if differences := h.check(t, topology.Declared()); len(differences) > 0 {
						unclean = fmt.Sprintf("before the row %q it held %v", row.name, differences)
						t.Fatalf("before the row the hub holds %v, want the declared topology", differences)
					}
					unclean = fmt.Sprintf("the row %q did not leave the hub as declared", row.name)
					t.Cleanup(func() {
						if row.store != "" {
							h.put(t, rowNamed(t, row.store))
						}
						if differences := h.check(t, topology.Declared()); len(differences) > 0 {
							t.Fatalf("after the row the hub holds %v, want the declared topology", differences)
						}
						unclean = ""
					})
					row.run(t, &h)
				})
			}
		})
	}
}

func shuffled[R any](t *testing.T, rows []R) []R {
	t.Helper()
	mode := flag.Lookup("test.shuffle").Value.String()
	if mode == "off" {
		return rows
	}
	seed, err := strconv.ParseInt(mode, 10, 64)
	if err != nil {
		seed = time.Now().UnixNano()
	}
	t.Logf("the rows run on their hubs in the order of shuffle seed %d", seed)
	rows = slices.Clone(rows)
	rand.New(rand.NewPCG(uint64(seed), 0)).Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	return rows
}

func (h *hub) clear(t *testing.T) {
	t.Helper()
	h.cluster.AwaitMetaApplied(t)
	for _, name := range h.streamNames(t) {
		h.deleteStream(t, name)
	}
	if left := h.streamNames(t); len(left) > 0 {
		t.Fatalf("after the clear the hub holds the streams %v, want none", left)
	}
}

func (h *hub) deleteStream(t *testing.T, name string) {
	t.Helper()
	if err := h.admin.DeleteStream(name, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete stream %s: %v", name, err)
	}
	h.cluster.AwaitMetaApplied(t)
	if slices.Contains(h.streamNames(t), name) {
		t.Fatalf("after its delete was answered and applied on every member the hub still lists stream %s", name)
	}
}

func (h *hub) put(t *testing.T, store topology.Store) {
	t.Helper()
	stores := []topology.Store{store}
	_, err := h.apply(t, stores)
	if err != nil && !refusedAlone(err) {
		t.Fatalf("apply %s: %v", store.Name(), err)
	}
	if err != nil || len(h.check(t, stores)) > 0 {
		h.deleteStream(t, store.Name())
		if _, err := h.apply(t, stores); err != nil {
			t.Fatalf("make %s again: %v", store.Name(), err)
		}
	}
	h.cluster.AwaitStreamApplied(t, server.DEFAULT_GLOBAL_ACCOUNT, store.Name())
	h.settle(t, stores)
	if differences := h.check(t, stores); len(differences) > 0 {
		t.Fatalf("after the apply %s holds %v, want it as its row declares", store.Name(), differences)
	}
}

func refusedAlone(err error) bool {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return false
	}
	for _, each := range joined.Unwrap() {
		var refusal *reconcile.Refusal
		if !errors.As(each, &refusal) {
			return false
		}
	}
	return true
}

func (h *hub) streamNames(t *testing.T) []string {
	t.Helper()
	lister := h.modern.StreamNames(testwait.Context(t))
	var names []string
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the hub's streams: %v", err)
	}
	return names
}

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

func (h *hub) apply(t *testing.T, stores []topology.Store) ([]reconcile.Change, error) {
	t.Helper()
	changes, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.Options{MakeMissing: true})
	return slices.DeleteFunc(changes, func(c reconcile.Change) bool { return c.Owed != "" }), err
}

func (h *hub) applied(t *testing.T, stores []topology.Store) []reconcile.Change {
	t.Helper()
	changes, err := h.apply(t, stores)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	h.settle(t, stores)
	return changes
}

func (h *hub) check(t *testing.T, stores []topology.Store) []reconcile.Difference {
	t.Helper()
	differences, err := reconcile.Check(testwait.Context(t), h.api, stores, reconcile.Options{})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return slices.DeleteFunc(differences, func(d reconcile.Difference) bool { return !drifted(d) })
}

// drifted reports whether the hub holds a setting other than the row's, and not only without what a later
// step adds.
func drifted(d reconcile.Difference) bool {
	return d.Owed == "" || slices.Contains([]reconcile.Owing{
		reconcile.OwedSmaller, reconcile.OwedFirstLimit, reconcile.OwedFirstAge, reconcile.OwedNewerRelease,
	}, d.Owing)
}

func (h *hub) settle(t *testing.T, stores []topology.Store) {
	t.Helper()
	for _, store := range stores {
		if store.Unresolved() {
			continue
		}
		config := store.Config()
		h.cluster.AwaitStream(t, store.Name(), strings.TrimSuffix(config.Subjects[0], ">")+"settled")
		for _, consumer := range store.Consumers {
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumerCopies(store, consumer))
		}
	}
}

func consumerCopies(store topology.Store, consumer topology.Consumer) int {
	if consumer.Config.Replicas == 0 {
		return store.Config().Replicas
	}
	return consumer.Config.Replicas
}

func (h *hub) stream(t *testing.T, stream string) nats.StreamConfig {
	t.Helper()
	info, err := h.admin.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info.Config
}

func (h *hub) updateStream(t *testing.T, stream string, change func(*nats.StreamConfig)) {
	t.Helper()
	config := h.stream(t, stream)
	change(&config)
	testnats.UpdateStream(t, h.admin, config)
}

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

func (h *hub) updateConsumer(t *testing.T, stream, consumer string, change func(*nats.ConsumerConfig)) {
	t.Helper()
	config := h.consumer(t, stream, consumer)
	change(&config)
	if _, err := h.admin.UpdateConsumer(stream, &config); err != nil {
		t.Fatalf("update consumer %s on %s: %v", consumer, stream, err)
	}
}

func (h *hub) remakeConsumer(t *testing.T, stream, consumer string, change func(*nats.ConsumerConfig)) {
	t.Helper()
	config := h.consumer(t, stream, consumer)
	sends := 0
	err := testnats.AwaitReply(t, fmt.Sprintf("delete consumer %s on %s", consumer, stream), func(wait time.Duration) error {
		sends++
		return h.admin.DeleteConsumer(stream, consumer, nats.MaxWait(wait))
	})
	if sends > 1 && errors.Is(err, nats.ErrConsumerNotFound) {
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
	h.cluster.AwaitMetaApplied(t)
}

var writeSubjects = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>",
	"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>",
}

type writeWatch struct {
	conn   *nats.Conn
	writes chan *nats.Msg
}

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

func TestASecondApplySendsNoRequest(t *testing.T) {
	t.Parallel()
	onDeclaredHubs(t, 1, []declaredRow{
		{name: "a second apply sends no request", run: func(t *testing.T, h *hub) {
			watch := h.watchWrites(t)
			changes, err := h.apply(t, topology.Declared())
			if err != nil {
				t.Fatalf("the second apply: %v", err)
			}
			watch.requireNone(t, "the second apply")
			if len(changes) > 0 {
				t.Fatalf("the second apply returned %v, want no change", changes)
			}
		}},
	})
}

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

	onDeclaredHubs(t, 1, []declaredRow{
		{name: "each key the hub holds is as its rule says", run: func(t *testing.T, h *hub) {
			for _, store := range topology.Declared() {
				if store.Unresolved() {
					continue
				}
				declared := streamAsCreated(store.CreateConfig().StreamConfig)
				held := h.rawConfig(t, "$JS.API.STREAM.INFO."+store.Name())
				rules := streamRules
				if store.AllowAtomic {
					rules = maps.Clone(streamRules)
					rules["allow_atomic"] = reconcile.Rule{Kind: reconcile.RuleServerDefault, Default: json.RawMessage(`true`)}
				}
				requireRules[nats.StreamConfig](t, describe(store.Name(), ""), held, rules, declared, declared.Metadata)
				for _, consumer := range store.Consumers {
					config := consumerAsCreated(consumer.Config)
					held := h.rawConfig(t, "$JS.API.CONSUMER.INFO."+store.Name()+"."+config.Durable)
					requireRules[nats.ConsumerConfig](t, describe(store.Name(), config.Durable), held, consumerRules, config, config.Metadata)
				}
			}
		}},
	})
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
				case name == topology.StreamIDMetadataKey:
					t.Logf("%s: metadata.%s: the stream's identity, which Apply gives a new stream", what, name)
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

type checkRow struct {
	name                    string
	change                  func(t *testing.T, h *hub)
	stream, consumer, field string
	want                    bool
}

func updated(stream string, change func(*nats.StreamConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) { h.updateStream(t, stream, change) }
}

func remade(stream string, change func(*nats.StreamConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) { h.remakeStream(t, stream, change) }
}

func durableUpdated(change func(*nats.ConsumerConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) {
		h.updateConsumer(t, topology.CIEventsStream, topology.ClickHouseCIDurable, change)
	}
}

func durableRemade(change func(*nats.ConsumerConfig)) func(*testing.T, *hub) {
	return func(t *testing.T, h *hub) {
		h.remakeConsumer(t, topology.CIEventsStream, topology.ClickHouseCIDurable, change)
	}
}

const (
	forgedMetadataKey   = "envoy.test\nforged"
	forgedMetadataField = `metadata."envoy.test\nforged"`
)

// ClickHouse's durable declares no replica count and follows its stream's three copies.
// A consumer that is not durable carries an inactive threshold, past which the server deletes it,
// and a push consumer no waiting-request limit, which the server gives a pull consumer alone.
func TestCheckNamesEachDifferenceAndSendsNoWrite(t *testing.T) {
	t.Parallel()
	const (
		events   = topology.CIEventsStream
		durable  = topology.ClickHouseCIDurable
		listener = "KV_envoy_listener"
		measure  = topology.MeasureStream
		tasks    = "KV_legion_tasks"
		intake   = topology.IntakeDeliveriesStream
	)
	rows := []checkRow{
		{"subjects", updated(intake, func(c *nats.StreamConfig) { c.Subjects = c.Subjects[:2] }), intake, "", "subjects", true},
		{"retention", updated(measure, func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy }), measure, "", "retention", true},
		{"storage", remade(measure, func(c *nats.StreamConfig) { c.Storage = nats.MemoryStorage }), measure, "", "storage", true},
		{"replicas", updated(measure, func(c *nats.StreamConfig) { c.Replicas = 1 }), measure, "", "num_replicas", true},
		{"discard", updated(measure, func(c *nats.StreamConfig) { c.Discard = nats.DiscardOld }), measure, "", "discard", true},
		{"discard new per subject", updated(tasks, func(c *nats.StreamConfig) { c.DiscardNewPerSubject = true }), tasks, "", "discard_new_per_subject", true},
		{"max age, a bucket's TTL", updated(listener, func(c *nats.StreamConfig) { c.MaxAge = 30 * time.Minute }), listener, "", "max_age", true},
		{"max bytes", updated(measure, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 }), measure, "", "max_bytes", true},
		{"max messages", updated(measure, func(c *nats.StreamConfig) { c.MaxMsgs = 1000 }), measure, "", "max_msgs", true},
		{"max messages per subject, a bucket's history", updated(tasks, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }), tasks, "", "max_msgs_per_subject", true},
		{"max message size", updated(measure, func(c *nats.StreamConfig) { c.MaxMsgSize = 1024 }), measure, "", "max_msg_size", true},
		{"duplicate window", updated(events, func(c *nats.StreamConfig) { c.Duplicates = time.Minute }), events, "", "duplicate_window", true},
		{"allow rollup", updated(tasks, func(c *nats.StreamConfig) { c.AllowRollup = false }), tasks, "", "allow_rollup_hdrs", true},
		{"deny delete", remade(tasks, func(c *nats.StreamConfig) { c.DenyDelete = false }), tasks, "", "deny_delete", true},
		{"deny purge", updated(measure, func(c *nats.StreamConfig) { c.DenyPurge = true }), measure, "", "deny_purge", true},
		{"allow direct", updated(listener, func(c *nats.StreamConfig) { c.AllowDirect = false }), listener, "", "allow_direct", true},
		{"mirror direct", updated(measure, func(c *nats.StreamConfig) { c.MirrorDirect = true }), measure, "", "mirror_direct", true},
		{"ack policy", durableRemade(func(c *nats.ConsumerConfig) { c.AckPolicy = nats.AckAllPolicy }), events, durable, "ack_policy", true},
		{"filter subject", durableUpdated(func(c *nats.ConsumerConfig) { c.FilterSubject = "notifications.ci.other.>" }), events, durable, "filter_subject", true},
		{"ack wait", durableUpdated(func(c *nats.ConsumerConfig) { c.AckWait = 2 * time.Minute }), events, durable, "ack_wait", true},
		{"max deliver", durableUpdated(func(c *nats.ConsumerConfig) { c.MaxDeliver = 5 }), events, durable, "max_deliver", true},
		{"consumer replicas", durableUpdated(func(c *nats.ConsumerConfig) { c.Replicas = 1 }), events, durable, "num_replicas", true},
		{"consumer storage", durableRemade(func(c *nats.ConsumerConfig) { c.MemoryStorage = true }), events, durable, "mem_storage", true},
		{"the server's own metadata", updated(events, func(c *nats.StreamConfig) { c.Metadata["_nats.envoy.test"] = "set" }), "", "", "", false},
		{"a deleted store", func(t *testing.T, h *hub) {
			if err := h.admin.DeleteStream(tasks); err != nil {
				t.Fatalf("delete stream %s: %v", tasks, err)
			}
			h.cluster.AwaitMetaApplied(t)
		}, tasks, "", "", true},
		{"a store just made", func(*testing.T, *hub) {}, "", "", "", false},
	}
	var cases []declaredRow
	for _, row := range rows {
		cases = append(cases, declaredRow{name: row.name, store: row.stream, run: func(t *testing.T, h *hub) { checkChanged(t, h, row, topology.Declared()) }})
	}
	cases = append(cases, declaredRow{name: "an undeclared metadata key whose name holds a newline", store: events, run: func(t *testing.T, h *hub) {
		got := checkChanged(t, h, checkRow{"an undeclared metadata key whose name holds a newline", updated(events, func(c *nats.StreamConfig) { c.Metadata[forgedMetadataKey] = "set" }), events, "", "metadata." + forgedMetadataKey, true}, topology.Declared())
		if line := got.String(); strings.Contains(line, "\n") || !strings.Contains(line, forgedMetadataField) {
			t.Fatalf("Check printed %q, want one line that names the key as %s", line, forgedMetadataField)
		}
	}})
	for _, row := range []struct {
		checkRow
		declare func(topology.Store) topology.Store
	}{
		{checkRow{"a declared stream metadata key at another value", updated(events, func(c *nats.StreamConfig) { c.Metadata[streamMetadataKey] = "other" }), events, "", "metadata." + streamMetadataKey, true}, withStreamMetadata},
		{checkRow{"a declared stream metadata key lacked", updated(events, func(c *nats.StreamConfig) { delete(c.Metadata, streamMetadataKey) }), events, "", "metadata." + streamMetadataKey, true}, withStreamMetadata},
		{checkRow{"a declared consumer metadata key at another value", durableUpdated(func(c *nats.ConsumerConfig) { c.Metadata[durableMetadataKey] = "other" }), events, durable, "metadata." + durableMetadataKey, true}, withDurableMetadata},
		{checkRow{"a declared consumer metadata key lacked", durableUpdated(func(c *nats.ConsumerConfig) { delete(c.Metadata, durableMetadataKey) }), events, durable, "metadata." + durableMetadataKey, true}, withDurableMetadata},
	} {
		cases = append(cases, declaredRow{name: row.name, store: events, run: func(t *testing.T, h *hub) {
			h.put(t, row.declare(eventsRow(t)))
			checkChanged(t, h, row.checkRow, declaredWith(t, events, row.declare))
		}})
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
		cases = append(cases, declaredRow{name: row.name, store: events, run: func(t *testing.T, h *hub) {
			durableRemade(row.change)(t, h)
			watch := h.watchWrites(t)
			differences := h.check(t, topology.Declared())
			watch.requireNone(t, "Check")
			want := make([]changeKey, len(row.fields))
			for i, field := range row.fields {
				want[i] = changeKey{events, durable, field}
			}
			if got := differenceKeys(differences); !slices.Equal(got, want) {
				t.Fatalf("Check returned %v, want differences of exactly %v", differences, want)
			}
		}})
	}
	onDeclaredHubs(t, 4, cases)
}

// Per-message TTLs can expire a CI event before ClickHouse has read it.
// Without publish acknowledgements, a publisher sees neither the stored sequence nor a full stream's refusal.
// An inactive threshold lets nats-server delete ClickHouse's durable; headers only omits each event's body.
func TestCheckNamesADriftThroughWhichACIEventIsLostOrReadWithoutItsBody(t *testing.T) {
	t.Parallel()
	const (
		events  = topology.CIEventsStream
		durable = topology.ClickHouseCIDurable
	)
	rows := []checkRow{
		{"per-message TTLs", updated(events, func(c *nats.StreamConfig) { c.AllowMsgTTL = true }), events, "", "allow_msg_ttl", true},
		{"no publish acknowledgement", updated(events, func(c *nats.StreamConfig) { c.NoAck = true }), events, "", "no_ack", true},
		{"inactive threshold", durableUpdated(func(c *nats.ConsumerConfig) { c.InactiveThreshold = time.Hour }), events, durable, "inactive_threshold", true},
		{"headers only", durableUpdated(func(c *nats.ConsumerConfig) { c.HeadersOnly = true }), events, durable, "headers_only", true},
	}
	var cases []hubRow
	for _, row := range rows {
		cases = append(cases, hubRow{row.name, func(t *testing.T, h *hub) {
			stores := []topology.Store{eventsRow(t)}
			h.applied(t, stores)
			checkChanged(t, h, row, stores)
		}})
	}
	onHubs(t, 1, cases)
}

func checkChanged(t *testing.T, h *hub, row checkRow, stores []topology.Store) reconcile.Difference {
	t.Helper()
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

func describe(stream, consumer string) string {
	if consumer == "" {
		return "stream " + stream
	}
	return "consumer " + consumer + " on stream " + stream
}

var measureOrigin = nats.StreamConfig{
	Name: "MEASURE_ORIGIN", Subjects: []string{"measure-origin.>"}, Storage: nats.FileStorage, Replicas: 3,
}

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

func TestCheckNamesASourceAMirrorARepublishOrATransform(t *testing.T) {
	t.Parallel()
	measure := topology.MeasureStream
	var cases []declaredRow
	for _, row := range []struct {
		name, field string
		plant       func(t *testing.T, h *hub)
	}{
		{"a source", "sources", updated(measure, func(c *nats.StreamConfig) {
			c.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
		})},
		{"a mirror", "mirror", func(t *testing.T, h *hub) {
			h.measureMirror(t, 3)
			t.Cleanup(func() { h.deleteStream(t, measureOrigin.Name) })
		}},
		{"a republish", "republish", updated(measure, func(c *nats.StreamConfig) {
			c.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
		})},
		{"a subject transform", "subject_transform", updated(measure, func(c *nats.StreamConfig) {
			c.SubjectTransform = &nats.SubjectTransformConfig{Source: "envoy-measure.>", Destination: "envoy-measure.moved.>"}
		})},
	} {
		cases = append(cases, declaredRow{name: row.name, store: measure, run: func(t *testing.T, h *hub) {
			stores := []topology.Store{rowNamed(t, measure), rowNamed(t, "KV_legion_tasks")}
			row.plant(t, h)
			watch := h.watchWrites(t)
			differences := h.check(t, stores)
			watch.requireNone(t, "Check")
			if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
				return d.Stream == measure && d.Consumer == "" && d.Field == row.field
			}) {
				t.Fatalf("Check returned %v, naming no %s of stream %s", differences, row.field, measure)
			}
		}})
	}
	onDeclaredHubs(t, 2, cases)
}

func withStream(row topology.Store, change func(*nats.StreamConfig)) topology.Store {
	config := *row.Stream
	change(&config)
	row.Stream = &config
	return row
}

func withBucket(row topology.Store, change func(*nats.KeyValueConfig)) topology.Store {
	config := *row.Bucket
	change(&config)
	row.Bucket = &config
	return row
}

func declaredWith(t *testing.T, name string, declare func(topology.Store) topology.Store) []topology.Store {
	t.Helper()
	stores := topology.Declared()
	for i, store := range stores {
		if store.Name() == name {
			stores[i] = declare(store)
			return stores
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return nil
}

const streamMetadataKey = "envoy.test.stream"

func withStreamMetadata(row topology.Store) topology.Store {
	return withStream(row, func(c *nats.StreamConfig) { c.Metadata = map[string]string{streamMetadataKey: "declared"} })
}

const durableMetadataKey = "envoy.test.declared"

func withDurableMetadata(row topology.Store) topology.Store {
	row.Consumers = slices.Clone(row.Consumers)
	row.Consumers[0].Config.Metadata = map[string]string{durableMetadataKey: "declared"}
	return row
}

// A setting whose row would make something smaller, and the first age of a store that has none, are named
// with both values and never sent, and the run passes. A retention that differs is refused instead.
func TestApplyNeverLowersALimitOrAReplicaCount(t *testing.T) {
	const made, named, first, refused = "made", "named", "named as a first age", "refused"
	t.Parallel()
	measure := func(t *testing.T) topology.Store { return rowNamed(t, topology.MeasureStream) }
	listener := func(t *testing.T) topology.Store { return rowNamed(t, "KV_envoy_listener") }
	tasks := func(t *testing.T) topology.Store { return rowNamed(t, "KV_legion_tasks") }
	var cases []hubRow
	for _, row := range []struct {
		name               string
		row                func(t *testing.T) topology.Store
		made               func(*nats.StreamConfig)
		field              string
		deployed, declared string
		outcome            string
		held               func(nats.StreamConfig) string
	}{
		{"byte limit", measure, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 }, "max_bytes", "2097152", "1048576", named,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxBytes) }},
		{"message limit", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.MaxMsgs = 1000 })
		}, func(c *nats.StreamConfig) { c.MaxMsgs = 2000 }, "max_msgs", "2000", "1000", named,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgs) }},
		{"per-subject message limit, a bucket's history", tasks, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 2 }, "max_msgs_per_subject", "2", "1", named,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgsPerSubject) }},
		{"a first per-subject message limit", tasks, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = -1 }, "max_msgs_per_subject", "-1", "1", named,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgsPerSubject) }},
		{"age", listener, func(c *nats.StreamConfig) { c.MaxAge = 30 * time.Minute }, "max_age", "30m0s", "20m0s", named,
			func(c nats.StreamConfig) string { return c.MaxAge.String() }},
		{"a first age", listener, func(c *nats.StreamConfig) { c.MaxAge = 0 }, "max_age", "0s", "20m0s", first,
			func(c nats.StreamConfig) string { return c.MaxAge.String() }},
		{"replica count", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.Replicas = 1 })
		}, func(c *nats.StreamConfig) { c.Replicas = 3 }, "num_replicas", "3", "1", named,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.Replicas) }},
		{"retention", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.Retention = nats.InterestPolicy })
		}, func(c *nats.StreamConfig) { c.Retention = nats.LimitsPolicy }, "retention", "Limits", "Interest", refused,
			func(c nats.StreamConfig) string { return c.Retention.String() }},
		{"control: a byte limit below", measure, func(c *nats.StreamConfig) { c.MaxBytes = 512 << 10 }, "max_bytes", "524288", "1048576", made,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxBytes) }},
		{"control: a message limit below", func(t *testing.T) topology.Store {
			return withStream(measure(t), func(c *nats.StreamConfig) { c.MaxMsgs = 1000 })
		}, func(c *nats.StreamConfig) { c.MaxMsgs = 500 }, "max_msgs", "500", "1000", made,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgs) }},
		{"control: a history below", func(t *testing.T) topology.Store {
			return withBucket(tasks(t), func(c *nats.KeyValueConfig) { c.History = 2 })
		}, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = 1 }, "max_msgs_per_subject", "1", "2", made,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.MaxMsgsPerSubject) }},
		{"control: an age below", listener, func(c *nats.StreamConfig) { c.MaxAge = 10 * time.Minute }, "max_age", "10m0s", "20m0s", made,
			func(c nats.StreamConfig) string { return c.MaxAge.String() }},
		{"control: a duplicate window above, which follows the row both ways", func(t *testing.T) topology.Store {
			row := eventsRow(t)
			row.Consumers = nil
			return row
		}, func(c *nats.StreamConfig) { c.Duplicates = 72 * time.Hour }, "duplicate_window", "72h0m0s", "6h0m0s", made,
			func(c nats.StreamConfig) string { return c.Duplicates.String() }},
		{"control: a replica count below", measure, func(c *nats.StreamConfig) { c.Replicas = 1 }, "num_replicas", "1", "3", made,
			func(c nats.StreamConfig) string { return fmt.Sprint(c.Replicas) }},
	} {
		cases = append(cases, hubRow{row.name, func(t *testing.T, h *hub) {
			store := row.row(t)
			deployed := store.Config()
			row.made(&deployed)
			h.cluster.CreateStream(t, deployed)
			h.cluster.AwaitStream(t, deployed.Name, strings.TrimSuffix(deployed.Subjects[0], ">")+"a")
			stored := uint64(0)
			if store.Bucket != nil && deployed.MaxMsgsPerSubject > 1 {
				for _, value := range []string{"first", "second"} {
					if _, err := h.admin.Publish("$KV."+store.Bucket.Bucket+".key", []byte(value)); err != nil {
						t.Fatalf("put %s: %v", value, err)
					}
					stored++
				}
			}
			watch := h.watchWrites(t)
			changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{store}, reconcile.Options{MakeMissing: true})
			after := h.stream(t, deployed.Name)
			if row.outcome == made {
				if err != nil {
					t.Fatalf("apply: %v", err)
				}
				want := []reconcile.Change{{Stream: deployed.Name, Field: row.field, From: row.deployed, To: row.declared}}
				if !slices.Equal(changes, want) {
					t.Fatalf("apply returned %v, want %v", changes, want)
				}
				if got := row.held(after); got != row.declared {
					t.Fatalf("after the apply %s is %s, want it at %s", row.field, got, row.declared)
				}
				return
			}
			watch.requireNone(t, "an apply that would lower "+row.field)
			line := ""
			if row.outcome == refused {
				var refusal *reconcile.Refusal
				if !errors.As(err, &refusal) || refusal.Stream != deployed.Name || refusal.Field != row.field || refusal.Deployed != row.deployed || refusal.Declared != row.declared || len(changes) > 0 {
					t.Fatalf("apply returned the error %v and the changes %v, want a refusal naming %s, %s, %s and %s alone", err, changes, deployed.Name, row.field, row.deployed, row.declared)
				}
				line = err.Error()
			} else {
				want := reconcile.Change{Stream: deployed.Name, Field: row.field, From: row.deployed, To: row.declared, Owing: reconcile.OwedSmaller}
				if row.outcome == first {
					want.Owing = reconcile.OwedFirstAge
				}
				if err != nil || len(changes) != 1 {
					t.Fatalf("apply returned %v (%v), want %s named alone and no error", changes, err, row.field)
				}
				want.Owed = changes[0].Owed
				if want.Owed == "" || changes[0] != want {
					t.Fatalf("apply returned %+v, want %+v with its reason", changes[0], want)
				}
				line = changes[0].String()
			}
			for _, part := range []string{deployed.Name, row.field, row.deployed, row.declared} {
				if !strings.Contains(line, part) {
					t.Fatalf("apply's line %q does not name %s", line, part)
				}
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
		}})
	}
	onHubs(t, 2, cases)
}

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

func TestApplyUpdatesTowardTheDeclaredValues(t *testing.T) {
	t.Parallel()
	const (
		measure  = topology.MeasureStream
		events   = topology.CIEventsStream
		durable  = topology.ClickHouseCIDurable
		presence = "KV_" + topology.PresenceBucket
		intake   = topology.IntakeDeliveriesStream
	)
	var cases []hubRow
	for _, row := range []struct {
		name  string
		store func(t *testing.T) topology.Store
		kept  bool
		make  func(t *testing.T, h *hub) uint64
		want  []changeKey
	}{
		{"a stream whose durable is missing", eventsRow, false, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, eventsRow(t).Config())
			return 0
		}, []changeKey{{events, durable, ""}}},
		{"a byte limit below and a planted source", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, false, func(t *testing.T, h *hub) uint64 {
			h.cluster.CreateStream(t, rowNamed(t, "KV_legion_tasks").Config())
			made := rowNamed(t, measure).Config()
			made.MaxBytes = 512 << 10
			made.Duplicates = 2 * time.Minute
			made.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "max_bytes"}, {measure, "", "sources"}}},
		{"a planted republish", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, false, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "republish"}}},
		{"a declared republish to another place", func(t *testing.T) topology.Store {
			return withStream(rowNamed(t, measure), func(c *nats.StreamConfig) {
				c.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "measure-copy.>"}
			})
		}, false, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, measure).Config()
			made.RePublish = &nats.RePublish{Source: "envoy-measure.>", Destination: "elsewhere.>"}
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{measure, "", "republish"}}},
		{"a mirror", func(t *testing.T) topology.Store { return rowNamed(t, measure) }, false, func(t *testing.T, h *hub) uint64 {
			h.measureMirror(t, 3)
			return 3
		}, []changeKey{{measure, "", "subjects"}, {measure, "", "duplicate_window"}, {measure, "", "mirror"}}},
		{"a subject it lacks", func(t *testing.T) topology.Store { return rowNamed(t, intake) }, false, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, intake).Config()
			made.Subjects = made.Subjects[:2]
			h.cluster.CreateStream(t, made)
			return 0
		}, []changeKey{{intake, "", "subjects"}, {intake, topology.IntakeGitHubDurable, ""}, {intake, topology.IntakeSlackDurable, ""}}},
		{"a standing bucket that allows roll-ups, with its keys", func(t *testing.T) topology.Store { return rowNamed(t, presence) }, false, func(t *testing.T, h *hub) uint64 {
			made := rowNamed(t, presence).Config()
			made.AllowRollup = true
			made.Metadata[topology.StreamIDMetadataKey] = "standing"
			h.cluster.CreateStream(t, made)
			for _, key := range []string{"ONE", "TWO", "THREE"} {
				if _, err := h.admin.Publish("$KV."+topology.PresenceBucket+"."+key, []byte("stored")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			return 3
		}, []changeKey{{presence, "", "allow_rollup_hdrs"}}},
		{"an existing durable's ack wait", eventsRow, true, func(t *testing.T, h *hub) uint64 {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = 2 * time.Minute })
			return 0
		}, []changeKey{{events, durable, "ack_wait"}}},
		{"a durable's declared metadata key at another value", func(t *testing.T) topology.Store { return withDurableMetadata(eventsRow(t)) }, false, func(t *testing.T, h *hub) uint64 {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.Metadata = map[string]string{durableMetadataKey: "other"} })
			return 0
		}, []changeKey{{events, durable, "metadata." + durableMetadataKey}}},
	} {
		cases = append(cases, hubRow{row.name, func(t *testing.T, h *hub) {
			store := row.store(t)
			stored := row.make(t, h)
			var created time.Time
			if row.kept {
				before, err := h.admin.ConsumerInfo(store.Name(), store.Consumers[0].Config.Durable)
				if err != nil {
					t.Fatalf("read the durable before Apply: %v", err)
				}
				created = before.Created
			}
			changes, err := h.apply(t, []topology.Store{store})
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
			if row.kept {
				after, err := h.admin.ConsumerInfo(store.Name(), store.Consumers[0].Config.Durable)
				if err != nil {
					t.Fatalf("read the durable after Apply: %v", err)
				}
				if !after.Created.Equal(created) {
					t.Fatalf("Apply recreated the durable: created at %s before, %s afterwards", created, after.Created)
				}
			}
			if differences := h.check(t, []topology.Store{store}); len(differences) > 0 {
				t.Fatalf("after the apply Check returned %v, want nothing", differences)
			}
		}})
	}
	onHubs(t, 2, cases)
}

// A smaller value that Apply leaves takes nothing from the rest of its store's update.
func TestApplySetsWhatItMayBesideASmallerValueItLeaves(t *testing.T) {
	t.Parallel()
	onHubs(t, 2, []hubRow{
		{"a stream's byte limit beside its age", func(t *testing.T, h *hub) {
			row := rowNamed(t, "KV_envoy_listener")
			made := row.Config()
			made.MaxBytes, made.MaxAge = row.Config().MaxBytes/2, 2*row.Config().MaxAge
			h.cluster.CreateStream(t, made)
			h.cluster.AwaitStream(t, made.Name, strings.TrimSuffix(made.Subjects[0], ">")+"a")
			changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{MakeMissing: true})
			want := []changeKey{{row.Name(), "", "max_bytes"}, {row.Name(), "", "max_age"}}
			if keys := changeKeys(changes); err != nil || !slices.Equal(keys, want) || changes[0].Owed != "" || changes[1].Owing != reconcile.OwedSmaller {
				t.Fatalf("apply returned %v (%v), want the byte limit raised and the lower age named", changes, err)
			}
			if after := h.stream(t, row.Name()); after.MaxBytes != row.Config().MaxBytes || after.MaxAge != made.MaxAge {
				t.Fatalf("after the apply the byte limit is %d and the age %s, want the row's %d and the hub's %s", after.MaxBytes, after.MaxAge, row.Config().MaxBytes, made.MaxAge)
			}
		}},
		{"a stream's byte limit beside its limit of consumers", func(t *testing.T, h *hub) {
			row := plainRow("CAPPED", 4<<20)
			row.Stream.MaxConsumers = 100
			made := row.Config()
			made.MaxBytes, made.MaxConsumers = 2<<20, 200
			h.cluster.CreateStream(t, made)
			h.cluster.AwaitStream(t, made.Name, "test.CAPPED.a")
			changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{})
			want := []changeKey{{"CAPPED", "", "max_bytes"}, {"CAPPED", "", "max_consumers"}}
			if keys := changeKeys(changes); err != nil || !slices.Equal(keys, want) || changes[0].Owed != "" || changes[1].Owing != reconcile.OwedSmaller {
				t.Fatalf("apply returned %v (%v), want the byte limit raised and the lower limit of consumers named", changes, err)
			}
			if after := h.stream(t, "CAPPED"); after.MaxBytes != 4<<20 || after.MaxConsumers != 200 {
				t.Fatalf("after the apply the byte limit is %d and the limit of consumers %d, want the row's %d and the hub's 200", after.MaxBytes, after.MaxConsumers, 4<<20)
			}
		}},
		{"a consumer's ack wait beside its unacknowledged deliveries", func(t *testing.T, h *hub) {
			row := eventsRow(t)
			reader, pending := row.Consumers[0].Config, 2000
			row.Consumers[0].Config.MaxAckPending = pending / 2
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait, c.MaxAckPending = 2*time.Minute, pending })
			changes, err := reconcile.Apply(testwait.Context(t), h.api, []topology.Store{row}, reconcile.Options{MakeMissing: true})
			want := []changeKey{{row.Name(), reader.Durable, "ack_wait"}, {row.Name(), reader.Durable, "max_ack_pending"}}
			if keys := changeKeys(changes); err != nil || !slices.Equal(keys, want) || changes[0].Owed != "" || changes[1].Owing != reconcile.OwedSmaller {
				t.Fatalf("apply returned %v (%v), want the ack wait set and the lower limit named", changes, err)
			}
			if after := h.consumer(t, row.Name(), reader.Durable); after.MaxAckPending != pending || after.AckWait != reader.AckWait {
				t.Fatalf("after the apply the limit is %d and the ack wait %s, want the hub's %d and the row's %s", after.MaxAckPending, after.AckWait, pending, reader.AckWait)
			}
		}},
	})
}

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

const modernStreamSendWait = 10 * time.Second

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

func appliedThen(change func(*testing.T, *hub)) func(*testing.T, *hub, []topology.Store) {
	return func(t *testing.T, h *hub, stores []topology.Store) {
		h.applied(t, stores)
		change(t, h)
	}
}

// nats.go's legacy configuration types have no fields for atomic or batched publish, or for a
// durable's pinned-client priority policy, groups and pinned TTL.
// nats-server v2.15.1 turns a stream's per-message TTLs on in place but never off
// (configUpdateCheckLocked, server/stream.go:2607-2609).
func TestApplyMovesAnUndeclaredKeyBackToItsDefault(t *testing.T) {
	t.Parallel()
	const (
		events  = topology.CIEventsStream
		durable = topology.ClickHouseCIDurable
		measure = topology.MeasureStream
	)
	measureRow := func(t *testing.T) topology.Store { return rowNamed(t, measure) }
	var cases []hubRow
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
		{"a pinned-client priority policy", eventsRow, func(t *testing.T, h *hub, stores []topology.Store) {
			h.cluster.CreateStream(t, stores[0].Config())
			made := modernConfig[jetstream.ConsumerConfig](t, durable, stores[0].Consumers[0].Config)
			made.PriorityPolicy, made.PriorityGroups, made.PinnedTTL = jetstream.PriorityPolicyPinned, []string{"clickhouse"}, 3*time.Minute
			if _, err := h.modernAdmin(t).CreateConsumer(testwait.Context(t), events, made); err != nil {
				t.Fatalf("make consumer %s on %s: %v", durable, events, err)
			}
			h.settle(t, stores)
		}, durable, []string{"priority_groups", "priority_policy", "priority_timeout"}, ""},
		{"no publish acknowledgement", eventsRow, appliedThen(updated(events, func(c *nats.StreamConfig) { c.NoAck = true })),
			"", []string{"no_ack"}, ""},
		{"an inactive threshold", eventsRow, appliedThen(durableUpdated(func(c *nats.ConsumerConfig) { c.InactiveThreshold = time.Hour })),
			durable, []string{"inactive_threshold"}, ""},
		{"headers only", eventsRow, appliedThen(durableUpdated(func(c *nats.ConsumerConfig) { c.HeadersOnly = true })),
			durable, []string{"headers_only"}, ""},
		{"a metadata key whose name holds a newline", eventsRow, appliedThen(updated(events, func(c *nats.StreamConfig) { c.Metadata[forgedMetadataKey] = "set" })),
			"", []string{"metadata." + forgedMetadataKey}, ""},
		{"per-message TTLs", eventsRow, appliedThen(updated(events, func(c *nats.StreamConfig) { c.AllowMsgTTL = true })),
			"", []string{"allow_msg_ttl"}, "message TTL status can not be disabled"},
	} {
		cases = append(cases, hubRow{row.name, func(t *testing.T, h *hub) {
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
		}})
	}
	onHubs(t, 2, cases)
}

func TestApplyRefusesThePushDurablesDeliverSubject(t *testing.T) {
	t.Parallel()
	const (
		events  = topology.CIEventsStream
		durable = topology.ClickHouseCIDurable
		deliver = "envoy-test.deliver"
	)
	h := startHub(t)
	h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait, c.DeliverSubject = 2*time.Minute, deliver })
	changes, err := h.apply(t, []topology.Store{eventsRow(t)})
	var refusal *reconcile.Refusal
	if !errors.As(err, &refusal) || refusal.Stream != events || refusal.Consumer != durable || refusal.Field != "deliver_subject" {
		t.Fatalf("apply returned the error %v, want a refusal of the deliver_subject of %s", err, describe(events, durable))
	}
	want := []reconcile.Change{{Stream: events, Consumer: durable, Field: "ack_wait", From: "2m0s", To: "1m0s"}}
	if !slices.Equal(changes, want) {
		t.Fatalf("apply returned %v, want exactly %v", changes, want)
	}
	if after := h.consumer(t, events, durable); after.DeliverSubject != deliver || after.AckWait != time.Minute {
		t.Fatalf("after the apply the durable delivers to %q with ack wait %s, want %q kept and the row's 1m0s", after.DeliverSubject, after.AckWait, deliver)
	}
}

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

func (h *hub) durableMade(t *testing.T, change func(*nats.ConsumerConfig)) {
	t.Helper()
	row := eventsRow(t)
	h.cluster.CreateStream(t, row.Config())
	config := row.Consumers[0].Config
	change(&config)
	if _, err := h.admin.AddConsumer(topology.CIEventsStream, &config); err != nil {
		t.Fatalf("make consumer %s on %s: %v", config.Durable, topology.CIEventsStream, err)
	}
	h.settle(t, []topology.Store{row})
}

func TestCheckComparesEveryKeyOfAnExistingDurableAndApplyUpdatesItInPlace(t *testing.T) {
	t.Parallel()
	const (
		events  = topology.CIEventsStream
		durable = topology.ClickHouseCIDurable
	)
	var cases []hubRow
	cases = append(cases, hubRow{"the row's settings", func(t *testing.T, h *hub) {
		h.durableMade(t, func(*nats.ConsumerConfig) {})
		watch := h.watchWrites(t)
		differences := h.check(t, []topology.Store{eventsRow(t)})
		watch.requireNone(t, "Check")
		if len(differences) > 0 {
			t.Fatalf("Check returned the differences %v, want none", differences)
		}
	}}, hubRow{"an ack wait of 2 minutes, a lower limit of unacknowledged deliveries and settings no row declares", func(t *testing.T, h *hub) {
		h.durableMade(t, func(c *nats.ConsumerConfig) {
			c.AckWait = 2 * time.Minute
			c.Description = "moved back through an in-place update"
			c.MaxAckPending = 23
			c.MaxRequestBatch, c.MaxRequestMaxBytes = 31, 4096
			c.MaxRequestExpires = time.Minute
			c.HeadersOnly = true
			c.Metadata = map[string]string{"topology-test": "moved back"}
		})
		watch := h.watchWrites(t)
		differences := h.check(t, []topology.Store{eventsRow(t)})
		watch.requireNone(t, "Check")
		ackWait := reconcile.Difference{
			Stream: events, Consumer: durable,
			Field: "ack_wait", Declared: "1m0s", Deployed: "2m0s",
		}
		var want []changeKey
		for _, field := range []string{"ack_wait", "max_ack_pending", "description", "headers_only", "max_batch", "max_bytes", "max_expires", "metadata.topology-test"} {
			want = append(want, changeKey{events, durable, field})
		}
		if !slices.Equal(differenceKeys(differences), want) || differences[0] != ackWait {
			t.Fatalf("Check returned the differences %v, want %v, first %v", differences, want, ackWait)
		}

		before, err := h.admin.ConsumerInfo(events, durable)
		if err != nil {
			t.Fatalf("read the durable before Apply: %v", err)
		}
		changes, err := h.apply(t, []topology.Store{eventsRow(t)})
		if err != nil {
			t.Fatalf("Apply: %v", err)
		}
		wantChange := reconcile.Change{
			Stream: ackWait.Stream, Consumer: ackWait.Consumer, Field: ackWait.Field,
			From: ackWait.Deployed, To: ackWait.Declared,
		}
		if !slices.Equal(changeKeys(changes), want) || changes[0] != wantChange {
			t.Fatalf("Apply returned %v, want changes of %v, first %v", changes, want, wantChange)
		}
		after, err := h.admin.ConsumerInfo(events, durable)
		if err != nil {
			t.Fatalf("read the durable after Apply: %v", err)
		}
		if !after.Created.Equal(before.Created) {
			t.Fatalf("Apply recreated the durable: created at %s before, %s afterwards", before.Created, after.Created)
		}
		row := eventsRow(t).Consumers[0].Config
		wantConfig := before.Config
		wantConfig.AckWait, wantConfig.MaxAckPending = row.AckWait, row.MaxAckPending
		wantConfig.Description, wantConfig.HeadersOnly = "", false
		wantConfig.MaxRequestBatch, wantConfig.MaxRequestMaxBytes, wantConfig.MaxRequestExpires = 0, 0, 0
		wantConfig.Metadata = maps.Clone(before.Config.Metadata)
		delete(wantConfig.Metadata, "topology-test")
		if !reflect.DeepEqual(after.Config, wantConfig) {
			t.Fatalf("after Apply the durable holds %+v, want the row's ack wait and limit of unacknowledged deliveries and the server's defaults with every other field kept: %+v", after.Config, wantConfig)
		}
		if differences := h.check(t, []topology.Store{eventsRow(t)}); len(differences) > 0 {
			t.Fatalf("after Apply Check returned %v, want nothing", differences)
		}
	}})
	onHubs(t, 1, cases)
}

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

func TestAConsumerUpdateDoesNotRecreateALostDurable(t *testing.T) {
	t.Parallel()
	const (
		events  = topology.CIEventsStream
		durable = topology.ClickHouseCIDurable
	)
	h := startHub(t)
	h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = 2 * time.Minute })
	hook := &deleteBeforeUpdate{Requester: h.api, admin: h.admin}
	h.api = hook
	stores := []topology.Store{eventsRow(t)}
	changes, err := h.apply(t, stores)
	if !hook.called {
		t.Errorf("Apply never sent the update-only request: changes %v, error %v", changes, err)
	}
	var refused *reconcile.APIError
	if !errors.As(err, &refused) || refused.ErrCode != consumerDoesNotExist || !strings.Contains(err.Error(), durable) ||
		!strings.Contains(err.Error(), "vanished") || !strings.Contains(err.Error(), "nothing was made under its name") {
		t.Errorf("Apply returned %v, want the vanished-consumer error naming %s and saying nothing was made under its name", err, durable)
	}
	if len(changes) > 0 {
		t.Errorf("Apply returned changes %v for a vanished durable, want none", changes)
	}
	h.cluster.AwaitMetaApplied(t)
	if consumers := h.consumersOn(t, events); len(consumers) > 0 {
		t.Errorf("after Apply the stream holds consumers %v, want none", consumers)
	}
	want := []reconcile.Difference{{Stream: events, Consumer: durable}}
	if differences := h.check(t, stores); !slices.Equal(differences, want) {
		t.Errorf("after Apply Check returned %v, want exactly %v", differences, want)
	}
}

// Apply and Check must leave an existing ENVOY_CI_REVISIONS stream alone; ClearLeftover alone
// deletes one that was never used. Apply makes the declared stores beside it. Check reports no
// difference, and a second apply sends no writes. The old stream keeps its configuration, messages
// and durable.
func TestTheTopologyCheckLeavesAStreamTheTableNoLongerDeclares(t *testing.T) {
	t.Parallel()
	const stored = 3
	listed := topology.Retired()[0]
	retired := nats.StreamConfig{
		Name:       listed.Name,
		Subjects:   []string{"envoy.ci.revisions.>"},
		Retention:  nats.InterestPolicy,
		Storage:    nats.FileStorage,
		Replicas:   listed.Replicas,
		Discard:    nats.DiscardNew,
		MaxAge:     0,
		Duplicates: 2 * time.Minute,
		MaxBytes:   listed.MaxBytes,
		Metadata: map[string]string{
			"envoy.topology.version": "1",
			"envoy.topology.inputs":  "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
		},
	}
	reader := nats.ConsumerConfig{
		Durable:       listed.Consumers[0],
		AckPolicy:     nats.AckExplicitPolicy,
		FilterSubject: "envoy.ci.revisions.>",
		AckWait:       2 * time.Minute,
		Replicas:      3,
	}
	prefix := strings.TrimSuffix(retired.Subjects[0], ">")
	h := startHub(t)
	h.cluster.CreateStream(t, retired)
	h.cluster.AwaitStream(t, retired.Name, prefix+"settled")
	if _, err := h.admin.AddConsumer(retired.Name, &reader); err != nil {
		t.Fatalf("make consumer %s on %s: %v", reader.Durable, retired.Name, err)
	}
	testnats.AwaitConsumerCopies(t, h.admin, retired.Name, reader.Durable, reader.Replicas)
	for n := 1; n <= stored; n++ {
		if _, err := h.admin.Publish(fmt.Sprintf("%sexample.widgets.%d", prefix, n), fmt.Appendf(nil, "message %d", n)); err != nil {
			t.Fatalf("publish message %d to %s: %v", n, retired.Name, err)
		}
	}
	before, err := h.admin.StreamInfo(retired.Name)
	if err != nil {
		t.Fatalf("read stream %s: %v", retired.Name, err)
	}
	if before.State.Msgs != stored {
		t.Fatalf("%s holds %d messages before the apply, want the %d published", retired.Name, before.State.Msgs, stored)
	}
	beforeReader, err := h.admin.ConsumerInfo(retired.Name, reader.Durable)
	if err != nil {
		t.Fatalf("read consumer %s on %s: %v", reader.Durable, retired.Name, err)
	}

	changes := h.applied(t, topology.Declared())
	if slices.ContainsFunc(changes, func(c reconcile.Change) bool { return c.Stream == retired.Name }) {
		t.Fatalf("the apply returned %v, a change of %s, which the table does not declare", changes, retired.Name)
	}
	watch := h.watchWrites(t)
	if differences := h.check(t, topology.Declared()); len(differences) > 0 {
		t.Fatalf("Check returned %v, want nothing", differences)
	}
	changes, err = h.apply(t, topology.Declared())
	if err != nil || len(changes) > 0 {
		t.Fatalf("the second apply returned changes %v and error %v, want neither", changes, err)
	}
	watch.requireNone(t, "Check and the second apply")

	after, err := h.admin.StreamInfo(retired.Name)
	if err != nil {
		t.Fatalf("read stream %s after the applies: %v", retired.Name, err)
	}
	if !reflect.DeepEqual(after.Config, before.Config) {
		t.Fatalf("after the applies %s holds %+v, want its configuration kept: %+v", retired.Name, after.Config, before.Config)
	}
	if after.State.Msgs != before.State.Msgs {
		t.Fatalf("after the applies %s holds %d messages, want the %d it held", retired.Name, after.State.Msgs, before.State.Msgs)
	}
	afterReader, err := h.admin.ConsumerInfo(retired.Name, reader.Durable)
	if err != nil {
		t.Fatalf("read consumer %s on %s after the applies: %v", reader.Durable, retired.Name, err)
	}
	if !afterReader.Created.Equal(beforeReader.Created) || !reflect.DeepEqual(afterReader.Config, beforeReader.Config) {
		t.Fatalf("after the applies %s holds %+v created at %s, want %+v created at %s kept", reader.Durable, afterReader.Config, afterReader.Created, beforeReader.Config, beforeReader.Created)
	}
}
