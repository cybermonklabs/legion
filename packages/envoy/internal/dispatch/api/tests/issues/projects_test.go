//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type projectResponse struct {
	Key             string `json:"key"`
	Name            string `json:"name"`
	DefaultAssignee string `json:"default_assignee"`
	CreatedAt       string `json:"created_at"`
}

// If this test fails because it is brittle, delete it.
func TestEveryProjectNamesAPerson(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)

	named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "NAMED", "name": "Named", "default_assignee": " Bob ",
	}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("a create naming a default: status=%d body=%s", named.Code, named.Body.String())
	}
	if created := apitest.DecodeBody[projectResponse](t, named); created.DefaultAssignee != "bob" {
		t.Fatalf("a create naming a default = %#v, want bob", created)
	}

	own := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OWN", "name": "Own",
	}, "alice")
	if own.Code != http.StatusCreated {
		t.Fatalf("a person creating a project with no default: status=%d body=%s", own.Code, own.Body.String())
	}
	if created := apitest.DecodeBody[projectResponse](t, own); created.DefaultAssignee != "alice" {
		t.Fatalf("a person's own project = %#v, want it defaulting to alice", created)
	}

	acting := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "ACTS", "name": "Acts for bob", "actor": apitest.SessionActor(),
	}, testserver.PersonalTokenOwnedBy(t, database, "bob"))
	if acting.Code != http.StatusCreated {
		t.Fatalf("a session acting for a person: status=%d body=%s", acting.Code, acting.Body.String())
	}
	if created := apitest.DecodeBody[projectResponse](t, acting); created.DefaultAssignee != "bob" {
		t.Fatalf("a session acting for bob created %#v, want it defaulting to bob", created)
	}

	nobody := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "NOBODY", "name": "For nobody", "actor": apitest.SessionActor(),
	})
	refusal := nobody.Body.String()
	if nobody.Code != http.StatusBadRequest || !strings.Contains(refusal, `"code":"INVALID_PROJECT"`) ||
		!strings.Contains(refusal, "default_assignee") {
		t.Fatalf("a session acting for nobody and naming none: status=%d body=%s, want 400 INVALID_PROJECT naming default_assignee", nobody.Code, refusal)
	}

	unknown := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "UNKNOWN", "name": "Unknown", "default_assignee": "mallory",
	}, "alice")
	if unknown.Code != http.StatusBadRequest || !strings.Contains(unknown.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("a create naming a login nobody has signed in with: status=%d body=%s, want 400 ASSIGNEE_NOT_ALLOWED", unknown.Code, unknown.Body.String())
	}

	unseen := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "UNSEEN", "name": "Acts for mallory", "actor": apitest.SessionActor(),
	}, testserver.PersonalTokenOwnedBy(t, database, "mallory"))
	if unseen.Code != http.StatusBadRequest || !strings.Contains(unseen.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("a session acting for a person nobody has signed in as: status=%d body=%s, want 400 ASSIGNEE_NOT_ALLOWED", unseen.Code, unseen.Body.String())
	}

	var refused int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from projects where key in ('NOBODY', 'UNKNOWN', 'UNSEEN')`).Scan(&refused); err != nil {
		t.Fatalf("count the refused projects: %v", err)
	}
	if refused != 0 {
		t.Fatalf("a refused create stored %d project(s)", refused)
	}

	cleared := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/NAMED/default-assignee",
		map[string]any{"assignee": nil}, "alice")
	if cleared.Code != http.StatusBadRequest || !strings.Contains(cleared.Body.String(), `"code":"INVALID_PROJECT"`) {
		t.Fatalf("clearing a stored default: status=%d body=%s, want 400 INVALID_PROJECT", cleared.Code, cleared.Body.String())
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(),
		`select default_assignee from projects where key = 'NAMED'`).Scan(&stored); err != nil {
		t.Fatalf("read the stored default: %v", err)
	}
	if stored != "bob" {
		t.Fatalf("stored default = %q, want bob: a refused clear writes nothing", stored)
	}

	_, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name) values ('DIRECT', 'Written straight to the table')`)
	if err == nil {
		t.Fatal("the database stored a project naming no default assignee")
	}
	if !strings.Contains(err.Error(), `null value in column "default_assignee"`) ||
		!store.ReadSQLState(err).Is(pgerrcode.NotNullViolation) {
		t.Fatalf("a direct insert with no default was refused with %v, want the not-null violation on default_assignee", err)
	}
}

func TestASessionBearerCreatesAProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)

	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "AGENT", "name": "Agent project", "default_assignee": "alice", "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("a session creates a project: status=%d body=%s", created.Code, created.Body.String())
	}
	project := apitest.DecodeBody[projectResponse](t, created)
	if project.Key != "AGENT" || project.Name != "Agent project" || project.DefaultAssignee != "alice" || project.CreatedAt == "" {
		t.Fatalf("created project = %#v", project)
	}

	var actor []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select actor from events where type = 'project.created' and project_key = 'AGENT'
	`).Scan(&actor); err != nil {
		t.Fatalf("read the project.created event: %v", err)
	}
	var by model.Actor
	if err := json.Unmarshal(actor, &by); err != nil {
		t.Fatalf("decode the project.created actor %s: %v", actor, err)
	}
	if by.Kind != "session" || by.ID != apitest.SessionActor()["id"] {
		t.Fatalf("project.created actor = %s, want the creating session", actor)
	}

	listed := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/projects", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", listed.Code, listed.Body.String())
	}
	projects := apitest.DecodeBody[[]projectResponse](t, listed)
	if len(projects) != 1 || projects[0].Key != "AGENT" || projects[0].Name != "Agent project" {
		t.Fatalf("listed projects = %#v, want the session's AGENT", projects)
	}
	if listedProjects := apitest.DecodeBody[[]map[string]any](t, listed); len(listedProjects) != 1 {
		t.Fatalf("listed projects = %#v, want one", listedProjects)
	} else if _, carried := listedProjects[0]["default_assignee"]; carried {
		t.Fatalf("the project list carried default_assignee: %s", listed.Body.String())
	}
}

func TestCreatingATakenProjectKeyIsRefusedForABearerAndACookie(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice@d.example")
	handler, _, _, withCookie, _ := testserver.NewCookieServerOn(t, database, 0)

	if first := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "TAKEN", "name": "First", "default_assignee": "alice@d.example", "actor": apitest.SessionActor(),
	}); first.Code != http.StatusCreated {
		t.Fatalf("create TAKEN: status=%d body=%s", first.Code, first.Body.String())
	}
	for _, attempt := range []struct {
		caller   string
		response *httptest.ResponseRecorder
	}{
		{"bearer", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": "TAKEN", "name": "Again", "default_assignee": "alice@d.example", "actor": apitest.SessionActor(),
		})},
		{"cookie", withCookie(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TAKEN", "name": "Again"})},
	} {
		if attempt.response.Code != http.StatusConflict || !strings.Contains(attempt.response.Body.String(), `"code":"PROJECT_EXISTS"`) {
			t.Fatalf("a %s creating a taken key: status=%d body=%s", attempt.caller, attempt.response.Code, attempt.response.Body.String())
		}
	}

	listed := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/projects", nil)
	projects := apitest.DecodeBody[[]projectResponse](t, listed)
	if len(projects) != 1 || projects[0].Name != "First" {
		t.Fatalf("listed projects = %#v, want TAKEN still named First", projects)
	}
}

func TestEveryRouteRefusesABadProjectKeyInOneWording(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, probe := range []struct {
		name, method, target, code string
		body                       any
	}{
		{"create project", http.MethodPost, "/api/v1/projects", "INVALID_PROJECT", map[string]string{"key": "bad", "name": "Bad"}},
		{"create issue", http.MethodPost, "/api/v1/issues", "INVALID_ISSUE", map[string]string{"project": "bad", "title": "Title"}},
		{"search", http.MethodGet, "/api/v1/search?q=ok&project=bad", "INVALID_PROJECT", nil},
		{"related-item check", http.MethodGet, "/api/v1/projects/bad/related?title=ok", "INVALID_PROJECT", nil},
		{"related-item check by POST", http.MethodPost, "/api/v1/projects/bad/related", "INVALID_PROJECT", map[string]string{"title": "ok"}},
		{"related-check records", http.MethodGet, "/api/v1/related-checks?project=bad", "INVALID_PROJECT", nil},
		{"near-copy check records", http.MethodGet, "/api/v1/near-copy-checks?project=bad", "INVALID_PROJECT", nil},
	} {
		response := apitest.DispatchRequest(t, handler, probe.method, probe.target, probe.body, "alice")
		body := response.Body.String()
		if response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"`+probe.code+`"`) {
			t.Errorf("%s with key \"bad\": status=%d body=%s, want 400 %s", probe.name, response.Code, body, probe.code)
		}
	}
}

