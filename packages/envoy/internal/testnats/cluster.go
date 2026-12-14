//go:build unix

package testnats

import (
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

	"github.com/sjawhar/envoy/internal/testport"
)

// Cluster is n nats-servers in this test process, routed to each other with JetStream clustered
// across them, as a replicated hub runs. Each member is a Server start made, so Stop and Start work
// on one member as on a lone server: a restart keeps the member's store, its client URL and its
// route URL.
type Cluster struct {
	Servers []*Server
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
	cluster := noFileStoreLimit.startCluster(t, n, config)
	cluster.AwaitReady(t)
	return cluster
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
	cluster := l.startCluster(t, n, "")
	cluster.AwaitReady(t)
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
// limit, or none for noFileStoreLimit, and each member's relay listening on a loopback address of
// its own (testport.ListenLoopback), and returns without waiting for JetStream.
func (l FileStoreLimit) startCluster(t testing.TB, n int, config string) *Cluster {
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
		}, false)
		t.Cleanup(func() { routeRelay.Close(t) })
		relays[i] = routeRelay
	}
	cluster := &Cluster{Servers: make([]*Server, n), routes: relays, fileStoreLimit: l}
	for i := range n {
		server := start(t, clusterConfig(i, routes, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+config, []string{"-js"})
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
// with it, JetStream answers an account info request on every running member, and every running
// member's routes hold the reply wildcard that request made on every other running member
// (replyRoutesReady), each until the end of a wait on a server's own fact (testDeadline): a
// cluster's JetStream start on a loaded machine can take longer than any fixed wait allows. A test
// calls it after it starts a stopped member again, or after it stops one, before it asks JetStream
// for anything that needs the meta group.
//
// The wait ends on that state, not on a fixed time, and a cluster that never converges fails the
// wait naming the state it waited for, before go test ends the binary. A fixed 30 s bound failed
// TestForcedOrderALameDuckReleasesTheHoldOnItsServer on a loaded machine with the meta leader
// counting 2 of the 3 running members online, no member mute.
//
// A member that no other running member's meta group hears from within muteAfter is restarted, at
// most muteRestarts times in one call. Each restart starts the listening over for every member,
// since a restarted member has heard no one yet.
//
// nats-server 2.10.29, the server these tests linked before v2.15.1, could start a member whose
// every Raft message is dropped: its setSystemAccount started the Raft send queue's goroutine
// (server/server.go:1710), which registered its client with s.SystemAccount() (server/sendq.go:48,
// newSendQ() taking no account) before setSystemAccount stored the account (server/server.go:1717),
// and a client with no account delivers nothing (server/client.go:3882). Such a member followed the
// leader but never answered it or voted, so the leader never counted it, for as long as that start
// ran; a restart is a fresh start. Under -race on two CPUs with four test processes, 29 of 1,920
// fresh clusters had such a member. nats-server v2.15.1, the server these tests link now, hands the
// queue its account instead: newSendQ(acc) stores it and the loop registers sq.a
// (server/sendq.go:35-48), and both callers pass it (server/server.go:1898,
// server/raft_transport.go:74). The restarts stay as a guard against a member that goes mute for
// another reason.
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
	until(t, boundOf(t), "every running member's routes to hold every other running member's JetStream reply wildcard", func() (error, bool) {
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
// such request through the member (newServiceReply, server/accounts.go:2504-2522, the same in
// v2.15.3; the routes get it from updateRouteSubscriptionMap, server/route.go:2553-2723), while
// the request goes on at once. A member that hears the request from the entry member hears the
// wildcard before it on the same route, so its answer comes back: the meta leader's answer to an
// account info (server/jetstream_api.go:1461-1475) did, for the first request through each member
// of 1,000 fresh clusters. The answer to a consumer update comes from the consumer's leader once
// it applies the meta leader's Raft commit (server/jetstream_cluster.go:7840-7856 and 9045-9145
// for a one-copy consumer, 7891-7928 for a replicated one). When that leader is a third member,
// the commit reaches it on another route than the wildcard, can arrive first, and the answer is
// dropped.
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
// once every member holds that interest. A subject another subscription already reaches holds
// that interest before the one the caller waits for, as every subject of a stream does from its
// stream's own subscription: AwaitAccountSubscriptionsAbove waits for a new subscription of such a
// subject.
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

// AccountSubscriptions is, by member index, how many subscriptions each member holds in account
// that a message published there on subject, a literal subject, reaches: its own clients' and
// those its routes carry from the other members; -1 for a member that is not running.
// Account.Interest is no such count: it stops at the first `>` subscription it meets (nats-server
// v2.15.1 matchLevelForAny, server/sublist.go:803-817), so under a stream's own subscription of
// notifications.team.> it never counts one of notifications.team.beta.
func (c *Cluster) AccountSubscriptions(t testing.TB, account, subject string) []int {
	t.Helper()
	counts := make([]int, len(c.Servers))
	for i, server := range c.Servers {
		counts[i] = -1
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		count, err := accountSubscriptions(srv, account, subject)
		if err != nil {
			t.Fatalf("read the subscriptions of member %s in account %s that %s reaches: %v", c.Name(i), account, subject, err)
		}
		counts[i] = count
	}
	return counts
}

// AwaitAccountSubscriptionsAbove waits until every running member holds more subscriptions in
// account that a message on subject reaches than before names for it: before is
// AccountSubscriptions read before the caller made the subscription it waits for, each member
// until the end of a wait on a server's own fact (testDeadline). It is AwaitAccountInterest for a
// subject other subscriptions already reach. A member sends its routes a subscription of one
// subject in one account only as the first of that subject there (nats-server v2.15.1
// updateRouteSubscriptionMap, server/route.go:2603-2627), so the caller's must be the first of its
// subject on its member; and a subscription that another client makes or ends on a subject
// reaching subject meanwhile, a stream's that moves with its leader among them, moves the counts
// too.
func (c *Cluster) AwaitAccountSubscriptionsAbove(t testing.TB, account, subject string, before []int) {
	t.Helper()
	for i, server := range c.Servers {
		if !server.running() {
			continue
		}
		if before[i] < 0 {
			t.Fatalf("member %s was not running when its subscriptions in account %s that %s reaches were read", c.Name(i), account, subject)
		}
		until(t, boundOf(t), fmt.Sprintf("member %s to hold more than %d subscriptions in account %s that %s reaches", c.Name(i), before[i], account, subject), func() (string, bool) {
			srv := server.natsServer()
			if srv == nil {
				return "the member is stopped", false
			}
			count, err := accountSubscriptions(srv, account, subject)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%d subscriptions", count), count > before[i]
		})
	}
}

// accountSubscriptions is how many subscriptions srv holds in account that a message published
// there on subject reaches: those of its own clients, which Subsz tests against subject, and those
// its routes carry, which Routez lists with their subjects (routedAccount).
func accountSubscriptions(srv *natsserver.Server, account, subject string) (int, error) {
	local, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Test: subject})
	if err != nil {
		return 0, err
	}
	routes, err := srv.Routez(&natsserver.RoutezOptions{SubscriptionsDetail: true})
	if err != nil {
		return 0, err
	}
	count := local.Total
	for _, route := range routes.Routes {
		for _, sub := range route.SubsDetail {
			if routedAccount(route, sub) == account && natsserver.SubjectMatchesFilter(subject, sub.Subject) {
				count++
			}
		}
	}
	return count, nil
}

// routedAccount is the account of sub, a subscription route carries: the route's own account for a
// route pinned to one, else the field before the subject in sub's sid, which a pooled route's
// subscription takes from its protocol line, "R <account> <subject>" (nats-server v2.15.1
// processRemoteSub, server/route.go:1611-1634).
func routedAccount(route *natsserver.RouteInfo, sub natsserver.SubDetail) string {
	if route.Account != "" {
		return route.Account
	}
	fields := strings.Fields(sub.Sid)
	if i := slices.Index(fields, sub.Subject); i > 0 {
		return fields[i-1]
	}
	return ""
}

// awaitMeta is AwaitReady's wait for the meta group, until testDeadline (until), read once as it
// begins, restarting a mute member as AwaitReady says.
func (c *Cluster) awaitMeta(t testing.TB) {
	t.Helper()
	// listening is when the wait began listening for the members: its call, or its last restart.
	listening := time.Now()
	restarts := 0
	until(t, boundOf(t), "the JetStream meta group to be ready on every running member", func() (error, bool) {
		err := c.metaReady()
		if err == nil {
			return nil, true
		}
		if restarts < muteRestarts {
			if i := c.mute(time.Since(listening)); i >= 0 {
				t.Logf("restart cluster member %s: no other member's JetStream meta group heard from it within %s (%v)", c.Name(i), muteAfter, err)
				c.Servers[i].stop()
				c.Servers[i].launch(t)
				restarts++
				listening = time.Now()
			}
		}
		return err, false
	})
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
// group's it answers no read of the stream or the consumer; the members that applied the removal
// hold no assignment, which only the meta leader answers as not found (jsStreamInfoRequest,
// jsConsumerInfoRequest). The removal was committed before the delete answered, so it is at or below
// the commit index read after. Unlike AwaitStreamApplied, it needs no member to lead a stream.
func (c *Cluster) AwaitMetaApplied(t testing.TB) {
	t.Helper()
	var commit uint64
	until(t, boundOf(t), "the JetStream meta group's committed entries to be applied by every running member", func() (error, bool) {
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
	until(t, boundOf(t), fmt.Sprintf("stream %s to be applied by every running member and led by one", stream), func() (error, bool) {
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
	until(t, boundOf(t), fmt.Sprintf("stream %s to be stored through sequence %d by %d members", stream, seq, copies), func() (error, bool) {
		err := c.streamStored(account, stream, copies, seq)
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
		last, hosted, err := storedLast(srv, account, stream)
		switch {
		case err != nil:
			short = append(short, fmt.Sprintf("%s unread: %v", c.Name(i), err))
		case !hosted:
		case last >= seq:
			stored++
		default:
			short = append(short, fmt.Sprintf("%s at %d", c.Name(i), last))
		}
	}
	if stored < copies {
		return fmt.Errorf("%d of %d copies store sequence %d (short: %s)", stored, copies, seq, strings.Join(short, "; "))
	}
	return nil
}

// storedLast is the last sequence srv's own store of stream of account holds, and whether srv hosts
// the stream at all, read from the server's own state (Jsz) with no connection to it.
func storedLast(srv *natsserver.Server, account, stream string) (uint64, bool, error) {
	info, err := srv.Jsz(&natsserver.JSzOptions{Account: account, Streams: true})
	if err != nil {
		return 0, false, err
	}
	for _, detail := range info.AccountDetails {
		for _, held := range detail.Streams {
			if held.Name == stream {
				return held.State.LastSeq, true, nil
			}
		}
	}
	return 0, false, nil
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
func (c *Cluster) metaReady() error {
	leaders, running := 0, 0
	var online []string
	for i, server := range c.Servers {
		srv := server.natsServer()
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
	}
	if leaders != 1 {
		return fmt.Errorf("%d running members lead the meta group, want 1", leaders)
	}
	if len(online) != running {
		return fmt.Errorf("the meta leader counts %d members online (%v), want the %d running", len(online), online, running)
	}
	return nil
}
