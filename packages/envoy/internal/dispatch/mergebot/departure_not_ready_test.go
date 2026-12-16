package mergebot_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// departure is one member's row of merge_bot_staging_left, and whether the bot told its issue.
type departure struct {
	issue, reason, test string
	run                 int64
	told                bool
}

// departures reads each member's departure from staging id, by number.
func departures(t *testing.T, r *stagingRig, id uuid.UUID) map[int]departure {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select l.number,l.issue_key,l.reason,l.test,l.run,
		exists(select 1 from merge_bot_tells t where t.repo=l.repo and t.number=l.number and t.head=l.head and t.staging=l.staging)
		from merge_bot_staging_left l where l.repo=$1 and l.staging=$2`, stagingRepo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[int]departure{}
	for rows.Next() {
		var number int
		var d departure
		if err := rows.Scan(&number, &d.issue, &d.reason, &d.test, &d.run, &d.told); err != nil {
			t.Fatal(err)
		}
		got[number] = d
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// R8: a member that is not ready when its staging's run ends leaves the group through not_ready,
// and the bot writes on its issue the reason, the run and the fact that held it. The members that
// stayed ready leave nothing: the bot rebuilds the group with them.
func TestMergeBotTellsAMemberThatLeavesNotReadyAtItsStagingsEnd(t *testing.T) {
	r := gatedLandingRig(t, gateCase{"closed", true, true, new(false)}, 1)
	r.step(t)
	staging := r.first(t)
	if staging.Verdict != mergebot.StagingNotReady || len(staging.Pushes) == 0 {
		t.Fatalf("staging = %+v, want it ended not_ready after its run", staging)
	}
	r.step(t)
	got := departures(t, r, staging.ID)
	one, left := got[1]
	if !left || len(got) != 1 || one.reason != mergebot.LeftNotReady || one.issue != "GATE-1" ||
		one.run != staging.Pushes[len(staging.Pushes)-1].Run || one.run == 0 || !strings.Contains(one.test, string(mergebot.LeftOutDesignGateNotOpen)) || !one.told {
		t.Fatalf("departures = %+v, want #1 alone, not_ready at its run for design_gate_not_open, told on GATE-1", got)
	}
}

// R8: a landing that ends because one member is no longer ready, or changed, names that member's
// departure on its issue; the other members return to the next group untold.
func TestMergeBotTellsTheMemberWhoseChangeEndsALanding(t *testing.T) {
	r, read, writes := newLandingRig(t)
	linkGate(t, r, gateCase{"closed", true, true, new(false)}, 2)
	r.step(t)
	staging := r.first(t)
	if staging.Verdict != mergebot.StagingNotReady || len(read.queue) != 0 || len(writes.sends) != 0 {
		t.Fatalf("staging = %+v queue = %+v sends = %v, want the landing ended before any entry", staging, read.queue, writes.sends)
	}
	r.step(t)
	got := departures(t, r, staging.ID)
	two, left := got[2]
	if !left || len(got) != 1 || two.reason != mergebot.LeftNotReady || two.issue != "GATE-1" ||
		!strings.Contains(two.test, string(mergebot.LeftOutDesignGateNotOpen)) || !two.told {
		t.Fatalf("departures = %+v, want #2 alone, not_ready for design_gate_not_open, told on GATE-1", got)
	}
}
