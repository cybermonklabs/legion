package mergebot_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
			if l.Reason == mergebot.LeftOutCoolingDown {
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

// Rules 1 and 3, case 2 of the review of d132bf00: as in the case above, #1 and #2 end after three
// cancels under size 2, and the group is #3, #4. Then #2 gets a new head. A wait belongs to a pull
// request at one head, so #2 no longer waits, and the group is #2, #3 while #1 still waits.
func TestStagingANewHeadEndsTheWaitOfItsPullRequest(t *testing.T) {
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
	if all := r.all(t); len(all) != 1 || !slices.Equal(stagedNumbers(all[0]), []int{1, 2}) || all[0].Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("control: the stagings = %+v; want one of #1 and #2 under size 2, ended after three cancels; logs=%s", all, r.logs.String())
	}
	for range 3 {
		r.b.Step(t.Context())
	}
	g, _, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(botMembers(g), []int{3, 4}) {
		t.Fatalf("control: while #1 and #2 wait the group holds %v and leaves out\n%s\nwant #3 and #4", botMembers(g), leftOutText(g.LeftOut))
	}
	const head = "head-2-new"
	for i, pr := range r.readiness.Snapshot.PullRequests {
		if pr.Number == 2 {
			pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
			pr.Approvals[0].Commit = head
			r.readiness.Snapshot.PullRequests[i] = pr
		}
	}
	for i, a := range r.readiness.Evaluation.Admissions {
		if a.Number == 2 {
			a.Head = head
			r.readiness.Evaluation.Admissions[i] = a
		}
	}
	r.g.pull[2] = mergebot.PullRequestState{Head: head, Base: botBranch}
	deliverStagingPass(t, r)
	for range 3 {
		r.b.Step(t.Context())
	}
	if g, _, err = r.s.LastGroup(t.Context(), stagingRepo); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(botMembers(g), []int{2, 3}) || g.Members[0].Head != head {
		t.Errorf("after #2's new head the group holds %v (heads %+v) and leaves out\n%s\nwant #2 at %s and #3, with #1 still cooling_down", botMembers(g), g.Members, leftOutText(g.LeftOut), head)
	}
}

