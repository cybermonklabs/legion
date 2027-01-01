//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func retireDuring(t *testing.T, database *store.Store, artifactID string, write func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := docs.RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", artifactID, err)
	}
	request := apitest.StartRequest(write)
	apitest.WaitForDatabaseLocks(t, tx, 1)
	if request.Finished() {
		t.Fatalf("the write answered before the retirement committed, holding no lock of the document's owner: %s", request)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	testwait.Receive(t, "the write to answer once the retirement committed", request.Done)
	return request.Response
}

func TestAWriteRacingItsDocumentsRetirementIsRefusedUnderTheOwnersLock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "RACE", "Retirement races", "A spec\n")
	ops := map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "More."}}, "summary": "edit"}

	for _, race := range []struct {
		what     string
		document func(t *testing.T) model.Artifact
		write    func(document model.Artifact) *httptest.ResponseRecorder
		code     string
	}{{
		what: "an edit of an issue document by its id",
		document: func(t *testing.T) model.Artifact {
			return testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
		},
		write: func(document model.Artifact) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", ops, "alice")
		},
		code: "DOCUMENT_RETIRED",
	}, {
		what: "an edit of the issue's decisions document by its slug",
		document: func(t *testing.T) model.Artifact {
			id := apitest.SeedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
			return model.Artifact{ID: id, Name: "decisions.md", Slug: "decisions-md"}
		},
		write: func(document model.Artifact) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/"+document.Slug+"/edits", ops, "alice")
		},
		code: apicode.DecisionsAreNodes.V1Name(),
	}, {
		what: "an upload of a project document",
		document: func(t *testing.T) model.Artifact {
			return testserver.CreateProjectDocument(t, handler, "RACE", "Roadmap", "# Roadmap\n")
		},
		write: func(document model.Artifact) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/RACE/artifacts",
				map[string]string{"name": document.Name, "content": "# Roadmap\n\nNew text.\n"}, "alice")
		},
		code: "DOCUMENT_RETIRED",
	}, {
		what: "an upload of an issue document",
		document: func(t *testing.T) model.Artifact {
			return testserver.UploadIssueDocument(t, handler, issue.Key, "log.md", "Log.\n")
		},
		write: func(document model.Artifact) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
				map[string]string{"name": document.Name, "content": "Log, rewritten.\n"}, "alice")
		},
		code: "DOCUMENT_RETIRED",
	}} {
		t.Run(race.what, func(t *testing.T) {
			document := race.document(t)
			before := apitest.LatestVersion(t, database, document.ID).Number
			response := retireDuring(t, database, document.ID, func() *httptest.ResponseRecorder { return race.write(document) })
			body := strings.TrimSpace(response.Body.String())
			if after := apitest.LatestVersion(t, database, document.ID).Number; after != before {
				t.Fatalf("%s racing its retirement wrote version %d into the retired document %s, past its version %d: status=%d body=%s",
					race.what, after, document.ID, before, response.Code, body)
			}
			if response.Code != http.StatusConflict || apitest.ResponseCode(t, response) != race.code {
				t.Fatalf("%s racing its retirement: status=%d body=%s, want 409 %s", race.what, response.Code, body, race.code)
			}
		})
	}
}
