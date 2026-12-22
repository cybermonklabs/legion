//go:build unix

package testnats

import (
	"errors"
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
