//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// StartClusterConfig gives every member the configuration it is passed: each admits a user its
// authorization holds and refuses one it does not, and its no_auth_user lets the cluster start.
func TestEveryClusterMemberTakesTheConfigItIsGiven(t *testing.T) {
	t.Parallel()
	seed, public := User(t)
	stranger, _ := User(t)
	_, fallback := User(t)
	cluster := StartClusterConfig(t, 3, fmt.Sprintf("authorization {\n  users = [ {nkey: %q}, {nkey: %q} ]\n}\nno_auth_user: %q\n", public, fallback, fallback))
	for i, uri := range cluster.URLs() {
		conn, err := AwaitConnectSeed(t, uri, seed)
		if err != nil {
			t.Fatalf("member %s refused a user its authorization holds: %v", cluster.Name(i), err)
		}
		conn.Close()
		if _, err := AwaitConnectSeed(t, uri, stranger); !errors.Is(err, natsgo.ErrAuthorization) {
			t.Fatalf("member %s answered a user its authorization does not hold with %v, want an authorization violation", cluster.Name(i), err)
		}
	}
}

func TestServerOptionsOrdersRoutesByURLBeforeTheServerOwnsThem(t *testing.T) {
	t.Parallel()
	want := []string{
		"nats-route://a@127.0.0.3:6222",
		"nats-route://m@127.0.0.2:6222",
		"nats-route://z@127.0.0.1:6222",
	}
	for _, routes := range []string{
		`"nats-route://z@127.0.0.1:6222", "nats-route://a@127.0.0.3:6222", "nats-route://m@127.0.0.2:6222"`,
		`"nats-route://m@127.0.0.2:6222", "nats-route://z@127.0.0.1:6222", "nats-route://a@127.0.0.3:6222"`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "nats.conf")
		if err := os.WriteFile(path, []byte("cluster { routes: [ "+routes+" ] }\n"), 0o600); err != nil {
			t.Fatalf("write the route configuration: %v", err)
		}
		opts, err := serverOptions(path, nil, filepath.Join(dir, "store"), "127.0.0.1", nil)
		if err != nil {
			t.Fatalf("parse the route configuration: %v", err)
		}
		if len(opts.Routes) != len(want) {
			t.Fatalf("parsed %d routes, want %d", len(opts.Routes), len(want))
		}
		for i, route := range opts.Routes {
			if got := route.String(); got != want[i] {
				t.Fatalf("route %d = %q, want %q before start or reload", i, got, want[i])
			}
		}
	}
}

func TestAMemberReloadKeepsCommunicationWhenTheRouteOrderChanges(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	conns := make([]*natsgo.Conn, len(cluster.Servers))
	subs := make([]*natsgo.Subscription, len(conns))
	subjects := make([]string, len(conns))
	for i, server := range cluster.Servers {
		conns[i] = Connect(t, server.URL())
		subjects[i] = fmt.Sprintf("reload.routes.%d", i)
		sub, err := conns[i].SubscribeSync(subjects[i])
		if err != nil {
			t.Fatalf("subscribe on member %s: %v", cluster.Name(i), err)
		}
		subs[i] = sub
		if err := conns[i].FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush member %s's subscription: %v", cluster.Name(i), err)
		}
	}
	for _, subject := range subjects {
		cluster.AwaitInterest(t, subject)
	}
	communicate := func(stage string) {
		t.Helper()
		for i, conn := range conns {
			next := (i + 1) % len(conns)
			want := fmt.Sprintf("%s from %s", stage, cluster.Name(i))
			if err := conn.Publish(subjects[next], []byte(want)); err != nil {
				t.Fatalf("%s: publish through member %s: %v", stage, cluster.Name(i), err)
			}
			msg, err := subs[next].NextMsgWithContext(Context(t))
			if err != nil {
				t.Fatalf("%s: receive on member %s: %v", stage, cluster.Name(next), err)
			}
			if got := string(msg.Data); got != want {
				t.Fatalf("%s: member %s received %q, want %q", stage, cluster.Name(next), got, want)
			}
		}
	}
	communicate("before reload")

	member := cluster.Servers[0]
	config, err := os.ReadFile(member.configPath)
	if err != nil {
		t.Fatalf("read member n1's configuration: %v", err)
	}
	routes := make([]string, len(cluster.routes))
	for i, route := range cluster.routes {
		routes[i] = fmt.Sprintf("%q", "nats-route://"+route.listener.Addr().String())
	}
	reordered := strings.Join([]string{routes[2], routes[0], routes[1]}, ", ")
	reloadConfig := strings.Replace(string(config), strings.Join(routes, ", "), reordered, 1)
	if reloadConfig == string(config) {
		t.Fatal("the reload configuration did not change the route order")
	}
	if err := member.Reload(t, reloadConfig); err != nil {
		t.Fatalf("reload member n1 with reordered routes: %v", err)
	}
	communicate("after reordering routes")
	if err := cluster.ReloadMember(t, 0, ""); err != nil {
		t.Fatalf("reload member n1 with routes in member order: %v", err)
	}
	communicate("after restoring member order")
}

