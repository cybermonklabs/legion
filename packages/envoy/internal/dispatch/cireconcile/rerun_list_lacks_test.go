package cireconcile

import (
	"slices"
	"testing"
	"time"
)

func (h *harness) rerunListedLate(a rerunAttempt, lacking int64) {
	h.t.Helper()
	h.rerunListed(a)
	key := gitHubRepository + "@" + headSHA
	h.github.mu.Lock()
	defer h.github.mu.Unlock()
	listed := len(h.github.runs[key])
	h.github.runs[key] = slices.DeleteFunc(slices.Clone(h.github.runs[key]), func(run object) bool { return run["id"] == lacking })
	if len(h.github.runs[key]) != listed-1 {
		h.t.Fatalf("GitHub's list lacks %d runs, want run %d alone", listed-len(h.github.runs[key]), lacking)
	}
	h.github.suites[key][0]["updated_at"] = "2026-11-05T02:57:30Z"
}

func TestAReadThatLacksTheFailedJobOfARerunHoldsTheHead(t *testing.T) {
	t.Parallel()
	for _, verify := range []bool{true, false} {
		t.Run(map[bool]string{true: "verification on", false: "verification off"}[verify], func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			settlements := h.rerunHarnessSettled(verify, rerunFirst().but("test", func(j *rerunJob) { j.conclusion = "success" }))
			rerun := rerunFailedJobs("failure").but("test", func(j *rerunJob) { j.noteLost, j.runLost = true, true })
			h.rerunListedLate(rerun, 204)
			h.rerunDelivered(rerun)
			h.wantRerunHeld(settlements, 19*time.Minute)
			if listed := h.github.countPath(rerunJobsPath); listed == 0 {
				t.Fatal("Dispatch never read the re-run's jobs, so the case is not reached")
			}
			h.rerunListed(rerun)
			h.wantRerunSettled(settlements, 25*time.Minute, 1, 1, 2)
		})
	}
}
