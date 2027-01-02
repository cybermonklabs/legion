//go:build testhooks

package writes_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateRefusalGoldens = flag.Bool("updateRefusalGoldens", false, "rewrite testdata/refusal-bytes.json")

var refusalFixtureTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type apiRefusalBytes struct {
	Status        int           `json:"status"`
	ContentType   string        `json:"content_type"`
	Headers       http.Header   `json:"headers"`
	Body          string        `json:"body"`
	MessageChange messageChange `json:"message_change,omitzero"`
}

type messageChange struct {
	Kind        string `json:"kind"`
	PullRequest int    `json:"pull_request"`
}

var (
	upstreamTextReplaced        = messageChange{Kind: "fixed message in place of upstream error text", PullRequest: 16247}
	brokerMalformedCodeReplaced = messageChange{Kind: "fixed message and declared code in place of the broker's malformed code (R2, R7)", PullRequest: 16247}
	brokerPageReplaced          = messageChange{Kind: "fixed message and declared code in place of the broker's page, which has no code (R2, R7)", PullRequest: 16247}
	testHookTextReplaced        = messageChange{Kind: "fixed message in place of upstream error text", PullRequest: 11667}
	limitedTokenRoutesNamed     = messageChange{Kind: "limited-token message", PullRequest: 6997}
	introspectionRoutesNamed    = messageChange{Kind: "limited-token message", PullRequest: 10744}
	parentStatusRuleRestated    = messageChange{Kind: "parent-status rule's message", PullRequest: 9762}
)

type apiRefusalRows map[string]apiRefusalBytes

func captureAPIRefusal(response *httptest.ResponseRecorder) apiRefusalBytes {
	header := response.Result().Header
	kept := make(http.Header)
	for _, key := range []string{"Retry-After", "Allow", "Deprecation", "Link", "Idempotency-Replayed"} {
		if values, ok := header[http.CanonicalHeaderKey(key)]; ok {
			kept[key] = values
		}
	}
	return apiRefusalBytes{Status: response.Code, ContentType: header.Get("Content-Type"), Headers: kept, Body: response.Body.String()}
}

func (rows apiRefusalRows) RecordChanged(t *testing.T, change messageChange, name, code string, status int, response *httptest.ResponseRecorder) {
	t.Helper()
	rows.Record(t, name, code, status, response)
	row := rows[name]
	row.MessageChange = change
	rows[name] = row
}

func (rows apiRefusalRows) Record(t *testing.T, name, code string, status int, response *httptest.ResponseRecorder) {
	t.Helper()
	if _, exists := rows[name]; exists {
		t.Fatalf("duplicate refusal row %q", name)
	}
	var body struct {
		Code string `json:"code"`
	}
	if code != "" {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: decode refusal %q: %v", name, response.Body.String(), err)
			return
		}
	}
	if response.Code != status || body.Code != code {
		t.Errorf("%s: got %d %s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	rows[name] = captureAPIRefusal(response)
}

func compareRefusalRows[T any](t *testing.T, got, want map[string]T) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if actual, ok := got[name]; !ok {
			t.Errorf("missing refusal row %q", name)
		} else if !reflect.DeepEqual(actual, want[name]) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, actual, want[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			t.Errorf("extra refusal row %q", name)
		}
	}
}

