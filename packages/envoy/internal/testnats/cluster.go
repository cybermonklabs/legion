//go:build unix

package testnats

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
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
	name           string
	system         *systemUser
	probe          *routeProbe
	interest       map[int]*heldInterest
}

type systemUser struct{ name, password string }

var ownsAuthorization = regexp.MustCompile(`(?m)^\s*(accounts|system_account|operator|resolver|trusted|trusted_keys|auth_callout)\b`)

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

func (u *systemUser) config() string {
	if u == nil {
		return ""
	}
	return fmt.Sprintf("accounts { \"$SYS\" { users: [ { user: %q, password: %q } ] } }\n", u.name, u.password)
}

func (u *systemUser) dial(t testing.TB, url string) *natsgo.Conn {
	t.Helper()
	return dialAs(t, url, "", natsgo.UserInfo(u.name, u.password))
}

const clusterName = "envoy-test"

func StartCluster(t testing.TB, n int) *Cluster {
	t.Helper()
	return StartClusterConfig(t, n, "")
}

func StartClusterConfig(t testing.TB, n int, config string) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startCluster(t, memoryDirectoryOrDisk(t), n, config)
	cluster.awaitInitial(t)
	return cluster
}

// StartStatefulSetCluster boots a hub whose members are named as the pods of the StatefulSet name.
func StartStatefulSetCluster(t testing.TB, name string, n int, config string) *Cluster {
	t.Helper()
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%d", name, i)
	}
	cluster := noFileStoreLimit.startClusterMembers(t, memoryDirectoryOrDisk(t), clusterName, names, n, config)
	cluster.awaitInitial(t)
	return cluster
}

func StartClusterConfigWithSeed(t testing.TB, n int, config, seed string) *Cluster {
	t.Helper()
	if seed == "" {
		t.Fatal("a readiness user seed is required")
	}
	cluster := noFileStoreLimit.startCluster(t, memoryDirectoryOrDisk(t), n, config)
	cluster.readySeed = seed
	cluster.awaitInitial(t)
	return cluster
}

// StartClusterPart boots a hub that can grow during a test. Only the first running members
// start and route to each other, so JetStream can elect a leader without the absent members.
// Start on a remaining member joins it through the routes it already has.
func StartClusterPart(t testing.TB, n, running int) *Cluster {
	t.Helper()
	cluster := noFileStoreLimit.startClusterMembers(t, "", clusterName, memberNames(n), running, "")
	cluster.AwaitReady(t)
	return cluster
}

func (c *Cluster) awaitInitial(t testing.TB) {
	t.Helper()
	began := observeBegin()
	hold := routeHolding()
	if hold == nil {
		t.Fatal("placement control requires the route hold")
	}
	untilErr(t, boundOf(t), "real metadata readiness before the route pools reopen", func() (error, bool) {
		hold.mu.Lock()
		poolsHeld := hold.holding() && hold.dropped > 0
		hold.mu.Unlock()
		if !poolsHeld {
			return fmt.Errorf("the route pools have not been held or already reopened"), false
		}
		err := c.metaReady(peerRecords)
		return err, err == nil
	})
	t.Log("placement control saw ready metadata while the route pools were held")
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
	cluster := l.startCluster(t, memoryDirectoryOrDisk(t), n, "")
	cluster.awaitInitial(t)
	return cluster
}

// StartNamedCluster boots a hub whose cluster has a name of the test's own, by which a program tells one
// set of servers from another.
func (l FileStoreLimit) StartNamedCluster(t testing.TB, name string, n int, config, seed string) *Cluster {
	t.Helper()
	l.require(t)
	cluster := l.startClusterMembers(t, memoryDirectoryOrDisk(t), name, memberNames(n), n, config)
	cluster.readySeed = seed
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
	return l.startClusterMembers(t, parent, clusterName, memberNames(n), n, config)
}

func (l FileStoreLimit) startClusterAs(t testing.TB, parent string, n int, config string, system *systemUser) *Cluster {
	t.Helper()
	if n < 0 {
		t.Fatalf("a cluster needs at least 2 servers, not %d", n)
	}
	return l.startClusterMembersAs(t, parent, clusterName, memberNames(n), n, config, system, true)
}

