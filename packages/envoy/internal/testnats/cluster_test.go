//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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

// The cluster is not ready while a member has made no reply wildcard, nor while another member's
// routes do not hold one it made, and is ready once AwaitReady has run: replyRoutesReady reads the
// members' own subscriptions and their routes', so a request through any member can be answered
// by any other. The routes are frozen while the first request through member n1 makes its
// wildcard, so the other members cannot have heard it.
func TestTheClusterIsNotReadyUntilEveryMembersReplyWildcardIsRouted(t *testing.T) {
	t.Parallel()
	cluster := noFileStoreLimit.startCluster(t, "", 3, "")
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

// A message of a three-copy stream counts as expired only once its leader holds it no more and
// every member's own store holds the same messages through it: a kept message is not expired, and
// neither is a sequence the stream never stored; a message whose TTL ran out between two kept
// ones is, and then each member's store holds the two kept ones alone.
func TestAMessageExpiresOnceEveryMembersStoreHoldsTheSameMessages(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	conn := connectCluster(t, cluster)
	legacy, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	js, err := jetstream.New(conn, RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const stream = "EXPIRING"
	cluster.CreateStream(t, natsgo.StreamConfig{Name: stream, Subjects: []string{"expiring.>"}, Replicas: 3, Storage: natsgo.FileStorage, AllowMsgTTL: true})
	AwaitStreamLeader(t, legacy, stream, "")
	cluster.AwaitStream(t, stream, "expiring.kept")
	publish := func(subject string, opts ...natsgo.PubOpt) uint64 {
		t.Helper()
		ack, err := legacy.Publish(subject, []byte(subject), opts...)
		if err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	kept := publish("expiring.kept")
	expiring := publish("expiring.ttl", natsgo.MsgTTL(time.Second))
	last := publish("expiring.kept")
	ctx := Context(t)
	account := natsserver.DEFAULT_GLOBAL_ACCOUNT

	if err := cluster.MessageExpired(ctx, js, account, stream, kept); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("the leader of %s holds sequence %d", stream, kept)) {
		t.Errorf("MessageExpired of the kept message = %v, want its leader to hold it", err)
	}
	until(t, boundOf(t), "the message with a TTL to expire on every member", func() (error, bool) {
		err := cluster.MessageExpired(ctx, js, account, stream, expiring)
		return err, err == nil
	})
	for i, server := range cluster.Servers {
		state, hosted, err := storedState(server.natsServer(), account, stream)
		if err != nil || !hosted || state.Msgs != 2 || state.FirstSeq != kept || state.LastSeq != last {
			t.Errorf("member %s's store = %+v (hosted %t, %v), want the kept %d and %d alone", cluster.Name(i), state, hosted, err, kept, last)
		}
	}
	if err := cluster.MessageExpired(ctx, js, account, stream, last+1); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("end before sequence %d", last+1)) {
		t.Errorf("MessageExpired of a sequence never stored = %v, want the stores to end before it", err)
	}
}

// Members' stores of one stream hold the same messages through a sequence only when each holds
// as many from the same first sequence to the same last one, at or above it.
func TestStoresHoldTheSameMessagesOnlyWithTheSameCountAndSequences(t *testing.T) {
	t.Parallel()
	store := func(member string, msgs, first, last uint64) memberStore {
		return memberStore{member: member, state: natsserver.StreamState{Msgs: msgs, FirstSeq: first, LastSeq: last}}
	}
	for _, row := range []struct {
		name   string
		stores []memberStore
		seq    uint64
		want   string
	}{
		{"alike", []memberStore{store("n1", 2, 1, 3), store("n2", 2, 1, 3), store("n3", 2, 1, 3)}, 2, ""},
		{"a member that has not expired a message yet", []memberStore{store("n1", 2, 1, 3), store("n2", 3, 1, 3), store("n3", 2, 1, 3)}, 2,
			"the members' stores differ: n1 holds 2 of 1-3; n2 holds 3 of 1-3; n3 holds 2 of 1-3"},
		{"a member that has not stored the last message yet", []memberStore{store("n1", 2, 1, 3), store("n2", 2, 1, 3), store("n3", 1, 1, 2)}, 2,
			"the members' stores differ: n1 holds 2 of 1-3; n2 holds 2 of 1-3; n3 holds 1 of 1-2"},
		{"a sequence past every store's last", []memberStore{store("n1", 2, 1, 3), store("n2", 2, 1, 3)}, 4,
			"the members' stores end before sequence 4: n1 holds 2 of 1-3; n2 holds 2 of 1-3"},
		{"no member hosts the stream", nil, 2, "no running member hosts the stream"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := ""
			if err := heldAlike(row.stores, row.seq); err != nil {
				got = err.Error()
			}
			if got != row.want {
				t.Errorf("heldAlike = %q, want %q", got, row.want)
			}
		})
	}
}

// reconnectWait is nats.go's own wait between a client's reconnect attempts, shortened from its
// two seconds so a test that waits for a client to move to another member is not held by it; no
// verdict here rests on an attempt not being made within it.
const reconnectWait = 100 * time.Millisecond