// TestEachAPIRefusalKeepsItsBytes holds the status, content type, kept headers and body of each
// refusal it brings about to its row of testdata/refusal-bytes.json. The rows hold refusals of the
// layers routes share (identity and tokens, the query and body decoders, the body drain, the keyed
// layer, the closed-issue upload layer and the test hooks), a kept refusal's replay, the refusals
// the secrets broker answers, each fixed message that stands in place of an upstream's text
// (TestEachFixedMessageHasARefusalRow), and each rich body a handler writes, each on the versions
// its rows name. A row whose message was changed on purpose names the reason and the pull request.
// A refusal whose bytes change on every run, as an upstream's error text with a random port does,
// has no row. Rewrite the file with -updateRefusalGoldens only where an answer is meant to change;
// the test compares or writes it only once every group of rows ran to its end and no row failed.
func TestEachAPIRefusalKeepsItsBytes(t *testing.T) {
	t.Parallel()
	storetest.SkipWithoutDatabase(t)
	databases := []struct {
		name string
		rows func(*testing.T, apiRefusalRows)
	}{
		{"tokens, subscribers and one server", onOneRefusalDatabase(apiBrokerRefusalRows, apiBoxSignInRefusalRows,
			apiBrokerFixedMessageRows, apiKeptUpstreamRefusalRows,
			apiLimitedTokenRefusalRows, apiINFRA979TokenRefusalRows, apiSubscriberRefusalRows, apiOneServerRefusalRows)},
		{"linked read, claim and map", onOneRefusalDatabase(apiLinkedReadRefusalRows, apiClaimListenerRefusalRows,
			apiIssueMapRefusalRows)},
		{"architecture, spec form, broadcast and upload", onOneRefusalDatabase(apiArchitectureSourceRefusalRows, apiSpecFormRefusalRows,
			apiBroadcastRefusalRows, apiUploadPreconditionRefusalRows)},
		{"check run, message replies, contended claim and test hooks", onOneRefusalDatabase(apiCheckRunRefusalRows,
			apiMessageReplyRefusalRows, apiContendedClaimRefusalRows, apiTestHookRefusalRows)},
		{"kept role reply, schema and stop", onOneRefusalDatabase(apiKeptRoleReplyRefusalRows, apiOutsideSchemaRefusalRows,
			apiAgentStopRefusalRows)},
	}
	found := make([]apiRefusalRows, len(databases))
	ended := make([]bool, len(databases))
	t.Run("databases", func(t *testing.T) {
		var running sync.WaitGroup
		for index, database := range databases {
			found[index] = make(apiRefusalRows)
			running.Go(func() {
				// Not parallel: the databases run together in this test's own slot, since a parallel subtest waits for a slot behind every parallel test of the binary.
				t.Run(database.name, func(t *testing.T) {
					database.rows(t, found[index])
					ended[index] = true
				})
			})
		}
		running.Wait()
	})
	var unended []string
	for index, database := range databases {
		if !ended[index] {
			unended = append(unended, database.name)
		}
	}
	if len(unended) > 0 {
		t.Fatalf("the rows of %s did not run to their end, so the golden is neither compared nor written", strings.Join(unended, "; "))
	}
	rows := make(apiRefusalRows)
	for _, group := range found {
		for name, row := range group {
			if _, exists := rows[name]; exists {
				t.Errorf("duplicate refusal row %q", name)
			}
			rows[name] = row
		}
	}

	if t.Failed() {
		return
	}
	const path = "../../testdata/refusal-bytes.json"
	if *updateRefusalGoldens {
		data, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(formattedLists(data), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want apiRefusalRows
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	compareRefusalRows(t, rows, want)
}

var listOfOneText = regexp.MustCompile(`(?m)^(.*)\[\n +(".*")\n +\](,?)$`)

// formattedLists puts each list of one text on one line where it fits the 100 columns of biome.json, as the check of the
// repository's format wants it.
func formattedLists(data []byte) []byte {
	return listOfOneText.ReplaceAllFunc(data, func(list []byte) []byte {
		if line := listOfOneText.ReplaceAll(list, []byte("$1[$2]$3")); utf8.RuneCount(line) <= 100 {
			return line
		}
		return list
	})
}

func onOneRefusalDatabase(groups ...func(*testing.T, apiRefusalRows, *store.Store)) func(*testing.T, apiRefusalRows) {
	return func(t *testing.T, rows apiRefusalRows) {
		database := storetest.Open(t)
		for _, group := range groups {
			group(t, rows, database)
		}
	}
}

func apiOneServerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	options := testserver.NearCopyVerdictOptions(t)
	options.ParentStatusRuleProjects = []string{apitest.RuleProject}
	options.Clock = clocktest.New(refusalFixtureTime)
	options.Store = database
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	apiBasicRefusalRows(t, rows, handler)
	apiKeyReplayRefusalRows(t, rows, handler, database)
	apiIssueRefusalRows(t, rows, handler, database)
	apiDocumentRefusalRows(t, rows, handler, served)
	apiINFRA979LayerRefusalRows(t, rows, handler)
	apiINFRA979RefusalRows(t, rows, handler, database)
}

func serveRefusalRequest(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireRefusalSetup(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("set up refusal: got %d %s, want %d", response.Code, response.Body.String(), status)
	}
}

func apiBasicRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler) {
	t.Helper()
	rows.Record(t, "v1/plain", "NOT_FOUND", 404, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, "alice"))
	rows.Record(t, "v1/authentication", "NO_IDENTITY", 401, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, ""))
	rows.Record(t, "v2/plain", "ISSUE_NOT_FOUND", 404, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1", nil, "alice"))
	rows.Record(t, "v2/query-key-unknown", "QUERY_KEY_UNKNOWN", 400, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1?unknown=1", nil, "alice"))
	decoded := httptest.NewRequest(http.MethodPost, "/api/v2/issues", strings.NewReader("{"))
	decoded.Header.Set("X-Dispatch-User", "alice")
	decoded.Header.Set("Content-Type", "application/json")
	rows.Record(t, "v2/decode", "INVALID_JSON", 400, serveRefusalRequest(handler, decoded))

	drain := func(target string, size int64) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, target, apitest.EndlessBody(size))
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.DispatchLoginHeader, "bob")
		request.Header.Set("Content-Type", "application/json")
		return serveRefusalRequest(handler, request)
	}
	const message, create = "/api/v1/issues/NOPE-1/messages", "/api/v2/issues"
	requireRefusalSetup(t, drain(message, 512), http.StatusConflict)
	rows.Record(t, "v1/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413, drain(message, core.MaxJSONRequestBytesForTest+1))
	requireRefusalSetup(t, drain(create, 512), http.StatusConflict)
	rows.Record(t, "v2/drain-too-large", "REQUEST_TOO_LARGE", 413, drain(create, testserver.TableRoute(t, http.MethodPost+" "+create).BodyLimit.Bytes+1))

	reader := apitest.MintPersonalToken(t, handler, "alice", "scope-missing", []string{model.ScopeRead})
	rows.Record(t, "v2/scope-missing", "OAUTH_SCOPE_REQUIRED", 403, apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/nodes", nil, reader.Token))
}

func apiKeyReplayRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	const pattern = "/api/v1/refusal/{thing}/writes"
	rig := testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Store: database, Clock: clocktest.New(refusalFixtureTime)}, pattern,
		func(_ int32, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", core.KeyedAnswerKeptForTest+1))
		})
	large := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/refusal/a/writes", nil, "alice", "large-fixed-answer")
	}
	first := large()
	requireRefusalSetup(t, first, http.StatusCreated)
	if first.Body.Len() != core.KeyedAnswerKeptForTest+1 {
		t.Fatalf("first keyed answer: got %d bytes, want %d", first.Body.Len(), core.KeyedAnswerKeptForTest+1)
	}
	again := large()
	rows.Record(t, "v1/answer-not-kept-2xx", "ANSWER_NOT_KEPT", 201, again)
	if !apitest.Replayed(again) || rig.Runs.Load() != 1 {
		t.Fatal("the oversized keyed answer was not replayed as its original status")
	}
	largeV2 := rig.V2Writes(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, strings.Repeat("x", core.KeyedAnswerKeptForTest+1))
	})
	sendV2 := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, largeV2, http.MethodPost, "/api/v2/test/a/writes", nil, "alice", "large-fixed-v2-answer")
	}
	requireRefusalSetup(t, sendV2(), http.StatusCreated)
	rows.Record(t, "v2/answer-not-kept-2xx", "ANSWER_NOT_KEPT", 201, sendV2())

	refuse := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "GOLD"}, "alice", "fixed-kept-refusal")
	}
	apitest.CreateTestProject(t, handler, "GOLD")
	first, again = refuse(), refuse()
	requireRefusalSetup(t, first, http.StatusBadRequest)
	if !apitest.Replayed(again) || first.Body.String() != again.Body.String() {
		t.Fatal("the keyed refusal did not replay the first refusal's bytes")
	}
	rows.Record(t, "v1/kept-refusal-replayed", "INVALID_ISSUE", 400, again)
	createV2 := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", "fixed-v2-reused-key")
	}
	requireRefusalSetup(t, createV2(map[string]any{"project": "GOLD"}), http.StatusBadRequest)
	rows.Record(t, "v2/key-reused", "KEY_REUSED", 422, createV2(map[string]any{"project": "GOLD", "title": "Another"}))

	const statusPattern = "/api/v1/issues/{key}/status-change"
	const target = "/api/v1/issues/GOLD-1/status-change"
	const key = "fixed-status-only"
	body := map[string]any{"status": "in_progress"}
	point := core.StatusChangeRecoveryForTest{Changed: []core.StatusChangeEntryForTest{{Key: "GOLD-1", Status: "in_progress", PreviousLastSeq: 7}}}
	testserver.HoldRequestKey(t, database, apitest.HeldKey{
		Login: "alice", Key: key, Status: new(http.StatusConflict), Recovery: point, Pattern: statusPattern,
		Request: apitest.JsonRequest(t, http.MethodPost, target, body, map[string]string{"key": "GOLD-1"}),
	})
	apitest.SeedExec(t, database, "a status-change answer whose body was not kept",
		`update request_keys set response = null, committed_at = $1 where login = 'alice' and idempotency_key = $2`,
		refusalFixtureTime, key)
	response := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	rows.Record(t, "v1/status-change-answer-not-kept", "ANSWER_NOT_KEPT", 409, response)
	if refused := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, response); !apitest.Replayed(response) || !reflect.DeepEqual(refused.Changed, point.Changed) {
		t.Fatalf("status-only keyed answer omitted its recovery entry: %s", response.Body.String())
	}

	keptRefusal := func(pattern, target string, pathValues map[string]string, key string, status int, stored string) *httptest.ResponseRecorder {
		body := map[string]any{"state": "approved"}
		testserver.HoldRequestKey(t, database, apitest.HeldKey{
			Login: "alice", Key: key, Status: &status, Pattern: pattern,
			Request: apitest.JsonRequest(t, http.MethodPost, target, body, pathValues),
		})
		apitest.SeedExec(t, database, "a refusal an earlier build kept",
			`update request_keys set response = $2, headers = $3 where login = 'alice' and idempotency_key = $1`,
			key, []byte(stored), []byte(`{"Content-Type":["application/json"]}`))
		return apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	}
	rows.RecordChanged(t, upstreamTextReplaced, "v1/kept-broker-refusal-replayed", "DECIDE_ON_BROKER_PAGE", http.StatusForbidden, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-broker-refusal", http.StatusForbidden, refusalBrokerDeclared))
	rows.Record(t, "v1/kept-own-broker-route-refusal-replayed", "INVALID_DECISION", http.StatusBadRequest, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-own-refusal", http.StatusBadRequest, `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`+"\n"))
}

func apiIssueRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	apitest.CreateTestProject(t, handler, apitest.RuleProject)
	rule := testserver.RuleRig{Handler: handler, Database: database}
	parent := rule.File(t, "Refusal parent", "in_progress", "")
	_ = rule.File(t, "Open child in the same project", "in_progress", parent)
	rows.RecordChanged(t, parentStatusRuleRestated, "v1/parent-status-conflict", "PARENT_STATUS_CONFLICT", 409, rule.Send(t, apitest.RuleWrite{Method: http.MethodPatch, Path: "/api/v1/issues/" + parent, Body: map[string]any{"status": "done"}}))
	statusPath := "/api/v1/issues/" + parent + "/status-change"
	rows.RecordChanged(t, parentStatusRuleRestated, "v1/status-change-conflict", "PARENT_STATUS_CONFLICT", 409, rule.Send(t, apitest.StatusChangeOf(parent, map[string]any{"status": "done"})))
	patch := func(key string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, body, "alice")
	}
	rows.RecordChanged(t, parentStatusRuleRestated, "v2/parent-status-conflict", "PARENT_STATUS_CONFLICT", 409, patch(parent, map[string]any{"status": "done"}))
	rows.RecordChanged(t, parentStatusRuleRestated, "v2/status-change-conflict", "PARENT_STATUS_CONFLICT", 409, patch(parent, map[string]any{"status": "done", "dry_run": true}))
	rows.Record(t, "v2/status-change-refusal", "STATUS_CHANGE_INPUT", 400, patch(parent, map[string]any{"include_children": true}))
	rows.Record(t, "v2/issue-changed", "ISSUE_CHANGED", 409, patch(parent, map[string]any{"title": "Renamed", "expected_sequence": 1}))
	rows.Record(t, "v1/status-change-refusal", "STATUS_CHANGE_INPUT", 400, rule.Send(t, apitest.StatusChangeOf(parent, map[string]any{})))
	rows.Record(t, "v1/status-change-layer-refusal", "NO_IDENTITY", 401, apitest.DispatchRequest(t, handler, http.MethodPost, statusPath, map[string]any{"status": "done"}, ""))

	foreignParent := rule.File(t, "Parent of a foreign child", "in_progress", "")
	apitest.CreateTestProject(t, handler, "SIDE")
	foreignChild := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SIDE", "title": "Open child in another project"}, "alice")).Key
	apitest.SeedExec(t, database, "a foreign child", `update issues set parent_key = $1 where key = $2`, foreignParent, foreignChild)
	retro := map[string]any{"status": "retro", "refuse_open_foreign_children": true}
	rows.Record(t, "v1/foreign-child-open", "FOREIGN_CHILD_OPEN", 409, rule.Send(t, apitest.RuleWrite{Method: http.MethodPatch, Path: "/api/v1/issues/" + foreignParent, Body: retro}))
	rows.Record(t, "v2/foreign-child-open", "FOREIGN_CHILD_OPEN", 409, patch(foreignParent, retro))

	for i := 1; i <= 2; i++ {
		askID, documentID := apitest.ChosenID("a0000002", i), apitest.ChosenID("f0000100", i+6)
		apitest.SeedExec(t, database, "a question document with a fixed id",
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			 values ($1::uuid, $2, $3, $4, $5, 'doc', $6::jsonb)`,
			documentID, parent, apitest.RuleProject, fmt.Sprintf("refusal-question-%d-md", i), fmt.Sprintf("refusal-question-%d.md", i), apitest.IdPrefixAuthor)
		apitest.SeedAsk(t, database, parent, askID, fmt.Sprintf("Which path %d?", i))
		facts.ExecItems(t, database.Pool,
			`update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1::uuid`,
			askID, documentID)
	}
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/id-prefix-candidates", contracts.IDAmbiguous, 409,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/asks/a0000002", nil, "alice"))
	}

	duplicate := map[string]any{"project": "GOLD", "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe}
	requireRefusalSetup(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicate, "alice"), http.StatusCreated)
	rows.Record(t, "v1/issue-duplicate", "POSSIBLE_DUPLICATE", 409, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicate, "alice"))
	rows.Record(t, "v2/issue-duplicate", "POSSIBLE_DUPLICATE", 409, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", duplicate, "alice"))

	statePath := "/api/v1/me/issues/" + parent + "/state"
	requireRefusalSetup(t, apitest.DispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"kept"}}, "alice"), http.StatusOK)
	rows.Record(t, "v1/user-state-stale", "STATE_STALE", 409, apitest.DispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"stale"}}, "alice"))
	markPath := "/api/v2/me/marks/issue/" + parent
	requireRefusalSetup(t, apitest.DispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": true,
		"pinned_items": []map[string]any{{"kind": "event", "id": "7"}}}, "alice"), http.StatusOK)
	rows.Record(t, "v2/mark-stale", "PRECONDITION_FAILED", 409, apitest.DispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": false}, "alice"))

	live := &apitest.LiveRegistry{}
	live.Set("session-one", "session-two")
	claimHandler, claimDB, _ := testserver.ClaimHandlerOn(t, live, testserver.TestServerOptions{Store: database, IssuesTestOptions: apitest.IssuesTestOptions{ClaimWalkBound: apitest.PastTheRun}})
	apitest.SeedExec(t, claimDB, "an existing claim at a fixed time", `update issues set claimed_by = '{"kind":"session","id":"session-one"}', claimed_at = $1 where key = $2`, refusalFixtureTime, parent)
	for version, method := range map[string]string{"v1": http.MethodPost, "v2": http.MethodPut} {
		rows.Record(t, version+"/issue-claimed", "ISSUE_CLAIMED", 409, apitest.BearerRequest(t, claimHandler, method, "/api/"+version+"/issues/"+parent+"/claim", map[string]any{
			"actor": apitest.ClaimActorBody("session-two", "Second agent"),
		}))
	}
}

type lostRefusalEdit struct{ docs.API }

func (lostRefusalEdit) ApplyOps(_ context.Context, _ string, _ []model.EditOp, _ model.Actor, _ *model.EditPrecondition) (docs.EditOutcome, error) {
	return docs.EditOutcome{}, &docs.ErrEditLost{Ops: []int{0}, Participants: []model.Actor{{Kind: "user", ID: "bob"}}}
}

type lostSuggestionEdit struct{ docs.API }

func (lostSuggestionEdit) ApplyOps(_ context.Context, _ string, _ []model.EditOp, _ model.Actor, _ *model.EditPrecondition) (docs.EditOutcome, error) {
	return docs.EditOutcome{}, &docs.ErrEditLost{Suggestion: "Changed.", Participants: []model.Actor{{Kind: "user", ID: "bob"}}}
}

func apiDocumentRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, served *api.ServerForTest) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "DOCS", "Refusals on document edits", "Body.\n\nShared line.\n\nShared line.\n")
	editID := apitest.ChosenID("f0000100", 3)
	apitest.SeedExec(t, api.ServerDepsForTest(served).Store, "an edit document with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		 values ($1, $2, 'DOCS', 'edit-fixture-md', 'edit-fixture.md', 'doc', $3)`,
		editID, issue.Key, apitest.IdPrefixAuthor)
	apitest.SeedExec(t, api.ServerDepsForTest(served).Store, "the edit document's live text",
		`insert into doc_updates (artifact_id, version, update)
		 select $1, version, update from doc_updates where artifact_id = $2`,
		editID, issue.PrimaryArtifactID)
	edit := func(version string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+editID+"/edits", body)
	}
	body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "Changed."}}, "actor": apitest.SessionActor()}
	stale := maps.Clone(body)
	stale["precondition"] = map[string]string{"document": "sha256:" + strings.Repeat("0", 64)}
	ambiguous := maps.Clone(body)
	ambiguous["ops"] = []map[string]any{{"op": "replace", "find": "Shared line.", "with": "Changed."}}
	original := api.ServerDepsForTest(served).Docs
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/edit-precondition", "PRECONDITION_FAILED", 409, edit(version, stale))
		rows.Record(t, version+"/ambiguous-target", "TARGET_AMBIGUOUS", 409, edit(version, ambiguous))
		api.ServerDepsForTest(served).Docs = lostRefusalEdit{original}
		rows.Record(t, version+"/edit-lost", "EDIT_LOST_TO_CONCURRENT_CHANGE", 409, edit(version, body))
		api.ServerDepsForTest(served).Docs = lostSuggestionEdit{original}
		rows.Record(t, version+"/edit-lost-suggestion", "EDIT_LOST_TO_CONCURRENT_CHANGE", 409, edit(version, body))
		api.ServerDepsForTest(served).Docs = original
	}

	apitest.SeedExec(t, api.ServerDepsForTest(served).Store, "a delete mark at a fixed time",
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		 values ($1, $2, '{"kind":"user","id":"alice"}', 1)`,
		editID, refusalFixtureTime)
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/artifact-deleted", "ARTIFACT_DELETED", http.StatusGone,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+editID, nil, "alice"))
	}
}

func apiSpecFormRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	form := testserver.NewSpecFormTree(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{SpecRoots: "ACME-1"}, Clock: clocktest.New(refusalFixtureTime), Store: database})
	apitest.SeedExec(t, form.Database, "an issue under the spec root",
		`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		 values ('ACME-3', 'ACME', 3, 'A document that breaks the form', $1, $2, 'Z')`,
		form.Root, apitest.IdPrefixAuthor)
	id := apitest.ChosenID("f0000100", 1)
	apitest.SeedExec(t, form.Database, "a spec artifact with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		 values ($1, 'ACME-3', 'ACME', 'spec', 'spec.md', 'doc', true, $2)`,
		id, apitest.IdPrefixAuthor)
	fault := testserver.FormFaults[0]
	apitest.SeedExec(t, form.Database, "a broken version of the spec", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`, id, fault.Document(fault.Broken))
	rows.Record(t, "v1/spec-form", "SPEC_FORM", 409, apitest.ReviewFormVersion(t, form.Handler, id, 1, "approved"))
	rows.Record(t, "v2/spec-form", "SPEC_FORM", 409,
		apitest.DispatchRequest(t, form.Handler, http.MethodPost, "/api/v2/artifacts/"+id+"/approval-requests", map[string]any{}, "alice"))
}

const (
	refusalBrokerDeclared = `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide on the broker's page",` +
		`"approve_url":"https://secrets.example.test/approve/rec1","answer_id":"answer-fixed-1"}` + "\n"
	refusalBrokerUndeclared = `{"code":"GRANT_SHIFTING","error":"a code a newer broker answers","answer_id":"answer-fixed-2"}` + "\n"
)

func apiBrokerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	broker := apitest.NewRefusingBroker(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL}, Clock: clocktest.New(refusalFixtureTime), Store: database})
	const declared, undeclared = refusalBrokerDeclared, refusalBrokerUndeclared
	for _, row := range []struct {
		name, method, target, body, code string
		status, result                   int
		input                            any
		change                           messageChange
	}{
		{"v1/broker-declared", http.MethodPost, "/api/v1/credential-requests/rec1/approve", declared, "DECIDE_ON_BROKER_PAGE", 403, 403, nil, upstreamTextReplaced},
		{"v1/broker-undeclared", http.MethodPost, "/api/v1/credential-grants/grant1/revoke", undeclared, "GRANT_SHIFTING", 409, 409, nil, upstreamTextReplaced},
		{"v1/broker-code-shape", http.MethodPost, "/api/v1/credential-grants/grant1/revoke", `{"code":"bad-code","error":"a refusal with a nonconforming code"}` + "\n", "AGENT_SECRETS_UNAVAILABLE", 409, 409, nil, brokerMalformedCodeReplaced},
		{"v1/broker-gateway-html", http.MethodGet, "/api/v1/credential-grants?approver=me", `<html>Bad Gateway</html>`, "AGENT_SECRETS_UNAVAILABLE", 502, 502, nil, brokerPageReplaced},
		{"v2/broker-declared", http.MethodPut, "/api/v2/credential-requests/rec1/state", declared, "DECIDE_ON_BROKER_PAGE", 403, 403, map[string]any{"state": "approved"}, upstreamTextReplaced},
		{"v2/broker-undeclared", http.MethodDelete, "/api/v2/credential-grants/grant1", undeclared, "AGENT_SECRETS_REFUSAL_UNDECLARED", 409, 502, nil, upstreamTextReplaced},
	} {
		broker.Refuse(row.status, row.body, "")
		response := apitest.DispatchRequest(t, handler, row.method, row.target, row.input, "alice")
		if calls := broker.Calls(); len(calls) != 1 {
			t.Fatalf("%s: got %v broker calls, want one", row.name, calls)
		}
		rows.RecordChanged(t, row.change, row.name, row.code, row.result, response)
	}

	own := func(name, key, code string, status int, body any) {
		t.Helper()
		const approve = "/api/v1/credential-requests/rec1/approve"
		first := apitest.KeyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		again := apitest.KeyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		if again.Body.String() != first.Body.String() {
			t.Errorf("%s: the repeat %q is not the first answer %q", name, again.Body, first.Body)
		}
		rows.Record(t, name, code, status, first)
		rows.Record(t, name+"-repeat", code, status, again)
	}
	broker.Refuse(http.StatusForbidden, refusalBrokerDeclared, "")
	own("v1/broker-route-invalid-decision", "own-invalid-decision", "INVALID_DECISION", http.StatusBadRequest, []any{})
	own("v1/broker-route-too-large", "own-too-large", "REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, strings.Repeat("x", int(core.MaxJSONRequestBytesForTest)))
	if calls := broker.Calls(); len(calls) != 0 {
		t.Errorf("Dispatch's own refusals called the broker: %v", calls)
	}
	installation := testserver.AppInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest","status":"401"}`)
	})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/v1/github/app-installation/acme/widgets"
		if version == "v2" {
			path = "/api/v2/repositories/acme/widgets/app-installation"
		}
		rows.RecordChanged(t, upstreamTextReplaced, version+"/github-app-installation-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
			apitest.DispatchRequest(t, installation, http.MethodGet, path, nil, "alice"))
	}
}

func apiBoxSignInRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	credentials := apitest.NewFakeBrokerRig(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: credentials.Server.URL},
		ProjectsTestOptions: testserver.ProjectsTestOptions{Admins: []string{apitest.BrokerTestPerson}},
		Store:               database,
	})
	caller := testserver.NewBrokerCaller(t)
	const token = "confirmed-box-with-approve"
	rig.Broker.Says(token, apitest.SignInApproveAnswer(caller.Jkt))
	send := func() *httptest.ResponseRecorder {
		request := caller.Presenting(t, http.MethodPost, "/api/v1/credential-requests/rec1/approve", token, map[string]any{"code": "ABCD-2345"})
		request.Header.Set(contracts.IdempotencyKeyHeader, "own-browser-sign-in")
		return rig.Serve(request)
	}
	first, again := send(), send()
	if again.Body.String() != first.Body.String() {
		t.Errorf("the repeat %q is not the first answer %q", again.Body, first.Body)
	}
	rows.Record(t, "v1/broker-route-browser-sign-in", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, first)
	rows.Record(t, "v1/broker-route-browser-sign-in-repeat", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, again)
}

func apiLinkedReadRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const commit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	github := http.NewServeMux()
	github.HandleFunc("GET /repos/acme/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	github.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	github.HandleFunc("GET /repos/acme/widgets/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA: `+commit+`"}`)
	})
	github.HandleFunc("GET /repos/acme/tools/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
	})
	linked, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		GithubTestOptions: apitest.GithubTestOptions{
			App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
			GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}),
		},
		Store: database,
	})
	issue := testserver.IssueInRepository(t, linked, "RELL", "acme/widgets", "A linked read that did not answer").Key
	apitest.UploadDocument(t, linked, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, linked, issue, "https://github.com/acme/tools/pull/7")
	rows.RecordChanged(t, upstreamTextReplaced, "v1/result-linked-read-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
		testserver.RecordResult(t, linked, issue, apitest.ResultBody("k1", "pass", commit, nil)))
}

func apiArchitectureSourceRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	sources := apitest.TwoSourceFake()
	options := testserver.ArchitectureAppOptions(t, sources)
	options.Store = database
	architecture, _, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, architecture, "CORE")
	rows.RecordChanged(t, upstreamTextReplaced, "v2/architecture-source-access", "SOURCE_ACCESS", http.StatusConflict,
		apitest.DispatchRequest(t, architecture, http.MethodPut, apitest.SourcePath("CORE", "legion/missing"), map[string]string{"branch": "main"}, "alice"))
	testserver.PutSource(t, architecture, "CORE", "legion/arch", "main")
	sources.Repos["legion/arch"].BranchMissing = true
	rows.RecordChanged(t, upstreamTextReplaced, "v1/architecture-source-sync-access", "SOURCE_ACCESS", http.StatusConflict,
		apitest.DispatchRequest(t, architecture, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice"))
	syncKept := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, architecture, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice", "fixed-kept-source-sync")
	}
	first, again := syncKept(), syncKept()
	if !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the kept SOURCE_ACCESS was answered %q, then %q", first.Body, again.Body)
	}
	rows.RecordChanged(t, upstreamTextReplaced, "v1/kept-source-sync-access-replayed", "SOURCE_ACCESS", http.StatusConflict, again)
	rows.RecordChanged(t, upstreamTextReplaced, "v2/delivery-settings-access", "DELIVERY_SETTINGS_ACCESS", http.StatusConflict,
		apitest.DispatchRequest(t, architecture, http.MethodPut, "/api/v2/settings/delivery", map[string]any{
			"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names":    []string{"widgets-release / widgets-release"},
			"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
		}, "alice"))
}

func apiCheckRunRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{Store: database})
	unrecorded := rig.Token(func(answer *ciphertoken.Introspection) { answer.CI.CheckRunID = "98" })
	rows.Record(t, "v1/result-check-run-unreadable", "CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable, rig.Post(t, apitest.SpecResultsProject, unrecorded, apitest.PassOf(apitest.BuildCheck)))
}

