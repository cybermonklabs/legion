//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rebuiltQuestion = "rebuilt-question"

func resolveQuestion(t *testing.T, f testserver.RepairFixture, issue, document string) string {
	t.Helper()
	ask := apitest.RequireBlockAsk(t, f.Handler, issue, document, rebuiltQuestion)
	apitest.RequireTaken(t, "resolve the question", apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve",
		map[string]any{"kind": "resolved", "actor": apitest.SessionActor(), "reason": "Settled elsewhere."}), http.StatusOK)
	apitest.SettleIssue(t, f.Documents, issue)
	return ask
}

func rebuildFromTheSavedVersion(t *testing.T, f testserver.RepairFixture, document string) {
	t.Helper()
	testserver.MakeDocumentUnloadable(t, f, document)
	rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/rebuild", map[string]any{}, "alice")
	apitest.RequireTaken(t, "rebuild", rebuilt, http.StatusOK)
	if from := apitest.DecodeBody[docs.RebuildReport](t, rebuilt).Source; from != docs.FromSavedVersion {
		t.Fatalf("the document was rebuilt from %q, want %q", from, docs.FromSavedVersion)
	}
}

func TestADocumentRebuiltFromItsSavedVersionSettlesByItself(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "A rebuilt question", "Context\n")
	document := issue.PrimaryArtifactID
	apitest.SettleIssue(t, f.Documents, issue.Key)
	apitest.StoreAsTheLatestVersion(t, f.Database, document, apitest.LiveTree(t, f.Documents, document)+"\n"+question(rebuiltQuestion, "Ship it?"))
	rebuildFromTheSavedVersion(t, f, document)
	testwait.UntilPolling(t, 20*time.Millisecond, "the question that only the saved version held to be asked, and its document to owe no settlement", func() (string, bool) {
		ask, owes := apitest.FindBlockAsk(t, f.Handler, issue.Key, document, rebuiltQuestion), apitest.DocumentOwesSettlement(t, f.Database, document)
		return fmt.Sprintf("its ask is %q, and the document owes a settlement: %t", ask, owes), ask != "" && !owes
	})
}

func TestACloseShowsHowTheQuestionsOfARebuiltDocumentEnded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		closes bool
		route  closeRoute
	}{{name: "the issue stays open"}, {"PATCH", true, patchRoute}, {"the state route", true, stateRoute}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newRepairFixtureSettlingAfter(t, apitest.PastTheRun)
			issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "A rebuilt question", "Context\n")
			source, copied := issue.PrimaryArtifactID, testserver.UploadIssueDocument(t, f.Handler, issue.Key, "copy.md", "Context\n").ID
			for _, document := range []string{source, copied} {
				apitest.RequireTaken(t, "write the question", insertAtTheEnd(t, f.Handler, document, question(rebuiltQuestion, "Ship it?")), http.StatusOK)
				apitest.SettleIssue(t, f.Documents, issue.Key)
			}
			ask := resolveQuestion(t, f, issue.Key, source)
			before := apitest.LatestIssueSeq(t, f.Database, issue.Key)
			for _, document := range []string{source, copied} {
				rebuildFromTheSavedVersion(t, f, document)
				if state := storedState(t, f.Database, document, rebuiltQuestion); state != "" {
					t.Fatalf("the rebuilt document holds the state %q, want none", state)
				}
			}

			if c.closes {
				apitest.RequireTaken(t, "close the issue", c.route.send(t, f.Handler, issue.Key, "done"), http.StatusOK)
			} else {
				apitest.SettleIssue(t, f.Documents, issue.Key)
			}

			apitest.RequireLiveText(t, f.Handler, source, "#"+rebuiltQuestion+` state="resolved"`+"\n")
			apitest.RequireLiveText(t, f.Handler, copied, "#"+rebuiltQuestion+` state="resolved" copied_from="`+ask+`"`)
			for name, document := range map[string]string{"the question's document": source, "the copy": copied} {
				if state := storedState(t, f.Database, document, rebuiltQuestion); state != "" {
					t.Errorf("%s holds the state %q in its text, want none", name, state)
				}
			}
			w := storedWriter{database: f.Database, documents: f.Documents, issue: issue.Key}
			events := w.rows(t, `select type || ' ' || coalesce(payload->>'block_id', '') from events where issue_key = $1 and seq > $2 order by seq`, issue.Key, before)
			if !c.closes && len(events) != 0 {
				t.Errorf("the rebuilds and their settlements appended %q, want nothing for a state alone", events)
			}
		})
	}
}
