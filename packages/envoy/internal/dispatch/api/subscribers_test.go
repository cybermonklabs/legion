package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMatchingTopics(t *testing.T) {
	t.Parallel()
	base := "notifications.dispatch.issue.T-1"
	cases := []struct {
		name   string
		topics []string
		want   []string
	}{
		{
			name:   "bare topic alone never matches a typed event",
			topics: []string{base},
			want:   []string{},
		},
		{
			name:   "the paired wildcard matches",
			topics: []string{base, base + ".>"},
			want:   []string{base + ".>"},
		},
		{
			name:   "a broader dispatch-wide wildcard matches",
			topics: []string{"notifications.dispatch.>"},
			want:   []string{"notifications.dispatch.>"},
		},
		{
			name:   "an unrelated issue's topic does not match",
			topics: []string{"notifications.dispatch.issue.T-2.>"},
			want:   []string{},
		},
		{
			name:   "the session's own inbox topic does not match",
			topics: []string{"notifications.agent.ses_1"},
			want:   []string{},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := matchingTopics(testCase.topics, base); !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("matchingTopics(%v, %q) = %v, want %v", testCase.topics, base, got, testCase.want)
			}
		})
	}
}

type fakeListener struct {
	mu              sync.Mutex
	interests       map[string][]string
	lastSeen        map[string]int64
	sessions        []map[string]any
	calls           []unsubscribeCall
	failUnsubscribe bool
	filterInterests bool
	// refuseList, when set, answers a list read (its path: /v1/interests/ or /v1/sessions) in
	refuseList func(w http.ResponseWriter, path string) bool
}

type unsubscribeCall struct {
	sessionID string
	topics    []string
}

func newFakeListener(t *testing.T, interests map[string][]string, sessions []map[string]any) (string, *fakeListener) {
	t.Helper()
	if interests == nil {
		interests = map[string][]string{}
	}
	state := &fakeListener{interests: interests, sessions: sessions}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string   `json:"session_id"`
			Topics    []string `json:"topics"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		state.mu.Lock()
		if state.failUnsubscribe {
			state.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		cut := map[string]bool{}
		for _, topic := range body.Topics {
			cut[topic] = true
		}
		next := make([]string, 0, len(state.interests[body.SessionID]))
		for _, topic := range state.interests[body.SessionID] {
			if !cut[topic] {
				next = append(next, topic)
			}
		}
		state.interests[body.SessionID] = next
		state.calls = append(state.calls, unsubscribeCall{sessionID: body.SessionID, topics: body.Topics})
		state.mu.Unlock()
		WriteJSON(w, http.StatusOK, map[string][]string{"removed": body.Topics})
	})
	mux.HandleFunc("/v1/interests/", func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/interests/")
		state.mu.Lock()
		defer state.mu.Unlock()
		if sessionID == "" {
			if state.refuseList != nil && state.refuseList(w, r.URL.Path) {
				return
			}
			rows := make([]map[string]any, 0, len(state.interests))
			for id, topics := range state.interests {
				if state.filterInterests {
					matched := make([]string, 0, len(topics))
					for _, topic := range topics {
						if routing.Match(topic, r.URL.Query().Get("subject")) {
							matched = append(matched, topic)
						}
					}
					if len(matched) == 0 {
						continue
					}
					topics = matched
				}
				row := map[string]any{"session_id": id, "topics": topics, "updated_at": 1700000000000}
				if lastSeen, ok := state.lastSeen[id]; ok {
					row["last_seen"] = lastSeen
				}
				rows = append(rows, row)
			}
			WriteJSON(w, http.StatusOK, rows)
			return
		}
		topics, ok := state.interests[sessionID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "topics": topics, "updated_at": 1700000000000})
	})
	mux.HandleFunc("/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.refuseList != nil && state.refuseList(w, r.URL.Path) {
			return
		}
		WriteJSON(w, http.StatusOK, state.sessions)
	})
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	return server.URL, state
}

func (f *fakeListener) unsubscribeCalls() []unsubscribeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]unsubscribeCall(nil), f.calls...)
}

func newSubscribersHandler(t *testing.T, database *store.Store, envoyURL string) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond,
	})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		EnvoyURL:    envoyURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), deps).Wait)
	return mux
}

func createTestIssue(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": title,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func TestListIssueSubscribersFiltersEnrichesAndSortsByLastSeen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	envoyURL, _ := newFakeListener(t, map[string][]string{
		"live":      {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
		"gone":      {"notifications.dispatch.issue." + key + ".>"},
		"elsewhere": {"notifications.dispatch.issue.OTHER-1.>"},
	}, []map[string]any{
		{"session_id": "live", "title": "planner", "last_seen": 1800000000000},
	})
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if len(rows) != 2 {
		t.Fatalf("subscribers = %#v, want 2 rows (elsewhere excluded)", rows)
	}
	if rows[0]["session_id"] != "live" || rows[0]["live"] != true || rows[0]["title"] != "planner" {
		t.Fatalf("live row = %#v", rows[0])
	}
	if rows[1]["session_id"] != "gone" || rows[1]["live"] != false {
		t.Fatalf("dead row = %#v", rows[1])
	}
	liveTopics, _ := rows[0]["topics"].([]any)
	if len(liveTopics) != 1 || liveTopics[0] != "notifications.dispatch.issue."+key+".>" {
		t.Fatalf("live topics = %#v, want only the wildcard form", liveTopics)
	}
}

// If this test fails because it is brittle, delete it.
func TestPublicIssueSubscribersIncludeProjectOnlyInterests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	created := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": "REAL", "name": "Stored project"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create stored project: status=%d body=%s", created.Code, created.Body.String())
	}
	seedExec(t, database, "an issue whose stored project differs from its key prefix", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('PREFIX-1', 'REAL', 1, 'Stored issue', '{"kind":"user","id":"alice"}', 'U')
	`)
	for _, owner := range []struct {
		name, key, project, wrongProject string
	}{{"matching", key, "TEST", "OTHER"}, {"differing", "PREFIX-1", "REAL", "PREFIX"}} {
		t.Run(owner.name, func(t *testing.T) {
			legacy := "notifications.dispatch.issue." + owner.key + ".>"
			project := "notifications.dispatch.issue." + owner.project + "." + owner.key + ".>"
			broad := "notifications.dispatch.issue." + owner.project + ".>"
			for _, listener := range []struct {
				name    string
				filters bool
			}{{"whole", false}, {"filtered", true}} {
				t.Run(listener.name, func(t *testing.T) {
					envoyURL, state := newFakeListener(t, map[string][]string{
						"project-only":  {broad},
						"project-exact": {project},
						"legacy-only":   {legacy},
						"both":          {legacy, project},
						"wide":          {"notifications.dispatch.>"},
						"wrong-project": {"notifications.dispatch.issue." + owner.wrongProject + ".>"},
					}, nil)
					state.mu.Lock()
					state.filterInterests = listener.filters
					state.mu.Unlock()
					handler := newSubscribersHandler(t, database, envoyURL)
					for _, version := range []string{"v1", "v2"} {
						t.Run(version, func(t *testing.T) {
							target := "/api/" + version + "/issues/" + owner.key + "/subscribers"
							response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
							if response.Code != http.StatusOK {
								t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
							}
							var rows []subscriber
							if version == "v2" {
								rows = decodeBody[page[subscriber]](t, response).Items
							} else {
								rows = decodeBody[[]subscriber](t, response)
							}
							counts := map[string]int{}
							for _, row := range rows {
								counts[row.SessionID]++
							}
							if len(rows) != 5 || counts["project-only"] != 1 || counts["project-exact"] != 1 ||
								counts["legacy-only"] != 1 || counts["both"] != 1 || counts["wide"] != 1 {
								t.Fatalf("public subscriber audience = %#v", rows)
							}
							for _, row := range rows {
								switch row.SessionID {
								case "project-only", "wide":
									via := broad
									if row.SessionID == "wide" {
										via = "notifications.dispatch.>"
									}
									if row.Removable || row.Via != via {
										t.Errorf("broad subscriber = %#v, want non-removable via %q", row, via)
									}
								case "project-exact", "legacy-only", "both":
									if !row.Removable || row.Via != "" {
										t.Errorf("issue-specific subscriber = %#v, want removable", row)
									}
								}
								if row.SessionID == "both" && !slices.Equal(row.Topics, []string{legacy, project}) {
									t.Errorf("dual-form subscriber topics = %v, want both registered forms", row.Topics)
								}
							}
							refused := dispatchRequest(t, handler, http.MethodDelete, target+"/project-only", nil, "alice")
							if refused.Code != http.StatusConflict {
								t.Fatalf("remove project-wide subscription: status=%d body=%s", refused.Code, refused.Body.String())
							}
							removed := dispatchRequest(t, handler, http.MethodDelete, target+"/project-exact", nil, "alice")
							if removed.Code != http.StatusNoContent {
								t.Fatalf("remove exact project subscription: status=%d body=%s", removed.Code, removed.Body.String())
							}
							calls := state.unsubscribeCalls()
							if len(calls) == 0 || calls[len(calls)-1].sessionID != "project-exact" || !slices.Equal(calls[len(calls)-1].topics, []string{project}) {
								t.Fatalf("exact project unsubscribe calls = %#v", calls)
							}
							state.mu.Lock()
							state.interests["project-exact"] = []string{project}
							state.mu.Unlock()
						})
					}
				})
			}
		})
	}
}

