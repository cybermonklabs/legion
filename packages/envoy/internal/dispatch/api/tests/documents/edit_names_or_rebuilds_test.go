//go:build testhooks

package documents_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type changeRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	contract *testserver.TourContract
	route    core.ApiRouteForTest
}

func newChangeRig(t *testing.T) *changeRig {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Rooms: roombus.None()})
	apitest.CreateTestProject(t, handler, "TEST")
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "TEST")
	testserver.SeedMember(t, database, deps, apitest.UnlistedPerson, "restricted", "")
	return &changeRig{handler: handler, database: database, deps: deps,
		contract: testserver.NewTourContract(t), route: testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits")}
}

func (rig *changeRig) document(t *testing.T, title string) (issue, document string) {
	t.Helper()
	issue = apitest.TitleIssue(t, rig.handler, title).Key
	return issue, apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nA passage.\n").Artifact.ID
}

func (rig *changeRig) unload(t *testing.T, document string) {
	t.Helper()
	if err := rig.deps.Docs.(*docs.Service).Evict(t.Context(), document); err != nil {
		t.Fatalf("evict the document: %v", err)
	}
	apitest.BreakHistory(t, rig.database, document)
}

func (rig *changeRig) edit(t *testing.T, document string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", body, login)
	rig.contract.HoldStatusOrDefault(t, rig.route, answer)
	return answer
}

func (rig *changeRig) stored(t *testing.T, document string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'versions', (select coalesce(jsonb_agg(to_jsonb(v) order by v.number), '[]'::jsonb) from artifact_versions v where v.artifact_id = $1::uuid),
		'updates', (select coalesce(jsonb_agg(to_jsonb(u)::text order by to_jsonb(u)::text), '[]'::jsonb) from doc_updates u where u.artifact_id = $1::uuid),
		'events', (select count(*) from events where payload ->> 'artifact_id' = $1::text))::text`, document).Scan(&state); err != nil {
		t.Fatalf("read what the document stores: %v", err)
	}
	return state
}

func (rig *changeRig) events(t *testing.T, document string, names *strings.Replacer) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select type || ' by ' || (actor ->> 'kind') || ' ' || (actor ->> 'id') || ': ' || payload::text
		from events where payload ->> 'artifact_id' = $1 order by id`, document)
	if err != nil {
		t.Fatalf("read the document's events: %v", err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read an event of the document: %v", err)
		}
		events = append(events, apitest.WithoutIDsAndTimes(event, names))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's events: %v", err)
	}
	return events
}

func (rig *changeRig) newestVersion(t *testing.T, document string) model.Version {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+document+"/versions?sort=-number&limit=1", nil, "alice")
	items := apitest.DecodeBody[struct {
		Items []model.Version `json:"items"`
	}](t, answer).Items
	if answer.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("read the newest version: %d %s", answer.Code, answer.Body.String())
	}
	return items[0]
}

func textOf(t *testing.T, body map[string]any, names *strings.Replacer) string {
	t.Helper()
	text, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("write the answer as text: %v", err)
	}
	return apitest.WithoutIDsAndTimes(string(text), names)
}

type editAnswerRead struct {
	Applied int            `json:"applied"`
	Changed bool           `json:"changed"`
	Token   string         `json:"token"`
	Version *model.Version `json:"version"`
}

