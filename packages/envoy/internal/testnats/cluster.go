//go:build unix

package testnats

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testport"
)

// Cluster is n nats-servers in this test process, routed to each other with JetStream clustered
// across them, as a replicated hub runs. Each member is a Server start made, so Stop and Start work
// on one member as on a lone server: a restart keeps the member's store, its client URL and its
// route URL.
type Cluster struct {
	Servers []*Server
	// OnStoredRead lets a forced-order test release a held store only after the waiter has
	// observed it short. Set it before AwaitStreamStored and do not change it during that call.
	OnStoredRead func(err error)
	// routes are the relays of the members' route ports, member i's at i, which FreezeRoutes
	// freezes to hold every message between the members.
	routes []*relay
	// readySeed is the seed of the nkey user AwaitReady asks each member's JetStream as, "" for a
	// cluster whose members admit a client with no credential (StartClusterConfig). A member of a
	// StartClusterWithCallout cluster reloaded with ReloadMember must keep that user in its
	// configuration, or AwaitReady waits on it until the test's deadline.
	readySeed string
	// fileStoreLimit is the file store limit every member's configuration gives it, which
	// ReloadMember keeps, or noFileStoreLimit.
	fileStoreLimit FileStoreLimit
}

// StartCluster runs a cluster of n servers with JetStream, each with a store of its own, shut down
// when the test ends, and returns it once JetStream answers on every member with a meta leader that
// knows all n (AwaitReady).
//
// A member's routes, like its clients, go through a relay this process owns: the member listens
// for routes on a port it picks at each start, and advertises the relay's port, which it holds for
// the test's life, as its route URL. Every member's configuration names every relay's port as a
// route, its own included (nats-server ignores a route to itself, and counts the routes to size
// the JetStream meta group when it bootstraps). So no port is chosen by binding and releasing it,
// which another process could take in between, and a member restarted on a new route port is still
// found where its peers' configurations say. Members do not advertise their own client ports, so a
// client reaches each one only through its relay, and a stopped member's URL refuses as a stopped
// lone server's does.
func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return StartClusterConfig(t, n, "")
}

// StartClusterConfig is StartCluster with config added to the end of every member's configuration,
// as an authorization block that every member enforces alike. AwaitReady connects to each member
// with no credential and asks JetStream for its account info, so a config that declares users names
// a no_auth_user whose account has JetStream.
func StartClusterConfig(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startCluster(t, "", n, config)
	cluster.awaitInitial(t)
	return cluster
}

// StartClusterConfigWithSeed is StartClusterConfig for a config that admits no client without a
// credential: AwaitReady connects as the nkey user of seed instead, which config must admit
// without a callout and let publish to $JS.API.INFO.
func StartClusterConfigWithSeed(t testing.TB, n int, config, seed string) *Cluster {
	t.Helper()
	if seed == "" {
		t.Fatal("a readiness user seed is required")
	}
	cluster := noFileStoreLimit.startCluster(t, "", n, config)
	cluster.readySeed = seed
	cluster.awaitInitial(t)
	return cluster
}

// awaitInitial measures only construction, including any recovery inside AwaitReady.
// With observations disabled it adds no clock read or member allocation.
func (c *Cluster) awaitInitial(t testing.TB) {
	t.Helper()
	began := observeBegin()
	c.AwaitReady(t)
	if began.IsZero() {
		return
	}
	took := time.Since(began)
	members := make([]string, len(c.Servers))
	for i, server := range c.Servers {
		members[i] = server.id
	}
	writeTiming(t, "nats-ready", took, "", "cluster", members)
}

// FileStoreLimit is a file store limit in bytes, which each member of a cluster started through
// its methods takes as its JetStream max_file_store. A member started without one (StartCluster)
// takes 75% of the free disk of its store's directory, which nats-server reads as it starts
// (dynJetStreamConfig and diskAvailable, nats-server v2.15.1 server/jetstream.go:2820-2825 and
// server/disk_avail.go:23-37), and the meta leader places no stream on a member whose store lacks
// room for the stream's byte limit (selectPeerGroup, server/jetstream_cluster.go:10809-10838). So a
// test whose streams declare byte limits past what a test machine's disk gives, as three copies of
// a production stream's do, gives its members a limit: nats-server takes an explicit limit as
// given, with no read of the disk (server/jetstream.go:2820-2822), and a stream reserves its byte
// limit in the store without writing it.
type FileStoreLimit int64

// LargeFileStoreLimit is a limit nats-server takes as given, above the revisions stream's
// reservation on each member.
const LargeFileStoreLimit FileStoreLimit = 1 << 40

// noFileStoreLimit is the limit of a cluster StartCluster, StartClusterConfig or
// StartClusterWithCallout starts: its members' configurations name none, as `jetstream {}`.
const noFileStoreLimit FileStoreLimit = 0