func TestSubscribersShowADeadSessionsLastHeartbeat(t *testing.T) {
	t.Parallel()
	const topic = "notifications.dispatch.issue.TEST-1.>"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"live":       {topic},
		"known_dead": {topic},
		"lost_dead":  {topic},
	}, []map[string]any{
		{"session_id": "live", "title": "planner", "last_seen": 1800000000000},
	})
	listener.lastSeen = map[string]int64{"live": 1700000100000, "known_dead": 1700000200000}
	s := &server{deps: Deps{Envoy: envoy.New(envoyURL)}}

	response := httptest.NewRecorder()
	rows, ok := s.subscribersOf(response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issueSubscriberBase("TEST-1"))
	if !ok {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	got := make(map[string]subscriber, len(rows))
	for _, row := range rows {
		got[row.SessionID] = row
	}
	for id, want := range map[string]struct {
		live     bool
		lastSeen int64
	}{
		"live":       {live: true, lastSeen: 1800000000000},
		"known_dead": {live: false, lastSeen: 1700000200000},
		"lost_dead":  {live: false, lastSeen: 1700000000000},
	} {
		if row, ok := got[id]; !ok || row.Live != want.live || row.LastSeen != want.lastSeen {
			t.Fatalf("subscriber %s = %+v (listed %v), want live %v and last_seen %d; all rows %+v", id, row, ok, want.live, want.lastSeen, rows)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestListIssueSubscribersAnswersACredentialThatSeesTheProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	hiddenKey := createTestIssue(t, bootstrap, "HIDE", "Hidden issue")
	hiddenDocument := createProjectDocument(t, bootstrap, "HIDE", "Hidden notes", "# Hidden notes\n")
	hiddenIssueDocument := uploadDocument(t, bootstrap, "/api/v1/issues/"+hiddenKey, "notes.md", "# Notes\n").Artifact.ID
	seedExec(t, database, "the second project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {
			issueSubscriberBase(key) + ".>", issueSubscriberBase(hiddenKey) + ".>",
			documentSubscriberBase(hiddenDocument.Project, hiddenDocument.Slug) + ".>",
		},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)
	sessionsOf := func(t *testing.T, response *httptest.ResponseRecorder, v2 bool) []string {
		t.Helper()
		rows := []subscriber(nil)
		if v2 {
			rows = decodeBody[page[subscriber]](t, response).Items
		} else {
			rows = decodeBody[[]subscriber](t, response)
		}
		sessions := make([]string, 0, len(rows))
		for _, row := range rows {
			sessions = append(sessions, row.SessionID)
		}
		return sessions
	}
	scopeless := personalTokenHolding(t, database)

	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + key + "/subscribers"
		v2 := version == "v2"
		browser := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if browser.Code != http.StatusOK || !slices.Equal(sessionsOf(t, browser, v2), []string{"planner"}) {
			t.Fatalf("the browser reads %s: status=%d body=%s, want 200 listing planner", target, browser.Code, browser.Body.String())
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token holding no scope": scopeless} {
			read := agentRequest(t, handler, http.MethodGet, target, nil, token)
			if read.Code != http.StatusOK || read.Body.String() != browser.Body.String() {
				t.Fatalf("%s reads %s: status=%d body=%s, want 200 with the browser's answer %s",
					name, target, read.Code, read.Body.String(), browser.Body.String())
			}
		}
	}

	listReads := 0
	listener.mu.Lock()
	listener.refuseList = func(http.ResponseWriter, string) bool {
		listReads++
		return false
	}
	listener.mu.Unlock()
	readsSoFar := func() int {
		listener.mu.Lock()
		defer listener.mu.Unlock()
		return listReads
	}
	for _, hidden := range []struct {
		target, missing string
		code            apicode.Code
	}{
		{"/api/v1/issues/" + hiddenKey + "/subscribers", "/api/v1/issues/NOPE-1/subscribers", apicode.IssueNotFound},
		{"/api/v2/issues/" + hiddenKey + "/subscribers", "/api/v2/issues/NOPE-1/subscribers", apicode.IssueNotFound},
		{"/api/v1/artifacts/" + hiddenDocument.ID + "/subscribers", "/api/v1/artifacts/" + uuid.NewString() + "/subscribers", apicode.ArtifactNotFound},
		{"/api/v2/artifacts/" + hiddenDocument.ID + "/subscribers", "/api/v2/artifacts/" + uuid.NewString() + "/subscribers", apicode.ArtifactNotFound},
	} {
		owner := dispatchRequest(t, handler, http.MethodGet, hidden.target, nil, "alice")
		if owner.Code != http.StatusOK || !slices.Equal(sessionsOf(t, owner, strings.HasPrefix(hidden.target, "/api/v2/")), []string{"planner"}) {
			t.Fatalf("the private project's owner reads %s: status=%d body=%s, want 200 listing planner",
				hidden.target, owner.Code, owner.Body.String())
		}
		code := hidden.code.Name()
		missing := agentRequest(t, handler, http.MethodGet, hidden.missing, nil, "agent-token")
		if got, _ := refusalOf(t, missing); missing.Code != http.StatusNotFound || got != code {
			t.Fatalf("the shared token reads %s: status=%d body=%s, want 404 %s", hidden.missing, missing.Code, missing.Body.String(), code)
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token listing no project": scopeless} {
			before := readsSoFar()
			refused := agentRequest(t, handler, http.MethodGet, hidden.target, nil, token)
			if got, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || got != code {
				t.Fatalf("%s reads %s: status=%d body=%s, want 404 %s, the answer of an object that does not exist",
					name, hidden.target, refused.Code, refused.Body.String(), code)
			}
			if asked := readsSoFar() - before; asked != 0 {
				t.Fatalf("%s reads %s: the listener was asked %d times, want none before the refusal", name, hidden.target, asked)
			}
		}
	}

	for _, target := range []string{
		"/api/v1/artifacts/" + hiddenIssueDocument + "/subscribers",
		"/api/v2/artifacts/" + hiddenIssueDocument + "/subscribers",
	} {
		owner := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if code, _ := refusalOf(t, owner); owner.Code != http.StatusBadRequest || code != apicode.ArtifactLinked.Name() {
			t.Fatalf("the private project's owner reads %s: status=%d body=%s, want 400 ARTIFACT_LINKED", target, owner.Code, owner.Body.String())
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token listing no project": scopeless} {
			refused := agentRequest(t, handler, http.MethodGet, target, nil, token)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || code != apicode.ArtifactNotFound.Name() ||
				strings.Contains(refused.Body.String(), hiddenKey) {
				t.Fatalf("%s reads %s: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND naming no issue",
					name, target, refused.Code, refused.Body.String())
			}
		}
	}
}

