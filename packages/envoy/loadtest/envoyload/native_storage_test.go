package envoyload

import (
	"context"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A native server's store follows the clustered hub's rule for a stream's byte limit, ⌈(1.1 × L
// + 1 GiB) / 1 GiB⌉, as infra/gcp/clusteredhub_test.go pins it at 18839288366 and 44023414784
// bytes, applied to the sum of the run's stream limits: the synthetic profile's 1e9 and 2e9
// bytes give 5 GiB. The pod's work volume holds the three stores beside the driver's 16 GiB, and
// each NATS container holds its store beside its own 4 GiB.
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
		{NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}, NativeStorage{MaxFileStoreBytes: 5 << 30, WorkSizeLimit: "31Gi", NATSEphemeralStorage: "9Gi"}},
		{NativeSettings{MailboxesMaxBytes: 10000000000, NotificationsMaxBytes: 20000000000}, NativeStorage{MaxFileStoreBytes: 32 << 30, WorkSizeLimit: "112Gi", NATSEphemeralStorage: "36Gi"}},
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

// The store so sized holds both streams fan-out writes at their byte limits, which JetStream
// reserves on creation; the chart's fixed 2 GiB refuses the second for want of storage.
func TestANativeServersStoreHoldsBothStreamsWhereTheChartsDoesNot(t *testing.T) {
	t.Parallel()
	settings := NativeSettings{MailboxesMaxBytes: 1000000000, NotificationsMaxBytes: 2000000000}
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
