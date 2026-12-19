//go:build unix

package proctest

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logtest"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CutRouteCluster gives each pair of members one proxy for all their routes,
// dialed by just one member. Cutting one member leaves the other two connected
// and the isolated member's client socket intact. No discovered route may bypass
// these explicit, non-advertised routes.
type CutRouteCluster struct {
	Servers []*natsserver.Server
	routes  [3][3]*testnats.Proxy
}

func StartCutRouteCluster(t *testing.T) *CutRouteCluster {
	t.Helper()
	c := &CutRouteCluster{}
	options := make([]*natsserver.Options, 3)
	members := make([]atomic.Pointer[natsserver.Server], 3)
	for i := range 3 {
		host := testport.LoopbackIP().String()
		options[i] = &natsserver.Options{
			ServerName: fmt.Sprintf("reclaim-%d", i), Host: host, Port: -1,
			NoLog: true, NoSigs: true, JetStream: true, StoreDir: t.TempDir(),
			JetStreamMaxMemory: 16 << 20, JetStreamMaxStore: 512 << 20,
			Cluster: natsserver.ClusterOpts{Name: "reclaim", Host: host, Port: -1, NoAdvertise: true},
		}
	}
	for i := range 3 {
		// The triangle has one dial per pair and one configured route per
		// member (JetStream requires one to start). This avoids duplicate-route
		// teardown after the metadata group first becomes current.
		j := (i + 1) % 3
		// The proxy owns its listener throughout startup. The member binds a
		// kernel-chosen route port, which is resolved only after it has bound.
		member := &members[j]
		proxy := testnats.StartRouteProxy(t, func() (string, error) {
			srv := member.Load()
			if srv == nil || srv.ClusterAddr() == nil {
				return "", errors.New("the NATS route listener has not started")
			}
			return srv.ClusterAddr().String(), nil
		})
		c.routes[i][j] = proxy
		route, err := url.Parse(proxy.URL())
		if err != nil {
			t.Fatal(err)
		}
		options[i].Routes = append(options[i].Routes, route)
	}
	for i, opts := range options {
		srv, err := natsserver.NewServer(opts)
		if err != nil {
			t.Fatal(err)
		}
		c.Servers = append(c.Servers, srv)
		members[i].Store(srv)
		t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
		go srv.Start()
	}
	c.AwaitReady(t)
	return c
}

// AwaitReady waits until each member has all pooled and system-account routes
// to both peers, all three members know the same metadata leader and have applied
// its state, and each member holds every member's JetStream statistics online
// (statisticsHeld), at startup or after restoring the routes, and
// until each member has JetStream enabled for the account and answers a
// JetStream account info through its own client port, so a create or a read
// sent to any member is served rather than refused as temporarily unavailable
// or as "no suitable peers for placement, peer offline".
func (c *CutRouteCluster) AwaitReady(t *testing.T) {
	t.Helper()
	testwait.Until(t, "three current members and one metadata leader", func() ([]string, bool) {
		leaders, ready := 0, true
		var states []string
		var metadataLeader string
		for _, srv := range c.Servers {
			current, leader := srv.JetStreamIsCurrent(), srv.JetStreamIsLeader()
			var peers []string
			if leader {
				peers = srv.JetStreamClusterPeers()
			}
			status, err := srv.Jsz(&natsserver.JSzOptions{})
			view := ""
			if err == nil && status.Meta != nil {
				view = status.Meta.Leader
			}
			if metadataLeader == "" {
				metadataLeader = view
			}
			acc, err := srv.LookupAccount("$G")
			enabled := err == nil && acc.JetStreamEnabled()
			states = append(states, fmt.Sprintf("%s routes=%d current=%v leader=%v peers=%v metadata=%s account=%v", srv.Name(), srv.NumRoutes(), current, leader, peers, view, enabled))
			ready = ready && srv.NumRemotes() == 2 && srv.NumRoutes() == 2*(natsserver.DEFAULT_ROUTE_POOL_SIZE+1) && current && enabled && view != "" && view == metadataLeader
			if leader {
				leaders++
				ready = ready && len(peers) == 3
			}
		}
		if err := statisticsHeld(c.Servers); err != nil {
			states = append(states, err.Error())
			ready = false
		}
		return states, ready && leaders == 1
	})
	for _, srv := range c.Servers {
		// testnats.Connect returns once JetStream's account info answers on it.
		testnats.Connect(t, srv.ClientURL()).Close()
	}
}