func TestListIssueSubscribersReportsEnvoyUnavailable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, handler, "TEST", "Issue")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestListSubscribersReportsARefillingListenerAsRefilling(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	document := createProjectDocument(t, bootstrap, "TEST", "Design notes", "# Design notes\n")
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue." + key + ".>"},
		"writer":  {"notifications.dispatch.document." + document.Project + "." + document.Slug + ".>"},
	}, []map[string]any{{"session_id": "planner", "title": "planner", "last_seen": 200}})
	handler := newSubscribersHandler(t, database, envoyURL)
	refuse := func(path string, answer func(http.ResponseWriter)) {
		listener.mu.Lock()
		defer listener.mu.Unlock()
		listener.refuseList = func(w http.ResponseWriter, read string) bool {
			if read != path {
				return false
			}
			answer(w)
			return true
		}
	}
	refilling := func(w http.ResponseWriter) { answerListRefilling(w, "7") }
	plain := func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) }

	for _, route := range []string{"/api/v1/issues/" + key + "/subscribers", "/api/v1/artifacts/" + document.ID + "/subscribers"} {
		for _, path := range []string{"/v1/interests/", "/v1/sessions"} {
			refuse(path, refilling)
			requireEnvoyRefilling(t, dispatchRequest(t, handler, http.MethodGet, route, nil, "alice"), "7")

			refuse(path, plain)
			response := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("GET %s with %s refused plainly: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", route, path, response.Code, response.Body.String())
			}
		}
	}
}

func TestListArtifactSubscribersRejectsIssueLinkedArtifacts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	uploaded := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload artifact: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	artifactID := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	envoyURL, _ := newFakeListener(t, nil, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/subscribers", nil, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_LINKED"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestListArtifactSubscribersForUnlinkedDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	if response := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, bootstrap, "CORE", "Design notes", "# Design notes\n")
	envoyURL, _ := newFakeListener(t, map[string][]string{
		"writer": {"notifications.dispatch.document." + document.Project + "." + document.Slug + ".>"},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/subscribers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	if len(rows) != 1 || rows[0]["session_id"] != "writer" {
		t.Fatalf("subscribers = %#v", rows)
	}
}

func TestUnsubscribeIssueSessionRemovesTopicsAppendsEventAndNotifiesTheSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, []map[string]any{{"session_id": "planner", "title": "planner", "last_seen": 200}})
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if response.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}

	if calls := listener.unsubscribeCalls(); len(calls) != 1 ||
		calls[0].sessionID != "planner" ||
		!reflect.DeepEqual(calls[0].topics, []string{"notifications.dispatch.issue." + key + ".>"}) {
		t.Fatalf("listener unsubscribe calls = %#v", calls)
	}

	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	events := decodeBody[[]struct {
		Type    string `json:"type"`
		Notify  bool   `json:"notify"`
		Payload struct {
			SessionID string      `json:"session_id"`
			By        model.Actor `json:"by"`
			Topics    []string    `json:"topics"`
		} `json:"payload"`
	}](t, log)
	removed := events[len(events)-1]
	if removed.Type != "subscription.removed" || !removed.Notify {
		t.Fatalf("last event = %#v, want a notifying subscription.removed", removed)
	}
	if removed.Payload.SessionID != "planner" || removed.Payload.By != (model.Actor{Kind: "user", ID: "alice", Proven: true}) ||
		!reflect.DeepEqual(removed.Payload.Topics, []string{"notifications.dispatch.issue." + key + ".>"}) {
		t.Fatalf("subscription.removed payload = %#v", removed.Payload)
	}

	remaining := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if rows := decodeBody[[]map[string]any](t, remaining); len(rows) != 0 {
		t.Fatalf("subscribers after unsubscribe = %#v, want none", rows)
	}
}

func TestUnsubscribeRefusesABroadWildcardSubscriptionAndLeavesItIntact(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key1 := createTestIssue(t, bootstrap, "TEST", "Issue one")
	created2 := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue two",
	}, "alice")
	if created2.Code != http.StatusCreated {
		t.Fatalf("create second issue: status=%d body=%s", created2.Code, created2.Body.String())
	}
	key2 := decodeBody[struct {
		Key string `json:"key"`
	}](t, created2).Key
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"wide": {"notifications.dispatch.>"},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key1+"/subscribers", nil, "alice")
	rows := decodeBody[[]map[string]any](t, before)
	if len(rows) != 1 || rows[0]["session_id"] != "wide" || rows[0]["removable"] != false ||
		rows[0]["via"] != "notifications.dispatch.>" {
		t.Fatalf("subscribers before = %#v, want the wide subscriber marked non-removable", rows)
	}

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key1+"/subscribers/wide", nil, "alice")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"NOT_REMOVABLE"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if calls := listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("listener unsubscribe calls = %#v, want none — the wildcard must never be removed", calls)
	}

	after := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key2+"/subscribers", nil, "alice")
	if rows := decodeBody[[]map[string]any](t, after); len(rows) != 1 || rows[0]["session_id"] != "wide" {
		t.Fatalf("subscribers of the other issue after the refused unsubscribe = %#v, want \"wide\" still present", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestUnsubscribeCommitsItsAuditEventBeforeAListenerFailureAndRetriesIdempotently(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"},
	}, nil)
	listener.failUnsubscribe = true
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNSUBSCRIBE_FAILED"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}

	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	if !strings.Contains(log.Body.String(), `"type":"subscription.remove_requested"`) {
		t.Fatalf("event log did not record the durable unsubscribe command: %s", log.Body.String())
	}
	remaining := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if rows := decodeBody[[]map[string]any](t, remaining); len(rows) != 1 || rows[0]["session_id"] != "planner" {
		t.Fatalf("subscribers after the failed unsubscribe = %#v, want \"planner\" still intact", rows)
	}

	listener.failUnsubscribe = false
	retry := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if retry.Code != http.StatusNoContent {
		t.Fatalf("retry status=%d body=%s", retry.Code, retry.Body.String())
	}
	log = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	if strings.Count(log.Body.String(), `"type":"subscription.removed"`) != 1 {
		t.Fatalf("retry duplicated the durable unsubscribe command: %s", log.Body.String())
	}
}

func TestUnsubscribeAfterResubscriptionAppendsAnotherCompletion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {topic},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	first := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if first.Code != http.StatusNoContent {
		t.Fatalf("first unsubscribe: status=%d body=%s", first.Code, first.Body.String())
	}
	listener.mu.Lock()
	listener.interests["planner"] = []string{topic, topic}
	listener.mu.Unlock()

	second := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if second.Code != http.StatusNoContent {
		t.Fatalf("second unsubscribe: status=%d body=%s", second.Code, second.Body.String())
	}
	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, "alice")
	events := decodeBody[[]struct {
		ID      int64  `json:"id"`
		Type    string `json:"type"`
		Payload struct {
			RequestEventID int64 `json:"request_event_id"`
		} `json:"payload"`
	}](t, log)
	var requested, completed []int64
	for _, event := range events {
		switch event.Type {
		case "subscription.remove_requested":
			requested = append(requested, event.ID)
		case "subscription.removed":
			completed = append(completed, event.Payload.RequestEventID)
		}
	}
	if len(requested) != 2 || !reflect.DeepEqual(completed, requested) {
		t.Fatalf("resubscribed removal command IDs: requested=%v completed=%v", requested, completed)
	}
}

