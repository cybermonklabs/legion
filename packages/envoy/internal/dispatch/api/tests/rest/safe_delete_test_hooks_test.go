//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	id := apitest.DecodeBody[core.ArtifactUploadResponse](t, created).Artifact.ID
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
	apitest.ExpectRefusal(t, "the owner using a read-only credential",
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

// A switch that counts time is refused 400 INVALID_BODY when the body makes it negative, by its
// name, and the refused PUT changes no switch: the test that sent it would otherwise run with no
// delay while it took one to be set.
func TestTheSafeDeleteSwitchesRefuseANegativeTime(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
	const path = "/api/v1/artifacts/_test/safe-delete"
	const document = "0193b4c2-7d1e-7000-8000-00000000a11d"
	set := map[string]any{"generation_check_off": true, "store_delay_ms": 5, "observer_delay_ms": 7, "hold_off_artifact": document}
	switches := deps.TestHooks.SafeDelete
	for _, member := range []string{"store_delay_ms", "observer_delay_ms"} {
		t.Run(member, func(t *testing.T) {
			if answer := apitest.DispatchRequest(t, handler, http.MethodPut, path, set, "alice"); answer.Code != http.StatusNoContent {
				t.Fatalf("PUT %v answered %d %s, want 204", set, answer.Code, answer.Body.String())
			}
			refused := apitest.DispatchRequest(t, handler, http.MethodPut, path, map[string]any{member: -1}, "alice")
			if refused.Code != http.StatusBadRequest {
				t.Fatalf("PUT of %s -1 answered %d %s, want 400 INVALID_BODY naming %s", member, refused.Code, refused.Body.String(), member)
			}
			if code, text := testserver.RefusalOf(t, refused); code != "INVALID_BODY" || !strings.Contains(text, member) {
				t.Errorf("PUT of %s -1 was refused %s %q, want INVALID_BODY naming %s", member, code, text, member)
			}
			if switches.GenerationCheckOn() || switches.StoreDelay() != 5*time.Millisecond || switches.ObserverDelay() != 7*time.Millisecond ||
				switches.HoldOn(document) {
				t.Errorf("after the refused PUT of %s -1 the switches read generation check %t, store delay %v, observer delay %v, hold on %t; want the PUT before it kept: off, 5ms, 7ms, false",
					member, switches.GenerationCheckOn(), switches.StoreDelay(), switches.ObserverDelay(), switches.HoldOn(document))
			}
		})
	}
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

// The delete-mark hook writes the mark a delete writes, as a person: mark sets deleted_at and
// deleted_by and raises delete_count by one, so the document reads 410 ARTIFACT_DELETED, and clear
// clears the mark and keeps the count, so it reads again. A mark of a marked document and a clear
// of a live one write nothing, as the delete and the restore of a marked document write nothing.
// Another action, and an artifact that is no document, are refused and write nothing.
func TestTheDeleteMarkHookRaisesTheCount(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, Rooms: rooms})
	issue := apitest.CreateArtifactIssue(t, handler)
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n")
	var removals int64
	wantRemovals := func(want int64) {
		t.Helper()
		for _, signal := range takeSignals(t, rooms, handler, issue.Key) {
			if signal.Change == roombus.ChangeRemoved {
				removals++
			}
		}
		if removals != want {
			t.Fatalf("the delete-mark hook sent %d removal signals, want %d", removals, want)
		}
	}
	hook := func(path, action string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice")
	}
	v1 := "/api/v1/artifacts/" + document.ID + "/_test/delete-mark"
	v2 := core.TestHookV2PatternForTest("/api/v1/artifacts/{id}/_test/delete-mark")
	v2 = strings.Replace(v2, "{id}", document.ID, 1)
	readStatus := func() int {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID, nil, "alice").Code
	}

	if answer := hook(v1, "remove"); answer.Code != http.StatusBadRequest {
		t.Fatalf("action remove answered %d %s, want 400", answer.Code, answer.Body.String())
	}
	if mark := apitest.ReadDeleteMark(t, database, document.ID); mark.Held {
		t.Fatalf("after a refused action artifact_deletions holds %+v, want no row", mark)
	}
	if answer := hook(v1, "clear"); answer.Code != http.StatusNoContent {
		t.Fatalf("clear of a live document answered %d %s, want 204", answer.Code, answer.Body.String())
	}
	if mark := apitest.ReadDeleteMark(t, database, document.ID); mark.Held {
		t.Fatalf("after a clear of a live document artifact_deletions holds %+v, want no row", mark)
	}
	wantRemovals(0)

	for round, path := range []string{v1, v2} {
		count := int64(round + 1)
		if answer := hook(path, "mark"); answer.Code != http.StatusNoContent {
			t.Fatalf("mark at %s answered %d %s, want 204", path, answer.Code, answer.Body.String())
		}
		marked := apitest.ReadDeleteMark(t, database, document.ID)
		if marked.DeletedAt == "" || marked.DeletedBy != "alice" || marked.Count != count {
			t.Fatalf("after mark %d the mark is %+v, want deleted_at set, deleted_by alice, delete_count %d", count, marked, count)
		}
		if status := readStatus(); status != http.StatusGone {
			t.Fatalf("after mark %d the document reads %d, want 410", count, status)
		}
		wantRemovals(count)
		if answer := hook(path, "mark"); answer.Code != http.StatusNoContent {
			t.Fatalf("mark of the marked document at %s answered %d %s, want 204", path, answer.Code, answer.Body.String())
		}
		if again := apitest.ReadDeleteMark(t, database, document.ID); again != marked {
			t.Fatalf("a mark of the marked document left %+v, want %+v as it stood", again, marked)
		}
		wantRemovals(count)
		if answer := hook(path, "clear"); answer.Code != http.StatusNoContent {
			t.Fatalf("clear at %s answered %d %s, want 204", path, answer.Code, answer.Body.String())
		}
		cleared := apitest.ReadDeleteMark(t, database, document.ID)
		if !cleared.Held || cleared.DeletedAt != "" || cleared.DeletedBy != "" || cleared.Count != count {
			t.Fatalf("after clear %d the mark is %+v, want the row with no mark and delete_count %d", count, cleared, count)
		}
		if status := readStatus(); status != http.StatusOK {
			t.Fatalf("after clear %d the document reads %d, want 200", count, status)
		}
		wantRemovals(count)
	}

	picture := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
	if answer := hook("/api/v1/artifacts/"+picture.ID+"/_test/delete-mark", "mark"); answer.Code != http.StatusBadRequest {
		t.Fatalf("mark of a picture answered %d %s, want 400", answer.Code, answer.Body.String())
	}
	if mark := apitest.ReadDeleteMark(t, database, picture.ID); mark.Held {
		t.Fatalf("after a refused mark of a picture artifact_deletions holds %+v, want no row", mark)
	}

	refused := testserver.CreateIssueDocument(t, handler, issue.Key, "refused.md", "# Refused\n")
	apitest.SeedExec(t, database, "refuse a delete mark at its outer commit", `
		create function refuse_delete_mark() returns trigger language plpgsql as $$
		begin
			if new.artifact_id = '`+refused.ID+`'::uuid and new.deleted_at is not null then
				raise exception 'the test refuses the delete mark at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_delete_mark after insert or update on artifact_deletions
			deferrable initially deferred for each row execute function refuse_delete_mark();
	`)
	if answer := hook("/api/v1/artifacts/"+refused.ID+"/_test/delete-mark", "mark"); answer.Code < http.StatusInternalServerError {
		t.Fatalf("mark refused at commit answered %d %s, want a server error", answer.Code, answer.Body.String())
	}
	if mark := apitest.ReadDeleteMark(t, database, refused.ID); mark.Held {
		t.Fatalf("refused commit kept delete mark %+v", mark)
	}
	if answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+refused.ID, nil, "alice"); answer.Code != http.StatusOK {
		t.Fatalf("document after refused mark reads %d %s, want 200", answer.Code, answer.Body.String())
	}
	wantRemovals(2)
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
		if code := apitest.DecodeBody[core.ErrorBodyForTest](t, answer).Code; answer.Code != refused.status || code != refused.code {
			t.Fatalf("%s answered %d %s, want %d %s", refused.what, answer.Code, answer.Body.String(), refused.status, refused.code)
		}
	}
	if count := safeDeleteHookEventCount(t, database, issue.Key); count != before+2 {
		t.Fatalf("the issue holds %d events, want the original %d plus 2 appended", count, before)
	}
}

