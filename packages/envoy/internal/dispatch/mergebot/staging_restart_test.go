package mergebot_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingBuildChangedMayRestartAtTheSameContents(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.builder.changed = true
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingBuildChanged {
		t.Fatal(r.first(t))
	}
	r.builder.changed = false
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("build change permanently suppressed the ready group: %+v", all)
	}
}
func TestStagingSingletonDraftThenReadyMayRestartAtTheSameHeadAndBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:1]
	r.recordGroup(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.group.Members = nil
	r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Reason: mergebot.LeftOutDraft}}
	notReadyInWindow(r, 1, mergebot.LeftOutDraft)
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatal(r.first(t))
	}
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}}
	r.group.LeftOut = nil
	r.readiness.Snapshot.PullRequests[0].Draft = false
	r.recordGroup(t)
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("ready-again head was suppressed by not_ready: %+v", all)
	}
}
func TestStagingDedupLooksPastNonAuthoritativeEndings(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.step(t)
	other := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: []mergebot.Member{{Number: 9, Head: "head-9"}}}
	if ok, err := r.s.StartStaging(t.Context(), other, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, other.ID, 0, 0, mergebot.StagingNotReady, nil, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.step(t)
	if all := r.all(t); len(all) != 2 {
		t.Fatalf("a later not_ready row hid the previous tested contents: %+v", all)
	}
}

