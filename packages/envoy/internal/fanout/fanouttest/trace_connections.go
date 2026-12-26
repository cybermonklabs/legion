package fanouttest

import (
	"context"
	"log/slog"
	"net"
	"net/url"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type tracedPinnedSocket struct {
	trace   *SocketTrace
	address string
}

func (s tracedPinnedSocket) InProcessConn() (net.Conn, error) {
	return s.trace.dial("tcp", s.address, "pinned")
}

// KeepPinnedTraced keeps the real pinned bus client and its no-reconnect policy, with every socket
// supplied by trace. NATS's connection-provider option bypasses the bus-private severable dialer;
// it does not retain server INFO for HubGate or provide that dialer's silent-cut socket reset.
// This fixture is for healthy-link correlation, not severing, hub checks or restore safety proofs.
func (u Users) KeepPinnedTraced(t testing.TB, trace *SocketTrace, target string) *store.PinnedClient {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "nats" || parsed.Host == "" {
		t.Fatalf("the traced pinned target must be a plain NATS URL: %q, %v", target, err)
	}
	natsOptions := u.Fanout.Options(t)
	credential := func(options *natsgo.Options) error {
		for _, option := range natsOptions {
			if err := option(options); err != nil {
				return err
			}
		}
		return natsgo.InProcessServer(tracedPinnedSocket{trace: trace, address: parsed.Host})(options)
	}
	options := append(bustest.AnsweredOnTheWallClock(t), bus.WithRequestWait(bus.RequestTimeout), bus.WithBucketReadTimeout(bus.RequestTimeout), bus.WithCredential(credential, nil))
	pinned := store.KeepPinnedClient(context.Background(), t.Name(), []string{target}, u.Fanout.Seed, slog.Default(), options...)
	t.Cleanup(pinned.Close)
	testwait.Until(t, "the traced pinned client to connect", func() (bool, bool) {
		client := pinned.Client()
		connected := client != nil && client.Connected()
		return connected, connected
	})
	return pinned
}
