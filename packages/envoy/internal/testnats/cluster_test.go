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
	info = AwaitStreamCopies(t, js, "THREE", 3)
	if info.State.Msgs != 2 || info.State.LastSeq != 2 {
		t.Fatalf("stream state = %+v, want both messages", info.State)
	}
}

func connectCluster(t *testing.T, cluster *Cluster) *natsgo.Conn {
	t.Helper()
	Connect(t, cluster.URL()).Close()
	return dialCluster(t, cluster, "a connection to the cluster", func(*natsgo.Conn) bool { return true },
		natsgo.MaxReconnects(-1), natsgo.ReconnectWait(reconnectWait))
}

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

const reconnectWait = 100 * time.Millisecond
