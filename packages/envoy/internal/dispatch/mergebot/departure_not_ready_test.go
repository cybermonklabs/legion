package mergebot_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type departure struct {
	issue, reason, test string
	run                 int64
	told                bool
}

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

// requireDepartureComment also requires a tell receipt when want is empty.
func requireDepartureComment(t *testing.T, r *stagingRig, id uuid.UUID, number int, head, want string) {
	t.Helper()
	var recipient string
	if err := r.p.QueryRow(t.Context(), `select coalesce(c.issue_key,'') from merge_bot_tells t
		left join comments c on c.id::text=t.comment_id
		where t.repo=$1 and t.staging=$2 and t.number=$3 and t.head=$4`,
		stagingRepo, id, number, head).Scan(&recipient); err != nil {
		t.Fatal(err)
	}
	if recipient != want {
		t.Fatalf("comment recipient = %q; want %q", recipient, want)
	}
}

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

func TestMergeBotTellsTheMemberWhoseChangeEndsALanding(t *testing.T) {
	r, g := newLandingRig(t)
	linkGate(t, r, gateCase{"closed", true, true, new(false)}, 2)
	r.step(t)
	staging := r.first(t)
	if staging.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 {
		t.Fatalf("staging = %+v merges = %v, want the landing ended before any merge", staging, g.merges())
	}
	r.step(t)
	got := departures(t, r, staging.ID)
	two, left := got[2]
	if !left || len(got) != 1 || two.reason != mergebot.LeftNotReady || two.issue != "GATE-1" ||
		!strings.Contains(two.test, string(mergebot.LeftOutDesignGateNotOpen)) || !two.told {
		t.Fatalf("departures = %+v, want #2 alone, not_ready for design_gate_not_open, told on GATE-1", got)
	}
}
