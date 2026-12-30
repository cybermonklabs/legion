package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingDropsMembersHeldOrDraftAtTheNextStep(t *testing.T) {
	t.Parallel()
	for _, reason := range []mergebot.LeftOutReason{mergebot.LeftOutHeld, mergebot.LeftOutDraft} {
		t.Run(string(reason), func(t *testing.T) {
			r := newStagingRig(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			r.group.Members = r.group.Members[1:]
			r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: reason}}
			r.recordGroup(t)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			first := r.first(t)
			if string(first.Verdict) != "not_ready" || len(first.Cancels) != 0 {
				t.Fatalf("withdrawn readiness still authorized the old staging: %+v", first)
			}
			requireDeparturesName(t, r, map[int][]int{1: {}})
			excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, first.Members)
			if err != nil || len(excluded) != 0 {
				t.Fatalf("readiness removal invented exclusions: %+v %v", excluded, err)
			}
			r.step(t)
			all := r.all(t)
			if len(all) != 2 || len(all[1].Members) != 3 {
				t.Fatalf("remaining ready members were not rebuilt: %+v; %s", all, r.logs.String())
			}
			for _, m := range all[1].Members {
				if m.Number == 1 {
					t.Fatalf("held/draft member remained in the rebuilt staging: %+v", all[1])
				}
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
