package mergewindow_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestMergeWindowRunningHolderCINotRequired is the window's part of c-timeout-ready
// (INFRA-7964's R12 and R16): after the cutover's ruleset write, which removes ci from the
// required checks and takes merge-bot from the bot's App, the running-holder rule reads ci of
// GitHub Actions' App as a required check, with one limit for each head. A's other facts of R1
// hold, and the bot reads A's own ci as not passed while it runs.
func TestMergeWindowRunningHolderCINotRequired(t *testing.T) {
	t.Parallel()
	ciRuns := func(t *testing.T) *holderRig {
		t.Helper()
		first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), queuedRun("ci", holderActions)}}
		r := newHolderRig(t, holderOptions{required: []string{"pr-title", checknames.MergeBotCheck}, mergeBot: mergewindow.MergeBotApp, first: &first})
		r.h.Evaluator.Bot.(mergebot.View).Bot.OwnCI = func(context.Context, string, int, string, string) mergebot.OwnCI {
			return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: "unfinished"}
		}
		return r
	}

	t.Run("ci_running_holds", func(t *testing.T) {
		t.Parallel()
		r := ciRuns(t)
		r.pass(false)
		r.requireHolds("A's ci queued while main does not require ci", "ci shows it", r.a)
	})

	t.Run("same_head_rerun_keeps_clock", func(t *testing.T) {
		t.Parallel()
		r := ciRuns(t)
		r.pass(false)
		start := r.requireHolds("A's ci queued while main does not require ci", "ci shows it", r.a)
		r.at(start, 30*time.Minute)
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci", "failure", holderActions)}})
		r.pass(false)
		r.requireFreed("ci failed at 30 minutes")
		r.at(start, 60*time.Minute)
		rerun := queuedRun("ci", holderActions)
		rerun.rerun = true
		r.read(1, r.a, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), rerun}})
		r.pass(false)
		if again := r.requireHolds("ci run again at 60 minutes", "ci shows it", r.a); !again.Equal(start) {
			t.Fatalf("the run again at the same head moved the first required-check start from %s to %s", start, again)
		}
		r.at(start, holderLimit+time.Second)
		r.pass(false)
		r.requireFreed("the first pass after 90 minutes from the head's first start")
	})
}
