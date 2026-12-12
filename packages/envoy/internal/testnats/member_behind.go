//go:build unix

package testnats

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
)

// HoldMemberBehind restarts member i of the cluster, a member that holds a copy of stream, a stream
// of three copies that allows direct gets, so that its copy takes none of the stream's writes from
// then on while the member serves its clients as before: a write or a leader read
// ($JS.API.STREAM.MSG.GET) one of them sends crosses to the stream's leader and is answered from
// there, and a direct get one of them sends is answered by the member's own copy alone, which holds
// none of the writes made after the hold. config is what the cluster's start appended to every
// member's configuration (StartClusterConfig), which the member keeps. It returns once the stream
// has a leader on another member and member i answers a direct get of the stream, with the func
// that starts the member again as it was and waits until its copy holds every write; that func
// runs once however often it is called.
//
// The member's stream group has no leader as far as it knows, so from 10 seconds after the hold it
// answers a leader read of the stream itself, with JetStream's 503 for no leader, before the
// leader's answer can cross (nats-server v2.15.1 jetstream_cluster.go:1500-1540, isGroupLeaderless
// after lostQuorumInterval): a test makes its reads through the member within that time.
func (c *Cluster) HoldMemberBehind(t testing.TB, i int, config, stream string) func() {
	t.Helper()
	js := c.JetStream(t)
	info := AwaitSettledStream(t, js, stream)
	if info.Config.Replicas != 3 || !info.Config.AllowDirect {
		t.Fatalf("stream %s holds %d copies and allows direct gets %t, want three copies and direct gets", stream, info.Config.Replicas, info.Config.AllowDirect)
	}
	member := c.Name(i)
	hosts := info.Cluster.Leader == member
	for _, peer := range info.Cluster.Replicas {
		hosts = hosts || peer.Name == member
	}
	if !hosts {
		t.Fatalf("member %s holds no copy of stream %s", member, stream)
	}
	routes := make([]string, len(c.routes))
	for j, route := range c.routes {
		routes[j] = route.listener.Addr().String()
	}
	host := c.routes[i].listener.Addr().(*net.TCPAddr).IP.String()
	plain := clusterConfig(i, routes, host, c.fileStoreLimit)
	// The permissions belong in the member's own cluster block, the last of clusterConfig's: a
	// second cluster block would replace it whole, since a key's last value wins in a nats-server
	// configuration.
	block, ok := strings.CutSuffix(plain, "}\n")
	if !ok {
		t.Fatalf("member %s's configuration does not end with its cluster block:\n%s", member, plain)
	}
	group := "$NRG.*." + info.Cluster.RaftGroup
	direct := "$JS.API.DIRECT.GET." + stream
	// A route permission governs each route the member makes from its start, and a restart, not a
	// reload, sets it: a reload updates one route of each account (nats-server v2.15.1
	// reload.go:2490-2500), so the leader's route could keep carrying the stream's writes. The
	// import deny sends no other member the member's interest in its stream group's Raft subjects,
	// so no append reaches its copy (route.go:1887 and 2543-2549); the export deny takes no other
	// member's interest in them, so its votes reach no one and cannot unseat the leader, and none
	// in the stream's direct gets, so its clients' direct gets reach its own copy alone rather than
	// any copy the queue group picks (route.go:1681, client.go:5640-5700).
	held := block + fmt.Sprintf("  permissions {\n    import { deny: [%q] }\n    export { deny: [%q, %q, %q] }\n  }\n}\n", group, group, direct, direct+".>")
	c.Servers[i].Restart(t, held+config)
	c.AwaitReady(t)
	// The restart closed every connection to member i, and a read through the member itself would
	// meet its own answer that the stream has no leader, so the reads go through another member.
	js = c.MemberJetStream(t, (i+1)%len(c.Servers))
	AwaitStreamLeader(t, js, stream, member)
	// A member started again subscribes to the stream's direct gets only once it hears the stream's
	// leader (jetstream_cluster.go:4557-4562 and 4774-4781), which a held member never does, and at
	// once on an update that allows them again (stream.go:2880-2888), which reaches it through the
	// meta group.
	withoutDirect := info.Config
	withoutDirect.AllowDirect = false
	UpdateStream(t, js, withoutDirect)
	UpdateStream(t, js, info.Config)
	conn := Connect(t, c.Servers[i].URL())
	defer conn.Close()
	until(t, boundOf(t), fmt.Sprintf("member %s, held behind, to answer a direct get of stream %s", member, stream), func() (string, bool) {
		_, err := conn.Request(direct, []byte(`{"seq":1}`), readWait)
		if err != nil {
			return err.Error(), false
		}
		return "answered", true
	})
	return sync.OnceFunc(func() {
		c.Servers[i].Restart(t, plain+config)
		c.AwaitReady(t)
		c.AwaitReplicated(t, stream)
	})
}