func startStalledWait(t *testing.T, r *stagingRig, number int, head string) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at)
		values($1,gen_random_uuid(),gen_random_uuid(),'base',jsonb_build_array(jsonb_build_object('number',$2::int,'head',$3::text)),'[]','stalled',now())`,
		stagingRepo, number, head); err != nil {
		t.Fatal(err)
	}
}

// Rule 3 in the merge window: a pull request that waits takes no place there either. #1 and #2
// conflict, and #1 ranks first. While #1 waits, the bot's facts exclude #1 at its head, so #1 holds
// no other pull request and #2 is free. Once the wait ends, with no other change and no event, the
// next read of the facts no longer excludes #1, and #1 holds #2 again. The control is the same
// window before #1's wait begins.
func TestMergeBotViewExcludesAWaitingHeadUntilItsWaitEnds(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	view := mergebot.View{Bot: r.b, Store: r.s}
	judge := func(name string) ([]mergewindow.HeadRef, mergewindow.PullRequestVerdict) {
		t.Helper()
		s := r.readiness.Snapshot
		facts, err := view.Facts(t.Context(), s)
		if err != nil || facts == nil {
			t.Fatalf("%s: read the facts: %+v %v", name, facts, err)
		}
		s.Bot = facts
		facts.Takes = map[int]mergewindow.BotTake{}
		for _, pr := range s.PullRequests {
			facts.Takes[pr.Number] = view.WouldTake(t.Context(), s, pr)
		}
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(s) {
			verdict, files := conflicts.VerdictClean, []string{}
			if q.Head == "head-1" && q.Protected == "head-2" || q.Head == "head-2" && q.Protected == "head-1" {
				verdict, files = conflicts.VerdictConflict, []string{"s.txt"}
			}
			answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
		}
		for _, h := range mergewindow.Evaluate(s, answers).Heads {
			for _, p := range h.PullRequests {
				if p.Number == 2 {
					return facts.Excluded, p
				}
			}
		}
		t.Fatalf("%s: the window judged no #2", name)
		return nil, mergewindow.PullRequestVerdict{}
	}
	heldByOne := func(v mergewindow.PullRequestVerdict) bool {
		return v.Kind == mergewindow.Held && slices.ContainsFunc(v.Holders, func(h mergewindow.Holder) bool { return h.Number == 1 })
	}
	if excluded, v := judge("control"); len(excluded) != 0 || !heldByOne(v) {
		t.Fatalf("control: with no wait the facts exclude %v, and #2 is %v held by %+v (%v); want no exclusion, and #2 held by #1", excluded, v.Kind, v.Holders, v.Unread)
	}
	startStalledWait(t, r, 1, "head-1")
	if excluded, v := judge("while #1 waits"); !slices.Equal(excluded, []mergewindow.HeadRef{{Number: 1, Head: "head-1"}}) || v.Kind != mergewindow.Free {
		t.Errorf("while #1 waits the facts exclude %v, and #2 is %v held by %+v; want #1 at head-1 excluded, and #2 free", excluded, v.Kind, v.Holders)
	}
	ageStagingEndings(t, r, 31*time.Minute)
	if excluded, v := judge("after the wait"); len(excluded) != 0 || !heldByOne(v) {
		t.Errorf("after #1's wait ended the facts exclude %v, and #2 is %v held by %+v; want no exclusion, and #2 held by #1 again", excluded, v.Kind, v.Holders)
	}
}

// Rule 4: the bot builds the group again when a wait of a pull request the group judged begins,
// one left out beyond its size too. Under size 2 the group is #1, #2, and #3, #4 are beyond its
// size. When #3 begins to wait, the next step records a group that leaves #3 out as cooling_down.
func TestStagingAWaitThatBeginsBeyondTheGroupsSizeBuildsTheGroupAgain(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
	deliverStagingPass(t, r)
	r.b.Step(t.Context())
	reason := func(g mergebot.Group, number int) mergebot.LeftOutReason {
		for _, l := range g.LeftOut {
			if l.Number == number {
				return l.Reason
			}
		}
		return ""
	}
	first, _, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(botMembers(first), []int{1, 2}) || reason(first, 3) != mergebot.LeftOutBeyondSize {
		t.Fatalf("control: the bot's group holds %v and leaves out\n%s\nwant #1 and #2, with #3 beyond_size", botMembers(first), leftOutText(first.LeftOut))
	}
	startStalledWait(t, r, 3, "head-3")
	r.b.Step(t.Context())
	g, _, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	if g.ID == first.ID || reason(g, 3) != mergebot.LeftOutCoolingDown {
		t.Errorf("after #3's wait began the last group is %v (first %v) and leaves out\n%s\nwant a new group that leaves #3 out as cooling_down", g.ID, first.ID, leftOutText(g.LeftOut))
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

func endedStaging(t *testing.T, r *stagingRig, g mergebot.Group, verdict mergebot.StagingVerdict, halves [][]int, halfOf uuid.UUID, numbers ...int) mergebot.Staging {
	t.Helper()
	s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: g.ID, BaseSHA: g.BaseSHA, StartedMode: mergebot.ModeStage, HalfOf: halfOf}
	for _, m := range g.Members {
		if slices.Contains(numbers, m.Number) {
			s.Members = append(s.Members, m)
		}
	}
	if ok, err := r.s.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatalf("control: a staging of %v did not start: %t %v", numbers, ok, err)
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 0, 0, verdict, nil, halves, mergebot.ModeStage); err != nil || !ok {
		t.Fatalf("control: the staging of %v did not end %s: %t %v", numbers, verdict, ok, err)
	}
	return s
}

func stagedSets(t *testing.T, r *stagingRig) [][]int {
	t.Helper()
	var out [][]int
	for _, s := range r.all(t) {
		out = append(out, stagedNumbers(s))
	}
	return out
}

func halfConsumed(t *testing.T, r *stagingRig, split uuid.UUID, ordinal int) bool {
	t.Helper()
	var consumed bool
	if err := r.p.QueryRow(t.Context(), `select $3::int=any(consumed_halves) from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, split, ordinal).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	return consumed
}

