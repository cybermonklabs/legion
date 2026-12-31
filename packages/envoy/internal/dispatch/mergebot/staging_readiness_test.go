package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// notReadyInWindow makes the window's read show member number as held or a draft at its head.
func notReadyInWindow(r *stagingRig, number int, reason mergebot.LeftOutReason) {
	if reason == mergebot.LeftOutDraft {
		r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == number })].Draft = true
		return
	}
	r.readiness.Evaluation.Admissions[slices.IndexFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == number })].Kind = mergewindow.Held
}

func TestStagingDropsMembersHeldOrDraftAtTheNextStep(t *testing.T) {
	t.Parallel()
	for _, reason := range []mergebot.LeftOutReason{mergebot.LeftOutHeld, mergebot.LeftOutDraft} {
		t.Run(string(reason), func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			notReadyInWindow(r, 1, reason)
			r.group.Members = r.group.Members[1:]
			r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: reason}}
			r.recordGroup(t)
			r.step(t)
			if running := r.first(t); running.Verdict != "" || !running.EndedAt.IsZero() {
				t.Fatalf("withdrawn readiness ended the run before its end: %+v", running)
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			first := r.first(t)
			left := departures(t, r, first.ID)
			if first.Verdict != mergebot.StagingPassed || len(first.Cancels) != 0 || len(left) != 1 || left[1].reason != mergebot.LeftNotReady || left[1].test != string(reason) {
				t.Fatalf("staging %+v, departures %+v; want a pass of the others with #1 alone gone not_ready for %s", first, left, reason)
			}
			excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, first.Members)
			if err != nil || len(excluded) != 0 {
				t.Fatalf("readiness removal invented exclusions: %+v %v", excluded, err)
			}
		})
	}
}

func TestStagingAllHeldMembersNeverReceiveAPass(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = nil
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutHeld}, {Number: 2, Reason: mergebot.LeftOutDraft}, {Number: 3, Reason: mergebot.LeftOutHeld}, {Number: 4, Reason: mergebot.LeftOutDraft}}
	for _, l := range r.group.LeftOut {
		notReadyInWindow(r, l.Number, l.Reason)
	}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if got := string(r.first(t).Verdict); got != "not_ready" {
		t.Fatalf("all held/draft members received %s", got)
	}
}

func TestStagingReadinessRemovalDoesNotPreemptForRankOrNewHeads(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = []mergebot.Member{{Number: 9, Head: "higher-ranked"}, {Number: 1, Head: "head-1-new"}}
	r.group.LeftOut = []mergebot.LeftOut{{Number: 2, Reason: mergebot.LeftOutBeyondSize}}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(s.Members) != 4 || s.Members[0].Head != "head-1" {
		t.Fatalf("rank or a moved head interrupted the original staging: %+v", s)
	}
}