// StartCluster is StartCluster with each member taking l as its file store limit.
func (l FileStoreLimit) StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	l.require(t)
	cluster := l.startCluster(t, "", n, "")
	cluster.awaitInitial(t)
	return cluster
}

// require fails t unless l is a limit of at least one byte: nats-server reads a max_file_store of 0
// as no file store at all, not as the default a cluster with no limit takes.
func (l FileStoreLimit) require(t testing.TB) {
	t.Helper()
	if l <= 0 {
		t.Fatalf("a member's file store limit is a number of bytes above 0, not %d", int64(l))
	}
}

// startCluster starts the n members StartClusterConfig describes, each taking l as its file store
// limit, or none for noFileStoreLimit, each member's directory made in parent as startIn makes it,
// and each member's relay listening on a loopback address of its own (testport.ListenLoopback),
// and returns without waiting for JetStream.
func (l FileStoreLimit) startCluster(t testing.TB, parent string, n int, config string) *Cluster {
	t.Helper()
	if n < 2 {
		t.Fatalf("a cluster needs at least 2 servers, not %d", n)
	}
	members := make([]atomic.Pointer[Server], n)
	routes := make([]string, n)
	listeners := make([]net.Listener, n)
	relays := make([]*relay, n)
	for i := range n {
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("hold member %d's route port: %v", i, err)
		}
		tcpListener, ok := listener.(*net.TCPListener)
		if !ok {
			_ = listener.Close()
			t.Fatalf("hold member %d's route port: got %T, want *net.TCPListener", i, listener)
		}
		listeners[i] = listener
		routes[i] = listener.Addr().String()
		member := &members[i]
		routeRelay := newRelay(tcpListener, func() (string, error) {
			server := member.Load()
			if server == nil {
				return "", errors.New("the NATS server has not started")
			}
			return server.clusterAddress()
		}, false, "")
		t.Cleanup(func() { routeRelay.Close(t) })
		relays[i] = routeRelay
	}
	cluster := &Cluster{Servers: make([]*Server, n), routes: relays, fileStoreLimit: l}
	for i := range n {
		server := startIn(t, parent, clusterConfig(i, routes, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+config, []string{"-js"}, nil)
		server.name = memberName(i)
		members[i].Store(server)
		cluster.Servers[i] = server
	}
	return cluster
}

// clusterConfig is the configuration of member i of a cluster whose route relays listen at routes,
// and whose members take limit as their file store limit (jetStreamConfig). The member's own route
// listener takes host, the address of its route relay (testport.LoopbackIP).
func clusterConfig(i int, routes []string, host string, limit FileStoreLimit) string {
	urls := make([]string, len(routes))
	for j, route := range routes {
		urls[j] = fmt.Sprintf("%q", "nats-route://"+route)
	}
	return fmt.Sprintf(`server_name: %q
%s
cluster {
  name: "envoy-test"
  listen: %q
  advertise: %q
  no_advertise: true
  routes: [ %s ]
}
`, memberName(i), limit.jetStreamConfig(), net.JoinHostPort(host, "-1"), routes[i], strings.Join(urls, ", "))
}

// jetStreamConfig is the JetStream block of a member's configuration: `jetstream {}` with
// noFileStoreLimit, and `jetstream { max_file_store: <l> }` with a limit.
func (l FileStoreLimit) jetStreamConfig() string {
	if l == noFileStoreLimit {
		return "jetstream {}"
	}
	return fmt.Sprintf("jetstream { max_file_store: %d }", int64(l))
}

// memberName is member i's server_name.
func memberName(i int) string { return fmt.Sprintf("n%d", i+1) }

// Name is member i's server_name (Server.Name).
func (c *Cluster) Name(i int) string { return c.Servers[i].Name() }

// FreezeRoutes stops the members' routes moving bytes, in either direction, and returns the func
// that thaws them, which runs once however often it is called. Every route keeps its connection,
// as Server.Freeze keeps a client's: no member hears another until the thaw, so a replicated
// stream's leader takes a publish its own clients send it and cannot store it, since no follower
// hears the proposal, and a second publish under the same message id meanwhile is refused as
// still in process (nats-server's JSStreamDuplicateMessageConflict).
func (c *Cluster) FreezeRoutes(t testing.TB) func() {
	t.Helper()
	thaws := make([]func(), len(c.routes))
	for i, route := range c.routes {
		thaws[i] = route.freeze()
	}
	return func() {
		for _, thaw := range thaws {
			thaw()
		}
	}
}

// Member is the index of the member whose server_name is name, or -1 when none has it.
func (c *Cluster) Member(name string) int {
	for i := range c.Servers {
		if c.Name(i) == name {
			return i
		}
	}
	return -1
}

