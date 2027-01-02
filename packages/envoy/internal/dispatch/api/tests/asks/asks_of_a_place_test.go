//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheListOfAsksKeepsThoseOfAnIssueOrOfADocument reads the asks of a closed issue and of a project's
// document by issue= and artifact=, and by their own lists. Both answer the same asks in the same order in
// each state. artifact= refuses a file of an agent's conversation.
func TestTheListOfAsksKeepsThoseOfAnIssueOrOfADocument(t *testing.T) {
	t.Parallel()
	const here, elsewhere, session = "PLHERE", "PLELSE", "ses_b8b8b8b8b8b8"
	const inside, outside, tokenOnly = apitest.AccessRestricted, "outside@example.com", "token-only@example.com"
	world, _ := testserver.NewAsOfThreadWorld(t, here)
	deps := *api.ServerDepsForTest(world.Served)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": elsewhere, "name": "Another project"}, "alice")
	document := testserver.CreateProjectDocument(t, world.Handler, here, "plan.md", "# Plan\n").ID
	openOnDocument := func(question string) string {
		t.Helper()
		opened := apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{"question": question, "asked_of": "alice"}, "alice")
		return apitest.DecodeBody[model.Ask](t, opened).ID
	}
	onIssue := []string{
		testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which day?"),
		testserver.OpenAskAs(t, world.Handler, world.Issue, session, "Which hour?"),
	}
	onDocument := []string{openOnDocument("Which colour?"), openOnDocument("Which size?")}
	for _, answered := range []string{onIssue[1], onDocument[1]} {
		apitest.AnswerAskV2(t, world.Handler, answered, "alice", map[string]any{"text": "The second."})
	}
	apitest.SeedExec(t, deps.Store, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, world.Issue)
	testserver.SeedMember(t, deps.Store, deps, inside, "restricted", here)
	testserver.SeedMember(t, deps.Store, deps, outside, "restricted", elsewhere)
	token := testserver.PersonalTokenOwnedBy(t, deps.Store, tokenOnly, model.ScopePerson)

	read := func(t *testing.T, target, login string) *httptest.ResponseRecorder {
		t.Helper()
		if login != tokenOnly {
			return apitest.DispatchRequest(t, world.Handler, http.MethodGet, target, nil, login)
		}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		answer := httptest.NewRecorder()
		world.Handler.ServeHTTP(answer, request)
		return answer
	}
	inOrder := func(t *testing.T, target, login string) []string {
		t.Helper()
		answer := read(t, target, login)
		apitest.RequireTaken(t, "GET "+target+" as "+login, answer, http.StatusOK)
		page, ids := apitest.DecodeBody[askroutes.AskListV2](t, answer), []string{}
		for _, ask := range page.Items {
			ids = append(ids, ask.ID)
		}
		if page.Total != len(ids) {
			t.Errorf("GET %s as %s counts %d asks and holds %d", target, login, page.Total, len(ids))
		}
		return ids
	}
	file := apitest.AsOfUpload(t, world.Handler, "/api/v1/projects/"+here, "numbers.csv", "day,hour\n1,2\n").ID
	onFile := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+file+"/asks",
		map[string]any{"question": "Which column?", "asked_of": "alice"}, "alice")).ID
	if own, listed := inOrder(t, "/api/v2/artifacts/"+file+"/asks", "alice"), inOrder(t, "/api/v2/asks?artifact="+file, "alice"); !slices.Equal(own, []string{onFile}) || !slices.Equal(listed, own) {
		t.Errorf("artifact= lists %v of a file of the project, and its own list %v, want %s", listed, own, onFile)
	}
	uploaded := apitest.MultipartRequest(t, world.Handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
	apitest.RequireTaken(t, "a picture for the agent's conversation", uploaded, http.StatusCreated)
	ofConversation := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.ID
	apitest.RequireRefused(t, read(t, "/api/v2/asks?artifact="+ofConversation, "alice"), http.StatusBadRequest, "ARTIFACT_AGENT_OWNED")
	places := []struct {
		filter, own, missing, code string
		asks                       []string
	}{
		{"issue=" + world.Issue, "/api/v2/issues/" + world.Issue + "/asks", "issue=" + here + "-9999", "ISSUE_NOT_FOUND", onIssue},
		{"artifact=" + document, "/api/v2/artifacts/" + document + "/asks", "artifact=" + apitest.MissingDocument, "ARTIFACT_NOT_FOUND", onDocument},
	}
	requireSame := func(t *testing.T, readers ...string) {
		t.Helper()
		for _, place := range places {
			for state, want := range map[string][]string{"": place.asks, "all": place.asks, "open": place.asks[:1], "answered": place.asks[1:], "resolved": {}} {
				query := ""
				if state != "" {
					query = "state=" + state
				}
				for _, login := range readers {
					own := inOrder(t, place.own+"?"+query, login)
					if listed := inOrder(t, "/api/v2/asks?"+place.filter+"&"+query, login); !slices.Equal(listed, want) || !slices.Equal(own, want) {
						t.Errorf("?%s&%s lists %v to %s, and its own list %v, want %v", place.filter, query, listed, login, own, want)
					}
				}
			}
			for _, login := range append(readers, outside) {
				apitest.RequireRefused(t, read(t, "/api/v2/asks?"+place.missing, login), http.StatusNotFound, place.code)
			}
		}
	}
	t.Run("while no project is private", func(t *testing.T) { requireSame(t, "alice", inside, tokenOnly) })
	testserver.MakeProjectPrivate(t, deps.Store, deps, here)
	t.Run("while the project is private", func(t *testing.T) {
		requireSame(t, inside)
		for _, place := range places {
			for _, login := range []string{outside, tokenOnly} {
				apitest.RequireRefused(t, read(t, "/api/v2/asks?"+place.filter, login), http.StatusNotFound, place.code)
			}
		}
	})
	t.Run("what the filters do not take together", func(t *testing.T) {
		for query, names := range map[string][]string{
			"issue=" + world.Issue + "&artifact=" + document:     {"issue", "artifact"},
			"issue=" + world.Issue + "&source=ask:" + onIssue[0]: {"source"},
			"artifact=" + document + "&sort=priority":            {"sort"},
		} {
			apitest.RequireRefused(t, read(t, "/api/v2/asks?"+query, "alice"), http.StatusBadRequest, "INVALID_QUERY", names...)
		}
	})
}

