//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
)

type Cluster struct {
	Servers        []*Server
	routes         []*relay
	readySeed      string
	auth           *routeAuth
	fileStoreLimit FileStoreLimit
}

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return StartClusterConfig(t, n, "")
}

func StartClusterConfig(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startCluster(t, memoryDirectoryOrDisk(t), n, config, nil)
	cluster.awaitInitial(t)
	return cluster
}

// StartClusterRouteAuth is StartClusterConfig with route authorization: every member's cluster
// block holds an authorization of user and password, and every member routes to the others with
// them, so a route that presents no credential, or others, is refused (nats-server's
// isRouterAuthorized) and never joins the cluster, as the clustered hub's render makes it. user and
// password are letters and digits alone: each is written into the route URLs as it is.
func StartClusterRouteAuth(t testing.TB, n int, user, password, config string) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startCluster(t, memoryDirectoryOrDisk(t), n, config, newRouteAuth(t, user, password))
	cluster.awaitInitial(t)
	return cluster
}

// routeAuth is the credential every member's routes present and its cluster block requires.
type routeAuth struct {
	user, password string
}

// routeCredential is what a route credential may hold: letters and digits, which a route URL's
// user information carries with no escape and the configuration reads as a string.
var routeCredential = regexp.MustCompile(`^[A-Za-z0-9]+$`)

// newRouteAuth is the routeAuth of user and password, failing t when either holds anything but
// letters and digits. The refusal names the user and never prints the password.
func newRouteAuth(t testing.TB, user, password string) *routeAuth {
	t.Helper()
	if !routeCredential.MatchString(user) {
		t.Fatalf("a route credential is letters and digits alone, not user %q", user)
	}
	if !routeCredential.MatchString(password) {
		t.Fatalf("a route credential is letters and digits alone, and user %q's password is not", user)
	}
	return &routeAuth{user: user, password: password}
}

func StartClusterConfigWithSeed(t testing.TB, n int, config, seed string) *Cluster {
	t.Helper()
	if seed == "" {
		t.Fatal("a readiness user seed is required")
	}
	cluster := noFileStoreLimit.startCluster(t, memoryDirectoryOrDisk(t), n, config, nil)
	cluster.readySeed = seed
	cluster.awaitInitial(t)
	return cluster
}

// StartClusterPart boots a hub that can grow during a test. Only the first running members
// start and route to each other, so JetStream can elect a leader without the absent members.
// Start on a remaining member joins it through the routes it already has.
func StartClusterPart(t testing.TB, n, running int) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startClusterMembers(t, "", n, running, "", nil)
	cluster.AwaitReady(t)
	return cluster
}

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

type FileStoreLimit int64

// LargeFileStoreLimit is a limit nats-server takes as given, above the declared stores' reservation
// on each member.
const LargeFileStoreLimit FileStoreLimit = 2 << 40

const noFileStoreLimit FileStoreLimit = 0

func (l FileStoreLimit) StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return l.StartClusterConfig(t, n, "")
}

// StartClusterConfig is StartClusterConfig with each member taking l as its file store limit.
func (l FileStoreLimit) StartClusterConfig(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	l.require(t)
	cluster := l.startCluster(t, memoryDirectoryOrDisk(t), n, config, nil)
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) StartConfig(t testing.TB, config string, serverArgs []string, anonymous bool, options ...StartOption) (*Server, string) {
	t.Helper()
	l.require(t)
	return StartConfig(t, l.jetStreamConfig()+"\n"+config, serverArgs, anonymous, options...)
}

func (l FileStoreLimit) require(t testing.TB) {
	t.Helper()
	if l <= 0 {
		t.Fatalf("a member's file store limit is a number of bytes above 0, not %d", int64(l))
	}
}

func (l FileStoreLimit) startCluster(t testing.TB, parent string, n int, config string, auth *routeAuth) *Cluster {
	t.Helper()
	return l.startClusterMembers(t, parent, n, n, config, auth)
}