// WithoutInterest is the server_name of each running member that holds no interest in subject in
// its global account: no subscription of its own clients matches it, and none its routes carry.
// A subscription made on one member reaches the others over the cluster's routes after that member
// processes it, so for a moment the others route nothing to it: a message they publish on subject
// reaches no subscriber. The read is each member's account in this process, so it needs no
// connection and no credential.
func (c *Cluster) WithoutInterest(subject string) []string {
	var without []string
	for i, server := range c.Servers {
		if srv := server.natsServer(); srv != nil && !srv.GlobalAccount().SubscriptionInterest(subject) {
			without = append(without, c.Name(i))
		}
	}
	return without
}

// URLs are the members' client URLs, each the same for the test's life.
func (c *Cluster) URLs() []string {
	urls := make([]string, len(c.Servers))
	for i, server := range c.Servers {
		urls[i] = server.URL()
	}
	return urls
}

// URL is every member's client URL in one, comma-separated, as nats.go takes a server list: a
// client connects to whichever member answers and reconnects to another.
func (c *Cluster) URL() string { return strings.Join(c.URLs(), ",") }

// AwaitReady waits until one running member leads the JetStream meta group, that leader counts
// every running member, and no stopped one, as an online peer, every running member is current
// with it, has been heard by another running member's meta group since its own start (heard), and
// holds every running member's JetStream statistics (statisticsHeld), while every running member
// routes to every other running member over at least one pool connection, every route connection
// has stood at least routeSettle, and the connections stay the same while those records are read
// (routeSet). JetStream answers an
// account info request on every running member, and every running member's routes hold the reply
// wildcard that request made on every other running member (replyRoutesReady), each until the end
// of a wait on a server's own fact (testDeadline). Every cluster start waits for it, and a test
// calls it again after it stops, starts, restarts, reloads or lame-ducks a member, before it asks
// JetStream for anything that needs the meta group, a three-copy create, raise or restore
// included.
//
// The settled routes keep a later three-copy create, raise or restore placeable: a pool connection
// that registers as the only pool connection between two members makes each store the other's
// record with no JetStream statistics until the other's next STATSZ, up to 10 s later, and a meta
// leader holding such a record refuses the create, "no suitable peers for placement, peer offline"
// (statisticsHeld). A duplicate route nats-server drops while the cluster forms registers so about
// 1 s later (routeSettle); routes that have each stood routeSettle, with a pool connection between
// every two members, and did not change while the records were read have no such registration
// pending. A drop of every pool connection between two members after the wait still clears the
// record.
// The cost: each call waits until every route has stood routeSettle, so a call right after a member
// restarts takes at least routeSettle.
//
// The wait ends on that state, not on a fixed time, and a cluster that never converges fails the
// wait naming the state it waited for, before go test ends the binary. A fixed 30 s bound fails on
// a loaded machine, whose meta leader can count 2 of the 3 running members online, no member mute.
//
// On a linked nats-server that can start a mute member (startsMute), a member that no other
// running member's meta group hears from within muteAfter is restarted, at most muteRestarts times
// in one call. Each restart starts the listening over for every member, since a restarted member
// has heard no one yet. On any other server a member nobody has heard yet is slow, not mute, and
// the wait waits for it on the state above alone: a restart there would be decided by a span and
// not by a fact, so a loaded machine would restart a member that was only slow, which costs the
// wait time and the clients on that member their connection.
//
// nats-server 2.10.29, which forced-order.sh still links with -server 2.10.29, can start a member
// whose every Raft message is dropped: its setSystemAccount starts the Raft send queue's goroutine
// (server/server.go:1710), which registers its client with s.SystemAccount() (server/sendq.go:48,
// newSendQ() taking no account) before setSystemAccount stores the account (server/server.go:1720),
// and a client with no account delivers nothing (server/client.go:3882). Under -race on two CPUs
// with four test processes, 29 of 1,920 fresh clusters had such a member. The leader of a fresh
// cluster never counts it online, since its peer set holds only the members that answered it. After
// a restart the leader counts it from the peer set it recovered and from the statistics the member
// sends through another queue, and the member's recovered log makes it current, so only the wait
// for every member to be heard since its start finds it. Left in the cluster, it campaigns in each
// group whose leader it has not heard yet and is never heard, so its term passes the leader's, it
// refuses the leader's appends, and its copies store nothing more. nats-server v2.15.1 hands the
// queue its account instead: newSendQ(acc) stores it and the loop registers sq.a
// (server/sendq.go:35-48), and both callers pass it (server/server.go:1898,
// server/raft_transport.go:74).
func (c *Cluster) AwaitReady(t testing.TB) {
	t.Helper()
	c.awaitMeta(t)
	for _, server := range c.Servers {
		if server.running() {
			connectAs(t, server.URL(), c.readySeed).Close()
		}
	}
	c.awaitReplyRoutes(t)
}

// awaitReplyRoutes waits, until testDeadline (until), for replyRoutesReady.
func (c *Cluster) awaitReplyRoutes(t testing.TB) {
	t.Helper()
	untilErr(t, boundOf(t), "every running member's routes to hold every other running member's JetStream reply wildcard", func() (error, bool) {
		err := c.replyRoutesReady()
		return err, err == nil
	})
}