// A three-copy stream takes a publish once every member routes its subjects, takes another after
// its first leader stops and every running member routes them again, and catches that member up
// when it restarts on its own store and URLs.
func TestAThreeCopyStreamKeepsALeaderAndTakesAPublishWithOneMemberStopped(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	conn := connectCluster(t, cluster)
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	cluster.CreateStream(t, natsgo.StreamConfig{Name: "THREE", Subjects: []string{"three.>"}, Replicas: 3, Storage: natsgo.FileStorage})
	// The create is answered once the group has a leader, before every member routes the
	// stream's subjects: a publish through a member that does not yet is answered no responders.
	info := AwaitStreamLeader(t, js, "THREE", "")
	cluster.AwaitStream(t, "THREE", "three.before")
	if _, err := js.Publish("three.before", []byte("before")); err != nil {
		t.Fatalf("publish with every member running: %v", err)
	}
	if got := Copies(info.Cluster); got != 3 {
		t.Fatalf("stream has %d copies, want 3: %+v", got, info.Cluster)
	}
	leader := cluster.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("stream leader %q is no member of the cluster", info.Cluster.Leader)
	}

	cluster.Servers[leader].Stop(t)
	cluster.AwaitReady(t)
	AwaitStreamLeader(t, js, "THREE", cluster.Name(leader))
	// Only a stream's leader subscribes to its subjects, so the stopped leader's interest went
	// with it. A member answers a stream info once its Raft node leads the stream's group
	// (isStreamLeader, nats-server's server/jetstream_cluster.go), which is what AwaitStreamLeader
	// reads, and subscribes only later, when its monitorStream goroutine takes that leader change
	// (processStreamLeaderChange, then setLeader and subscribeToStream in server/stream.go). The
	// interest then reaches the other running member over the routes. A publish before either is
	// answered no responders, which nats.go retries twice, 250 ms apart, and then gives as
	// `nats: no response from stream`, as for the first publish before the create's interest.
	cluster.AwaitStream(t, "THREE", "three.after")
	ack, err := js.Publish("three.after", []byte("after"))
	if err != nil {
		t.Fatalf("publish with member %s stopped: %v", cluster.Name(leader), err)
	}
	if ack.Sequence != 2 {
		t.Fatalf("publish with a member stopped stored sequence %d, want 2", ack.Sequence)
	}

	cluster.Servers[leader].Start(t)
	cluster.AwaitReady(t)
	// The restarted member has caught up once the stream again holds three settled copies.
	info = AwaitStreamCopies(t, js, "THREE", 3)
	if info.State.Msgs != 2 || info.State.LastSeq != 2 {
		t.Fatalf("stream state = %+v, want both messages", info.State)
	}
}

// connectCluster connects to every member of cluster in one server list, reconnecting to another
// member when the one it holds stops.
func connectCluster(t *testing.T, cluster *Cluster) *natsgo.Conn {
	t.Helper()
	Connect(t, cluster.URL()).Close()
	return dialCluster(t, cluster, "a connection to the cluster", func(*natsgo.Conn) bool { return true },
		natsgo.MaxReconnects(-1), natsgo.ReconnectWait(reconnectWait))
}

