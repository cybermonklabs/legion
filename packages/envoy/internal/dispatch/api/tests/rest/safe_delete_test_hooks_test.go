//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type safeDeleteHookRequest struct {
	method, path string
	body         any
}

func safeDeleteHookRequests(document, issue string) []safeDeleteHookRequest {
	var requests []safeDeleteHookRequest
	for _, hook := range []safeDeleteHookRequest{
		{http.MethodPut, "/api/v1/artifacts/_test/safe-delete", map[string]any{"capability_check_off": true}},
		{http.MethodPost, "/api/v1/artifacts/" + document + "/_test/delete-mark", map[string]any{"action": "mark"}},
		{http.MethodPost, "/api/v1/artifacts/" + document + "/_test/compact", nil},
		{http.MethodPut, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token", nil},
		{http.MethodGet, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token?wait=10ms", nil},
		{http.MethodDelete, "/api/v1/artifacts/" + document + "/_test/socket-pauses/before-token", nil},
		{http.MethodPost, "/api/v1/issues/" + issue + "/_test/events", map[string]any{"type": "artifact.removed", "payload": map[string]any{}}},
	} {
		path, query, _ := strings.Cut(hook.path, "?")
		v2 := core.TestHookV2PatternForTest(path)
		if query != "" {
			v2 += "?" + query
		}
		requests = append(requests, hook, safeDeleteHookRequest{hook.method, v2, hook.body})
	}
	return requests
}

func safeDeleteHookEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the test events of %s: %v", issue, err)
	}
	return count
}

// The hooks of the safe delete's tests are routes of the test hooks alone: on a test server built
// without them (testHooks) neither their /api/v1 paths nor their /api/v2/_test paths are mounted, and
// each answers 404; with them, a caller with no identity is refused 401 at each, and a person's
// PUT of the switches sets the switches the server holds. Without the hooks, and before a person
// calls them, no hook marks the document, appends an event or turns a check off.
func TestTheSafeDeleteHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: hooks})
		issue := apitest.CreateArtifactIssue(t, handler)
		document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n")
		before := safeDeleteHookEventCount(t, database, issue.Key)
		for _, request := range safeDeleteHookRequests(document.ID, issue.Key) {
			name := request.method + " " + request.path
			req := apitest.NewDispatchRequest(t, request.method, request.path, request.body, "alice")
			if _, pattern := handler.(*http.ServeMux).Handler(req); strings.Contains(pattern, "/_test/") != hooks {
				t.Errorf("test hooks %t: %s matched pattern %q", hooks, name, pattern)
			}
			if !hooks {
				if answer := apitest.DispatchRequest(t, handler, request.method, request.path, request.body, "alice"); answer.Code != http.StatusNotFound {
					t.Errorf("without the test hooks, %s answered %d %s, want 404", name, answer.Code, answer.Body.String())
				}
				continue
			}
			if answer := apitest.DispatchRequest(t, handler, request.method, request.path, request.body, ""); answer.Code != http.StatusUnauthorized {
				t.Errorf("with the test hooks, %s from a caller with no identity answered %d %s, want 401", name, answer.Code, answer.Body.String())
			}
		}
		if mark := apitest.ReadDeleteMark(t, database, document.ID); mark.Held {
			t.Fatalf("test hooks %v: artifact_deletions holds %+v for the document, want no row", hooks, mark)
		}
		if count := safeDeleteHookEventCount(t, database, issue.Key); count != before {
			t.Fatalf("test hooks %v: the issue holds %d events after refused requests, want the original %d", hooks, count, before)
		}
		if !deps.TestHooks.SafeDelete.CapabilityCheckOn() {
			t.Fatalf("test hooks %v: the capability check reads off before any person set it", hooks)
		}
		if !hooks {
			if deps.TestHooks.SafeDelete != nil {
				t.Fatal("without the test hooks the server holds switches, want production's nil")
			}
			continue
		}
		for _, path := range []string{"/api/v1/artifacts/_test/safe-delete", core.TestHookV2PatternForTest("/api/v1/artifacts/_test/safe-delete")} {
			set := apitest.DispatchRequest(t, handler, http.MethodPut, path,
				map[string]any{"capability_check_off": true, "generation_check_off": true, "store_delay_ms": 250}, "alice")
			if set.Code != http.StatusNoContent {
				t.Fatalf("PUT %s answered %d %s, want 204", path, set.Code, set.Body.String())
			}
			switches := deps.TestHooks.SafeDelete
			if switches.CapabilityCheckOn() || switches.GenerationCheckOn() || !switches.DeleteCountFenceOn() ||
				switches.StoreDelay() != 250*time.Millisecond {
				t.Fatalf("after PUT %s the switches read capability %t, generation %t, fence %t, delay %v; want the capability and generation checks off, the fence on, 250ms",
					path, switches.CapabilityCheckOn(), switches.GenerationCheckOn(), switches.DeleteCountFenceOn(), switches.StoreDelay())
			}
			if cleared := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{}, "alice"); cleared.Code != http.StatusNoContent ||
				!switches.CapabilityCheckOn() || !switches.GenerationCheckOn() || switches.StoreDelay() != 0 {
				t.Fatalf("PUT %s of no switch answered %d %s and left capability %t, generation %t, delay %v; want 204 and every check on with no delay",
					path, cleared.Code, cleared.Body.String(), switches.CapabilityCheckOn(), switches.GenerationCheckOn(), switches.StoreDelay())
			}
		}
		if set := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
			map[string]any{"capability_check_off": true}, "alice"); set.Code != http.StatusNoContent {
			t.Fatalf("PUT of the capability check off answered %d %s, want 204", set.Code, set.Body.String())
		}
		misspelled := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
			map[string]any{"capability_check_of": true}, "alice")
		if code, text := testserver.RefusalOf(t, misspelled); misspelled.Code != http.StatusBadRequest || code != "INVALID_JSON" ||
			!strings.Contains(text, "capability_check_of") || deps.TestHooks.SafeDelete.CapabilityCheckOn() {
			t.Fatalf("PUT of a misspelled switch answered %d %s and left the capability check on %t; want 400 INVALID_JSON naming the member, and the check still off",
				misspelled.Code, misspelled.Body.String(), deps.TestHooks.SafeDelete.CapabilityCheckOn())
		}
	}
}

