//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"math"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testport"
)

type Cluster struct {
	Servers        []*Server
	routes         []*relay
	readySeed      string
	fileStoreLimit FileStoreLimit
}

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return StartClusterConfig(t, n, "")
}

func StartClusterConfig(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startCluster(t, "", n, config)
	cluster.awaitInitial(t)
	return cluster
}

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
	l.require(t)
	cluster := l.startCluster(t, "", n, "")
	cluster.awaitInitial(t)
	return cluster
}

func (l FileStoreLimit) require(t testing.TB) {
	t.Helper()
	if l <= 0 {
		t.Fatalf("a member's file store limit is a number of bytes above 0, not %d", int64(l))
	}
}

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
		server := newServerIn(t, parent, clusterConfig(i, routes, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+config, []string{"-js"}, nil)
		server.name = memberName(i)
		cluster.Servers[i] = server
	}
	launches := make([]*launching, n)
	defer func() {
		for _, launch := range launches {
			if launch != nil {
				launch.abandon()
			}
		}
	}()
	for i, server := range cluster.Servers {
		launches[i] = server.begin(t)
	}
	for i, server := range cluster.Servers {
		server.finish(t, launches[i]).write(t, server.id)
		members[i].Store(server)
	}
	cluster.campaignMeta(t)
	return cluster
}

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
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account})
		}
	}
	return SettledRoutes(members, routes)
}

// RouteConn is one route connection a member reports, as nats-server's route monitor (Routez,
// /routez) names its fields: rid, remote_name and account.
type RouteConn struct {
	Rid     uint64
	Peer    string
	Account string
}

// SettledRoutes is the route connections of members, each member's from routes, as member, route
// id and peer, sorted and joined, or an error naming the first member, in members' order, that does
// not route to every other member over at least one pool connection. A caller reads it twice,
// around the step that needs the settled routes, and takes the routes as settled only when both
// answers are the same: AwaitReady reads around the members' records, and a real hub's start around
// a placement probe. A pool connection that registers between the reads changes the second answer.
// One still to come leaves its two members with no pool connection until it registers: nats-server
// v2.15.4 drops both connections of a pair that solicited each other at once and solicits again
// about 1 s later (server/route.go:2528-2566, :2921-2933). A connection pinned to an account
// (Account, "$SYS" for the system account's) does not count toward a peer: it stays up while every
// pool connection to that peer is down, and the pool's next registration, the first again, clears
// each member's record of the other (server/route.go:2394-2416).
func SettledRoutes(members []string, routes map[string][]RouteConn) (string, error) {
	var set []string
	for _, member := range members {
		peers := map[string]bool{}
		for _, route := range routes[member] {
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

type metaVote struct {
	id, vote string
	term     uint64
}

type metaVotes struct {
	leader string
	cast   []metaVote
	states []string
}

func (v metaVotes) String() string { return strings.Join(v.states, "; ") }

func (v metaVotes) begun() bool {
	for _, cast := range v.cast {
		if cast.term == 0 {
			return false
		}
	}
	return true
}

func (v metaVotes) mostVoted() int {
	var term uint64
	for _, cast := range v.cast {
		term = max(term, cast.term)
	}
	counts := map[string]int{}
	for _, cast := range v.cast {
		if cast.term == term && cast.vote != "" {
			counts[cast.vote]++
		}
	}
	most := 0
	for i, cast := range v.cast {
		if counts[cast.id] > counts[v.cast[most].id] {
			most = i
		}
	}
	return most
}

func (c *Cluster) readMetaVotes() metaVotes {
	votes := metaVotes{cast: make([]metaVote, len(c.Servers))}
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			votes.states = append(votes.states, c.Name(i)+" stopped")
			continue
		}
		group := metaGroup(srv)
		if group == nil {
			votes.states = append(votes.states, c.Name(i)+" runs no meta group yet")
			continue
		}
		votes.cast[i] = metaVote{id: group.ID, vote: group.Vote, term: group.Term}
		votes.states = append(votes.states, fmt.Sprintf("%s (%s) %s term %d voted for %q leader %q", c.Name(i), group.ID, group.State, group.Term, group.Vote, group.Leader))
		if group.Leader != "" {
			votes.leader = group.Leader
		}
	}
	return votes
}

func (c *Cluster) campaignMeta(t testing.TB) {
	t.Helper()
	votes := until(t, boundOf(t), "every member's JetStream meta group to have begun its first term, or one member to know its leader", func() (metaVotes, bool) {
		votes := c.readMetaVotes()
		return votes, votes.leader != "" || votes.begun()
	})
	if votes.leader != "" {
		return
	}
	i := votes.mostVoted()
	node, err := metaNode(c.Servers[i].natsServer())
	if err != nil {
		t.Fatalf("make member %s campaign for the JetStream meta group: %v", c.Name(i), err)
	}
	if err := node.CampaignImmediately(); err != nil && !node.Leader() {
		t.Fatalf("member %s's JetStream meta group did not campaign: %v (%s)", c.Name(i), err, votes)
	}
}

func metaNode(srv *natsserver.Server) (natsserver.RaftNode, error) {
	server := reflect.ValueOf(srv).Elem()
	lock, groups := server.FieldByName("rnMu"), server.FieldByName("raftNodes")
	if !lock.IsValid() || lock.Type() != reflect.TypeFor[sync.RWMutex]() || !groups.IsValid() || groups.Type() != reflect.TypeFor[map[string]natsserver.RaftNode]() {
		return nil, fmt.Errorf("nats-server %s's Server holds no rnMu sync.RWMutex and raftNodes map[string]RaftNode, the Raft groups its lookupRaftNode reads (nats-server v2.15.4 server/server.go:354-355, server/raft.go:904-912)", natsserver.VERSION)
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(lock.UnsafeAddr()))
	mu.RLock()
	defer mu.RUnlock()
	node := reflect.NewAt(groups.Type(), unsafe.Pointer(groups.UnsafeAddr())).Elem().Interface().(map[string]natsserver.RaftNode)[metaGroupName]
	if node == nil {
		return nil, fmt.Errorf("nats-server %s runs no Raft group %s on this member", natsserver.VERSION, metaGroupName)
	}
	return node, nil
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
