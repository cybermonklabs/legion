//go:build testhooks

package harness_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiharness "github.com/sjawhar/envoy/internal/dispatch/api/harness"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/legionacp"
)

// confirming is a tool-call provenance that confirms each call as the harness would, except a call
// a test names other facts for.
type confirming struct {
	mu    sync.Mutex
	facts map[string]core.ToolCallFacts
}

func (c *confirming) Started(_ context.Context, session uuid.UUID, callID string) (core.ToolCallFacts, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if facts, named := c.facts[callID]; named {
		return facts, nil
	}
	return core.ToolCallFacts{Session: session, Root: session, ToolCallID: callID, Server: "dispatch", LiveEpoch: true}, nil
}

func (c *confirming) answer(callID string, facts core.ToolCallFacts) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.facts[callID] = facts
}

type rig struct {
	t          *testing.T
	handler    http.Handler
	db         *store.Store
	issue      string
	provenance *confirming
}

// newRig is a server whose deployment confirms each harness tool call, or where confirmed is false,
// one that configures no source of tool-call provenance.
func newRig(t *testing.T, confirmed bool) *rig {
	t.Helper()
	r := &rig{t: t, provenance: &confirming{facts: map[string]core.ToolCallFacts{}}}
	var provenance core.ToolCallProvenance
	if confirmed {
		provenance = r.provenance
	}
	r.handler, r.db, _ = testserver.NewTestServer(t, testserver.TestServerOptions{
		IdentityCacheOff: true,
		Register: func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
			deps.Provenance = provenance
			return api.RegisterForTest(mux, lifetime, deps)
		},
	})
	r.issue = testserver.CreateTestIssue(t, r.handler, "MCP", "The issue a harness run reads")
	return r
}

// run is a harness run bound to its root session, with the bearer whose hash it holds.
type run struct {
	id, session uuid.UUID
	bearer      string
}

func newRun() run {
	return run{id: uuid.New(), session: uuid.New(), bearer: core.RunGrantBearerPrefix + strings.ReplaceAll(uuid.NewString(), "-", "")}
}

func headerGrant(login string) string { return `{"Kind":"header","Login":"` + login + `"}` }

func (r *rig) insertRun(bound run, kind, ref, grant, basis string) {
	r.t.Helper()
	digest := sha256.Sum256([]byte(bound.bearer))
	apitest.SeedExec(r.t, r.db, "a harness run bound to its session", `
		insert into harness_runs (id, kind, ref, session, winning_attempt, bearer_sha256, actor_grant, rewrite_basis, ends_at)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, nullif($8::text, '')::jsonb, now() + interval '1 hour')`,
		bound.id, kind, ref, bound.session, uuid.New(), digest[:], grant, basis)
}

const question = "Should the harness run ship the change to the reviewers today?"

// rewriteRun opens an ask and binds a run of Rewrite to it, as Dispatch does before the run's turn:
// the ask's row of the run, rewriting, and the wording the run shows its model.
func (r *rig) rewriteRun(grant string) (string, run) {
	r.t.Helper()
	ask := testserver.OpenAskAs(r.t, r.handler, r.issue, "harness-session", question)
	subject, err := reviewer.AskSubject(r.t.Context(), r.db, ask)
	if err != nil {
		r.t.Fatalf("read the ask's wording: %v", err)
	}
	bound := newRun()
	person, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		r.t.Fatal(err)
	}
	original, err := json.Marshal(model.TextWording{Body: subject.Text.Body, Options: subject.Text.Options, Multiple: subject.Text.Multiple})
	if err != nil {
		r.t.Fatal(err)
	}
	apitest.SeedExec(r.t, r.db, "the ask's row of the run", `
		insert into ask_rewrites (ask_id, run, state, asked_by, original, started_at, heartbeat_at)
		values ($1, $2, 'rewriting', $3, $4, now(), now() + interval '1 hour')`, ask, bound.id, person, original)
	basis, err := json.Marshal(apiharness.RewriteBasis{Run: bound.id.String(), Record: reviewer.Record{Text: subject.Text}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.insertRun(bound, "rewrite", ask, grant, string(basis))
	return ask, bound
}

// defineRun binds a run of Define to an unfinished definition of alice's.
func (r *rig) defineRun(grant string) (string, run) {
	r.t.Helper()
	ask := testserver.OpenAskAs(r.t, r.handler, r.issue, "harness-session", "Does the harness lease hold while the run defines its words?")
	definition := uuid.NewString()
	apitest.SeedExec(r.t, r.db, "the run's definition, unfinished", `
		insert into definitions (id, person, ask_id, project, words, attempts, started_at, heartbeat_at)
		values ($1, 'alice', $2, 'MCP', array['harness lease'], 1, now(), now() + interval '1 hour')`, definition, ask)
	bound := newRun()
	r.insertRun(bound, "define", definition, grant, "")
	return definition, bound
}

func (r *rig) post(bearer string, message any) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(message)
	if err != nil {
		r.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v2/mcp", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, request)
	return recorder
}

func callMeta(bound run, callID string) map[string]any {
	return map[string]any{
		legionacp.KeySessionID: bound.session.String(), legionacp.KeyRootSessionID: bound.session.String(),
		legionacp.KeyToolCallID: callID,
	}
}

func (r *rig) callTool(bound run, tool string, arguments any, callID string) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.callToolWith(bound.bearer, callMeta(bound, callID), tool, arguments)
}