func TestUnsubscribeIssueSessionReportsNotFoundWhenNotSubscribed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, _ := newFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue.OTHER-1.>"},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"SUBSCRIBER_NOT_FOUND"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestUnsubscribeIssueSessionReportsNotFoundForAnUnknownSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, _ := newFakeListener(t, map[string][]string{}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/ghost", nil, "alice")
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"SUBSCRIBER_NOT_FOUND"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestUnsubscribeIssueSessionTakesAsSessionsOwnRemovalAndRefusesAnothers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	hiddenKey := createTestIssue(t, bootstrap, "HIDE", "Hidden issue")
	seedExec(t, database, "the second project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	topic := issueSubscriberBase(key) + ".>"
	hiddenTopic := issueSubscriberBase(hiddenKey) + ".>"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"planner": {topic, hiddenTopic}, "watcher": {topic, hiddenTopic}, "reviewer": {topic}, "scribe": {hiddenTopic},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)
	naming := func(session string) map[string]any {
		return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
	}
	removed := func(t *testing.T, session string) bool {
		t.Helper()
		return slices.ContainsFunc(listener.unsubscribeCalls(), func(call unsubscribeCall) bool {
			return call.sessionID == session && slices.Equal(call.topics, []string{topic})
		})
	}
	removedBy := func(t *testing.T, session string) model.Actor {
		t.Helper()
		events := carryEvents(t, handler, key)
		for index := len(events) - 1; index >= 0; index-- {
			if events[index].Type != "subscription.removed" {
				continue
			}
			removal := decodePayload[struct {
				SessionID string      `json:"session_id"`
				By        model.Actor `json:"by"`
			}](t, events[index])
			if removal.SessionID == session {
				return removal.By
			}
		}
		t.Fatalf("no subscription.removed of %s among the issue's events: %+v", session, events)
		return model.Actor{}
	}

	for _, own := range []struct{ version, session, other string }{
		{"v1", "planner", "watcher"},
		{"v2", "watcher", "reviewer"},
	} {
		base := "/api/" + own.version + "/issues/" + key + "/subscribers/"
		refused := agentRequest(t, handler, http.MethodDelete, base+own.other, naming(own.session), "agent-token")
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() ||
			refused.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopePerson) {
			t.Fatalf("%s removing %s's subscription on %s: status=%d challenge=%q body=%s, want 403 OAUTH_SCOPE_REQUIRED naming the person scope",
				own.session, own.other, own.version, refused.Code, refused.Header().Get("WWW-Authenticate"), refused.Body.String())
		}
		if removed(t, own.other) {
			t.Fatalf("the refused removal of %s's subscription on %s reached the listener", own.other, own.version)
		}

		taken := agentRequest(t, handler, http.MethodDelete, base+own.session, naming(own.session), "agent-token")
		if taken.Code != http.StatusNoContent {
			t.Fatalf("%s removing its own subscription on %s: status=%d body=%s, want 204", own.session, own.version, taken.Code, taken.Body.String())
		}
		if !removed(t, own.session) {
			t.Fatalf("%s's removal of its own subscription on %s reached no listener unsubscribe: %#v", own.session, own.version, listener.unsubscribeCalls())
		}
		if by := removedBy(t, own.session); by.Kind != "session" || by.ID != own.session {
			t.Fatalf("%s's removal of its own subscription on %s is recorded as %#v, want the session", own.session, own.version, by)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		for _, removal := range []struct{ named, path string }{{"planner", "planner"}, {"planner", "watcher"}} {
			target := "/api/" + version + "/issues/" + hiddenKey + "/subscribers/" + removal.path
			hidden := agentRequest(t, handler, http.MethodDelete, target, naming(removal.named), "agent-token")
			if code, _ := refusalOf(t, hidden); hidden.Code != http.StatusNotFound || code != apicode.IssueNotFound.Name() {
				t.Fatalf("the shared token naming %s at %s: status=%d body=%s, want 404 ISSUE_NOT_FOUND",
					removal.named, target, hidden.Code, hidden.Body.String())
			}
		}
	}
	hiddenRemovals := func() int {
		return len(slices.DeleteFunc(listener.unsubscribeCalls(), func(call unsubscribeCall) bool {
			return !slices.Contains(call.topics, hiddenTopic)
		}))
	}
	if calls := hiddenRemovals(); calls != 0 {
		t.Fatalf("the refused removals at %s reached the listener %d times, want none", hiddenKey, calls)
	}
	owner := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+hiddenKey+"/subscribers/watcher", nil, "alice")
	if owner.Code != http.StatusNoContent || hiddenRemovals() != 1 {
		t.Fatalf("the private project's owner removing watcher's subscription to %s: status=%d body=%s, want 204 and one removal",
			hiddenKey, owner.Code, owner.Body.String())
	}

	unnamed := agentRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/reviewer", nil, "agent-token")
	if code, _ := refusalOf(t, unnamed); unnamed.Code != http.StatusBadRequest || code != apicode.ActorKind.Name() {
		t.Fatalf("the shared token naming no session: status=%d body=%s, want 400 ACTOR_KIND", unnamed.Code, unnamed.Body.String())
	}
	personToken := personalTokenHolding(t, database, model.ScopePerson)
	person := agentRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/reviewer", nil, personToken)
	if person.Code != http.StatusNoContent || !removed(t, "reviewer") {
		t.Fatalf("a personal token holding the person scope removing reviewer's subscription: status=%d body=%s, want 204",
			person.Code, person.Body.String())
	}
	if by := removedBy(t, "reviewer"); by.Kind != "user" || by.ID != "alice" {
		t.Fatalf("the person's removal of reviewer's subscription is recorded as %#v, want alice", by)
	}

	before := hiddenRemovals()
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + hiddenKey + "/subscribers/planner"
		taken := agentRequest(t, handler, http.MethodDelete, target, map[string]any{}, personToken)
		if code, _ := refusalOf(t, taken); taken.Code != http.StatusNotFound || code != apicode.IssueNotFound.Name() {
			t.Fatalf("a personal token holding the person scope and listing no project at %s: status=%d body=%s, want 404 ISSUE_NOT_FOUND",
				target, taken.Code, taken.Body.String())
		}
	}
	if calls := hiddenRemovals() - before; calls != 0 {
		t.Fatalf("the refused removals of a token listing no project at %s reached the listener %d times, want none", hiddenKey, calls)
	}
}

func TestUnsubscribeOnV2ReadsAnEmptyChunkedBodyOnce(t *testing.T) {
	t.Parallel()
	envoyURL, listener := newFakeListener(t, nil, nil)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: envoyURL})
	fixture := seedProject(t, rig, brokerTestProject, "Chunked removals")
	read := rig.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+fixture.document, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the project document %s: status=%d body=%s", fixture.document, read.Code, read.Body.String())
	}
	document := decodeBody[model.Artifact](t, read)
	issueTopic := issueSubscriberBase(fixture.issue) + ".>"
	documentTopic := documentSubscriberBase(document.Project, document.Slug) + ".>"
	listener.mu.Lock()
	listener.interests[brokerTestSession] = []string{issueTopic, documentTopic}
	listener.mu.Unlock()
	caller := newBrokerCaller(t)
	const token = "a-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	for _, removal := range []struct{ path, topic string }{
		{"/api/v2/issues/" + fixture.issue + "/subscribers/" + brokerTestSession, issueTopic},
		{"/api/v2/artifacts/" + fixture.document + "/subscribers/" + brokerTestSession, documentTopic},
	} {
		request := caller.presenting(t, http.MethodDelete, removal.path, token, nil)
		request.Body = io.NopCloser(strings.NewReader(""))
		request.ContentLength = -1
		request.TransferEncoding = []string{"chunked"}
		request.Header.Set("Content-Type", "application/json")
		if removed := rig.serve(request); removed.Code != http.StatusNoContent {
			t.Fatalf("DELETE %s by its session with an empty chunked body: status=%d body=%s, want 204",
				removal.path, removed.Code, removed.Body.String())
		}
		if !slices.ContainsFunc(listener.unsubscribeCalls(), func(call unsubscribeCall) bool {
			return call.sessionID == brokerTestSession && slices.Equal(call.topics, []string{removal.topic})
		}) {
			t.Fatalf("DELETE %s reached no listener unsubscribe of %s: %#v", removal.path, removal.topic, listener.unsubscribeCalls())
		}
	}
}

