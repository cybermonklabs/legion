//go:build testhooks

package legion

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An intake whose hold's generation moved while it kept the hold, as an advance that timed out and
// landed after its retry bound leaves it, stops delivering, binds again under a generation of its
// own, and applies the messages that called for the refused read.
func TestAnIntakeWhoseGenerationMovedUnderItsHoldBindsAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.durableOptions = []delivery.IntakeOption{delivery.WithShortTestHolds(true)}
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	generation := func() int64 {
		t.Helper()
		var at int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select generation from duty_lease_generations
			where name = 'delivery-intake-legion-state-events'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	underTheIntakesHold(t, rig.database.Pool)
	past := generation()
	daemon.serves(daemonState("INFRA", 15, planning("INFRA")))
	rig.publish("INFRA", change(15, "INFRA-1", moved("phase", "testing")))
	testwait.Eventually(t, "the intake to bind again and make the read the gap calls for", func() bool {
		last := cursorOf(t, rig.database, "INFRA").lastSeq
		return last != nil && *last == 15
	})
	if at := generation(); at <= past {
		t.Fatalf("the read was recorded at generation %d, want one the intake took after %d, which its first subscription was behind", at, past)
	}
}
