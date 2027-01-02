package mergebot_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestRVGitHubLandsRecordOnMovedMain(t *testing.T) {
	requireDatabaseInCI(t)
	for _, moved := range []bool{false, true} {
		name := "same_tree"
		if moved {
			name = "moved_main"
		}
		t.Run(name, func(t *testing.T) {
			r, g := testerGitHubStaging(t, "failure")
			records := &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}
			r.b.Stagings = records
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			withLandingGit(r, g, nil)
			file := testerBuildFailure(testerUnrelatedTarget, "z/z.go")
			file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
			r.g.failures[100] = wholeTreeFailures(mergebot.CICheck, file)
			runs, statuses := passedStagingCommit()
			runs[0].Conclusion, runs[0].Failed = "failure", true
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			if moved {
				g.onMerge = func() { g.onMerge = nil; outsidePush(g); g.wrongTree = true }
			}
			r.landSteps(t, g, 6)
			for range 2 {
				if err := finishFailureRecords(t, r); err != nil {
					t.Fatal(err)
				}
			}
			s := r.first(t)
			t.Logf("verdict=%s ended=%v merges=%v failure=%q landed tree=%s tested tree=%s writes=%d %+v", s.Verdict, !s.EndedAt.IsZero(), g.merges(), landingFailure(t, r), g.commits[g.main].Tree, s.Tree, len(records.writes), records.writes)
			if len(records.writes) != 1 {
				t.Errorf("main failure writes = %d, want 1", len(records.writes))
			}
		})
	}
}
