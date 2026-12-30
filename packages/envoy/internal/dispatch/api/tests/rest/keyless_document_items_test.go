//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAnItemOfADocumentWithoutKeysNamesItsProject writes on a document that the key fill has not reached. No fill adds
// a project to a graph node, so the write must take it from the document and not from the document's keys.
func TestAnItemOfADocumentWithoutKeysNamesItsProject(t *testing.T) {
	t.Parallel()
	const session = "answers-on-a-document-without-keys"
	handler, database := testserver.NewTargetedMessageHandler(t, failingSendListener(t, session))
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	path := "/api/v1/artifacts/" + document.ID
	mention := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, path+"/comments", map[string]any{
		"body": "Does this still hold?", "mentions": []map[string]string{{"target": "session:" + session}},
	}, "alice"))
	testserver.SettledCommentDeliveries(t, database, mention.ID)
	for _, item := range []struct {
		name, kind string
		write      func() *httptest.ResponseRecorder
	}{
		{"question", "ask", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, path+"/asks", map[string]any{"question": "Which part comes first?"}, "alice")
		}},
		{"comment", "comment", func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, path+"/comments", map[string]any{"body": "The first part holds."}, "alice")
		}},
		{"answer to a mention", "comment", func() *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mention.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "It holds.",
			})
		}},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update artifacts set subject_project = null, owner = null, parties = null where id = $1`, document.ID)
			return err
		}); err != nil {
			t.Fatalf("take the document's keys away: %v", err)
		}
		written := item.write()
		if written.Code != http.StatusCreated {
			t.Fatalf("write the %s: status=%d body=%s", item.name, written.Code, written.Body.String())
		}
		id := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, written).ID
		var project string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from graph_nodes where kind = $1 and id = $2`,
			item.kind, id).Scan(&project); err != nil || project != "CORE" {
			t.Errorf("the node of the %s names the project %q (%v), want CORE", item.name, project, err)
		}
	}
}