func (r *rig) callToolWith(bearer string, meta map[string]any, tool string, arguments any) *httptest.ResponseRecorder {
	r.t.Helper()
	return r.post(bearer, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": arguments, "_meta": meta}})
}

type rpcAnswer struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool           `json:"isError"`
	Meta    map[string]any `json:"_meta"`
}

func (result toolResult) text() string {
	var texts []string
	for _, content := range result.Content {
		texts = append(texts, content.Text)
	}
	return strings.Join(texts, "\n")
}

// answer is the JSON-RPC result of a request the server took.
func (r *rig) answer(recorder *httptest.ResponseRecorder) json.RawMessage {
	r.t.Helper()
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("POST /api/v2/mcp answered %d: %s", recorder.Code, recorder.Body.String())
	}
	var answer rpcAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || answer.Error != nil {
		r.t.Fatalf("POST /api/v2/mcp answered no result (%v): %s", err, recorder.Body.String())
	}
	return answer.Result
}

func (r *rig) result(recorder *httptest.ResponseRecorder) toolResult {
	r.t.Helper()
	var result toolResult
	if err := json.Unmarshal(r.answer(recorder), &result); err != nil {
		r.t.Fatalf("read the tool result: %v: %s", err, recorder.Body.String())
	}
	return result
}

func (r *rig) toolNames(bearer string) []string {
	r.t.Helper()
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.answer(r.post(bearer, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})), &listed); err != nil {
		r.t.Fatalf("read tools/list: %v", err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func (r *rig) question(ask string) string {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/asks/"+ask, nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("GET /api/v2/asks/%s answered %d: %s", ask, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Question string `json:"question"`
	}](r.t, response).Question
}

type definitionRead struct {
	State       string                `json:"state"`
	Definitions []reviewer.Definition `json:"definitions"`
}

func (r *rig) definition(id string) definitionRead {
	r.t.Helper()
	response := apitest.DispatchRequest(r.t, r.handler, http.MethodGet, "/api/v2/definitions/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("GET /api/v2/definitions/%s answered %d: %s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[definitionRead](r.t, response)
}

func codeOf(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("read the refusal %s: %v", recorder.Body.String(), err)
	}
	return refusal.Code
}

func options(labels ...string) []map[string]string {
	listed := make([]map[string]string, len(labels))
	for i, label := range labels {
		listed[i] = map[string]string{"label": label, "description": ""}
	}
	return listed
}

// A run's bearer lists the two reads and its own feature's tool, and no other credential reaches the
// server.
func TestMCPListsToolsByCredential(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	_, rewrite := r.rewriteRun(headerGrant("alice"))
	_, define := r.defineRun(headerGrant("alice"))
	if got, want := r.toolNames(rewrite.bearer), []string{"dispatch_read", "dispatch_search", "submit_rewrite"}; !slices.Equal(got, want) {
		t.Errorf("a run of Rewrite lists %v, want %v", got, want)
	}
	if got, want := r.toolNames(define.bearer), []string{"dispatch_read", "dispatch_search", "record_definitions"}; !slices.Equal(got, want) {
		t.Errorf("a run of Define lists %v, want %v", got, want)
	}
	personal := testserver.PersonalTokenOwnedBy(t, r.db, "alice", model.ScopePerson)
	for name, bearer := range map[string]string{"no bearer": "", "a personal token": personal, "a run's bearer that no run holds": newRun().bearer} {
		if recorder := r.post(bearer, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: POST /api/v2/mcp answered %d, want 401: %s", name, recorder.Code, recorder.Body.String())
		}
	}
	signedIn := httptest.NewRequest(http.MethodPost, "/api/v2/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	signedIn.Header.Set("Content-Type", "application/json")
	signedIn.Header.Set("Accept", "application/json, text/event-stream")
	signedIn.Header.Set("X-Dispatch-User", "alice")
	recorder := httptest.NewRecorder()
	r.handler.ServeHTTP(recorder, signedIn)
	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("a signed-in person: POST /api/v2/mcp answered %d, want 401: %s", recorder.Code, recorder.Body.String())
	}
}

