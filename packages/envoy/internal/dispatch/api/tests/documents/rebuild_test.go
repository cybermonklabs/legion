//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestRebuildArtifactRouteNeedsThePersonScopeAndRefusesADocumentThatLoads(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "healthy.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create healthy document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	documentService := deps.Docs.(*docs.Service)
	if _, err := apitest.ReplaceDocumentText(database, documentService, artifact.ID, "unsettled\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write unsettled document update: %v", err)
	}
	if err := documentService.Evict(context.Background(), artifact.ID); err != nil {
		t.Fatalf("evict healthy document: %v", err)
	}
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifact.ID).Scan(&before); err != nil {
		t.Fatalf("count document updates before rebuild: %v", err)
	}

	path := "/api/v2/artifacts/" + artifact.ID + "/rebuilds"
	bearer := apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{"actor": apitest.SessionActor()})
	if bearer.Code != http.StatusForbidden || !strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.Name()+`"`) {
		t.Fatalf("the shared token's rebuild: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.Name())
	}
	human := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{}, "alice")
	if human.Code != http.StatusConflict || !strings.Contains(human.Body.String(), `"code":"DOCUMENT_LOADS"`) {
		t.Fatalf("healthy document rebuild: status=%d body=%s, want 409 DOCUMENT_LOADS", human.Code, human.Body.String())
	}
	var after int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifact.ID).Scan(&after); err != nil {
		t.Fatalf("count document updates after refused rebuild: %v", err)
	}
	if after != before {
		t.Fatalf("refused rebuild changed doc_updates from %d to %d", before, after)
	}
	if text, err := documentService.Text(context.Background(), artifact.ID); err != nil || text != "unsettled\n" {
		t.Fatalf("healthy document after refused rebuild: %q (%v), want its unsettled update", text, err)
	}
}

func TestAHistoryThatCannotLoadReadsAsDocumentUnloadable(t *testing.T) {
	t.Parallel()
	handler, _, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "unloadable.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	path := "/api/v2/artifacts/" + artifact.ID + "?include=text"
	broken.FailNextLoad(artifact.ID)
	unloadable := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if unloadable.Code != http.StatusConflict || !strings.Contains(unloadable.Body.String(), `"code":"DOCUMENT_UNLOADABLE"`) {
		t.Fatalf("read a history that cannot load: status=%d body=%s, want 409 DOCUMENT_UNLOADABLE", unloadable.Code, unloadable.Body.String())
	}
	loads := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if loads.Code != http.StatusOK || !strings.Contains(loads.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("read once the history loads: status=%d body=%s, want the document", loads.Code, loads.Body.String())
	}
}