// TestTheListOfAsksKeepsTheQuestionsThatADocumentCopied uploads a copy of a spec to its issue. artifact= with
// the copy lists the spec's question, as document= of the issue's old list does, and leaves out another one.
func TestTheListOfAsksKeepsTheQuestionsThatADocumentCopied(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Copied block", "Context\n\n"+apitest.WaveAsk)
	wave := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	testserver.OpenAskAs(t, handler, issue.Key, "ses_dadadadadada", "Is it about the issue?")
	uploaded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "record.md", "content": testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID),
	})
	apitest.RequireTaken(t, "upload the copy", uploaded, http.StatusCreated)
	copied := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its source", apitest.Contains(`copied_from="`+wave+`"`), nil)
	testserver.AwaitSettled(t, database, copied)
	old := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all&document="+copied, nil, "alice")
	apitest.RequireTaken(t, "document= of the old list", old, http.StatusOK)
	now := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?artifact="+copied, nil, "alice")
	apitest.RequireTaken(t, "artifact=", now, http.StatusOK)
	was := []string{}
	for _, ask := range apitest.DecodeBody[[]model.Ask](t, old) {
		was = append(was, ask.ID)
	}
	if listed := idsOfAsks(apitest.DecodeBody[askroutes.AskListV2](t, now)); !slices.Equal(was, []string{wave}) || !slices.Equal(listed, was) {
		t.Errorf("artifact= lists %v of a copy, and document= of the old list %v, want %s", listed, was, wave)
	}
}
