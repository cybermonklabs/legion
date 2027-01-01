//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestARebuildFromTheLatestVersionAnswersForWhatThatVersionHolds(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("staged", false)
	if err != nil {
		t.Fatalf("stage a typed block this build reads and may not create: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, c := range []struct {
		name, version, code string
		status              int
	}{
		{name: "newer content", version: "before\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n", code: "DOC_NEWER_CONTENT", status: http.StatusConflict},
		{name: "an element this build reads and cannot create", version: "before\n\n:::staged{#staged-1}\nBody.\n:::\n", status: http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": strings.ReplaceAll(c.name, " ", "-") + ".md", "content": "before\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
			}
			artifact := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifact.ID, c.version); err != nil {
				t.Fatalf("store the latest version: %v", err)
			}
			broken.FailNextLoad(artifact.ID)
			rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/rebuilds", map[string]any{}, "alice")
			if rebuilt.Code != c.status || (c.code != "" && !strings.Contains(rebuilt.Body.String(), `"code":"`+c.code+`"`)) {
				t.Fatalf("rebuild from the latest version: status=%d body=%s, want %d %s", rebuilt.Code, rebuilt.Body.String(), c.status, c.code)
			}
			if c.status != http.StatusOK {
				return
			}
			text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text", nil, "alice")
			markdown := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, text).Markdown
			if text.Code != http.StatusOK || markdown != c.version {
				t.Fatalf("read the rebuilt document: status=%d body=%s, want the version's %q", text.Code, text.Body.String(), c.version)
			}
		})
	}
}

func TestClosedIssueRebuildRefusesBeforeChangingTheDocument(t *testing.T) {
	t.Parallel()
	var broken *apitest.InvalidLoadOnceStore
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle: time.Hour,
		Rooms:  roombus.None(),
		Persistence: func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		},
	})
	documentService := deps.Docs.(*docs.Service)
	apitest.RunDocumentRoomSync(t, database, documentService)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "closed.md", "content": "before\n",
	}, "alice")
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if err := documentService.Evict(t.Context(), artifact.ID); err != nil {
		t.Fatalf("unload the closed issue's document before its cold rebuild: %v", err)
	}
	broken.FailNextLoad(artifact.ID)
	rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/rebuilds", map[string]any{"markdown": "changed\n"}, "alice")
	if rebuilt.Code != http.StatusConflict || !strings.Contains(rebuilt.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("closed issue rebuild: status=%d body=%s, want 409 ISSUE_CLOSED", rebuilt.Code, rebuilt.Body.String())
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed document after refused rebuild: status=%d body=%s, want unchanged before text", text.Code, text.Body.String())
	}
}