// The delete-mark hook closes the document's room on every process, as a delete does, each case on
// a document of its own. The process that marks a document closes its own room once the mark has
// committed (CloseDeletedRoom): it runs no room sync here, so nothing else can close it. Another
// process closes its room of the other document on the signal that the marking process publishes
// once the mark has committed (PublishRoomSignals). That process holds its room through a socket the
// test opens; its rooms never idle out (repairRoomsNeverIdleOut), and the close must be the
// service's own (RoomCounters.RoomCloses), so ygo's retirement of an idle room cannot pass for it.
// The socket's close is not held: the socket sends no frame, so ygo's own first-read deadline
// closes it 30 s after the dial whatever the mark does. The marking process closes its own room of
// that document before the mark (the document's create left one there), so its own close plays no
// part there.
func TestADeleteMarkClosesTheDocumentsRoomOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	markingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	wire := docstest.NewSignalWire()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, DocumentClock: markingClock, Rooms: wire})
	marking, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{
		Store: secondStore, Identity: apitest.HeaderIdentity(secondStore), Clock: holdingClock,
		RoomIdleTimeout: apitest.RepairRoomsNeverIdleOut, Rooms: wire, TestHooks: true,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	apitest.RunDocumentRoomSync(t, secondStore, holding)
	wire.AwaitReceiver(t, holding.ProcessID())

	issue := apitest.CreateInteractionIssue(t, handler, "MARK", "Documents two processes hold", "# Spec\n")
	own := apitest.EmptyDocument(t, handler, issue.Key, "Notes the marking process holds")
	announced := apitest.EmptyDocument(t, handler, issue.Key, "Notes the other process holds")
	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := apitest.DialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+announced.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	for _, held := range []struct {
		what, document string
		service        *docs.Service
		clock          *clocktest.Fake
	}{
		{what: "the marking process", document: own.ID, service: marking, clock: markingClock},
		{what: "the second process", document: announced.ID, service: holding, clock: holdingClock},
	} {
		if text, err := held.service.Text(ctx, held.document); err != nil || text != "" {
			t.Fatalf("%s reads the live document as %q, %v; want the empty document it was made as", held.what, text, err)
		}
		apitest.AwaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the mark must close (the rooms it holds)", held.what, held.document),
			func() ([]string, bool) {
				rooms := held.service.ResidentRooms()
				return rooms, slices.Contains(rooms, held.document)
			}, held.clock)
	}
	if err := marking.Evict(ctx, announced.ID); err != nil {
		t.Fatalf("close the marking process's room of %s before the mark: %v", announced.ID, err)
	}
	if rooms := marking.ResidentRooms(); slices.Contains(rooms, announced.ID) {
		t.Fatalf("the marking process still holds a room of %s after its close, want none: %v", announced.ID, rooms)
	}
	mark := func(document string) {
		t.Helper()
		if answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/delete-mark",
			map[string]string{"action": "mark"}, "alice"); answer.Code != http.StatusNoContent {
			t.Fatalf("mark of %s answered %d %s, want 204", document, answer.Code, answer.Body.String())
		}
	}

	mark(own.ID)
	if rooms := marking.ResidentRooms(); slices.Contains(rooms, own.ID) {
		t.Fatalf("once the mark answered, the marking process still holds the room of %s: %v", own.ID, rooms)
	}
	mark(announced.ID)
	var last struct {
		Rooms      []string
		RoomCloses int64
	}
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("the second process's last reading of %s: rooms %v, its own closes of the room %d", announced.ID, last.Rooms, last.RoomCloses)
		}
	})
	testwait.Eventually(t, fmt.Sprintf("the second process to close its room of the marked document %s on the mark's signal "+
		"(the rooms it holds, and its own closes of the room)", announced.ID), func() bool {
		counters, err := holding.RoomCounters(announced.ID)
		if err != nil {
			t.Fatalf("read the second process's room counters of %s: %v", announced.ID, err)
		}
		last.Rooms, last.RoomCloses = holding.ResidentRooms(), counters.RoomCloses
		return !slices.Contains(last.Rooms, announced.ID) && last.RoomCloses >= 1
	})
	if last.RoomCloses != 1 {
		t.Fatalf("the second process closed its room of %s %d times, want the one close the signal made", announced.ID, last.RoomCloses)
	}
	apitest.SettleArmed(t, "the settlements the two processes had armed before the marks to run", markingClock, holdingClock)
}

