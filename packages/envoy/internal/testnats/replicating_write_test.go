//go:build unix

package testnats

import (
	"context"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// A hold whose routes stay frozen until a follower campaigns fails by name when it is released,
// since the race it set up is no longer the one a test reads; a hold released before any follower
// campaigns records nothing.
func TestAHoldWhoseLeadChangedWhileItsRoutesWereFrozenFailsByName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		campaign bool
	}{
		{"released at once", false},
		{"released once a follower campaigned", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster := StartCluster(t, 3)
			conn := Connect(t, cluster.Servers[0].URL())
			t.Cleanup(conn.Close)
			cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: "held", Replicas: 3, Storage: natsgo.FileStorage})
			cluster.MoveStreamLeader(t, "KV_held", 0)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if err := AwaitWrite(t, "the put of the held key", func(ctx context.Context) error {
				_, err := js.Publish("$KV.held.k", []byte("v"), natsgo.Context(ctx))
				return err
			}); err != nil {
				t.Fatalf("put the held key: %v", err)
			}
			info := AwaitSettledStream(t, cluster.JetStream(t), "KV_held")
			group := info.Cluster.RaftGroup
			led := cluster.raftGroup(cluster.Member(info.Cluster.Leader), group)
			if led == nil {
				t.Fatalf("the leader %s lists no Raft group %s", info.Cluster.Leader, group)
			}

			recorder := &errorRecorder{TB: t}
			release := cluster.HoldReplicatingWrite(recorder, "KV_held", "$KV.held.k")
			if row.campaign {
				until(t, boundOf(t), "a follower of the frozen stream to campaign past term "+strconv.FormatUint(led.Term, 10), func() (string, bool) {
					change := cluster.leaderChange(group, led.Term)
					return change, change != ""
				})
			}
			release()

			recorder.mu.Lock()
			errs := recorder.errors
			recorder.mu.Unlock()
			named := len(errs) == 1 && strings.Contains(errs[0], "the lead of stream KV_held changed while the hold of $KV.held.k froze the cluster's routes")
			if row.campaign && !named || !row.campaign && len(errs) != 0 {
				t.Fatalf("the release recorded %q, want the lead change named: %t", errs, row.campaign)
			}
		})
	}
}