func TestDocumentWriteReceiptsNameOnlyCommittedUpdatesOfTheRequest(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateArtifactIssue(t, handler)
	send := func(path string, body any, optIn bool) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice")
		if optIn {
			request.Header.Set("Dispatch-Update-Receipts", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	created := send("/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "version-receipts.md", "content": "Seed.\n"}, true)
	apitest.RequireTaken(t, "create document", created, http.StatusCreated)
	id := apitest.DecodeBody[documents.ArtifactUploadResponse](t, created).Artifact.ID
	if got := created.Header().Get("Dispatch-Update-Receipt"); got != "1" {
		t.Fatalf("creation receipt = %q, want 1", got)
	}
	edit := "/api/v1/artifacts/" + id + "/edits"
	appendText := func(text string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}}
	}
	withoutOptIn := send(edit, appendText("Another writer's row."), false)
	apitest.RequireTaken(t, "append without receipt request", withoutOptIn, http.StatusOK)
	if got := withoutOptIn.Header().Get("Dispatch-Update-Receipt"); got != "" {
		t.Fatalf("ordinary edit has unsolicited receipt %q", got)
	}
	withOptIn := send(edit, appendText("A measured write."), true)
	apitest.RequireTaken(t, "append with receipt request", withOptIn, http.StatusOK)
	if got := withOptIn.Header().Get("Dispatch-Update-Receipt"); got != "3" {
		t.Fatalf("write receipt = %q, want only version 3", got)
	}
	if got := documentAppendCount(t, database, id); got != 3 {
		t.Fatalf("the store has %d appended rows, want three", got)
	}
	unchanged := send(edit, map[string]any{"ops": []any{}}, true)
	apitest.RequireTaken(t, "unchanged edit", unchanged, http.StatusOK)
	if got := unchanged.Header().Get("Dispatch-Update-Receipt"); got != "" {
		t.Fatalf("unchanged edit has receipt %q", got)
	}
}

func TestDocumentCompactionHookFoldsStoredHistory(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		TestHooks: true, Settle: time.Hour, DocsTestOptions: apitest.DocsTestOptions{DocumentTestHooks: true},
	})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "The first paragraph.\n")
	apitest.EditToVersion(t, handler, document.ID, 2, map[string]any{
		"op": "insert", "after": "end", "markdown": "The second paragraph.\n",
	})
	before := documentAppendCount(t, database, document.ID)
	if before < 2 {
		t.Fatalf("the document has %d stored updates before the hook, want at least two", before)
	}
	apitest.SeedExec(t, database, "make the project private to its owner",
		`update projects set owner = 'alice', visibility = 'private' where key = 'TEST'`)
	path := "/api/v1/artifacts/" + document.ID + "/_test/compact"
	apitest.RequireTaken(t, "a caller without a credential",
		apitest.DispatchRequest(t, handler, http.MethodPost, path, nil, ""), http.StatusUnauthorized)
	apitest.RequireTaken(t, "a caller that cannot see the project",
		apitest.DispatchRequest(t, handler, http.MethodPost, path, nil, "bob"), http.StatusNotFound)
	reader := apitest.MintPersonalToken(t, handler, "alice", "compaction reader", []string{model.ScopeRead, model.ScopePerson})
	apitest.RequireRefused(t, "the owner using a read-only credential",
		apitest.AgentRequest(t, handler, http.MethodPost, path, nil, reader.Token), http.StatusForbidden, "READ_ONLY_TOKEN")
	if got := documentAppendCount(t, database, document.ID); got != before {
		t.Fatalf("refused calls left %d stored updates, want the original %d", got, before)
	}

	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "compaction writer", "scopes": []string{model.ScopePerson}, "projects": []string{"TEST"},
	}, "alice")
	apitest.RequireTaken(t, "mint the project-scoped writer", minted, http.StatusCreated)
	writer := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
	request := apitest.NewDispatchRequest(t, http.MethodPost, path, nil, "")
	request.Header.Set("Authorization", "Bearer "+writer.Token)
	request.Header.Set(contracts.IdempotencyKeyHeader, "not a request key")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	apitest.RequireTaken(t, "compact the document without the request-key layer", response, http.StatusNoContent)
	if got := documentAppendCount(t, database, document.ID); got != 1 {
		t.Fatalf("compaction left %d stored updates, want one", got)
	}
	const want = "The first paragraph.\n\nThe second paragraph."
	if got := strings.TrimSpace(apitest.StoredDocumentText(t, database, document.ID)); got != want {
		t.Fatalf("text decoded from the compacted row = %q, want %q", got, want)
	}
	apitest.RequireTaken(t, "compact an already folded document through the v2 hook",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/_test/artifacts/"+document.ID+"/compact", nil, "alice"),
		http.StatusNoContent)
}

