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

// largeStreamBytes is the byte limit of the stream that test creates: 64 GiB on each of three
// copies, which a member that takes 75% of the free disk holds only where the disk has more than
// about 85 GiB free.
const largeStreamBytes = 64 << 30

// clusterNoPeers is the JetStream error code of a clustered stream create that the meta leader
// finds no members to place on (JSClusterNoPeersErrF, nats-server v2.15.1
// jetstream_errors_generated.go), whose description names the reason: "insufficient storage" where
// no member has the stream's byte limit free in its file store (selectPeerGroup,
// server/jetstream_cluster.go:10809-10838).
const clusterNoPeers natsgo.ErrorCode = 10005

// A member started with a file store limit (FileStoreLimit) takes it as given: its own JetStream
// configuration, its /jsz answer's config.max_storage read from the in-process server, reports it,
// and the cluster places a three-copy stream whose 64 GiB byte limit most test machines' free disk
// would not hold. $JS.API.INFO would say nothing of it, as it reports the account's limits. The
// control starts the cluster with no limit: each member then takes 75% of its store directory's
// free disk (dynJetStreamConfig and diskAvailable, nats-server v2.15.1
// server/jetstream.go:2820-2825 and server/disk_avail.go:23-37), and where that is below the
// stream's byte limit the meta leader refuses the create for want of storage. Where every member's
// store holds the byte limit, the control proves nothing and skips, saying why.
func TestAClusterMemberTakesTheFileStoreLimitItIsGiven(t *testing.T) {
	t.Parallel()
	large := natsgo.StreamConfig{Name: "LARGE", Subjects: []string{"large.>"}, Replicas: 3, Storage: natsgo.FileStorage, MaxBytes: largeStreamBytes}
	t.Run("limit", func(t *testing.T) {
		t.Parallel()
		cluster := LargeFileStoreLimit.StartCluster(t, 3)
		for i, server := range cluster.Servers {
			if got := memberFileStore(t, server); got != int64(LargeFileStoreLimit) {
				t.Fatalf("member %s reports a file store limit of %d bytes, want the %d it was given", cluster.Name(i), got, int64(LargeFileStoreLimit))
			}
		}
		if err := createOnCluster(t, cluster, large); err != nil {
			t.Fatalf("create a three-copy stream of %d bytes on members with %d bytes of file store each: %v", large.MaxBytes, int64(LargeFileStoreLimit), err)
		}
	})
	t.Run("no limit", func(t *testing.T) {
		t.Parallel()
		cluster := StartCluster(t, 3)
		stores := make([]string, len(cluster.Servers))
		short := false
		for i, server := range cluster.Servers {
			store := memberFileStore(t, server)
			stores[i] = fmt.Sprintf("%s %d", cluster.Name(i), store)
			short = short || store < largeStreamBytes
		}
		if !short {
			t.Skipf("every member's file store, 75%% of the free disk, holds the stream's %d bytes (%s), so no refusal can show the limit was needed", large.MaxBytes, strings.Join(stores, ", "))
		}
		err := createOnCluster(t, cluster, large)
		var refusal *natsgo.APIError
		if !errors.As(err, &refusal) || refusal.ErrorCode != clusterNoPeers || !strings.Contains(refusal.Description, "insufficient storage") {
			t.Fatalf("create a three-copy stream of %d bytes on members whose file stores hold fewer (%s): %v, want the cluster's refusal for insufficient storage (error code %d)", large.MaxBytes, strings.Join(stores, ", "), err, clusterNoPeers)
		}
	})
}

// memberFileStore is the file store limit server's JetStream runs with, as its /jsz answer gives it
// (config.max_storage), read from the in-process server.
func memberFileStore(t *testing.T, server *Server) int64 {
	t.Helper()
	srv := server.natsServer()
	if srv == nil {
		t.Fatalf("member %s is not running", server.Name())
	}
	info, err := srv.Jsz(nil)
	if err != nil {
		t.Fatalf("read member %s's JetStream: %v", server.Name(), err)
	}
	return info.Config.MaxStore
}

