package topology_test

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestTheBrokerDeliversCIUpdatesOnlyToTheirOwnLane(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t,
		fmt.Sprintf("jetstream { max_file_store: %d }", testnats.LargeFileStoreLimit), nil, true)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		t.Fatalf("start the notification stream: %v", err)
	}
	t.Cleanup(owner.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := bus.DispatchCIDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &dispatch); err != nil {
		t.Fatalf("create %s: %v", dispatch.Durable, err)
	}
	for _, lane := range []struct{ stream, durable, filter, subject string }{
		{bus.Stream, dispatch.Durable, "", "notifications.github.example.legion.ci.receipt"},
		{"ENVOY_CI_EVENTS", "clickhouse-ci", "notifications.ci.>", "notifications.ci.example.legion.workflow_job"},
		{"ENVOY_CI_COPIES", "dispatch-ci", "envoy.ci.copies.>", "envoy.ci.copies.example.legion.workflow_job.completed"},
		{"ENVOY_CI_RECEIPTS", "dispatch-ci-receipts", "envoy.ci.receipts.>", "envoy.ci.receipts.example.legion.workflow_job.completed"},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			if lane.stream != bus.Stream {
				row := rowNamed(t, lane.stream)
				if row.Stream == nil {
					t.Fatalf("%s is not a stream", lane.stream)
				}
				config := *row.Stream
				config.MaxBytes = 1 << 20
				config.Replicas = 1
				if _, err := js.AddStream(&config); err != nil {
					t.Fatalf("create %s alongside notifications: %v", lane.stream, err)
				}
				for _, consumer := range row.Consumers {
					config := consumer.Config
					config.Replicas = 1
					if _, err := js.AddConsumer(lane.stream, &config); err != nil {
						t.Fatalf("create %s: %v", config.Durable, err)
					}
				}
			}
			sub, err := js.PullSubscribe(lane.filter, lane.durable, nats.Bind(lane.stream, lane.durable))
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			payload := []byte(lane.durable)
			ack, err := js.Publish(lane.subject, payload, nats.ExpectStream(lane.stream))
			if err != nil || ack.Stream != lane.stream {
				t.Fatalf("publish %s: ack %v, error %v; want stream %s", lane.subject, ack, err, lane.stream)
			}
			got, err := sub.Fetch(1, nats.Context(ctx))
			if err != nil {
				t.Fatalf("receive on %s: %v", lane.durable, err)
			}
			if len(got) != 1 || got[0].Subject != lane.subject || !bytes.Equal(got[0].Data, payload) {
				t.Fatalf("%s received %v, want one message on %s containing %q", lane.durable, got, lane.subject, payload)
			}
		})
	}
}

func TestDedicatedCICopiesRefuseAnInteriorDelete(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const stream = "ENVOY_CI_COPIES"
	cfg := rowNamed(t, stream).Config()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		ack, err := js.Publish("envoy.ci.copies.acme.widgets.workflow_job.completed", []byte{byte(i)})
		if err != nil || ack.Sequence != uint64(i+1) {
			t.Fatalf("publish %d: %v, %v", i, ack, err)
		}
	}
	if err := js.DeleteMsg(stream, 2); err == nil {
		t.Fatal("JetStream deleted an interior sequence from the copy stream")
	}
	if got, err := js.GetMsg(stream, 2); err != nil || got.Sequence != 2 || !bytes.Equal(got.Data, []byte{1}) {
		t.Fatalf("refused delete did not preserve sequence 2: %v, %v", got, err)
	}
}

// A copy leaves its stream before the receipt that records it, so a copy lost unread is still
// proved from its receipt, and the receipt stream keeps each receipt for the whole receipt TTL.
func TestTheReceiptTTLOutlivesCopiesAndFitsTheReceiptStream(t *testing.T) {
	t.Parallel()
	copies := rowNamed(t, topology.CICopiesStream).Config().MaxAge
	receipts := rowNamed(t, topology.CIReceiptsStream).Config().MaxAge
	if copies >= contracts.GitHubCIReceiptTTL {
		t.Errorf("%s MaxAge %s is not shorter than contracts.GitHubCIReceiptTTL %s",
			topology.CICopiesStream, copies, contracts.GitHubCIReceiptTTL)
	}
	if contracts.GitHubCIReceiptTTL > receipts {
		t.Errorf("contracts.GitHubCIReceiptTTL %s is longer than %s MaxAge %s",
			contracts.GitHubCIReceiptTTL, topology.CIReceiptsStream, receipts)
	}
}

func rowNamed(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the topology has no store %s", name)
	return topology.Store{}
}