func TestUnsubscribeArtifactSessionRejectsIssueLinkedArtifacts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	uploaded := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice")
	artifactID := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	envoyURL, _ := newFakeListener(t, nil, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID+"/subscribers/planner", nil, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_LINKED"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestASubscriptionRemovalCompletionQueuedBehindAnotherAppendsNoSecondRemoval(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "Removed once", "A spec")
	ctx := context.Background()
	own := issueOwner(issue.Key)
	actor := model.Actor{Kind: "user", ID: "alice"}
	const session = "s1"
	topics := []string{"notifications.dispatch.issue." + issue.Key}

	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the request: %v", err)
	}
	request, err := served.appendEvent(ctx, seed, own.event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: session, By: actor, Topics: topics, Pending: true}))
	if err != nil {
		t.Fatalf("append the pending removal request: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the request: %v", err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other completion: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	type completion struct {
		event *model.Event
		err   error
	}
	completed := make(chan completion, 1)
	go func() {
		event, err := served.completeSubscriptionRemoval(ctx, own, session, request.ID, actor)
		completed <- completion{event: event, err: err}
	}()
	if early, answered, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the removal's completion", completed); answered {
		t.Fatalf("the completion answered (%v, %v) while this test held the issue's owner lock", early.event, early.err)
	} else if holdingXid != 0 {
		t.Fatalf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
	}
	if _, err := served.appendEvent(ctx, holder, own.event("subscription.removed", actor,
		subscriptionRemovedPayload{SessionID: session, By: actor, Topics: topics, RequestEventID: request.ID})); err != nil {
		t.Fatalf("append the other completion's removal: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other completion: %v", err)
	}
	if got := testwait.Receive(t, "the completion's answer once the other one committed", completed); got.err != nil {
		t.Fatalf("the completion: %v", got.err)
	}
	var removals int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events where issue_key = $1 and type = 'subscription.removed'
	`, issue.Key).Scan(&removals); err != nil {
		t.Fatalf("count the removals: %v", err)
	}
	if removals != 1 {
		t.Fatalf("the request is answered by %d subscription.removed events, want one: the completion read whether "+
			"it was answered before the issue's owner lock", removals)
	}
}

func TestAnUnsubscribeQueuedBehindAnotherTakesItsPendingRequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, _ := newFakeListener(t, map[string][]string{"planner": {topic}}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)
	ctx := context.Background()

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other unsubscribe: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	}()
	if early, answeredEarly, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the unsubscribe", answered); answeredEarly {
		t.Fatalf("the unsubscribe answered %d %s while this test held the issue's owner lock", early.Code, early.Body.String())
	} else if holdingXid != 0 {
		t.Fatalf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := events.NewBroker().Append(ctx, holder, issueOwner(key).event("subscription.remove_requested", actor,
		subscriptionRemovedPayload{SessionID: "planner", By: actor, Topics: []string{topic}, Pending: true})); err != nil {
		t.Fatalf("append the other unsubscribe's request: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other unsubscribe: %v", err)
	}
	if response := awaitResponse(t, answered); response.Code != http.StatusNoContent {
		t.Fatalf("the unsubscribe once the lock was released: status=%d body=%s", response.Code, response.Body.String())
	}
	var requests int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events where issue_key = $1 and type = 'subscription.remove_requested'
	`, key).Scan(&requests); err != nil {
		t.Fatalf("count the removal requests: %v", err)
	}
	if requests != 1 {
		t.Fatalf("the issue holds %d subscription.remove_requested events, want the one pending request: the "+
			"unsubscribe read what was pending before the issue's owner lock", requests)
	}
}

type unsubscribeRequestRow struct {
	EventID     string    `json:"event_id"`
	Topics      []string  `json:"topics"`
	RequestedAt time.Time `json:"requested_at"`
}

type unsubscribeRequestPage struct {
	Items  []unsubscribeRequestRow `json:"items"`
	Total  int                     `json:"total"`
	Limit  int                     `json:"limit"`
	Offset int                     `json:"offset"`
}

func seedUnsubscribeEvent(t *testing.T, database *store.Store, own owner, eventType string, actor model.Actor, payload map[string]any, createdAt time.Time) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed event: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written, err := events.NewBroker().Append(ctx, tx, own.event(eventType, actor, payload))
	if err != nil {
		t.Fatalf("append %s: %v", eventType, err)
	}
	if !createdAt.IsZero() {
		if _, err := tx.Exec(ctx, `update events set created_at = $2 where id = $1`, written.ID, createdAt.UTC()); err != nil {
			t.Fatalf("set created_at on event %d: %v", written.ID, err)
		}
		written.CreatedAt = createdAt.UTC()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", eventType, err)
	}
	return written
}

