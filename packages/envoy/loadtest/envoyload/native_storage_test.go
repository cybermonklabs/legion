package envoyload

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A native server's store follows the clustered hub's rule for a stream's byte limit, ⌈(1.1 × L
// + 1 GiB) / 1 GiB⌉, as infra/gcp/clusteredhub_test.go pins it at 18839288366 and 44023414784
// bytes, applied to the sum of the run's three stream limits: the synthetic profile's 1e9, 2e9
// and ENVOY_CONTROL's 397410304 bytes give 5 GiB. ENVOY_CONTROL's limit counts: beside 1e10 and
// 2e10 bytes it takes the store from the 32 GiB the other two give to 33. The pod's work volume
// holds the three stores beside the driver's 16 GiB, and each NATS container holds its store
// beside its own 4 GiB.
func TestANativeServersStoreFollowsTheHubsRuleForTheRunsStreamLimits(t *testing.T) {
	t.Parallel()
	for limit, want := range map[int64]int64{18839288366: 21, 44023414784: 47} {
		if got := nativeStoreGiB(limit); got != want {
			t.Errorf("the store for a limit of %d bytes is %d GiB, want the hub's %d", limit, got, want)
		}
	}
	for _, row := range []struct {
		settings NativeSettings
		want     NativeStorage
	}{
		{NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000, ControlMaxBytes: 397410304}, NativeStorage{MaxFileStoreBytes: 5 << 30, WorkSizeLimit: "31Gi", NATSEphemeralStorage: "9Gi"}},
		{NativeSettings{MailboxesMaxBytes: 10000000000, NotificationsMaxBytes: 20000000000}, NativeStorage{MaxFileStoreBytes: 32 << 30, WorkSizeLimit: "112Gi", NATSEphemeralStorage: "36Gi"}},
		{NativeSettings{MailboxesMaxBytes: 10000000000, NotificationsMaxBytes: 20000000000, ControlMaxBytes: 397410304}, NativeStorage{MaxFileStoreBytes: 33 << 30, WorkSizeLimit: "115Gi", NATSEphemeralStorage: "37Gi"}},
	} {
		if got := nativeStorage(row.settings); got != row.want {
			t.Errorf("the storage of %+v is %+v, want %+v", row.settings, got, row.want)
		}
	}
	config, err := RenderServerConfig(natsConfTemplate, ServerConfigOptions{ServerName: "nats-0", ClientPort: 14220, ClusterPort: 16220, MonitorPort: 18220,
		ProfPort: 16060, StoreDir: "/work/nats/nats-0", Routes: []string{"nats://127.0.0.1:26221"}, MaxFileStore: 5 << 30})
	if err != nil || !strings.Contains(config, "5368709120") || strings.Contains(config, "2Gi") {
		t.Errorf("a server of a 5 GiB store renders (%v):\n%s\nwant max_file_store 5368709120 in place of the chart's 2Gi", err, config)
	}
}

// The store so sized holds the three streams fan-out writes at their byte limits, which JetStream
// reserves on creation; the chart's fixed 2 GiB refuses them for want of storage.
func TestANativeServersStoreHoldsFanoutsStreamsWhereTheChartsDoesNot(t *testing.T) {
	t.Parallel()
	settings := NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000, ControlMaxBytes: 397410304}
	for _, row := range []struct {
		name  string
		store int64
		holds bool
	}{{"the chart's 2 GiB", 2 << 30, false}, {"the hub's rule", nativeStorage(settings).MaxFileStoreBytes, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true,
				JetStream: true, JetStreamMaxStore: row.store, JetStreamMaxMemory: 64 << 20, StoreDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			go srv.Start()
			t.Cleanup(srv.Shutdown)
			if !srv.ReadyForConnections(10 * time.Second) {
				t.Fatal("the server did not start")
			}
			js, err := jetstream.New(testnats.Connect(t, srv.ClientURL()))
			if err != nil {
				t.Fatal(err)
			}
			var refused error
			for _, stream := range []jetstream.StreamConfig{
				{Name: bus.Stream, Subjects: []string{"notifications.>"}, MaxBytes: settings.NotificationsMaxBytes},
				{Name: native.MailboxStream, Subjects: []string{"mailboxes.>"}, MaxBytes: settings.MailboxesMaxBytes},
				{Name: topology.ControlStream, Subjects: []string{"control.>"}, MaxBytes: settings.ControlMaxBytes},
			} {
				if _, err := js.CreateStream(ctx, stream); err != nil && refused == nil {
					refused = err
				}
			}
			if row.holds && refused != nil {
				t.Errorf("a store of %d bytes refused the streams: %v", row.store, refused)
			}
			if !row.holds && (refused == nil || !strings.Contains(refused.Error(), "insufficient storage")) {
				t.Errorf("a store of %d bytes answered %v, want a refusal for insufficient storage", row.store, refused)
			}
		})
	}
}

