package mergebot_test

import (
	"fmt"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"testing"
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
	r.recordGroup(t)
	r.step(t)
	if r.first(t).Verdict != mergebot.StagingNotReady {
		t.Fatal(r.first(t))
	}
	r.group.Members = []mergebot.Member{{Number: 1, Head: "head-1"}}
	r.group.LeftOut = nil
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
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
	if ok, err := r.s.StartStaging(t.Context(), other); err != nil || !ok {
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

func TestStagingThreeCancelHoldDoesNotResetWithAnotherGroup(t *testing.T) {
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
	if all := r.all(t); len(all) != 3 || all[2].Verdict != mergebot.StagingPassed {
		t.Fatalf("main move did not release the cancelled group: %+v", all)
	}
}
func TestStagingThirdHeldEndingRequiresANewHead(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for n := range 3 {
		r.group.BaseSHA = fmt.Sprintf("base-%d", n)
		r.recordGroup(t)
		for range 3 {
			r.step(t)
		}
	}
	r.group.BaseSHA = "base-after-third"
	r.recordGroup(t)
	for range 3 {
		r.step(t)
	}
	if len(r.all(t)) != 3 {
		t.Fatal("a new base reset three held endings of the same heads")
	}
	r.group.Members[0].Head = "new-head"
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 4 || all[3].Verdict != mergebot.StagingPassed {
		t.Fatalf("new head did not release the unit: %+v", all)
	}
}
func TestStagingMultiUnitCancelHoldDoesNotApplyToALargerCandidate(t *testing.T) {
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
	r.group.Members = append(r.group.Members, mergebot.Member{Number: 3, Head: "head-3"})
	r.recordGroup(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if all := r.all(t); len(all) != 2 || len(all[1].Members) != 3 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("whole-group hold incorrectly became a prefix hold: %+v", all)
	}
}
