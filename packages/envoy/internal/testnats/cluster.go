//go:build unix

package testnats

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
)

type Cluster struct {
	Servers        []*Server
	routes         []*relay
	readySeed      string
	fileStoreLimit FileStoreLimit
	system         *systemUser
}

// systemUser is a user of nats-server's default system account ($SYS) that only testnats knows,
// as which the start asks the members for their statistics (askStatistics).
type systemUser struct{ name, password string }

// ownsAuthorization matches a config that sets up accounts, a system account, an operator or an
// auth callout of its own: testnats cannot add its system user there without changing that setup.
var ownsAuthorization = regexp.MustCompile(`(?m)^\s*(accounts|system_account|operator|resolver|trusted|trusted_keys|auth_callout)\b`)

// systemUserFor is a new system user for a cluster whose members run config, or nil where config
// sets up its own accounts, operator or auth callout; that start then waits for each member's
// periodic STATSZ, as it did before.
func systemUserFor(t testing.TB, config string) *systemUser {
	t.Helper()
	if ownsAuthorization.MatchString(config) {
		return nil
	}
	return newSystemUser(t)
}

func newSystemUser(t testing.TB) *systemUser {
	t.Helper()
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatalf("make the system user's password: %v", err)
	}
	return &systemUser{name: "testnats-system", password: hex.EncodeToString(secret)}
}

// config puts the user in nats-server's default system account. A config with no account,
// authorization or operator of its own then gets a no-auth user for $G from nats-server, so a
// client with no credentials lands in $G as before (nats-server v2.15.4 server/server.go:1569-1590),
// and $G keeps JetStream, since only the global and system accounts are set up
// (server/server.go:1902-1922, server/jetstream.go:784-794).
func (u *systemUser) config() string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf("accounts { \"$SYS\" { users: [ { user: %q, password: %q } ] } }\n", u.name, u.password)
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
	return l.startClusterAs(t, parent, n, config, systemUserFor(t, config))
}

