//go:build natslive

package fanouttest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// ClusterSetting names the cluster Cluster starts: "image" for three containers of
// testnats.HubImage, the clustered hub's nats-server, which CI's natslive step sets; unset for
// three servers of the module's nats-server in this process, which need no container runtime.
const ClusterSetting = "ENVOY_FANOUT_TEST_CLUSTER"

// Hub is the three-server JetStream cluster Cluster starts, as a fence-proof test drives it,
// whichever servers it runs. Its members admit a client with no credential.
type Hub interface {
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
	// MoveStreamLeader makes member i the leader of stream, with every copy current.
	MoveStreamLeader(t testing.TB, stream string, i int)
}

// Cluster starts the three-server cluster ClusterSetting names, removed when the test ends, and
// returns it once it is ready: so a fence-proof test runs on the hub's nats-server in CI and its
// controls run on the module's in a pod with no container runtime. Any other value of the setting
// fails the test.
func Cluster(t testing.TB) Hub {
	t.Helper()
	switch setting := os.Getenv(ClusterSetting); setting {
	case "image":
		return imageHub{testnats.StartImageCluster(t, testnats.HubImage, 3, "")}
	case "":
		return processHub{testnats.StartCluster(t, 3)}
	default:
		t.Fatalf("%s is %q: want image, or unset for servers in this process", ClusterSetting, setting)
		return nil
	}
}

// imageHub is a Hub of containers (testnats.StartImageCluster).
type imageHub struct{ *testnats.ImageCluster }

func (h imageHub) Stop(t testing.TB, i int)  { h.Member(i).Stop(t) }
func (h imageHub) Start(t testing.TB, i int) { h.Member(i).Start(t) }

// processHub is a Hub of servers in this process (testnats.StartCluster).
type processHub struct{ *testnats.Cluster }

func (h processHub) Stop(t testing.TB, i int)  { h.Servers[i].Stop(t) }
func (h processHub) Start(t testing.TB, i int) { h.Servers[i].Start(t) }