// replyRoutesReady reports why a running member could still drop the answer to the first
// JetStream request a client sends through another running member, or nil when none can.
//
// A client's JetStream request crosses its account's import of the system account's $JS.API.>
// service, and the member it entered through gives it a reply subject under the system account's
// reply wildcard, _R_.<prefix>.>, and the answer comes back on that subject through the member's
// routes. nats-server makes the wildcard, and sends it to the member's routes, only at the first
// such request through the member (newServiceReply, server/accounts.go:2504-2522 in v2.15.1; the
// routes get it from updateRouteSubscriptionMap, server/route.go:2553-2723), while the request
// goes on at once. v2.15.4 (server/accounts.go:2702-2711, nats-io/nats-server#8929) makes a
// concurrent first request wait for the member's own subscription to the wildcard, not for its
// routes, so what follows holds there too. A member that hears the request from the entry member
// hears the wildcard before it on the same route, so its answer comes back: the meta leader's
// answer to an account info (server/jetstream_api.go:1461-1475) did, for the first request through
// each member of 1,000 fresh clusters. The answer to a consumer update comes from the consumer's
// leader once it applies the meta leader's Raft commit (server/jetstream_cluster.go:7840-7856 and
// 9045-9145 for a one-copy consumer, 7891-7928 for a replicated one). When that leader is a third
// member, the commit reaches it on another route than the wildcard, can arrive first, and the
// answer is dropped.
// TestThePrepareOperatorRaisesThresholdsAndWritesTheCohort lost that update so in 6 of 48,000
// plain runs on two CPUs in the build cluster, and in envoy-go job 140166810178.
func (c *Cluster) replyRoutesReady() error {
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		wildcards, err := replyWildcards(srv)
		if err != nil {
			return fmt.Errorf("member %s: %w", c.Name(i), err)
		}
		if len(wildcards) == 0 {
			return fmt.Errorf("member %s has no reply wildcard: no request has entered it yet", c.Name(i))
		}
		for j, other := range c.Servers {
			otherSrv := other.natsServer()
			if j == i || otherSrv == nil {
				continue
			}
			routed, err := routedSubjects(otherSrv)
			if err != nil {
				return fmt.Errorf("member %s: %w", c.Name(j), err)
			}
			for _, wildcard := range wildcards {
				if !routed[wildcard] {
					return fmt.Errorf("member %s has not heard member %s's reply wildcard %s", c.Name(j), c.Name(i), wildcard)
				}
			}
		}
	}
	return nil
}

// replyWildcards are the reply wildcards, _R_.<prefix>.>, of srv's system account: its own
// subscriptions, which its routes carry to the other members.
func replyWildcards(srv *natsserver.Server) ([]string, error) {
	system := srv.SystemAccount()
	if system == nil {
		return nil, errors.New("no system account")
	}
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: system.GetName(), Limit: math.MaxInt32})
	if err != nil {
		return nil, err
	}
	var wildcards []string
	for _, sub := range subs.Subs {
		if tokens := strings.Split(sub.Subject, "."); len(tokens) == 3 && tokens[0] == "_R_" && tokens[2] == ">" {
			wildcards = append(wildcards, sub.Subject)
		}
	}
	return wildcards, nil
}

// routedSubjects are the subjects of every subscription srv's routes hold for the other members.
func routedSubjects(srv *natsserver.Server) (map[string]bool, error) {
	routes, err := srv.Routez(&natsserver.RoutezOptions{Subscriptions: true})
	if err != nil {
		return nil, err
	}
	routed := map[string]bool{}
	for _, route := range routes.Routes {
		for _, subject := range route.Subs {
			routed[subject] = true
		}
	}
	return routed, nil
}

// AwaitInterest waits until every running member of the cluster holds interest in subject in its
// global account, each member until the end of a wait on a server's own fact (testDeadline): a
// subscription of one of its own clients, or one another member's route carried to it. A member
// hears a subscription made through another member only over the one route connection its
// account's pool index names (nats-server v2.15.1 updateRouteSubscriptionMap,
// server/route.go:2640-2684), which carries it when the subscription is made, or later, when that
// connection comes up (sendSubsToRoute, route.go:2430); AwaitReady reads the system account's
// routes and says nothing of the global account's. Until a member has heard it, a message it
// publishes on subject reaches no one.
func (c *Cluster) AwaitInterest(t testing.TB, subject string) {
	t.Helper()
	for i, server := range c.Servers {
		if !server.running() {
			continue
		}
		until(t, boundOf(t), fmt.Sprintf("member %s to hold interest in %s", c.Name(i), subject), func() (string, bool) {
			srv := server.natsServer()
			held := srv != nil && srv.GlobalAccount().SubscriptionInterest(subject)
			return fmt.Sprintf("interest %t", held), held
		})
	}
}

