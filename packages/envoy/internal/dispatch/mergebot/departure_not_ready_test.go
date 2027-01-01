package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type departure struct {
	issue, reason, test string
	run                 int64
	told                bool
}

func departures(t *testing.T, r *stagingRig, id uuid.UUID) map[int]departure {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select l.number,l.issue_key,l.reason,l.test,l.run,
		exists(select 1 from merge_bot_tells t where t.repo=l.repo and t.number=l.number and t.head=l.head and t.staging=l.staging and t.told_at is not null)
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
	leaveOut := func(t *testing.T, r *stagingRig, reason mergebot.LeftOutReason) {
		t.Helper()
		r.group.Members = r.group.Members[1:]
		r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Head: "head-1", Reason: reason}}
		r.recordGroup(t)
	}
	for _, tc := range []struct {
		name   string
		gate   gateCase
		during func(t *testing.T, r *stagingRig)
		fact   mergebot.LeftOutReason
	}{
		{"design_gate_closed", gateCase{"closed", true, true, new(false)}, func(*testing.T, *stagingRig) {}, mergebot.LeftOutDesignGateNotOpen},
		{"draft_during_the_run", gateCase{"open", true, true, new(true)}, func(t *testing.T, r *stagingRig) {
			r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 1 })].Draft = true
			leaveOut(t, r, mergebot.LeftOutDraft)
		}, mergebot.LeftOutDraft},
		{"held_during_the_run", gateCase{"open", true, true, new(true)}, func(t *testing.T, r *stagingRig) {
			r.readiness.Evaluation.Admissions[slices.IndexFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 })].Kind = mergewindow.Held
			leaveOut(t, r, mergebot.LeftOutHeld)
		}, mergebot.LeftOutHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			linkGate(t, r, tc.gate, 1)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			finish := useBuildTesterForLanding(t, r)
			lease := r.b.WindowLease
			r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
			r.step(t)
			running := r.first(t)
			tc.during(t, r)
			finish(running, nil)
			r.step(t)
			staging := r.first(t)
			got := departures(t, r, staging.ID)
			one, left := got[1]
			if staging.ID != running.ID || staging.Verdict != mergebot.StagingPassed || !left || len(got) != 1 || one.reason != mergebot.LeftNotReady || one.issue != "GATE-1" ||
				one.run != staging.Pushes[len(staging.Pushes)-1].Run || !strings.Contains(one.test, string(tc.fact)) {
				t.Fatalf("at the run's end: staging %+v, departures %+v; want a pass with #1 alone gone not_ready for %s on GATE-1; logs=%s", staging, got, tc.fact, r.logs.String())
			}
			r.b.WindowLease = lease
			r.step(t)
			if merges := g.merges(); !slices.Equal(merges, []string{"merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) {
				t.Fatalf("merges %v, staging %+v; want the others merged and #1 not", merges, r.first(t))
			}
			r.step(t)
			if got := departures(t, r, staging.ID); len(got) != 1 || !got[1].told {
				t.Fatalf("departures = %+v; want #1 alone, told on GATE-1", got)
			}
		})
	}
}

func TestMergeBotTellsTheMemberWhoseChangeTakesItOutOfALanding(t *testing.T) {
	r, g := newLandingRig(t)
	linkGate(t, r, gateCase{"closed", true, true, new(false)}, 2)
	r.step(t)
	staging := r.first(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #3 head-3", "merge #4 head-4"}) || !landed(t, r) {
		t.Fatalf("staging = %+v merges = %v, want #2 out and the others merged", staging, got)
	}
	r.step(t)
	got := departures(t, r, staging.ID)
	two, left := got[2]
	if !left || len(got) != 1 || two.reason != mergebot.LeftNotReady || two.issue != "GATE-1" ||
		!strings.Contains(two.test, string(mergebot.LeftOutDesignGateNotOpen)) || !two.told {
		t.Fatalf("departures = %+v, want #2 alone, not_ready for design_gate_not_open, told on GATE-1", got)
	}
}