// Rules 3 and 5, case 4 of the review of d132bf00: under size 4, #1 and #2 split into the halves
// #1 and #2, and the half of #1 ends after three cancels. Before the half of #2 runs, #2 is stacked
// on #1 at the same head and the group is recorded again. It leaves #2 out as waits_for_layer
// behind the waiting #1, so the half of #2 matches nothing in it and stays pending while #3 and #4
// are staged. Once the wait ends the half is consumed and one staging holds #1 to #4. No staging
// holds #2 without #1.
func TestStagingAHalfStackedOnAWaitingLayerWaitsForThatLayer(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	for n := 1; n <= 4; n++ {
		r.g.pull[n] = mergebot.PullRequestState{Head: fmt.Sprintf("head-%d", n), Base: botBranch}
	}
	g := recordBotGroup(t, r, mergebot.ModeStage)
	split := endedStaging(t, r, g, mergebot.StagingSplits, [][]int{{1}, {2}}, uuid.Nil, 1, 2)
	endedStaging(t, r, g, mergebot.StagingCancelledThrice, nil, split.ID, 1)
	for i, pr := range r.readiness.Snapshot.PullRequests {
		if pr.Number <= 2 {
			pr.Stack, pr.StackKnown = &mergewindow.StackPlace{Number: 1, Trunk: botBranch}, true
		}
		if pr.Number == 2 {
			pr.BaseRef = "branch-1"
		}
		r.readiness.Snapshot.PullRequests[i] = pr
	}
	waiting := recordBotGroup(t, r, mergebot.ModeStage)
	left := map[int]string{}
	for _, l := range waiting.LeftOut {
		left[l.Number] = fmt.Sprintf("%s behind %d", l.Reason, l.Behind)
	}
	if !slices.Equal(botMembers(waiting), []int{3, 4}) || left[1] != "cooling_down behind 0" || left[2] != "waits_for_layer behind 1" {
		t.Errorf("while #1 waits the group holds %v and leaves out\n%s\nwant #3 and #4, with #1 cooling_down and #2 waits_for_layer behind #1", botMembers(waiting), leftOutText(waiting.LeftOut))
	}
	withoutLower := func() [][]int {
		var out [][]int
		for _, numbers := range stagedSets(t, r) {
			if slices.Contains(numbers, 2) && !slices.Contains(numbers, 1) {
				out = append(out, numbers)
			}
		}
		return out
	}
	for range 6 {
		stagingStep(t, r)
	}
	if alone := withoutLower(); len(alone) != 0 {
		t.Fatalf("while #1 waits the stagings %v hold #2 without #1, the layer it is stacked on; all stagings: %v", alone, stagedSets(t, r))
	}
	if got := stagedSets(t, r); len(got) != 3 || !slices.Equal(got[2], []int{3, 4}) || halfConsumed(t, r, split.ID, 2) {
		t.Fatalf("while #1 waits the stagings are %v and the half of #2 is consumed: %t; want #3 and #4 staged after the split and the half of #1, with the half of #2 still pending", got, halfConsumed(t, r, split.ID, 2))
	}
	ageStagingEndings(t, r, 31*time.Minute)
	if together := recordBotGroup(t, r, mergebot.ModeStage); !slices.Equal(botMembers(together), []int{1, 2, 3, 4}) {
		t.Fatalf("after the wait the group holds %v and leaves out\n%s\nwant #1 to #4", botMembers(together), leftOutText(together.LeftOut))
	}
	for range 6 {
		stagingStep(t, r)
	}
	if got := stagedSets(t, r); len(got) != 4 || !slices.Equal(got[3], []int{1, 2, 3, 4}) || !halfConsumed(t, r, split.ID, 2) || len(withoutLower()) != 0 {
		t.Fatalf("after the wait the stagings are %v and the half of #2 is consumed: %t; want #1 to #4 staged last, the half consumed, and no staging of #2 without #1", got, halfConsumed(t, r, split.ID, 2))
	}
}

