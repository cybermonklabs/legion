package topology_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// sourceHub is a lone server holding the rows of a consumer source (testnats.SourceRows): conn is
// the topology service's connection, as the user topology under its grant built from the rows
// (natsgrant.TopologyPublish) on its own inbox prefix, so the grant's literal first epoch consumer
// is what admits the apply's create and read; admin is the test's own connection, under no grant,
// through which it plants the state a row starts from and reads what the apply left.
type sourceHub struct {
	rows        []topology.Store
	conn, admin *nats.Conn
	js          nats.JetStreamContext
}

// startSourceHub starts a sourceHub.
func startSourceHub(t *testing.T) *sourceHub {
	t.Helper()
	rows := testnats.SourceRows(1)
	adminSeed, adminKey := testnats.User(t)
	topologySeed, topologyKey := testnats.User(t)
	grant := natsgrant.Topology()
	grant.Publish = natsgrant.TopologyPublish(rows)
	config := testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: topologyKey, Publish: grant.Publish, Subscribe: grant.Subscribe, PublishDeny: grant.PublishDeny},
	)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	conn := testnats.Connect(t, url, testnats.SeedOption(t, topologySeed), nats.CustomInboxPrefix(natsgrant.TopologyInbox))
	admin := testnats.Connect(t, url, testnats.SeedOption(t, adminSeed))
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return &sourceHub{rows: rows, conn: conn, admin: admin, js: js}
}

// source is the destination row's consumer source.
func (h *sourceHub) source() topology.ConsumerSource { return *h.rows[1].ConsumerSource }

// apply applies the rows through conn.
func (h *sourceHub) apply(t *testing.T, conn *nats.Conn) ([]reconcile.Change, error) {
	t.Helper()
	return reconcile.Apply(testwait.Context(t), conn, h.rows, reconcile.FixedNames)
}

// check checks the hub against the rows through conn, failing t on an error.
func (h *sourceHub) check(t *testing.T, conn *nats.Conn) []reconcile.Difference {
	t.Helper()
	differences, _, err := reconcile.Check(testwait.Context(t), conn, h.rows, reconcile.FixedNames)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	return differences
}

// info is the admin's read of stream whole (streamset.Info), its sources with their consumers.
func (h *sourceHub) info(t *testing.T, stream string) streamset.Info {
	t.Helper()
	var info streamset.Info
	if err := streamset.StreamAPI(testwait.Context(t), h.admin, "INFO", stream, nil, &info); err != nil {
		t.Fatalf("read stream %s: %v", stream, err)
	}
	return info
}

// sources are the destination's sources as the server holds them.
func (h *sourceHub) sources(t *testing.T) []topology.WireSource {
	t.Helper()
	return h.info(t, testnats.SourceDestination).ConfigSources
}

// setSources has the admin update the destination with sources in place of its own, every other
// setting kept.
func (h *sourceHub) setSources(t *testing.T, sources []topology.WireSource) {
	t.Helper()
	info := h.info(t, testnats.SourceDestination)
	update := info.UpdateConfig(info.Config)
	update.Sources = sources
	if err := streamset.StreamAPI(testwait.Context(t), h.admin, "UPDATE", testnats.SourceDestination, update, nil); err != nil {
		t.Fatalf("set the sources of %s: %v", testnats.SourceDestination, err)
	}
}

