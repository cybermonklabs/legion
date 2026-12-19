package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func init() { addTourSteps("writing-rules", writingRulesTourSteps) }

func writingRulesTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/settings/writing-rules", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{As: tourPerson("alice")}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/writing-rules", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					As: tourPerson("alice"),
					Body: map[string]any{
						"route": "POST /api/v2/issues/" + tour.issue(t).Key + "/comments",
						"body":  map[string]any{"body": "The document is ready."},
					},
				}
			},
		},
	}
}

// The same response-schema validator the v2 route tour uses, over each version's emitted
// contract. These requests hold real refusals, not the spelling of source declarations.
func writingRulesContract(t *testing.T, version apiVersion) *tourContract {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(renderOpenAPI(t, version), &document); err != nil {
		t.Fatal(err)
	}
	location := "https://contracts.example.test" + versionPrefix(version) + ".json"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	return &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
}

func TestTheWritingRulesRefusalsMatchTheirContractsAtBothVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RCN", "The proposed write's contract", "A spec.")
	ask := createEditableAsk(t, handler, issue.Key)
	for _, version := range []apiVersion{apiV1, apiV2} {
		path := versionPrefix(version) + "/writing-rules"
		contract := writingRulesContract(t, version)
		route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: path}, Version: version}
		for _, tc := range []struct {
			name   string
			body   map[string]any
			code   string
			status int
			// browser sends the case as a person at a browser, with no bearer token.
			browser bool
		}{
			{name: "invalid proposed write", body: map[string]any{"route": "GET /api/v1/projects", "body": map[string]any{}},
				code: "INVALID_BODY", status: http.StatusBadRequest},
			// The computation finds the writer as the target does, so a bearer's reword that names
			// no session is refused as the target refuses it.
			{name: "a bearer's reword naming no writer", body: map[string]any{
				"route": "PATCH " + versionPrefix(version) + "/asks/" + ask.ID,
				"body":  map[string]any{"question": "Which region goes last?"},
			}, code: "ACTOR_KIND", status: http.StatusBadRequest},
			// A delivery reply is an agent's write, which its route takes from a bearer token
			// alone: the computation requires that token as the route does.
			{name: "a browser's delivery reply", body: map[string]any{
				"route": "POST /api/v1/messages/" + uuid.NewString() + "/reply",
				"body":  map[string]any{"attempt": 1, "body": "The deployment passed."},
			}, code: "REPLY_FORBIDDEN", status: http.StatusForbidden, browser: true},
		} {
			response := agentRequest(t, handler, http.MethodPost, path, tc.body, "agent-token")
			if tc.browser {
				response = dispatchRequest(t, handler, http.MethodPost, path, tc.body, "alice")
			}
			requireRefused(t, response, tc.status, tc.code)
			// A status the operation names is held to that response (the decoder's 400 among them);
			// a plain refusal at a status it names none of is held to the operation's default
			// response, which covers exactly those.
			if openAPIAt(contract.document, "paths", path, "post", "responses", strconv.Itoa(tc.status)) != nil {
				contract.hold(t, route, response)
			} else {
				schema := contract.schemaAt(t, "paths", path, "post", "responses", "default", "content", "application/json", "schema")
				value, err := jsonschema.UnmarshalJSON(bytes.NewReader(response.Body.Bytes()))
				if err != nil {
					t.Fatalf("%s answered %s, which is no JSON: %v", tc.name, response.Body.String(), err)
				}
				if err := schema.Validate(value); err != nil {
					t.Errorf("%s answered %s, which holds to no default response of %s: %v", tc.name, response.Body.String(), path, err)
				}
			}
			if version == apiV2 {
				codes := openAPIAt(contract.document, "paths", path, "post", "x-refusal-codes")
				if _, declared := codes[tc.code]; !declared {
					t.Errorf("%s answered %s, which its contract does not declare", tc.name, tc.code)
				}
			}
		}
	}
}

