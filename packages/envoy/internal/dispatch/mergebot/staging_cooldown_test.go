package mergebot_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func stagingCount(t *testing.T, r *stagingRig) int {
	t.Helper()
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func ageStagingEndings(t *testing.T, r *stagingRig, age time.Duration) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-$1::bigint*interval '1 microsecond' where ended_at is not null`, age.Microseconds()); err != nil {
		t.Fatal(err)
	}
}
func endUnbuiltStagingAsStalled(t *testing.T, r *stagingRig) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where ended_at is null`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if got := stagingForTimeout(t, r).Verdict; got != mergebot.StagingStalled {
		t.Fatalf("stall control ended %s", got)
	}
}

func TestStagingHealthyWorkerRestagesAfterCooldownWithoutANewBaseOrHead(t *testing.T) {
	t.Parallel()
	for _, oneUnit := range []bool{true, false} {
		t.Run(map[bool]string{true: "one_unit", false: "whole_group"}[oneUnit], func(t *testing.T) {
			r := newStagingRig(t)
			if oneUnit {
				r.group.Members = []mergebot.Member{r.group.Members[1]}
				r.recordGroup(t)
			}
			r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("worker 503")}
			r.step(t)
			endUnbuiltStagingAsStalled(t, r)
			r.b.Builder = r.builder
			ageStagingEndings(t, r, 29*time.Minute)
			for range 3 {
				r.step(t)
			}
			if stagingCount(t, r) != 1 {
				t.Fatal("infrastructure cooldown expired before 30 minutes")
			}
			ageStagingEndings(t, r, 2*time.Minute)
			r.step(t)
			if stagingCount(t, r) != 2 || stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
				t.Fatal("a healthy worker was still held after cooldown at unchanged heads/base")
			}
		})
	}
}
func TestStagingConsecutiveInfrastructureCooldownsDoubleAndCap(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = []mergebot.Member{r.group.Members[1]}
	r.recordGroup(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("worker 503")}
	r.step(t)
	for n, delay := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 4 * time.Hour} {
		endUnbuiltStagingAsStalled(t, r)
		ageStagingEndings(t, r, delay-time.Minute)
		r.step(t)
		if got := stagingCount(t, r); got != n+1 {
			t.Fatalf("cooldown %d restarted early: %d stagings", n+1, got)
		}
		ageStagingEndings(t, r, 2*time.Minute)
		if n == 4 {
			r.b.Builder = r.builder
		}
		r.step(t)
		if got := stagingCount(t, r); got != n+2 {
			t.Fatalf("cooldown %d required a new head instead of expiring: %d stagings", n+1, got)
		}
	}
	if stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("three or more infrastructure endings permanently held healthy work")
	}
}
func TestStagingThreeCancelsUseCooldownAtTheSameBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for range 3 {
		r.step(t)
	}
	if s := stagingForTimeout(t, r); s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) != 3 {
		t.Fatalf("cancel control did not reach its bound: %+v", s)
	}
	r.g.jobs[100] = greenStagingJobs()
	ageStagingEndings(t, r, 29*time.Minute)
	for range 3 {
		r.step(t)
	}
	if len(r.builder.sent) != 3 || stagingCount(t, r) != 1 {
		t.Fatal("a fourth CI run bypassed the cancel cooldown")
	}
	ageStagingEndings(t, r, 2*time.Minute)
	r.step(t)
	if len(r.builder.sent) != 4 || stagingCount(t, r) != 2 || stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("three external cancels permanently held the same healthy group")
	}
}
func TestStagingAMembersSecondInfrastructureEndingWaitsAnHourInAnotherGroup(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = r.group.Members[:2]
	r.recordGroup(t)
	for _, run := range []int64{100, 200, 300, 400, 500, 600} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for range 3 {
		r.step(t)
	}
	ageStagingEndings(t, r, 31*time.Minute)
	r.group.Members = []mergebot.Member{r.group.Members[0], {Number: 3, Head: "head-3"}}
	r.recordGroup(t)
	for range 3 {
		r.step(t)
	}
	if all := r.all(t); len(all) != 2 || !slices.Equal(stagedNumbers(all[0]), []int{1, 2}) || !slices.Equal(stagedNumbers(all[1]), []int{1, 3}) || all[1].Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("control: #1 did not end after three cancels in two groups: %+v", all)
	}
	ageStagingEndings(t, r, 31*time.Minute)
	r.step(t)
	if all := r.all(t); len(all) != 3 || !slices.Equal(stagedNumbers(all[2]), []int{3}) || all[2].Verdict != mergebot.StagingPassed {
		t.Fatalf("31 minutes after #1's second such ending the group staged %+v; want #3 alone while #1 waits an hour", all)
	}
	ageStagingEndings(t, r, 30*time.Minute)
	r.step(t)
	if all := r.all(t); len(all) != 4 || !slices.Contains(stagedNumbers(all[3]), 1) || all[3].Verdict != mergebot.StagingPassed {
		t.Fatalf("an hour after its second such ending #1 did not stage again: %+v", all)
	}
}