// AwaitAccountInterest is AwaitInterest in the account named account rather than the global
// account: a cluster whose configuration declares accounts (StartCatchupCluster) holds each
// client's subscriptions in that client's account, and a member hears another member's
// subscription there over its routes, as AwaitInterest says of the global account. A subscription
// that crosses a stream import counts in the exporting account too, where nats-server keeps a
// shadow of it that the member's routes carry, so a publish in the exporting account reaches it
// once every member holds that interest.
func (c *Cluster) AwaitAccountInterest(t testing.TB, account, subject string) {
	t.Helper()
	for i, server := range c.Servers {
		if !server.running() {
			continue
		}
		until(t, boundOf(t), fmt.Sprintf("member %s to hold interest in %s in account %s", c.Name(i), subject, account), func() (string, bool) {
			srv := server.natsServer()
			if srv == nil {
				return "the member is stopped", false
			}
			held, err := srv.LookupAccount(account)
			if err != nil {
				return err.Error(), false
			}
			interest := held.SubscriptionInterest(subject)
			return fmt.Sprintf("interest %t", interest), interest
		})
	}
}

// awaitMeta is AwaitReady's wait for the meta group and the settled routes, until testDeadline
// (until), read once as it begins, restarting a mute member as AwaitReady says on a server that can
// start one (startsMute).
func (c *Cluster) awaitMeta(t testing.TB) {
	t.Helper()
	// listening is when the wait began listening for the members: its call, or its last restart.
	listening := time.Now()
	restarts := 0
	untilErr(t, boundOf(t), "the JetStream meta group to be ready on every running member, over settled routes", func() (error, bool) {
		err := c.settledMeta(memberRoutes)
		if err == nil {
			return nil, true
		}
		if startsMute[natsserver.VERSION] && restarts < muteRestarts {
			if i := c.mute(time.Since(listening)); i >= 0 {
				t.Logf("restart cluster member %s: no other member's JetStream meta group heard from it within %s (%v)", c.Name(i), muteAfter, err)
				c.Servers[i].stop(t)
				c.Servers[i].launch(t)
				restarts++
				listening = time.Now()
			}
		}
		return err, false
	})
}

// settledMeta is nil when the route set read with read is settled (routeSet), metaReady holds over
// nats-server's own records, and the route set read after metaReady is the one read before it.
func (c *Cluster) settledMeta(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)) error {
	before, err := c.routeSet(read)
	if err != nil {
		return err
	}
	if err := c.metaReady(peerRecords); err != nil {
		return err
	}
	after, err := c.routeSet(read)
	if err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("the routes changed while the members' records were read: %s, then %s", before, after)
	}
	return nil
}

// routeSettle is how long each route connection of every running member must have stood before
// AwaitReady trusts the members' records. nats-server v2.15.1 can drop both sides' connection of a
// pair that solicited each other at once (handleDuplicateRoute, server/route.go:2534-2538) and
// solicits it again after DEFAULT_ROUTE_RECONNECT, 1 s (server/const.go:153); if that was the only
// pool connection between the two, the new one takes the count from 0 to 1 and clears each one's
// record of the other (server/route.go:2371-2389). 2 s outlasts that reconnect.
const routeSettle = 2 * time.Second

// memberRoutes is srv's route connections, as nats-server's route monitor reports them.
func memberRoutes(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
	routes, err := srv.Routez(&natsserver.RoutezOptions{})
	if err != nil {
		return nil, err
	}
	return routes.Routes, nil
}

// routeSet is every running member's route connections read with read, each as member, route id
// and peer, sorted and joined, or an error naming the first member whose routes are not settled:
// it routes to every other running member over at least one pool connection, and each of its route
// connections started at least routeSettle ago. A connection pinned to an account (Routez's
// Account, "$SYS" for the system account's) does not count toward a peer: it stays up while every
// pool connection to that peer is down, and the pool's next registration, the first again, clears
// each member's record of the other (server/route.go:2371-2389).
func (c *Cluster) routeSet(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)) (string, error) {
	var set []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		routes, err := read(srv)
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", c.Name(i), err)
		}
		peers := map[string]bool{}
		for _, route := range routes {
			if age := time.Since(route.Start); age < routeSettle {
				return "", fmt.Errorf("member %s's route %d to %s started %s ago", c.Name(i), route.Rid, route.RemoteName, age.Round(time.Millisecond))
			}
			if route.Account == "" {
				peers[route.RemoteName] = true
			}
			set = append(set, fmt.Sprintf("%s/%d/%s", c.Name(i), route.Rid, route.RemoteName))
		}
		for j, other := range c.Servers {
			if j != i && other.running() && !peers[c.Name(j)] {
				return "", fmt.Errorf("member %s has no pool route to member %s", c.Name(i), c.Name(j))
			}
		}
	}
	slices.Sort(set)
	return strings.Join(set, " "), nil
}

