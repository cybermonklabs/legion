package cievents

import (
	"slices"
	"testing"
)

// The suite and the workflow attempt deliberately live at different heads. The suite's
// listing and newest attempt are still judged from the same globally keyed facts.
func TestFrontierSQLSuiteAttemptProjectionParity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		newestAt   bool
		jobAttempt int
		runTime    int
		want       []string
	}{
		{"job_overrides_listing_and_newest_attempt_crosses_heads", true, 1, 21,
			[]string{"suite_runs 201/2 need 3", "workflow_run 301/2 need 10"}},
		{"equal_completion_and_start_reject_later_placed_run", true, 2, 21, nil},
		{"run_at_completion_is_current_and_fills_listing", true, 2, 20,
			[]string{"workflow_run 301/2 need 10"}},
		{"unknown_newest_start_uses_placement_not_older_start", false, 2, 21, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			suiteHead, attemptHead := headSHA(1), headSHA(2)
			w.openHead(testRepo, 1, suiteHead)
			w.doneSuite(201, suiteHead, 1, 2, mins(20))
			w.attempt(attemptSeed{run: 301, attempt: 1, suite: 201, sha: attemptHead,
				status: "completed", startedAt: new(mins(0)), firstStored: mins(0), updatedAt: mins(1)})
			attempt := attemptSeed{run: 301, attempt: 2, suite: 201, sha: attemptHead,
				status: "in_progress", firstStored: mins(20), updatedAt: mins(20)}
			if tc.newestAt {
				attempt.startedAt = new(mins(20))
			}
			w.attempt(attempt)
			w.doneRun(101, 201, suiteHead, otherApp, mins(tc.runTime))
			w.exec(`update ci_check_runs set listed_attempt = 2 where check_run_id = 101`)
			w.job(101, 301, tc.jobAttempt, suiteHead, "completed", mins(tc.runTime))
			// Keep a positive unrelated reason in the comparison even when the
			// attempt and listing are both correctly absent.
			w.statusMarker(suiteHead, "unchanged", mins(20))
			at := mins(40)
			ref := frontierSQLDue(t, w.step(), at, at)
			got := frontierSQLProductDue(t, w, DefaultWaits, at, at)
			frontierSQLCompare(t, "suite-attempt projection", ref, got)
			labels := func(rows []owed) []string {
				var names []string
				for _, n := range rows {
					names = append(names, n.String())
				}
				slices.Sort(names)
				return names
			}
			want := append([]string{"status 0 unchanged need 5"}, tc.want...)
			if names := labels(ref); !slices.Equal(names, want) {
				t.Errorf("old view literal reasons: got %v, want %v", names, want)
			}
			if names := labels(got); !slices.Equal(names, want) {
				t.Errorf("frontier literal reasons: got %v, want %v", names, want)
			}
		})
	}
}
