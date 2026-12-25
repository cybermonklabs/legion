package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCampaignTakesTheVerdictOfARunEndedBeforeTheCheckOnceTheCheckEnds(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"slow"}, "large-48/first": {"ends-after-measured"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	j := jobOfState(st, "large-48", shapeKindFirst)
	a := st.Dumps[0].Copies[0].Recall.Attempts[0]
	recall := tc.cluster.jobs[a.Job]
	switch {
	case a.Host == j.Name:
		t.Fatalf("large-48's first run hosted the prepared copy's check; the test wants another host")
	case j.State != jobFailed || !tc.cluster.jobs[j.Name].endedAt.Before(recall.endedAt):
		t.Errorf("large-48's first run is %s, its Job ended at %s, want failed before the check ended at %s", j.State, tc.cluster.jobs[j.Name].endedAt, recall.endedAt)
	case !j.Judged || tc.tools.judged[j.Name].Before(recall.endedAt):
		t.Errorf("large-48's first run was judged (%t) at %s, want once the check ended at %s", j.Judged, tc.tools.judged[j.Name], recall.endedAt)
	case st.FailureStops["large-48"] != "" || jobOfState(st, "large-48", shapeKindRerun) != nil:
		t.Errorf("large-48's Job, ended after its measured step, counted for nothing: stops %v, runs %v", st.FailureStops, shapeJobs(st, 0))
	}
}

func TestCampaignHoldsACopysRunsWhoseCheckHoldsThem(t *testing.T) {
	for _, outcome := range []string{shapeRecallControlNeverFalls, shapeRecallInvalid} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-" + outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
			if rc := prepared.Recall; rc == nil || len(rc.Attempts) != 1 || rc.Held != outcome || rc.Passed != nil || rc.File == "" {
				t.Fatalf("the prepared copy's check is %+v, want one attempt held on %s; the campaign ended with %v and printed:\n%s", rc, outcome, err, &tc.out)
			}
			if !slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
				return s.Copy == prepared.Instance && strings.Contains(s.Reason, "holds its runs for the architect")
			}) {
				t.Errorf("the stops are %+v, want the prepared copy held for the architect; it printed:\n%s", st.Stops, &tc.out)
			}
			if posted := strings.Contains(tc.out.String(), "post its output (post in "+prepared.Recall.File+") for the check's owner"); posted != (outcome == shapeRecallInvalid) {
				t.Errorf("the %s check's output was posted for the check's owner %t, want %t; it printed:\n%s", outcome, posted, outcome == shapeRecallInvalid, &tc.out)
			}
			checked := tc.cluster.jobs[prepared.Recall.Attempts[0].Job].endedAt
			for _, j := range st.Jobs {
				if serving, _ := (&campaign{st: st, table: tc.table()}).copyOf(st.Dumps[j.Dump-1], j.Shape); j.Role == campaignRoleShape && serving != nil &&
					serving.Key == tableCopyPrepared && tc.cluster.jobs[j.Name].createdAt.After(checked) {
					t.Errorf("the run %s of a shape the held copy serves was made at %s, after its check ended at %s", j.Name, tc.cluster.jobs[j.Name].createdAt, checked)
				}
			}
		})
	}
}

func TestCampaignHoldsACheckThatExitsNamingAnInputUntilTheInputIsCorrected(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		goTest        bool
	}{
		{"the command's refusal before any read", "recall-input-fault", false},
		{"the command's refusal after its M line", "recall-refused-after-m", false},
		{"the Go test's refusal in capitals", "recall-input-fault", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {c.outcome}}
			var tc *testCampaign
			if c.goTest {
				tc = newTestGoTestCampaign(t, outcomes, testGoTestServer)
			} else {
				tc = newTestCampaign(t, outcomes)
			}
			_ = tc.run(tc.start...)
			cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
			b, _ := os.ReadFile(cp.Recall.File)
			if rc := cp.Recall; len(rc.Attempts) != 1 || rc.Held != campaignRecallInputFault || !strings.Contains(string(b), `"fault": "campaign_input"`) ||
				!strings.Contains(tc.out.String(), "post it for the architect, not the check's owner") {
				t.Fatalf("the check that exited 3 refusing the documents' cap it was passed is %+v with the record %s, want it held once as the campaign's inputs' fault for the architect; it printed:\n%s", rc, b, &tc.out)
			}
			_ = tc.run("-state", tc.state, "-resume", "-depth-constant", "document_cap=api.document_cap", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/cap-corrected")
			if rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall; len(rc.Attempts) != 2 || rc.Attempts[1].Fix == "" || rc.Passed == nil || !*rc.Passed {
				t.Errorf("after the corrected input the check is %+v, want it run once more by the fix route and passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

func TestCampaignTakesACheckByItsOutcomeNeverItsVerdictWord(t *testing.T) {
	for _, outcome := range []string{"recall-unknown-verdict", "recall-other-head"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || !strings.Contains(rc.Attempts[0].Failure, "no result") ||
				rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want its first end no result and one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}