// MetaLeader is the index of the running member that leads the JetStream meta group, or -1 while
// none does.
func (c *Cluster) MetaLeader() int {
	for i, server := range c.Servers {
		if srv := server.natsServer(); srv != nil && srv.JetStreamIsLeader() {
			return i
		}
	}
	return -1
}

// AwaitMetaApplied waits, for as long as the test may run (testDeadline), until every running
// member has applied the JetStream meta group's entries up to the meta leader's commit index as read
// once a leader answers. A test calls it after a delete of a stream or a consumer has answered,
// before a request about that stream or consumer that the test cannot send again, such as one the
// code under test sends.
//
// A delete is answered by the leader of the stream's or the consumer's own group once that member
// has applied the removal (nats-server v2.15.1 processClusterDeleteStream,
// processClusterDeleteConsumer), so the meta leader can apply it after the delete answered. Until it
// does, it holds the assignment, and while its own copy still counts the deleted leader as the
// group's it answers no read of the stream or the consumer, and once that copy names no leader it can
// answer the cluster's no-leader error (10008, isGroupLeaderless); the members that applied the
// removal hold no assignment, which only the meta leader answers as not found (jsStreamInfoRequest,
// jsConsumerInfoRequest). The removal was committed before the delete answered, so it is at or below
// the commit index read after. Unlike AwaitStreamApplied, it needs no member to lead a stream.
func (c *Cluster) AwaitMetaApplied(t testing.TB) {
	t.Helper()
	var commit uint64
	untilErr(t, boundOf(t), "the JetStream meta group's committed entries to be applied by every running member", func() (error, bool) {
		err := c.metaApplied(&commit)
		return err, err == nil
	})
}

// AwaitStreamApplied waits, for as long as the test may run (testDeadline), until every running
// member has applied the JetStream meta group's entries up to the meta leader's commit index as read
// once a leader answers, and one running member leads stream of account. A test calls it after a
// create of stream has answered, before another client sends stream its first request.
//
// A create is answered by the new stream's leader, which members that applied its assignment
// elected, so the meta leader can apply that assignment after the create answered. Until it does, it
// answers any request for the stream "stream not found" (10059: nats-server's jetstream_api.go, a
// meta leader with no assignment of the stream), and that answer races the stream leader's, so the
// first reply a client takes can be the refusal. An answer of the stream (AwaitBucket's lookups) is
// no such wait: it can come from the stream's leader while the meta leader still refuses. The
// assignment was committed before the create answered, so it is at or below the commit index read
// after, whichever member leads the meta group by then, and a member's applied index moves past an
// entry only once that member has applied it.
func (c *Cluster) AwaitStreamApplied(t testing.TB, account, stream string) {
	t.Helper()
	var commit uint64
	untilErr(t, boundOf(t), fmt.Sprintf("stream %s to be applied by every running member and led by one", stream), func() (error, bool) {
		err := c.streamApplied(account, stream, &commit)
		return err, err == nil
	})
}

// streamApplied reports why the running members have not all applied the meta group to *commit,
// the meta leader's commit index, which it reads first while *commit is 0, or why no running member
// leads stream of account; nil once both hold.
func (c *Cluster) streamApplied(account, stream string, commit *uint64) error {
	if err := c.metaApplied(commit); err != nil {
		return err
	}
	for _, server := range c.Servers {
		if srv := server.natsServer(); srv != nil && srv.JetStreamIsStreamLeader(account, stream) {
			return nil
		}
	}
	return fmt.Errorf("no running member leads stream %s", stream)
}

// metaApplied reports why the running members have not all applied the meta group to *commit,
// the meta leader's commit index, which it reads first while *commit is 0.
func (c *Cluster) metaApplied(commit *uint64) error {
	if *commit == 0 {
		leader := c.MetaLeader()
		if leader < 0 {
			return errors.New("no running member leads the meta group")
		}
		group := metaGroup(c.Servers[leader].natsServer())
		if group == nil || group.Committed == 0 {
			return fmt.Errorf("the meta leader %s reports no commit index", c.Name(leader))
		}
		*commit = group.Committed
	}
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		if group := metaGroup(srv); group == nil || group.Applied < *commit {
			applied := uint64(0)
			if group != nil {
				applied = group.Applied
			}
			return fmt.Errorf("member %s has applied the meta group to %d, short of the leader's commit %d", c.Name(i), applied, *commit)
		}
	}
	return nil
}

// AwaitStreamStored waits, for as long as the test may run (testDeadline), until copies running
// members each store stream of account through sequence seq, read from each member's own store
// (Jsz), not from the stream's leader. A follower stores a committed message only once it applies
// it, which can be after the leader acknowledged the message's publish, so a member that hosts the
// stream can lag the leader's last sequence; a member that does not host it counts for nothing.
func (c *Cluster) AwaitStreamStored(t testing.TB, account, stream string, copies int, seq uint64) {
	t.Helper()
	untilErr(t, boundOf(t), fmt.Sprintf("stream %s to be stored through sequence %d by %d members", stream, seq, copies), func() (error, bool) {
		err := c.streamStored(account, stream, copies, seq)
		if c.OnStoredRead != nil {
			c.OnStoredRead(err)
		}
		return err, err == nil
	})
}

