package listenertest

import (
	"errors"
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
	"github.com/sjawhar/envoy/topology"
)

// Provision creates, on the test's own server at uri, every bucket a listener copies and the
// marker that says the server is a fixture's (bustest.Provision), and the role lease bucket the
// topology declares, at the copies the listener's environment env asks for
// (ENVOY_NATS_REPLICAS, else one), as the operator's `envoy-infra buckets` and the topology job do
// before a deployment's first listener starts: no listener creates one. A test that deletes a
// copied bucket and starts a listener again on the same server finds that bucket still missing.
// When env carries no NATS_NKEY_SEED (an unauthenticated fixture or a granted server's admin URL),
// Provision connects directly; when it carries a seed, that seed must hold stream-create grants, or
// the caller should pass Options.AdminNATSURL or call ProvisionRoleLease on the admin URL.
func Provision(t testing.TB, uri string, env []string) {
	t.Helper()
	replicas := 1
	var seed string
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
		}
	}
	if seed == "" {
		bustest.ProvisionURL(t, uri, replicas)
		ProvisionRoleLease(t, uri, replicas)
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
	provisionRoleLeaseOn(t, conn, replicas)
}

func replicasEnvOnly(env []string) []string {
	var out []string
	for _, setting := range env {
		name, _, _ := strings.Cut(setting, "=")
		if name == bus.ReplicasEnvVar {
			out = append(out, setting)
		}
	}
	return out
}

// ProvisionRoleLease creates the topology-declared role lease bucket on uri when it is absent.
// On a granted server, call this with the server's AdminURL rather than a listener credential.
func ProvisionRoleLease(t testing.TB, uri string, replicas int) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	provisionRoleLeaseOn(t, conn, replicas)
}

func provisionRoleLeaseOn(t testing.TB, conn *natsgo.Conn, replicas int) {
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Bucket == nil || row.Bucket.Bucket != topology.RoleLeaseBucket {
			continue
		}
		config := row.Config()
		config.Replicas = replicas
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream to provision the role lease bucket: %v", err)
		}
		if _, err := js.StreamInfo(config.Name, testnats.MaxWait(t)); err == nil {
			return
		} else if !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("read the role lease bucket before provisioning: %v", err)
		}
		if _, err := js.AddStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("provision the role lease bucket from the topology declaration (use AdminNATSURL or ProvisionRoleLease on a granted server): %v", err)
		}
		return
	}
	t.Fatal("the topology declares no role lease bucket")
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