func (c *CutRouteCluster) URL(i int) string { return c.Servers[i].ClientURL() }

func (c *CutRouteCluster) Isolate(t *testing.T, member int) {
	t.Helper()
	for i := range 3 {
		for j := range 3 {
			if c.routes[i][j] != nil && (i == member || j == member) {
				c.routes[i][j].Cut()
			}
		}
	}
	testwait.Until(t, "the isolated member to have no route bypassing the proxies", func() (int, bool) {
		n := c.Servers[member].NumRoutes()
		return n, n == 0
	})
}

func (c *CutRouteCluster) Restore() {
	for i := range 3 {
		for j := range 3 {
			if c.routes[i][j] != nil {
				c.routes[i][j].Restore()
			}
		}
	}
}

// NewRigOn provisions the same stores and processors as NewRig on an explicit
// cluster endpoint. Every store uses copies replicas, including the CI bucket.
func NewRigOn(t *testing.T, uri string, copies int) *Rig {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	base := &intaketest.Rig{URL: uri, Conn: conn, JS: js, Logs: &logtest.Buffer{}}
	replicas := func(store *stores.Store) {
		switch {
		case store.Stream != nil:
			store.Stream.Replicas = copies
			for i := range store.Consumers {
				store.Consumers[i].Replicas = copies
			}
		case store.KeyValue != nil:
			store.KeyValue.Replicas = copies
		case store.Object != nil:
			store.Object.Replicas = copies
		}
	}
	intaketest.MakeStores(t, conn, replicas)
	return completeRig(t, base, copies, replicas)
}

// statisticsHeld reports a member that holds no online JetStream configuration
// and statistics of a member, its own record included, or nil when none does.
// It is testnats.Cluster.AwaitStatistics' rule (internal/testnats/statistics.go)
// for servers testnats did not start: nats-server v2.15.1's meta leader places a
// copy only on a member whose record it holds so (server/server.go:391-412), and
// with too few such members refuses a create with "no suitable peers for
// placement, peer offline". A meta leader elected after AwaitReady's leader
// check must hold them too, so every member is read, not the leader alone. The
// record, nodeToInfo, is unexported, so it is read through checked reflection,
// as testnats reads it, and a nats-server without its fields is the error.
func statisticsHeld(servers []*natsserver.Server) error {
	for _, srv := range servers {
		field := reflect.ValueOf(srv).Elem().FieldByName("nodeToInfo")
		if !field.IsValid() || field.Type() != reflect.TypeFor[sync.Map]() {
			return errors.New("nats-server's Server holds no nodeToInfo sync.Map (nats-server v2.15.1 server/server.go:391-412)")
		}
		held := map[string]bool{}
		var shapeErr error
		(*sync.Map)(unsafe.Pointer(field.UnsafeAddr())).Range(func(_, value any) bool {
			node := reflect.ValueOf(value)
			if node.Kind() != reflect.Struct {
				shapeErr = fmt.Errorf("nats-server's nodeToInfo holds a %T, not a nodeInfo", value)
				return false
			}
			name, offline, config, stats := node.FieldByName("name"), node.FieldByName("offline"), node.FieldByName("cfg"), node.FieldByName("stats")
			if name.Kind() != reflect.String || offline.Kind() != reflect.Bool || config.Kind() != reflect.Pointer || stats.Kind() != reflect.Pointer {
				shapeErr = fmt.Errorf("nats-server's %T holds no name, offline, cfg and stats", value)
				return false
			}
			held[name.String()] = !offline.Bool() && !config.IsNil() && !stats.IsNil()
			return true
		})
		if shapeErr != nil {
			return shapeErr
		}
		for _, peer := range servers {
			if !held[peer.Name()] {
				return fmt.Errorf("%s holds no online JetStream statistics of %s", srv.Name(), peer.Name())
			}
		}
	}
	return nil
}