// A read tool's result is what the route answers the run's person.
func TestMCPReadIsTheRoutesAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	_, bound := r.rewriteRun(headerGrant("alice"))
	read := r.result(r.callTool(bound, "dispatch_read", map[string]string{"kind": "issue", "id": r.issue}, "read-1"))
	if read.IsError {
		t.Fatalf("dispatch_read of %s is an error: %s", r.issue, read.text())
	}
	type issue struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	var got issue
	if err := json.Unmarshal([]byte(read.text()), &got); err != nil {
		t.Fatalf("read the tool's issue: %v: %s", err, read.text())
	}
	want := apitest.DecodeBody[issue](t, apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue, nil, "alice"))
	if got != want || got.Key != r.issue {
		t.Errorf("dispatch_read answered %+v, and GET /api/v2/issues/%s answers alice %+v", got, r.issue, want)
	}
	missing := r.result(r.callTool(bound, "dispatch_read", map[string]string{"kind": "issue", "id": "MCP-9999"}, "read-2"))
	direct := apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/MCP-9999", nil, "alice")
	var gotCode, wantCode struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(missing.text()), &gotCode)
	_ = json.Unmarshal(direct.Body.Bytes(), &wantCode)
	if !missing.IsError || direct.Code != http.StatusNotFound || gotCode != wantCode || wantCode.Code == "" {
		t.Errorf("dispatch_read of a missing issue answered error=%v %s; the route answers %d %s", missing.IsError, missing.text(), direct.Code, direct.Body.String())
	}
	search := r.result(r.callTool(bound, "dispatch_search", map[string]any{"q": "harness"}, "search-1"))
	if directSearch := apitest.DispatchRequest(t, r.handler, http.MethodGet, "/api/v2/search-results?q=harness", nil, "alice"); search.IsError != (directSearch.Code >= 300) {
		t.Errorf("dispatch_search answered error=%v %s; the route answers %d %s", search.IsError, search.text(), directSearch.Code, directSearch.Body.String())
	}
}

// A run tool's write is keyed by its toolCallId: the same call sent again replays the kept answer.
func TestMCPWriteGoesThroughRequestKeys(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	ask, bound := r.rewriteRun(headerGrant("alice"))
	rewrite := map[string]any{"body": question + " Answer before the freeze.", "options": options("Yes", "No"), "multiple": false}
	first := r.result(r.callTool(bound, "submit_rewrite", rewrite, "submit-1"))
	if first.IsError {
		t.Fatalf("submit_rewrite is an error: %s", first.text())
	}
	if got := r.question(ask); got != rewrite["body"] {
		t.Fatalf("the ask reads %q after the submit, want %q", got, rewrite["body"])
	}
	again := r.result(r.callTool(bound, "submit_rewrite", rewrite, "submit-1"))
	if again.IsError || again.Meta["dev.theorem.dispatch/replayed"] != true || again.text() != first.text() {
		t.Errorf("the same call sent again answered error=%v meta=%v %s, want the replay of %s", again.IsError, again.Meta, again.text(), first.text())
	}
}