func (l FileStoreLimit) startClusterMembers(t testing.TB, parent, name string, names []string, running int, config string) *Cluster {
	t.Helper()
	return l.startClusterMembersAs(t, parent, name, names, running, config, systemUserFor(t, config), false)
}

func (l FileStoreLimit) startClusterMembersAs(t testing.TB, parent, name string, names []string, running int, config string, system *systemUser, probeRoutes bool) *Cluster {
	t.Helper()
	n := len(names)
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
	cluster := &Cluster{
		Servers: make([]*Server, n), routes: relays, fileStoreLimit: l, name: name,
		system: system, interest: map[int]*heldInterest{},
	}
	for i := range n {
		hub := routes
		if i < running {
			hub = routes[:running]
		}
		server := newServerIn(t, parent, clusterConfig(name, names[i], i, hub, listeners[i].Addr().(*net.TCPAddr).IP.String(), l)+system.config()+config, []string{"-js"}, startSettings{probeRoutes: probeRoutes})
		server.name = names[i]
		members[i].Store(server)
		cluster.Servers[i] = server
	}
	active := cluster.Servers[:running]
	launches := make([]*launching, len(active))
	defer func() {
		for _, launch := range launches {
			if launch != nil {
				launch.abandon()
			}
		}
	}()
	end := boundOf(t)
	for i, server := range active {
		launches[i] = server.begin(t, end)
	}
	for i, server := range active {
		server.finish(t, launches[i]).write(t, server.id)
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
	t.Cleanup(cluster.dropInterest)
	cluster.campaignMeta(t, running)
	return cluster
}

func clusterConfig(name, member string, i int, routes []string, host string, limit FileStoreLimit) string {
	urls := make([]string, len(routes))
	for j, route := range routes {
		urls[j] = fmt.Sprintf("%q", "nats-route://"+route)
	}
	return fmt.Sprintf(`server_name: %q
%s
cluster {
  name: %q
  listen: %q
  advertise: %q
  no_advertise: true
  routes: [ %s ]
}
`, member, limit.jetStreamConfig(), name, net.JoinHostPort(host, "-1"), routes[i], strings.Join(urls, ", "))
}

func (l FileStoreLimit) jetStreamConfig() string {
	if l == noFileStoreLimit {
		return "jetstream {}"
	}
	return fmt.Sprintf("jetstream { max_file_store: %d }", int64(l))
}

func memberName(i int) string { return fmt.Sprintf("n%d", i+1) }

func memberNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = memberName(i)
	}
	return names
}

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

// FreezeRoutesBetween holds what members a and b send each other, and leaves each route to another
// member as it is, until the function that it returns is called.
func (c *Cluster) FreezeRoutesBetween(t testing.TB, a, b int) (thaw func()) {
	t.Helper()
	var thaws []func()
	thaw = sync.OnceFunc(func() {
		for _, thaw := range thaws {
			thaw()
		}
	})
	t.Cleanup(thaw)
	held, routes := 0, 0
	for _, pair := range [][2]int{{a, b}, {b, a}} {
		open, err := memberRoutes(c.Servers[pair[0]].natsServer())
		if err != nil {
			t.Fatalf("read the routes of %s: %v", c.Name(pair[0]), err)
		}
		var ports []int
		for _, route := range open {
			if route.RemoteName == c.Name(pair[1]) {
				routes++
				ports = append(ports, route.Port)
			}
		}
		thawed, frozen := c.routes[pair[0]].freezeLinks(ports)
		thaws = append(thaws, thawed)
		held += frozen
	}
	if held == 0 || held*2 != routes {
		t.Fatalf("%d relayed connections stand for the %d ends of the routes between %s and %s, want one for each two", held, routes, c.Name(a), c.Name(b))
	}
	return thaw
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
	end := boundOf(t)
	var asked string
	c.awaitMeta(t, end, &asked, false)
	for _, server := range c.Servers {
		if server.running() {
			connectAs(t, server.URL(), c.readySeed).Close()
		}
	}
	c.awaitMeta(t, end, &asked, true)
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
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Limit: math.MaxInt32})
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

