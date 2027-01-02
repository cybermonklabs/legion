//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestACollectedPassNeedsEachProcedureAtTheSameHeadAndWords: check collect is passed by running
// the full procedure of check proc at the same head and attaching its result. Dispatch records a
// pass of collect at a head only while proc's own pass stands at that head under its approved
// words: a collection without proc's result, with proc's result from another revision, or with
// proc's result under words a person has since changed is refused before any pass is recorded.
func TestACollectedPassNeedsEachProcedureAtTheSameHeadAndWords(t *testing.T) {
	t.Parallel()
	const (
		repo      = "acme/widgets"
		procWords = "The procedure's command exits successfully."
		newWords  = "The procedure's command exits successfully and prints its receipt."
	)
	for _, tc := range []struct {
		name      string
		procHead  string
		moveWords bool
		refused   bool
	}{
		{name: "every_procedure_at_the_head", procHead: apitest.HeadCommit},
		{name: "a_procedure_without_a_result", refused: true},
		{name: "a_procedure_from_another_revision", procHead: apitest.NearHeadCommit, refused: true},
		{name: "a_procedure_under_changed_words", procHead: apitest.HeadCommit, moveWords: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.ResultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
			issue := testserver.IssueInRepository(t, handler, "COLL", repo, "Collect a procedure")
			apitest.PublishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
			verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				`:::check{#proc when="before_merge" surface="cli" run="go test ./procedure/..." negative_control="Break the procedure and watch it fail."}`+
					"\n"+procWords+"\n:::\n\n"+
					`:::check{#collect when="before_merge" surface="cli" run="At the same head, run the full procedure of check proc and attach its observation and result." negative_control="Leave out the observation of proc and record no pass."}`+
					"\nThe procedure of check proc meets its expected result at the same head.\n:::\n")
			document := verification.Artifact.ID
			apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
			apitest.ApproveVersion(t, handler, document, "alice", 1)
			apitest.WriteHead(t, database, repo, 7, apitest.HeadCommit, "open", issue.Key)
			apitest.WriteHead(t, database, repo, 8, apitest.NearHeadCommit, "open", issue.Key)

			if tc.procHead != "" {
				recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("proc", "pass", tc.procHead, map[string]any{
					"role": "tester", "observed": "The procedure's command exited 0.",
				}))
				if recorded.Code != http.StatusCreated {
					t.Fatalf("record proc's pass at %s: status=%d body=%s", tc.procHead, recorded.Code, recorded.Body.String())
				}
			}
			if tc.moveWords {
				apitest.ReviseDocument(t, handler, document, procWords, newWords, 2)
				apitest.ApproveVersion(t, handler, document, "alice", 2)
			}

			collected := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("collect", "pass", apitest.HeadCommit, map[string]any{
				"role": "tester", "observed": "Ran the full procedure of proc at this head: it met its expected result, and its control failed.",
			}))
			if !tc.refused {
				if collected.Code != http.StatusCreated {
					t.Fatalf("record collect's pass with proc's pass at the same head and words: status=%d body=%s", collected.Code, collected.Body.String())
				}
				return
			}
			if collected.Code == http.StatusCreated {
				t.Errorf("Dispatch recorded collect's pass at %s, though proc's result there is missing, from another revision or under changed words: %s",
					apitest.HeadCommit, collected.Body.String())
			}
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "collect").PassStands; stands.Answer == model.PassStandsYes {
				t.Errorf("collect's pass stands (%s) on an incomplete or mixed collection: %+v", stands.Answer, stands.Subjects)
			}
		})
	}
}