func TestDocumentCompactionHookRefusesOtherRowCounts(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		TestHooks: true, Settle: time.Hour, DocsTestOptions: apitest.DocsTestOptions{DocumentTestHooks: true},
	})
	issue := apitest.CreateArtifactIssue(t, handler)
	picture := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
	empty := apitest.EmptyDocument(t, handler, issue.Key, "Empty notes")
	if empty.Kind != "doc" {
		t.Fatalf("empty artifact kind = %q, want a document", empty.Kind)
	}
	apitest.SeedExec(t, database, "remove the empty document's seed update", `delete from doc_updates where artifact_id = $1`, empty.ID)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "A stored paragraph.\n")
	apitest.SeedExec(t, database, "append a truncated Yjs update the compactor cannot fold", `
		insert into doc_updates (artifact_id, version, update, content_changed)
		select $1::uuid, max(version) + 1, $2, true
		from doc_updates where artifact_id = $1::uuid
	`, document.ID, []byte{0xff})
	for _, artifact := range []struct {
		name string
		id   string
		rows int
	}{
		{"image", picture.ID, 0},
		{"document without updates", empty.ID, 0},
		{"unfoldable updates", document.ID, 2},
	} {
		t.Run(artifact.name, func(t *testing.T) {
			if got := documentAppendCount(t, database, artifact.id); got != artifact.rows {
				t.Fatalf("before compaction there are %d stored updates, want %d", got, artifact.rows)
			}
			path := "/api/v1/artifacts/" + artifact.id + "/_test/compact"
			apitest.RequireTaken(t, "compact "+artifact.name,
				apitest.DispatchRequest(t, handler, http.MethodPost, path, nil, "alice"), http.StatusConflict)
			if got := documentAppendCount(t, database, artifact.id); got != artifact.rows {
				t.Fatalf("refused compaction left %d stored updates, want %d", got, artifact.rows)
			}
		})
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

// A switch that names a document takes its id, in any spelling the API reads a document's id in,
// and refuses 400 INVALID_BODY, by its name, anything else but "" (none): the refused PUT changes
// no switch. Otherwise a slug or a misspelled id would leave every document held, or every append
// stored, while the test that sent it took the switch to be set.
func TestTheSafeDeleteSwitchesTakeADocumentsIDAlone(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	const path = "/api/v1/artifacts/_test/safe-delete"
	const document = "0193b4c2-7d1e-7000-8000-00000000a11d"
	set := map[string]any{
		"store_delay_ms": 5, "hold_off_artifact": document, "fail_next_append": document,
		"settlement_commit_pause": document, "parked_append_pause": document,
	}
	switches := deps.TestHooks.SafeDelete
	pausedAt := func(await func(*safedeletehooks.Switches, context.Context, string)) func() bool {
		return func() bool {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			awaiting, returned := make(chan uint64, 1), make(chan struct{})
			go func() {
				defer close(returned)
				awaiting <- goroutinetest.ID()
				await(switches, ctx, document)
			}()
			waiter := <-awaiting
			return testwait.Until(t, "the pause of the document to hold its waiter or to let it go", func() (bool, bool) {
				select {
				case <-returned:
					return false, true
				default:
				}
				trace, _ := goroutinetest.Trace(waiter)
				header, calls, _ := strings.Cut(trace, "\n")
				held := strings.Contains(header, " [select") && strings.Contains(calls, "(*Switches).awaitUnnamed(")
				return held, held
			})
		}
	}
	paused := pausedAt((*safedeletehooks.Switches).AwaitSettlementCommit)
	appendPaused := pausedAt((*safedeletehooks.Switches).AwaitParkedAppend)
	for member, took := range map[string]func() bool{
		"hold_off_artifact":       func() bool { return !switches.HoldOn(document) },
		"fail_next_append":        func() bool { return switches.FailNextAppend(document) },
		"settlement_commit_pause": paused,
		"parked_append_pause":     appendPaused,
	} {
		t.Run(member, func(t *testing.T) {
			for _, value := range []string{"notes.md", document[:35]} {
				if answer := apitest.DispatchRequest(t, handler, http.MethodPut, path, set, "alice"); answer.Code != http.StatusNoContent {
					t.Fatalf("PUT %v answered %d %s, want 204", set, answer.Code, answer.Body.String())
				}
				refused := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{member: value}, "alice")
				if refused.Code != http.StatusBadRequest {
					t.Fatalf("PUT of %s %q answered %d %s, want 400 INVALID_BODY naming %s", member, value, refused.Code, refused.Body.String(), member)
				}
				if code, text := testserver.RefusalOf(t, refused); code != "INVALID_BODY" || !strings.Contains(text, member) {
					t.Errorf("PUT of %s %q was refused %s %q, want INVALID_BODY naming %s", member, value, code, text, member)
				}
				if switches.StoreDelay() != 5*time.Millisecond || switches.HoldOn(document) || !paused() || !appendPaused() || !switches.FailNextAppend(document) {
					t.Errorf("after the refused PUT of %s %q the switches read store delay %v, hold on %t, settlement paused %t, parked append paused %t; want the PUT before it kept: 5ms, false, true, true, the next append failing",
						member, value, switches.StoreDelay(), switches.HoldOn(document), paused(), appendPaused())
				}
			}
			upper := strings.ToUpper(document)
			if answer := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{member: upper}, "alice"); answer.Code != http.StatusNoContent || !took() {
				t.Errorf("PUT of %s %q answered %d %s and the switch did not name the document %s; want 204 and the switch set for it",
					member, upper, answer.Code, answer.Body.String(), document)
			}
		})
	}
}