func (c *Cluster) awaitMeta(t testing.TB, end waitEnd, asked *string, replyRoutes bool) {
	t.Helper()
	untilErr(t, end, "the JetStream meta group to be ready on every running member, over settled routes", func() (error, bool) {
		if c.probe == nil {
			if err := c.holdInterest(t); err != nil {
				return err, false
			}
		}
		err := c.settledMeta(memberRoutes, func(routes string) error {
			if c.system != nil && routes != *asked {
				if err := c.askStatistics(t, end); err != nil {
					return err
				}
				*asked = routes
			}
			if c.probe != nil {
				if err := c.probe.prove(t, c, routes); err != nil {
					return err
				}
			}
			if replyRoutes {
				return c.replyRoutesReady()
			}
			return nil
		})
		return err, err == nil
	})
}

func (c *Cluster) settledMeta(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error), settled func(routes string) error) error {
	before, err := c.routeSet(read)
	if err != nil {
		return err
	}
	if err := settled(before); err != nil {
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

type heldInterest struct {
	srv     *natsserver.Server
	conn    *natsgo.Conn
	cid     uint64
	account string
	subject string
}

func (c *Cluster) holdInterest(t testing.TB) error {
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		if held := c.interest[i]; held != nil {
			if held.srv == srv && !held.conn.IsClosed() {
				account, subscribed, err := heldSubscription(srv, held.cid, held.subject)
				if err != nil {
					held.conn.Close()
					delete(c.interest, i)
					return fmt.Errorf("read member %s's subscription to %s in account %s: %w", c.Name(i), held.subject, held.account, err)
				}
				if subscribed && account == held.account {
					continue
				}
			}
			held.conn.Close()
			delete(c.interest, i)
		}
		conn := dialAs(t, server.URL(), c.readySeed)
		inbox := conn.NewRespInbox()
		subject := inbox[:strings.LastIndexByte(inbox, '.')+1] + "*"
		if _, err := conn.SubscribeSync(subject); err != nil {
			conn.Close()
			return fmt.Errorf("hold member %s's interest in %s: %w", c.Name(i), subject, err)
		}
		if err := conn.FlushWithContext(Context(t)); err != nil {
			conn.Close()
			return fmt.Errorf("hold member %s's interest in %s: %w", c.Name(i), subject, err)
		}
		cid, err := conn.GetClientID()
		if err != nil {
			conn.Close()
			return fmt.Errorf("read the id of member %s's connection that holds its interest in %s: %w", c.Name(i), subject, err)
		}
		account, held, err := heldSubscription(srv, cid, subject)
		if err != nil {
			conn.Close()
			return fmt.Errorf("read member %s's subscription to %s: %w", c.Name(i), subject, err)
		}
		if !held {
			if err := conn.FlushWithContext(Context(t)); err != nil {
				conn.Close()
				return fmt.Errorf("member %s's connection %d stopped answering after its subscription to %s in account %s was absent: %w", c.Name(i), cid, subject, account, err)
			}
			conn.Close()
			t.Fatalf("member %s holds no subscription to %s from testnats' connection, which landed in account %s: the member's config refuses it, so no route can show that account's interest", c.Name(i), subject, account)
		}
		c.interest[i] = &heldInterest{srv: srv, conn: conn, cid: cid, account: account, subject: subject}
	}
	return nil
}

func (c *Cluster) dropInterest() {
	for _, held := range c.interest {
		held.conn.Close()
	}
}

func heldSubscription(srv *natsserver.Server, cid uint64, subject string) (string, bool, error) {
	conns, err := srv.Connz(&natsserver.ConnzOptions{CID: cid, Username: true})
	if err != nil {
		return "", false, err
	}
	if len(conns.Conns) == 0 {
		return "", false, fmt.Errorf("the server lists no connection %d", cid)
	}
	account := conns.Conns[0].Account
	if account == "" {
		account = natsserver.DEFAULT_GLOBAL_ACCOUNT
	}
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Test: strings.ReplaceAll(subject, "*", "testnats"), Limit: math.MaxInt32})
	if err != nil {
		return account, false, err
	}
	held := slices.ContainsFunc(subs.Subs, func(sub natsserver.SubDetail) bool {
		return sub.Cid == cid && sub.Subject == subject
	})
	if !held {
		conns, err := srv.Connz(&natsserver.ConnzOptions{CID: cid})
		if err != nil {
			return account, false, err
		}
		if len(conns.Conns) == 0 {
			return account, false, fmt.Errorf("connection %d disappeared while its subscription to %s in account %s was read", cid, subject, account)
		}
	}
	return account, held, nil
}

