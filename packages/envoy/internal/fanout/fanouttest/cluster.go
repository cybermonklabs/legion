//go:build natslive

package fanouttest

import (
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// ClusterSetting names the cluster Cluster starts: "image" for three containers of
// testnats.HubImage, the clustered hub's nats-server, which CI's natslive step sets; unset for
// three servers of the module's nats-server in this process, which need no container runtime.
const ClusterSetting = "ENVOY_FANOUT_TEST_CLUSTER"

// Members are the three servers of the cluster Cluster starts, whichever servers it runs.
type Members interface {
	// URLs are the members' client URLs, member i's at i; URL is all of them in one,
	// comma-separated.
	URLs() []string
	URL() string
	// Name is member i's server_name, as JetStream reports it in a stream's cluster information.
	Name(i int) string
	// Stop stops member i, keeping its store, and Start starts it again on that store.
	Stop(t testing.TB, i int)
	Start(t testing.TB, i int)
	// AwaitReady waits until the JetStream meta group has a leader that counts every running
	// member current, and JetStream answers through each running member.
	AwaitReady(t testing.TB)
}

// Hub is the three-server JetStream cluster Cluster starts, with the account layout of a rig
// (StartRig) and its users, as a fence-proof test drives it.
type Hub struct {
	Members
	Users
}

// Cluster starts the three-server cluster ClusterSetting names, with the account layout of a rig
// of config, removed when the test ends, and returns it once it is ready: so a fence-proof test
// runs on the hub's nats-server in CI and its controls run on the module's in a pod with no
// container runtime. Any other value of the setting fails the test.
func Cluster(t testing.TB, config RigConfig) *Hub {
	t.Helper()
	users := newUsers(t, config)
	authorization := users.authorization(t)
	switch setting := os.Getenv(ClusterSetting); setting {
	case "image":
		return &Hub{Members: imageHub{testnats.StartImageCluster(t, testnats.HubImage, 3, authorization)}, Users: users}
	case "":
		var cluster *testnats.Cluster
		if config.StoreRoom > 0 {
			cluster = testnats.StartClusterConfigOnMemoryFilesystem(t, 3, authorization, config.StoreRoom)
			RequireStoresInMemory(t, &Rig{Cluster: cluster})
		} else {
			cluster = testnats.StartClusterConfig(t, 3, authorization)
		}
		return &Hub{Members: processHub{cluster}, Users: users}
	default:
		t.Fatalf("%s is %q: want image, or unset for servers in this process", ClusterSetting, setting)
		return nil
	}
}

// Connect is a connection to every member as user, with opts after the user's own options, closed
// when the test ends. It fails the test on a refusal.
func (h *Hub) Connect(t testing.TB, user testnats.CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return h.connect(t, h.URL(), user, opts...)
}

// ConnectMember is Connect to member i alone.
func (h *Hub) ConnectMember(t testing.TB, i int, user testnats.CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	return h.connect(t, h.URLs()[i], user, opts...)
}

func (h *Hub) connect(t testing.TB, url string, user testnats.CatchupUser, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, url, "", append(user.Options(t), opts...)...)
	if err != nil {
		t.Fatalf("connect to %s as %s: %v", url, user.Public, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// ConnectOperators is a connection to every member as each store account's operator.
func (h *Hub) ConnectOperators(t testing.TB) Operators {
	t.Helper()
	return h.connectOperators(t, h.URL())
}

// MoveStreamLeader makes member i the leader of stream, with every copy current, asking as the
// operator of the store account that holds it (testnats.MoveStreamLeaderOn).
func (h *Hub) MoveStreamLeader(t testing.TB, stream string, i int) {
	t.Helper()
	conn := h.Connect(t, h.Operator(stream))
	defer conn.Close()
	testnats.MoveStreamLeaderOn(t, conn, stream, h.Name(i))
}

// imageHub is the Members of containers (testnats.StartImageCluster).
type imageHub struct{ *testnats.ImageCluster }

func (h imageHub) Stop(t testing.TB, i int)  { h.Member(i).Stop(t) }
func (h imageHub) Start(t testing.TB, i int) { h.Member(i).Start(t) }

// processHub is the Members of servers in this process (testnats.StartClusterConfig).
type processHub struct{ *testnats.Cluster }

func (h processHub) Stop(t testing.TB, i int)  { h.Servers[i].Stop(t) }
func (h processHub) Start(t testing.TB, i int) { h.Servers[i].Start(t) }