// A run's bearer is taken only at POST /api/v2/mcp, only while its run is open, and only for calls
// that name the run's own root session.
func TestMCPBearerOnlyForItsRunAndSession(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	_, rewrite := r.rewriteRun(headerGrant("alice"))
	_, define := r.defineRun(headerGrant("alice"))
	read := map[string]string{"kind": "issue", "id": r.issue}
	for name, meta := range map[string]map[string]any{
		"another run's session": callMeta(define, "session-1"),
		"another root session": {
			legionacp.KeySessionID: rewrite.session.String(), legionacp.KeyRootSessionID: define.session.String(), legionacp.KeyToolCallID: "session-2",
		},
		"no session": {legionacp.KeyToolCallID: "session-3"},
	} {
		if recorder := r.callToolWith(rewrite.bearer, meta, "dispatch_read", read); recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: answered %d, want 401: %s", name, recorder.Code, recorder.Body.String())
		}
	}
	if result := r.result(r.callTool(rewrite, "dispatch_read", read, "session-4")); result.IsError {
		t.Errorf("a call of the run's own session is an error: %s", result.text())
	}
	apitest.SeedExec(t, r.db, "the end of the run of Define", `update harness_runs set state = 'ended' where id = $1`, define.id)
	if recorder := r.callTool(define, "dispatch_read", read, "session-5"); recorder.Code != http.StatusUnauthorized {
		t.Errorf("an ended run's bearer answered %d, want 401: %s", recorder.Code, recorder.Body.String())
	}
	for _, target := range []string{"/api/v1/issues/" + r.issue, "/api/v2/issues/" + r.issue} {
		response := apitest.AgentRequest(t, r.handler, http.MethodGet, target, nil, rewrite.bearer)
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), core.RunGrantOffItsRoute) {
			t.Errorf("GET %s with a run's bearer answered %d %s, want 401 saying %q", target, response.Code, response.Body.String(), core.RunGrantOffItsRoute)
		}
	}
}

// Each call resolves the run's grant again: a token revoked between two calls refuses the second.
func TestMCPGrantCheckedAtEachCall(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	testserver.PersonalTokenOwnedBy(t, r.db, "alice", model.ScopePerson)
	var token string
	if err := r.db.Pool.QueryRow(t.Context(), `select id::text from agent_tokens where owner = 'alice' and name = 'probe'`).Scan(&token); err != nil {
		t.Fatalf("read the token's id: %v", err)
	}
	_, bound := r.rewriteRun(`{"Kind":"token","Login":"alice","TokenID":"` + token + `"}`)
	read := map[string]string{"kind": "issue", "id": r.issue}
	if result := r.result(r.callTool(bound, "dispatch_read", read, "grant-1")); result.IsError {
		t.Fatalf("a read under the token's grant is an error: %s", result.text())
	}
	apitest.SeedExec(t, r.db, "the revocation of the run's token", `update agent_tokens set revoked_at = now() where id = $1`, token)
	if recorder := r.callTool(bound, "dispatch_read", read, "grant-2"); recorder.Code != http.StatusUnauthorized {
		t.Errorf("a call after the token's revocation answered %d, want 401: %s", recorder.Code, recorder.Body.String())
	}
}

// The server keeps no session: a tools/call with no initialize and no Mcp-Session-Id is served, as
// any process of the deployment serves it.
func TestMCPAnyPodServes(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	_, bound := r.rewriteRun(headerGrant("alice"))
	read := map[string]string{"kind": "issue", "id": r.issue}
	for _, callID := range []string{"pod-1", "pod-2"} {
		if result := r.result(r.callTool(bound, "dispatch_read", read, callID)); result.IsError {
			t.Errorf("call %s is an error: %s", callID, result.text())
		}
	}
	initialize := r.post(bound.bearer, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "harness", "version": "1"},
	}})
	r.answer(initialize)
}