func TestUnsubscribeRequestsListsOpenFormsOldestFirstAndExcludesClosed(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Open unsubscribe requests")
	caller := newBrokerCaller(t)
	const token = "unsub-list-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issueTopic := "notifications.dispatch.issue." + fixture.issue + ".>"
	docTopic := "notifications.dispatch.document.BRK.notes.>"

	kind3Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": true,
	}, base.Add(1*time.Minute))
	kind2WithRequestID := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "request_event_id": kind3Closed.ID,
	}, base.Add(4*time.Minute))

	kind1Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic},
	}, base.Add(2*time.Minute))
	kind1PendingFalse := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": false,
	}, base.Add(3*time.Minute))
	kind1Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(5*time.Minute))
	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueTopic},
		"request_event_id": kind1Closed.ID, "reported": true,
	}, base.Add(6*time.Minute))
	kind1PlainNamed := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(7*time.Minute))
	plainNamingKind1 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
		"request_event_id": kind1PlainNamed.ID,
	}, base.Add(8*time.Minute))

	kind2Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(9*time.Minute))
	kind2Closed := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(10*time.Minute))
	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueTopic},
		"request_event_id": kind2Closed.ID, "reported": true,
	}, base.Add(11*time.Minute))
	kind2PlainNamed := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base.Add(12*time.Minute))
	plainNamingKind2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
		"request_event_id": kind2PlainNamed.ID,
	}, base.Add(13*time.Minute))

	kind3Open := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic}, "pending": true,
	}, base.Add(14*time.Minute))

	_ = seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": "ses_other", "by": user, "topics": []string{issueTopic},
	}, base.Add(15*time.Minute))

	response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests: status=%d body=%s", response.Code, response.Body.String())
	}
	got := decodeBody[unsubscribeRequestPage](t, response)
	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", kind1Open.ID),
		fmt.Sprintf("dispatch-%d", kind1PendingFalse.ID),
		fmt.Sprintf("dispatch-%d", kind2WithRequestID.ID),
		fmt.Sprintf("dispatch-%d", kind1PlainNamed.ID),
		fmt.Sprintf("dispatch-%d", plainNamingKind1.ID),
		fmt.Sprintf("dispatch-%d", kind2Open.ID),
		fmt.Sprintf("dispatch-%d", kind2PlainNamed.ID),
		fmt.Sprintf("dispatch-%d", plainNamingKind2.ID),
		fmt.Sprintf("dispatch-%d", kind3Open.ID),
	}
	if got.Total != len(wantIDs) || len(got.Items) != len(wantIDs) || got.Limit != 50 || got.Offset != 0 {
		t.Fatalf("page = %+v, want %d open requests (%v)", got, len(wantIDs), wantIDs)
	}
	for i, wantID := range wantIDs {
		if got.Items[i].EventID != wantID {
			t.Fatalf("item %d event_id = %q, want %q (all=%+v)", i, got.Items[i].EventID, wantID, got.Items)
		}
	}
	if !got.Items[0].RequestedAt.Equal(kind1Open.CreatedAt) || !reflect.DeepEqual(got.Items[0].Topics, []string{docTopic}) {
		t.Fatalf("first item = %+v, want requested_at %v and document topics", got.Items[0], kind1Open.CreatedAt)
	}

	paged := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests?limit=1&offset=1", token, nil))
	if paged.Code != http.StatusOK {
		t.Fatalf("paged GET unsubscribe-requests: status=%d body=%s", paged.Code, paged.Body.String())
	}
	gotPaged := decodeBody[unsubscribeRequestPage](t, paged)
	if gotPaged.Total != len(wantIDs) || gotPaged.Limit != 1 || gotPaged.Offset != 1 || len(gotPaged.Items) != 1 || gotPaged.Items[0].EventID != wantIDs[1] {
		t.Fatalf("paged = %+v, want total=%d limit=1 offset=1 item=%q", gotPaged, len(wantIDs), wantIDs[1])
	}

	shared := agentRequest(t, rig.handler, http.MethodGet,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", nil, "agent-token")
	if shared.Code != http.StatusOK {
		t.Fatalf("shared token reading path session: status=%d body=%s", shared.Code, shared.Body.String())
	}
	if sharedPage := decodeBody[unsubscribeRequestPage](t, shared); sharedPage.Total != len(wantIDs) {
		t.Fatalf("shared token page = %+v, want %d items", sharedPage, len(wantIDs))
	}

	reportKind1 := rig.serve(caller.presenting(t, http.MethodPut,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", kind1Open.ID)+"/report",
		token, nil))
	if reportKind1.Code != http.StatusNoContent {
		t.Fatalf("report kind 1 request: status=%d body=%s, want 204", reportKind1.Code, reportKind1.Body.String())
	}
	afterKind1 := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if afterKind1.Code != http.StatusOK {
		t.Fatalf("GET after reporting kind 1: status=%d body=%s", afterKind1.Code, afterKind1.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, afterKind1); page.Total != len(wantIDs)-1 {
		t.Fatalf("after reporting kind 1 = %+v, want %d open requests", page, len(wantIDs)-1)
	}
}

func TestUnsubscribeRequestEventIDMatchesOutboxMessageID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Outbox event id parity")
	caller := newBrokerCaller(t)
	const token = "unsub-outbox-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	user := model.Actor{Kind: "user", ID: "alice"}
	topic := issueSubscriberBase(fixture.issue) + ".>"
	written := seedUnsubscribeEvent(t, rig.database, issueOwner(fixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{topic},
	}, time.Time{})

	publisher := &recordingOutboxPublisher{}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: rig.database, Publisher: publisher, Broker: rig.deps.Events,
			Listen: rig.database.Pool.Listener,
		}).Run(ctx)
	}()
	testwait.Until(t, "the outbox to publish the subscription.removed event", func() (int, bool) {
		var unpublished int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select count(*) from events where id = $1 and published_at is null
		`, written.ID).Scan(&unpublished); err != nil {
			t.Fatalf("check published_at: %v", err)
		}
		return unpublished, unpublished == 0
	})
	cancel()
	<-stopped

	var outboxEventID string
	publisher.mu.Lock()
	for _, item := range publisher.items {
		if item.SourceEventID == fmt.Sprint(written.ID) {
			outboxEventID = item.EventID
			break
		}
	}
	publisher.mu.Unlock()
	if outboxEventID == "" {
		t.Fatalf("outbox published no envelope for event %d (items=%+v)", written.ID, publisher.items)
	}

	response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests: status=%d body=%s", response.Code, response.Body.String())
	}
	got := decodeBody[unsubscribeRequestPage](t, response)
	if len(got.Items) != 1 || got.Items[0].EventID != outboxEventID {
		t.Fatalf("unsubscribe-requests = %+v, want one item with event_id %q", got.Items, outboxEventID)
	}
}

func TestReportUnsubscribeRequestIsIdempotentAndSingleEventUnderConcurrency(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Report idempotency")
	caller := newBrokerCaller(t)
	const token = "unsub-report-session-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	topics := []string{issueSubscriberBase(fixture.issue) + ".>"}
	req := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": topics,
	}, time.Time{})
	eventID := fmt.Sprintf("dispatch-%d", req.ID)
	reportPath := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + eventID + "/report"

	feed, stopFeed := rig.deps.Events.Subscribe()
	defer stopFeed()

	first := rig.serve(caller.presenting(t, http.MethodPut, reportPath, token, nil))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first report: status=%d body=%s, want 204", first.Code, first.Body.String())
	}

	live := testwait.Receive(t, "the report event on the browser feed", feed)
	if live.Type != "subscription.removed" || live.IssueKey == nil || *live.IssueKey != fixture.issue {
		t.Fatalf("feed event = %+v, want subscription.removed on %s", live, fixture.issue)
	}

	countReports := func(requestID int64) int {
		t.Helper()
		var n int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select count(*) from events
			where issue_key = $1
			  and type = 'subscription.removed'
			  and payload -> 'reported' = 'true'::jsonb
			  and (payload ->> 'request_event_id')::bigint = $2
		`, fixture.issue, requestID).Scan(&n); err != nil {
			t.Fatalf("count reports: %v", err)
		}
		return n
	}
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after first PUT = %d, want 1", n)
	}

	var rawPayload []byte
	var publishedAt *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select payload, published_at from events
		where issue_key = $1
		  and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and (payload ->> 'request_event_id')::bigint = $2
	`, fixture.issue, req.ID).Scan(&rawPayload, &publishedAt); err != nil {
		t.Fatalf("read stored report: %v", err)
	}
	var stored struct {
		SessionID      string      `json:"session_id"`
		By             model.Actor `json:"by"`
		Topics         []string    `json:"topics"`
		RequestEventID int64       `json:"request_event_id"`
		Reported       bool        `json:"reported"`
	}
	if err := json.Unmarshal(rawPayload, &stored); err != nil {
		t.Fatalf("decode stored report: %v", err)
	}
	if !stored.Reported || stored.SessionID != brokerTestSession || stored.By.Kind != "session" || stored.By.ID != brokerTestSession ||
		stored.RequestEventID != req.ID || !reflect.DeepEqual(stored.Topics, topics) || publishedAt == nil {
		t.Fatalf("stored report = %+v published_at=%v, want reported=true for %s topics=%v request_event_id=%d published",
			stored, publishedAt, brokerTestSession, topics, req.ID)
	}

	repeat := rig.serve(caller.presenting(t, http.MethodPut, reportPath, token, nil))
	if repeat.Code != http.StatusNoContent {
		t.Fatalf("repeat report: status=%d body=%s, want 204", repeat.Code, repeat.Body.String())
	}
	if n := countReports(req.ID); n != 1 {
		t.Fatalf("report count after repeat PUT = %d, want 1", n)
	}

	req2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": topics,
	}, time.Time{})
	reportPath2 := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + fmt.Sprintf("dispatch-%d", req2.ID) + "/report"

	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin owner lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.IssueOwner(fixture.issue)); err != nil {
		t.Fatalf("lock issue owner: %v", err)
	}

	bodyBytes, err := json.Marshal(map[string]any{"actor": map[string]any{"kind": "session", "id": brokerTestSession}})
	if err != nil {
		t.Fatalf("marshal report body: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		req := httptest.NewRequest(http.MethodPut, reportPath2, strings.NewReader(string(bodyBytes)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer agent-token")
		go func(r *http.Request) {
			responses <- rig.serve(r)
		}(req)
	}
	storetest.WaitForLockWaiters(t, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release owner lock: %v", err)
	}
	for i := range 2 {
		resp := testwait.Receive(t, fmt.Sprintf("concurrent report %d", i+1), responses)
		if resp.Code != http.StatusNoContent {
			t.Fatalf("concurrent report %d: status=%d body=%s, want 204", i+1, resp.Code, resp.Body.String())
		}
	}
	if n := countReports(req2.ID); n != 1 {
		t.Fatalf("report count after two concurrent PUTs = %d, want 1", n)
	}
}

func TestReportUnsubscribeRequestEndsOnlyTheNamedRequest(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Two open requests")
	caller := newBrokerCaller(t)
	const token = "unsub-two-requests-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	docOwn := documentOwner(fixture.document)
	user := model.Actor{Kind: "user", ID: "alice"}
	issueTopic := issueSubscriberBase(fixture.issue) + ".>"
	docTopic := "notifications.dispatch.document.BRK.doc.>"
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	first := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic},
	}, base)
	second := seedUnsubscribeEvent(t, rig.database, own, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueTopic}, "pending": true,
	}, base.Add(time.Minute))
	third := seedUnsubscribeEvent(t, rig.database, docOwn, "subscription.remove_requested", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{docTopic},
	}, base.Add(2*time.Minute))

	reportOne := func(id int64) {
		t.Helper()
		resp := rig.serve(caller.presenting(t, http.MethodPut,
			"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+fmt.Sprintf("dispatch-%d", id)+"/report",
			token, nil))
		if resp.Code != http.StatusNoContent {
			t.Fatalf("report %d: status=%d body=%s, want 204", id, resp.Code, resp.Body.String())
		}
	}
	listIDs := func() []string {
		t.Helper()
		list := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
		if list.Code != http.StatusOK {
			t.Fatalf("list: status=%d body=%s", list.Code, list.Body.String())
		}
		got := decodeBody[unsubscribeRequestPage](t, list)
		ids := make([]string, len(got.Items))
		for i, item := range got.Items {
			ids[i] = item.EventID
		}
		return ids
	}

	reportOne(first.ID)
	if got, want := listIDs(), []string{fmt.Sprintf("dispatch-%d", second.ID), fmt.Sprintf("dispatch-%d", third.ID)}; !slices.Equal(got, want) {
		t.Fatalf("after reporting kind 2 = %v, want %v", got, want)
	}
	reportOne(second.ID)
	if got, want := listIDs(), []string{fmt.Sprintf("dispatch-%d", third.ID)}; !slices.Equal(got, want) {
		t.Fatalf("after reporting kind 3 = %v, want %v", got, want)
	}
	reportOne(third.ID)
	if got := listIDs(); len(got) != 0 {
		t.Fatalf("after reporting document kind 1 = %v, want empty", got)
	}
	var docReports int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where artifact_id = $1 and type = 'subscription.removed'
		  and payload -> 'reported' = 'true'::jsonb
		  and payload ->> 'request_event_id' = $2
	`, fixture.document, fmt.Sprint(third.ID)).Scan(&docReports); err != nil {
		t.Fatalf("count document reports: %v", err)
	}
	if docReports != 1 {
		t.Fatalf("document report count = %d, want 1", docReports)
	}
}