// streamStored reports why fewer than copies running members store stream of account through seq,
// naming each hosting member short of it and its last sequence; nil once copies of them do.
func (c *Cluster) streamStored(account, stream string, copies int, seq uint64) error {
	stored := 0
	var short []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		state, hosted, err := storedState(srv, account, stream)
		switch {
		case err != nil:
			short = append(short, fmt.Sprintf("%s unread: %v", c.Name(i), err))
		case !hosted:
		case state.LastSeq >= seq:
			stored++
		default:
			short = append(short, fmt.Sprintf("%s at %d", c.Name(i), state.LastSeq))
		}
	}
	if stored < copies {
		return fmt.Errorf("%d of %d copies store sequence %d (short: %s)", stored, copies, seq, strings.Join(short, "; "))
	}
	return nil
}

// storedState is the state of srv's own store of stream of account, and whether srv hosts the
// stream at all, read from the server's own state (Jsz) with no connection to it.
func storedState(srv *natsserver.Server, account, stream string) (natsserver.StreamState, bool, error) {
	info, err := srv.Jsz(&natsserver.JSzOptions{Account: account, Streams: true})
	if err != nil {
		return natsserver.StreamState{}, false, err
	}
	for _, detail := range info.AccountDetails {
		for _, held := range detail.Streams {
			if held.Name == stream {
				return held.State, true, nil
			}
		}
	}
	return natsserver.StreamState{}, false, nil
}

// MessageExpired reports why a running member that hosts stream of account may still hold the
// stream's message seq, or nil once none does: the stream's leader answers a read of seq on js
// with "no message found", and after that answer the running members that host the stream all
// hold, by their own stores (Jsz), as many messages from the same first sequence to the same last
// one, at or above seq (heldAlike). A test waits for it before a read through a consumer that must
// not return seq: a one-copy consumer of a replicated stream reads the store of the member it is
// placed on, any member that hosts the stream, and each member expires a per-message TTL in its
// own store at its own moment, so the leader's answer says nothing of the others' stores.
//
// No exported nats-server API reads one sequence of a follower's store, so the counts stand for
// that read. They prove seq gone on every member only of a stream whose members remove a message
// only as their own stores expire its per-message TTL: no age, count or byte limit and no subject
// delete markers, and no delete or purge while the test waits. Every member stores the same
// messages at the same sequences with the time the leader stored each, each before its TTL runs
// out, and a pass of a member's expiry removes every message whose time and TTL have run out
// (nats-server v2.15.4 fileStore.expireMsgs). So the messages a member has removed through its
// last sequence are those of the earliest expiry times, and members that hold as many from the
// same first sequence to the same last one hold the same ones. The leader no longer held seq
// when it answered, before the members were read, and a removed message does not come back; the
// member that answered is one of those read while it runs.
func (c *Cluster) MessageExpired(ctx context.Context, js jetstream.JetStream, account, stream string, seq uint64) error {
	handle, err := js.Stream(ctx, stream)
	if err != nil {
		return fmt.Errorf("read stream %s: %w", stream, err)
	}
	if _, err := handle.GetMsg(ctx, seq); err == nil {
		return fmt.Errorf("the leader of %s holds sequence %d", stream, seq)
	} else if !errors.Is(err, jetstream.ErrMsgNotFound) {
		return fmt.Errorf("read sequence %d of %s at its leader: %w", seq, stream, err)
	}
	var stores []memberStore
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		state, hosted, err := storedState(srv, account, stream)
		if err != nil {
			return fmt.Errorf("read the store of %s on %s: %w", stream, c.Name(i), err)
		}
		if hosted {
			stores = append(stores, memberStore{member: c.Name(i), state: state})
		}
	}
	return heldAlike(stores, seq)
}

// memberStore is a member's own store of a stream, as Jsz reads it.
type memberStore struct {
	member string
	state  natsserver.StreamState
}

// heldAlike reports why stores, each a member's own store of one stream, may not hold the same
// messages through seq, naming each store's count, first and last sequences; nil when they all
// hold as many messages from the same first sequence to the same last one, at or above seq.
func heldAlike(stores []memberStore, seq uint64) error {
	if len(stores) == 0 {
		return errors.New("no running member hosts the stream")
	}
	first := stores[0].state
	held := make([]string, len(stores))
	alike := true
	for i, store := range stores {
		held[i] = fmt.Sprintf("%s holds %d of %d-%d", store.member, store.state.Msgs, store.state.FirstSeq, store.state.LastSeq)
		alike = alike && store.state.Msgs == first.Msgs && store.state.FirstSeq == first.FirstSeq && store.state.LastSeq == first.LastSeq
	}
	switch {
	case !alike:
		return fmt.Errorf("the members' stores differ: %s", strings.Join(held, "; "))
	case first.LastSeq < seq:
		return fmt.Errorf("the members' stores end before sequence %d: %s", seq, strings.Join(held, "; "))
	}
	return nil
}

