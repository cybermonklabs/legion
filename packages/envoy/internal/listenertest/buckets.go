package listenertest

import (
	"os"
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
// connections as the test left them. It writes no list of private projects: a listener without a
// seed then knows no list (ProvisionFinished).
func Provision(t testing.TB, uri string, env []string) {
	t.Helper()
	replicas, seed := provisionSettings(t, env)
	if seed == "" {
		bustest.ProvisionURL(t, uri, replicas)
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

// ProvisionFinished is Provision for a test whose listener acts as one whose Dispatch has no private
// project: where env names no nkey seed, it also writes a finished list of private projects that
// names none (bustest.FinishPrivateProjects). A listener with a seed connects as a static NATS user,
// which reads no list, so it gets none.
func ProvisionFinished(t testing.TB, uri string, env []string) {
	t.Helper()
	Provision(t, uri, env)
	if _, seed := provisionSettings(t, env); seed == "" {
		bustest.FinishPrivateProjects(t, uri)
	}
}

// ProvisionFinishedAs is ProvisionFinished for a hub whose clients connect through the auth service,
// such as testnatscallout's: admin, a connection of the hub's administrator, makes every bucket a
// listener copies at one copy (bustest.Provision), and the administrator, whose nkey seed the file
// seedFile holds, writes in the private-projects bucket on the hub at uri a finished list that names
// no private project (bustest.FinishPrivateProjects).
func ProvisionFinishedAs(t testing.TB, admin *natsgo.Conn, uri, seedFile string) {
	t.Helper()
	if err := bustest.Provision(admin, 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	seed, err := os.ReadFile(seedFile)
	if err != nil {
		t.Fatal(err)
	}
	bustest.FinishPrivateProjects(t, uri, bus.WithEnvironment(testnats.SeedOnly(strings.TrimSpace(string(seed)))))
}

func provisionSettings(t testing.TB, env []string) (replicas int, seed string) {
	t.Helper()
	replicas = 1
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
	return replicas, seed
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
func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn, opts ...store.OpenOption) *store.Registry {
	t.Helper()
	opened, err := store.Open(testwait.Context(t), conn, opts...)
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