func TestAnEditWithASummaryAndNoOperationNamesTheCurrentVersion(t *testing.T) {
	t.Parallel()
	rig := newChangeRig(t)
	const summary = "As it was approved"
	bySession := func(t *testing.T, document string, body map[string]any) *httptest.ResponseRecorder {
		sent := maps.Clone(body)
		sent["actor"] = apitest.SessionActor()
		answer := apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", sent)
		rig.contract.HoldStatusOrDefault(t, rig.route, answer)
		return answer
	}
	by := func(login string) func(*testing.T, string, map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, document string, body map[string]any) *httptest.ResponseRecorder {
			return rig.edit(t, document, body, login)
		}
	}
	for _, row := range []struct {
		name string
		body map[string]any
		send func(*testing.T, string, map[string]any) *httptest.ResponseRecorder
	}{
		{"a person, with no ops", map[string]any{"summary": summary}, by("alice")},
		{"a person, with null ops", map[string]any{"summary": summary, "ops": nil}, by("alice")},
		{"a person, with empty ops and a summary to trim", map[string]any{"summary": "\r\n " + summary + " \n", "ops": []any{}}, by("alice")},
		{"a restricted member whom the project names", map[string]any{"summary": summary}, by(apitest.AccessRestricted)},
		{"an agent", map[string]any{"summary": summary}, bySession},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue, document := rig.document(t, "Named by "+row.name)
			before := apitest.ReadDocumentPrecondition(t, rig.handler, document)
			answer := row.send(t, document, row.body)
			named := apitest.DecodeBody[editAnswerRead](t, answer)
			if answer.Code != http.StatusOK || named.Applied != 0 || named.Changed || named.Version == nil ||
				!named.Version.Named || named.Version.Summary == nil || *named.Version.Summary != summary {
				t.Fatalf("the name: %d %s, want 200, no operation applied, and the version named %q", answer.Code, answer.Body.String(), summary)
			}
			if newest := rig.newestVersion(t, document); newest.Number != named.Version.Number || newest.Summary == nil || *newest.Summary != summary {
				t.Errorf("the newest version is %+v, want the named one %+v", newest, *named.Version)
			}
			if after := apitest.ReadDocumentPrecondition(t, rig.handler, document); after.Markdown != before.Markdown || after.Token != before.Token {
				t.Errorf("the name changed the document from %+v to %+v", before, after)
			}

			twinIssue, twin := rig.document(t, "Named at the versions by "+row.name)
			path := "/api/v2/artifacts/" + twin + "/versions"
			var replaced *httptest.ResponseRecorder
			switch row.name {
			case "an agent":
				replaced = apitest.SessionRequest(t, rig.handler, http.MethodPost, path, map[string]any{"summary": row.body["summary"], "actor": apitest.SessionActor()})
			case "a restricted member whom the project names":
				replaced = apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"summary": row.body["summary"]}, apitest.AccessRestricted)
			default:
				replaced = apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"summary": row.body["summary"]}, "alice")
			}
			if replaced.Code != http.StatusCreated {
				t.Fatalf("the name at the versions: %d %s, want 201", replaced.Code, replaced.Body.String())
			}
			names := strings.NewReplacer(document, "its-id", issue, "its-issue", before.Token, "its-token")
			twinNames := strings.NewReplacer(twin, "its-id", twinIssue, "its-issue", apitest.ReadDocumentPrecondition(t, rig.handler, twin).Token, "its-token")
			whole := apitest.DecodeBody[map[string]any](t, answer)
			version := whole["version"].(map[string]any)
			version["write_recipients"] = whole["write_recipients"]
			if is, was := textOf(t, version, names), textOf(t, apitest.DecodeBody[map[string]any](t, replaced), twinNames); is != was {
				t.Errorf("the edit's version, with the recipients of its write, is\n%s\nwant, as at the versions,\n%s", is, was)
			}
			if is, was := rig.events(t, document, names), rig.events(t, twin, twinNames); len(is) == 0 || strings.Join(is, "\n") != strings.Join(was, "\n") {
				t.Errorf("the edit wrote the events\n%s\nwant, as at the versions,\n%s", strings.Join(is, "\n"), strings.Join(was, "\n"))
			}
		})
	}

	t.Run("under one key", func(t *testing.T) {
		_, document := rig.document(t, "Named under one key")
		path := "/api/v2/artifacts/" + document + "/edits"
		send := func(body map[string]any) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, rig.handler, http.MethodPost, path, body, "alice", "one-name")
		}
		first, again := send(map[string]any{"summary": summary}), send(map[string]any{"summary": summary})
		if first.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Errorf("one key two times: %d %s and %d %s, want the first answer again", first.Code, first.Body.String(), again.Code, again.Body.String())
		}
		stored := rig.stored(t, document)
		for what, body := range map[string]map[string]any{
			"an edit":   {"summary": summary, "ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line."}}},
			"a rebuild": {"rebuild": map[string]any{}},
		} {
			if other := send(body); other.Code != http.StatusUnprocessableEntity || apitest.GateRefusalOf(other).Code != "KEY_REUSED" {
				t.Errorf("the key of a name for %s: %d %s, want 422 KEY_REUSED", what, other.Code, other.Body.String())
			}
		}
		if after := rig.stored(t, document); after != stored {
			t.Errorf("the refused changes stored %s, want %s", after, stored)
		}
	})
}