// dialCluster dials cluster's server list with options until a dial connects and connected holds
// of its connection, closing each other connection, and returns that one, closed at the test's
// end. A dial that fails or lands elsewhere is made again until the end of a wait on a server's
// own fact (until, testDeadline), as Connect's own wait makes its dial again, so a dial that
// nats.go's own two seconds ran out on costs the test time and not its result.
func dialCluster(t *testing.T, cluster *Cluster, what string, connected func(*natsgo.Conn) bool, options ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	dial := until(t, boundOf(t), what, func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(cluster.URL(), options...)
		if err != nil {
			return dialAttempt{err: err}, false
		}
		if !connected(conn) {
			name := conn.ConnectedServerName()
			conn.Close()
			return dialAttempt{err: fmt.Errorf("connected to %q", name)}, false
		}
		return dialAttempt{conn: conn}, true
	})
	t.Cleanup(dial.conn.Close)
	return dial.conn
}

// A route credential's refusal names its user and never prints its password, which every test log
// of the run would otherwise hold (CodeQL's clear-text logging of sensitive information). The
// control is a credential of letters and digits alone, which is taken whole.
func TestARouteCredentialRefusalPrintsNoPassword(t *testing.T) {
	refused := func(user, password string) string {
		t.Helper()
		recorder := &fatalRecorder{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			newRouteAuth(recorder, user, password)
		}()
		<-done
		if recorder.message == "" {
			t.Fatalf("user %q with a password of %d characters was not refused", user, len(password))
		}
		return recorder.message
	}
	const notAlphanumeric = "not-letters-and-digits"
	if message := refused("route", notAlphanumeric); strings.Contains(message, notAlphanumeric) || !strings.Contains(message, `"route"`) {
		t.Fatalf("the refusal of a bad password prints it, or does not name its user: %s", message)
	}
	if message := refused("ro ute", "secret1"); strings.Contains(message, "secret1") || !strings.Contains(message, `"ro ute"`) {
		t.Fatalf("the refusal of a bad user prints the password, or does not name the user: %s", message)
	}
	if auth := newRouteAuth(t, "route", "secret1"); auth.user != "route" || auth.password != "secret1" {
		t.Fatalf("control: the credential of letters and digits was taken as %+v", *auth)
	}
}

// A cluster with route authorization (StartClusterRouteAuth) routes its members to each other with
// the credential, and refuses a server that routes to a member with none: the member logs the
// route's authentication error and never lists it. Its control is the same server with the
// credential, which the member lists among its routes, so the refusal is the credential's. It fails
// when the members do not route (StartClusterRouteAuth's AwaitReady), when the cluster block takes no
// authorization (the server with no credential joins), or when the route URLs carry none (the
// members cannot route to each other).
func TestAClusterWithRouteAuthorizationRefusesARouteWithoutItsCredential(t *testing.T) {
	cluster := StartClusterRouteAuth(t, 2, "route", "secret1", "")
	member := cluster.Servers[0]
	target := member.natsServer().ClusterAddr().String()
	listed := func() bool {
		routez, err := member.natsServer().Routez(&natsserver.RoutezOptions{})
		if err != nil {
			t.Fatalf("read member %s's routes: %v", member.Name(), err)
		}
		for _, route := range routez.Routes {
			if route.RemoteName == "outsider" {
				return true
			}
		}
		return false
	}

	startOutsider(t, (&url.URL{Scheme: "nats-route", User: url.UserPassword("route", "secret1"), Host: target}).String())
	until(t, boundOf(t), fmt.Sprintf("member %s to list the server that routed to it with the cluster's credential", member.Name()), func() (string, bool) {
		return "not listed", listed()
	})

	cluster = StartClusterRouteAuth(t, 2, "route", "secret1", "")
	member = cluster.Servers[0]
	target = member.natsServer().ClusterAddr().String()
	startOutsider(t, "nats-route://"+target)
	until(t, boundOf(t), fmt.Sprintf("member %s to log a route authentication error of a route with no credential", member.Name()), func() (string, bool) {
		log := member.Log()
		return log, strings.Contains(log, "authentication error")
	})
	if listed() {
		t.Fatalf("member %s lists the server that routed to it with no credential", member.Name())
	}
}

// startOutsider runs a server named outsider, with no JetStream, whose one route is route, in the
// members' cluster name, shut down when the test ends.
func startOutsider(t *testing.T, route string) {
	t.Helper()
	routeURL, err := url.Parse(route)
	if err != nil {
		t.Fatalf("the outsider's route %q: %v", route, err)
	}
	srv, err := natsserver.NewServer(&natsserver.Options{
		ServerName: "outsider", Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		Cluster: natsserver.ClusterOpts{Name: "envoy-test", Host: "127.0.0.1", Port: -1},
		Routes:  []*url.URL{routeURL},
	})
	if err != nil {
		t.Fatalf("create the outsider: %v", err)
	}
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	until(t, boundOf(t), "the outsider to accept connections", func() (string, bool) {
		return "not ready", srv.ReadyForConnections(readyProbe)
	})
}