func TestStagingCancelCooldownDoesNotResetWithAnotherGroupOrBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for range 3 {
		r.step(t)
	}
	if s := r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 {
		t.Fatal(s)
	}
	for range 4 {
		r.step(t)
	}
	if len(r.all(t)) != 1 {
		t.Fatal("the same group started another cancellation sequence at the same base")
	}
	original := r.group.Members
	r.group.Members = []mergebot.Member{{Number: 9, Head: "head-9"}}
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("cancelled group blocked different ready work: %+v", all)
	}
	r.group.Members = original
	r.recordGroup(t)
	r.step(t)
	if len(r.all(t)) != 2 {
		t.Fatal("another group reset the held group's cancellation bound")
	}
	r.group.BaseSHA = "new-main"
	r.recordGroup(t)
	r.step(t)
	if stagingCount(t, r) != 2 {
		t.Fatal("a main move bypassed the cancellation cooldown")
	}
	ageStagingEndings(t, r, 31*time.Minute)
	r.step(t)
	if stagingCount(t, r) != 3 || stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("expired cancellation cooldown did not permit ready work")
	}
}
func TestStagingConsecutiveCancelledGroupsUseCooldownWithoutNewHeads(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun([]mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}})
	for n, delay := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour} {
		for range 3 {
			r.step(t)
		}
		if stagingForTimeout(t, r).Verdict != mergebot.StagingCancelledThrice {
			t.Fatal("cancel control did not end")
		}
		ageStagingEndings(t, r, delay-time.Minute)
		r.step(t)
		if stagingCount(t, r) != n+1 {
			t.Fatal("consecutive cancel cooldown did not double")
		}
		ageStagingEndings(t, r, 2*time.Minute)
		r.step(t)
		if stagingCount(t, r) != n+2 {
			t.Fatal("consecutive cancel cooldown did not expire")
		}
	}
	r.g.everyRun(greenStagingJobs())
	r.step(t)
	if stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("healthy work remained held after repeated cancels")
	}
}
func TestStagingMultiUnitCancelHoldsItsMembersInsideALargerCandidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		added []mergebot.Member
		alone []int
	}{
		{"other_units_stage_without_them", []mergebot.Member{{Number: 3, Head: "head-3"}}, []int{3}},
		{"a_layer_on_a_waiting_member_waits_too", []mergebot.Member{{Number: 3, Head: "head-3", Lower: 2}, {Number: 4, Head: "head-4"}}, []int{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:2]
			r.recordGroup(t)
			for _, run := range []int64{100, 200, 300} {
				r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
			}
			for range 3 {
				r.step(t)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingCancelledThrice || len(s.Members) != 2 {
				t.Fatalf("control: the two-unit group did not end after its third cancel: %+v", s)
			}
			r.group.Members = append(r.group.Members, tc.added...)
			r.recordGroup(t)
			ageStagingEndings(t, r, 29*time.Minute)
			r.step(t)
			if all := r.all(t); len(all) != 2 || !slices.Equal(stagedNumbers(all[1]), tc.alone) || all[1].Verdict != mergebot.StagingPassed {
				t.Fatalf("29 minutes after the third cancel the larger group staged %+v; want %v alone while #1 and #2 wait", all, tc.alone)
			}
			ageStagingEndings(t, r, 2*time.Minute)
			r.step(t)
			if all := r.all(t); len(all) != 3 || !slices.Contains(stagedNumbers(all[2]), 1) || !slices.Contains(stagedNumbers(all[2]), 2) || all[2].Verdict != mergebot.StagingPassed {
				t.Fatalf("31 minutes after the third cancel #1 and #2 did not stage again: %+v", all)
			}
		})
	}
}
func TestStagingALayerThatWaitsLongerThanItsLowerLayerGivesItsOwnDeadline(t *testing.T) {
	t.Parallel()
	soon, later := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	lower, upper := mergebot.Member{Number: 2, Head: "head-2"}, mergebot.Member{Number: 3, Head: "head-3", Lower: 2}
	group := mergebot.Group{Repo: stagingRepo, BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, lower, upper}}
	holds := []mergebot.StagingMemberHold{
		{Members: []mergebot.Member{lower}, Cooldown: mergebot.StagingCooldown{Until: soon, Active: true}, OneMember: true},
		{Members: []mergebot.Member{upper}, Cooldown: mergebot.StagingCooldown{Until: later, Active: true}, OneMember: true},
	}
	selected := mergebot.SelectStagingCandidates(group.Members, group, nil, holds)
	causes := map[int]string{}
	for _, d := range selected.Drops {
		causes[d.Member.Number] = d.Cause
	}
	want := map[int]string{2: "held: cooling down until " + soon.Format(time.RFC3339), 3: "held: cooling down until " + later.Format(time.RFC3339)}
	if !slices.Equal(stagingNumbers(selected.Members), []int{1}) || !maps.Equal(causes, want) {
		t.Fatalf("selection kept %v and dropped %v; want #1 alone, and each waiting layer with its own deadline %v", stagingNumbers(selected.Members), causes, want)
	}
}
func TestStagingALayerOnALowerLayerThatWaitsLongerGivesTheLaterDeadline(t *testing.T) {
	t.Parallel()
	soon, later := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	lower, upper := mergebot.Member{Number: 2, Head: "head-2"}, mergebot.Member{Number: 3, Head: "head-3", Lower: 2}
	group := mergebot.Group{Repo: stagingRepo, BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}, lower, upper}}
	holds := []mergebot.StagingMemberHold{
		{Members: []mergebot.Member{lower}, Cooldown: mergebot.StagingCooldown{Until: later, Active: true}, OneMember: true},
		{Members: []mergebot.Member{upper}, Cooldown: mergebot.StagingCooldown{Until: soon, Active: true}, OneMember: true},
	}
	selected := mergebot.SelectStagingCandidates(group.Members, group, nil, holds)
	causes := map[int]string{}
	for _, d := range selected.Drops {
		causes[d.Member.Number] = d.Cause
	}
	held := "held: cooling down until " + later.Format(time.RFC3339)
	if want := map[int]string{2: held, 3: held}; !slices.Equal(stagingNumbers(selected.Members), []int{1}) || !maps.Equal(causes, want) {
		t.Fatalf("selection kept %v and dropped %v; want #1 alone, and #3 with its lower layer's later deadline %v", stagingNumbers(selected.Members), causes, want)
	}
}