// deliverStagingPass gives the bot the window's judged pass as OnEvaluation does, with the window's
// decision at the pass's judgement, so the bot's next step records its group and may stage it.
func deliverStagingPass(t *testing.T, r *stagingRig) {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r.readiness.Evaluation.InputFingerprint = "staging-fixture-input"
	r.readiness.Evaluation.Judgement = storetest.Judgement(t, r.p, now)
	r.readiness.Evaluation.PassAt = now
	r.recordWindowDecision(t, stagingRepo, r.readiness.Evaluation.InputFingerprint, now, r.readiness.Evaluation.Judgement)
	r.b.OnEvaluation(t.Context(), stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
}

// Under size 2 with four ready pull requests, #1 and #2 end after three cancels. Their wait takes
// no place: at its next step, with no pass of the window, the bot builds its group again without
// them, so #3 and #4 are staged while #1 and #2 wait, and builds it with them once the wait ends.
func TestStagingMembersThatWaitTakeNoPlaceInTheGroupUntilTheWaitEnds(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
	r.b.Intervals.Staging = time.Microsecond
	for _, run := range []int64{100, 200, 300} {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	deliverStagingPass(t, r)
	for range 6 {
		if all := r.all(t); len(all) == 1 && !all[0].EndedAt.IsZero() {
			break
		}
		r.b.Step(t.Context())
	}
	all := r.all(t)
	if len(all) != 1 || !slices.Equal(stagedNumbers(all[0]), []int{1, 2}) || all[0].Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("control: the stagings = %+v; want one of #1 and #2 under size 2, ended after three cancels; logs=%s", all, r.logs.String())
	}
	waiting := func(g mergebot.Group) []int {
		var numbers []int
		for _, l := range g.LeftOut {
			if l.Reason == mergebot.LeftOutReason("cooling_down") {
				numbers = append(numbers, l.Number)
			}
		}
		return numbers
	}
	for range 3 {
		r.b.Step(t.Context())
	}
	g, _, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(botMembers(g), []int{3, 4}) || !slices.Equal(waiting(g), []int{1, 2}) {
		t.Errorf("while #1 and #2 wait, the group holds %v and leaves out\n%s\nwant #3 and #4, with #1 and #2 left out as cooling_down", botMembers(g), leftOutText(g.LeftOut))
	}
	if all := r.all(t); !slices.ContainsFunc(all, func(s mergebot.Staging) bool { return slices.Equal(stagedNumbers(s), []int{3, 4}) }) {
		t.Fatalf("no staging took #3 and #4 while #1 and #2 wait: %+v", all)
	}
	ageStagingEndings(t, r, 31*time.Minute)
	for range 3 {
		r.b.Step(t.Context())
	}
	if g, _, err = r.s.LastGroup(t.Context(), stagingRepo); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(botMembers(g), []int{1, 2}) || len(waiting(g)) != 0 {
		t.Errorf("after the wait the group holds %v and leaves out\n%s\nwant #1 and #2 again", botMembers(g), leftOutText(g.LeftOut))
	}
	if all := r.all(t); len(all) < 3 || !slices.Equal(stagedNumbers(all[len(all)-1]), []int{1, 2}) {
		t.Errorf("after the wait the stagings are %+v; want #1 and #2 staged again last", all)
	}
}

// A group of four splits, and both halves end after three cancels. Once their wait ends the bot
// stages the four again at the split's base: a split is no result for its members once a later
// staging of them ended without one, so it does not hold them for ever.
func TestStagingASplitWhoseHalvesEndedWithoutAResultIsStagedAgainAtItsBase(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	g := recordBotGroup(t, r, mergebot.ModeStage)
	split := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members, StartedMode: mergebot.ModeStage}
	if ok, err := r.s.StartStaging(t.Context(), split, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, split.ID, 0, 0, mergebot.StagingSplits, nil, [][]int{{1, 2}, {3, 4}}, mergebot.ModeStage); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for run := int64(100); run <= 600; run += 100 {
		r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	}
	for range 8 {
		stagingStep(t, r)
	}
	all := r.all(t)
	if len(all) != 3 || !slices.Equal(stagedNumbers(all[1]), []int{1, 2}) || !slices.Equal(stagedNumbers(all[2]), []int{3, 4}) ||
		all[1].Verdict != mergebot.StagingCancelledThrice || all[2].Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("control: the stagings = %+v; want the split and both its halves ended after three cancels", all)
	}
	ageStagingEndings(t, r, 31*time.Minute)
	recordBotGroup(t, r, mergebot.ModeStage)
	for range 3 {
		stagingStep(t, r)
	}
	if all = r.all(t); len(all) != 4 || !slices.Equal(stagedNumbers(all[3]), []int{1, 2, 3, 4}) {
		t.Fatalf("after the wait of both halves the stagings are %+v; want #1 to #4 staged again at the split's base", all)
	}
}
