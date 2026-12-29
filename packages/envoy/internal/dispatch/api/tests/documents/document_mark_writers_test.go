//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAnOpenDocumentNamesNoAgentWhoWroteBesideIt reads what every open editor receives, the marks in the text and the
// record beside each comment. All readers get the same bytes, so nothing in them can be hidden from one of them.
func TestAnOpenDocumentNamesNoAgentWhoWroteBesideIt(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{BrowserPeers: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two kinds of writers", "The quick brown fox")
	path := "/api/v1/issues/" + issue.Key
	const person, agent = "user:alice", "unknown"
	byPerson := func(route string, body map[string]any) string {
		t.Helper()
		return testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, path+route, body, "alice"))
	}
	byAgent := func(route string, body map[string]any) string {
		t.Helper()
		body["actor"] = apitest.SessionActor()
		return testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, path+route, body))
	}
	quote := func(word string) map[string]any { return map[string]any{"artifact": "spec", "quote": word} }

	agentsComment := byAgent("/comments", map[string]any{"body": "Which brown?", "anchor": quote("brown")})
	byPerson("/comments", map[string]any{"body": "This one.", "reply_to": agentsComment})
	personsComment := byPerson("/comments", map[string]any{"body": "How quick?", "anchor": quote("quick")})
	byAgent("/comments", map[string]any{"body": "Very.", "reply_to": personsComment})
	agentsSuggestion := byAgent("/comments", map[string]any{
		"body": "Another animal.", "anchor": quote("fox"), "suggestion": map[string]string{"replace_with": "cat"},
	})
	agentsAsk := byAgent("/asks", map[string]any{"question": "Which one?", "anchor": quote("The")})

	peer := apitest.ConnectBrowserPeer(t, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	tree, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []struct {
		name    string
		kind    docs.MarkKind
		id, by  string
		replies []string
	}{
		{"an agent's comment", docs.MarkComment, agentsComment, agent, []string{person}},
		{"a person's comment", docs.MarkComment, personsComment, person, []string{agent}},
		{"an agent's suggestion", docs.MarkSuggestion, agentsSuggestion, agent, []string{}},
		{"an agent's question", docs.MarkAsk, agentsAsk, agent, nil},
	} {
		attrs, found := pmdoc.FindMarkAttrs(tree, string(mark.kind), mark.id)
		if !found || attrs.By().Value() != mark.by {
			t.Errorf("the mark of %s: found %t, by %q, want by %q", mark.name, found, attrs.By().Value(), mark.by)
		}
		if mark.replies == nil {
			continue
		}
		value, _ := peer.Doc.GetMap("marks").Get(mark.id)
		record, _ := value.(map[string]any)
		replies, _ := record["replies"].([]any)
		if record["by"] != mark.by || len(replies) != len(mark.replies) {
			t.Errorf("the record of %s = %#v, want it by %q with %d replies", mark.name, record, mark.by, len(mark.replies))
			continue
		}
		for index, by := range mark.replies {
			if reply, _ := replies[index].(map[string]any); reply["by"] != by {
				t.Errorf("reply %d to %s = %#v, want it by %q", index, mark.name, reply, by)
			}
		}
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, path+"/comments?artifact="+issue.PrimaryArtifactID, nil, "alice")
	apitest.RequireTaken(t, "list the document's comments", listed, http.StatusOK)
	comments := apitest.DecodeBody[[]model.Comment](t, listed)
	id := apitest.SessionActor()["id"].(string)
	for _, comment := range []string{agentsComment, agentsSuggestion} {
		if !slices.ContainsFunc(comments, func(listed model.Comment) bool {
			return listed.ID == comment && listed.Author.Kind == "session" && listed.Author.ID == id
		}) {
			t.Errorf("the comment %s does not name its writer %s to a reader who sees the agent: %s", comment, id, listed.Body)
		}
	}

	sent := crdt.EncodeStateAsUpdateV1(peer.Doc, nil)
	if !bytes.Contains(sent, []byte(person)) {
		t.Error("the document's bytes do not hold the person's id, so the search in them proves nothing")
	}
	if bytes.Contains(sent, []byte(id)) {
		t.Errorf("the document's bytes hold the agent's id %s", id)
	}
}

// TestARecordOfAnEarlierBuildLosesItsAgentAtTheNextWriteOfTheComment starts from a record that names the agent, as an
// earlier build stored it, because documents hold such records for as long as nobody writes on their comments.
func TestARecordOfAnEarlierBuildLosesItsAgentAtTheNextWriteOfTheComment(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An earlier build's records", "The quick brown fox")
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	const agent = "session:session-0123456789abcdef"
	writers := func(id string) []string {
		t.Helper()
		record := apitest.LoadMarkProjection(t, database, issue.PrimaryArtifactID, id)
		by, _ := record["by"].(string)
		names := []string{by}
		replies, _ := record["replies"].([]any)
		for _, reply := range replies {
			held, _ := reply.(map[string]any)
			by, _ := held["by"].(string)
			names = append(names, by)
		}
		return names
	}
	for _, write := range []struct {
		name, word string
		do         func(comment string) *httptest.ResponseRecorder
		status     int
		want       []string
	}{
		{"a reply", "brown", func(comment string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, comments, map[string]any{"body": "This one.", "reply_to": comment}, "alice")
		}, http.StatusCreated, []string{"unknown", "unknown", "user:alice"}},
		{"a resolve", "quick", func(comment string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, "alice")
		}, http.StatusOK, []string{"unknown", "unknown"}},
	} {
		id := testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
			"body": "Which " + write.word + "?", "anchor": map[string]any{"artifact": "spec", "quote": write.word}, "actor": apitest.SessionActor(),
		}))
		testserver.CreatedID(t, apitest.SessionRequest(t, handler, http.MethodPost, comments, map[string]any{
			"body": "Any " + write.word + " will do.", "reply_to": id, "actor": apitest.SessionActor(),
		}))
		storeMarkRecord(t, database, deps.Docs, issue.PrimaryArtifactID, id, docs.MarkRecord{
			Kind: "comment", By: agent, CreatedAt: "2026-12-01T00:00:00Z", Text: "Which " + write.word + "?",
			Replies: []docs.MarkReply{{By: agent, Text: "Any " + write.word + " will do.", At: "2026-12-01T00:01:00Z"}},
		})
		if named := writers(id); !slices.Equal(named, []string{agent, agent}) {
			t.Fatalf("before %s, the earlier build's record is by %q, want the agent in both places", write.name, named)
		}
		apitest.RequireTaken(t, write.name, write.do(id), write.status)
		if named := writers(id); !slices.Equal(named, write.want) {
			t.Errorf("after %s, the record is by %q, want %q", write.name, named, write.want)
		}
	}
}

func storeMarkRecord(t *testing.T, database *store.Store, documents docs.API, artifactID, markID string, record docs.MarkRecord) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the record's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	if err := documents.ProjectMark(joined, artifactID, markID, record, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("store the record of %s: %v", markID, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the record of %s: %v", markID, err)
	}
}