func TestAnInvalidProjectIsRefusedForABearerAndAPerson(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, input := range []struct{ name, key, projectName string }{
		{"lowercase key", "agent", "Agent project"},
		{"one-character key", "A", "Agent project"},
		{"key starting with a digit", "1AGENT", "Agent project"},
		{"key over ten characters", "ABCDEFGHIJK", "Agent project"},
		{"empty name", "AGENT", ""},
		{"blank name", "AGENT", "   "},
		{"a bidi override", "AGENT", "Agent \u202eproject"},
		{"a bidi isolate", "AGENT", "Agent \u2066project"},
		{"zero-width characters only", "AGENT", "\u200b\u200d"},
		{"zero-width characters and a space only", "AGENT", "\u200b \u2060"},
		{"a control character", "AGENT", "Agent\u0007project"},
		{"a Hangul filler", "AGENT", "\u3164"},
		{"Hangul choseong and jungseong fillers", "AGENT", "\u115f\u1160"},
		{"a halfwidth Hangul filler, a space and a filler", "AGENT", "\uffa0 \u3164"},
		{"Braille pattern blanks", "AGENT", "\u2800\u2800"},
		{"a bare combining mark and a variation selector", "AGENT", "\u0301\ufe0f"},
		{"a spacing combining mark alone", "AGENT", "\u093e"},
		{"a reserved default-ignorable in the general punctuation block", "AGENT", "\u2065"},
		{"a reserved default-ignorable before the specials", "AGENT", "\ufff0"},
		{"a reserved default-ignorable in the tag block", "AGENT", "\U000E0080"},
		{"a language tag", "AGENT", "\U000E0001"},
		{"a noncharacter", "AGENT", "\ufdd0"},
	} {
		t.Run(input.name, func(t *testing.T) {
			for _, attempt := range []struct {
				caller   string
				response *httptest.ResponseRecorder
			}{
				{"bearer", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
					"key": input.key, "name": input.projectName, "actor": apitest.SessionActor(),
				})},
				{"person", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
					"key": input.key, "name": input.projectName,
				}, "alice")},
			} {
				body := attempt.response.Body.String()
				if attempt.response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_PROJECT"`) {
					t.Fatalf("a %s creating key %q name %q: status=%d body=%s, want 400 INVALID_PROJECT", attempt.caller, input.key, input.projectName, attempt.response.Code, body)
				}
			}
		})
	}
}

func TestAVisibleNameWithFormatCharactersIsAcceptedForABearerAndAPerson(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for index, name := range []string{
		"Team 👨\u200d👩\u200d👧\u200d👦",
		"👩\u200d💻 Squad",
		"🏴\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F Team",
		"Project שלום\u200f",
		"Super\u00adcalifragilistic",
		"한국 팀",
		"cafe\u0301",
		"Cafe\u0301",
		"नमस्ते",
		"น้ำ",
		"\u1112\u1161\u11ab",
		"🫩",
		"Team 🫩",
	} {
		bearer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": fmt.Sprintf("VISB%d", index), "name": name,
			"default_assignee": "alice", "actor": apitest.SessionActor(),
		})
		if bearer.Code != http.StatusCreated {
			t.Errorf("a bearer creating name %q: status=%d body=%s, want 201", name, bearer.Code, bearer.Body.String())
		}
		person := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": fmt.Sprintf("VISP%d", index), "name": name,
		}, "alice")
		if person.Code != http.StatusCreated {
			t.Errorf("a person creating name %q: status=%d body=%s, want 201", name, person.Code, person.Body.String())
		}
	}
}