func (l FileStoreLimit) startClusterMembers(t testing.TB, parent string, n, running int, config string, auth *routeAuth) *Cluster {
	t.Helper()
	if n < 2 {
		t.Fatalf("a cluster needs at least 2 servers, not %d", n)
	}
	if running < 2 || running > n {
		t.Fatalf("start %d of %d members: a hub needs 2 to %d of them", running, n, n)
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
	cluster := &Cluster{Servers: make([]*Server, n), routes: relays, auth: auth, fileStoreLimit: l}
	for i := range n {
		hub := routes
		if i < running {
			hub = routes[:running]
		}
		server := newServerIn(t, parent, clusterConfig(i, hub, listeners[i].Addr().(*net.TCPAddr).IP.String(), l, auth)+config, []string{"-js"})
		server.name = memberName(i)
		if i < running {
			server.launch(t).write(t, server.id)
		}
		members[i].Store(server)
		cluster.Servers[i] = server
	}
	t.Cleanup(func() {
		if parent == "" {
			stopClusterInCleanup(t, cluster.Servers)
			return
		}
		reportFullMemory(t, cluster.Servers)
		if stopClusterInCleanup(t, cluster.Servers) {
			requireStoresWithinRoom(t, parent)
		}
	})
	return cluster
}

func clusterConfig(i int, routes []string, host string, limit FileStoreLimit, auth *routeAuth) string {
	credential, authorization := "", ""
	if auth != nil {
		credential = auth.user + ":" + auth.password + "@"
		authorization = fmt.Sprintf("  authorization {\n    user: %q\n    password: %q\n  }\n", auth.user, auth.password)
	}
	urls := make([]string, len(routes))
	for j, route := range routes {
		urls[j] = fmt.Sprintf("%q", "nats-route://"+credential+route)
	}
	return fmt.Sprintf(`server_name: %q
%s
cluster {
  name: "envoy-test"
  listen: %q
  advertise: %q
  no_advertise: true
%s  routes: [ %s ]
}
`, memberName(i), limit.jetStreamConfig(), net.JoinHostPort(host, "-1"), routes[i], authorization, strings.Join(urls, ", "))
}

func (l FileStoreLimit) jetStreamConfig() string {
	if l == noFileStoreLimit {
		return "jetstream {}"
	}
	return fmt.Sprintf("jetstream { max_file_store: %d }", int64(l))
}

func memberName(i int) string { return fmt.Sprintf("n%d", i+1) }

func (c *Cluster) Name(i int) string { return c.Servers[i].Name() }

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

func (c *Cluster) Member(name string) int {
	for i := range c.Servers {
		if c.Name(i) == name {
			return i
		}
	}
	return -1
}

func (c *Cluster) WithoutInterest(subject string) []string {
	var without []string
	for i, server := range c.Servers {
		if srv := server.natsServer(); srv != nil && !srv.GlobalAccount().SubscriptionInterest(subject) {
			without = append(without, c.Name(i))
		}
	}
	return without
}

func (c *Cluster) URLs() []string {
	urls := make([]string, len(c.Servers))
	for i, server := range c.Servers {
		urls[i] = server.URL()
	}
	return urls
}

func (c *Cluster) URL() string { return strings.Join(c.URLs(), ",") }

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

func (c *Cluster) awaitReplyRoutes(t testing.TB) {
	t.Helper()
	untilErr(t, boundOf(t), "every running member's routes to hold every other running member's JetStream reply wildcard", func() (error, bool) {
		err := c.replyRoutesReady()
		return err, err == nil
	})
}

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

func ownSubscription(srv *natsserver.Server, account, subject string) (bool, error) {
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Test: subject, Limit: math.MaxInt32})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(subs.Subs, func(sub natsserver.SubDetail) bool { return sub.Subject == subject }), nil
}

func routedFrom(srv *natsserver.Server, account, subject string) (map[string]bool, error) {
	routes, err := srv.Routez(&natsserver.RoutezOptions{Subscriptions: true})
	if err != nil {
		return nil, err
	}
	peers := map[string]bool{}
	for _, route := range routes.Routes {
		if (route.Account == "" || route.Account == account) && slices.Contains(route.Subs, subject) {
			peers[route.RemoteName] = true
		}
	}
	return peers, nil
}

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

