//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnApprovedVersionShowingADecisionOtherThanItsRowsCarriesToTheVersionWithoutIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		attribute string
		shown     any
		rendered  string
	}{
		{"selected", []string{"West"}, `selected="[&#x22;West&#x22;]"`},
		{"answer", "Pick West.", `answer="Pick West."`},
		{"copied_from", "00000000-0000-0000-0000-000000000000", `copied_from="00000000-0000-0000-0000-000000000000"`},
		{"copied_from_document", "dispatch://TEST/artifact/other", `copied_from_document="dispatch://TEST/artifact/other"`},
	} {
		t.Run(tc.attribute, func(t *testing.T) {
			handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved "+tc.attribute+" other than the row's", "Context\n\n"+regionAsk)
			asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
			apitest.AnswerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)

			apitest.SetLiveBlockAttributes(t, documents, issue.PrimaryArtifactID, "region", map[string]any{tc.attribute: tc.shown})
			live := apitest.LiveTree(t, documents, issue.PrimaryArtifactID)
			named := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{"summary": "Name the " + tc.attribute + " other than the row's", "actor": apitest.SessionActor()})
			if named.Code != http.StatusCreated {
				t.Fatalf("name the version showing the %s other than the row's: status=%d body=%s", tc.attribute, named.Code, named.Body.String())
			}
			apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
			apitest.StoreAsTheLatestVersion(t, database, issue.PrimaryArtifactID, live)
			shown := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 2)
			if !strings.Contains(shown, tc.rendered) {
				t.Fatalf("version 2 = %s, want it to show the %s other than the row's on the block alice answered", shown, tc.attribute)
			}
			apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)

			apitest.SettledVersion(t, handler, documents, issue.PrimaryArtifactID, 3)
			restored := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 3)
			if want := strings.Replace(shown, " "+tc.rendered, "", 1); restored != want || !strings.Contains(restored, ` state="answered" answered_by="alice" answered_at="`) {
				t.Fatalf("version 3 = %s, want settlement to have taken the %s off, leaving the block's kept state:\n%s", restored, tc.attribute, want)
			}
			apitest.RequireNoAnswerAttributes(t, "version 3", restored)
			apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 2, apitest.AttributeRemovalSentence(2), nil)
		})
	}
}

func TestAnApprovedVersionShowingADecidedBlockUnderOtherWordingCarriesNothing(t *testing.T) {
	t.Parallel()
	handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved under other wording", "Context\n\n"+regionAsk)
	asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
	apitest.AnswerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)

	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Which region goes first?", "Which region goes last?", 2)
	if reworded := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 2); !strings.Contains(reworded, "Which region goes last?") {
		t.Fatalf("version 2 = %s, want it to hold the agent's reword of the block alice answered", reworded)
	}
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", 2)

	apitest.SettledVersion(t, handler, documents, issue.PrimaryArtifactID, 3)
	restored := testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, 3)
	if !strings.Contains(restored, "Which region goes first?") || strings.Contains(restored, "goes last?") {
		t.Fatalf("version 3 = %s, want settlement to have written the decided wording back", restored)
	}
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
	apitest.InsertDecisionMarkdown(t, handler, issue.PrimaryArtifactID, apitest.WaveAsk, 4)
	for id, ask := range apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"}) {
		asks[id] = ask
	}

	apitest.AnswerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	documents.SettleNow(issue.PrimaryArtifactID)
	testserver.RequireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 4, 1)
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
}