func TestAnEditWithNoOperationNamesADocumentServiceThatIsDown(t *testing.T) {
	t.Parallel()
	rig := newChangeRig(t)
	_, document := rig.document(t, "A document whose service is down")
	down := testserver.ReadingServer(t, rig.database, apitest.FailingLoadStore{VersionedStore: docs.NewPgVersioned(rig.database)}, nil)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := apitest.DispatchRequest(t, down, http.MethodPost, version+"/artifacts/"+document+"/edits", map[string]any{"ops": []any{}}, "alice")
		apitest.RequireRefusedNaming(t, version, answer, http.StatusServiceUnavailable, "DOC_SERVICE_UNAVAILABLE")
	}
}

func TestAnEditThatNamesNoVersionAnswersAsBefore(t *testing.T) {
	t.Parallel()
	rig := newChangeRig(t)
	_, document := rig.document(t, "A document that no edit names")
	if _, err := apitest.ReplaceDocumentText(rig.database, rig.deps.Docs.(*docs.Service), document, "# Notes\n\nNot yet in a version.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("change the document with no version of the change: %v", err)
	}
	stored := rig.stored(t, document)
	current := apitest.ReadDocumentPrecondition(t, rig.handler, document).Token
	nothing := map[string]string{
		"/api/v1": `{"applied":0,"changed":false,"lost_ops":null,"token":"` + current + `","unchanged_ops":[],"version":null,"written":""`,
		"/api/v2": `{"applied":0,"changed":false,"lost_ops":null,"unchanged_ops":[],"version":null,"written":""`,
	}
	for _, row := range []struct {
		name, version string
		body          map[string]any
	}{
		{"no summary", "/api/v2", map[string]any{"ops": []any{}}},
		{"a blank summary", "/api/v2", map[string]any{"ops": []any{}, "summary": " \r\n\t"}},
		{"a null summary and no ops", "/api/v2", map[string]any{"summary": nil}},
		{"a summary at /api/v1", "/api/v1", map[string]any{"summary": "As it was approved"}},
		{"a rebuild at /api/v1", "/api/v1", map[string]any{"rebuild": map[string]any{}}},
	} {
		for _, login := range []string{"alice", apitest.AccessRestricted} {
			answer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, row.version+"/artifacts/"+document+"/edits", row.body, login)
			if answer.Code != http.StatusOK || !strings.HasPrefix(answer.Body.String(), nothing[row.version]) {
				t.Errorf("%s by %s: %d %s, want 200 %s", row.name, login, answer.Code, answer.Body.String(), nothing[row.version])
			}
		}
	}
	name := func(token string) map[string]any {
		return map[string]any{"summary": "As it was approved", "precondition": map[string]any{"document": token}}
	}
	if stale := rig.edit(t, document, name("sha256:"+strings.Repeat("0", 64)), "alice"); stale.Code != http.StatusConflict || apitest.GateRefusalOf(stale).Code != "PRECONDITION_FAILED" {
		t.Errorf("a name under a token that the document does not have: %d %s, want 409 PRECONDITION_FAILED", stale.Code, stale.Body.String())
	}
	if hidden := rig.edit(t, document, map[string]any{"summary": "As it was approved"}, apitest.UnlistedPerson); hidden.Code != http.StatusNotFound || apitest.GateRefusalOf(hidden).Code != "ARTIFACT_NOT_FOUND" {
		t.Errorf("a name by a restricted member whom the project does not name: %d %s, want 404 ARTIFACT_NOT_FOUND", hidden.Code, hidden.Body.String())
	}
	if after := rig.stored(t, document); after != stored {
		t.Errorf("the edits that name nothing stored %s, want %s", after, stored)
	}

	held := rig.edit(t, document, name(current), "alice")
	if named := apitest.DecodeBody[editAnswerRead](t, held); held.Code != http.StatusOK || named.Version == nil || named.Token != current {
		t.Errorf("a name under the document's token: %d %s, want 200 with the named version and the token", held.Code, held.Body.String())
	}
	if after := rig.stored(t, document); after == stored {
		t.Error("the name under the document's token stored nothing, so the comparison above would see no name")
	}

	issue, closed := rig.document(t, "A document of a closed issue")
	apitest.CloseIssue(t, rig.handler, issue)
	stored = rig.stored(t, closed)
	if refused := rig.edit(t, closed, map[string]any{"summary": "As it was approved"}, "alice"); refused.Code != http.StatusConflict || apitest.GateRefusalOf(refused).Code != "ISSUE_CLOSED" {
		t.Errorf("a name of a closed issue's document: %d %s, want 409 ISSUE_CLOSED", refused.Code, refused.Body.String())
	}
	if after := rig.stored(t, closed); after != stored {
		t.Errorf("the refused name stored %s, want %s", after, stored)
	}
}

