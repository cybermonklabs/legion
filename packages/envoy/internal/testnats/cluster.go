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
	system         *systemUser
	probe          *routeProbe
	interest       map[int]*heldInterest
}

// systemUser is a user of nats-server's default system account ($SYS) that only testnats knows,
// as which the start asks the members for their statistics (askStatistics).
type systemUser struct{ name, password string }

// ownsAuthorization matches a config that sets up accounts, a system account, an operator or an
// auth callout of its own: testnats cannot add its system user there without changing that setup.
var ownsAuthorization = regexp.MustCompile(`(?m)^\s*(accounts|system_account|operator|resolver|trusted|trusted_keys|auth_callout)\b`)

// systemUserFor is a new system user for a cluster whose members run config, or nil where config
// sets up its own accounts, operator or auth callout; that start then waits for each member's
// periodic STATSZ.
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

func (u *systemUser) dial(t testing.TB, url string) *natsgo.Conn {
	t.Helper()
	return dialAs(t, url, "", natsgo.UserInfo(u.name, u.password))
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
	cluster := &Cluster{Servers: make([]*Server, n), routes: relays, fileStoreLimit: l, system: system, interest: map[int]*heldInterest{}}
	t.Cleanup(cluster.dropInterest)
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
	listening := time.Now()
	restarts := 0
	var asked string
	untilErr(t, boundOf(t), "the JetStream meta group to be ready on every running member, over settled routes", func() (error, bool) {
		if c.probe == nil {
			if err := c.holdInterest(t); err != nil {
				return err, false
			}
		}
		err := c.settledMeta(memberRoutes, func(routes string) error {
			if c.system != nil && routes != asked {
				if err := c.askStatistics(t); err != nil {
					return err
				}
				asked = routes
			}
			if c.probe == nil {
				return nil
			}
			return c.probe.prove(t, c, routes)
		})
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

const interestSubject = "_testnats.route.interest.held.here"

type heldInterest struct {
	srv  *natsserver.Server
	conn *natsgo.Conn
}

func (c *Cluster) holdInterest(t testing.TB) error {
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		if held := c.interest[i]; held != nil {
			if held.srv == srv && !held.conn.IsClosed() {
				cid, err := held.conn.GetClientID()
				if err != nil {
					return fmt.Errorf("read member %s's connection holding %s in account %s: %w", c.Name(i), interestSubject, natsserver.DEFAULT_GLOBAL_ACCOUNT, err)
				}
				account, subscribed, err := heldSubscription(srv, cid)
				if err != nil {
					held.conn.Close()
					delete(c.interest, i)
					return fmt.Errorf("read member %s's subscription to %s in account %s: %w", c.Name(i), interestSubject, natsserver.DEFAULT_GLOBAL_ACCOUNT, err)
				}
				if subscribed && account == natsserver.DEFAULT_GLOBAL_ACCOUNT {
					continue
				}
			}
			held.conn.Close()
			delete(c.interest, i)
		}
		conn := dialAs(t, server.URL(), c.readySeed)
		if _, err := conn.SubscribeSync(interestSubject); err != nil {
			conn.Close()
			return fmt.Errorf("hold member %s's interest in %s: %w", c.Name(i), interestSubject, err)
		}
		if err := conn.FlushWithContext(Context(t)); err != nil {
			conn.Close()
			return fmt.Errorf("hold member %s's interest in %s: %w", c.Name(i), interestSubject, err)
		}
		cid, err := conn.GetClientID()
		if err != nil {
			conn.Close()
			return fmt.Errorf("read the id of member %s's connection that holds its interest in %s: %w", c.Name(i), interestSubject, err)
		}
		account, held, err := heldSubscription(srv, cid)
		if err != nil {
			conn.Close()
			return fmt.Errorf("read member %s's subscription to %s: %w", c.Name(i), interestSubject, err)
		}
		switch {
		case !held:
			conn.Close()
			t.Fatalf("member %s holds no subscription to %s from testnats' connection, which landed in account %s: the member's config refuses it, so no route can show account %s's interest", c.Name(i), interestSubject, account, natsserver.DEFAULT_GLOBAL_ACCOUNT)
		case account != natsserver.DEFAULT_GLOBAL_ACCOUNT:
			conn.Close()
			t.Fatalf("testnats' connection to member %s, which holds its subscription to %s, landed in account %s, not %s, so no route can show account %s's interest", c.Name(i), interestSubject, account, natsserver.DEFAULT_GLOBAL_ACCOUNT, natsserver.DEFAULT_GLOBAL_ACCOUNT)
		}
		c.interest[i] = &heldInterest{srv: srv, conn: conn}
	}
	return nil
}

func (c *Cluster) dropInterest() {
	for _, held := range c.interest {
		held.conn.Close()
	}
}

func holdsGlobalInterest(srv *natsserver.Server) (bool, error) {
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: natsserver.DEFAULT_GLOBAL_ACCOUNT, Test: interestSubject, Limit: math.MaxInt32})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(subs.Subs, func(sub natsserver.SubDetail) bool { return sub.Subject == interestSubject }), nil
}