func TestRebuildArtifactVersionsSuppliedMarkdownButNotTheLatestVersionSource(t *testing.T) {
	t.Parallel()
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	createBrokenDocument := func(t *testing.T, name, markdown string) model.Artifact {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": markdown,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create document %q: status=%d body=%s", name, created.Code, created.Body.String())
		}
		artifact := apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, created).Artifact
		broken.FailNextLoad(artifact.ID)
		return artifact
	}
	requestApproval := func(t *testing.T, artifactID string) {
		t.Helper()
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/approval-requests", map[string]any{
			"actor": apitest.SessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("request approval: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	count := func(t *testing.T, query, artifactID string) int {
		t.Helper()
		var value int
		if err := database.Pool.QueryRow(context.Background(), query, artifactID).Scan(&value); err != nil {
			t.Fatalf("count rows: %v", err)
		}
		return value
	}

	latest := createBrokenDocument(t, "latest.md", "latest source\n")
	requestApproval(t, latest.ID)
	rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+latest.ID+"/rebuilds", map[string]any{}, "alice")
	if rebuilt.Code != http.StatusOK || !strings.Contains(rebuilt.Body.String(), `"source_version":1`) {
		t.Fatalf("rebuild from latest version: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	if versions := count(t, `select count(*) from artifact_versions where artifact_id = $1`, latest.ID); versions != 1 {
		t.Fatalf("latest-source rebuild versions = %d, want its original version only", versions)
	}
	if events := count(t, `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, latest.ID); events != 0 {
		t.Fatalf("latest-source rebuild events = %d, want no content-change event", events)
	}
	if approval := apitest.ReadApproval(t, handler, latest.ID).Approval; approval == nil || approval.State != "awaiting" || approval.LatestVersion != 1 {
		t.Fatalf("latest-source rebuild approval = %#v, want its original awaiting approval", approval)
	}

	supplied := createBrokenDocument(t, "supplied.md", "before\n")
	requestApproval(t, supplied.ID)
	rebuilt = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+supplied.ID+"/rebuilds", map[string]any{
		"markdown": "",
	}, "alice")
	if rebuilt.Code != http.StatusOK || !strings.Contains(rebuilt.Body.String(), `"source_version":2`) {
		t.Fatalf("rebuild from supplied empty markdown: status=%d body=%s, want source_version 2, the version it wrote", rebuilt.Code, rebuilt.Body.String())
	}
	if versions := count(t, `select count(*) from artifact_versions where artifact_id = $1`, supplied.ID); versions != 2 {
		t.Fatalf("supplied rebuild versions = %d, want a new immutable version", versions)
	}
	if events := count(t, `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, supplied.ID); events != 1 {
		t.Fatalf("supplied rebuild events = %d, want one artifact.version event", events)
	}
	if approval := apitest.ReadApproval(t, handler, supplied.ID).Approval; approval == nil || approval.State != "awaiting" || approval.LatestVersion != 2 || approval.WaitingOn != "agent" {
		t.Fatalf("supplied rebuild approval = %#v, want the request moved to version 2 and waiting on its agent", approval)
	}
	if moved := count(t, `select count(*) from asks where kind = 'approval' and state = 'open' and approval->>'artifact_id' = $1 and (approval->>'version')::int = 2 and (approval->>'requested_version')::int = 1`, supplied.ID); moved != 1 {
		t.Fatalf("supplied rebuild left %d open approval requests at version 2 requested at version 1, want the original request moved", moved)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+supplied.ID+"?include=text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":""`) {
		t.Fatalf("read supplied empty rebuild: status=%d body=%s", text.Code, text.Body.String())
	}
}

func TestSuppliedRebuildThatFailsBeforeItsVersionLeavesTheDocument(t *testing.T) {
	t.Parallel()
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "failing.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	history := func(t *testing.T) string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(version::text || ':' || md5(update), ',' order by version), '')
			from doc_updates where artifact_id = $1
		`, artifact.ID).Scan(&rows); err != nil {
			t.Fatalf("read document history: %v", err)
		}
		return rows
	}
	before := history(t)
	if _, err := database.Pool.Exec(context.Background(), `
		create function dispatch_test_reject_rebuild_version() returns trigger language plpgsql as $$
		begin
			raise exception 'reject the rebuild version';
		end $$;
		create trigger dispatch_test_reject_rebuild_version
		before insert on artifact_versions for each row
		execute function dispatch_test_reject_rebuild_version();
	`); err != nil {
		t.Fatalf("make the version write fail: %v", err)
	}

	broken.FailNextLoad(artifact.ID)
	rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/rebuilds", map[string]any{"markdown": "changed\n"}, "alice")
	if rebuilt.Code != http.StatusInternalServerError {
		t.Fatalf("rebuild whose version fails: status=%d body=%s, want 500", rebuilt.Code, rebuilt.Body.String())
	}
	if after := history(t); after != before {
		t.Fatalf("failed rebuild changed the document history from %q to %q", before, after)
	}
	var versions, events int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifact.ID).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where type = 'artifact.version' and payload->>'artifact_id' = $1`, artifact.ID).Scan(&events); err != nil {
		t.Fatalf("count version events: %v", err)
	}
	if versions != 1 || events != 0 {
		t.Fatalf("failed rebuild left %d versions and %d artifact.version events, want 1 and 0", versions, events)
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("document after failed rebuild: status=%d body=%s, want unchanged before text", text.Code, text.Body.String())
	}
}