func TestARebuildAtTheEditAddressDoesWhatTheRebuildAddressDoes(t *testing.T) {
	t.Parallel()
	rig := newChangeRig(t)
	markdown := map[string]any{"markdown": "# Notes\n\nRebuilt.\n"}
	nothing := func(*testing.T, string, string) {}
	unloaded := func(t *testing.T, _, document string) { rig.unload(t, document) }
	closed := func(t *testing.T, issue, document string) {
		apitest.CloseIssue(t, rig.handler, issue)
		rig.unload(t, document)
	}
	for _, row := range []struct {
		name    string
		prepare func(t *testing.T, issue, document string)
		rebuild map[string]any
		login   string
		status  int
		code    string
	}{
		{"with no markdown", unloaded, map[string]any{}, "alice", http.StatusOK, ""},
		{"with markdown", unloaded, markdown, "alice", http.StatusOK, ""},
		{"with markdown that is no document", unloaded, map[string]any{"markdown": "<details>x</details>"}, "alice", http.StatusBadRequest, "INVALID_MARKDOWN"},
		{"by a restricted member whom the project names", unloaded, markdown, apitest.AccessRestricted, http.StatusOK, ""},
		{"by a restricted member whom the project does not name", unloaded, markdown, apitest.UnlistedPerson, http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
		{"by nobody", unloaded, markdown, "", http.StatusUnauthorized, "NO_IDENTITY"},
		{"of a document that loads", nothing, map[string]any{}, "alice", http.StatusConflict, "DOCUMENT_LOADS"},
		{"made at a count of deletes that was not read", unloaded, map[string]any{"markdown": "# Notes\n", "delete_count": 7}, "alice", http.StatusBadRequest, "DELETE_COUNT_NOT_READ"},
		{"made at a count of deletes below zero", unloaded, map[string]any{"markdown": "# Notes\n", "delete_count": -1}, "alice", http.StatusConflict, "DOCUMENT_DELETED_SINCE_READ"},
		{"of a closed issue's document", closed, map[string]any{}, "alice", http.StatusOK, ""},
		{"of a closed issue's document, with markdown", closed, markdown, "alice", http.StatusConflict, "ISSUE_CLOSED"},
		{"of a deleted document", func(t *testing.T, _, document string) { apitest.MarkDeleted(t, rig.database, document, 1) }, map[string]any{}, "alice", http.StatusGone, "ARTIFACT_DELETED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			walk := func(address string, body map[string]any) string {
				issue, document := rig.document(t, "Rebuilt "+row.name+" at the "+address)
				row.prepare(t, issue, document)
				path := "/api/v2/artifacts/" + document + "/" + address
				answer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, body, row.login)
				if address == "edits" {
					rig.contract.HoldStatusOrDefault(t, rig.route, answer)
				}
				if answer.Code != row.status || apitest.GateRefusalOf(answer).Code != row.code {
					t.Fatalf("at the %s: %d %s, want %d %s", address, answer.Code, answer.Body.String(), row.status, row.code)
				}
				names := strings.NewReplacer(path, "its-address", document, "its-id", issue, "its-issue")
				seen := append([]string{apitest.AnswerText(answer, names)}, rig.events(t, document, names)...)
				if answer.Code == http.StatusOK {
					seen = append(seen, "the text: "+apitest.ReadDocumentPrecondition(t, rig.handler, document).Markdown)
				}
				return strings.Join(seen, "\n")
			}
			was, is := walk("rebuilds", row.rebuild), walk("edits", map[string]any{"rebuild": row.rebuild})
			if is != was {
				t.Errorf("at the edits:\n%s\nwant, as at the rebuilds:\n%s", is, was)
			}
		})
	}
}

