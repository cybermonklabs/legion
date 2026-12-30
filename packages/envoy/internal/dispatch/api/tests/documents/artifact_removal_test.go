//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deletedMark(t *testing.T, database *store.Store, artifactID string) (*time.Time, *model.Actor) {
	t.Helper()
	var at *time.Time
	var by []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select d.deleted_at, d.deleted_by from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1`, artifactID).Scan(&at, &by); err != nil {
		t.Fatalf("read the mark of %s: %v", artifactID, err)
	}
	deletedAt, deletedBy, err := model.DeletedPostMark(at, by)
	if err != nil {
		t.Fatalf("decode the mark of %s: %v", artifactID, err)
	}
	return deletedAt, deletedBy
}

func requireDeletedBy(t *testing.T, database *store.Store, artifactID, kind, id string) {
	t.Helper()
	at, by := deletedMark(t, database, artifactID)
	if at == nil || by == nil || by.Kind != kind || by.ID != id {
		t.Fatalf("the mark of %s is at %v by %+v, want it deleted by %s %s", artifactID, at, by, kind, id)
	}
}

func documentAppendCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var appends int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&appends); err != nil {
		t.Fatalf("count the document's stored appends: %v", err)
	}
	return appends
}

// TestTheTextReadsAnswerTheDocumentsCountOfDeletes: each text route answers delete_count beside
// the markdown: 0 for a document never deleted - the member is there, not omitted - and, for a
// document a database holds marked by a build of the marked delete, the count its row of
// artifact_deletions holds, which is how many times that build deleted it. No route of this build
// raises it, so a page of this build keeps every edit it saved (pending-edits' count rule).
func TestTheTextReadsAnswerTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	live := apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nWritten in.\n").Artifact
	untouched := apitest.EmptyDocument(t, handler, issue, "Scratch notes")
	requireCount := func(document model.Artifact, want string) {
		t.Helper()
		for _, route := range []string{
			"/api/v1/artifacts/" + document.ID + "/text",
			owner + "/artifacts/" + document.Slug + "/text",
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", route, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			if got := string(answer["delete_count"]); got != want {
				t.Fatalf("%s answered delete_count %q, want %s: %s", route, got, want, response.Body.String())
			}
		}
	}

	requireCount(live, "0")
	if response := apitest.RemoveDocument(t, handler, live.ID); response.Code != http.StatusConflict {
		t.Fatalf("remove the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+live.ID+"/restores", nil, "alice"); response.Code != http.StatusConflict {
		t.Fatalf("restore the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	requireCount(live, "0")
	requireCount(untouched, "0")

	apitest.MarkDeleted(t, database, live.ID, 2)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, live.ID); err != nil {
		t.Fatalf("clear the mark as a restore of that build cleared it: %v", err)
	}
	requireCount(live, "2")
}

// A browser can cache a 410 indefinitely unless the server prohibits it.
func TestADeletedDocumentsRefusalNamesWhoAndWhen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 14, 23, 32, 0, time.UTC)
	document := model.Artifact{ID: "0193b4c2-7d1e-7a00-8000-000000000001", Slug: "design-md", Name: "design.md", Kind: "doc", Project: "NAME"}
	if refusal := core.ArtifactDeletedErrorForTest(document); refusal != nil {
		t.Fatalf("the refusal of a live document = %v, want none", refusal)
	}
	document.DeletedAt, document.DeletedBy = &at, &model.Actor{Kind: "session", ID: "ses-other"}
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+document.ID, nil),
		core.ArtifactDeletedErrorForTest(document))
	body := apitest.DecodeBody[struct {
		Code      string      `json:"code"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
		Error     string      `json:"error"`
	}](t, response)
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.V1Name() || !body.DeletedAt.Equal(at) ||
		body.DeletedBy.Kind != "session" || body.DeletedBy.ID != "ses-other" {
		t.Fatalf("the refusal answered %d %s, want 410 ARTIFACT_DELETED with the mark", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the refusal's Cache-Control = %q, want no-store", got)
	}
	for _, mark := range []string{document.Name, "ses-other", at.Format(time.RFC3339)} {
		if !strings.Contains(body.Error, mark) {
			t.Errorf("the refusal's message %q does not name %q", body.Error, mark)
		}
	}
	apitest.CheckDocumentFlagInRefusal(t, "read a marked document with restore disabled", body.Error, "NAME")
}

func requireLive(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if at, by := deletedMark(t, database, artifactID); at != nil || by != nil {
		t.Fatalf("the mark of %s is at %v by %+v, want the document live", artifactID, at, by)
	}
}

type documentMarkEvent struct {
	IssueKey   *string
	ArtifactID *string
	Actor      model.Actor
	Payload    json.RawMessage
}

