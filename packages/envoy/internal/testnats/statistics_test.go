//go:build unix

package testnats

import (
	"reflect"
	"strings"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// The cluster's statistics are not held while one member holds none of another's, as the
// registration of a route between them leaves that record, and are held once that member's next
// STATSZ has reached it: AwaitStatistics returns then.
func TestTheClustersStatisticsAreHeldOnceEveryMemberHoldsEveryMembersStatistics(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	cluster.AwaitStatistics(t)
	if err := cluster.statisticsHeld(); err != nil {
		t.Fatalf("after AwaitStatistics, statisticsHeld = %v, want nil", err)
	}

	forgetStatistics(t, cluster.Servers[0].natsServer(), cluster.Name(2))
	// The read follows the plant at once, and n3's STATSZ reaches n1 at most once in 250 ms
	// (server/events.go:1092-1153), so the record is read as the plant left it.
	if err := cluster.statisticsHeld(); err == nil || !strings.Contains(err.Error(), "member n1 holds no JetStream statistics of member n3") {
		t.Fatalf("with n1's record of n3 left as a route registration leaves it, statisticsHeld = %v, want n1 to hold no statistics of n3", err)
	}

	cluster.AwaitStatistics(t)
	records, err := peerRecords(cluster.Servers[0].natsServer())
	if err != nil {
		t.Fatal(err)
	}
	if record := records[cluster.Name(2)]; !record.statistics || record.offline {
		t.Fatalf("after AwaitStatistics, n1's record of n3 is %+v, want its statistics, online", record)
	}
}

// AwaitReady waits until every running member holds every running member's JetStream statistics,
// not only the member that currently leads the meta group: a follower whose record of a peer holds
// no statistics yet (as route registration leaves it, server/route.go:2375-2388) refuses a
// three-copy stream create with "no suitable peers for placement, peer offline" if it becomes meta
// leader before that peer's next STATSZ.
func TestAwaitReadyWaitsUntilEveryMemberHoldsEveryMembersStatistics(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	cluster.AwaitStatistics(t)

	follower := -1
	for i, server := range cluster.Servers {
		if !server.natsServer().JetStreamIsLeader() {
			follower = i
			break
		}
	}
	if follower < 0 {
		t.Fatal("no non-leader member in a three-member cluster")
	}
	peer := (follower + 1) % len(cluster.Servers)
	forgetStatistics(t, cluster.Servers[follower].natsServer(), cluster.Name(peer))

	cluster.AwaitReady(t)
	if err := cluster.statisticsHeld(); err != nil {
		t.Fatalf("after AwaitReady, statisticsHeld = %v, want nil", err)
	}
}

// forgetStatistics leaves srv's record of the member called name as the registration of a route
// between them leaves it (server/route.go:2372-2389, nats-server v2.15.1): no JetStream
// configuration and no statistics, until that member's next STATSZ.
func forgetStatistics(t *testing.T, srv *natsserver.Server, name string) {
	t.Helper()
	nodes, err := nodeToInfo(srv)
	if err != nil {
		t.Fatal(err)
	}
	forgot := false
	nodes.Range(func(key, value any) bool {
		node := reflect.ValueOf(value)
		if node.FieldByName("name").String() != name {
			return true
		}
		forgotten := reflect.New(node.Type()).Elem()
		forgotten.Set(node)
		for _, fieldName := range []string{"cfg", "stats"} {
			pointer := forgotten.FieldByName(fieldName)
			reflect.NewAt(pointer.Type(), unsafe.Pointer(pointer.UnsafeAddr())).Elem().SetZero()
		}
		nodes.Store(key, forgotten.Interface())
		forgot = true
		return false
	})
	if !forgot {
		t.Fatalf("the server holds no record of member %s", name)
	}
}