func (l FileStoreLimit) startClusterAs(t testing.TB, parent string, n int, config string, system *systemUser) *Cluster {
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
	cluster := &Cluster{Servers: make([]*Server, n), routes: relays, fileStoreLimit: l, system: system}
	for i := range n {
		server := newServerIn(t, parent, clusterConfig(i, routes, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+system.config()+config, []string{"-js"}, nil)
		server.name = memberName(i)
		cluster.Servers[i] = server
	}
	launches := make([]*launching, n)
	defer func() {
		for _, launch := range launches {
			if launch != nil {
				launch.abandon(t)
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
	asked := c.system == nil
	untilErr(t, boundOf(t), "the JetStream meta group to be ready on every running member, over settled routes", func() (error, bool) {
		err := c.settledMeta(memberRoutes, func() error {
			if asked {
				return nil
			}
			if err := c.askStatistics(t); err != nil {
				return err
			}
			asked = true
			return nil
		})
		return err, err == nil
	})
}

func (c *Cluster) settledMeta(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error), settled func() error) error {
	before, err := c.routeSet(read)
	if err != nil {
		return err
	}
	if err := settled(); err != nil {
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

const statisticsRequest = "$SYS.REQ.SERVER.PING.STATSZ"

// askStatistics has every running member broadcast its statistics at once. A member's first pool
// registration with a peer clears its record of that peer (nats-server v2.15.4
// server/route.go:2397-2414), and the record is filled again only by that peer's STATSZ, whose
// interval backs off from 250 ms to 10 s from the peer's start (server/events.go:102,
// :1152-1162, :1178-1183). A request on $SYS.REQ.SERVER.PING.STATSZ with no reply subject makes
// each member publish its statistics on its own broadcast subject (:2346-2369), which every peer's
// record takes (:1262-1264, :1850-1890). Only a client of the system account can send it, so the
// request goes as the cluster's system user, on a connection closed once it is sent.
func (c *Cluster) askStatistics(t testing.TB) error {
	for i, server := range c.Servers {
		if server.natsServer() == nil {
			continue
		}
		conn, err := natsgo.Connect(server.URL(), natsgo.UserInfo(c.system.name, c.system.password), natsgo.NoReconnect(), endDial(boundOf(t)))
		if err != nil {
			return fmt.Errorf("connect to member %s as the system account's user %s: %w", c.Name(i), c.system.name, err)
		}
		defer conn.Close()
		if err := conn.Publish(statisticsRequest, nil); err != nil {
			return fmt.Errorf("ask the members for their statistics through member %s: %w", c.Name(i), err)
		}
		if err := conn.FlushWithContext(Context(t)); err != nil {
			return fmt.Errorf("ask the members for their statistics through member %s: %w", c.Name(i), err)
		}
		return nil
	}
	return errors.New("no member is running to ask for its statistics")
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
	pools := map[string]int{}
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		infos, err := read(srv)
		if err != nil {
			return "", fmt.Errorf("read member %s's routes: %w", c.Name(i), err)
		}
		varz, err := srv.Varz(nil)
		if err != nil {
			return "", fmt.Errorf("read member %s's route pool size: %w", c.Name(i), err)
		}
		members = append(members, c.Name(i))
		pools[c.Name(i)] = varz.Cluster.PoolSize
		for _, info := range infos {
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account})
		}
	}
	return SettledRoutes(members, routes, pools)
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
// not hold the whole pool of route connections to every other member. The fact it reads is each
// member's registered route connections (nats-server's /routez) against the larger of the two
// members' configured pool sizes, each member's from pools (/varz cluster.pool_size). A caller
// reads it twice, around the step that needs the settled routes, and takes the routes as settled
// only when both answers are the same: AwaitReady reads around the members' records, and a real
// hub's start around a placement probe. A pool connection that registers or closes between the
// reads changes the second answer.
//
// The whole pool is what shows that both members hold one of its connections. Two members that
// solicit each other at once can each register its own connection in slot 0 (nats-server v2.15.4
// server/route.go:2292-2302, :2392) and then close the other's as a duplicate when it reads that
// connection's INFO (:2321-2326, :898-906), so for a moment both reads can show a pool route each
// way. Each then holds one pool connection that the other is about to close, and solicits again
// about 1 s later (:2528-2566, :2921-2933). That one connection is all either holds: a soliciting
// member opens its pool's next connection only on the PONG to the PING it sends after its INFO
// (:2369-2372, :2461-2469, client.go:2909-2933), which the member that closed the connection never
// sends. A member holding the whole pool to a peer therefore holds at least one connection that the
// peer holds too, so no registration of a first pool connection is still to come. Each such
// registration, the crossed ones in slot 0 among them, clears the member's record of the peer
// (route.go:2397-2414), which statisticsHeld refuses until a STATSZ fills it again; the members'
// statistics cannot show that one is coming, because the STATSZ crosses on the connection pinned to
// the system account (opts.go:6276-6292), not on the pool. A pool of 1 is whole with the one
// connection a member holds alone, so a pair whose larger pool size is below 2 is refused. A
// connection pinned to an account (Account, "$SYS" for the system account's) does not count toward
// a pool: it stays up while every pool connection to that peer is down.
func SettledRoutes(members []string, routes map[string][]RouteConn, pools map[string]int) (string, error) {
	var set []string
	for _, member := range members {
		held := map[string]int{}
		for _, route := range routes[member] {
			if route.Account == "" {
				held[route.Peer]++
			}
			set = append(set, fmt.Sprintf("%s/%d/%s", member, route.Rid, route.Peer))
		}
		for _, other := range members {
			if other == member {
				continue
			}
			pool := max(pools[member], pools[other])
			switch {
			case pool < 2:
				return "", fmt.Errorf("member %s and member %s run a route pool of %d, which cannot show a connection both hold", member, other, pool)
			case held[other] == 0:
				return "", fmt.Errorf("member %s has no pool route to member %s", member, other)
			case held[other] < pool:
				return "", fmt.Errorf("member %s holds %d of the %d pool connections to member %s", member, held[other], pool, other)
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
	node, err := raftNode(c.Servers[i].natsServer(), metaGroupName)
	if err != nil {
		t.Fatalf("make member %s campaign for the JetStream meta group: %v", c.Name(i), err)
	}
	// A member that wins as it is asked answers errAlreadyLeader once its state is Leader, before
	// Leader() reports it (nats-server v2.15.4 server/raft.go:2604-2608, :6656-6670, :1648-1661).
	if err := node.CampaignImmediately(); err != nil && node.State() != natsserver.Leader {
		t.Fatalf("member %s's JetStream meta group did not campaign: %v (%s)", c.Name(i), err, votes)
	}
}

func raftNode(srv *natsserver.Server, group string) (natsserver.RaftNode, error) {
	server := reflect.ValueOf(srv).Elem()
	lock, groups := server.FieldByName("rnMu"), server.FieldByName("raftNodes")
	if !lock.IsValid() || lock.Type() != reflect.TypeFor[sync.RWMutex]() || !groups.IsValid() || groups.Type() != reflect.TypeFor[map[string]natsserver.RaftNode]() {
		return nil, fmt.Errorf("nats-server %s's Server holds no rnMu sync.RWMutex and raftNodes map[string]RaftNode, the Raft groups its lookupRaftNode reads (nats-server v2.15.4 server/server.go:354-355, server/raft.go:904-912)", natsserver.VERSION)
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(lock.UnsafeAddr()))
	mu.RLock()
	defer mu.RUnlock()
	node := reflect.NewAt(groups.Type(), unsafe.Pointer(groups.UnsafeAddr())).Elem().Interface().(map[string]natsserver.RaftNode)[group]
	if node == nil {
		return nil, fmt.Errorf("nats-server %s runs no Raft group %s on this member", natsserver.VERSION, group)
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
