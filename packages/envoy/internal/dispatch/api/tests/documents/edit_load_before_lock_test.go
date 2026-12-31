//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAgentsEditKeepsAPagesWriteBetweenItsLoadAndItsLock(t *testing.T) {
	t.Parallel()
	for _, between := range []struct {
		name              string
		deleted, checkOff bool
	}{
		{name: "the_page_closed"},
		{name: "the_document_deleted_and_restored", deleted: true},
		{name: "the_document_deleted_and_restored_with_the_generation_check_off", deleted: true, checkOff: true},
	} {
		t.Run(between.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true, BrowserPeers: true})
			deps.TestHooks.SafeDelete.Set(safedeletehooks.Settings{GenerationCheckOff: between.checkOff})
			documents := deps.Docs.(*docs.Service)
			artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Load before the lock", "before\n").PrimaryArtifactID
			if err := documents.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := documents.ArmLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil {
				t.Fatalf("arm the pause before the lock: %v", err)
			}
			testcleanup.Add(t, func() { _, _ = documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock) })
			edited := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				edited <- apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
					"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
				})
			}()
			if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifactID, docs.PauseBeforeLock); err != nil {
				t.Fatalf("the agent's edit never parked between its load and its lock: %v", err)
			}

			page := apitest.ConnectBrowserPeer(t, documents, artifactID)
			testcleanup.Add(t, page.Close)
			page.AppendParagraph(t, "page line\n")
			page.Barrier(t)
			testwait.Until(t, "the page's line to reach the store", func() (string, bool) {
				tree, err := docs.StoredTreeForTest(context.Background(), database, artifactID)
				if err != nil {
					return err.Error(), false
				}
				markdown, err := pmdoc.Render(tree)
				return markdown, err == nil && strings.Contains(markdown, "page line")
			})
			if between.deleted {
				markDeletedAndRestored(t, handler, database, artifactID, 1)
			} else {
				page.CloseAndWait(t)
				if err := documents.Evict(context.Background(), artifactID); err != nil {
					t.Fatalf("close the page's room: %v", err)
				}
			}
			if released, err := documents.ReleaseLiveWritePause(artifactID, docs.PauseBeforeLock); err != nil || !released {
				t.Fatalf("release the agent's parked edit = %t, %v", released, err)
			}

			response := testwait.Receive(t, "the agent's edit to answer once released", edited)
			text, token, err := documents.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if between.deleted && !between.checkOff {
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "DOCUMENT_DELETED_SINCE_READ" {
					t.Fatalf("the agent's edit made before the delete and the restore: status=%d body=%s, want 409 DOCUMENT_DELETED_SINCE_READ", response.Code, response.Body.String())
				}
				if !strings.Contains(text, "before") || strings.Contains(text, "after") || !strings.Contains(text, "page line") {
					t.Fatalf("the document reads %q, want the page's line and nothing of the refused edit", text)
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("the agent's edit: status=%d body=%s", response.Code, response.Body.String())
			}
			if !strings.Contains(text, "after") || strings.Contains(text, "before") || !strings.Contains(text, "page line") {
				t.Fatalf("the document reads %q, want the agent's edit and the page's line", text)
			}
			if answer := apitest.DecodeBody[core.EditArtifactResponse](t, response); answer.Token != token {
				t.Fatalf("the agent's edit answered the token %s, want the stored document's %s: it edited the document it loaded before the page's write", answer.Token, token)
			}
		})
	}
}

type editPreloadWatch struct {
	docs.API
	loads atomic.Int64
}

func (w *editPreloadWatch) LoadBeforeLock(ctx context.Context, artifactID string, owner store.Owner) (context.Context, store.TurnLoad) {
	w.loads.Add(1)
	return w.API.LoadBeforeLock(ctx, artifactID, owner)
}

