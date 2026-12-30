//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
	request := httptest.NewRequestWithContext(core.AsServer(t.Context()), http.MethodGet, "/api/v1/artifacts/"+document.ID, nil)
	api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request,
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
	const want = "artifact design-md (design.md) was deleted by session ses-other at 2026-11-30T14:23:32Z; this Dispatch does not restore documents yet"
	if body.Error != want {
		t.Fatalf("the refusal's message is %q, want %q", body.Error, want)
	}
}

// TestDeletedArtifactRefusalProjectsItsPrivateActor: an agent of another project deleted the document. The refusal names
// that agent twice, in deleted_by and in its sentence. Once the agent's project is private, a reader outside it finds the
// agent in neither place, and a member of it finds it in both. While nothing is private each of them finds it in both.
func TestDeletedArtifactRefusalProjectsItsPrivateActor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Readable deleted document", nil)
	document := testserver.UploadIssueDocument(t, rig.Handler, issue, "deleted.md", "Readable old document.")
	apitest.SeedExec(t, rig.Database, "the agent's mark on the document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, '2026-12-10T00:00:00Z', '{"kind":"session","id":"private-deleter","project":"PRIV","owner":"private-owner","act":{"session":"legion-daemon:PRIV"}}', 1)
	`, document.ID)
	at, by := deletedMark(t, rig.Database, document.ID)
	if at == nil || by == nil || by.Project == nil || *by.Project != apitest.PrivateTestProject {
		t.Fatalf("the mark did not retain its private attribution: %v %+v", at, by)
	}
	hidden := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	person := func(login string) func(method, path string, body any) *httptest.ResponseRecorder {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, login)
		}
	}
	ofAnotherProject := func(method, path string, body any) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, method, path, body)
	}
	require := func(reader string, send func(method, path string, body any) *httptest.ResponseRecorder, want model.Actor) {
		t.Helper()
		for _, path := range []string{"/api/v1/artifacts/" + document.ID, "/api/v2/artifacts/" + document.ID} {
			for what, response := range map[string]*httptest.ResponseRecorder{
				"GET " + path:                send(http.MethodGet, path, nil),
				"POST " + path + "/comments": send(http.MethodPost, path+"/comments", map[string]any{"body": "Is this still the plan?"}),
			} {
				apitest.RequireTaken(t, what+" by "+reader, response, http.StatusGone)
				body := apitest.DecodeBody[core.ArtifactDeletedBody](t, response)
				if !reflect.DeepEqual(body.DeletedBy, want) || !body.DeletedAt.Equal(*at) ||
					!strings.Contains(body.Error, " was deleted by "+want.Kind+" "+want.ID+" at ") ||
					response.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s by %s names the deleter as %+v in %q, want %+v in both: %s", what, reader, body.DeletedBy, body.Error, want, response.Body)
				}
				if want.ID != hidden.ID {
					continue
				}
				for _, private := range []string{"private-deleter", "private-owner", apitest.PrivateTestProject} {
					if strings.Contains(response.Body.String(), private) {
						t.Errorf("%s by %s discloses %q: %s", what, reader, private, response.Body)
					}
				}
			}
		}
	}
	require("a person outside the project while nothing is private", person("bob"), *by)
	require("a member while nothing is private", person(apitest.BrokerTestPerson), *by)
	rig.MakePrivate(t)
	require("a person outside the private project", person("bob"), hidden)
	require("a token of another project", ofAnotherProject, hidden)
	require("a member of the private project", person(apitest.BrokerTestPerson), *by)
	if afterAt, afterBy := deletedMark(t, rig.Database, document.ID); !afterAt.Equal(*at) || !reflect.DeepEqual(afterBy, by) {
		t.Fatalf("the refusals changed the stored mark: %v %+v", afterAt, afterBy)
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