func heldSubscription(srv *natsserver.Server, cid uint64) (string, bool, error) {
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
	subs, err := srv.Subsz(&natsserver.SubszOptions{Subscriptions: true, Account: account, Test: interestSubject, Limit: math.MaxInt32})
	if err != nil {
		return account, false, err
	}
	held := slices.ContainsFunc(subs.Subs, func(sub natsserver.SubDetail) bool {
		return sub.Cid == cid && sub.Subject == interestSubject
	})
	if !held {
		conns, err := srv.Connz(&natsserver.ConnzOptions{CID: cid})
		if err != nil {
			return account, false, err
		}
		if len(conns.Conns) == 0 {
			return account, false, fmt.Errorf("connection %d disappeared while its subscription to %s in account %s was read", cid, interestSubject, account)
		}
	}
	return account, held, nil
}

const statisticsRequest = "$SYS.REQ.SERVER.PING.STATSZ"

func (c *Cluster) askStatistics(t testing.TB) error {
	for i, server := range c.Servers {
		if server.natsServer() == nil {
			continue
		}
		conn := c.system.dial(t, server.URL())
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

// routeProbeSubject is the subject at which each member's probe user answers, followed by the
// member's name.
const routeProbeSubject = "testnats.route.probe."

// routeProbe proves the routes of members that run one pooled connection with no short first PING
// (serverOptions), whose round trips cannot show in time, by a request answered across each, each
// way between each pair. Two members whose dials crossed each list a connection that the other has
// closed as a duplicate (nats-server v2.15.4 server/route.go:2321-2326, :898-906, :2247-2280). A
// member sends a subscription's interest to a peer only on its route for the subscription's
// account: the pooled connection at the account's index, which for $G under a pool of 1 is 0
// (route.go:545-553, server.go:1061-1066, :2758-2777), or its pinned connection, which $SYS has
// (opts.go:6273-6292, route.go:2670-2700, :1817-1866). The peer keeps that interest on the
// connection it arrived on (route.go:1582), and sends a message for it on that connection
// (client.go:5456-5490, :5646, :5659). So a request between them in $G crosses the pooled
// connection, its reply crosses it the other way, and a STATSZ request in $SYS
// ($SYS.REQ.SERVER.<id>.STATSZ, events.go:68, :1541) crosses the pinned one; across a crossed
// connection, one of the two interests never arrives and the peer never answers. Others can answer
// in its place: the requester's own member, holding no interest, with a 503 status
// (client.go:4758-4771), and any responder on that member whose subscription matches the subject,
// such as a replying wildcard subscriber or a stream that stores the subject and acks it. So an
// answer counts only when it names the peer's server: the peer's probe responder answers with its
// server's ID (dial), a STATSZ answer carries it as server.id (events.go:517, :537-543), and prove
// compares each with the ID of the peer it asked (probeAnswerer, statszAnswerer). The probe user
// is a static user of $G that skips the callout (callout.go: startClusterWithCallout), so no
// account is added and $G keeps JetStream (jetstream.go:784-794, server.go:1902-1922). It changes
// no PING setting: the short first PING stays off (serverOptions).
type routeProbe struct {
	seed string
	// proven is the route set every request was answered at, and asking the one the requests in
	// asked were sent for: an answer counts only for the route set its request was sent at.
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

// prove sends, without waiting, the requests across routes that are not answered yet and reads the
// answers that came since the last call: nil once every request sent at this route set is answered.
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

// dial keeps a connection to member i as the probe user, answering at its probe subject with its
// server's ID, and one as the cluster's system user, dialling again after the member restarts.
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
	id := srv.ID()
	if _, err := user.Subscribe(routeProbeSubject+c.Name(i), func(msg *natsgo.Msg) { _ = msg.Respond([]byte(id)) }); err != nil {
		user.Close()
		return fmt.Errorf("member %s's route probe: answer at %s: %w", c.Name(i), routeProbeSubject+c.Name(i), err)
	}
	system := c.system.dial(t, c.Servers[i].URL())
	p.members[i] = &probedMember{srv: srv, user: user, system: system}
	return nil
}

// probeAnswerer is the server a probe responder's answer names (dial).
func probeAnswerer(answer *natsgo.Msg) string { return string(answer.Data) }

// statszAnswerer is the server a STATSZ answer names, its server.id (nats-server v2.15.4
// server/events.go:152-155, :517, :537-543, :1112).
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

// routeSet is the running members' settled route set, or why it is not settled. A server numbers
// its connections, route ids among them, from 1 (nats-server v2.15.4 server/client.go:727,
// monitor.go:895), so after every member restarts the same ids can name new connections. The set
// therefore also names each member's server by its ID, which each server draws anew
// (server.go:772-773, :811), so nothing kept for one set (the statistics awaitMeta asked for,
// routeProbe's proven set) holds for another server.
func (c *Cluster) routeSet(read func(*natsserver.Server) ([]*natsserver.RouteInfo, error)) (string, error) {
	var members, servers, probed, timed []string
	routes := map[string][]RouteConn{}
	pools := map[string]int{}
	interest := c.probe == nil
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
			held, err := holdsGlobalInterest(srv)
			if err != nil {
				return "", fmt.Errorf("read member %s's subscriptions in account %s: %w", c.Name(i), natsserver.DEFAULT_GLOBAL_ACCOUNT, err)
			}
			if !held {
				return "", fmt.Errorf("member %s's account %s does not show testnats' subscription to %s", c.Name(i), natsserver.DEFAULT_GLOBAL_ACCOUNT, interestSubject)
			}
		}
		for _, info := range infos {
			routes[c.Name(i)] = append(routes[c.Name(i)], RouteConn{Rid: info.Rid, Peer: info.RemoteName, Account: info.Account, RTT: info.RTT, subs: info.NumSubs})
		}
	}
	switch {
	case len(probed) > 0 && len(timed) > 0:
		return "", fmt.Errorf("members %v run with the short first PING off and members %v with it on, so neither settle check covers the cluster", probed, timed)
	case len(probed) > 0 && c.probe == nil:
		return "", fmt.Errorf("members %v run with the short first PING off, and the cluster holds no route probe user to prove their routes with (routeProbe): its config sets up an auth callout of its own", probed)
	}
	set, err := settledRoutes(members, routes, pools, len(probed) > 0, interest)
	if err != nil {
		return "", err
	}
	return strings.Join(servers, " ") + "; " + set, nil
}

