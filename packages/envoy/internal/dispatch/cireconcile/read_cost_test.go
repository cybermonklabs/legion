package cireconcile

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
)

func TestEachAskForAReadCostsGitHubAFixedNumberOfRequests(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	unfinished := func(a rerunAttempt) rerunAttempt {
		return a.but("test", func(j *rerunJob) { j.ended, j.conclusion = "", "" })
	}
	lost := func(a rerunAttempt) rerunAttempt {
		return a.but("test", func(j *rerunJob) { j.runLost, j.noteLost = true, true })
	}
	listWithout := func(h *harness, a rerunAttempt, job int64) {
		h.rerunListed(a)
		runs, _, _, _ := workflowListing(rerunOf(a))
		h.github.setCheckRuns(gitHubRepository, headSHA, slices.DeleteFunc(runs, func(run object) bool { return run["id"] == job })...)
	}
	reads := func(times int, lists ...string) map[string]int {
		want := map[string]int{"GET /repos/{owner}/{repo}/installation": 1, "POST /app/installations/{id}/access_tokens": 1}
		for _, list := range append(lists, "commits/{sha}/check-runs", "commits/{sha}/check-suites", "commits/{sha}/status") {
			want["GET /repos/{owner}/{repo}/"+list] = times
		}
		return want
	}
	edit := func(h *harness, change func(*cirecord.State)) {
		state, _, held := h.record()
		if !held {
			h.t.Fatal("the head has no record to change")
		}
		change(&state)
		h.putProofRecord(state)
	}
	for _, tc := range []struct {
		name    string
		arrange func(h *harness)
		want    map[string]int
	}{
		{"a job that has not ended", func(h *harness) {
			running := unfinished(rerunFirst())
			running.ended = ""
			h.rerunListed(running)
			h.rerunDelivered(running)
		}, reads(8)},
		{"a first attempt that lacks a job", func(h *harness) {
			listWithout(h, rerunFirst(), 104)
			h.rerunDelivered(lost(rerunFirst()))
		}, reads(8)},
		{"the same with no webhook mark", func(h *harness) {
			listWithout(h, rerunFirst(), 104)
			h.rerunDelivered(lost(rerunFirst()))
			edit(h, func(st *cirecord.State) { st.Webhook, st.WebhookAt = false, 0 })
		}, reads(8)},
		{"a re-run that lacks a job", func(h *harness) {
			short := rerunFailedJobs("success").but("build", func(j *rerunJob) { j.unlisted = true })
			h.rerunListed(short)
			h.rerunDelivered(rerunFirst())
			h.rerunDelivered(short)
		}, reads(6, "actions/runs/{id}/jobs")},
		{"a re-run whose own end is missing", func(h *harness) {
			again := rerunAllJobs("success").withoutEnd()
			h.rerunListed(again)
			_, _, listed, _ := workflowListing(rerunOf(again))
			listed["status"] = "in_progress"
			h.github.setWorkflowRuns(gitHubRepository, headSHA, listed)
			h.rerunDelivered(rerunFirst())
			h.rerunDelivered(again)
		}, reads(8, "actions/runs")},
		{"an ended re-run's job without its result", func(h *harness) {
			again := unfinished(rerunAllJobs("success"))
			h.rerunListed(again)
			h.rerunDelivered(rerunFirst())
			h.rerunDelivered(again)
		}, reads(8)},
		{"a lost run list and nothing else", func(h *harness) {
			h.rerunListed(rerunFirst())
			h.rerunDelivered(rerunFirst())
			edit(h, func(st *cirecord.State) { st.Runs, st.RunsWhole = nil, false })
		}, map[string]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			tc.arrange(h)
			before := h.github.byRoute()
			for end := h.ciClock.Now().Add(day); h.ciClock.Now().Before(end); {
				h.rerunSettlement(settlements, end.Sub(h.ciClock.Now()))
			}
			got := h.github.byRoute()
			for route, sent := range before {
				if got[route] -= sent; got[route] == 0 {
					delete(got, route)
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("GitHub got the requests %v in 24 hours, want %v", got, tc.want)
			}
		})
	}
}
