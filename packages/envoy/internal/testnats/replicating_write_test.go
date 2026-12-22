//go:build odatrace && unix

package testnats

import (
	"context"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// A hold fails by name when the lead of its stream changed while its write was held and that
// change matters to the test: its leader's member stopped, so the held write draws no answer or
// another member leads. A hold released before anything changed records nothing: it freezes no
// route, so no follower misses the leader's heartbeats and campaigns.
func TestForcedOrderAHoldWhoseLeadChangedWhileItsWriteWasHeldFailsByName(t *testing.T) {
	// Not parallel: each row installs the server's forced-order hook (Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once, and holds the held
	// write's store on each member at its StreamApply point.
	const named = "the lead of stream KV_held changed while the write of $KV.held.k was held"
	for _, row := range []struct {
		name string
		// meanwhile runs between the hold and its release.
		meanwhile func(t *testing.T, cluster *Cluster)
		// check judges what the release recorded.
		check func(t *testing.T, errs []string)
	}{
		{"released at once", nil, func(t *testing.T, errs []string) {
			if len(errs) != 0 {
				t.Fatalf("the release recorded %q, want nothing", errs)
			}
		}},
		{"released after its leader's member stopped", func(t *testing.T, cluster *Cluster) {
			cluster.Servers[0].Stop(t)
		}, func(t *testing.T, errs []string) {
			if len(errs) != 1 || !strings.Contains(errs[0], named) {
				t.Fatalf("the release recorded %q, want the lead change named", errs)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := StartClusterOnMemoryFilesystem(t, 3)
			hooks := Hook(t)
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

			recorder := &errorRecorder{TB: t}
			release := cluster.HoldReplicatingWrite(recorder, hooks, "KV_held", "$KV.held.k")
			if row.meanwhile != nil {
				row.meanwhile(t, cluster)
			}
			release()
			row.check(t, recorder.recorded())
		})
	}
}