// The cluster is not ready while a member has made no reply wildcard, nor while another member's
// routes do not hold one it made, and is ready once AwaitReady has run: replyRoutesReady reads the
// members' own subscriptions and their routes', so a request through any member can be answered
// by any other. The routes are frozen while the first request through member n1 makes its
// wildcard, so the other members cannot have heard it.
func TestTheClusterIsNotReadyUntilEveryMembersReplyWildcardIsRouted(t *testing.T) {
	t.Parallel()
	cluster := noFileStoreLimit.startCluster(t, "", 3, "", nil)
	cluster.awaitMeta(t)
	if err := cluster.replyRoutesReady(); err == nil || !strings.Contains(err.Error(), "member n1 has no reply wildcard") {
		t.Fatalf("before any request entered a member, replyRoutesReady = %v, want member n1 to have no reply wildcard", err)
	}

	thaw := cluster.FreezeRoutes(t)
	defer thaw()
	conn, err := ConnectSeed(t, cluster.Servers[0].URL(), "")
	if err != nil {
		t.Fatalf("connect to member n1: %v", err)
	}
	defer conn.Close()
	// The answer is beside the point (the meta leader may be another member, which the frozen
	// routes keep the request from): the request's crossing of the JetStream import makes n1's
	// wildcard, and the flush returns once n1 has read it.
	if err := conn.PublishRequest("$JS.API.INFO", natsgo.NewInbox(), nil); err != nil {
		t.Fatalf("send the request through member n1: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the request through member n1: %v", err)
	}
	if err := cluster.replyRoutesReady(); err == nil || !strings.Contains(err.Error(), "member n2 has not heard member n1's reply wildcard _R_.") {
		t.Fatalf("with the routes frozen after n1 made its wildcard, replyRoutesReady = %v, want member n2 not to have heard it", err)
	}

	thaw()
	cluster.AwaitReady(t)
	if err := cluster.replyRoutesReady(); err != nil {
		t.Fatalf("after AwaitReady, replyRoutesReady = %v, want nil", err)
	}
}

// AwaitReady restarts no member while the test holds the routes frozen (FreezeRoutes), when no
// member hears another and the silence is the test's own, and judges a member mute only once the
// routes move bytes again: every connection the test made to a running member, which Connect
// never reconnects, is still connected after the wait. The meta leader is stopped and the routes
// frozen at once, so the meta group has no leader and AwaitReady waits with every route frozen
// until the thaw, which a timer makes 5 s past muteAfter, as infra/streams'
// TestStreamsCheckChangesNothing thaws its routes. The connections are made before the stop: a
// connect after it waits for a new meta leader, and the freeze would then come too late to keep
// one from being elected. It fails when AwaitReady restarts a member the freeze kept silent, which
// drops that member's connections.
func TestAwaitReadyRestartsNoMemberWhileTheRoutesAreFrozen(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	leader := -1
	for i, server := range cluster.Servers {
		if server.natsServer().JetStreamIsLeader() {
			leader = i
			break
		}
	}
	if leader < 0 {
		t.Fatal("no member leads the JetStream meta group once the cluster is ready")
	}
	conns := make([]*natsgo.Conn, len(cluster.Servers))
	for i, server := range cluster.Servers {
		if i != leader {
			conns[i] = Connect(t, server.URL())
			t.Cleanup(conns[i].Close)
		}
	}

	cluster.Servers[leader].Stop(t)
	thaw := cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	time.AfterFunc(muteAfter+5*time.Second, thaw)
	cluster.AwaitReady(t)
	for i, conn := range conns {
		if conn == nil {
			continue
		}
		if status := conn.Status(); status != natsgo.CONNECTED {
			t.Errorf("with meta leader %s stopped and the routes frozen past muteAfter, the connection to member %s is %v after AwaitReady, want CONNECTED", cluster.Name(leader), cluster.Name(i), status)
		}
	}
}

// reconnectWait is nats.go's own wait between a client's reconnect attempts, shortened from its
// two seconds so a test that waits for a client to move to another member is not held by it; no
// verdict here rests on an attempt not being made within it.
const reconnectWait = 100 * time.Millisecond