// AwaitPullsReach waits until a pull of the global account's consumer of stream, sent by a client
// on any running member, would reach member leader's consumer: leader holds a subscription of its
// own to the consumer's next-message subject, and every other running member holds that
// subscription as routed from leader. Consumer info can name a new leader before the leader
// subscribes, or before its subscription reaches the other members, and a pull that finds no
// subscription of the consumer's on its client's member is answered 503, no responders. Subsz
// lists only a member's own subscriptions, never a route's (nats-server v2.15.4,
// server/sublist.go:1701-1708).
//
// led, when it is not nil, reads the member that consumer info names as the consumer's leader,
// after each read of the subscriptions: the old leader stops answering consumer info as leader
// before its consumer drops the subscription, so a move before that read shows as another member,
// no name, or an error. The wait fails at once when consumer info names a member other than
// leader, since it would be watching a member that no longer leads the consumer. No name, or an
// error, as during an election, keeps it waiting.
func (c *Cluster) AwaitPullsReach(t testing.TB, stream, consumer, leader string, led func() (string, error)) {
	t.Helper()
	i := c.Member(leader)
	if i < 0 {
		t.Fatalf("no member of the cluster is %s", leader)
	}
	subject := fmt.Sprintf(natsserver.JSApiRequestNextT, stream, consumer)
	untilErr(t, boundOf(t), fmt.Sprintf("member %s's own subscription to %s, routed to every other running member", leader, subject), func() (error, bool) {
		err := c.pullsReach(i, subject)
		if led == nil {
			return err, err == nil
		}
		named, infoErr := led()
		switch {
		case infoErr != nil:
			return errors.Join(err, fmt.Errorf("consumer info: %w", infoErr)), false
		case named == "":
			return errors.Join(err, fmt.Errorf("consumer info names no leader of %s's consumer %s", stream, consumer)), false
		case named != leader:
			t.Fatalf("consumer info names member %s as the leader of %s's consumer %s, while the pulls wait for member %s", named, stream, consumer, leader)
		}
		return err, err == nil
	})
}

func (c *Cluster) pullsReach(leader int, subject string) error {
	srv := c.Servers[leader].natsServer()
	if srv == nil {
		return fmt.Errorf("member %s is not running", c.Name(leader))
	}
	var lacks []string
	switch own, err := ownSubscription(srv, natsserver.DEFAULT_GLOBAL_ACCOUNT, subject); {
	case err != nil:
		lacks = append(lacks, fmt.Sprintf("member %s's subscriptions unread: %v", c.Name(leader), err))
	case !own:
		lacks = append(lacks, fmt.Sprintf("member %s holds no subscription of its own", c.Name(leader)))
	}
	for j, server := range c.Servers {
		other := server.natsServer()
		if j == leader || other == nil {
			continue
		}
		switch peers, err := routedFrom(other, natsserver.DEFAULT_GLOBAL_ACCOUNT, subject); {
		case err != nil:
			lacks = append(lacks, fmt.Sprintf("member %s's routes unread: %v", c.Name(j), err))
		case !peers[c.Name(leader)]:
			lacks = append(lacks, fmt.Sprintf("member %s holds no subscription routed from member %s", c.Name(j), c.Name(leader)))
		}
	}
	if len(lacks) > 0 {
		return errors.New(strings.Join(lacks, "; "))
	}
	return nil
}

func (c *Cluster) awaitMeta(t testing.TB) {
	t.Helper()
	untilErr(t, boundOf(t), "the JetStream meta group to be ready on every running member, over settled routes", func() (error, bool) {
		err := c.settledMeta(memberRoutes)
		return err, err == nil
	})
}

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

const routeSettle = 2 * time.Second

func memberRoutes(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
	routes, err := srv.Routez(&natsserver.RoutezOptions{})
	if err != nil {
		return nil, err
	}
	return routes.Routes, nil
}

func (c *Cluster) routeSet(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)) (string, error) {
	var members []string
	routes := map[string][]RouteConn{}
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		infos, err := read(srv)
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", c.Name(i), err)
		}
		members = append(members, c.Name(i))
		for _, info := range infos {
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account, Start: info.Start})
		}
	}
	return SettledRoutes(members, routes)
}

// RouteConn is one route connection a member reports, as nats-server's route monitor (Routez,
// /routez) names its fields: rid, remote_name, account and start.
type RouteConn struct {
	Rid     uint64
	Peer    string
	Account string
	Start   time.Time
}

// SettledRoutes is the route connections of members, each member's from routes, as member, route
// id and peer, sorted and joined, or an error naming the first member, in members' order, whose
// routes are not settled: it routes to every other member over at least one pool connection, and
// each of its route connections started at least routeSettle ago. A caller compares two of its
// answers, read around the step that needs the settled routes, to see that nothing registered in
// between: AwaitReady reads around the members' records, and a real hub's start around a placement
// probe. A connection pinned to an account (Account, "$SYS" for the system account's) does not
// count toward a peer: it stays up while every pool connection to that peer is down, and the
// pool's next registration, the first again, clears each member's record of the other
// (server/route.go:2371-2389).
func SettledRoutes(members []string, routes map[string][]RouteConn) (string, error) {
	var set []string
	for _, member := range members {
		peers := map[string]bool{}
		for _, route := range routes[member] {
			if age := time.Since(route.Start); age < routeSettle {
				return "", fmt.Errorf("member %s's route %d to %s started %s ago", member, route.Rid, route.Peer, age.Round(time.Millisecond))
			}
			if route.Account == "" {
				peers[route.Peer] = true
			}
			set = append(set, fmt.Sprintf("%s/%d/%s", member, route.Rid, route.Peer))
		}
		for _, other := range members {
			if other != member && !peers[other] {
				return "", fmt.Errorf("member %s has no pool route to member %s", member, other)
			}
		}
	}
	slices.Sort(set)
	return strings.Join(set, " "), nil
}