const statisticsRequest = "$SYS.REQ.SERVER.PING.STATSZ"

func (c *Cluster) askStatistics(t testing.TB, end waitEnd) error {
	for i, server := range c.Servers {
		if server.natsServer() == nil {
			continue
		}
		conn, err := natsgo.Connect(server.URL(), natsgo.NoReconnect(), endDial(end), natsgo.UserInfo(c.system.name, c.system.password))
		if errors.Is(err, natsgo.ErrAuthorization) {
			continue
		}
		if err != nil {
			return fmt.Errorf("connect to member %s to ask for statistics: %w", c.Name(i), err)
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
	return nil
}

func memberRoutes(srv *natsserver.Server) ([]*natsserver.RouteInfo, error) {
	routes, err := srv.Routez(&natsserver.RoutezOptions{})
	if err != nil {
		return nil, err
	}
	return routes.Routes, nil
}

const routeProbeSubject = "testnats.route.probe."

type routeProbe struct {
	seed           string
	proven, asking string
	members        map[int]*probedMember
	asked          map[string]*probeRequest
}

type probedMember struct {
	srv          *natsserver.Server
	user, system *natsgo.Conn
}

type probeRequest struct {
	inbox    string
	sub      *natsgo.Subscription
	answers  chan *natsgo.Msg
	answered bool
}

func newRouteProbe(t testing.TB, seed string) *routeProbe {
	t.Helper()
	p := &routeProbe{seed: seed, members: map[int]*probedMember{}, asked: map[string]*probeRequest{}}
	t.Cleanup(p.close)
	return p
}

func (p *routeProbe) close() {
	for _, member := range p.members {
		member.user.Close()
		member.system.Close()
	}
}

func (p *routeProbe) forget() {
	for _, request := range p.asked {
		_ = request.sub.Unsubscribe()
	}
	p.asked = map[string]*probeRequest{}
}

func (p *routeProbe) prove(t testing.TB, c *Cluster, routes string) error {
	if routes == p.proven {
		return nil
	}
	if routes != p.asking {
		p.forget()
		p.asking = routes
	}
	var running []int
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		if err := p.dial(t, c, i, srv); err != nil {
			return err
		}
		running = append(running, i)
	}
	var waiting []string
	for _, i := range running {
		for _, j := range running {
			if i == j {
				continue
			}
			peer := p.members[j].srv.ID()
			for _, way := range []struct {
				conn     *natsgo.Conn
				subject  string
				answerer func(*natsgo.Msg) string
			}{
				{p.members[i].user, routeProbeSubject + c.Name(j), probeAnswerer},
				{p.members[i].system, fmt.Sprintf("$SYS.REQ.SERVER.%s.STATSZ", peer), statszAnswerer},
			} {
				key := c.Name(i) + " " + way.subject
				request := p.asked[key]
				if request == nil {
					request = &probeRequest{inbox: way.conn.NewRespInbox(), answers: make(chan *natsgo.Msg, 8)}
					sub, err := way.conn.ChanSubscribe(request.inbox, request.answers)
					if err != nil {
						return fmt.Errorf("member %s's route probe: subscribe to its answers: %w", c.Name(i), err)
					}
					request.sub = sub
					p.asked[key] = request
				}
			drain:
				for !request.answered {
					select {
					case answer := <-request.answers:
						request.answered = way.answerer(answer) == peer
					default:
						break drain
					}
				}
				if request.answered {
					continue
				}
				if err := way.conn.PublishRequest(way.subject, request.inbox, nil); err != nil {
					return fmt.Errorf("member %s's route probe: ask %s: %w", c.Name(i), way.subject, err)
				}
				waiting = append(waiting, fmt.Sprintf("%s's request on %s", c.Name(i), way.subject))
			}
		}
	}
	if len(waiting) > 0 {
		return fmt.Errorf("the route probes are not all answered yet: no answer to %s", strings.Join(waiting, ", "))
	}
	p.forget()
	p.proven = routes
	return nil
}

func (p *routeProbe) dial(t testing.TB, c *Cluster, i int, srv *natsserver.Server) error {
	member := p.members[i]
	if member != nil && member.srv == srv && !member.user.IsClosed() && !member.system.IsClosed() {
		return nil
	}
	if member != nil {
		p.forget()
		member.user.Close()
		member.system.Close()
		delete(p.members, i)
	}
	end := boundOf(t)
	user, err := natsgo.Connect(c.Servers[i].URL(), slices.Concat([]natsgo.Option{natsgo.NoReconnect(), endDial(end)}, seedOptions(t, p.seed))...)
	if err != nil {
		return fmt.Errorf("member %s's route probe: connect as the probe user: %w", c.Name(i), err)
	}
	returned := false
	defer func() {
		if !returned {
			user.Close()
		}
	}()
	id := srv.ID()
	if _, err := user.Subscribe(routeProbeSubject+c.Name(i), func(msg *natsgo.Msg) { _ = msg.Respond([]byte(id)) }); err != nil {
		return fmt.Errorf("member %s's route probe: answer at %s: %w", c.Name(i), routeProbeSubject+c.Name(i), err)
	}
	system := c.system.dial(t, c.Servers[i].URL())
	p.members[i] = &probedMember{srv: srv, user: user, system: system}
	returned = true
	return nil
}

func probeAnswerer(answer *natsgo.Msg) string { return string(answer.Data) }

func statszAnswerer(answer *natsgo.Msg) string {
	var stats struct {
		Server struct {
			ID string `json:"id"`
		} `json:"server"`
	}
	if json.Unmarshal(answer.Data, &stats) != nil {
		return ""
	}
	return stats.Server.ID
}

func (c *Cluster) routeSet(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)) (string, error) {
	var members, servers, probed, timed []string
	routes := map[string][]RouteConn{}
	pools := map[string]int{}
	interest := c.probe == nil
	var heldAccount string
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
		routing := server.routeOptions()
		if routing.compression != natsserver.CompressionAccept {
			return "", fmt.Errorf("member %s runs its routes with compression %q, not %q, the only mode under which each route reports a round trip only from a PONG on it (SettledRoutes)", c.Name(i), routing.compression, natsserver.CompressionAccept)
		}
		if routing.shortFirstPingOff {
			probed = append(probed, c.Name(i))
		} else {
			timed = append(timed, c.Name(i))
		}
		members = append(members, c.Name(i))
		servers = append(servers, c.Name(i)+"="+srv.ID())
		pools[c.Name(i)] = varz.Cluster.PoolSize
		if interest {
			held := c.interest[i]
			if held == nil || held.srv != srv {
				return "", fmt.Errorf("member %s has no current testnats subscription", c.Name(i))
			}
			account, subscribed, err := heldSubscription(srv, held.cid, held.subject)
			if err != nil {
				return "", fmt.Errorf("read member %s's subscription to %s: %w", c.Name(i), held.subject, err)
			}
			if !subscribed || account != held.account {
				return "", fmt.Errorf("member %s's account %s does not show testnats' subscription to %s", c.Name(i), held.account, held.subject)
			}
			if heldAccount != "" && account != heldAccount {
				return "", fmt.Errorf("member %s admitted testnats to account %s, other members admitted it to %s", c.Name(i), account, heldAccount)
			}
			heldAccount = account
		}
		for _, info := range infos {
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account, RTT: info.RTT, NumSubs: info.NumSubs})
		}
	}
	switch {
	case len(probed) > 0 && len(timed) > 0:
		return "", fmt.Errorf("members %v run with the short first PING off and members %v with it on, so neither settle check covers the cluster", probed, timed)
	case len(probed) > 0 && c.probe == nil:
		return "", fmt.Errorf("members %v run with the short first PING off, and the cluster holds no route probe user to prove their routes with (routeProbe): its config sets up an auth callout of its own", probed)
	}
	if heldAccount == "" {
		heldAccount = natsserver.DEFAULT_GLOBAL_ACCOUNT
	}
	set, err := settledRoutes(members, routes, pools, []RouteAccount{
		{Name: heldAccount},
		{Name: natsserver.DEFAULT_SYSTEM_ACCOUNT, Pinned: true},
	}, len(probed) > 0)
	if err != nil {
		return "", err
	}
	return strings.Join(servers, " ") + "; " + set, nil
}

