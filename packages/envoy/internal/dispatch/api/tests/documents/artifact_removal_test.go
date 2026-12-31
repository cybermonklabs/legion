//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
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
// raises it, so a page of this build keeps every edit it saved (pending-edits' count rule). The
// /api/v2 row of a document carries the same count wherever it carries its text, and only there.
func TestTheTextReadsAnswerTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	live := apitest.UploadDocument(t, handler, "/api/v2/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	untouched := apitest.EmptyDocument(t, handler, issue, "Scratch notes")
	read := func(route string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", route, response.Code, response.Body.String())
		}
		return response
	}
	rowOf := func(route string, document model.Artifact) map[string]json.RawMessage {
		t.Helper()
		response := read(route)
		for _, row := range apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response).Items {
			if string(row["id"]) == strconv.Quote(document.ID) {
				return row
			}
		}
		t.Fatalf("%s lists no document %s: %s", route, document.ID, response.Body.String())
		return nil
	}
	requireCount := func(document model.Artifact, want string) {
		t.Helper()
		byID, slug := "/api/v2/artifacts/"+document.ID, "slug="+document.Slug
		answers := map[string]map[string]json.RawMessage{
			byID + "?include=text": apitest.DecodeBody[map[string]json.RawMessage](t, read(byID+"?include=text")),
		}
		for _, route := range []string{
			"/api/v1/artifacts/" + document.ID + "/text",
			owner + "/artifacts/" + document.Slug + "/text",
		} {
			answers[route] = apitest.DecodeBody[map[string]json.RawMessage](t, read(route))
		}
		for _, list := range []string{"/api/v2/issues/" + issue + "/artifacts?include=text", "/api/v2/projects/COUNT/artifacts?include=text,blocks"} {
			answers[list] = rowOf(list, document)
			answers[list+"&"+slug] = rowOf(list+"&"+slug, document)
		}
		for route, answer := range answers {
			if got := string(answer["delete_count"]); got != want {
				t.Errorf("%s answered delete_count %q, want %s", route, got, want)
			}
		}
		for route, answer := range map[string]map[string]json.RawMessage{
			byID: apitest.DecodeBody[map[string]json.RawMessage](t, read(byID)),
			"/api/v2/issues/" + issue + "/artifacts?include=blocks": rowOf("/api/v2/issues/"+issue+"/artifacts?include=blocks", document),
		} {
			if got, held := answer["delete_count"]; held {
				t.Errorf("%s, which reads no text, answered delete_count %s", route, got)
			}
		}
	}

	requireCount(live, "0")
	if response := apitest.RemoveDocument(t, handler, live.ID); response.Code != http.StatusConflict {
		t.Fatalf("remove the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+live.ID+"/restores", nil, "alice"); response.Code != http.StatusConflict {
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

// TestADeletedDocumentsRefusalNamesWhoAndWhen: the refusal every route gives a document a
// database holds marked deleted (artifactDeletedError) is answered 410 ARTIFACT_DELETED with the
// mark beside the code and the message - when, and who - and the message names the document, who
// deleted it, when, and that this Dispatch restores no document, and names no restore command, which
// would be refused. It carries Cache-Control: no-store, since a browser keeps a 410 with none as
// fresh for ever. A live document is refused nothing.
func TestADeletedDocumentsRefusalNamesWhoAndWhen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 14, 23, 32, 0, time.UTC)
	document := model.Artifact{ID: "0193b4c2-7d1e-7a00-8000-000000000001", Slug: "design-md", Name: "design.md", Kind: "doc"}
	if refusal := core.ArtifactDeletedErrorForTest(document); refusal != nil {
		t.Fatalf("the refusal of a live document = %v, want none", refusal)
	}
	document.DeletedAt, document.DeletedBy = &at, &model.Actor{Kind: "session", ID: "ses-other"}
	response := httptest.NewRecorder()
	route := testserver.TableRoute(t, "GET /api/v2/artifacts/{id}")
	mount := core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Route: &route})
	api.WithMountForTest(mount, func(w http.ResponseWriter, r *http.Request) {
		api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), w, r, core.ArtifactDeletedErrorForTest(document))
	})(response, httptest.NewRequest(http.MethodGet, "/api/v2/artifacts/"+document.ID, nil))
	body := apitest.DecodeBody[struct {
		Code      string      `json:"code"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
		Error     string      `json:"error"`
		Detail    string      `json:"detail"`
	}](t, response)
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.Name() || !body.DeletedAt.Equal(at) ||
		body.DeletedBy.Kind != "session" || body.DeletedBy.ID != "ses-other" {
		t.Fatalf("the refusal answered %d %s, want 410 ARTIFACT_DELETED with the mark", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the refusal's Cache-Control = %q, want no-store", got)
	}
	const want = "artifact design-md (design.md) was deleted by session ses-other at 2026-11-30T14:23:32Z; this Dispatch does not restore documents yet"
	if body.Error != want || body.Detail != want {
		t.Fatalf("the refusal's message is %q and its detail %q, want %q", body.Error, body.Detail, want)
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