func refusalListenerOutage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"the listener is draining"}`)
}

func withLinkID(response *httptest.ResponseRecorder, id string) *httptest.ResponseRecorder {
	held := httptest.NewRecorder()
	for name, values := range response.Result().Header {
		for _, value := range values {
			if name == "Link" {
				value = strings.ReplaceAll(value, id, "{id}")
			}
			held.Header().Add(name, value)
		}
	}
	held.WriteHeader(response.Code)
	_, _ = held.Write(response.Body.Bytes())
	return held
}

func apiBroadcastRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	recipients, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/tester" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	broadcast, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: recipients.URL, Relay: true, Store: database})
	rows.RecordChanged(t, upstreamTextReplaced, "v2/broadcast-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable, apitest.PostBroadcast(t, broadcast, map[string]any{
		"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}, "alice"))
}

func apiSubscriberRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var topic atomic.Pointer[string]
	interests := http.NewServeMux()
	interests.HandleFunc("GET /v1/interests/planner", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"session_id":"planner","topics":[%q],"updated_at":1700000000000}`, *topic.Load())
	})
	interests.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	interests.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	listener := httptest.NewServer(interests)
	testcleanup.Add(t, listener.Close)
	subscribers, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Store: database})
	key := testserver.CreateTestIssue(t, subscribers, "TEST", "Remove a subscription")
	subscription := "notifications.dispatch.issue." + key + ".>"
	topic.Store(&subscription)
	removal := apitest.NewDispatchRequest(t, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/planner", nil, "alice")
	removal.Header.Set(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild)
	rows.Record(t, "v2/unsubscribe-earlier-page", "EARLIER_PAGE_REFUSED", http.StatusConflict, serveRefusalRequest(subscribers, removal))
	rows.RecordChanged(t, upstreamTextReplaced, "v1/agents-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		apitest.DispatchRequest(t, testserver.AgentsHandlerWithStore(t, listener.URL, database), http.MethodGet, "/api/v1/agents", nil, "alice"))
}

func apiClaimListenerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var holderUnread atomic.Bool
	holders, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if !holderUnread.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/planner" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	claims, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: holders.URL, Relay: true, Store: database})
	claim := "/api/v1/issues/" + testserver.ClaimIssueKey(t, claims, "todo") + "/claim"
	requireRefusalSetup(t, apitest.BearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": apitest.ClaimActorBody("planner", "planner")}), http.StatusOK)
	holderUnread.Store(true)
	rows.RecordChanged(t, upstreamTextReplaced, "v1/claim-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		apitest.BearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": apitest.ClaimActorBody("tester", "tester")}))
}

func apiContendedClaimRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	key := ""
	for _, contention := range []struct {
		version, method string
		changes         []string
	}{
		{"v1", http.MethodPost, []string{"session-two", "session-three"}},
		{"v2", http.MethodPut, []string{"session-one", "session-two"}},
	} {
		live := &apitest.LiveRegistry{}
		live.Set("session-one", "session-two", "session-three", "session-nine")
		lookups := make(chan int, 8)
		held := make([]<-chan struct{}, len(contention.changes))
		releases := make([]func(), len(contention.changes))
		for attempt := range contention.changes {
			held[attempt], releases[attempt] = apitest.HeldUntilReleased(t)
		}
		listener := apitest.ClaimListener(t, live, func(lookup int) {
			lookups <- lookup
			if lookup <= len(held) {
				<-held[lookup-1]
			}
		})
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Store: database})
		if key == "" {
			key = testserver.ClaimIssueKey(t, handler, "todo")
		}
		claim := func(method, version, id string) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, method, "/api/"+version+"/issues/"+key+"/claim", map[string]any{
				"actor": apitest.ClaimActorBody(id, "worker "+id),
			})
		}
		if contention.version == "v1" {
			requireRefusalSetup(t, claim(http.MethodPost, "v1", "session-one"), http.StatusOK)
		}
		contested := make(chan *httptest.ResponseRecorder, 1)
		go func() { contested <- claim(contention.method, contention.version, "session-nine") }()
		for attempt, next := range contention.changes {
			apitest.AwaitLookup(t, lookups, attempt+1)
			requireRefusalSetup(t, apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice"), http.StatusOK)
			requireRefusalSetup(t, claim(http.MethodPost, "v1", next), http.StatusOK)
			apitest.SeedExec(t, database, "the new holder's claim at a fixed time", `update issues set claimed_at = $1 where key = $2`, refusalFixtureTime, key)
			releases[attempt]()
		}
		rows.Record(t, contention.version+"/claim-contended", "CLAIM_CONTENDED", http.StatusConflict,
			testwait.Receive(t, "the contested claim's answer once every attempt's lookup was let go", contested))
	}
}

func apiIssueMapRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	tree := testserver.NewIssueMapFixtureWithOptions(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{IssueMapWalkLimit: 1}, Store: database})
	root := tree.Create(t, "Root", "", "")
	tree.Create(t, "First child", "Root", "")
	tree.Create(t, "Second child", "Root", "")
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/map-too-large", "MAP_TOO_LARGE", http.StatusUnprocessableEntity,
			apitest.DispatchRequest(t, tree.Handler, http.MethodGet, "/api/"+version+"/issues/"+root+"/map", nil, "alice"))
	}
}

func apiUploadPreconditionRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Store: database})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	stale := apitest.UploadBase(t, handler, artifactID)
	requireRefusalSetup(t, apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nfirst\n", "precondition": stale,
	}), http.StatusCreated)
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/upload-precondition", "PRECONDITION_FAILED", http.StatusConflict,
			apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "notes.md", "content": "# Notes\n\nsecond\n", "precondition": stale,
			}, "alice"))
	}

	requireRefusalSetup(t, apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "diagram.png"},
		"diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nfirst"), "alice"), http.StatusCreated)
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/file-upload-precondition", "PRECONDITION_FAILED", http.StatusConflict,
			apitest.MultipartRequest(t, handler, "/api/"+version+"/issues/"+issue.Key+"/artifacts",
				map[string]string{"name": "diagram.png", "precondition": `{"document":"sha256:` + strings.Repeat("0", 64) + `"}`},
				"diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nsecond"), "alice"))
	}

	apitest.CloseArtifactIssue(t, handler, issue.Key)
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/upload-issue-closed", "ISSUE_CLOSED", http.StatusConflict,
			apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/artifacts",
				map[string]any{"name": "late.md", "content": "# Late\n"}, "alice"))
	}
}

func apiOutsideSchemaRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, Store: database})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHM", "A document outside the schema", "Spec.\n")
	document := testserver.CreateIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	seeded := apitest.ReadPageWriteState(t, database, document.ID)
	requireRefusalSetup(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/outside-schema", nil, "alice"),
		http.StatusNoContent)
	apitest.WaitUntil(t, "the write that put the document outside the schema stored", func() bool {
		return apitest.ReadPageWriteState(t, database, document.ID).Updates > seeded.Updates
	})
	rows.Record(t, "v1/doc-schema", "DOC_SCHEMA", http.StatusConflict,
		withLinkID(apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice"), document.ID))
}

func apiAgentStopRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentsTestOptions: testserver.AgentsTestOptions{AgentStream: agentstream.NewMemory()}, Store: database})
	for _, version := range []string{"v1", "v2"} {
		rows.Record(t, version+"/agent-no-answer", "AGENT_NO_ANSWER", http.StatusConflict,
			apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "absent"}, "alice"))
	}
}

func apiKeptRoleReplyRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var keptRoleUnread atomic.Bool
	var roleReads atomic.Int32
	stopped := apitest.NewStoppedAgentListener(t)
	served := stopped.Config.Handler
	stopped.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if keptRoleUnread.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") && roleReads.Add(1) > 1 {
			refusalListenerOutage(w)
			return
		}
		served.ServeHTTP(w, r)
	})
	mentions, mentionsDatabase, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: stopped.URL, Relay: true, Store: database})
	mentioned := apitest.CreateInteractionIssue(t, mentions, "TEST", "A kept mention's reply", "before")
	target := "role:" + apitest.UnstartedRole
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, mentions, mentioned.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": target}},
	}))
	if settled := testserver.SettledCommentDeliveries(t, mentionsDatabase, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one kept for the role", settled)
	}
	keptRoleUnread.Store(true)
	rows.RecordChanged(t, upstreamTextReplaced, "v1/kept-role-reply-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(apitest.BearerRequest(t, mentions, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "first-reviewer"}, "attempt": 1, "target": target, "body": "Answered.",
		}), comment.ID))
}

func apiMessageReplyRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const role, previous, replier = "golden-reviewer", "ses_previous", "ses_replier"
	routes := &apitest.RoleRouteListener{Holders: map[string]string{}, Lapsed: map[string]bool{}}
	routes.Claim(role, previous, true)
	var repliesUnread atomic.Bool
	replyListener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if repliesUnread.Load() && r.Method == http.MethodGet && (r.URL.Path == "/v1/roles/"+role || r.URL.Path == "/v1/sessions/"+previous+"/successors") {
			refusalListenerOutage(w)
			return
		}
		routes.Serve(w, r)
	}))
	testcleanup.Add(t, replyListener.Close)
	replies, replyDatabase, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: replyListener.URL, Store: database})
	replied := apitest.CreateInteractionIssue(t, replies, "TEST", "Replies to a role and a session", "before")
	rig := &testserver.RoleRouteReplies{Listener: routes, Handler: replies, Database: replyDatabase, Issue: replied.Key}
	toRole, toSession := rig.Message(t, role, previous, "Who reviewed this?"), rig.Direct(t, previous, "Did this reach you?")
	repliesUnread.Store(true)
	rows.RecordChanged(t, upstreamTextReplaced, "v1/message-reply-role-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.ReplyMessage(t, toRole, replier, map[string]any{"body": "A reply"}, false), toRole.ID))
	rows.RecordChanged(t, upstreamTextReplaced, "v1/message-reply-successors-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.ReplyMessage(t, toSession, replier, map[string]any{"body": "A reply"}, false), toSession.ID))
}

func apiLimitedTokenRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{
		DeploysTestOptions: testserver.DeploysTestOptions{DeployRecorderRows: testserver.MustDeployRecorderRows(t, apitest.DeploysTokenService+"="+apitest.DeploysTokenSession+"=acme/widgets=worker")},
		Store:              database,
	})
	const results, read, deploys = "refusal-results-token", "refusal-read-token", "refusal-deploys-token"
	rig.Broker.Says(results, apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.ResultsTokenProject))
	rig.Broker.Says(read, apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says(deploys, apitest.DeploysOnlyToken(rig.Caller.Jkt))
	rows.RecordChanged(t, limitedTokenRoutesNamed, "v1/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.Send(t, results, http.MethodGet, "/api/v1/issues/NOPE-1", nil))
	rows.RecordChanged(t, limitedTokenRoutesNamed, "v1/approve-only-token", "APPROVE_ONLY_TOKEN", 403, rig.Send(t, rig.ApproveOnly, http.MethodPost, "/api/v1/issues", map[string]any{}))
	rows.RecordChanged(t, introspectionRoutesNamed, "v1/read-only-token", "READ_ONLY_TOKEN", 403, rig.Send(t, read, http.MethodPost, "/api/v1/issues", map[string]any{}))
	for name, path := range map[string]string{
		"v1/deploys-only-token": "/api/v1/issues/NOPE-1",
		"v2/deploys-only-token": "/api/v2/issues/NOPE-1",
		"ws/deploys-only-token": "/ws/live",
	} {
		rows.RecordChanged(t, introspectionRoutesNamed, name, apicode.DeploysOnlyToken.Name(), http.StatusForbidden, rig.Send(t, deploys, http.MethodGet, path, nil))
	}
	rows.Record(t, "v2/deploys-recorder-ownership", apicode.DeploysOnlyToken.Name(), http.StatusForbidden,
		rig.Send(t, deploys, http.MethodPost, "/api/v2/deploys", apitest.DeployBody("unlisted", apitest.AfterMergeC1)))
}

func apiINFRA979RefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	for _, row := range []struct {
		name, method, path, code string
		status                   int
		body                     any
	}{
		{"legion-board", http.MethodGet, "/projects/GOLD/legion/board", "LEGION_NOT_CONFIGURED", 404, nil},
		{"legion-daemon-get", http.MethodGet, "/projects/NOPE/legion/daemon", "PROJECT_NOT_FOUND", 404, nil},
		{"legion-daemon-put", http.MethodPut, "/projects/GOLD/legion/daemon", "LEGION_SETTING_INPUT", 400, map[string]any{"state_url": "not-a-url"}},
		{"legion-daemon-delete", http.MethodDelete, "/projects/GOLD/legion/daemon", "NOT_FOUND", 404, nil},
		{"delivery-settings-put", http.MethodPut, "/settings/delivery", "DELIVERY_SETTINGS_INPUT", 400, map[string]any{
			"deploy_repo": "example-org/example-repo", "deploy_workflow_path": "deploy.yml", "pr_checks_workflow_path": "checks.yml",
		}},
	} {
		rows.Record(t, "v2/infra979/"+row.name, row.code, row.status, apitest.DispatchRequest(t, handler, row.method, "/api/v2"+row.path, row.body, "alice"))
	}
	apitest.SeedExec(t, database, "unreadable delivery settings", `alter table delivery_settings rename to refusal_unreadable_settings`)
	rows.Record(t, "v2/infra979/delivery-settings-get", "INTERNAL", 500, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/delivery", nil, "alice"))
}

func apiINFRA979LayerRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler) {
	t.Helper()
	const settings = "/api/v2/settings/delivery"
	send := func(method, target string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, target, body)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Content-Type", "application/json")
		for index := 0; index+1 < len(headers); index += 2 {
			request.Header.Set(headers[index], headers[index+1])
		}
		return serveRefusalRequest(handler, request)
	}
	empty := func() io.Reader { return strings.NewReader("{}") }
	rows.Record(t, "v2/infra979/no-identity", "NO_IDENTITY", 401, apitest.DispatchRequest(t, handler, http.MethodGet, settings, nil, ""))
	rows.Record(t, "v2/infra979/token-unknown", "UNAUTHORIZED", 401, apitest.TokenRequest(t, handler, http.MethodGet, settings, nil, "no-such-token", ""))
	rows.Record(t, "v2/infra979/nul-in-query", "NUL_CHARACTER", 400, send(http.MethodGet, settings+"?search=%00", nil))
	rows.Record(t, "v2/infra979/as-of-not-served", "AS_OF_NOT_SERVED", 400, send(http.MethodGet, settings+"?as_of=2026-01-01T00:00:00Z", nil))
	rows.Record(t, "v2/infra979/login-changed", "LOGIN_CHANGED", 409, send(http.MethodPut, settings, empty(), contracts.DispatchLoginHeader, "bob"))
	rows.Record(t, "v2/infra979/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413,
		send(http.MethodPut, settings, apitest.EndlessBody(core.MaxJSONRequestBytesForTest+1), contracts.DispatchLoginHeader, "bob"))
	rows.Record(t, "v2/infra979/going-run-not-found", "GOING_REQUEST_NOT_FOUND", 404, send(http.MethodPut, settings, empty(), contracts.GoingRunHeader, "no-run"))
	rows.Record(t, "v2/infra979/json-content-type", "JSON_CONTENT_TYPE", 415, send(http.MethodPut, settings, empty(), "Content-Type", "text/plain"))
	rows.Record(t, "v2/infra979/invalid-json", "INVALID_JSON", 400, send(http.MethodPut, settings, strings.NewReader("{")))
	oversized := `{"deploy_repo":"` + strings.Repeat("a", int(core.MaxJSONRequestBytesForTest)) + `"}`
	rows.Record(t, "v2/infra979/request-too-large", "REQUEST_TOO_LARGE", 413, send(http.MethodPut, settings, strings.NewReader(oversized)))
	rows.Record(t, "v2/infra979/nul-in-body", "NUL_CHARACTER", 400, send(http.MethodPut, settings, strings.NewReader(`{"deploy_repo":"a\u0000b"}`)))
}