func TestACodePointGoLeavesUnassignedIsVisibleForABearerAndAPerson(t *testing.T) {
	t.Parallel()
	unassigned := rune(-1)
	for candidate := rune(0x30000); candidate <= 0x3FFFD; candidate++ {
		if unicode.Is(unicode.Cn, candidate) {
			unassigned = candidate
			break
		}
	}
	if unassigned < 0 {
		t.Fatal("Go's Unicode tables assign every code point in U+30000-U+3FFFD; pick another unassigned range for this test")
	}
	handler := testserver.NewTestHandler(t)
	name := string(unassigned)
	if bearer := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": "UNASB", "name": name, "default_assignee": "alice", "actor": apitest.SessionActor(),
	}); bearer.Code != http.StatusCreated {
		t.Errorf("a bearer creating name U+%04X: status=%d body=%s, want 201", unassigned, bearer.Code, bearer.Body.String())
	}
	if person := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "UNASP", "name": name,
	}, "alice"); person.Code != http.StatusCreated {
		t.Errorf("a person creating name U+%04X: status=%d body=%s, want 201", unassigned, person.Code, person.Body.String())
	}
}

func TestAProjectNameOverTheCapIsCapExceededForABearerAndAPerson(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, caller := range []struct {
		name, key string
		send      func(body map[string]any) *httptest.ResponseRecorder
	}{
		{"bearer", "CAPB", func(body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = apitest.SessionActor()
			body["default_assignee"] = "alice"
			return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/projects", body)
		}},
		{"person", "CAPP", func(body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", body, "alice")
		}},
	} {
		for name, test := range apitest.OverCapCases(contracts.ProjectNameMax) {
			refused := caller.send(map[string]any{"key": caller.key, "name": "  " + test.Text + "  "})
			testserver.AssertCapExceeded(t, caller.name+" "+name, refused, "name", test.Length, contracts.ProjectNameMax, "")
		}
		atCap := "  " + strings.Repeat("n", contracts.ProjectNameMax) + "  "
		if created := caller.send(map[string]any{"key": caller.key, "name": atCap}); created.Code != http.StatusCreated {
			t.Fatalf("a %s's name at the cap: status=%d body=%s, want 201", caller.name, created.Code, created.Body.String())
		}
	}
}

func TestListProjectsIncludesCreatedAt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", listed.Code, listed.Body.String())
	}
	projects := apitest.DecodeBody[[]projectResponse](t, listed)
	if len(projects) != 1 || projects[0].Key != "CORE" || projects[0].CreatedAt == "" {
		t.Fatalf("listed projects: got %#v", projects)
	}
}

func TestProjectAndSettingsMutationsAppendLiveEvents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-repository", map[string]string{
		"repo": "owner/repo",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("set the default repository: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "State owner",
	}, "alice")
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]any{
		"pinned": true,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("write user state: status=%d body=%s", response.Code, response.Body.String())
	}

	rows, err := database.Pool.Query(t.Context(), `
		select type, coalesce(project_key, ''), coalesce(issue_key, ''), notify
		from events
		where type in ('project.created', 'project.updated', 'user_state.updated')
		order by id
	`)
	if err != nil {
		t.Fatalf("read settings events: %v", err)
	}
	defer rows.Close()
	type persistedEvent struct {
		Type    string
		Project string
		Issue   string
		Notify  bool
	}
	var got []persistedEvent
	for rows.Next() {
		var event persistedEvent
		if err := rows.Scan(&event.Type, &event.Project, &event.Issue, &event.Notify); err != nil {
			t.Fatalf("scan settings event: %v", err)
		}
		got = append(got, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate settings events: %v", err)
	}
	want := []persistedEvent{
		{Type: "project.created", Project: "CORE"},
		{Type: "project.updated", Project: "CORE", Notify: true},
		{Type: "user_state.updated", Project: "CORE"},
	}
	if len(got) != len(want) {
		t.Fatalf("settings events = %#v, want %#v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("settings event %d = %#v, want %#v", index, got[index], want[index])
		}
	}
}

