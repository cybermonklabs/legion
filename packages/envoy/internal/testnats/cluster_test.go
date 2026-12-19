//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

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