// TestTheWritingRulesOfAnAmbiguousFilenameAnswerTheTargetsRefusal: a write whose path names a
// filename that two documents of the issue hold is refused 400 ARTIFACT_REFERENCE_AMBIGUOUS by the
// target, and the computation reads the document as the target does, so it answers that refusal
// byte for byte at /api/v1 and /api/v2, and the /api/v2 document declares the code.
func TestTheWritingRulesOfAnAmbiguousFilenameAnswerTheTargetsRefusal(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "duplicate.md", "content": "# Duplicate\n",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the issue document: %d %s", created.Code, created.Body.String())
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'TEST', 'duplicate-md-2', 'duplicate.md', 'doc', false, '{"kind":"user","id":"alice"}')`, issue.Key); err != nil {
		t.Fatalf("insert the second document of that filename: %v", err)
	}
	path := "/api/v1/issues/" + issue.Key + "/artifacts/duplicate.md/edits"
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Duplicate", "with": "Copy"}}}
	target := dispatchRequest(t, handler, http.MethodPost, path, edit, "alice")
	requireRefused(t, target, http.StatusBadRequest, "ARTIFACT_REFERENCE_AMBIGUOUS")
	for _, version := range []apiVersion{apiV1, apiV2} {
		rules := dispatchRequest(t, handler, http.MethodPost, versionPrefix(version)+"/writing-rules",
			map[string]any{"route": "POST " + path, "body": edit}, "alice")
		if rules.Code != target.Code || rules.Body.String() != target.Body.String() {
			t.Errorf("%s: the rules answered %d %s, and the write %d %s", versionPrefix(version), rules.Code, rules.Body.String(), target.Code, target.Body.String())
		}
		if version == apiV2 {
			contract := writingRulesContract(t, version)
			codes := openAPIAt(contract.document, "paths", versionPrefix(version)+"/writing-rules", "post", "x-refusal-codes")
			if _, declared := codes["ARTIFACT_REFERENCE_AMBIGUOUS"]; !declared {
				t.Errorf("the /api/v2 document does not declare ARTIFACT_REFERENCE_AMBIGUOUS, which the rules answer")
			}
		}
	}
}

func TestTheWritingRulesSettingsAnswerWhatTheDeploymentSet(t *testing.T) {
	t.Parallel()
	for _, config := range []WritingRulesConfig{{}, {Refusal: true, Extra: []reviewer.RuleSet{reviewer.RuleAskParts, reviewer.RuleReaderWords}}} {
		handler, _, _ := newTestServer(t, testServerOptions{writingRules: config})
		for _, version := range []string{"/api/v1", "/api/v2"} {
			answer := dispatchRequest(t, handler, http.MethodGet, version+"/settings/writing-rules", nil, "alice")
			if answer.Code != http.StatusOK {
				t.Fatalf("settings: %d %s", answer.Code, answer.Body.String())
			}
			got := decodeBody[writingRulesSettings](t, answer)
			want := "off"
			if config.Refusal {
				want = "on"
			}
			if got.Refusal != want || got.Extra == nil || len(got.Extra) != len(config.Extra) {
				t.Fatalf("settings = %+v, configuration = %+v", got, config)
			}
			for i, set := range config.Extra {
				if got.Extra[i] != string(set) {
					t.Fatalf("extra rules changed order: %v", got.Extra)
				}
			}
		}
	}
}

func requestWrittenRules(t *testing.T, handler http.Handler, endpoint, route string, body any, person string) writingRulesResponse {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPost, endpoint, map[string]any{"route": route, "body": body}, person)
	if answer.Code != http.StatusOK {
		t.Fatalf("rules for %s: %d %s", route, answer.Code, answer.Body.String())
	}
	return decodeBody[writingRulesResponse](t, answer)
}

func TestTheWritingRulesAnswerTheSkillForTheWritesReader(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{writingRules: WritingRulesConfig{Extra: []reviewer.RuleSet{reviewer.RuleReaderWords, reviewer.RuleAskParts}}})
	key := createTestIssue(t, handler, "RUL", "Rules composition")
	base := requestWrittenRules(t, handler, "/api/v1/writing-rules", "POST /api/v1/issues/"+key+"/comments", map[string]any{"body": "A note."}, "alice")
	if base.Reader != "alice" || base.Text == "" {
		t.Fatalf("base rules = %+v", base)
	}
	const word = "test-composition-marker-935"
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), word)
	var eventsBefore int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		comment := requestWrittenRules(t, handler, version+"/writing-rules", "POST "+version+"/issues/"+key+"/comments", map[string]any{"body": "The deploy finished."}, "alice")
		if comment.Reader != "alice" || !strings.HasPrefix(comment.Text, base.Text+"\n") || !strings.Contains(comment.Text, word) {
			t.Fatalf("comment rules did not compose the base and reader words: %+v", comment)
		}
		ask := requestWrittenRules(t, handler, version+"/writing-rules", "POST "+version+"/issues/"+key+"/asks", map[string]any{"question": "Which window?"}, "alice")
		if ask.Reader != comment.Reader || !strings.HasPrefix(ask.Text, comment.Text+"\n") {
			t.Fatalf("ask rules did not append the ask rules after the reader words: %+v", ask)
		}
		created := requestWrittenRules(t, handler, version+"/writing-rules", "POST "+version+"/issues", map[string]any{"project": "RUL", "title": "Next", "assignee": "bob"}, "alice")
		if created.Reader != "bob" {
			t.Fatalf("new issue reader = %q", created.Reader)
		}
	}
	var eventsAfter int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&eventsAfter); err != nil {
		t.Fatal(err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("rules computation appended %d events", eventsAfter-eventsBefore)
	}
}

func TestTheWrittenRulesShowAPersonAtABrowserNoOtherPersonsWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{writingRules: WritingRulesConfig{Extra: []reviewer.RuleSet{reviewer.RuleReaderWords}}})
	key := createTestIssue(t, handler, "RWD", "Reader vocabulary")
	const word = "test-reader-vocabulary-827"
	recordWords(t, database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), word)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := "POST " + version + "/issues/" + key + "/comments"
		alice := requestWrittenRules(t, handler, version+"/writing-rules", route, map[string]any{"body": "A note."}, "alice")
		bob := requestWrittenRules(t, handler, version+"/writing-rules", route, map[string]any{"body": "A note."}, "bob")
		if alice.Reader != "alice" || bob.Reader != alice.Reader || !strings.Contains(alice.Text, word) || strings.Contains(bob.Text, word) {
			t.Fatalf("reader words leaked or were lost: alice=%+v bob=%+v", alice, bob)
		}
		agent := agentRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": route, "body": map[string]any{"body": "A note.", "actor": map[string]any{"kind": "session", "id": "rules-writer"}}}, "agent-token")
		if agent.Code != http.StatusOK || !strings.Contains(decodeBody[writingRulesResponse](t, agent).Text, word) {
			t.Fatalf("agent rules: %d %s", agent.Code, agent.Body.String())
		}
	}
}

func TestTheWritingRulesRefuseAWriteNoReaderRuleServes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, route := range []string{"GET " + version + "/issues", "POST " + version + "/nowhere", "POST", "POST http://elsewhere.example/api/v1/issues", ""} {
			answer := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": route, "body": map[string]any{}}, "alice")
			if answer.Code != http.StatusBadRequest {
				t.Errorf("route %q: %d %s", route, answer.Code, answer.Body.String())
			}
		}
		for _, body := range []any{map[string]any{"title": 7}, []string{"not an object"}, nil} {
			answer := dispatchRequest(t, handler, http.MethodPost, version+"/writing-rules", map[string]any{"route": "POST " + version + "/issues", "body": body}, "alice")
			if answer.Code != http.StatusBadRequest {
				t.Errorf("body %v: %d %s", body, answer.Code, answer.Body.String())
			}
		}
	}
}

// TestTheWritingRulesDiscloseNothingOfAPrivateProject: a token that names another project asks
// for the rules of writes that reach a private project - a new issue in it, or one whose parent,
// blocker or need is there, a comment on its issue, a patch that blocks on it. Each write itself
// is refused. The computation makes none of the target write's own checks, so it answers either
// the write's own refusal, byte for byte (a gate both run), or rules that hold nothing of the
// private project: for a write in the private project, no reader and no reader's words; for a
// write in the caller's own project that names a private issue, the very answer the same write
// gets without that name.
func TestTheWritingRulesDiscloseNothingOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{writingRules: WritingRulesConfig{Extra: []reviewer.RuleSet{reviewer.RuleReaderWords}}})
	private := rig.issue(t, privateTestProject, "Private reader", nil)
	own := rig.issue(t, brokerTestProject, "Public reader", nil)
	rig.makePrivate(t)
	before := rig.written(t, private)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, target := range []struct {
			route string
			body  map[string]any
			// without is the same write without its name of the private issue, for a write in the
			// caller's own project; nil for a write in the private project.
			without map[string]any
		}{
			{"POST " + version + "/issues", map[string]any{"project": privateTestProject, "title": "Not permitted"}, nil},
			{"POST " + version + "/issues", map[string]any{"project": brokerTestProject, "title": "Not permitted", "parent": private},
				map[string]any{"project": brokerTestProject, "title": "Not permitted"}},
			{"POST " + version + "/issues/" + private + "/comments", map[string]any{"body": "Not permitted"}, nil},
			{"POST " + version + "/issues", map[string]any{"project": brokerTestProject, "title": "Not permitted", "blocked_by": []string{private}},
				map[string]any{"project": brokerTestProject, "title": "Not permitted"}},
			{"POST " + version + "/issues", map[string]any{"project": brokerTestProject, "title": "Not permitted", "needs": []string{private}, "blocked_by": []string{own}},
				map[string]any{"project": brokerTestProject, "title": "Not permitted", "blocked_by": []string{own}}},
			{"PATCH " + version + "/issues/" + own, map[string]any{"title": "Not permitted", "blocked_by": []string{private}},
				map[string]any{"title": "Not permitted"}},
			{"PATCH " + version + "/issues/" + own, map[string]any{"title": "Not permitted", "needs": []string{private}, "blocked_by": []string{own}},
				map[string]any{"title": "Not permitted", "blocked_by": []string{own}}},
		} {
			want := rig.send(t, scopedToken, strings.Fields(target.route)[0], strings.Fields(target.route)[1], target.body)
			if want.Code < http.StatusBadRequest {
				t.Fatalf("%s: the write itself answered %d %s, want its refusal", target.route, want.Code, want.Body.String())
			}
			answer := rig.send(t, scopedToken, http.MethodPost, version+"/writing-rules", map[string]any{"route": target.route, "body": target.body})
			switch {
			case answer.Code != http.StatusOK:
				if answer.Code != want.Code || answer.Body.String() != want.Body.String() {
					t.Errorf("%s: rules returned %d %s, write returned %d %s", target.route, answer.Code, answer.Body.String(), want.Code, want.Body.String())
				}
			case target.without == nil:
				if rules := decodeBody[writingRulesResponse](t, answer); rules.Reader != "" || rules.Text != writingRulesBase {
					t.Errorf("%s: the rules name the reader %q, or a text past the base rules: %.200s", target.route, rules.Reader, rules.Text)
				}
			default:
				plain := rig.send(t, scopedToken, http.MethodPost, version+"/writing-rules", map[string]any{"route": target.route, "body": target.without})
				if answer.Code != plain.Code || answer.Body.String() != plain.Body.String() {
					t.Errorf("%s: the rules of the write naming the private issue are %d %.200s, and without that name %d %.200s",
						target.route, answer.Code, answer.Body.String(), plain.Code, plain.Body.String())
				}
			}
		}
	}
	if after := rig.written(t, private); after != before {
		t.Fatalf("refused rules changed %s to %s", before, after)
	}
	allowed := rig.send(t, namingToken, http.MethodPost, "/api/v1/writing-rules", map[string]any{"route": "POST /api/v1/issues/" + private + "/comments", "body": map[string]any{"body": "Permitted"}})
	if allowed.Code != http.StatusOK {
		t.Fatalf("covered target: %d %s", allowed.Code, allowed.Body.String())
	}
}

func TestTheWritingRulesAuthenticateBeforeDecodingAtBothVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, path := range []string{"/writing-rules", "/settings/writing-rules"} {
			method := http.MethodPost
			target := version + path
			if strings.Contains(path, "settings") {
				method = http.MethodGet
				target += "?unexpected=1"
			}
			request := httptest.NewRequest(method, target, strings.NewReader("{broken"))
			request.Header.Set("Content-Type", "application/json")
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if !slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden}, answer.Code) {
				t.Fatalf("%s: unauthenticated body was decoded: %d %s", version+path, answer.Code, answer.Body.String())
			}
		}
	}
}

func TestTheWritingRulesApplyTheTargetsSessionAndScopeChecks(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "rules-target-authority"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, target := range []struct {
			path string
			body map[string]any
		}{
			{version + "/agents/another-session/artifacts", map[string]any{"name": "notes.md", "content": "# A note"}},
			{version + "/agents/another-session/messages", map[string]any{"body": "A note", "delivery": "steer"}},
		} {
			direct := rig.serve(caller.presenting(t, http.MethodPost, target.path, token, target.body))
			rules := rig.serve(caller.presenting(t, http.MethodPost, version+"/writing-rules", token, map[string]any{
				"route": "POST " + target.path, "body": target.body,
			}))
			if direct.Code != http.StatusForbidden || rules.Code != direct.Code || rules.Body.String() != direct.Body.String() {
				t.Errorf("%s: rules returned %d %s; target returned %d %s", target.path, rules.Code, rules.Body.String(), direct.Code, direct.Body.String())
			}
		}
	}
}

func TestTheWritingRulesEnvelopeUsesOneBoundAtBothVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	key := createTestIssue(t, handler, "RLM", "Rules request bound")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path := version + "/writing-rules"
		input := map[string]any{"route": "POST " + version + "/issues/" + key + "/comments", "body": map[string]any{"body": strings.Repeat("x", int(maxJSONRequestBytes)-64)}}
		within := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		if within.Code != http.StatusOK {
			t.Fatalf("a full target write in the rules envelope: %d %s", within.Code, within.Body.String())
		}
		input["body"] = map[string]any{"body": strings.Repeat("x", int(writingRulesLimit))}
		over := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		if over.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("an oversized rules envelope: %d %s", over.Code, over.Body.String())
		}
	}
}

func TestTheWritingRulesHideAConversationReaderFromACallerWhoCannotReadIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{writingRules: WritingRulesConfig{Extra: []reviewer.RuleSet{reviewer.RuleReaderWords}}})
	const session, word = "rules-private-conversation", "test-conversation-reader-word-469"
	opened := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": "Please check the deployment.", "delivery": "btw",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the conversation: %d %s", opened.Code, opened.Body.String())
	}
	rig.makePrivate(t)
	// The session acted in the private project and is alice's, so its conversation is readable by
	// those who see that project (access.MessageClause) and by nobody else.
	for _, statement := range []string{
		`insert into session_owners (session_id, login) values ($1, 'alice')`,
		`insert into session_projects (session_id, project_key) values ($1, '` + privateTestProject + `')`,
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), statement, session); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
		t.Fatal(err)
	}
	recordWords(t, rig.database, "alice", time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC), word)
	base := requestWrittenRules(t, rig.handler, "/api/v1/writing-rules", "POST /api/v1/agents/no-conversation/artifacts",
		map[string]any{"name": "notes.md", "content": "No reader."}, "bob")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := "POST " + version + "/agents/" + session + "/artifacts"
		body := map[string]any{"name": "notes.md", "content": "The deploy finished."}
		hidden := requestWrittenRules(t, rig.handler, version+"/writing-rules", route, body, "bob")
		if hidden.Reader != "" || hidden.Text != base.Text || strings.Contains(hidden.Text, word) {
			t.Errorf("a non-reader learned the conversation's reader or words: %+v", hidden)
		}
		shown := requestWrittenRules(t, rig.handler, version+"/writing-rules", route, body, "alice")
		if shown.Reader != "alice" || !strings.Contains(shown.Text, word) {
			t.Errorf("the conversation's reader lost its rules: %+v", shown)
		}
	}
}
