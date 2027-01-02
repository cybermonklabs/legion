//go:build testhooks

package closes_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestRebuildingAClosedIssuesUnloadableDocumentShowsItsWithdrawnDecisionBlockResolved(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Rebuilding a closed issue's document", "Context\n")
	uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "notes.md",
		"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n",
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitIndexedAskBlock(t, f.Handler, notes, "rebuilt-decision", "Ship it?")
	blockAsk := apitest.RequireBlockAsk(t, f.Handler, issue.Key, notes, "rebuilt-decision")
	stateless := `#rebuilt-decision urgency="med" multiple="false"}`
	testserver.AwaitVersionText(t, f.Handler, notes, "the open decision in the latest version", apitest.Contains(stateless))
	testserver.AwaitSettled(t, f.Database, notes)

	testserver.MakeDocumentUnloadable(t, f, notes)

	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})
	requireRebuildWaitsForAnotherBuild(t, f, notes)

	rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice")
	if rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}
	requireLiveTree(t, f.Documents, notes, stateless)
	apitest.RequireLiveText(t, f.Handler, notes, `#rebuilt-decision state="resolved"`)
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, blockAsk, model.Actor{Kind: "user", ID: "alice", Proven: true})

	if reopened := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if got := testserver.ReadBlockAsk(t, f.Handler, blockAsk); got.State != "open" || got.Resolution != nil {
		t.Fatalf("ask %s after the reopen = %s %#v, want open with no record", blockAsk, got.State, got.Resolution)
	}
	requireLiveTree(t, f.Documents, notes, stateless)
	apitest.RequireLiveText(t, f.Handler, notes, `#rebuilt-decision state="open"`)
}

func TestRebuildingAClosedIssuesDocumentShowsHowEachQuestionEndedAndWritesNoneOfIt(t *testing.T) {
	t.Parallel()
	f := newRepairFixture(t)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Rebuilding a closed issue's answered copy", apitest.CloseDecision)
	apitest.AwaitIndexedAskBlock(t, f.Handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")
	source := apitest.RequireBlockAsk(t, f.Handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	apitest.AnswerDecisionBlock(t, f.Handler, source, "alice", []string{"Yes"}, "Ship it this week.", nil)
	uploaded := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": apitest.SessionActor(), "name": "notes.md",
		"content": "Notes\n\n:::ask{#rebuilt-decision urgency=\"med\" multiple=\"false\"}\nShip the notes?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
			strings.TrimPrefix(apitest.CloseDecision, "Context\n\n"),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the notes: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	notes := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	apitest.AwaitIndexedAskBlock(t, f.Handler, notes, "rebuilt-decision", "Ship the notes?")
	own := apitest.RequireBlockAsk(t, f.Handler, issue.Key, notes, "rebuilt-decision")
	apitest.AwaitTextShows(t, f.Handler, notes, "the notes' copy of the answered decision", apitest.Contains(`copied_from="`+source+`"`), nil)
	testserver.AwaitSettled(t, f.Database, notes)
	versions := versionHashes(t, f.Database, notes)

	testserver.MakeDocumentUnloadable(t, f, notes)
	if closed := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close beside the unloadable notes: status=%d body=%s", closed.Code, closed.Body.String())
	}
	testserver.RequireWithdrawn(t, f.Handler, issue.Key, own, model.Actor{Kind: "user", ID: "alice", Proven: true})
	if rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/rebuild", map[string]any{}, "alice"); rebuilt.Code != http.StatusOK {
		t.Fatalf("rebuild the notes: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
	}

	shown := []string{
		`#rebuilt-decision state="resolved"` + "\n",
		`#close-decision state="answered" answered_by="alice" answered_at="` + asks.AnsweredAtValue(testserver.ReadBlockAsk(t, f.Handler, source).Answer.At) + `"`,
		`copied_from="` + source + `" copied_from_document="dispatch://` + issue.Key + `/spec"`,
	}
	stateless := []string{`#rebuilt-decision urgency="med" multiple="false"}`, `#close-decision urgency="med" multiple="false"}`}
	apitest.RequireLiveText(t, f.Handler, notes, shown...)
	requireLiveTree(t, f.Documents, notes, stateless...)
	if err := f.Documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the rebuilt notes: %v", err)
	}
	testserver.AwaitSettled(t, f.Database, notes)
	apitest.RequireLiveText(t, f.Handler, notes, shown...)
	requireLiveTree(t, f.Documents, notes, stateless...)
	if after := versionHashes(t, f.Database, notes); !slices.Equal(after, versions) {
		t.Errorf("the rebuild and its settlement took the versions from %q to %q, want none added for how the questions ended", versions, after)
	}
}

func requireRebuildWaitsForAnotherBuild(t *testing.T, f testserver.RepairFixture, document string) {
	t.Helper()
	ctx := context.Background()
	var instance string
	if err := f.Database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'another-build', $1, $2, now() + interval '1 hour', $3) returning instance::text
	`, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process of another build: %v", err)
	}
	writes := apitest.ReadDocumentWrites(t, f.Database, document)
	updates := storedUpdatesOf(t, f, document)
	versions := versionHashes(t, f.Database, document)
	room := storedRoomState(t, f, document)
	refused := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/rebuild", map[string]any{}, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "DOCUMENT_LIVE" {
		t.Fatalf("rebuild %s while another build serves: status=%d body=%s, want 409 DOCUMENT_LIVE", document, refused.Code, refused.Body.String())
	}
	if after := apitest.ReadDocumentWrites(t, f.Database, document); after != writes {
		t.Fatalf("the refused rebuild changed the stored history of %s from %+v to %+v", document, writes, after)
	}
	if after := storedUpdatesOf(t, f, document); after != updates {
		t.Fatalf("the refused rebuild left the stored updates of %s at %s, want %s", document, after, updates)
	}
	if after := versionHashes(t, f.Database, document); !slices.Equal(after, versions) {
		t.Fatalf("the refused rebuild changed the versions of %s from %v to %v", document, versions, after)
	}
	if after := storedRoomState(t, f, document); after != room {
		t.Fatalf("the refused rebuild changed the room state of %s from %s to %s", document, room, after)
	}
	if _, err := f.Database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("remove the other build's process: %v", err)
	}
}

func storedRoomState(t *testing.T, f testserver.RepairFixture, document string) string {
	t.Helper()
	var row string
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select coalesce((select to_jsonb(s)::text from doc_room_state s where s.artifact_id = $1::uuid), 'no row')
	`, document).Scan(&row); err != nil {
		t.Fatalf("read the room state of %s: %v", document, err)
	}
	return row
}

func storedUpdatesOf(t *testing.T, f testserver.RepairFixture, document string) string {
	t.Helper()
	var stored string
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(version::text || ':' || encode(update, 'hex'), ',' order by version), '')
		from doc_updates where artifact_id = $1
	`, document).Scan(&stored); err != nil {
		t.Fatalf("read the notes' stored updates: %v", err)
	}
	return stored
}
