package mergebotgithub_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestNonpassingJobConclusionsCannotBecomeKnownCause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		run     int64
		unknown bool
	}{
		{name: "control explained failure only", run: 42},
		{name: "control passed siblings and aggregate ci-ok failure", run: 48},
		{name: "action_required sibling", run: 43, unknown: true},
		{name: "unrecognized conclusion sibling", run: 44, unknown: true},
		{name: "stale sibling", run: 45, unknown: true},
		{name: "startup_failure sibling", run: 46, unknown: true},
		{name: "missing conclusion sibling", run: 47, unknown: true},
		{name: "ci-ok action_required is not aggregate failure", run: 49, unknown: true},
		{name: "undocumented job conclusion with failed groups and its file", run: 50, unknown: true},
		{name: "timed-out groups step with its file", run: 51, unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads, _ := newReads(t)
			failures, err := reads.FailedTargets(t.Context(), repo, mergebot.GroupRun{ID: row.run, Attempt: 1, Completed: true, Conclusion: "failure"})
			if err != nil {
				t.Fatal(err)
			}
			wantFiles := 1
			if row.unknown {
				wantFiles = 2
			}
			files := targetFiles(failures.Jobs)
			if len(files) != wantFiles || files[0] == nil || len(files[0].Targets) == 0 || (row.unknown && files[1] != nil) {
				t.Errorf("failed work was dropped or explained without evidence: files=%+v, want %d entries", files, wantFiles)
			}
			for _, reaches := range []bool{false, true} {
				changed := "b/b.go"
				if reaches {
					changed = "a/a.go"
				}
				cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Number: 7, Files: []string{changed}}})
				cause.Cancelled = failures.Cancelled
				verdict, named := cause.Verdict()
				if row.unknown {
					wantVerdict, wantNamed := mergebot.CauseSplits, []int(nil)
					if reaches {
						wantVerdict, wantNamed = mergebot.CauseLeaves, []int{7}
					}
					if cause.Unknown == "" || verdict != wantVerdict || !slices.Equal(named, wantNamed) {
						t.Errorf("unexplained sibling with reaches=%t gave cause=%+v verdict=%s named=%v; want it unexplained, %s naming %v", reaches, cause, verdict, named, wantVerdict, wantNamed)
					}
				} else if reaches {
					if cause.Unknown != "" || verdict != mergebot.CauseLeaves || !slices.Equal(named, []int{7}) {
						t.Errorf("explained control lost blame: cause=%+v verdict=%s named=%v", cause, verdict, named)
					}
				} else if cause.Unknown != "" || verdict != mergebot.CauseLands || len(named) != 0 {
					t.Errorf("explained-only control lost unrelated verdict: cause=%+v verdict=%s named=%v", cause, verdict, named)
				}
			}
		})
	}
}
