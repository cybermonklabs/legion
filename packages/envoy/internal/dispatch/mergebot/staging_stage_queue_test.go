package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestStagingQueueMovementPreservesStageVerdictsOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, movement string
		gone                 bool
	}{
		{"stage_control", mergebot.ModeStage, "none", false},
		{"stage_queued", mergebot.ModeStage, "queued", false},
		{"stage_merged", mergebot.ModeStage, "merged", false},
		{"land_queued", mergebot.ModeLand, "queued", true},
		{"land_missing", mergebot.ModeLand, "merged", true},
		{"stage_stale_queue_head", mergebot.ModeStage, "stale_queue", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = tc.mode
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if tc.movement != "none" {
				r.readiness.Evaluation.Admissions = slices.DeleteFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 })
				if tc.movement == "merged" {
					r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[1:]
				} else {
					pr := &r.readiness.Snapshot.PullRequests[0]
					pr.Queued, pr.QueueHead = true, pr.Head
					if tc.movement == "stale_queue" {
						pr.QueueHead = "older-head"
					}
				}
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if left := departures(t, r, st.ID); st.Verdict != mergebot.StagingPassed || len(st.Pushes) != 1 || tc.gone != (len(left) == 1 && left[1].reason == mergebot.LeftNotReady) || len(left) > 1 {
				t.Fatalf("queue movement %s in %s gave %+v, departures %+v; want a pass, with #1 gone not_ready %t", tc.movement, tc.mode, st, left, tc.gone)
			}
		})
	}
}

func TestStagingQueuedSiblingKeepsRedAttributionInStageMode(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{false, true} {
		name := "control"
		if queued {
			name = "third_member_queued"
		}
		t.Run(name, func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if queued {
				pr := &r.readiness.Snapshot.PullRequests[2]
				pr.Queued, pr.QueueHead = true, pr.Head
				r.readiness.Evaluation.Admissions = slices.DeleteFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 3 })
			}
			r.g.jobs[100] = redStagingJobs()
			r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
			r.step(t)
			st := r.first(t)
			left := recoveryLeft(t, r)
			causes, err := r.s.RunCausesBetween(t.Context(), stagingRepo, st.StartedAt, st.EndedAt)
			if err != nil {
				t.Fatal(err)
			}
			if st.Verdict != mergebot.StagingLeaves || len(causes) != 1 || len(left) != 1 || left[0].Number != 2 || left[0].Run != 100 || left[0].Reason != mergebot.LeftOwnFailure {
				t.Fatalf("queued sibling erased red evidence: verdict=%s causes=%+v departures=%+v", st.Verdict, causes, left)
			}
		})
	}
}