func TestARebuildStandsAloneInItsRequest(t *testing.T) {
	t.Parallel()
	rig := newChangeRig(t)
	_, document := rig.document(t, "A document to rebuild alone")
	rig.unload(t, document)
	stored := rig.stored(t, document)
	send := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v2/artifacts/"+document+"/edits", bytes.NewReader([]byte(body)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		answer := httptest.NewRecorder()
		rig.handler.ServeHTTP(answer, request)
		rig.contract.HoldStatusOrDefault(t, rig.route, answer)
		return answer
	}
	for body, says := range map[string]string{
		`{"rebuild":{},"ops":[]}`: "names ops beside it",
		`{"rebuild":{},"ops":[{"op":"insert","after":"end","markdown":"A line."}]}`: "names ops beside it",
		`{"rebuild":{},"summary":""}`:                     "names summary beside it",
		`{"rebuild":{},"summary":"As it was approved"}`:   "names summary beside it",
		`{"rebuild":{},"precondition":{"document":"x"}}`:  "names precondition beside it",
		`{"rebuild":{},"delete_count":0}`:                 "names delete_count beside it",
		`{"Rebuild":{},"Summary":"A name","ops":[]}`:      "names Summary and ops beside it",
		`{"rebuild":null}`:                                "rebuild is null",
		`{"REBUILD":null,"summary":"As it was approved"}`: "rebuild is null",
		`{"rebuild":{},"Rebuild":null}`:                   "rebuild is null",
	} {
		answer := send(body)
		if refusal := apitest.GateRefusalOf(answer); answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || !strings.Contains(refusal.Error, says) {
			t.Errorf("the rebuild %s: %d %s, want 400 INVALID_INPUT that says %q", body, answer.Code, answer.Body.String(), says)
		}
	}
	for body, says := range map[string]string{
		`{"rebuild":[]}`:                       "rebuild takes an object, not a list",
		`{"rebuild":false}`:                    "rebuild takes an object, not true or false",
		`{"rebuild":{"markdown":["# Notes"]}}`: "rebuild.markdown takes a string, not a list",
	} {
		answer := send(body)
		if refusal := apitest.GateRefusalOf(answer); answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" || !strings.Contains(refusal.Error, says) {
			t.Errorf("the rebuild %s: %d %s, want 400 INVALID_JSON that says %q", body, answer.Code, answer.Body.String(), says)
		}
	}
	if after := rig.stored(t, document); after != stored {
		t.Errorf("the refused rebuilds stored %s, want %s", after, stored)
	}
	const alone = `{"rebuild":{},"ops":null,"summary":null,"precondition":null,"delete_count":null,"actor":{"kind":"session","id":"another-session"}}`
	if answer := send(alone); answer.Code != http.StatusOK || rig.stored(t, document) == stored {
		t.Errorf("the rebuild %s: %d %s, want 200 and the history replaced, since null is no member", alone, answer.Code, answer.Body.String())
	}
}

