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
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
		server := startIn(t, parent, clusterConfig(i, routes, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+config, []string{"-js"}, nil)
		server.name = memberName(i)
		members[i].Store(server)
		cluster.Servers[i] = server
	}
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
func (c *Cluster) awaitMeta(t testing.TB) {
	t.Helper()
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
	pools := map[string]int{}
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
		varz, err := srv.Varz(&natsserver.VarzOptions{})
		if err != nil {
			return "", fmt.Errorf("read member %s's route pool size: %w", c.Name(i), err)
		}
		members = append(members, c.Name(i))
		pools[c.Name(i)] = max(varz.Cluster.PoolSize, 1)
		for _, info := range infos {
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account, Start: info.Start})
		}
	}
	return routesUp(members, pools, routes)
}

func routesUp(members []string, pools map[string]int, routes map[string][]RouteConn) (string, error) {
	var set []string
	pinned := map[[2]string][]string{}
	for _, member := range members {
		pool := map[string]int{}
		accounts := map[string]map[string]int{}
		for _, route := range routes[member] {
			set = append(set, fmt.Sprintf("%s/%d/%s", member, route.Rid, route.Peer))
			if route.Account == "" {
				pool[route.Peer]++
				continue
			}
			if accounts[route.Peer] == nil {
				accounts[route.Peer] = map[string]int{}
			}
			accounts[route.Peer][route.Account]++
		}
		for _, peer := range members {
			if peer == member {
				continue
			}
			want := max(pools[member], pools[peer])
			switch held := pool[peer]; {
			case held < want:
				return "", fmt.Errorf("member %s holds %d of its %d pool routes to member %s", member, held, want, peer)
			case held > want:
				return "", fmt.Errorf("member %s holds %d pool routes to member %s, more than its pool of %d: a duplicate route", member, held, peer, want)
			}
			var held []string
			for account, n := range accounts[peer] {
				if n > 1 {
					return "", fmt.Errorf("member %s holds %d routes to member %s pinned to account %s: a duplicate route", member, n, peer, account)
				}
				held = append(held, account)
			}
			slices.Sort(held)
			pinned[[2]string{member, peer}] = held
		}
	}
	for pair, held := range pinned {
		if back := pinned[[2]string{pair[1], pair[0]}]; !slices.Equal(held, back) {
			return "", fmt.Errorf("member %s holds routes to member %s pinned to accounts %v, and member %s holds %v back", pair[0], pair[1], held, pair[1], back)
		}
	}
	slices.Sort(set)
	return strings.Join(set, " "), nil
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
// between, as a real hub's start does around a placement probe. A connection pinned to an account
// (Account, "$SYS" for the system account's) does not count toward a peer: it stays up while every
// pool connection to that peer is down, and the pool's next registration, the first again, clears
// each member's record of the other (server/route.go:2371-2389).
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

// AwaitStreamRestored waits for every expected live copy of stream in account to finish restoring.
// When every member runs, the leader must also report every configured copy current and online.
func (c *Cluster) AwaitStreamRestored(t testing.TB, js natsgo.JetStreamContext, account, stream string) {
	t.Helper()
	running := 0
	for _, server := range c.Servers {
		if server.natsServer() != nil {
			running++
		}
	}
	if running > 0 && running == len(c.Servers) {
		AwaitSettledStream(t, js, stream)
	}
	untilErr(t, boundOf(t), fmt.Sprintf("every live copy of stream %s to finish restoring", stream), func() (error, bool) {
		err := c.streamRestored(account, stream, func(srv *natsserver.Server) bool {
			return srv.JetStreamIsStreamCurrent(account, stream)
		})
		return err, err == nil
	})
}

func (c *Cluster) streamRestored(account, stream string, current func(*natsserver.Server) bool) error {
	running, hosts, copies := 0, 0, 0
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		running++
		detail, hosted, err := ownStream(srv, account, stream)
		if err != nil {
			return fmt.Errorf("read stream %s on member %s: %w", stream, c.Name(i), err)
		}
		if !hosted {
			continue
		}
		hosts++
		if detail.Config == nil {
			return fmt.Errorf("member %s reports no configuration for stream %s", c.Name(i), stream)
		}
		copies = max(copies, max(1, detail.Config.Replicas))
		if !current(srv) {
			return fmt.Errorf("member %s hosts stream %s but is not current", c.Name(i), stream)
		}
	}
	if hosts == 0 {
		return fmt.Errorf("no running member hosts stream %s", stream)
	}
	if expected := min(copies, running); hosts != expected {
		return fmt.Errorf("%d running members host stream %s, want %d live copies of %d configured", hosts, stream, expected, copies)
	}
	return nil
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
		detail, hosted, err := ownStream(srv, account, stream)
		state := detail.State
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

func ownStream(srv *natsserver.Server, account, stream string) (natsserver.StreamDetail, bool, error) {
	info, err := srv.Jsz(&natsserver.JSzOptions{Account: account, Streams: true, Config: true})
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
	return c.storesAlike(account, stream, seq)
}

// AwaitMembersAlike waits until every running member that hosts stream of account holds, by its own
// store (Jsz), as many messages as the others from the same first sequence to the same last one, at
// or above the last the stream's leader held as the wait read it on js. A test waits for it after a
// delete, a purge or a write that replaced its key's last value, before a consumer may read the
// stream: a consumer reads the store of the member that leads it, and a member applies what the
// leader has acknowledged at its own moment. The members apply one log in one order, so one that has
// not yet applied a removal holds more messages, or ends at a lower sequence, than the leader.
func (c *Cluster) AwaitMembersAlike(t testing.TB, js jetstream.JetStream, account, stream string) {
	t.Helper()
	untilErr(t, boundOf(t), fmt.Sprintf("every running member to hold stream %s as its leader does", stream), func() (error, bool) {
		handle, err := js.Stream(Context(t), stream)
		if err == nil {
			err = c.storesAlike(account, stream, handle.CachedInfo().State.LastSeq)
		}
		return err, err == nil
	})
}

func (c *Cluster) storesAlike(account, stream string, seq uint64) error {
	var stores []memberStore
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		detail, hosted, err := ownStream(srv, account, stream)
		if err != nil {
			return fmt.Errorf("read the store of %s on %s: %w", stream, c.Name(i), err)
		}
		if hosted {
			stores = append(stores, memberStore{member: c.Name(i), state: detail.State})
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

const (
	muteAfter     = 15 * time.Second
	muteRestarts  = 3
	metaGroupName = "_meta_"
)

var startsMute = map[string]bool{"2.10.29": true}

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