// makeConsumer has the admin make config on the origin with one durable create.
func (h *sourceHub) makeConsumer(t *testing.T, config nats.ConsumerConfig) {
	t.Helper()
	body, err := json.Marshal(reconcile.ConsumerRequest{Stream: testnats.SourceOrigin, Config: config, Action: "create"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := h.admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.DURABLE.CREATE."+testnats.SourceOrigin+"."+config.Durable, body)
	if err != nil {
		t.Fatalf("make consumer %s: %v", config.Durable, err)
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		t.Fatalf("make consumer %s: %s", config.Durable, reply.Data)
	}
}

// consumers are the origin's consumers of the source's prefix by name, as the admin reads them:
// the consumer the server makes for a planted source of its own is no row's.
func (h *sourceHub) consumers(t *testing.T) map[string]nats.ConsumerConfig {
	t.Helper()
	consumers := map[string]nats.ConsumerConfig{}
	for info := range h.js.Consumers(testnats.SourceOrigin) {
		if strings.HasPrefix(info.Name, testnats.SourceConsumerPrefix) {
			consumers[info.Name] = info.Config
		}
	}
	return consumers
}

// requireFirstEpoch fails t unless the hub holds the first epoch's source on the destination and
// the first epoch's consumer on the origin in the declared shape, started at sequence 1.
func (h *sourceHub) requireFirstEpoch(t *testing.T) {
	t.Helper()
	source := h.source()
	if got, want := h.sources(t), []topology.WireSource{source.Source(1)}; !jsonEqual(t, got, want) {
		t.Fatalf("the destination holds sources %s, want %s", jsonText(t, got), jsonText(t, want))
	}
	consumers := h.consumers(t)
	consumer, ok := consumers[source.ConsumerName(1)]
	if !ok {
		t.Fatalf("the origin holds consumers %v, not %s", slices.Sorted(maps.Keys(consumers)), source.ConsumerName(1))
	}
	if consumer.OptStartSeq != 1 || consumer.DeliverPolicy != nats.DeliverByStartSequencePolicy {
		t.Fatalf("the first epoch's consumer delivers by %v from %d, want by start sequence from 1", consumer.DeliverPolicy, consumer.OptStartSeq)
	}
	if findings := source.JudgeConsumers(1, consumers, 1); len(findings) > 0 {
		t.Fatalf("the first epoch's consumer is not the declared shape: %v", findings)
	}
	if !slices.Equal(consumer.FilterSubjects, source.Filters()) || consumer.AckPolicy != nats.AckFlowControlPolicy || !consumer.FlowControl {
		t.Fatalf("the first epoch's consumer filters %v with ack policy %s and flow control %t", consumer.FilterSubjects, consumer.AckPolicy, consumer.FlowControl)
	}
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	return jsonText(t, a) == jsonText(t, b)
}

// On a hub with neither stream, the topology service's apply, under the grant built from the rows,
// makes the origin, the destination, the first epoch's consumer on the origin in the declared shape
// at sequence 1, and the destination's source through it, one change each, in that order. A put to
// the origin's head key and to its sync key lands in the destination under the transformed
// subjects, with a Nats-Stream-Source header naming the origin, and a put to another key lands
// nowhere: the consumer has nothing pending once both are in. Check then finds nothing and a second
// apply changes nothing. On a hub whose destination is there before its origin and its source, as
// the notification stream is before the bucket, the apply makes the origin, the consumer and the
// source.
func TestApplyMakesADeclaredConsumerSource(t *testing.T) {
	t.Parallel()
	t.Run("on a hub with neither stream", func(t *testing.T) {
		t.Parallel()
		h := startSourceHub(t)
		changes, err := h.apply(t, h.conn)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		source := h.source()
		want := []changeKey{
			{testnats.SourceOrigin, "", ""}, {testnats.SourceDestination, "", ""},
			{testnats.SourceOrigin, source.ConsumerName(1), ""}, {testnats.SourceDestination, "", topology.SettingSources},
		}
		if got := changeKeys(changes); !slices.Equal(got, want) {
			t.Fatalf("apply returned %v, want changes of %v", changes, want)
		}
		h.requireFirstEpoch(t)

		kv, err := h.js.KeyValue(testnats.SourceOriginBucket)
		if err != nil {
			t.Fatalf("open the origin bucket: %v", err)
		}
		for _, key := range []string{"h.alpha.beta", "h.sync", "other"} {
			if _, err := kv.Put(key, []byte(key)); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
		}
		testwait.Until(t, "the destination to hold the head and sync records", func() (string, bool) {
			info := h.info(t, testnats.SourceDestination)
			return fmt.Sprintf("%d messages", info.State.Msgs), info.State.Msgs >= 2
		})
		for seq, subject := range map[uint64]string{1: "test.context.alpha.beta", 2: "test.context.sync"} {
			msg, err := h.js.GetMsg(testnats.SourceDestination, seq)
			if err != nil {
				t.Fatalf("read message %d of the destination: %v", seq, err)
			}
			if msg.Subject != subject || !strings.Contains(msg.Header.Get("Nats-Stream-Source"), testnats.SourceOrigin) {
				t.Fatalf("message %d of the destination is on %q with Nats-Stream-Source %q, want %q from %s", seq, msg.Subject, msg.Header.Get("Nats-Stream-Source"), subject, testnats.SourceOrigin)
			}
		}
		consumer, err := h.js.ConsumerInfo(testnats.SourceOrigin, source.ConsumerName(1))
		if err != nil {
			t.Fatalf("read the first epoch's consumer: %v", err)
		}
		if consumer.NumPending != 0 {
			t.Fatalf("the first epoch's consumer has %d pending, want none: the other key is no filter's", consumer.NumPending)
		}
		if info := h.info(t, testnats.SourceDestination); info.State.Msgs != 2 {
			t.Fatalf("the destination holds %d messages, want the head's and the sync's alone", info.State.Msgs)
		}

		if differences := h.check(t, h.conn); len(differences) > 0 {
			t.Fatalf("after the apply Check returned %v, want nothing", differences)
		}
		changes, err = h.apply(t, h.conn)
		if err != nil || len(changes) > 0 {
			t.Fatalf("a second apply returned %v, %v, want nothing", changes, err)
		}
	})
	t.Run("on a hub whose destination is there without its source", func(t *testing.T) {
		t.Parallel()
		h := startSourceHub(t)
		testnats.CreateStreamOn(t, h.admin, h.rows[1].Config())
		changes, err := h.apply(t, h.conn)
		if err != nil {
			t.Fatalf("apply: %v", err)
		}
		source := h.source()
		want := []changeKey{
			{testnats.SourceOrigin, "", ""},
			{testnats.SourceOrigin, source.ConsumerName(1), ""}, {testnats.SourceDestination, "", topology.SettingSources},
		}
		if got := changeKeys(changes); !slices.Equal(got, want) {
			t.Fatalf("apply returned %v, want changes of %v", changes, want)
		}
		h.requireFirstEpoch(t)
		if differences := h.check(t, h.conn); len(differences) > 0 {
			t.Fatalf("after the apply Check returned %v, want nothing", differences)
		}
	})
}

// atSecondEpoch moves the hub, applied, to the second epoch, as a restore of the destination would:
// the second epoch's consumer in the declared shape, started after the origin's last message, and
// the destination's source through it. The first epoch's consumer stays, a leftover.
func (h *sourceHub) atSecondEpoch(t *testing.T) {
	t.Helper()
	if _, err := h.apply(t, h.admin); err != nil {
		t.Fatalf("apply: %v", err)
	}
	source := h.source()
	h.makeConsumer(t, source.Consumer(2, h.info(t, testnats.SourceOrigin).State.LastSeq+1, 1))
	h.setSources(t, []topology.WireSource{source.Source(2)})
}

// sourceWith is the second epoch's source with change made.
func sourceWith(source topology.ConsumerSource, change func(*topology.WireSource)) topology.WireSource {
	declared := source.Source(2)
	change(&declared)
	return declared
}

// At the second epoch, with the first epoch's consumer left on the origin, Check finds nothing and
// Apply changes nothing, and each leaves the source, the second epoch's consumer and the leftover
// as they were. Each row then plants one wrong case of the source on its own hub, and Check names
// it, by the stream, or the origin and its consumer, and the field, while Apply refuses it and
// changes nothing: the destination keeps its sources and the origin its consumers. The rows: no
// source (which Apply adds instead, TestApplyMakesADeclaredConsumerSource), another origin,
// consumer, deliver subject or transform, a source of its own filter subject or start, a second
// source, the second epoch's consumer in another shape, and no second epoch's consumer, which
// Apply does not make. Check reads the source's epoch's consumer alone, so a consumer above the
// epoch is the census's row (infra/streams). Each row runs as the test's admin: the topology
// service's grant names the first epoch's consumer alone.
func TestCheckAndApplyJudgeADeclaredConsumerSource(t *testing.T) {
	t.Parallel()
	t.Run("the declared source at the second epoch", func(t *testing.T) {
		t.Parallel()
		h := startSourceHub(t)
		h.atSecondEpoch(t)
		sources, consumers := h.sources(t), h.consumers(t)
		if differences := h.check(t, h.admin); len(differences) > 0 {
			t.Fatalf("Check returned %v, want nothing", differences)
		}
		if changes, err := h.apply(t, h.admin); err != nil || len(changes) > 0 {
			t.Fatalf("apply returned %v, %v, want nothing", changes, err)
		}
		if !jsonEqual(t, h.sources(t), sources) || !jsonEqual(t, h.consumers(t), consumers) {
			t.Fatalf("the apply changed the source %s or the consumers %v", jsonText(t, h.sources(t)), slices.Sorted(maps.Keys(h.consumers(t))))
		}
		if _, ok := consumers[h.source().ConsumerName(1)]; !ok {
			t.Fatalf("the leftover of the first epoch is gone: %v", slices.Sorted(maps.Keys(consumers)))
		}
	})
	other := "$KV." + testnats.SourceOriginBucket + ".other"
	for _, row := range []struct {
		name            string
		plant           func(t *testing.T, h *sourceHub)
		stream, durable string
		field           string
		applyAdds       bool
	}{
		{"no source", func(t *testing.T, h *sourceHub) { h.setSources(t, nil) }, testnats.SourceDestination, "", topology.SettingSources, true},
		{"another origin", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{sourceWith(h.source(), func(s *topology.WireSource) { s.Name = "KV_envoy_test_other" })})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"another consumer", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{sourceWith(h.source(), func(s *topology.WireSource) { s.Consumer.Name = "other_2" })})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"another deliver subject", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{sourceWith(h.source(), func(s *topology.WireSource) { s.Consumer.DeliverSubject = testnats.SourceDeliverPrefix + ".9" })})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"another transform", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{sourceWith(h.source(), func(s *topology.WireSource) {
				s.SubjectTransforms[1].Destination = "test.context.moved"
			})})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"a filter of its own", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{{StreamSource: nats.StreamSource{Name: testnats.SourceOrigin, FilterSubject: "$KV." + testnats.SourceOriginBucket + ".h.sync"}}})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"a start of its own", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{{StreamSource: nats.StreamSource{Name: testnats.SourceOrigin, OptStartSeq: 5, SubjectTransforms: h.source().Transforms}}})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"a second source", func(t *testing.T, h *sourceHub) {
			h.setSources(t, []topology.WireSource{h.source().Source(2), {StreamSource: nats.StreamSource{
				Name: testnats.SourceOrigin, SubjectTransforms: []nats.SubjectTransformConfig{{Source: other, Destination: "test.context.other"}},
			}}})
		}, testnats.SourceDestination, "", topology.SettingSources, false},
		{"another consumer shape", func(t *testing.T, h *sourceHub) {
			config := h.consumers(t)[h.source().ConsumerName(2)]
			config.MaxAckPending = 500
			if _, err := h.js.UpdateConsumer(testnats.SourceOrigin, &config); err != nil {
				t.Fatalf("update the second epoch's consumer: %v", err)
			}
		}, testnats.SourceOrigin, testnats.SourceConsumerPrefix + "2", "max_ack_pending", false},
		{"no consumer of the epoch", func(t *testing.T, h *sourceHub) {
			if err := h.js.DeleteConsumer(testnats.SourceOrigin, h.source().ConsumerName(2)); err != nil {
				t.Fatalf("delete the second epoch's consumer: %v", err)
			}
		}, testnats.SourceOrigin, testnats.SourceConsumerPrefix + "2", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startSourceHub(t)
			h.atSecondEpoch(t)
			row.plant(t, h)
			sources, consumers := h.sources(t), h.consumers(t)
			named := func(d reconcile.Difference) bool {
				return d.Stream == row.stream && d.Consumer == row.durable && d.Field == row.field
			}
			if differences := h.check(t, h.admin); !slices.ContainsFunc(differences, named) {
				t.Fatalf("Check returned %v, naming no %q of %s", differences, row.field, describe(row.stream, row.durable))
			}
			if row.applyAdds {
				return
			}
			changes, err := h.apply(t, h.admin)
			if len(changes) > 0 {
				t.Fatalf("apply changed %v", changes)
			}
			if !strings.Contains(fmt.Sprint(err), describeRefusal(row.stream, row.durable, row.field)) {
				t.Fatalf("apply returned %v, refusing no %q of %s", err, row.field, describe(row.stream, row.durable))
			}
			if !jsonEqual(t, h.sources(t), sources) || !jsonEqual(t, h.consumers(t), consumers) {
				t.Fatalf("the apply changed the sources to %s or the consumers to %v", jsonText(t, h.sources(t)), slices.Sorted(maps.Keys(h.consumers(t))))
			}
		})
	}
}

// describeRefusal is how a refusal of field of the stream, or of its consumer, begins.
func describeRefusal(stream, consumer, field string) string {
	if field == "" {
		return reconcile.Difference{Stream: stream, Consumer: consumer}.String()
	}
	return describe(stream, consumer) + ": " + field + " is "
}
