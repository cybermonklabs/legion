//go:build unix

package testnats

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// settledMeta, AwaitReady's condition, refuses a cluster whose routes are not settled, whatever
// its meta group's state, and is nil once they are. Each row feeds it every member's routes from a
// reader of the row's own over a ready cluster: a member with no route to one peer, one route that
// started less than routeSettle ago, and a route set that changes between the read before metaReady
// and the read after it, each refused naming that state; and every member routed to every peer
// over routes that have stood a minute, nil.
func TestAwaitReadysConditionRefusesRoutesThatAreNotSettled(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	// routes is a member's route to each other member, route id 1, started at started.
	routes := func(srv *natsserver.Server, started time.Time, skip string) []*natsserver.RouteInfo {
		var list []*natsserver.RouteInfo
		for i := range cluster.Servers {
			if name := cluster.Name(i); name != srv.Name() && name != skip {
				list = append(list, &natsserver.RouteInfo{Rid: 1, RemoteName: name, Start: started})
			}
		}
		return list
	}
	settled := time.Now().Add(-time.Minute)
	first, second := cluster.Name(0), cluster.Name(1)
	var reads atomic.Int32
	for _, row := range []struct {
		name string
		read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)
		want string
	}{
		{"a member with no route to a peer", func(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
			if srv.Name() == first {
				return routes(srv, settled, second), nil
			}
			return routes(srv, settled, ""), nil
		}, "member " + first + " has no route to member " + second},
		{"a route younger than routeSettle", func(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
			if srv.Name() == first {
				return routes(srv, time.Now(), ""), nil
			}
			return routes(srv, settled, ""), nil
		}, "member " + first + "'s route 1 to "},
		{"a route set that changes while the records are read", func(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
			list := routes(srv, settled, "")
			// The first member is read first in each pass, so each of its reads starts a pass.
			if srv.Name() == first && reads.Add(1) > 1 {
				list[0].Rid = 2
			}
			return list, nil
		}, "the routes changed while the members' records were read"},
		{"every route settled", func(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
			return routes(srv, settled, ""), nil
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := cluster.settledMeta(row.read)
			switch {
			case row.want == "" && err != nil:
				t.Fatalf("settledMeta = %v, want nil", err)
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("settledMeta = %v, want a refusal naming %q", err, row.want)
			}
		})
	}
}

// AwaitReady after a member's restart returns only once every route to and from that member has
// stood routeSettle. The row restarts a member and waits until metaReady alone holds; it judges
// the restart only when some route of the member is then younger than routeSettle, so a wait
// without the settled routes would return at once with that route young. A restart whose meta
// group took longer than routeSettle proves nothing either way, and the row restarts again.
func TestAwaitReadyAfterARestartReturnsOnceTheMembersRoutesHaveSettled(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	member := cluster.Name(2)
	// memberRoutesOf is every route to and from member, each as the running member that reports it.
	type reported struct {
		by    string
		route *natsserver.RouteInfo
	}
	memberRoutesOf := func() []reported {
		var list []reported
		for i, server := range cluster.Servers {
			routes, err := memberRoutes(server.natsServer())
			if err != nil {
				t.Fatalf("read member %s's routes: %v", cluster.Name(i), err)
			}
			for _, route := range routes {
				if cluster.Name(i) == member || route.RemoteName == member {
					list = append(list, reported{by: cluster.Name(i), route: route})
				}
			}
		}
		return list
	}
	for attempt := 1; attempt <= restartAttempts; attempt++ {
		cluster.Servers[2].Stop(t)
		cluster.AwaitReady(t)
		cluster.Servers[2].Start(t)
		until(t, boundOf(t), "metaReady to hold after member "+member+"'s restart", func() (error, bool) {
			err := cluster.metaReady(peerRecords)
			return err, err == nil
		})
		young := false
		for _, r := range memberRoutesOf() {
			young = young || time.Since(r.route.Start) < routeSettle
		}
		if !young {
			continue
		}
		cluster.AwaitReady(t)
		returned := time.Now()
		for _, r := range memberRoutesOf() {
			if age := returned.Sub(r.route.Start); age < routeSettle {
				t.Fatalf("AwaitReady returned with member %s's route %d to %s %s old, want at least %s", r.by, r.route.Rid, r.route.RemoteName, age.Round(time.Millisecond), routeSettle)
			}
		}
		return
	}
	t.Fatalf("in each of %d restarts of member %s, metaReady held only once its routes had stood %s, so no restart tested the settled routes", restartAttempts, member, routeSettle)
}

// restartAttempts bounds the restarts the row above makes before one whose meta group is ready
// while a route of the restarted member is younger than routeSettle.
const restartAttempts = 5
