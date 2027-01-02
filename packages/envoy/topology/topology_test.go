package topology_test

import (
	"bytes"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

// A controller feed receipt lasts while a delivery may come again (contracts.DeliveryDuplicateWindow)
// and no longer, the stream keeps one receipt for each feed, so the receipts stop growing, and a
// full stream refuses a receipt rather than drop the oldest one unheard.
func TestTheControllerFeedReceiptsLastTheDuplicateWindowOnePerFeed(t *testing.T) {
	t.Parallel()
	cfg := rowNamed(t, topology.ControllerFeedReceiptsStream).Config()
	if cfg.MaxAge != contracts.DeliveryDuplicateWindow {
		t.Errorf("%s MaxAge = %s, want contracts.DeliveryDuplicateWindow %s",
			topology.ControllerFeedReceiptsStream, cfg.MaxAge, contracts.DeliveryDuplicateWindow)
	}
	if cfg.MaxMsgsPerSubject != 1 {
		t.Errorf("%s MaxMsgsPerSubject = %d, want 1: one receipt for each feed",
			topology.ControllerFeedReceiptsStream, cfg.MaxMsgsPerSubject)
	}
	if cfg.Discard != nats.DiscardNew {
		t.Errorf("%s Discard = %v, want DiscardNew: a full stream refuses a receipt",
			topology.ControllerFeedReceiptsStream, cfg.Discard)
	}
}

var firstCount = regexp.MustCompile(`[0-9][0-9,]*`)

// Each limit of the controller feed receipts and the kept notices is its loads' sizing: ten times
// the loads' messages in the stream's age is half of the message limit. The receipts' byte limit
// holds that many messages of the largest load's size. The kept notices' limits are
// dispatch://INFRA-7052/spec's for the kept notices: 8,767,920 messages (spec line 361) of
// KeptNoticeLargestBytes, 835 bytes (the spec's 798, corrected by
// dispatch://INFRA-9487/comment/30b3108b-b960-450b-a7bc-c889c402d614), 7,321,213,200 bytes, raised
// by the marked notices' load, 2 × 10 × 396 = 7,920 messages of MarkedExpiryLargestBytes (884)
// each: 8,775,840 messages and 7,328,214,480 bytes, not every message at the largest size. Both
// stores keep 3 replicas and refuse a new message when full (spec line 376).
func TestTheNewStoresLimitsAreTheirLoadsSizing(t *testing.T) {
	t.Parallel()
	const specMsgs, specBytes, markedMsgs = 8_767_920, 8_767_920 * 835, 2 * 10 * 396
	for _, c := range []struct {
		stream    string
		kinds     []string
		wantBytes func(msgs, largest int64) int64
	}{
		{topology.ControllerFeedReceiptsStream, []string{"controller feed receipts"}, func(msgs, largest int64) int64 { return msgs * largest }},
		{topology.KeptNoticesStream, []string{"expiry notices", "given-up notices", "marked expiry notices"}, func(int64, int64) int64 {
			return specBytes + markedMsgs*topology.MarkedExpiryLargestBytes
		}},
	} {
		t.Run(c.stream, func(t *testing.T) {
			row := rowNamed(t, c.stream)
			cfg := row.Config()
			if row.Limit == nil {
				t.Fatalf("%s has no sizing", c.stream)
			}
			if cfg.Replicas != 3 || cfg.Discard != nats.DiscardNew {
				t.Errorf("%s keeps %d replicas and discards %v, want 3 and DiscardNew", c.stream, cfg.Replicas, cfg.Discard)
			}
			var kinds []string
			var msgs, largest int64
			for _, load := range row.Limit.Loads {
				kinds = append(kinds, load.Kind)
				count, err := strconv.ParseInt(strings.ReplaceAll(firstCount.FindString(load.Rate.Value), ",", ""), 10, 64)
				if err != nil {
					t.Fatalf("%s's %s rate %q names no count: %v", c.stream, load.Kind, load.Rate.Value, err)
				}
				size, err := strconv.ParseInt(load.Size.Value, 10, 64)
				if err != nil {
					t.Fatalf("%s's %s size %q: %v", c.stream, load.Kind, load.Size.Value, err)
				}
				msgs += count
				largest = max(largest, size)
			}
			if !slices.Equal(kinds, c.kinds) {
				t.Errorf("%s loads = %q, want %q", c.stream, kinds, c.kinds)
			}
			if row.Limit.Multiplier != 10 || row.Limit.Fill != 0.5 || row.Limit.Budget != cfg.MaxAge {
				t.Errorf("%s sizing = %d times at fill %v over %s, want 10 times at fill 0.5 over the age %s",
					c.stream, row.Limit.Multiplier, row.Limit.Fill, row.Limit.Budget, cfg.MaxAge)
			}
			wantMsgs := int64(float64(msgs) * float64(row.Limit.Multiplier) / row.Limit.Fill)
			// The receipts' row sets no message limit; the kept notices' row must.
			if (cfg.MaxMsgs > 0 || c.stream == topology.KeptNoticesStream) && cfg.MaxMsgs != wantMsgs {
				t.Errorf("%s MaxMsgs = %d, want %d: %d messages × %d / %v", c.stream, cfg.MaxMsgs, wantMsgs, msgs, row.Limit.Multiplier, row.Limit.Fill)
			}
			if want := c.wantBytes(wantMsgs, largest); cfg.MaxBytes <= 0 || cfg.MaxBytes != want {
				t.Errorf("%s MaxBytes = %d, want %d (0 is no limit)", c.stream, cfg.MaxBytes, want)
			}
		})
	}
	t.Run("the kept notices' numbers", func(t *testing.T) {
		cfg := rowNamed(t, topology.KeptNoticesStream).Config()
		if cfg.MaxMsgs != specMsgs+markedMsgs || cfg.MaxBytes != specBytes+markedMsgs*topology.MarkedExpiryLargestBytes {
			t.Errorf("%s holds %d messages and %d bytes, want the spec's %d and %d raised by %d marked notices of %d bytes",
				topology.KeptNoticesStream, cfg.MaxMsgs, cfg.MaxBytes, specMsgs, specBytes, markedMsgs, topology.MarkedExpiryLargestBytes)
		}
		if cfg.MaxMsgs != 8_775_840 || cfg.MaxBytes != 7_328_214_480 {
			t.Errorf("%s holds %d messages and %d bytes, want 8,775,840 and 7,328,214,480 (dispatch://INFRA-9487/comment/30b3108b-b960-450b-a7bc-c889c402d614)",
				topology.KeptNoticesStream, cfg.MaxMsgs, cfg.MaxBytes)
		}
	})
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

// The presence row holds the settings of its spec: the stream a bucket named envoy_presence of
// history 1, an age of one hour, file storage and 3 replicas has, as the table builds a bucket
// row's stream, but with rollup headers refused, which a bucket row always allows, and no subject
// delete marker. It is a stream-form row, so no bucket row can stand in for it.
func TestThePresenceRowHoldsItsSpec(t *testing.T) {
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

// Dispatch's marked-expiry durable takes the marked subject and no kept notice, and the kept
// notices' subjects take no marked notice, by nats-server's own subject match: the two readers of
// the one store never read each other's notices.
func TestTheMarkedExpiryReaderTakesNoKeptNotice(t *testing.T) {
	t.Parallel()
	row := rowNamed(t, topology.KeptNoticesStream)
	cfg := row.Config()
	if want := []string{topology.KeptNoticesSubjects, topology.MarkedExpirySubject}; !slices.Equal(cfg.Subjects, want) {
		t.Errorf("%s subjects = %q, want %q", topology.KeptNoticesStream, cfg.Subjects, want)
	}
	if cfg.Retention != nats.LimitsPolicy || cfg.Discard != nats.DiscardNew || cfg.MaxAge != 72*time.Hour ||
		cfg.Duplicates != 72*time.Hour || !cfg.DenyDelete || cfg.Storage != nats.FileStorage || cfg.Replicas != 3 {
		t.Errorf("%s settings = %+v, want limits retention, DiscardNew, 72 h age and duplicates, DenyDelete, file storage, 3 replicas", topology.KeptNoticesStream, cfg)
	}
	if len(row.Consumers) != 1 {
		t.Fatalf("%s consumers = %+v, want the marked-expiry durable alone", topology.KeptNoticesStream, row.Consumers)
	}
	durable := row.Consumers[0].Config
	if durable.Durable != topology.MarkedExpiryDurable || durable.AckPolicy != nats.AckExplicitPolicy ||
		durable.MaxDeliver != -1 || durable.AckWait != 2*time.Minute {
		t.Errorf("the marked-expiry durable = %+v, want %s with explicit acks, unlimited redelivery and a 2 m ack wait", durable, topology.MarkedExpiryDurable)
	}
	if !server.SubjectMatchesFilter(topology.MarkedExpirySubject, durable.FilterSubject) {
		t.Errorf("the marked-expiry durable's filter %q does not take %q", durable.FilterSubject, topology.MarkedExpirySubject)
	}
	if server.SubjectsCollide(durable.FilterSubject, topology.KeptNoticesSubjects) {
		t.Errorf("the marked-expiry durable's filter %q takes a subject under %q", durable.FilterSubject, topology.KeptNoticesSubjects)
	}
	if server.SubjectMatchesFilter(topology.MarkedExpirySubject, topology.KeptNoticesSubjects) {
		t.Errorf("%q takes the marked subject %q", topology.KeptNoticesSubjects, topology.MarkedExpirySubject)
	}
}