func TestAnEmptyUnconditionalEditSkipsThePreloadAndKeepsItsToken(t *testing.T) {
	t.Parallel()
	watch := &editPreloadWatch{}
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: time.Hour})
		apitest.ShutDownAtEnd(t, service)
		watch.API = service
		return watch
	})
	artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Empty edit", "before\n").PrimaryArtifactID
	_, token, err := watch.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	for _, conditional := range []bool{false, true} {
		body := map[string]any{"actor": apitest.SessionActor(), "ops": []model.EditOp{}}
		if conditional {
			body["precondition"] = map[string]any{"document": token}
		}
		before := watch.loads.Load()
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", body)
		if response.Code != http.StatusOK {
			t.Fatalf("the empty edit conditional=%t answered %d %s", conditional, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[core.EditArtifactResponse](t, response).Token; got != token {
			t.Fatalf("the empty edit conditional=%t answered token %s, want %s", conditional, got, token)
		}
		want := int64(0)
		if conditional {
			want = 1
		}
		if made := watch.loads.Load() - before; made != want {
			t.Fatalf("the empty edit conditional=%t called LoadBeforeLock %d times, want %d", conditional, made, want)
		}
	}
	var text string
	if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&text); err != nil || text != "before\n" {
		t.Fatalf("the empty edits left latest stored text %q (%v), want before", text, err)
	}
}

func TestTheEditRouteMakesALargeDocumentsSearchVectorBeforeTheLock(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewInteractionHandler(t, nil)
	var text strings.Builder
	for line := range 1600 {
		fmt.Fprintf(&text, "Line-%04d crosses the rhumb lines at the cape\n\n", line)
	}
	artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Rhumb lines", text.String()).PrimaryArtifactID
	if _, err := database.Pool.Exec(context.Background(), `create or replace function public.search_vector(head text, body text) returns tsvector
		language plpgsql immutable strict as $$
		begin
		  if pg_trigger_depth() > 0 and length(body) > 10000 then
		    raise exception 'the search vector is made under the lock';
		  end if;
		  return to_tsvector('english', head) || to_tsvector('english', body);
		end $$`); err != nil {
		t.Fatal(err)
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "Line-0700", "with": "Solstice-0700"}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("the edit of a large document answered %d %s, want 200 with its vector made before the lock", edited.Code, edited.Body.String())
	}
}

func TestAnEditPreloadFailureKeepsTheRouteRefusalAndReleasesItsTurn(t *testing.T) {
	t.Parallel()
	handler, database, broken := testserver.NewBrokenTestServer(t)
	artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Failed preload", "before\n").PrimaryArtifactID
	broken.FailNextLoad(artifactID)
	path := "/api/v2/artifacts/" + artifactID + "/edits"
	body := map[string]any{"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}}
	refused := apitest.SessionRequest(t, handler, http.MethodPost, path, body)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "DOCUMENT_UNLOADABLE" {
		t.Fatalf("the one-shot preload failure answered %d %s, want 409 DOCUMENT_UNLOADABLE", refused.Code, refused.Body.String())
	}
	retried := apitest.SessionRequest(t, handler, http.MethodPost, path, body)
	if retried.Code != http.StatusOK {
		t.Fatalf("the edit after the preload refusal could not take its turn: %d %s", retried.Code, retried.Body.String())
	}
	tree, err := docs.StoredTreeForTest(context.Background(), database, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := pmdoc.Render(tree); err != nil || text != "after\n" {
		t.Fatalf("the successful retry stored %q (%v), want after", text, err)
	}
}

func TestTheLiveWritePauseRouteAcceptsBeforeLockAndRefusesOtherPoints(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, TestHooks: true, DocumentTestHooks: true})
	artifactID := apitest.CreateInteractionIssue(t, handler, "TEST", "Pause route", "before\n").PrimaryArtifactID
	path := "/api/v1/artifacts/" + artifactID + "/_test/live-write-pauses/"
	armed := apitest.DispatchRequest(t, handler, http.MethodPut, path+"before-lock", nil, "alice")
	if armed.Code != http.StatusNoContent {
		t.Fatalf("arm before-lock through the route: %d %s", armed.Code, armed.Body.String())
	}
	released := apitest.DispatchRequest(t, handler, http.MethodDelete, path+"before-lock", nil, "alice")
	if released.Code != http.StatusOK {
		t.Fatalf("release before-lock through the route: %d %s", released.Code, released.Body.String())
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodPut, path+"not-a-pause", nil, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "PAUSE_POINT_INPUT" || !strings.Contains(refused.Body.String(), "before-lock") {
		t.Fatalf("an unknown pause answered %d %s, want its valid points including before-lock", refused.Code, refused.Body.String())
	}
}