// At a native step's end the run reads each stream fan-out writes at its leader: ENVOY_CONTROL's
// and ENVOY_MAILBOXES' stored bytes, messages and byte limits as the server holds them, and for a
// stream whose read fails, here ENVOY_NOTIFICATIONS, which the server does not hold, its error
// and no value, never a stream left out. The phase's fanout_streams holds the reads as the schema
// takes them, and the R3 summary built from the record keeps ENVOY_CONTROL's bytes and messages
// beside its limit, and the failed read's error.
func TestEachNativeStepRecordsFanoutsStreamsAtTheirLeaders(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true,
		JetStream: true, JetStreamMaxStore: 1 << 30, JetStreamMaxMemory: 64 << 20, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("the server did not start")
	}
	conn := testnats.Connect(t, srv.ClientURL())
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	const controlLimit, mailboxLimit = 397410304, 1 << 20
	for _, stream := range []jetstream.StreamConfig{
		{Name: topology.ControlStream, Subjects: []string{topology.ControlSubjects}, MaxBytes: controlLimit},
		{Name: native.MailboxStream, Subjects: []string{"mailboxes.>"}, MaxBytes: mailboxLimit},
	} {
		if _, err := js.CreateStream(ctx, stream); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if _, err := js.Publish(ctx, topology.ControlFanoutPrefix+"pass", []byte(strings.Repeat("p", 100))); err != nil {
			t.Fatal(err)
		}
	}
	control, err := js.Stream(ctx, topology.ControlStream)
	if err != nil {
		t.Fatal(err)
	}
	stored := control.CachedInfo().State
	if stored.Msgs != 3 || stored.Bytes == 0 {
		t.Fatalf("ENVOY_CONTROL holds %d messages in %d bytes, want the three passes", stored.Msgs, stored.Bytes)
	}
	n := &nativeWorkload{storeConns: map[string]*nats.Conn{}}
	for _, account := range nativeaccounts.StoreAccounts {
		n.storeConns[account] = conn
	}
	reads := readFanoutStreams(ctx, n.storeConnection)
	if len(reads) != 3 {
		t.Fatalf("the step read %d streams, want ENVOY_CONTROL, ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS: %s", len(reads), workloadRaw(reads))
	}
	held := func(name string, messages uint64, maxBytes int64) {
		t.Helper()
		r, ok := reads[name]
		if !ok || r.Error != nil || r.Bytes == nil || r.Messages == nil || r.MaxBytes == nil || *r.Messages != messages || *r.MaxBytes != maxBytes || r.ReadAt.IsZero() {
			t.Errorf("the step's read of %s is %s, want %d messages, a byte limit of %d and its time", name, workloadRaw(r), messages, maxBytes)
		}
	}
	held(topology.ControlStream, 3, controlLimit)
	held(native.MailboxStream, 0, mailboxLimit)
	if r := reads[topology.ControlStream]; r.Bytes != nil && *r.Bytes != stored.Bytes {
		t.Errorf("the step read ENVOY_CONTROL's bytes as %d, want the %d it stores", *r.Bytes, stored.Bytes)
	}
	if r, ok := reads[bus.Stream]; !ok || r.Error == nil || r.Bytes != nil || r.Messages != nil || r.MaxBytes != nil || r.ReadAt.IsZero() {
		t.Errorf("the step's read of a stream the server does not hold is %s, want its error, its time and no value", workloadRaw(r))
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(reads)))
	if err != nil {
		t.Fatal(err)
	}
	if err := resultsSchema(t, "#/$defs/phase/properties/fanout_streams").Validate(doc); err != nil {
		t.Errorf("the step's fanout_streams %s violates the schema: %v", workloadRaw(reads), err)
	}
	summary, err := SummarizeR3(EndRecord{LoadSections: &LoadSections{Phases: workloadRaw([]map[string]any{{"name": "full-store", "fanout_streams": reads}})}})
	if err != nil || len(summary.Phases) != 1 {
		t.Fatalf("the summary of the phase is %+v, %v", summary, err)
	}
	got := summary.Phases[0].FanoutStreams
	if c := got[topology.ControlStream]; c.Bytes == nil || c.Messages == nil || c.MaxBytes == nil || *c.Bytes != stored.Bytes || *c.Messages != 3 || *c.MaxBytes != controlLimit {
		t.Errorf("the summary's ENVOY_CONTROL is %s, want %d bytes and 3 messages beside its limit of %d", workloadRaw(c), stored.Bytes, controlLimit)
	}
	if f := got[bus.Stream]; f.Error == nil {
		t.Errorf("the summary's ENVOY_NOTIFICATIONS is %s, want the failed read's error", workloadRaw(f))
	}
}