const (
	// muteAfter is how long AwaitReady listens for a running member before it restarts it. A
	// working member is heard sooner whether or not the meta group has a leader: a leader hears
	// each follower answer its heartbeat every second, and without a leader every member campaigns
	// within nats-server's longest election timeout, 9 seconds, so the members it asks for a vote
	// hear it and it hears their answers. Under -race on two CPUs, most beside three more such test
	// processes, the 1,925 fresh clusters without a mute member were all ready within 7.8 seconds.
	muteAfter = 15 * time.Second
	// muteRestarts caps the restarts one AwaitReady makes, so a member nothing can hear, such as
	// the last running one of a cluster that lost its quorum, fails the wait instead of being
	// restarted for ever.
	muteRestarts = 3
	// metaGroupName is the Raft group JetStream's meta group runs as.
	metaGroupName = "_meta_"
)

// startsMute are the linked nats-server versions that can start a member whose every Raft message
// is dropped (AwaitReady says how): v2.10.29, whose newSendQ takes no account and whose queue's
// goroutine registers its client with s.SystemAccount() (server/sendq.go:34, :47-48). v2.15.1 and
// v2.15.3, the other versions the Go tests and forced-order.sh link, take the account the queue's
// callers pass and make no start that leaves the queue's client without one (hooks.go's
// sendQMadeWithAccount, which is why they have no SendQRegistered point). AwaitReady restarts a
// member nobody has heard only on these.
var startsMute = map[string]bool{"2.10.29": true}

// mute is the index of a running member that no other running member's meta group has heard from
// in the last listened, once that is muteAfter or longer, or -1 when there is none.
func (c *Cluster) mute(listened time.Duration) int {
	if listened < muteAfter {
		return -1
	}
	groups := make([]*natsserver.RaftzGroup, len(c.Servers))
	for i, server := range c.Servers {
		if srv := server.natsServer(); srv != nil {
			groups[i] = metaGroup(srv)
		}
	}
	for i, group := range groups {
		if group != nil && !heard(groups, i, listened) {
			return i
		}
	}
	return -1
}

// heard reports whether a member other than i last heard member i's meta group within the last
// within, by each member's own Raft view of the group (groups, nil for a member without one).
func heard(groups []*natsserver.RaftzGroup, i int, within time.Duration) bool {
	for j, group := range groups {
		if j == i || group == nil {
			continue
		}
		peer, ok := group.Peers[groups[i].ID]
		if !ok || peer.LastSeen == "" {
			continue
		}
		if seen, err := time.ParseDuration(peer.LastSeen); err == nil && seen < within {
			return true
		}
	}
	return false
}

// metaGroup is srv's Raft view of the JetStream meta group, or nil while it has none.
func metaGroup(srv *natsserver.Server) *natsserver.RaftzGroup {
	status := srv.Raftz(&natsserver.RaftzOptions{GroupFilter: metaGroupName})
	if status == nil {
		return nil
	}
	for _, groups := range *status {
		if group, ok := groups[metaGroupName]; ok {
			return &group
		}
	}
	return nil
}

// metaReady reports why the meta group is not ready yet, or nil when it is.
func (c *Cluster) metaReady(read func(*natsserver.Server) (map[string]peerRecord, error)) error {
	leaders, running := 0, 0
	var online []string
	groups := make([]*natsserver.RaftzGroup, len(c.Servers))
	started := make([]time.Time, len(c.Servers))
	for i, server := range c.Servers {
		srv, since := server.runningSince()
		if srv == nil {
			continue
		}
		running++
		if !srv.JetStreamIsCurrent() {
			return fmt.Errorf("member %s is not current with the meta group", c.Name(i))
		}
		if srv.JetStreamIsLeader() {
			leaders++
			online = srv.JetStreamClusterPeers()
		}
		groups[i], started[i] = metaGroup(srv), since
	}
	if leaders != 1 {
		return fmt.Errorf("%d running members lead the meta group, want 1", leaders)
	}
	if len(online) != running {
		return fmt.Errorf("the meta leader counts %d members online (%v), want the %d running", len(online), online, running)
	}
	for i, group := range groups {
		if group == nil {
			continue
		}
		if up := time.Since(started[i]); !heard(groups, i, up) {
			return fmt.Errorf("no other running member's JetStream meta group has heard from member %s in the %s since it started", c.Name(i), up.Round(time.Millisecond))
		}
	}
	return c.statisticsHeld(read)
}