// RouteConn is one route connection a member reports, as nats-server's route monitor (Routez,
// /routez) names its fields: rid, remote_name, account and rtt.
type RouteConn struct {
	Rid     uint64
	Peer    string
	Account string
	RTT     string
	subs    uint32
}

// SettledRoutes is the route connections of members, each member's from routes, as member, route
// id and peer, sorted and joined, or an error naming the first member, in members' order, that does
// not hold the whole pool of route connections to every other member, or that lists a connection
// to another member with no measured round trip. The fact it reads is each member's registered
// route connections (nats-server's /routez), with their round trips, against the larger of the two
// members' configured pool sizes, each member's from pools (/varz cluster.pool_size). A caller
// reads it twice, around the step that needs the settled routes, and takes the routes as settled
// only when both answers are the same: AwaitReady reads around the members' records, and a real
// hub's start around a placement probe. A pool connection that registers or closes between the
// reads changes the second answer.
//
// Two members whose dials crossed are refused in each member's own read, with no clock. A crossed
// connection is one that its dialer registered and the other member closed as a duplicate: in pool
// slot 0 when both dial first at once (nats-server v2.15.4 server/route.go:2292-2302, :2392,
// :2321-2326, :898-906), in a later slot when both take the same empty slot (:2348-2349,
// :2322-2326), and on a route pinned to an account when both dial it at once (:2247-2280). Until
// the close reaches it, the dialer lists that connection, so a crossing in a later slot or on a
// pinned route can show the whole pool at both members while a connection is closed at both ends.
// So every connection a member lists to another member, pooled or pinned, must report a measured
// round trip. /routez's rtt is 0 until the connection's first PONG (monitor.go:668-676,
// client.go:2903-2904), and a member that closed a connection answers no PING on it
// (client.go:2846-2849), so a crossed connection never reports one. The dialer of a pool slot
// before the pool's last sends its PING as it registers the slot (route.go:2461-2468); every other
// connection end sends its first PING from the ping timer it starts on the first INFO
// (route.go:789-793), 1.0-1.2 s later (client.go:7383-7409, server.go:57), so the round trips cost
// up to about 1.2 s after the last connection registers. That holds only under the default cluster
// compression, accept (opts.go:6297-6302), against accept at the peer, which negotiates no
// compression and starts each end's ping timer at its first INFO (server.go:632-637): off and
// not-supported start the timer at connect (route.go:2064), a negotiated compression starts it once
// compression is on (:963), either of which can answer a PING before the other member's duplicate
// close, and under s2_auto the round trip is taken from the connection's start with no PONG
// (route.go:917-921). So routeSet refuses a member whose Options configure any other mode (findings
// a-e: dispatch://INFRA-8447/artifact/item51d-reader-route-rtt-md). Routez's
// did_solicit cannot pair the two ends of a connection instead: a member that solicits a peer marks
// a connection it accepted from that peer solicited too (route.go:2321-2341, :2490-2525,
// :2548-2556).
//
// The whole pool is required as well. A soliciting member opens its pool's next connection only on
// the PONG to the PING it sends after its INFO (:2369-2372, :2461-2469, client.go:2909-2933), so a
// member holding the whole pool to a peer holds at least one connection that the peer holds too, and
// no registration of a first pool connection is still to come. Each registration of a first pool
// connection, the crossed ones in slot 0 among them, clears the member's record of the peer
// (route.go:2397-2414), which statisticsHeld refuses until a STATSZ fills it again; the members'
// statistics cannot show that one is coming, because the STATSZ crosses on the connection pinned to
// the system account (opts.go:6276-6292), not on the pool. A pool of 1 is whole with the one
// connection a member holds alone, so a pair whose larger pool size is below 2 is refused. A
// connection pinned to an account (Account, "$SYS" for the system account's) does not count toward
// a pool: it stays up while every pool connection to that peer is down.
//
// A cluster that testnats starts with no route probe also needs each member's routes to every other
// member that carry the peer's interest to hold it. Before it reads the routes, testnats holds a
// subscription of its own on every member, on _testnats.route.interest.held.here, so that the
// global account, $G, carries interest even where nothing else subscribes in it before the start
// settles (JetStream reaches $G only through a service import, which no route carries). The start
// fails, naming the subject and the account, where that subscription is refused or lands outside
// $G, and a member whose $G does not show it yet leaves the routes unsettled. The routes that carry
// the peer's interest are the connection pinned to the system account and the pool connection that
// carries $G, in pool slot FNV-1a of "$G" modulo the pool size, on both members alike (nats-server
// v2.15.4 server/route.go:540-553), which is that member's connection to the peer at that place
// among the pool connections Routez lists, in slot order (monitor.go:936, route.go:3340-3359). A
// member sends a peer its interest only once it has registered the peer's connection
// (route.go:2278, :2456), and Routez counts it (subscriptions, monitor.go:904), so a connection
// that the peer refused as a duplicate holds none, even when it measured a round trip before the
// refusal. The other pool slots, and a real hub's members, whose accounts this package does not set
// up, keep the round-trip check alone.
func SettledRoutes(members []string, routes map[string][]RouteConn, pools map[string]int) (string, error) {
	return settledRoutes(members, routes, pools, false, false)
}