func apiINFRA979TokenRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const settings = "/api/v2/settings/delivery"
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{Store: database})
	const results, machine = "infra979-results-token", "infra979-machine-token"
	rig.Broker.Says(results, apitest.ResultsOnlyToken(rig.Caller.Jkt, apitest.ResultsTokenProject))
	rig.Broker.Says(machine, apitest.ServiceOnlyToken(rig.Caller.Jkt))
	rows.RecordChanged(t, limitedTokenRoutesNamed, "v2/infra979/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.Send(t, results, http.MethodGet, settings, nil))
	rows.Record(t, "v2/infra979/settings-scope-required", "OAUTH_SCOPE_REQUIRED", 403, rig.Send(t, machine, http.MethodPut, settings, map[string]any{}))
}

type hookRefusalDocs struct{ *docs.Service }

var _ documentkit.DocumentTestHooks = hookRefusalDocs{}

func (hookRefusalDocs) AskBlockAttributes(context.Context, string) (map[string]pmdoc.BlockValues, error) {
	return nil, errors.New("fixed document hook read failure")
}

func apiTestHookRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Clock: clocktest.New(refusalFixtureTime), Store: database})
	originalDocs := api.ServerDepsForTest(served).Docs
	api.ServerDepsForTest(served).Docs = hookRefusalDocs{deps.Docs.(*docs.Service)}
	hooked := apitest.ChosenID("f0000100", 2)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/_test/artifacts/"+hooked+"/ask-attributes", nil, "alice")
	v1Response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+hooked+"/_test/ask-attributes", nil, "alice")
	api.ServerDepsForTest(served).Docs = originalDocs
	rows.RecordChanged(t, testHookTextReplaced, "v2/test-hook-failed", "TEST_HOOK_FAILED", 500, response)
	rows.RecordChanged(t, testHookTextReplaced, "v1/test-hook-failed", "TEST_HOOK_FAILED", 500, v1Response)
	issue := apitest.CreateInteractionIssue(t, handler, "HOOK", "Documents a hook cannot read", "Spec.\n")
	hooking := docs.New(docs.Deps{Store: database, Persistence: docs.NewPgVersioned(database), Events: events.NewBroker(), Settle: time.Hour, TestHooks: true})
	apitest.ShutDownAtEnd(t, hooking)
	for _, unreadable := range []struct {
		name    string
		corrupt func(context.Context, *store.Store, string) error
	}{
		{"newer-content", docs.AppendUnknownElementForTest},
		{"outside-schema", docs.OutsideSchemaCorruptionsForTest[0].Corrupt},
	} {
		document := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, unreadable.name+".md", unreadable.corrupt)
		api.ServerDepsForTest(served).Docs = hooking
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/_test/artifacts/"+document.ID+"/ask-attributes", nil, "alice")
		v1Response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/_test/ask-attributes", nil, "alice")
		api.ServerDepsForTest(served).Docs = originalDocs
		rows.Record(t, "v2/test-hook-"+unreadable.name, "TEST_HOOK_FAILED", 500, response)
		rows.Record(t, "v1/test-hook-"+unreadable.name, "TEST_HOOK_FAILED", 500, withLinkID(v1Response, document.ID))
	}

	frame := map[string]any{"responding": true}
	v1Stream := "/api/v1/agents/" + apitest.PlannerSessionID + "/stream/_test/publish?as=responder"
	v2Stream := "/api/v2/_test/agents/" + apitest.PlannerSessionID + "/stream/publish?as=responder"
	rows.Record(t, "v1/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, apitest.DispatchRequest(t, handler, http.MethodPost, v1Stream, frame, "alice"))
	rows.Record(t, "v2/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, apitest.DispatchRequest(t, handler, http.MethodPost, v2Stream, frame, "alice"))

	originalFanout := (*api.ServerTestHooksForTest(served))
	defer func() { (*api.ServerTestHooksForTest(served)) = originalFanout }()
	clock := clocktest.New(refusalFixtureTime)
	deps.Clock = clock
	fanoutServer := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
	(*api.ServerTestHooksForTest(served)) = api.NewTestHookFanoutForTest(api.TestHookFanoutFieldsForTest{Server: fanoutServer, Waiting: make(map[string]*core.TestHookWaitForTest)})
	const disconnect = "/api/v2/_test/live/disconnect"
	request := apitest.NewDispatchRequest(t, http.MethodPost, disconnect, nil, "alice").WithContext(t.Context())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveRefusalRequest(handler, request) }()
	end := refusalFixtureTime.Add(core.TestHookTimeoutForTest)
	clock.AwaitArmedAt(t, "the fan-out timeout", end)
	clock.Set(end)
	rows.Record(t, "v2/test-hook-timeout", "TEST_HOOK_TIMEOUT", 504, apitest.AwaitResponse(t, answered))

	closed := storetest.SecondProcess(t, database)
	closed.Pool.Close()
	api.ServerDepsForTest(fanoutServer).Store = closed
	rows.RecordChanged(t, upstreamTextReplaced, "v2/test-hook-unavailable", "TEST_HOOK_UNAVAILABLE", 503, apitest.DispatchRequest(t, handler, http.MethodPost, disconnect, nil, "alice"))
}
