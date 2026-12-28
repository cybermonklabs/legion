package envoyload

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestConsumerSamplerCountsOnlyObservedReadingServices(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"api", "jsz"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			options := &natsserver.Options{
				Host: "127.0.0.1", Port: -1, HTTPHost: "127.0.0.1", HTTPPort: -1,
				JetStream: true, StoreDir: t.TempDir(), NoSigs: true, NoLog: true,
			}
			server, err := natsserver.NewServer(options)
			if err != nil {
				t.Fatal(err)
			}
			go server.Start()
			t.Cleanup(server.Shutdown)
			if !workloadTestServerReady(t, server) {
				t.Fatal("NATS did not become ready")
			}
			monitor := server.MonitorAddr()
			if monitor == nil {
				t.Fatal("NATS has no monitoring listener")
			}
			conn, err := nats.Connect(server.ClientURL(), nats.NoReconnect())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}, nats.Context(ctx)); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"service-reading", "service-unread", bus.RetentionDurable} {
				if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
					Durable: name, FilterSubject: "notifications.github.>", AckPolicy: nats.AckExplicitPolicy,
				}, nats.Context(ctx)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "envoy_sessions"}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddConsumer("KV_envoy_sessions", &nats.ConsumerConfig{Durable: "service-bucket", AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx)); err != nil {
				t.Fatal(err)
			}
			sub, err := js.PullSubscribe("notifications.github.>", "service-reading", nats.Bind(bus.Stream, "service-reading"))
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			const subject = "notifications.github.acme.widgets.push"
			ack, err := js.Publish(subject, []byte(`{"event_id":"service-census"}`), nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			stored, err := js.GetMsg(bus.Stream, ack.Sequence, nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			messages, err := sub.Fetch(1, nats.Context(ctx))
			if err != nil || len(messages) != 1 {
				t.Fatalf("service fetch = %d messages, %v", len(messages), err)
			}
			if err := messages[0].AckSync(nats.Context(ctx)); err != nil {
				t.Fatal(err)
			}
			work := newLoadWorkload(&ObserverContext{Recorder: startedRecorder(t, newMemoryStore(), "service-census-sampler", "pod-1", time.Now().UTC(), ExecutorLoad)}, WorkloadRuntimeOptions{
				SampleInterval: 10 * time.Second,
				Servers:        []WorkloadServer{{Name: "nats-0"}, {Name: "nats-1"}},
				ReadStep: func(ctx context.Context, _ StepServer, path string) ([]byte, error) {
					return monitorGet(ctx, http.DefaultClient, "http://"+monitor.String(), path)
				},
			})
			work.conn = conn
			work.js, err = jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			if source == "jsz" {
				work.openKillWindow("nats-1")
			}
			unmatchedAck, err := js.Publish("notifications.legion.LOAD.state", []byte(`{"event_id":"service-census-unmatched"}`), nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			unmatchedStored, err := js.GetMsg(bus.Stream, unmatchedAck.Sequence, nats.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			unmatched := StoredMessage{StreamSeq: unmatchedAck.Sequence, Subject: unmatchedStored.Subject, StoredAt: unmatchedStored.Time}
			from := stored.Time.Add(-time.Second)
			if _, err := work.sampleConsumers(ctx, time.Time{}); err != nil {
				t.Fatal(err)
			}
			if reads := work.consumerReads.Streams; reads[bus.Stream].MostConsumers != 3 || reads["KV_envoy_sessions"].MostConsumers != 1 {
				t.Fatalf("consumer_reads.streams = %s, want the notification stream's three consumers and the bucket's one", workloadRaw(reads))
			}
			if reads := work.streamReads.summarize(nil, nil); reads[StreamReadService].Consumers != 3 || reads[StreamReadSession].Consumers+reads[StreamReadListener].Consumers+reads[StreamReadStandIn].Consumers != 0 {
				t.Fatalf("stream_reads counts %+v, want the notification stream's three services alone", reads)
			}
			message := StoredMessage{StreamSeq: ack.Sequence, Subject: subject, StoredAt: stored.Time}
			until := time.Now().UTC()
			got := work.ledger.EligibleRecipientsInWindow(message, from, until)
			if want := []Recipient{{Kind: RecipientServiceDurable, ID: "service-reading"}}; !slices.Equal(got.Recipients, want) || got.ByKind[RecipientServiceDurable] != 1 {
				t.Fatalf("actual consumer-list census = %+v, want only the durable that read the stored message", got)
			}
			work.tracker.recordStored(message, nil, "")
			work.tracker.recordStored(unmatched, nil, "")
			phase := work.serviceConsumerCensus([]StoredMessage{message, unmatched}, from, until)
			var value any
			if err := json.Unmarshal(workloadRaw(phase), &value); err != nil {
				t.Fatal(err)
			}
			if err := resultsSchema(t, "#/$defs/service_consumer_phase").Validate(value); err != nil {
				t.Fatalf("service census violates its schema: %v", err)
			}
			wantEligible := map[string]int{"service-reading": 1, "service-unread": 0, bus.RetentionDurable: 0}
			wantExcluded := map[string]map[string]int{
				"service-reading":    {"filter_mismatch": 1},
				"service-unread":     {"filter_mismatch": 1, "unread": 1},
				bus.RetentionDurable: {"filter_mismatch": 1, "retention_consumer": 1},
			}
			if phase.Stored != 2 || len(phase.Consumers) != len(wantEligible) {
				t.Fatalf("service census = %+v, want two stores and all three actual consumers", phase)
			}
			for _, consumer := range phase.Consumers {
				if consumer.Eligible != wantEligible[consumer.Name] || !maps.Equal(consumer.Excluded, wantExcluded[consumer.Name]) {
					t.Errorf("%s census = eligible %d, excluded %v; want %d, %v", consumer.Name, consumer.Eligible, consumer.Excluded,
						wantEligible[consumer.Name], wantExcluded[consumer.Name])
				}
			}
			if got := work.tracker.MeasureSteadyWindow(from, until.Add(time.Second)).RecipientsPerMessageByKind[RecipientServiceDurable]; got != 0.5 {
				t.Errorf("service mean = %v, want 0.5 across both physical stores", got)
			}
		})
	}
}
