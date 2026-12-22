//go:build unix

package testnats

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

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
