//go:build natslive

package fanouttest

import (
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestAMessageWaitsForASlowedServerOfEachMajority(t *testing.T) {
	t.Parallel()
	if !holdsHere(t) {
		t.Skip(noHold)
	}
	ctx := testnats.Context(t)
	server := cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: "../../..", Target: "github.com/nats-io/nats-server/v2"})
	rig, err := OpenRig(ctx, RigConfig{Server: server, Dir: t.TempDir(), Held: []string{"n1", "n3"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rig.Stop() })
	if err := rig.Start(ctx); err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, rig.URL())
	js, err := conn.JetStream(nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "SLOWED", Subjects: []string{"slowed"}, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	if err := moveLeader(ctx, conn, "SLOWED", "n2"); err != nil {
		t.Fatal(err)
	}
	stored := func() []time.Duration {
		var took []time.Duration
		for range 15 {
			began := time.Now()
			if _, err := js.Publish("slowed", []byte("text")); err != nil {
				t.Fatal(err)
			}
			took = append(took, time.Since(began))
		}
		slices.Sort(took)
		return took
	}
	const by = 150 * time.Millisecond
	before := stored()
	if err := rig.Slow(ctx, by); err != nil {
		t.Fatal(err)
	}
	slowed := stored()
	if err := rig.Slow(ctx, 0); err != nil {
		t.Fatal(err)
	}
	after := stored()
	t.Logf("a message of three copies was stored after a median of %s, %s with two of its servers slowed by %s, and %s after that", before[7], slowed[7], by, after[7])
	if before[7] >= by || slowed[0] < by || after[7] >= by {
		t.Errorf("messages were stored after %s, then %s, then %s; want each of the second alone to take at least %s, since the leader needs one of the two slowed servers", before, slowed, after, by)
	}
}