func TestListProjectsCountsOpenAsksOnIssuesAndDocuments(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Open issue",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create open issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	openIssue := apitest.DecodeBody[model.Issue](t, issueResponse)
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+openIssue.Key+"/asks", map[string]any{
		"question": "Issue ask", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("create issue ask: status=%d body=%s", response.Code, response.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	openDocumentAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Document ask", "actor": apitest.SessionActor(),
	})
	if openDocumentAsk.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", openDocumentAsk.Code, openDocumentAsk.Body.String())
	}
	answeredDocumentAsk := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Answered document ask", "actor": apitest.SessionActor(),
	})
	if answeredDocumentAsk.Code != http.StatusCreated {
		t.Fatalf("create answered document ask: status=%d body=%s", answeredDocumentAsk.Code, answeredDocumentAsk.Body.String())
	}
	answered := apitest.DecodeBody[model.Ask](t, answeredDocumentAsk)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered.ID+"/answer", map[string]string{"text": "Done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer document ask: status=%d body=%s", response.Code, response.Body.String())
	}
	closedResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Closed issue",
	}, "alice")
	if closedResponse.Code != http.StatusCreated {
		t.Fatalf("create closed issue: status=%d body=%s", closedResponse.Code, closedResponse.Body.String())
	}
	closedIssue := apitest.DecodeBody[model.Issue](t, closedResponse)
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closedIssue.Key+"/asks", map[string]any{
		"question": "Closed issue ask", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("create closed issue ask: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closedIssue.Key, map[string]string{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", listed.Code, listed.Body.String())
	}
	projects := apitest.DecodeBody[[]model.Project](t, listed)
	if len(projects) != 1 || projects[0].Key != "CORE" || projects[0].OpenAsks != 2 {
		t.Fatalf("listed projects = %#v, want CORE with two open asks", projects)
	}
}

var projectListPaths = []string{
	"/api/v1/projects", "/api/v2/projects?include=default_assignee",
	"/api/v2/projects?limit=1", "/api/v2/projects?limit=1&offset=1", "/api/v2/projects?limit=1&offset=2",
}

func projectListBodies(t *testing.T, f testserver.AccessFixture, login string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	for _, path := range projectListPaths {
		response := f.Send(t, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, path+" as "+login, response, http.StatusOK)
		bodies[path] = response.Body.String()
	}
	return bodies
}

func wantProjectLists(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for _, path := range projectListPaths {
		if got[path] != want[path] {
			t.Errorf("%s: %s answers %s; want %s", what, path, got[path], want[path])
		}
	}
}

func wantListedProjects(t *testing.T, what string, bodies map[string]string, want ...string) {
	t.Helper()
	var projects []model.Project
	if err := json.Unmarshal([]byte(bodies[projectListPaths[0]]), &projects); err != nil {
		t.Fatalf("%s: decode the /api/v1 list: %v", what, err)
	}
	var page core.PageForTest[api.ProjectV2ForTest]
	if err := json.Unmarshal([]byte(bodies[projectListPaths[1]]), &page); err != nil {
		t.Fatalf("%s: decode the /api/v2 list: %v", what, err)
	}
	var v1, v2 []string
	for _, project := range projects {
		v1 = append(v1, fmt.Sprintf("%s %d", project.Key, project.OpenAsks))
	}
	for _, project := range page.Items {
		v2 = append(v2, fmt.Sprintf("%s %d", project.Key, project.OpenAsks))
	}
	if !slices.Equal(v1, want) || !slices.Equal(v2, want) || page.Total != len(want) {
		t.Fatalf("%s: /api/v1 lists %q, /api/v2 lists %q of %d; want the keys and open asks %q", what, v1, v2, page.Total, want)
	}
}