// The delete-mark hook returns while a socket's token step is parked at its pause, with no release:
// the mark's close of the document's room closes the room's sockets before it closes the room
// (docs.Service.CloseDeletedRoom), and the parked step goes on once its socket's context has
// ended. The parked socket, of a page with the document-delete capability, reads the 4410 close and
// no answer to its token.
func TestADeleteMarkReturnsWhileATokenStepIsParked(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, DocumentTestHooks: true, DocumentSocket: true})
	marking, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which serves no document socket", deps.Docs)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "PARK", "A document whose socket's token step is parked", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Notes a parked token step holds")
	pause := "/api/v1/artifacts/" + document.ID + "/_test/socket-pauses/before-token"
	if armed := apitest.DispatchRequest(t, handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
		t.Fatalf("arm the before-token pause: %d %s", armed.Code, armed.Body.String())
	}
	server := httptest.NewServer(http.HandlerFunc(marking.ServeHTTP))
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+document.ID+
		"?schema_version="+version+"&delete_count=0&"+contracts.WebCapabilitiesParam+"="+contracts.WebCapabilityDocumentDelete,
		http.Header{"X-Dispatch-User": []string{"alice"}}, document.ID, crdt.New())
	testcleanup.Add(t, peer.Close)
	if err := peer.SendAuthToken(version); err != nil {
		t.Fatalf("send the token: %v", err)
	}
	var parked struct {
		Parked bool `json:"parked"`
	}
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, pause+"?wait=1m", nil, "alice")
	if err := json.Unmarshal(answer.Body.Bytes(), &parked); answer.Code != http.StatusOK || err != nil || !parked.Parked {
		t.Fatalf("wait for the token step to park: %d %s (%v)", answer.Code, answer.Body.String(), err)
	}

	marked := make(chan int, 1)
	go func() {
		marked <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/delete-mark",
			map[string]string{"action": "mark"}, "alice").Code
	}()
	if code := testwait.Receive(t, "the delete mark to answer with the token step parked and no release", marked); code != http.StatusNoContent {
		t.Fatalf("the delete mark answered %d, want 204", code)
	}
	testwait.Receive(t, "the parked socket to end", peer.Ended)
	if code := peer.CloseFrame(); code != contracts.DocumentDeletedCloseCode {
		t.Fatalf("the parked socket ended with close frame %d (%s), want %d", code, peer.Ending(), contracts.DocumentDeletedCloseCode)
	}
	select {
	case reply := <-peer.AuthReplies:
		t.Fatalf("the parked socket read an answer to its token, %+v, before its close", reply)
	default:
	}
}