func TestARebuildAtTheEditAddressAdmitsWhomTheRebuildAddressAdmits(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	server := rig.BrokerTokenRig
	created := server.Serve(rig.Class(t, "browser").Request(t, http.MethodPost, "/api/v2/issues/"+apitest.WriteIssueTitled+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n"}))
	apitest.RequireTaken(t, "create the document", created, http.StatusCreated)
	document := apitest.DecodeBody[apitest.UploadedArtifact](t, created).Artifact.ID
	testserver.SeedMember(t, server.Database, server.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, server.Database, server.Deps, apitest.UnlistedPerson, "restricted", "")
	type send func(path string, body any) *httptest.ResponseRecorder
	callers := map[string]send{}
	for _, class := range rig.Classes {
		callers[class.Name] = func(path string, body any) *httptest.ResponseRecorder {
			return server.Serve(class.Request(t, http.MethodPost, path, body))
		}
	}
	for name, person := range map[string]string{"restricted, named": apitest.AccessRestricted, "restricted, not named": apitest.UnlistedPerson} {
		token := testserver.PersonalTokenOwnedBy(t, server.Database, person, model.ScopePerson)
		agent := server.AgentOf(t, person, apitest.BrokerTestProject)
		callers[name+", own token"] = func(path string, body any) *httptest.ResponseRecorder {
			return apitest.TokenRequest(t, server.Handler, http.MethodPost, path, body, token, "")
		}
		callers[name+", agent"] = func(path string, body any) *httptest.ResponseRecorder { return agent(http.MethodPost, path, body) }
	}
	const admitted, refused, hidden = "409 DOCUMENT_LOADS", "403 OAUTH_SCOPE_REQUIRED", "404 ARTIFACT_NOT_FOUND"
	wants := map[string]string{
		"browser": admitted, "writing-personal": admitted, "person-broker": admitted,
		"project-scoped": refused, "shared-agent": refused, "service-token": refused, "service-broker": refused,
		"restricted, named, own token": admitted, "restricted, named, agent": admitted,
		"restricted, not named, own token": hidden, "restricted, not named, agent": hidden,
	}
	for name := range wants {
		if callers[name] == nil {
			t.Errorf("no caller is named %q", name)
		}
	}
	for name, caller := range callers {
		answered := func(address string, body map[string]any) string {
			if err := server.Deps.Docs.(*docs.Service).Evict(t.Context(), document); err != nil {
				t.Fatalf("evict the document: %v", err)
			}
			answer := caller("/api/v2/artifacts/"+document+"/"+address, body)
			return fmt.Sprintf("%d %s", answer.Code, apitest.GateRefusalOf(answer).Code)
		}
		was := answered("rebuilds", map[string]any{})
		if want, named := wants[name]; named && was != want {
			t.Errorf("%s at the rebuilds: %s, want %s", name, was, want)
		}
		want, like := was, "at the rebuilds"
		if name == "service-broker" {
			want, like = "403 SIGN_IN_REQUIRED", "each edit of a service with no person"
			if edit := answered("edits", map[string]any{"ops": []any{}}); edit != want {
				t.Errorf("an edit by %s: %s, want %s", name, edit, want)
			}
		}
		for _, member := range []string{"rebuild", "Rebuild", "REBUILD"} {
			if is := answered("edits", map[string]any{member: map[string]any{}}); is != want {
				t.Errorf("%s at the edits with %s: %s, want %s, as %s", name, member, is, want, like)
			}
		}
	}
}

func TestAnAgentsRebuildOfADocumentThatItMayNotReadIsNotFound(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	for address, want := range map[string]string{"rebuilds": "403 OAUTH_SCOPE_REQUIRED", "edits": "404 ARTIFACT_NOT_FOUND"} {
		body := map[string]any{}
		if address == "edits" {
			body = map[string]any{"rebuild": map[string]any{}}
		}
		answer := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v2/artifacts/"+rig.Private.Document+"/"+address, body)
		if got := fmt.Sprintf("%d %s", answer.Code, apitest.GateRefusalOf(answer).Code); got != want {
			t.Errorf("an agent's rebuild of a hidden document at the %s: %s %s, want %s", address, got, answer.Body.String(), want)
		}
	}
}