// RouteConn is one connection from Routez, including the peer's subscription count on that route.
type RouteConn struct {
	Rid     uint64
	Peer    string
	Account string
	RTT     string
	NumSubs uint32
}

// RouteAccount names an account whose routes must be registered at every peer.
// Pinned requires a dedicated route rather than the account's FNV-1a pool slot.
type RouteAccount struct {
	Name   string
	Pinned bool
}

// SettledRoutes requires the whole pool, positive RTT on every route, and peer interest on
// each required account's pool slot or pinned route. Callers retain local interest in those
// accounts and compare two returned route sets around the operation that needs them.
func SettledRoutes(members []string, routes map[string][]RouteConn, pools map[string]int, accounts []RouteAccount) (string, error) {
	return settledRoutes(members, routes, pools, accounts, false)
}

func settledRoutes(members []string, routes map[string][]RouteConn, pools map[string]int, accounts []RouteAccount, probed bool) (string, error) {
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
			case probed && pool != 1:
				return "", fmt.Errorf("member %s and member %s run a route pool of %d, where members with no short first PING run 1 (serverOptions)", member, other, pool)
			case !probed && pool < 2:
				return "", fmt.Errorf("member %s and member %s run a route pool of %d, which cannot show a connection both hold", member, other, pool)
			case held[other] == 0:
				return "", fmt.Errorf("member %s has no pool route to member %s", member, other)
			case held[other] < pool:
				return "", fmt.Errorf("member %s holds %d of the %d pool connections to member %s", member, held[other], pool, other)
			case probed:
				for _, account := range accounts {
					if account.Pinned && !slices.ContainsFunc(routes[member], func(route RouteConn) bool {
						return route.Peer == other && route.Account == account.Name
					}) {
						return "", fmt.Errorf("member %s has no route pinned to account %s to member %s", member, account.Name, other)
					}
				}
				continue
			}
			if err := peerInterest(member, other, routes[member], pools[other], accounts); err != nil {
				return "", err
			}
			for _, route := range routes[member] {
				if route.Peer != other {
					continue
				}
				if rtt, err := time.ParseDuration(route.RTT); err != nil || rtt <= 0 {
					pinned := ""
					if route.Account != "" {
						pinned = ", pinned to account " + route.Account + ","
					}
					return "", fmt.Errorf("member %s's route %d to member %s%s reports no measured round trip (rtt %q): its first PONG has not come", member, route.Rid, other, pinned, route.RTT)
				}
			}
		}
	}
	slices.Sort(set)
	return strings.Join(set, " "), nil
}

