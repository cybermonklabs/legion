//go:build unix

package testnats

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// A server started Announcing a version gives a client that version as the server's own in every
// INFO it sends: the first, the one nats-server sends with its first PONG (client.go processPing,
// ConnectInfo), and one a config reload makes it send later, once a route to a second server puts
// that server's client URL in its connect_urls (updateServerINFOAndSendINFOToClients). nats.go
// applies each INFO whole (processAsyncInfo), so a relay that wrote the version into the first
// alone would leave the client reading the linked server's own after the next, and a refusal that
// reads ConnectedServerVersion would pass or fail on the wrong release.
func TestEveryInfoCarriesTheAnnouncedVersion(t *testing.T) {
	t.Parallel()
	const version = "2.10.29"
	other, _ := StartConfig(t, announceClusterConfig(), nil, true)
	server, uri := StartConfig(t, announceClusterConfig(), nil, true, Announcing(version))

	discovered := make(chan string, 1)
	conn, err := natsgo.Connect(uri, natsgo.NoReconnect(), natsgo.Name(t.Name()),
		natsgo.DiscoveredServersHandler(func(conn *natsgo.Conn) {
			select {
			case discovered <- conn.ConnectedServerVersion():
			default:
			}
		}))
	if err != nil {
		t.Fatalf("connect to the announcing server: %v", err)
	}
	t.Cleanup(conn.Close)
	if got := conn.ConnectedServerVersion(); got != version {
		t.Fatalf("the client reads version %s at its connect, want the announced %s", got, version)
	}
	// The server sends its second INFO with the PONG of the connect's PING, and the client reads
	// its stream in order, so once a flush's PONG has come that INFO has been applied.
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := conn.ConnectedServerVersion(); got != version {
		t.Fatalf("the client reads version %s after the INFO of its first PONG, want the announced %s", got, version)
	}

	route, err := other.clusterAddress()
	if err != nil {
		t.Fatalf("read the second server's route address: %v", err)
	}
	if err := server.Reload(t, announceClusterConfig("nats-route://"+route)); err != nil {
		t.Fatalf("reload the announcing server with a route to the second server: %v", err)
	}
	if got := receive(t, boundOf(t), "the INFO that names the second server's client URL", discovered); got != version {
		t.Fatalf("the client reads version %s once the INFO the reload made the server send named the second server, want the announced %s", got, version)
	}
	if servers := conn.DiscoveredServers(); len(servers) == 0 {
		t.Fatal("the client discovered no server, so no INFO after the reload reached it")
	}
	if got := conn.ConnectedServerVersion(); got != version {
		t.Fatalf("the client reads version %s after the reload, want the announced %s", got, version)
	}
}

// announceClusterConfig is the configuration of a server of TestEveryInfoCarriesTheAnnouncedVersion:
// a cluster listener and routes, and no user, so a client with no credential is admitted. The
// cluster advertises its client URLs (no no_advertise), so a route that joins makes each server
// send its clients an INFO.
func announceClusterConfig(routes ...string) string {
	quoted := make([]string, len(routes))
	for index, route := range routes {
		quoted[index] = fmt.Sprintf("%q", route)
	}
	return fmt.Sprintf("cluster {\n  name: \"announce\"\n  listen: \"127.0.0.1:-1\"\n  routes: [ %s ]\n}\n", strings.Join(quoted, ", "))
}