// A project that a person may not see leaves both lists as they were before it was created: rows, open asks, total and
// each page of one. While every project is public and nobody's access is limited, turning row security on changes nothing.
func TestProjectListsFilterRowsAndTotals(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	create := func(key string, asks int) {
		t.Helper()
		issue := f.Project(t, key)
		for range asks {
			apitest.RequireTaken(t, "ask on "+issue, f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
				map[string]any{"question": "Which way?"}, apitest.AccessOwner), http.StatusCreated)
		}
	}
	create("ALLOWED", 1)
	create("PUBLIC", 3)
	apitest.RequireTaken(t, "list the limited member on ALLOWED", f.Send(t, http.MethodPut,
		"/api/v2/projects/ALLOWED/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	absent := map[string]map[string]string{}
	for login, want := range map[string][]string{apitest.AccessFull: {"ALLOWED 1", "PUBLIC 3"}, apitest.AccessRestricted: {"ALLOWED 1"}} {
		absent[login] = projectListBodies(t, f, login)
		wantListedProjects(t, "before HIDDEN exists, as "+login, absent[login], want...)
	}

	create("HIDDEN", 2)
	testserver.SeedMember(t, f.Database, f.Deps, apitest.AccessRestricted, string(model.MemberFull), "")
	var hidesNothing bool
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select turned_on_at is null and not exists (select from people where member_kind <> 'full') from row_security_switch
	`).Scan(&hidesNothing); err != nil || !hidesNothing {
		t.Fatalf("the public control hides nothing with row security off: %t (%v)", hidesNothing, err)
	}
	public := projectListBodies(t, f, apitest.AccessFull)
	wantListedProjects(t, "while every project is public", public, "ALLOWED 1", "HIDDEN 2", "PUBLIC 3")
	storetest.TurnRowSecurityOn(t, f.Database)
	wantProjectLists(t, "every project public under row security", projectListBodies(t, f, apitest.AccessFull), public)
	testserver.SeedMember(t, f.Database, f.Deps, apitest.AccessRestricted, string(model.MemberRestricted), "")

	f.MakePrivate(t, "HIDDEN")
	for login, want := range absent {
		wantProjectLists(t, "HIDDEN private, as "+login, projectListBodies(t, f, login), want)
	}
	wantListedProjects(t, "HIDDEN private, as its owner", projectListBodies(t, f, apitest.AccessOwner), "ALLOWED 1", "HIDDEN 2", "PUBLIC 3")
}

// A person who loses a private project reads both lists as before they had it. GONE sorts before KEPT, so a page of one
// shows it while they see it.
func TestALostProjectLeavesBothProjectLists(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "GONE")
	f.Project(t, "KEPT")
	f.MakePrivate(t, "GONE")
	const group = "gone-crew"
	by := model.Actor{Kind: "user", ID: apitest.AccessOwner}
	writeGroup := func(members ...string) {
		t.Helper()
		apitest.AccessWrite(t, f.Database, "write the members of "+group, func(tx pgx.Tx) error {
			_, _, err := access.PutGroup(t.Context(), tx, f.Deps.Events, group, apitest.AccessOwner, members, by)
			return err
		})
	}
	writeGroup()
	apitest.AccessWrite(t, f.Database, "list "+group+" on GONE", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, f.Deps.Events, "GONE", access.PrincipalGroup, group, by)
		return err
	})
	onList := func(method, key, login string) {
		t.Helper()
		apitest.RequireTaken(t, method+" "+login+" on "+key+"'s list", f.Send(t, method,
			"/api/v2/projects/"+key+"/access/persons/"+login, nil, apitest.AccessOwner), http.StatusOK)
	}
	onList(http.MethodPut, "KEPT", apitest.AccessRestricted)

	for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
		without := projectListBodies(t, f, login)
		wantListedProjects(t, "before "+login+" sees GONE", without, "KEPT 0")
		for _, loss := range []struct {
			name       string
			give, take func()
		}{
			{"taken off GONE's list by its owner", func() { onList(http.MethodPut, "GONE", login) }, func() { onList(http.MethodDelete, "GONE", login) }},
			{"out of a group on GONE's list", func() { writeGroup(login) }, func() { writeGroup() }},
		} {
			loss.give()
			wantListedProjects(t, login+" before they are "+loss.name, projectListBodies(t, f, login), "GONE 0", "KEPT 0")
			loss.take()
			wantProjectLists(t, login+" "+loss.name, projectListBodies(t, f, login), without)
		}
	}
}