func TestReportUnsubscribeRequestReturnsNotFoundForInvalidOrOtherEventID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Not found report cases")
	caller := newBrokerCaller(t)
	const token = "unsub-notfound-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	otherReq := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": "ses_someone_else", "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	ownReq := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	ownReport := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", session, map[string]any{
		"session_id": brokerTestSession, "by": session, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
		"request_event_id": ownReq.ID, "reported": true,
	}, time.Time{})
	var issueCreatedID int64
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select id from events where issue_key = $1 and type = 'issue.created' limit 1
	`, fixture.issue).Scan(&issueCreatedID); err != nil {
		t.Fatalf("find issue.created event: %v", err)
	}

	for _, tc := range []struct {
		name    string
		eventID string
	}{
		{name: "unknown id", eventID: "dispatch-999999999"},
		{name: "malformed bare number", eventID: "7"},
		{name: "malformed non-prefixed", eventID: fmt.Sprintf("%d", ownReq.ID)},
		{name: "malformed text", eventID: "not-an-event-id"},
		{name: "malformed zero", eventID: "dispatch-0"},
		{name: "malformed leading zeros", eventID: "dispatch-007"},
		{name: "malformed plus sign", eventID: "dispatch-+7"},
		{name: "another event type", eventID: fmt.Sprintf("dispatch-%d", issueCreatedID)},
		{name: "a report event itself", eventID: fmt.Sprintf("dispatch-%d", ownReport.ID)},
		{name: "another session's request", eventID: fmt.Sprintf("dispatch-%d", otherReq.ID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests/" + tc.eventID + "/report"
			resp := rig.serve(caller.presenting(t, http.MethodPut, path, token, nil))
			code, _ := refusalOf(t, resp)
			if resp.Code != http.StatusNotFound || code != "UNSUBSCRIBE_REQUEST_NOT_FOUND" {
				t.Fatalf("PUT %s: status=%d code=%q body=%s, want 404 UNSUBSCRIBE_REQUEST_NOT_FOUND",
					path, resp.Code, code, resp.Body.String())
			}
		})
	}
}

func TestUnsubscribeRequestsAndReportRefuseAnotherSessionAndCookie(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Auth refusals")
	ownerCaller := newBrokerCaller(t)
	const ownerToken = "unsub-owner-token"
	rig.broker.Says(ownerToken, liveNamedToken(ownerCaller.jkt))

	otherCaller := newBrokerCaller(t)
	const otherToken = "unsub-other-token"
	otherAnswer := liveNamedToken(otherCaller.jkt)
	otherAnswer.Session = "ses_intruder"
	rig.broker.Says(otherToken, otherAnswer)

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	req := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, time.Time{})
	listPath := "/api/v2/agents/" + brokerTestSession + "/unsubscribe-requests"
	reportPath := listPath + "/" + fmt.Sprintf("dispatch-%d", req.ID) + "/report"

	for _, tc := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{
			name: "GET by another proven session",
			send: func() *httptest.ResponseRecorder {
				return rig.serve(otherCaller.presenting(t, http.MethodGet, listPath, otherToken, nil))
			},
		},
		{
			name: "GET by shared token naming another session",
			send: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, listPath+"?session=ses_intruder", nil, "agent-token")
			},
		},
		{
			name: "GET by person cookie",
			send: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, listPath, nil, "alice")
			},
		},
		{
			name: "PUT by another proven session",
			send: func() *httptest.ResponseRecorder {
				return rig.serve(otherCaller.presenting(t, http.MethodPut, reportPath, otherToken, nil))
			},
		},
		{
			name: "PUT by shared token naming another session",
			send: func() *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodPut, reportPath,
					map[string]any{"actor": map[string]any{"kind": "session", "id": "ses_intruder"}}, "agent-token")
			},
		},
		{
			name: "PUT by person cookie",
			send: func() *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPut, reportPath, nil, "alice")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := tc.send()
			if code, _ := refusalOf(t, resp); resp.Code != http.StatusForbidden || code != apicode.SessionScope.Name() {
				t.Fatalf("%s: status=%d code=%q body=%s, want 403 %s", tc.name, resp.Code, code, resp.Body.String(), apicode.SessionScope.Name())
			}
		})
	}

	stillOpen := rig.serve(ownerCaller.presenting(t, http.MethodGet, listPath, ownerToken, nil))
	if stillOpen.Code != http.StatusOK {
		t.Fatalf("owner GET after refusals: status=%d body=%s", stillOpen.Code, stillOpen.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, stillOpen); page.Total != 1 || page.Items[0].EventID != fmt.Sprintf("dispatch-%d", req.ID) {
		t.Fatalf("request did not stay open after refusals: %+v", page)
	}
}

func TestSubscribersListMarksOnlySessionsWithOpenUnsubscribeRequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Subscriber marks")
	document := createProjectDocument(t, bootstrap, "TEST", "Notes", "# Notes\n")

	issueTopic := issueSubscriberBase(key) + ".>"
	docTopic := documentSubscriberBase(document.Project, document.Slug) + ".>"
	envoyURL, _ := newFakeListener(t, map[string][]string{
		"open-session":     {issueTopic, docTopic},
		"reported-session": {issueTopic, docTopic},
		"plain-session":    {issueTopic, docTopic},
	}, []map[string]any{
		{"session_id": "open-session", "title": "Open", "last_seen": 300},
		{"session_id": "reported-session", "title": "Reported", "last_seen": 200},
		{"session_id": "plain-session", "title": "Plain", "last_seen": 100},
	})
	handler := newSubscribersHandler(t, database, envoyURL)

	user := model.Actor{Kind: "user", ID: "alice"}
	for _, item := range []struct {
		own   owner
		topic string
	}{
		{issueOwner(key), issueTopic},
		{documentOwner(document.ID), docTopic},
	} {
		_ = seedUnsubscribeEvent(t, database, item.own, "subscription.removed", user, map[string]any{
			"session_id": "open-session", "by": user, "topics": []string{item.topic},
		}, time.Time{})
		reportedReq := seedUnsubscribeEvent(t, database, item.own, "subscription.removed", user, map[string]any{
			"session_id": "reported-session", "by": user, "topics": []string{item.topic},
		}, time.Time{})
		repActor := model.Actor{Kind: "session", ID: "reported-session"}
		_ = seedUnsubscribeEvent(t, database, item.own, "subscription.removed", repActor, map[string]any{
			"session_id": "reported-session", "by": repActor, "topics": []string{item.topic},
			"request_event_id": reportedReq.ID, "reported": true,
		}, time.Time{})
	}

	checkRows := func(t *testing.T, what string, rows []map[string]any) {
		t.Helper()
		bySession := map[string]map[string]any{}
		for _, row := range rows {
			bySession[row["session_id"].(string)] = row
		}
		if len(bySession) != 3 {
			t.Fatalf("%s: got %d subscribers, want 3: %+v", what, len(bySession), rows)
		}
		if got, ok := bySession["open-session"]["unsubscribe_requested"]; !ok || got != true {
			t.Errorf("%s: open-session unsubscribe_requested = %v (present=%t), want true", what, got, ok)
		}
		for _, sessionID := range []string{"reported-session", "plain-session"} {
			if got, ok := bySession[sessionID]["unsubscribe_requested"]; ok {
				t.Errorf("%s: %s unexpectedly carries unsubscribe_requested=%v", what, sessionID, got)
			}
		}
	}

	for _, target := range []struct {
		what, path string
		v2         bool
	}{
		{"v1 issue subscribers", "/api/v1/issues/" + key + "/subscribers", false},
		{"v2 issue subscribers", "/api/v2/issues/" + key + "/subscribers", true},
		{"v1 document subscribers", "/api/v1/artifacts/" + document.ID + "/subscribers", false},
		{"v2 document subscribers", "/api/v2/artifacts/" + document.ID + "/subscribers", true},
	} {
		t.Run(target.what, func(t *testing.T) {
			resp := dispatchRequest(t, handler, http.MethodGet, target.path, nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target.what, resp.Code, resp.Body.String())
			}
			if target.v2 {
				page := decodeBody[struct {
					Items []map[string]any `json:"items"`
				}](t, resp)
				checkRows(t, target.what, page.Items)
			} else {
				checkRows(t, target.what, decodeBody[[]map[string]any](t, resp))
			}
		})
	}
}

func TestUnsubscribeRequestsAndReportIgnoreProjectScopeAndPrivateVisibility(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	ownFixture := seedProject(t, rig, brokerTestProject, "Named project")
	otherFixture := seedProject(t, rig, "OTHR", "Other public project")
	privateFixture := seedProject(t, rig, "PRIV", "Private project")
	seedExec(t, rig.database, "make PRIV private and owned by bob", `
		update projects set owner = 'bob', visibility = 'private' where key = 'PRIV'
	`)

	caller := newBrokerCaller(t)
	const token = "unsub-project-scoped-token"
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{brokerTestProject}
	rig.broker.Says(token, answer)

	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	reqOwn := seedUnsubscribeEvent(t, rig.database, issueOwner(ownFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(ownFixture.issue) + ".>"},
	}, base)
	reqOther := seedUnsubscribeEvent(t, rig.database, issueOwner(otherFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(otherFixture.issue) + ".>"},
	}, base.Add(time.Minute))
	reqPrivate := seedUnsubscribeEvent(t, rig.database, issueOwner(privateFixture.issue), "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(privateFixture.issue) + ".>"},
	}, base.Add(2*time.Minute))

	list := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET unsubscribe-requests with project-named token: status=%d body=%s", list.Code, list.Body.String())
	}
	got := decodeBody[unsubscribeRequestPage](t, list)
	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", reqOwn.ID),
		fmt.Sprintf("dispatch-%d", reqOther.ID),
		fmt.Sprintf("dispatch-%d", reqPrivate.ID),
	}
	if got.Total != 3 || len(got.Items) != 3 {
		t.Fatalf("page = %+v, want all 3 requests across named, other, and private projects", got)
	}
	for i, wantID := range wantIDs {
		if got.Items[i].EventID != wantID {
			t.Fatalf("item %d = %q, want %q", i, got.Items[i].EventID, wantID)
		}
	}

	reportPrivate := rig.serve(caller.presenting(t, http.MethodPut,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests/"+wantIDs[2]+"/report", token, nil))
	if reportPrivate.Code != http.StatusNoContent {
		t.Fatalf("PUT report on private-project request: status=%d body=%s, want 204", reportPrivate.Code, reportPrivate.Body.String())
	}

	after := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests", token, nil))
	if after.Code != http.StatusOK {
		t.Fatalf("GET after reporting private request: status=%d body=%s", after.Code, after.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, after); page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("after reporting private request = %+v, want 2 remaining", page)
	}
}

func TestUnsubscribeRequestsPagesByOffsetWithLimitOneOldestFirst(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	fixture := seedProject(t, rig, brokerTestProject, "Offset pagination")
	caller := newBrokerCaller(t)
	const token = "unsub-paging-token"
	rig.broker.Says(token, liveNamedToken(caller.jkt))

	own := issueOwner(fixture.issue)
	user := model.Actor{Kind: "user", ID: "alice"}
	base := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	r1 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base)
	r2 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base.Add(time.Minute))
	r3 := seedUnsubscribeEvent(t, rig.database, own, "subscription.removed", user, map[string]any{
		"session_id": brokerTestSession, "by": user, "topics": []string{issueSubscriberBase(fixture.issue) + ".>"},
	}, base.Add(time.Minute))

	wantIDs := []string{
		fmt.Sprintf("dispatch-%d", r1.ID),
		fmt.Sprintf("dispatch-%d", r2.ID),
		fmt.Sprintf("dispatch-%d", r3.ID),
	}
	var seen []string
	for offset := 0; offset < len(wantIDs); offset++ {
		path := fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests?limit=1&offset=%d", brokerTestSession, offset)
		resp := rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, resp.Code, resp.Body.String())
		}
		page := decodeBody[unsubscribeRequestPage](t, resp)
		if page.Total != 3 || page.Limit != 1 || page.Offset != offset || len(page.Items) != 1 {
			t.Fatalf("offset %d page = %+v, want total=3 limit=1 offset=%d len(items)=1", offset, page, offset)
		}
		seen = append(seen, page.Items[0].EventID)
	}
	if !slices.Equal(seen, wantIDs) {
		t.Fatalf("paged ids = %v, want %v (oldest first, then by id)", seen, wantIDs)
	}
	past := rig.serve(caller.presenting(t, http.MethodGet,
		"/api/v2/agents/"+brokerTestSession+"/unsubscribe-requests?limit=1&offset=3", token, nil))
	if past.Code != http.StatusOK {
		t.Fatalf("past-end GET: status=%d body=%s", past.Code, past.Body.String())
	}
	if page := decodeBody[unsubscribeRequestPage](t, past); page.Total != 3 || len(page.Items) != 0 {
		t.Fatalf("past-end page = %+v, want total=3 and empty items", page)
	}
}