// The events hook appends a removal and a restore as the caller and the issue's events read their
// payloads back. A missing issue or a missing or unknown type is refused without appending.
func TestTheEventsHookAppendsOnlyRemovalAndRestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	issue := apitest.CreateArtifactIssue(t, handler)
	before := safeDeleteHookEventCount(t, database, issue.Key)
	v1 := "/api/v1/issues/" + issue.Key + "/_test/events"
	v2Pattern := core.TestHookV2PatternForTest("/api/v1/issues/{key}/_test/events")
	v2 := strings.Replace(v2Pattern, "{key}", issue.Key, 1)
	contract, err := testserver.TourContractOf("https://dispatch.test/test-hooks.json", testserver.CommittedOpenAPIAt(t, api.OpenAPITestHooksDocumentPath))
	if err != nil {
		t.Fatal(err)
	}
	v2Route := core.ApiRouteForTest{RouteRow: core.RouteRow{Method: http.MethodPost, Pattern: v2Pattern}, Version: core.ApiV2ForTest}
	for _, call := range []struct {
		path, eventType string
	}{
		{v1, "artifact.removed"},
		{v2, "artifact.restored"},
	} {
		appended := apitest.DispatchRequest(t, handler, http.MethodPost, call.path,
			map[string]any{"type": call.eventType, "payload": map[string]any{"artifact": map[string]any{"name": "gone.md"}}}, "alice")
		if appended.Code != http.StatusCreated {
			t.Fatalf("append %s at %s answered %d %s, want 201", call.eventType, call.path, appended.Code, appended.Body.String())
		}
		if call.path == v2 {
			contract.Hold(t, v2Route, appended)
		}
		event := apitest.DecodeBody[model.Event](t, appended)
		if event.Type != call.eventType || event.IssueKey == nil || *event.IssueKey != issue.Key || event.Actor.ID != "alice" || event.ID == 0 {
			t.Fatalf("append answered %+v, want a %s event of %s by alice with its id", event, call.eventType, issue.Key)
		}
	}
	seen := make(map[string]int)
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	apitest.RequireTaken(t, "read the issue's events", listed, http.StatusOK)
	for _, read := range apitest.DecodeBody[[]core.ScopedEvent](t, listed) {
		if read.Type != "artifact.removed" && read.Type != "artifact.restored" {
			continue
		}
		served, err := json.Marshal(read.Payload)
		if err != nil {
			t.Fatalf("encode the served %s payload: %v", read.Type, err)
		}
		var payload model.ArtifactRemovalEventPayload
		if err := json.Unmarshal(served, &payload); err != nil || payload.Artifact.Name != "gone.md" {
			t.Fatalf("the issue's event %s holds %s, want the artifact gone.md", read.Type, served)
		}
		seen[read.Type]++
	}
	if seen["artifact.removed"] != 1 || seen["artifact.restored"] != 1 {
		t.Fatalf("the issue's events hold %v, want one removal and one restore", seen)
	}
	for _, refused := range []struct {
		what, path, eventType, code string
		status                      int
		payload                     any
	}{
		{"an issue that does not exist", "/api/v1/issues/TEST-9999/_test/events", "artifact.removed", "ISSUE_NOT_FOUND", http.StatusNotFound, nil},
		{"a body with no type", v1, "", "INVALID_BODY", http.StatusBadRequest, nil},
		{"an unknown type", v2, "test.unknown_type", "INVALID_BODY", http.StatusBadRequest, nil},
		{"a payload that is not the type's", v1, "artifact.removed", "INVALID_BODY", http.StatusBadRequest, map[string]any{"artifact": "gone.md"}},
	} {
		body := map[string]any{}
		if refused.eventType != "" {
			body["type"] = refused.eventType
		}
		if refused.payload != nil {
			body["payload"] = refused.payload
		}
		answer := apitest.DispatchRequest(t, handler, http.MethodPost, refused.path, body, "alice")
		if refused.path == v2 {
			contract.HoldStatusOrDefault(t, v2Route, answer)
		}
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code != refused.status || code != refused.code {
			t.Fatalf("%s answered %d %s, want %d %s", refused.what, answer.Code, answer.Body.String(), refused.status, refused.code)
		}
	}
	if count := safeDeleteHookEventCount(t, database, issue.Key); count != before+2 {
		t.Fatalf("the issue holds %d events, want the original %d plus 2 appended", count, before)
	}
}