func (c *Cluster) MetaLeader() int {
	for i, server := range c.Servers {
		if srv := server.natsServer(); srv != nil && srv.JetStreamIsLeader() {
			return i
		}
	}
	return -1
}

func (c *Cluster) AwaitMetaApplied(t testing.TB) {
	t.Helper()
	var commit uint64
	untilErr(t, boundOf(t), "the JetStream meta group's committed entries to be applied by every running member", func() (error, bool) {
		err := c.metaApplied(&commit)
		return err, err == nil
	})
}

func (c *Cluster) AwaitStreamApplied(t testing.TB, account, stream string) {
	t.Helper()
	var commit uint64
	untilErr(t, boundOf(t), fmt.Sprintf("stream %s to be applied by every running member and led by one", stream), func() (error, bool) {
		err := c.streamApplied(account, stream, &commit)
		return err, err == nil
	})
}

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

func (c *Cluster) AwaitStreamStored(t testing.TB, account, stream string, copies int, seq uint64) {
	t.Helper()
	untilErr(t, boundOf(t), fmt.Sprintf("stream %s to be stored through sequence %d by %d members", stream, seq, copies), func() (error, bool) {
		err := c.streamStored(account, stream, copies, seq)
		return err, err == nil
	})
}

func (c *Cluster) streamStored(account, stream string, copies int, seq uint64) error {
	stored := 0
	var short []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		held, hosted, err := ownStream(srv, account, stream)
		last := held.State.LastSeq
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

func ownStream(srv *natsserver.Server, account, stream string) (natsserver.StreamDetail, bool, error) {
	info, err := srv.Jsz(&natsserver.JSzOptions{Account: account, Streams: true})
	if err != nil {
		return natsserver.StreamDetail{}, false, err
	}
	for _, detail := range info.AccountDetails {
		for _, held := range detail.Streams {
			if held.Name == stream {
				return held, true, nil
			}
		}
	}
	return natsserver.StreamDetail{}, false, nil
}

// AwaitAgreedStreamLeader waits until the running members agree on a leader of the global
// account's stream that serves it, and answers the last sequence that leader stores. They agree
// when every running member that holds a copy names the same member leader in its own state
// (natsserver.Server.Jsz), and that leader's own state shows a current, online copy on every other
// member, so it holds only for a replicated stream with every member running. One member's word is
// not enough: a leader a later term deposed names itself, with every copy current by its own
// commit, until it hears of that term. Agreement is not service either, since a new leader is named
// before it serves, so the leader must also hold the stream's leadership in its own state
// (natsserver.Server.JetStreamIsStreamLeader) and answer a $JS.API.STREAM.MSG.GET of that sequence
// with its message, an answer only the stream's leader gives.
func (c *Cluster) AwaitAgreedStreamLeader(t testing.TB, stream string) uint64 {
	t.Helper()
	js := c.JetStream(t)
	end := boundOf(t)
	return until(t, end, fmt.Sprintf("the running members to agree on a leader of stream %s that serves it with every copy current", stream),
		func() (streamLead, bool) {
			lead := c.serving(js, stream, c.agreedLead(stream), end)
			return lead, lead.err == nil
		}).lastSeq
}

// LeaderLastSeq answers the last sequence member i's own store holds of the global account's
// stream, and fails t unless member i leads that stream in its own state before and after the read.
func (c *Cluster) LeaderLastSeq(t testing.TB, stream string, i int) uint64 {
	t.Helper()
	if !c.leadsInOwnState(i, stream) {
		t.Fatalf("%s does not lead stream %s in its own state", c.Name(i), stream)
	}
	detail, held, err := ownStream(c.Servers[i].natsServer(), natsserver.DEFAULT_GLOBAL_ACCOUNT, stream)
	if err != nil || !held {
		t.Fatalf("%s's own state of stream %s: held %t, %v", c.Name(i), stream, held, err)
	}
	if !c.leadsInOwnState(i, stream) {
		t.Fatalf("%s stopped leading stream %s while its own state was read", c.Name(i), stream)
	}
	return detail.State.LastSeq
}

func (c *Cluster) serving(js natsgo.JetStreamContext, stream string, lead streamLead, end waitEnd) streamLead {
	if lead.err != nil {
		return lead
	}
	if !c.leadsInOwnState(lead.member, stream) {
		return streamLead{err: fmt.Errorf("the members holding stream %s name %s, which does not lead it in its own state", stream, c.Name(lead.member))}
	}
	if err := leaderAnswers(js, stream, lead.lastSeq, end); err != nil {
		return streamLead{err: fmt.Errorf("the members holding stream %s name %s, which leads it in its own state, and %w", stream, c.Name(lead.member), err)}
	}
	again := c.agreedLead(stream)
	switch {
	case again.err != nil:
		return streamLead{err: fmt.Errorf("after %s answered the read of stream %s, %w", c.Name(lead.member), stream, again.err)}
	case again.member != lead.member:
		return streamLead{err: fmt.Errorf("after %s answered the read of stream %s, the members name %s", c.Name(lead.member), stream, c.Name(again.member))}
	case again.lastSeq != lead.lastSeq:
		return streamLead{err: fmt.Errorf("after %s answered the read of stream %s at sequence %d, it stores through sequence %d", c.Name(lead.member), stream, lead.lastSeq, again.lastSeq)}
	case !c.leadsInOwnState(lead.member, stream):
		return streamLead{err: fmt.Errorf("after %s answered the read of stream %s, it no longer leads the stream in its own state", c.Name(lead.member), stream)}
	}
	return lead
}

func (c *Cluster) leadsInOwnState(i int, stream string) bool {
	srv := c.Servers[i].natsServer()
	return srv != nil && srv.JetStreamIsStreamLeader(natsserver.DEFAULT_GLOBAL_ACCOUNT, stream)
}

func leaderAnswers(js natsgo.JetStreamContext, stream string, seq uint64, end waitEnd) error {
	read := max(seq, 1)
	wait, left := end.requestWait(leaderReadWait)
	if !left {
		return fmt.Errorf("the wait ended before a read of sequence %d", read)
	}
	msg, err := js.GetMsg(stream, read, natsgo.MaxWait(wait))
	switch {
	case err == nil && msg.Sequence == seq:
		return nil
	case seq == 0 && errors.Is(err, natsgo.ErrMsgNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("a read of sequence %d within %s was not answered with its message: %w", read, wait, err)
	}
	return fmt.Errorf("a read of sequence %d was answered with sequence %d", read, msg.Sequence)
}

const leaderReadWait = time.Second

type streamLead struct {
	member  int
	lastSeq uint64
	err     error
}

func (l streamLead) String() string {
	if l.err != nil {
		return l.err.Error()
	}
	return fmt.Sprintf("member %d leads, storing through sequence %d", l.member, l.lastSeq)
}

func (c *Cluster) agreedLead(stream string) streamLead {
	held := make(map[int]natsserver.StreamDetail, len(c.Servers))
	named := map[string]bool{}
	var views []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		detail, hosted, err := ownStream(srv, natsserver.DEFAULT_GLOBAL_ACCOUNT, stream)
		if err != nil {
			return streamLead{err: fmt.Errorf("%s unread: %w", c.Name(i), err)}
		}
		if !hosted {
			continue
		}
		held[i] = detail
		leader := ""
		if detail.Cluster != nil {
			leader = detail.Cluster.Leader
		}
		named[leader] = true
		views = append(views, fmt.Sprintf("%s names %q", c.Name(i), leader))
	}
	if len(named) != 1 || named[""] {
		return streamLead{err: fmt.Errorf("the members holding stream %s name no one leader: %s", stream, strings.Join(views, ", "))}
	}
	var leader string
	for name := range named {
		leader = name
	}
	i := c.Member(leader)
	detail, running := held[i]
	if !running {
		return streamLead{err: fmt.Errorf("the members holding stream %s name %s, which is no running member holding it", stream, leader)}
	}
	view := detail.Cluster
	if len(view.Replicas) != len(held)-1 ||
		slices.ContainsFunc(view.Replicas, func(peer *natsserver.PeerInfo) bool { return !peer.Current || peer.Offline }) {
		peers := make([]string, 0, len(view.Replicas))
		for _, peer := range view.Replicas {
			peers = append(peers, fmt.Sprintf("%s current=%t offline=%t", peer.Name, peer.Current, peer.Offline))
		}
		return streamLead{err: fmt.Errorf("the members holding stream %s name %s, whose own state shows copies [%s]", stream, leader, strings.Join(peers, "; "))}
	}
	return streamLead{member: i, lastSeq: detail.State.LastSeq}
}

const metaGroupName = "_meta_"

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