// settledRoutes is SettledRoutes, or, with probed, the check for members that run one pooled
// connection with no short first PING (serverOptions), whose round trips cannot show in time: each
// member holds its one pooled connection and its pinned $SYS connection to every other member, and
// routeProbe proves both by a request answered across each.
func settledRoutes(members []string, routes map[string][]RouteConn, pools map[string]int, probed, interest bool) (string, error) {
	var set []string
	for _, member := range members {
		held, system := map[string]int{}, map[string]int{}
		for _, route := range routes[member] {
			switch route.Account {
			case "":
				held[route.Peer]++
			case natsserver.DEFAULT_SYSTEM_ACCOUNT:
				system[route.Peer]++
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
			case probed && system[other] == 0:
				return "", fmt.Errorf("member %s has no route pinned to account %s to member %s", member, natsserver.DEFAULT_SYSTEM_ACCOUNT, other)
			case probed:
				continue
			}
			if interest {
				if err := peerInterest(member, other, routes[member], pool); err != nil {
					return "", err
				}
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

func peerInterest(member, other string, routes []RouteConn, pool int) error {
	var pooled []RouteConn
	pinned := false
	for _, route := range routes {
		if route.Peer != other {
			continue
		}
		switch route.Account {
		case "":
			pooled = append(pooled, route)
		case natsserver.DEFAULT_SYSTEM_ACCOUNT:
			pinned = true
			if route.subs == 0 {
				return fmt.Errorf("member %s's route %d to member %s, pinned to account %s, holds none of member %s's interest: member %s has not registered it", member, route.Rid, other, route.Account, other, other)
			}
		}
	}
	if !pinned {
		return fmt.Errorf("member %s has no route pinned to account %s to member %s", member, natsserver.DEFAULT_SYSTEM_ACCOUNT, other)
	}
	slot := globalAccountSlot(pool)
	if slot >= len(pooled) {
		return fmt.Errorf("member %s lists %d pool connections to member %s, so none at pool slot %d, which carries account %s", member, len(pooled), other, slot, natsserver.DEFAULT_GLOBAL_ACCOUNT)
	}
	if route := pooled[slot]; route.subs == 0 {
		return fmt.Errorf("member %s's route %d to member %s, at pool slot %d, which carries account %s, holds none of member %s's interest: member %s has not registered it", member, route.Rid, other, slot, natsserver.DEFAULT_GLOBAL_ACCOUNT, other, other)
	}
	return nil
}

func globalAccountSlot(pool int) int {
	if pool <= 1 {
		return 0
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(natsserver.DEFAULT_GLOBAL_ACCOUNT))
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