// createOnCluster sends the create of config to cluster until the cluster answers it (sendCreate),
// and returns the answer: nil once the stream is made, or the cluster's refusal.
func createOnCluster(t *testing.T, cluster *Cluster, config natsgo.StreamConfig) error {
	t.Helper()
	conn := Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return sendCreate(t, conn, "create stream "+config.Name, createSendWait, []string{"$JS.API.STREAM.CREATE." + config.Name}, func() error {
		_, err := js.AddStream(&config)
		return err
	})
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

// reconnectWait is nats.go's own wait between a client's reconnect attempts, shortened from its
// two seconds so a test that waits for a client to move to another member is not held by it; no
// verdict here rests on an attempt not being made within it.
const reconnectWait = 100 * time.Millisecond

// clientPlace is where a client is, its status and the member it is connected to: the reading a
// wait for its move prints when the move never comes.
type clientPlace struct {
	Status natsgo.Status
	Server string
}

// A member in lame duck closes its clients' connections over its lame-duck window, and a client
// that knows the cluster's other URLs reconnects to one of them: the move a hub's server change
// forces on every session. The client knows only the URLs it was given, since the members
// advertise none of their own.
func TestALameDuckMemberSendsItsClientsToAnotherMember(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	// The client is on the first URL's member, as DontRandomize dials the list in order; a dial that
	// ran out on it before landing on another is made again.
	conn := dialCluster(t, cluster, fmt.Sprintf("a connection to the first URL's member %s", cluster.Name(0)),
		func(conn *natsgo.Conn) bool { return conn.ConnectedServerName() == cluster.Name(0) },
		natsgo.DontRandomize(),
		natsgo.ReconnectWait(reconnectWait),
		natsgo.MaxReconnects(-1),
	)
	if discovered := conn.DiscoveredServers(); len(discovered) != 0 {
		t.Fatalf("the members advertised %v to the client, want no URL beyond the ones it was given", discovered)
	}

	// The lame duck runs on a goroutine of its own, since the client's move is awaited meanwhile.
	down := make(chan struct{})
	go func() {
		defer close(down)
		cluster.Servers[0].LameDuck()
	}()
	until(t, boundOf(t), fmt.Sprintf("the client to move off %s to another member of the cluster", cluster.Name(0)), func() (clientPlace, bool) {
		place := clientPlace{Status: conn.Status(), Server: conn.ConnectedServerName()}
		return place, place.Status == natsgo.CONNECTED && cluster.Member(place.Server) > 0
	})
	receive(t, boundOf(t), "the lame duck of the member the client was on to finish", down)
	cluster.Servers[0].Start(t)
	cluster.AwaitReady(t)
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

// AwaitReady waits on the cluster's state, bounded by the test's own deadline (testDeadline), not
// by a fixed time: under a deadline only seconds away, a ready cluster passes, and a cluster that
// cannot become ready (one member started again alone, which can win no election) fails the wait,
// naming the end it read from that deadline and the state it waited for. That failure is the
// control that the state is checked and the bound is the test's; the passing call is the control
// that the short deadline alone does not fail the wait.
//
// No verdict reads how long a call took. A ready cluster can lose its meta leader on a loaded
// machine and need the passing call asked again, which the body explains beside the until call.
// The failing call's bound is read from the end its failure names: that end must come no later than
// the deadline the call was given (testDeadline names that deadline itself where a stall before the
// wait began has already passed it), and no earlier than short/2 before it, the earliest the test's
// deadline gives (testDeadline is halfway to the deadline when little is left).
func TestAwaitReadyWaitsOnTheClustersStateUntilTheTestsDeadline(t *testing.T) {
	t.Parallel()
	const short = 6 * time.Second
	cluster := StartCluster(t, 3)
	await := func(at time.Time) string {
		recorder := deadlineRecorder{fatalRecorder: &fatalRecorder{TB: t}, deadline: at}
		done := make(chan struct{})
		go func() {
			defer close(done)
			cluster.AwaitReady(recorder)
		}()
		receive(t, boundOf(t), "the control's AwaitReady goroutine to return", done)
		return recorder.message
	}
	// Ask the passing call again whenever it fails, as one whose meta leader was lost can, each time
	// once AwaitReady under the test's own deadline has seen the cluster ready again, until one passes
	// within the test's give-up (until, bounded by boundOf). An AwaitReady that a deadline only
	// seconds away fails by itself never passes, so the row fails at that give-up; being parallel,
	// it fails there alone.
	until(t, boundOf(t), "a call on a ready cluster to pass under a deadline a few seconds away", func() (string, bool) {
		message := await(time.Now().Add(short))
		if message != "" {
			cluster.AwaitReady(t)
		}
		return message, message == ""
	})
	// One member started again on its own, with the other two stopped, can win no election: two of
	// three are its quorum, so no running member ever leads the meta group.
	for _, server := range cluster.Servers {
		server.Stop(t)
	}
	cluster.Servers[0].Start(t)
	at := time.Now().Add(short)
	message := await(at)
	if !strings.Contains(message, "short of the test binary's deadline") || !strings.Contains(message, "meta group") {
		t.Fatalf("control: a cluster with no meta leader answered %q; want the wait to fail short of the test binary's deadline, naming the meta group's state", message)
	}
	named, err := namedEnd(message)
	if err != nil {
		t.Fatalf("control: %v", err)
	}
	if named.After(at) {
		t.Fatalf("control: the failing wait named its end %s, want one no later than the deadline it was given, %s", named.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	// Nor an end read from a fixed span shorter than the test's deadline gives: testDeadline is
	// halfway to the deadline here (little is left), so the end is no earlier than short/2 before
	// at. A fixed span F, read as the wait begins, is named at at-short+F, so this fires while
	// F is shorter than short/2; a stall of s between the line that sets at and the wait's start
	// names it s later, so a stall shrinks the spans still caught (F+s < short/2). The check can
	// miss such a mistake under load, and fails no sound bound. A span in [short/2, short) passes,
	// as it did before, so this bounds only the fixed-span mistake.
	if earliest := at.Add(-short / 2); named.Before(earliest) {
		t.Fatalf("control: the failing wait named its end %s, want one no earlier than %s, which the test's deadline gives", named.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano))
	}
}

// namedEnd is the end a wait's failure (waitEnd.gaveUp) names: the RFC3339Nano moment
// (waitEnd.String) between the last " at " and ", short of the test binary's deadline".
func namedEnd(message string) (time.Time, error) {
	before, _, found := strings.Cut(message, ", short of the test binary's deadline")
	if !found {
		return time.Time{}, fmt.Errorf("the failure %q names no end before its deadline", message)
	}
	index := strings.LastIndex(before, " at ")
	if index < 0 {
		return time.Time{}, fmt.Errorf("the failure %q names no end", message)
	}
	text := before[index+len(" at "):]
	end, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("the failure %q names an end %q that is not an RFC3339Nano time (waitEnd.String): %w", message, text, err)
	}
	return end, nil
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
