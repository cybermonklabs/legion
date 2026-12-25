package listenertest

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Provision creates, on the test's own server at uri, every bucket a listener copies and the
// marker that says the server is a fixture's (bustest.Provision), at the copies the listener's
// environment env asks for (ENVOY_NATS_REPLICAS, else one), as the operator's `envoy-infra
// buckets` does before a deployment's first listener starts: no listener creates one, and a
// listener started without them waits at its start. It acts once per server, so a test that
// deletes a bucket and starts a listener again on the same server finds the bucket still missing.
// It connects as the listener does, with the nkey seed env names (NATS_NKEY_SEED) when it names
// one, and closes that connection before it returns, so the listener finds the server's
// connections as the test left them.
func Provision(t testing.TB, uri string, env []string) {
	t.Helper()
	replicas := 1
	var seed string
	var options []bus.ConnectOption
	for _, setting := range env {
		name, value, _ := strings.Cut(setting, "=")
		switch name {
		case bus.ReplicasEnvVar:
			n, err := bus.ParseNATSReplicas(value)
			if err != nil {
				t.Fatalf("%s: %v", setting, err)
			}
			replicas = n
		case bus.NkeySeedEnvVar:
			seed = value
		case bus.AllowRemoteEnvVar:
			if value == "1" {
				options = append(options, bus.WithEnvironment(func(name string) (string, bool) {
					if name == bus.AllowRemoteEnvVar {
						return "1", true
					}
					return "", false
				}))
			}
		}
	}
	if seed == "" {
		bustest.ProvisionURL(t, uri, replicas, options...)
		return
	}
	conn, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect to %s with the listener's seed: %v", uri, err)
	}
	defer conn.Close()
	if err := bustest.Provision(conn, replicas); err != nil {
		t.Fatalf("provision the listener's NATS server %s with the buckets it copies: %v", uri, err)
	}
}

// OpenCIStore opens the listener's CI store and stops its watcher when the test ends.
func OpenCIStore(t testing.TB, conn *natsgo.Conn, opts ...cistore.Option) *cistore.Store {
	t.Helper()
	opened, err := cistore.Open(testwait.Context(t), conn, logging.New("listener"), opts...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenRoleRegistry opens the listener's interest and role claim buckets and stops their watchers
// when the test ends.
func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn) *store.Registry {
	t.Helper()
	opened, err := store.Open(testwait.Context(t), conn)
	if err != nil {
		t.Fatalf("open the listener's role registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}

// OpenSessionRegistry opens the listener's session registry and stops its watcher when the test
// ends.
func OpenSessionRegistry(t testing.TB, conn *natsgo.Conn, opts ...session.SessionRegistryOption) *session.SessionRegistry {
	t.Helper()
	opened, err := session.OpenSessionRegistry(testwait.Context(t), conn, opts...)
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(opened.StopWatch)
	return opened
}