func peerInterest(member, other string, routes []RouteConn, pool int, accounts []RouteAccount) error {
	for _, account := range accounts {
		pinned := false
		for _, route := range routes {
			if route.Peer != other || route.Account != account.Name {
				continue
			}
			pinned = true
			if route.NumSubs == 0 {
				return fmt.Errorf("member %s's route %d to member %s, pinned to account %s, holds none of member %s's interest: member %s has not registered it", member, route.Rid, other, account.Name, other, other)
			}
		}
		if pinned {
			continue
		}
		if account.Pinned {
			return fmt.Errorf("member %s has no route pinned to account %s to member %s", member, account.Name, other)
		}
		slot := accountSlot(account.Name, pool)
		index := 0
		found := false
		for _, route := range routes {
			if route.Peer != other || route.Account != "" {
				continue
			}
			if index == slot {
				found = true
				if route.NumSubs == 0 {
					return fmt.Errorf("member %s's route %d to member %s, at pool slot %d, which carries account %s, holds none of member %s's interest: member %s has not registered it", member, route.Rid, other, slot, account.Name, other, other)
				}
				break
			}
			index++
		}
		if !found {
			return fmt.Errorf("member %s lists %d pool connections to member %s, so none at pool slot %d, which carries account %s", member, index, other, slot, account.Name)
		}
	}
	return nil
}

func accountSlot(account string, pool int) int {
	if pool <= 1 {
		return 0
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(account))
	return int(hash.Sum32() % uint32(pool))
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

func (c *Cluster) readMetaVotes(running int) metaVotes {
	votes := metaVotes{cast: make([]metaVote, running)}
	for i, server := range c.Servers[:running] {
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

func (c *Cluster) campaignMeta(t testing.TB, running int) {
	t.Helper()
	votes := until(t, boundOf(t), "every running member's JetStream meta group to have begun its first term, or one member to know its leader", func() (metaVotes, bool) {
		votes := c.readMetaVotes(running)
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