func documentMarkEvents(t *testing.T, database *store.Store, eventType, artifactID string) []documentMarkEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, artifact_id::text, actor, payload from events
		where type = $1 and payload->'artifact'->>'id' = $2 order by id
	`, eventType, artifactID)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, artifactID, err)
	}
	defer rows.Close()
	var events []documentMarkEvent
	for rows.Next() {
		var event documentMarkEvent
		var actor []byte
		if err := rows.Scan(&event.IssueKey, &event.ArtifactID, &actor, &event.Payload); err != nil {
			t.Fatalf("read a %s event of %s: %v", eventType, artifactID, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of a %s event of %s: %v", eventType, artifactID, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, artifactID, err)
	}
	return events
}

// requireDeleteCheckAsCall asks the capability check whether token may delete the document id
// names, then sends that DELETE /api/v2/artifacts/{id}, and requires the step to answer as the
// call answered.
func requireDeleteCheckAsCall(t *testing.T, rig *testserver.BrokerTokenRig, caller *testserver.BrokerCaller, token, what, id string) (apitest.CapabilityStepForTest, *httptest.ResponseRecorder) {
	t.Helper()
	return requireNamedDeleteCheckAsCall(t, rig, caller, token, what, map[string]string{"artifact": id}, id)
}

func requireNamedDeleteCheckAsCall(t *testing.T, rig *testserver.BrokerTokenRig, caller *testserver.BrokerCaller, token, what string, targets map[string]string, id string) (apitest.CapabilityStepForTest, *httptest.ResponseRecorder) {
	t.Helper()
	asked := rig.Serve(caller.Presenting(t, http.MethodPost, apitest.CapabilityChecksPath, token,
		map[string]any{"command": "dispatch_artifact_delete", "targets": targets}))
	if asked.Code != http.StatusOK {
		t.Fatalf("%s: the capability check answered %d %s, want 200", what, asked.Code, asked.Body)
	}
	step := apitest.OneStep(t, what, apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, asked))
	response := rig.Serve(caller.Presenting(t, http.MethodDelete, "/api/v2/artifacts/"+id, token, nil))
	call := apitest.CallResult{Status: response.Code, Body: response.Body.String()}
	if response.Code >= http.StatusBadRequest {
		call.Code, _ = testserver.RefusalOf(t, response)
	}
	apitest.RequireStepAsCall(t, what, step, call, apitest.MatrixWant{})
	return step, response
}

func TestTheDeleteTakesEveryWriterOfTheProject(t *testing.T) {
	t.Parallel()
	flag := apitest.DocumentDeleteOn(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	open := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Documents every writer deletes", "The spec.\n").Key
	closed := apitest.IssueIn(t, rig.Handler, apitest.BrokerTestProject, "A closed issue's documents")
	caller := testserver.NewBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.Broker.Says(sessionToken, apitest.LiveNamedToken(caller.Jkt))

	writers := []struct {
		name, kind, id string
		send           func(*testing.T, string, string) *httptest.ResponseRecorder
	}{
		{"shared agent token", "session", apitest.SessionActor()["id"].(string), func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, rig.Handler, method, path, map[string]any{"actor": apitest.SessionActor()})
		}},
		{"broker token", "session", apitest.BrokerTestSession, func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, sessionToken, nil))
		}},
		{"person", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, nil, "alice")
		}},
	}
	closedDocuments := make([]string, len(writers))
	for i := range closedDocuments {
		closedDocuments[i] = apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+closed, fmt.Sprintf("closed-%d.md", i), "# Closed\n\nWritten in.\n").Artifact.ID
	}
	apitest.CloseIssue(t, rig.Handler, closed)

	for i, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			suffix := strconv.Itoa(i)
			writtenOpen := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "open-"+suffix+".md", "# Open\n\nWritten in.\n").Artifact
			writtenProject := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "written-"+suffix+".md", "# Written\n\nWritten in.\n")
			empty := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects/"+apitest.BrokerTestProject+"/artifacts",
				map[string]any{"name": "Untouched " + suffix}, "alice")
			if empty.Code != http.StatusCreated {
				t.Fatalf("create empty project document: status=%d body=%s", empty.Code, empty.Body.String())
			}
			emptyProject := apitest.DecodeBody[apitest.UploadedArtifact](t, empty).Artifact
			for _, row := range []struct{ id, version string }{
				{writtenOpen.ID, "v1"}, {closedDocuments[i], "v2"}, {writtenProject.ID, "v1"}, {emptyProject.ID, "v2"},
			} {
				response := writer.send(t, http.MethodDelete, "/api/"+row.version+"/artifacts/"+row.id)
				if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
					t.Fatalf("delete %s at %s: status=%d body=%s, want 204 and no body", row.id, row.version, response.Code, response.Body.String())
				}
				requireDeletedBy(t, rig.Database, row.id, writer.kind, writer.id)
			}
		})
	}

	readOnly := testserver.NewBrokerCaller(t)
	const readOnlyName = "a-read-only-token"
	rig.Broker.Says(readOnlyName, apitest.ReadOnlyToken(readOnly.Jkt))
	readOnlyDoc := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "read-only.md", "# Kept\n\nWritten in.\n").Artifact
	private := apitest.CreateInteractionIssue(t, rig.Handler, "PRV", "A private project's issue", "The spec.\n").Key
	privateDoc := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+private, "private.md", "# Private\n\nWritten in.\n").Artifact
	apitest.SeedExec(t, rig.Database, "the other project made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRV'`)
	for _, row := range []struct {
		caller          *testserver.BrokerCaller
		token, id, code string
	}{
		{readOnly, readOnlyName, readOnlyDoc.ID, "READ_ONLY_TOKEN"},
		{caller, sessionToken, privateDoc.ID, "PROJECT_SCOPE"},
	} {
		for _, version := range []string{"v1", "v2"} {
			base := "/api/" + version + "/artifacts/" + row.id
			for _, write := range []struct{ method, path string }{{http.MethodDelete, base}, {http.MethodPost, base + "/restores"}} {
				response := rig.Serve(row.caller.Presenting(t, write.method, write.path, row.token, nil))
				apitest.ExpectRefusal(t, write.method+" "+write.path, response, http.StatusForbidden, row.code)
				requireLive(t, rig.Database, row.id)
			}
		}
	}
	unselected := apitest.CreateInteractionIssue(t, rig.Handler, "UNSEL", "A visible project excluded by the flag", "The spec.\n").Key
	visibleDoc := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+unselected, "visible.md", "# Visible\n\nWritten in.\n").Artifact
	if err := os.WriteFile(flag, []byte("project:"+apitest.BrokerTestProject+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, document := range []model.Artifact{visibleDoc, privateDoc} {
			outside := "/api/" + version + "/artifacts/" + document.ID
			response := rig.Serve(caller.Presenting(t, http.MethodDelete, outside, sessionToken, nil))
			apitest.ExpectRefusal(t, "delete outside the selected project", response, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
			requireLive(t, rig.Database, document.ID)
		}

		document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, version+"-selected.md", "# Selected\n\nWritten in.\n").Artifact
		inside := "/api/" + version + "/artifacts/" + document.ID[:24]
		response := rig.Serve(caller.Presenting(t, http.MethodDelete, inside, sessionToken, nil))
		if response.Code != http.StatusNoContent {
			t.Fatalf("delete a written document by prefix in the selected project: status=%d body=%s, want 204", response.Code, response.Body.String())
		}
		requireDeletedBy(t, rig.Database, document.ID, "session", apitest.BrokerTestSession)
	}
	outside, _ := requireDeleteCheckAsCall(t, rig, caller, sessionToken, "the check about a document outside the selected project", visibleDoc.ID)
	if outside.Verdict != "denied" || outside.Code != "OAUTH_SCOPE_REQUIRED" {
		t.Errorf("the check about a document outside the selected project: the step is %+v, want denied OAUTH_SCOPE_REQUIRED", outside)
	}
	requireLive(t, rig.Database, visibleDoc.ID)
	checked := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "checked-selected.md", "# Selected\n\nWritten in.\n").Artifact
	inside, deleted := requireDeleteCheckAsCall(t, rig, caller, sessionToken, "the check about a document in the selected project", checked.ID)
	if inside.Verdict != "allowed" || deleted.Code != http.StatusNoContent {
		t.Errorf("the check about a document in the selected project: the step is %+v and the call answered %d %s, want allowed and 204",
			inside, deleted.Code, deleted.Body)
	}
	requireDeletedBy(t, rig.Database, checked.ID, "session", apitest.BrokerTestSession)
	named := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "named-selected.md", "# Selected\n\nWritten in.\n").Artifact
	for _, row := range []struct {
		name, issue   string
		document      model.Artifact
		verdict, code string
	}{
		{"by issue and slug outside the selected project", unselected, visibleDoc, "denied", "OAUTH_SCOPE_REQUIRED"},
		{"by issue and slug in the selected project", open, named, "allowed", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			targets := map[string]string{"issue": row.issue, "artifact": row.document.Slug}
			step, response := requireNamedDeleteCheckAsCall(t, rig, caller, sessionToken, "the check "+row.name, targets, row.document.ID)
			if step.Verdict != row.verdict || step.Code != row.code {
				t.Errorf("the check %s: the step is %+v and the call answered %d %s, want %s %s",
					row.name, step, response.Code, response.Body, row.verdict, row.code)
			}
		})
	}
	requireLive(t, rig.Database, visibleDoc.ID)
	requireDeletedBy(t, rig.Database, named.ID, "session", apitest.BrokerTestSession)
	if err := os.WriteFile(flag, []byte("project:PRV\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const missingID = "a8016f9d-9177-48bd-8746-39913e73c001"
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where id = $1`, missingID); rows != 0 {
		t.Fatal("NORESULT: the missing-document control names a stored artifact")
	}
	for _, version := range []string{"v1", "v2"} {
		send := func(id string) *httptest.ResponseRecorder {
			path := "/api/" + version + "/artifacts/" + id
			return rig.Serve(caller.Presenting(t, http.MethodDelete, path, sessionToken, nil))
		}
		missing := send(missingID)
		apitest.ExpectRefusal(t, "a missing document", missing, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
		for _, id := range []string{privateDoc.ID, privateDoc.ID[:24]} {
			hidden := send(id)
			if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
				t.Fatalf("hidden %s document %s answered %d %s, missing answered %d %s",
					version, id, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	requireLive(t, rig.Database, privateDoc.ID)
	if err := os.WriteFile(flag, []byte("off\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+open, "checked-off.md", "# Kept\n\nWritten in.\n").Artifact
	off, _ := requireDeleteCheckAsCall(t, rig, caller, sessionToken, "the check with the flag off", kept.ID)
	if off.Verdict != "denied" || off.Code != "OAUTH_SCOPE_REQUIRED" {
		t.Errorf("the check with the flag off: the step is %+v, want denied OAUTH_SCOPE_REQUIRED", off)
	}
	requireLive(t, rig.Database, kept.ID)
}

func TestMarkedDeleteListsTheMissingActorRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "DACT", "A shared token omits its actor", "The spec.\n")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "design.md", "# Design\n\nWritten in.\n").Artifact
	const route = "/api/v2/artifacts/{id}"
	response := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, map[string]any{}, "agent-token")
	apitest.ExpectRefusal(t, "delete by a shared token with no actor", response, http.StatusBadRequest, "ACTOR_KIND")
	requireLive(t, database, document.ID)

	code, _ := testserver.RefusalOf(t, response)
	_, published := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	if status := published.Paths[route]["delete"].RefusalCodes[code]; status != float64(response.Code) {
		t.Fatalf("%s answered %d %s, but OpenAPI lists %v", route, response.Code, code, status)
	}
}

func TestTheDeleteAndTheRestoreRecordTheirActor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Who deletes a document", "The spec.\n").Key
	caller := testserver.NewBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.Broker.Says(sessionToken, apitest.LiveNamedToken(caller.Jkt))
	other := map[string]any{"kind": "session", "id": "ses-other"}

	for i, writer := range []struct {
		name, kind, id string
		send           func(*testing.T, string, string) *httptest.ResponseRecorder
	}{
		{"broker token without a body", "session", apitest.BrokerTestSession, func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, sessionToken, nil))
		}},
		{"shared agent token naming another session", "session", "ses-other", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, rig.Handler, method, path, map[string]any{"actor": other})
		}},
		{"person without a body", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, nil, "alice")
		}},
		{"person naming an actor", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, map[string]any{"actor": other}, "alice")
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, fmt.Sprintf("notes-%d.md", i), "# Notes\n\nWritten in.\n").Artifact
			path := "/api/v1/artifacts/" + document.ID
			if deleted := writer.send(t, http.MethodDelete, path); deleted.Code != http.StatusNoContent {
				t.Fatalf("delete: status=%d body=%s, want 204", deleted.Code, deleted.Body.String())
			}
			requireDeletedBy(t, rig.Database, document.ID, writer.kind, writer.id)
			restored := writer.send(t, http.MethodPost, path+"/restores")
			if answer := apitest.DecodeBody[model.Artifact](t, restored); restored.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil || answer.DeletedBy != nil {
				t.Fatalf("restore: status=%d body=%s, want 200 with the document live", restored.Code, restored.Body.String())
			}
			requireLive(t, rig.Database, document.ID)
			for _, eventType := range []string{"artifact.removed", "artifact.restored"} {
				events := documentMarkEvents(t, rig.Database, eventType, document.ID)
				if len(events) != 1 || events[0].Actor.Kind != writer.kind || events[0].Actor.ID != writer.id ||
					events[0].IssueKey == nil || *events[0].IssueKey != issue || events[0].ArtifactID != nil {
					t.Fatalf("%s events of %s: %+v, want one on %s by %s %s", eventType, document.ID, events, issue, writer.kind, writer.id)
				}
			}
		})
	}
}

func documentRowCounts(t *testing.T, database *store.Store, artifactID, refKey string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, read := range []struct{ what, query, arg string }{
		{"versions", `select count(*) from artifact_versions where artifact_id = $1::uuid`, artifactID},
		{"stored updates", `select count(*) from doc_updates where artifact_id = $1::uuid`, artifactID},
		{"comments", `select count(*) from comments where artifact_id::text = $1 or anchor->>'artifact_id' = $1`, artifactID},
		{"asks", `select count(*) from asks where artifact_id::text = $1 or block_artifact_id::text = $1`, artifactID},
		{"reviews", `select count(*) from artifact_reviews where artifact_id = $1::uuid`, artifactID},
		{"check results", `select count(*) from check_results where check_artifact_id = $1::uuid`, artifactID},
		{"read marks", `select count(*) from user_document_reads where artifact_id = $1::uuid`, artifactID},
		{"links to it", `select count(*) from block_refs where to_kind = 'artifact' and to_id = $1`, refKey},
		{"links from it", `select count(*) from block_refs where artifact_id = $1::uuid`, artifactID},
	} {
		var count int
		if err := database.Pool.QueryRow(t.Context(), read.query, read.arg).Scan(&count); err != nil {
			t.Fatalf("count the %s of %s: %v", read.what, artifactID, err)
		}
		counts[read.what] = count
	}
	return counts
}

func TestTheDeleteKeepsTheRowsAndMarksThem(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle:               time.Hour,
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "A document whose rows stay", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nThe first version. See dispatch://"+issue+".\n")
	document := apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nThe second version. See dispatch://"+issue+".\n").Artifact
	apitest.SeedExec(t, database, "a comment anchored in the document", `
		insert into comments (issue_key, author, body, anchor)
		values ($1, '{"kind":"user","id":"alice"}', 'A remark on the design.', jsonb_build_object('artifact_id', $2::text))
	`, issue, document.ID)
	apitest.SeedExec(t, database, "a resolved ask without an opened event", `
		insert into asks (issue_key, author, question, block_artifact_id, block_id, state, resolution)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1', 'resolved',
			'{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-11-30T00:00:00Z"}')
	`, issue, document.ID)
	apitest.SeedExec(t, database, "a review of the document", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, 2, 'approved', '{"kind":"user","id":"alice"}')
	`, document.ID)
	apitest.SeedExec(t, database, "a check result naming the document", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		                           check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'c-delete', 2, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
		        '{"kind":"user","id":"alice"}')
	`, issue, document.ID)
	if marked := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/documents/"+document.ID+"/read",
		map[string]any{"version": 2}, "alice"); marked.Code != http.StatusOK && marked.Code != http.StatusNoContent {
		t.Fatalf("mark the document read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	apitest.UploadDocument(t, handler, owner, "links.md", "# Links\n\nThe design is at dispatch://"+issue+"/artifact/"+document.Slug+".\n")
	if edit := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Stored before the delete."}},
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit design.md: status=%d body=%s", edit.Code, edit.Body.String())
	}
	before := documentRowCounts(t, database, document.ID, document.RefKey)
	for what, count := range before {
		if count == 0 {
			t.Fatalf("the document holds no %s before its delete: %v", what, before)
		}
	}

	apitest.RemovedDocument(t, handler, document.ID)

	if after := documentRowCounts(t, database, document.ID, document.RefKey); !maps.Equal(before, after) {
		t.Fatalf("the delete changed what the tables hold of the document: before %v, after %v", before, after)
	}
	at, by := deletedMark(t, database, document.ID)
	if at == nil || by == nil || by.Kind != "user" || by.ID != "alice" || time.Since(*at) > time.Hour {
		t.Fatalf("the document's row is marked at %v by %+v, want it marked now by alice", at, by)
	}
	removals := documentMarkEvents(t, database, "artifact.removed", document.ID)
	if len(removals) != 1 || removals[0].IssueKey == nil || *removals[0].IssueKey != issue || removals[0].ArtifactID != nil {
		t.Fatalf("the artifact.removed events of the document are %+v, want one on the issue's history", removals)
	}
	var payload struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}
	if err := json.Unmarshal(removals[0].Payload, &payload); err != nil {
		t.Fatalf("decode the artifact.removed payload %s: %v", removals[0].Payload, err)
	}
	if string(payload.Artifact["id"]) != `"`+document.ID+`"` || string(payload.Artifact["slug"]) != `"`+document.Slug+`"` ||
		payload.Artifact["deleted_at"] != nil || payload.Artifact["deleted_by"] != nil {
		t.Fatalf("the artifact.removed payload is %s, want the document as it stood, with no mark", removals[0].Payload)
	}

	project := testserver.CreateProjectDocument(t, handler, "KEEP", "runbook.md", "# Runbook\n\nWritten in.\n")
	apitest.RemovedDocument(t, handler, project.ID)
	requireDeletedBy(t, database, project.ID, "user", "alice")
	owned := documentMarkEvents(t, database, "artifact.removed", project.ID)
	if len(owned) != 1 || owned[0].IssueKey != nil || owned[0].ArtifactID == nil || *owned[0].ArtifactID != project.ID {
		t.Fatalf("the artifact.removed events of the project's document are %+v, want one of the document's own", owned)
	}
}

func TestTheDeleteRefusesThePrimaryAndARoleDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "KEPT", "Documents the issue keeps", "The spec.\n")
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nBuild it.\n").Artifact
	for _, id := range []string{issue.PrimaryArtifactID, plan.ID} {
		for _, version := range []string{"v1", "v2"} {
			response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+id, nil, "alice")
			apitest.ExpectRefusal(t, "delete protected document "+id, response, http.StatusConflict, "ARTIFACT_NOT_DELETABLE")
		}
		requireLive(t, database, id)
		if events := documentMarkEvents(t, database, "artifact.removed", id); len(events) != 0 {
			t.Fatalf("refused delete of %s appended %+v", id, events)
		}
	}
}

func TestFlagOffKeepsRemovalOfAnUntouchedLegacyRoleDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	project := "LROLE"
	apitest.CreateReferenceAPIProject(t, handler, project)

	untouched := apitest.EmptyDocument(t, handler, apitest.IssueIn(t, handler, project, "Untouched legacy plan"), "Notes.md")
	touched := apitest.UploadDocument(t, handler, "/api/v1/issues/"+apitest.IssueIn(t, handler, project, "Written legacy plan"), "Notes.md", "# Plan\n\nWritten before delete.\n").Artifact
	for _, document := range []model.Artifact{untouched, touched} {
		apitest.SeedExec(t, database, "a document from before roles", `update artifacts set role = null, slug = 'plan-md', name = 'plan.md' where id = $1`, document.ID)
	}

	path := "/api/v2/artifacts/" + untouched.ID
	removed := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
	if removed.Code != http.StatusNoContent {
		t.Errorf("remove the untouched legacy plan with the flag off: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	} else {
		apitest.ExpectRefusal(t, "read the permanently removed plan", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
			http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		requireNoDeletionRow(t, database, untouched.ID)
	}

	refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+touched.ID, nil, "alice")
	apitest.ExpectRefusal(t, "remove the written legacy plan", refused, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", "plan role")
	_, text := testserver.RefusalOf(t, refused)
	apitest.CheckDocumentFlagInRefusal(t, "remove the written legacy plan", text, "")
	requireLive(t, database, touched.ID)
}

func TestTheDeleteRefusesADecisionsDocumentTheStepStillOwes(t *testing.T) {
	t.Parallel()
	flag := apitest.DocumentDeleteOn(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	apitest.CreateReferenceAPIProject(t, handler, "OWED")
	for _, role := range []string{"decisions role", "slug alone"} {
		t.Run(role, func(t *testing.T) {
			issue := apitest.IssueIn(t, handler, "OWED", "Decided in "+role)
			document := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
			if role == "slug alone" {
				apitest.SeedExec(t, database, "a decisions document from before roles", `update artifacts set role = null where id = $1`, document)
				apitest.WriteFlagForDocumentTest(t, flag, "off")
				for _, version := range []string{"v1", "v2"} {
					path := "/api/" + version + "/artifacts/" + document
					deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
					label := "delete decisions document with the flag off at " + path
					apitest.ExpectRefusal(t, label, deleted, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", "decisions step")
					_, text := testserver.RefusalOf(t, deleted)
					apitest.CheckDocumentFlagInRefusal(t, label, text, "")

					restored := apitest.DispatchRequest(t, handler, http.MethodPost, path+"/restores", nil, "alice")
					apitest.ExpectRefusal(t, "restore decisions document with the flag off at "+path, restored, http.StatusConflict, "RESTORE_NOT_AVAILABLE")
					_, text = testserver.RefusalOf(t, restored)
					apitest.CheckDocumentFlagInRefusal(t, "restore decisions document at "+path, text, "OWED")
				}
				apitest.WriteFlagForDocumentTest(t, flag, "on")
			}
			for _, version := range []string{"v1", "v2"} {
				response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+document, nil, "alice")
				apitest.ExpectRefusal(t, "delete decisions document with the flag on at /api/"+version, response, http.StatusConflict, "ARTIFACT_NOT_DELETABLE")
			}
			requireLive(t, database, document)
			if events := documentMarkEvents(t, database, "artifact.removed", document); len(events) != 0 {
				t.Fatalf("refused delete appended %+v", events)
			}
			if role == "slug alone" {
				apitest.RestoredDocument(t, handler, document)
				requireNoDeletionRow(t, database, document)
				if events := documentMarkEvents(t, database, "artifact.restored", document); len(events) != 0 {
					t.Fatalf("restore of a live decisions document appended %+v", events)
				}
			}
			apitest.RetireTestDocument(t, database, document)
			apitest.RemovedDocument(t, handler, document)
			requireDeletedBy(t, database, document, "user", "alice")
		})
	}

	t.Run("untouched legacy decisions", func(t *testing.T) {
		issue := apitest.IssueIn(t, handler, "OWED", "Untouched legacy decisions")
		document := apitest.EmptyDocument(t, handler, issue, "Notes.md")
		apitest.SeedExec(t, database, "a decisions document from before roles", `update artifacts set role = null, slug = 'decisions-md', name = 'decisions.md' where id = $1`, document.ID)

		path := "/api/v2/artifacts/" + document.ID
		marked := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
		apitest.ExpectRefusal(t, "mark the untouched legacy decisions document deleted", marked, http.StatusConflict, "ARTIFACT_NOT_DELETABLE", "decisions step")

		apitest.WriteFlagForDocumentTest(t, flag, "off")
		removed := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
		if removed.Code != http.StatusNoContent {
			t.Fatalf("remove the untouched legacy decisions document with the flag off: status=%d body=%s, want 204", removed.Code, removed.Body.String())
		}
		apitest.ExpectRefusal(t, "read the permanently removed decisions document", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
			http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		requireNoDeletionRow(t, database, document.ID)
	})
}

func TestTheDeleteRefusesAFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Files:                filestest.NewMemory(),
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "FILE", "Files the delete refuses", "The spec.\n").Key
	image := apitest.UploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	for _, id := range []string{
		image.ID,
		uploadDeleteTestFile(t, handler, "/api/v1/issues/"+issue+"/artifacts"),
		uploadDeleteTestFile(t, handler, "/api/v1/agents/session-delete-files/artifacts"),
	} {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/artifacts/" + id
			for _, row := range []struct{ method, path string }{{http.MethodDelete, path}, {http.MethodPost, path + "/restores"}} {
				response := apitest.DispatchRequest(t, handler, row.method, row.path, nil, "alice")
				apitest.ExpectRefusal(t, row.method+" "+row.path, response, http.StatusBadRequest, "ARTIFACT_KIND_MISMATCH")
			}
		}
		requireLive(t, database, id)
	}
}

func uploadDeleteTestFile(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	response := apitest.MultipartRequest(t, handler, path, map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("Some data.\n"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload a file at %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact.ID
}

func TestASecondDeleteAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TWICE", "A document deleted twice", "The spec.\n").Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	apitest.RemovedDocument(t, handler, document.ID)
	requireDeletedBy(t, database, document.ID, "user", "alice")
	firstAt, firstBy := deletedMark(t, database, document.ID)
	for _, version := range []string{"v1", "v2"} {
		again := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+document.ID, map[string]any{"actor": apitest.SessionActor()})
		if again.Code != http.StatusNoContent || again.Body.Len() != 0 {
			t.Fatalf("second delete at /api/%s: status=%d body=%s, want 204 and no body", version, again.Code, again.Body.String())
		}
	}
	at, by := deletedMark(t, database, document.ID)
	if at == nil || !at.Equal(*firstAt) || by == nil || by.Kind != firstBy.Kind || by.ID != firstBy.ID {
		t.Fatalf("second deletes changed the mark to %v by %+v, want %v by %+v", at, by, firstAt, firstBy)
	}
	if removals := documentMarkEvents(t, database, "artifact.removed", document.ID); len(removals) != 1 {
		t.Fatalf("second deletes left %+v, want only the first artifact.removed", removals)
	}
	if count := apitest.CountRows(t, database, `select delete_count from artifact_deletions where artifact_id = $1`, document.ID); count != 1 {
		t.Fatalf("second deletes left delete_count %d, want 1", count)
	}
}

func TestARestoreOfALiveDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "BACK", "A document restored", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nThe first version.\n")
	document := apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nThe second version.\n").Artifact
	for _, version := range []string{"v1", "v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+document.ID+"/restores", nil, "alice")
		answer := apitest.DecodeBody[model.Artifact](t, response)
		if response.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil || len(answer.Versions) != 2 {
			t.Fatalf("restore live document at /api/%s: status=%d body=%s, want 200 with the document and its two versions", version, response.Code, response.Body.String())
		}
	}
	requireNoDeletionRow(t, database, document.ID)
	if restorations := documentMarkEvents(t, database, "artifact.restored", document.ID); len(restorations) != 0 {
		t.Fatalf("a restore of a live document appended %+v, want nothing", restorations)
	}

	apitest.RemovedDocument(t, handler, document.ID)
	if restored := apitest.RestoredDocument(t, handler, document.ID); len(restored.Versions) != 2 {
		t.Fatalf("the restore answered %d versions, want the document's two", len(restored.Versions))
	}
	apitest.RestoredDocument(t, handler, document.ID)
	requireLive(t, database, document.ID)
	restorations := documentMarkEvents(t, database, "artifact.restored", document.ID)
	if len(restorations) != 1 {
		t.Fatalf("the document holds %d artifact.restored events, want one: %+v", len(restorations), restorations)
	}
	var payload struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}
	if err := json.Unmarshal(restorations[0].Payload, &payload); err != nil {
		t.Fatalf("decode the artifact.restored payload %s: %v", restorations[0].Payload, err)
	}
	_, hasApproval := payload.Artifact["approval"]
	if string(payload.Artifact["id"]) != `"`+document.ID+`"` || string(payload.Artifact["versions"]) != "null" || hasApproval ||
		payload.Artifact["deleted_at"] != nil || payload.Artifact["deleted_by"] != nil {
		t.Fatalf("the artifact.restored payload is %s, want the document without versions, approval or mark", restorations[0].Payload)
	}
}

type flagWrittenAtRowRead struct {
	core.QueryerForTest
	flag, id, value string
	written         bool
	err             error
}

func (q *flagWrittenAtRowRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !q.written && sql == core.ArtifactByIDStatementForTest && len(args) == 1 && fmt.Sprint(args[0]) == q.id {
		q.written, q.err = true, os.WriteFile(q.flag, []byte(q.value), 0600)
	}
	return q.QueryerForTest.QueryRow(ctx, sql, args...)
}

func TestTheRestoreCheckReadsTheFlagBeforeTheRow(t *testing.T) {
	t.Parallel()
	flag := apitest.DocumentDeleteOn(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: flag},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "RFLAG", "A restore judged while the flag changes", "The spec.\n").Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	apitest.RemovedDocument(t, handler, document.ID)
	caller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})
	step := *core.NewRuleStepForTest(core.RuleStepFieldsForTest{Path: core.StepPathForTest{"id": document.ID}, Decoded: &core.V2Request{Body: core.ActorInput{}}})
	judge := func(q core.QueryerForTest) error {
		atCall, err := api.ServerJudgeDocumentRestoreForTest(served, t.Context(), q, caller, step)
		if atCall != nil {
			t.Fatalf("the restore judge answered a rule at call %+v", atCall)
		}
		return err
	}

	changing := &flagWrittenAtRowRead{QueryerForTest: database.Pool, flag: flag, id: document.ID, value: "off\n"}
	judged := judge(changing)
	if !changing.written || changing.err != nil {
		t.Fatalf("NORESULT: the judge read no row of the document, or the flag was not written (%v)", changing.err)
	}
	if judged != nil {
		t.Errorf("the restore judge with the flag on as it began and off once it read the document's row answered %v, want nil as restoreArtifact, which reads the flag before the row", judged)
	}

	refused := judge(database.Pool)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document.ID+"/restores", nil, "alice")
	var refusal *core.ApiError
	if !errors.As(refused, &refusal) || response.Code < http.StatusBadRequest {
		t.Fatalf("with the flag off the restore judge answered %v and the restore %d %s, want a refusal from both", refused, response.Code, response.Body.String())
	}
	if code, _ := testserver.RefusalOf(t, response); refusal.Code.Name() != code {
		t.Fatalf("with the flag off the restore judge refused %s and the restore %s", refusal.Code.Name(), code)
	}
	requireDeletedBy(t, database, document.ID, "user", "alice")

	if err := os.WriteFile(flag, []byte("on\n"), 0600); err != nil {
		t.Fatal(err)
	}
	apitest.RestoredDocument(t, handler, document.ID)
	requireLive(t, database, document.ID)
}

func TestTheTextReadsAnswerTheDocumentsCountAfterEachRealRestore(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	document := apitest.UploadDocument(t, handler, owner, "design.md", "# Design\n\nWritten in.\n").Artifact
	for _, count := range []string{"0", "1", "2"} {
		if count != "0" {
			apitest.RemovedDocument(t, handler, document.ID)
			apitest.RestoredDocument(t, handler, document.ID)
		}
		for _, target := range []string{"/api/v1/artifacts/" + document.ID + "/text", owner + "/artifacts/" + document.Slug + "/text"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			if got := string(answer["delete_count"]); got != count {
				t.Fatalf("%s answered delete_count %q, want %s", target, got, count)
			}
		}
	}
}

func TestAProjectDocumentAskOrCommentCreateRefusesADeleteThatCommitsBeforeTheLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version, table string
		body           map[string]any
	}{
		{"v1", "asks", map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}}},
		{"v2", "asks", map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}}},
		{"v1", "comments", map[string]any{"body": "A comment that races a delete."}},
		{"v2", "comments", map[string]any{"body": "A comment that races a delete."}},
	} {
		t.Run(row.version+" "+row.table, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				Settle:               time.Hour,
				DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
			})
			apitest.CreateReferenceAPIProject(t, handler, "DELR")
			document := testserver.CreateProjectDocument(t, handler, "DELR", "notes.md", "# Notes\n\nLive text.\n")
			deleteHandler, deletePID := testserver.OneConnectionHandler(t, deps)
			createHandler, createPID := testserver.OneConnectionHandler(t, deps)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the owner lock holder: %v", err)
			}
			defer holder.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), holder, store.ArtifactOwner(document.ID)); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}

			deleted := apitest.ServeRequest(t, deleteHandler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
			if answer, early := storetest.WaitForQueuedBehind(t, holder, deletePID, deleted); early {
				t.Fatalf("DELETE answered %d %s before waiting for the owner lock", answer.Code, answer.Body.String())
			}
			created := apitest.ServeRequest(t, createHandler, http.MethodPost, "/api/"+row.version+"/artifacts/"+document.ID+"/"+row.table, row.body, "alice")
			if answer, early := storetest.WaitForQueuedBehind(t, holder, createPID, created); early {
				t.Fatalf("create answered %d %s before queueing behind DELETE", answer.Code, answer.Body.String())
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			if answer := testwait.Receive(t, "the delete to commit", deleted); answer.Code != http.StatusNoContent {
				t.Fatalf("DELETE answered %d %s, want 204", answer.Code, answer.Body.String())
			}
			apitest.ExpectRefusal(t, "create racing a committed delete", testwait.Receive(t, "the create's answer", created),
				http.StatusGone, "ARTIFACT_DELETED")
			requireDeletedBy(t, database, document.ID, "user", "alice")
			if rows := apitest.CountRows(t, database, `select count(*) from `+row.table+` where artifact_id = $1`, document.ID); rows != 0 {
				t.Errorf("the refused create inserted %d %s", rows, row.table)
			}
			if events := apitest.CountRows(t, database, `select count(*) from events where artifact_id = $1 and type in ('ask.opened', 'comment.created')`, document.ID); events != 0 {
				t.Errorf("the refused create appended %d events", events)
			}
		})
	}
}

func TestADeletedDocumentReadNamesTheStoredMarkUntilRestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "NAME", "The refusal names the delete", "# Spec\n").Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	path := "/api/v1/artifacts/" + document.ID + "/text"
	if live := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); live.Code != http.StatusOK {
		t.Fatalf("read before delete: %d %s, want 200", live.Code, live.Body.String())
	}
	apitest.RemovedDocument(t, handler, document.ID)
	at, actor := deletedMark(t, database, document.ID)
	if at == nil || actor == nil || actor.ID != "alice" || actor.Kind != "user" {
		t.Fatalf("delete mark = %v by %+v, want a mark by user alice", at, actor)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	apitest.ExpectRefusal(t, "read after delete", response, http.StatusGone, "ARTIFACT_DELETED")
	body := apitest.DecodeBody[struct {
		At time.Time   `json:"deleted_at"`
		By model.Actor `json:"deleted_by"`
	}](t, response)
	if !body.At.Equal(*at) || body.By.Kind != "user" || body.By.ID != "alice" {
		t.Fatalf("the refusal names %v by %+v, want the stored mark %v by user alice", body.At, body.By, at)
	}
	if cache := response.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store so the browser can see a restore", cache)
	}
	apitest.RestoredDocument(t, handler, document.ID)
	if live := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); live.Code != http.StatusOK {
		t.Fatalf("read after restore: %d %s, want 200", live.Code, live.Body.String())
	}
}

// A removal of an untouched document counts the announcement that closes every process's room of
// it on the server's own registry once its transaction has committed, and a removal whose commit
// Postgres refuses after that announcement (a deferred trigger on the artifact.removed it
// appends) counts nothing.
func TestARemovalCountsItsRoomSyncSendOnceItCommits(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Metrics: registry})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Removed documents", "# Spec\n")
	removed := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	refused := apitest.EmptyDocument(t, handler, issue.Key, "Refused notes")
	apitest.SeedExec(t, database, "the refusal of the second removal at its commit", `
		create function refuse_removal() returns trigger language plpgsql as $$
		begin
			if new.type = 'artifact.removed' and strpos(new.payload::text, '`+refused.ID+`') > 0 then
				raise exception 'the test refuses this removal at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_removal after insert on events
			deferrable initially deferred for each row execute function refuse_removal();
	`)
	before := apitest.RoomSyncRemovals(t, registry)

	apitest.RemovedDocument(t, handler, removed.ID)
	if rose := apitest.RoomSyncRemovals(t, registry) - before; rose != 1 {
		t.Fatalf("the removal raised the dispatch_doc_removed sends by %d, want 1", rose)
	}
	if response := apitest.RemoveDocument(t, handler, refused.ID); response.Code < http.StatusInternalServerError {
		t.Fatalf("the removal refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
	}
	if rose := apitest.RoomSyncRemovals(t, registry) - before; rose != 1 {
		t.Errorf("after a removal whose commit was refused the dispatch_doc_removed sends rose by %d in all, want the 1 of the committed removal", rose)
	}
}
