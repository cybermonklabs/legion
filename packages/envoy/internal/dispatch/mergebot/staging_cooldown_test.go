package mergebot_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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
