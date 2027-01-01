//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// A rebuild with no markdown restores the latest saved version, so a fault of that version is the stored
// document's under /api/v2, and /api/v1 keeps its 400. The same text given as markdown is the caller's.
func TestARebuildOverASavedVersionOutsideTheSchemaAnswersByItsAddress(t *testing.T) {
	t.Parallel()
	handler, database, broken := testserver.NewBrokenTestServer(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, fault := range []struct{ name, text, code, old, stored string }{
		{"a block pointer that breaks a rule", "before\n\n:::plan_task{#broken serves=\"bad\"}\nA task.\n:::\n", "INVALID_MARKDOWN",
			`markdown is not a Proof document: line 3: outside Proof schema: typed block "plan_task" attribute "serves": `,
			`block broken: line 3: outside Proof schema: typed block "plan_task" attribute "serves": `},
		{"an ask block that breaks its content rule", "before\n\n:::ask{#broken urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- A\n- B\n\nAfter the options.\n:::\n",
			"INVALID_ASK_BLOCK", `ask block "broken"`, `outside Proof schema: ask block "broken"`},
	} {
		t.Run(fault.name, func(t *testing.T) {
			document := testserver.CreateIssueDocument(t, handler, issue.Key, strings.ReplaceAll(fault.name, " ", "-")+".md", "before\n").ID
			apitest.SeedExec(t, database, fault.name, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid`, document, fault.text)
			old, current := "/api/v1/artifacts/"+document+"/rebuild", "/api/v2/artifacts/"+document+"/rebuilds"
			for _, row := range []struct {
				name, path  string
				body        map[string]any
				status      int
				code, words string
			}{
				{"no markdown at v1", old, map[string]any{}, http.StatusBadRequest, fault.code, fault.old},
				{"no markdown at v2", current, map[string]any{}, http.StatusConflict, "DOC_SCHEMA", "document is outside the Proof schema: " + fault.stored},
				{"the same text as markdown at v2", current, map[string]any{"markdown": fault.text}, http.StatusBadRequest, fault.code, fault.old},
			} {
				broken.FailNextLoad(document)
				refused := apitest.DispatchRequest(t, handler, http.MethodPost, row.path, row.body, "alice")
				if code, words := testserver.RefusalOf(t, refused); refused.Code != row.status || code != row.code || !strings.HasPrefix(words, row.words) {
					t.Errorf("%s answered %d %s %q, want %d %s %q", row.name, refused.Code, code, words, row.status, row.code, row.words)
				}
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