// Rule 8, case 6 of the review of d132bf00: under size 4, at one base, #2 passes alone, then #1 and
// #2 split into the halves #1 and #2, and the half of #1 ends after three cancels. The split is then
// no result, so #2's pass is the latest result, which the half of #2 would test again: the bot
// consumes that half, with no staging and no departure of #2, and goes on. #2 to #4 are staged
// while #1 waits, and #1 to #4 once the wait ends. The control without #2's pass stages the half
// of #2 instead.
func TestStagingAHalfThatTheLatestResultTestedIsConsumed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passed bool
		want   [][]int
	}{
		{"half_2_passed_alone_before", true, [][]int{{2}, {1, 2}, {1}, {2, 3, 4}, {1, 2, 3, 4}}},
		{"control_no_earlier_pass", false, [][]int{{1, 2}, {1}, {2}, {2, 3, 4}, {1, 2, 3, 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
			for _, run := range []int64{100, 200, 300} {
				r.g.jobs[run] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
			}
			g := recordBotGroup(t, r, mergebot.ModeStage)
			if tc.passed {
				endedStaging(t, r, g, mergebot.StagingPassed, nil, uuid.Nil, 2)
			}
			split := endedStaging(t, r, g, mergebot.StagingSplits, [][]int{{1}, {2}}, uuid.Nil, 1, 2)
			for range 8 {
				stagingStep(t, r)
			}
			if !halfConsumed(t, r, split.ID, 2) {
				t.Errorf("after the half of #1 ended the half of #2 is still pending; the stagings are %v", stagedSets(t, r))
			}
			if waiting := recordBotGroup(t, r, mergebot.ModeStage); !slices.Equal(botMembers(waiting), []int{2, 3, 4}) {
				t.Fatalf("control: while #1 waits the group holds %v and leaves out\n%s\nwant #2 to #4", botMembers(waiting), leftOutText(waiting.LeftOut))
			}
			for range 6 {
				stagingStep(t, r)
			}
			ageStagingEndings(t, r, 31*time.Minute)
			recordBotGroup(t, r, mergebot.ModeStage)
			for range 6 {
				stagingStep(t, r)
			}
			if got := stagedSets(t, r); !slices.EqualFunc(got, tc.want, slices.Equal[[]int]) {
				t.Fatalf("the stagings are %v, want %v", got, tc.want)
			}
			var departures int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=2`, stagingRepo, split.ID).Scan(&departures); err != nil || departures != 0 {
				t.Errorf("the split records %d departures of #2, %v; want none", departures, err)
			}
		})
	}
}

// Rule 4, case 7 of the review of d132bf00: under size 2, with every run lost, one pass of the window
// and then the bot's steps build the group again only as waits begin, so the count of recorded
// groups stops growing once every pull request waits.
func TestStagingGroupsStopGrowingWhenEveryPullRequestWaits(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
	r.b.Intervals.Staging = time.Microsecond
	r.g.everyRun([]mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}})
	deliverStagingPass(t, r)
	groups := func() int {
		var n int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_groups where repo=$1`, stagingRepo).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	settled := 0
	for step := 1; step <= 40; step++ {
		r.b.Step(t.Context())
		if step == 20 {
			settled = groups()
		}
	}
	if got := groups(); got != settled || stagingCount(t, r) != 2 {
		t.Errorf("after 40 steps %d groups and %d stagings are recorded, and %d groups after 20; want the count of groups to stop growing, with #1, #2 and #3, #4 each staged once", got, stagingCount(t, r), settled)
	}
}

// Rules 6 and 7, case 8 of the review of d132bf00: #1 to #4 split into #1, #2 and #3, #4, and both
// halves end unknown. The split is then no result for its members, so the group is staged again at
// its base, and every run fails with no failed-test file, so it splits again. Each half of that
// split is held at the base, so the second split is the latest result and the group is refused:
// it is staged two times and then no more. The control moves the base, and the group is staged
// there.
func TestStagingHalvesThatEndUnknownDoNotStageTheGroupForEver(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun(redStagingJobs())
	split := endedStaging(t, r, r.group, mergebot.StagingSplits, [][]int{{1, 2}, {3, 4}}, uuid.Nil, 1, 2, 3, 4)
	for _, half := range [][]mergebot.Member{r.group.Members[:2], r.group.Members[2:]} {
		s := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, StartedMode: mergebot.ModeStage, HalfOf: split.ID, Members: half}
		if ok, err := r.s.StartStaging(t.Context(), s, nil); err != nil || !ok {
			t.Fatalf("control: the half %v did not start: %t %v", stagedNumbers(s), ok, err)
		}
		if ok, err := r.s.EndUnknownStaging(t.Context(), stagingRepo, s.ID, 0, 0, "fixture: unknown cause", true, mergebot.ModeStage); err != nil || !ok {
			t.Fatalf("control: the half %v did not end unknown: %t %v", stagedNumbers(s), ok, err)
		}
	}
	whole := func(base string) int {
		var n int
		for _, s := range r.all(t) {
			if s.BaseSHA == base && slices.Equal(stagedNumbers(s), []int{1, 2, 3, 4}) {
				n++
			}
		}
		return n
	}
	settled := 0
	for step := 1; step <= 20; step++ {
		r.step(t)
		if step == 10 {
			settled = stagingCount(t, r)
		}
	}
	if got, n := stagingCount(t, r), whole("base"); got != settled || n != 2 {
		t.Fatalf("after 20 steps %d stagings, %d after 10, and the whole group is staged %d times at its base; want the count to stop growing with the group staged two times; the stagings are %v", got, settled, n, stagedSets(t, r))
	}
	r.group.BaseSHA = "moved"
	r.recordGroup(t)
	for range 4 {
		r.step(t)
	}
	if whole("moved") != 1 {
		t.Fatalf("control: after the base moved the stagings are %v; want #1 to #4 staged at the new base", stagedSets(t, r))
	}
}
