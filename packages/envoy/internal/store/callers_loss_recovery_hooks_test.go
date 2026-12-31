//go:build testhooks

package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEveryInterestMarkerPassCallLostWithItsConnectionIsRetriedByTheNextPass(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first read", "scan's stream read", "second read", "purged stream read", "purge"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy := testnats.StartProxy(t, testnats.URL(t))
			t.Cleanup(proxy.Restore)
			client := bustest.HeldClient(t, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
			records, logger := ownJSONLogs(t)
			reg := openRegistry(t, bustest.Fixture(client.Connection()), WithLogger(logger))
			reg.StopWatch()
			kv := reg.interests()
			seedMarkers(t, kv.Legacy(), 1)
			seedLive(t, kv.Legacy(), 1)
			collector := collectorOf(reg)
			streamRead := "$JS.API.STREAM.INFO.KV_" + bus.InterestBucket
			var gate *testnats.Withheld
			var afterScan func(*interestPass)
			gates := make(chan *testnats.Withheld, 1)
			switch name {
			case "first read", "scan's stream read":
				gate = proxy.Withhold(streamRead, "")
			case "purge":
				gate = proxy.Withhold("$JS.API.STREAM.PURGE.KV_"+bus.InterestBucket, "")
			default:
				afterScan = func(*interestPass) { gates <- proxy.Withhold(streamRead, "") }
			}
			answered := make(chan error, 1)
			go func() { _, err := passAfterScan(collector, client.JS(), afterScan); answered <- err }()
			if gate == nil {
				gate = testwait.Receive(t, "the pass's scan to end", gates)
			}
			if name == "purged stream read" || name == "scan's stream read" {
				testwait.Receive(t, "the read of the stream before the selected one", gate.Held())
				next := proxy.Withhold(streamRead, "")
				gate.Release()
				gate = next
			}
			testwait.Receive(t, "the selected collector request", gate.Held())
			proxy.Cut()
			gate.Release()
			err := testwait.Receive(t, "the collector pass to answer before reconnect", answered)
			if name == "scan's stream read" {
				requireScanLossRefused(t, err, records())
			} else if !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("collector answered %v, want the loss", err)
			}
			proxy.Restore()
			testwait.Until(t, "the collector client to reconnect", func() (string, bool) { return client.Connection().Status().String(), client.Connection().IsConnected() })
			if _, err := passAfterScan(collector, client.JS(), nil); err != nil {
				t.Fatalf("next pass: %v", err)
			}
			state, err := kv.ReadStreamState(context.Background())
			if err != nil || state.Msgs != 1 {
				t.Fatalf("after the next pass: %+v, %v; want the live key alone", state, err)
			}
		})
	}
}

func requireScanLossRefused(t *testing.T, err error, records []map[string]any) {
	t.Helper()
	if err != nil {
		t.Fatalf("the pass whose scan lost its read of the stream answered %v, want no error: a scan short of the bucket is no reading of it", err)
	}
	var refused []map[string]any
	for _, record := range records {
		if record["msg"] == "interest marker collection refused" {
			refused = append(refused, record)
		}
	}
	if len(refused) != 1 {
		t.Fatalf("the pass logged %d refusals, want one: %v", len(refused), records)
	}
	text, _ := refused[0]["error"].(string)
	if refused[0]["level"] != "WARN" || refused[0]["reason"] != "its scan of the bucket did not complete" ||
		!strings.Contains(text, "interest markers: read the bucket's stream state") || !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the pass logged %v, want a WARN that its scan did not complete, naming the scan's read of the stream's state and %q", refused[0], bus.ErrRequestLostWithConnection)
	}
}