// A tools/call runs only where the deployment's provenance confirms it.
func TestMCPStaleCallRefused(t *testing.T) {
	t.Parallel()
	read := map[string]string{"kind": "issue", "id": "MCP-1"}
	t.Run("no provenance source", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, false)
		_, bound := r.rewriteRun(headerGrant("alice"))
		recorder := r.callTool(bound, "dispatch_read", read, "stale-1")
		if recorder.Code != http.StatusConflict || codeOf(t, recorder) != "STALE_HARNESS_CALL" {
			t.Errorf("a call with no provenance source answered %d %s, want 409 STALE_HARNESS_CALL", recorder.Code, recorder.Body.String())
		}
		if names := r.toolNames(bound.bearer); len(names) != 3 {
			t.Errorf("tools/list, which is no tool call, lists %v", names)
		}
	})
	t.Run("facts the call does not match", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, true)
		_, bound := r.rewriteRun(headerGrant("alice"))
		confirmed := core.ToolCallFacts{Session: bound.session, Root: bound.session, Server: "dispatch", LiveEpoch: true}
		other := confirmed
		other.Server = "github"
		stale := confirmed
		stale.LiveEpoch = false
		elsewhere := confirmed
		elsewhere.Root = uuid.New()
		for callID, facts := range map[string]core.ToolCallFacts{"other-server": other, "stale-epoch": stale, "other-root": elsewhere, "other-call": confirmed} {
			if callID != "other-call" {
				facts.ToolCallID = callID
			}
			r.provenance.answer(callID, facts)
			if recorder := r.callTool(bound, "dispatch_read", read, callID); recorder.Code != http.StatusConflict || codeOf(t, recorder) != "STALE_HARNESS_CALL" {
				t.Errorf("%s: answered %d %s, want 409 STALE_HARNESS_CALL", callID, recorder.Code, recorder.Body.String())
			}
		}
		meta := callMeta(bound, "")
		delete(meta, legionacp.KeyToolCallID)
		if recorder := r.callToolWith(bound.bearer, meta, "dispatch_read", read); recorder.Code != http.StatusConflict {
			t.Errorf("a call with no toolCallId answered %d, want 409: %s", recorder.Code, recorder.Body.String())
		}
	})
}

// submit_rewrite applies only a rewrite that keeps every rule of what a rewrite keeps, and applies the
// run's first turn once.
func TestMCPSubmitRewriteGuards(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	ask, bound := r.rewriteRun(headerGrant("alice"))
	short := map[string]any{"body": "Ship?", "options": options("Yes", "No"), "multiple": false}
	if result := r.result(r.callTool(bound, "submit_rewrite", short, "guard-1")); !result.IsError || !strings.Contains(result.text(), "words") {
		t.Errorf("a rewrite with a third of the words answered error=%v %s, want the rule it breaks", result.IsError, result.text())
	}
	if got := r.question(ask); got != question {
		t.Fatalf("the ask reads %q after a rewrite that breaks a rule, want %q", got, question)
	}
	applied := map[string]any{"body": question + " Answer by the end of the day.", "options": options("Yes", "No"), "multiple": false}
	if result := r.result(r.callTool(bound, "submit_rewrite", applied, "guard-2")); result.IsError {
		t.Fatalf("a rewrite that keeps the rules is an error: %s", result.text())
	}
	again := map[string]any{"body": question + " Answer by noon.", "options": options("Yes", "No"), "multiple": false}
	if result := r.result(r.callTool(bound, "submit_rewrite", again, "guard-3")); !result.IsError {
		t.Errorf("a second submit of the first turn is no error: %s", result.text())
	}
	if got := r.question(ask); got != applied["body"] {
		t.Errorf("the ask reads %q, want the one applied rewrite %q", got, applied["body"])
	}
}

// record_definitions records a run's definitions once.
func TestMCPRecordDefinitionsOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, true)
	definition, bound := r.defineRun(headerGrant("alice"))
	const meaning = "The hold a harness session has on its run."
	first := map[string]any{"definitions": []map[string]any{{"words": "harness lease", "meaning": meaning, "links": []string{}}}}
	recorded := r.result(r.callTool(bound, "record_definitions", first, "define-1"))
	if recorded.IsError {
		t.Fatalf("record_definitions is an error: %s", recorded.text())
	}
	if read := r.definition(definition); read.State != "defined" || len(read.Definitions) != 1 || read.Definitions[0].Meaning != meaning {
		t.Fatalf("the definition reads %+v after the record", read)
	}
	second := map[string]any{"definitions": []map[string]any{{"words": "harness lease", "meaning": "Something else.", "links": []string{}}}}
	if result := r.result(r.callTool(bound, "record_definitions", second, "define-2")); !result.IsError {
		t.Errorf("a second record is no error: %s", result.text())
	}
	if replay := r.result(r.callTool(bound, "record_definitions", first, "define-1")); replay.IsError || replay.Meta["dev.theorem.dispatch/replayed"] != true {
		t.Errorf("the first call sent again answered error=%v meta=%v %s, want its replay", replay.IsError, replay.Meta, replay.text())
	}
	if read := r.definition(definition); len(read.Definitions) != 1 || read.Definitions[0].Meaning != meaning {
		t.Errorf("the definition reads %+v, want the first record alone", read)
	}
}