// The presence row holds its owner's settings: the stream a bucket named envoy_presence of
// history 1, an age of one hour, file storage and 3 replicas has, as the table builds a bucket
// row's stream, but with rollup headers refused, which a bucket row always allows, and no subject
// delete marker. It is a stream-form row, so no bucket row can stand in for it.
func TestThePresenceRowHoldsItsOwnersSpec(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, "KV_envoy_presence")
	if row.Stream == nil || row.Bucket != nil {
		t.Fatalf("the presence row sets a stream (%t) and a bucket (%t), want the stream form alone", row.Stream != nil, row.Bucket != nil)
	}
	want := topology.Store{Bucket: &nats.KeyValueConfig{
		Bucket: "envoy_presence", History: 1, TTL: time.Hour, Storage: nats.FileStorage, Replicas: 3,
	}}.Config()
	want.AllowRollup = false
	if !reflect.DeepEqual(*row.Stream, want) {
		t.Errorf("the presence row declares\n%+v\nwant the bucket's stream with rollup headers refused\n%+v", *row.Stream, want)
	}
}

func TestTheOwningCodeBucketsKeepTheirStorageAndHistory(t *testing.T) {
	t.Parallel()
	for _, want := range []nats.KeyValueConfig{
		{Bucket: "envoy_merge_state", Storage: nats.FileStorage, History: 1, Replicas: 3},
		{Bucket: "envoy_webhook_redelivery", Storage: nats.FileStorage, History: 1, Replicas: 3, TTL: 72 * time.Hour},
		{Bucket: "envoy_exact_session_tasks", Storage: nats.FileStorage, History: 1, Replicas: 3},
	} {
		t.Run(want.Bucket, func(t *testing.T) {
			row := rowNamed(t, "KV_"+want.Bucket)
			if row.Bucket == nil || row.Stream != nil || row.Object != nil {
				t.Fatal("the owning code's store must be a bucket row")
			}
			got := row.Bucket
			if got.Storage != want.Storage || got.History != want.History || got.Replicas != want.Replicas || got.TTL != want.TTL {
				t.Errorf("bucket settings = %+v; want storage %v, history %d, replicas %d, age %s",
					*got, want.Storage, want.History, want.Replicas, want.TTL)
			}
			cfg := row.Config()
			if cfg.Storage != nats.FileStorage || cfg.MaxMsgsPerSubject != 1 {
				t.Errorf("stream storage = %v, history = %d; want file storage and one value per key",
					cfg.Storage, cfg.MaxMsgsPerSubject)
			}
		})
	}
}

func TestTheMarkedExpiryQueueKeepsItsNoticeWhenOrdinaryExpiriesAgeOut(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	ctx := testwait.Context(t)
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	const markedStream, markedSubject = "DISPATCH_MARKED_EXPIRIES", "envoy.dispatch.marked-expiry.v1"
	const plainStream, plainSubject = "ENVOY_NOTIFICATIONS", "notifications.envoy.kept.expired.control"
	const durable = "dispatch-marked-expiries"
	row := rowNamed(t, markedStream)
	cfg := row.Config()
	if cfg.MaxAge != 0 || cfg.Retention != nats.WorkQueuePolicy || cfg.Discard != nats.DiscardNew || cfg.Storage != nats.FileStorage {
		t.Fatalf("marked stream has the wrong retention or storage: %+v", cfg)
	}
	cfg.Replicas, cfg.MaxMsgs = 1, 1
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if len(row.Consumers) != 1 || row.Consumers[0].Config.Durable != durable ||
		row.Consumers[0].Config.AckPolicy != nats.AckExplicitPolicy || row.Consumers[0].Config.MaxDeliver != -1 {
		t.Fatalf("marked stream consumers = %+v, want one durable consumer with explicit acknowledgements and unlimited redelivery", row.Consumers)
	}
	if _, err := js.AddConsumer(markedStream, &row.Consumers[0].Config); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: plainStream, Subjects: []string{plainSubject}, MaxAge: 100 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	first, err := js.Publish(markedSubject, []byte("first parked expiry"), nats.ExpectStream(markedStream))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := js.Publish(plainSubject, []byte("ordinary expiry"), nats.ExpectStream(plainStream))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.GetMsg(plainStream, plain.Sequence); err != nil {
		t.Fatalf("the aging control never saw the ordinary expiry: %v", err)
	}
	if _, err := js.Publish(markedSubject, []byte("second parked expiry"), nats.ExpectStream(markedStream)); err == nil {
		t.Fatal("the full marked stream accepted a second notice")
	}
	testwait.Eventually(t, "the ordinary expiry to age out", func() bool {
		info, err := js.StreamInfo(plainStream)
		return err == nil && info.State.Msgs == 0
	})
	bound, err := js.PullSubscribe(markedSubject, durable, nats.Bind(markedStream, durable))
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Unsubscribe()
	got, err := bound.Fetch(1, nats.Context(ctx))
	if err != nil || len(got) != 1 || string(got[0].Data) != "first parked expiry" {
		t.Fatalf("marked delivery after the ordinary expiry aged out: %v (%v)", got, err)
	}
	if err := got[0].AckSync(nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the acknowledged marked notice to leave the work queue", func() bool {
		info, err := js.StreamInfo(markedStream)
		return err == nil && info.State.Msgs == 0 && info.State.LastSeq == first.Sequence
	})
}
