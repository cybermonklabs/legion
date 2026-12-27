package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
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
	stopped         map[string]listenerwire.StoppedSessionInfo
	handedOver      map[string]bool
	calls           []unsubscribeCall
	attempts        int
	interestReads   int
	registryReads   []string
	failUnsubscribe bool
	filterInterests bool
	refuseList      func(w http.ResponseWriter, path string) bool
	refuseInterest  func(w http.ResponseWriter)
	refuseRegistry  bool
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
		state.attempts++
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
		state.interestReads++
		if state.refuseInterest != nil {
			state.refuseInterest(w)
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
	mux.HandleFunc("/v1/registry/", func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		state.mu.Lock()
		defer state.mu.Unlock()
		state.registryReads = append(state.registryReads, sessionID)
		if state.refuseRegistry {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		stopped, known := state.stopped[sessionID]
		if !known || !strings.Contains(r.URL.Query().Get("include"), envoy.StateStopped) {
			WriteJSON(w, http.StatusNotFound, listenerwire.NoLiveSessionRefusal{
				Error: "no live session " + sessionID, State: "gone", Handoff: state.handedOver[sessionID],
			})
			return
		}
		WriteJSON(w, http.StatusOK, stopped)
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
							if removed.Code != http.StatusAccepted {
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
	rows, _, ok := s.subscribersOf(response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issueSubscriberBase("TEST-1"))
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

type unsubscribePlace struct {
	name, path             string
	own                    owner
	topic, second, broader string
}

type unsubscribeRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	listener *fakeListener
	places   []unsubscribePlace
}

func newUnsubscribeRig(t *testing.T, options testServerOptions) unsubscribeRig {
	t.Helper()
	var rig unsubscribeRig
	options.envoyURL, rig.listener = newFakeListener(t, nil, nil)
	rig.handler, rig.database, rig.deps = newTestServer(t, options)
	key := createTestIssue(t, rig.handler, "TEST", "Issue")
	rig.places = unsubscribePlaces(key, createProjectDocument(t, rig.handler, "TEST", "Design notes", "# Design notes\n"))
	return rig
}

func unsubscribePlaces(key string, document model.Artifact) []unsubscribePlace {
	documentBase := documentSubscriberBase(document.Project, document.Slug)
	var places []unsubscribePlace
	for _, version := range []string{"v1", "v2"} {
		places = append(places, unsubscribePlace{
			name: version + " issue", path: "/api/" + version + "/issues/" + key + "/subscribers", own: issueOwner(key),
			topic: issueSubscriberBase(key) + ".>", second: "notifications.dispatch.issue." + document.Project + "." + key + ".>",
			broader: "notifications.dispatch.issue." + document.Project + ".>",
		}, unsubscribePlace{
			name: version + " document", path: "/api/" + version + "/artifacts/" + document.ID + "/subscribers",
			own: documentOwner(document.ID), topic: documentBase + ".>", second: documentBase,
			broader: "notifications.dispatch.document." + document.Project + ".>",
		})
	}
	return places
}

func (rig unsubscribeRig) follow(session string, topics ...string) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.interests[session] = topics
}

func (rig unsubscribeRig) follows(session string) []string {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	return slices.Clone(rig.listener.interests[session])
}

func (rig unsubscribeRig) register(session, title string, lastSeen int64) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.sessions = append(rig.listener.sessions, map[string]any{
		"session_id": session, "title": title, "state": envoy.StateLive, "last_seen": lastSeen,
	})
}

func (rig unsubscribeRig) attempts() int {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	return rig.listener.attempts
}

func (rig unsubscribeRig) asked() int {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	return rig.listener.attempts + rig.listener.interestReads
}

func (rig unsubscribeRig) press(t *testing.T, place unsubscribePlace, session string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, http.MethodDelete, place.path+"/"+session, nil, "alice")
}

func (rig unsubscribeRig) rows(t *testing.T, place unsubscribePlace) []subscriber {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, place.path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the subscribers of the %s: status=%d body=%s", place.name, response.Code, response.Body.String())
	}
	if strings.HasPrefix(place.path, "/api/v2/") {
		return decodeBody[page[subscriber]](t, response).Items
	}
	return decodeBody[[]subscriber](t, response)
}

func (rig unsubscribeRig) rowsOf(t *testing.T, place unsubscribePlace, session string) []subscriber {
	t.Helper()
	return slices.DeleteFunc(rig.rows(t, place), func(row subscriber) bool { return row.SessionID != session })
}

type subscriptionEvent struct {
	ID      int64
	Type    string
	Payload map[string]any
}

func (rig unsubscribeRig) stored(t *testing.T, place unsubscribePlace, session string) []subscriptionEvent {
	t.Helper()
	column, value, err := subscriptionOwnerColumn(place.own)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := rig.database.Pool.Query(context.Background(), `
		select id, type, payload from events
		where `+column+` = $1 and payload ->> 'session_id' = $2 and type like 'subscription.%'
		order by id
	`, value, session)
	if err != nil {
		t.Fatalf("read the subscription events of %s: %v", session, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[subscriptionEvent])
	if err != nil {
		t.Fatalf("read the subscription events of %s: %v", session, err)
	}
	return stored
}

func (rig unsubscribeRig) requireRequests(t *testing.T, place unsubscribePlace, session string, topics ...[]string) []subscriptionEvent {
	t.Helper()
	stored := rig.stored(t, place, session)
	if len(stored) != len(topics) {
		t.Fatalf("%s: %s has %d subscription events, want %d: %+v", place.name, session, len(stored), len(topics), stored)
	}
	for index, event := range stored {
		encoded, err := json.Marshal(map[string]any{
			"session_id": session, "by": model.Actor{Kind: "user", ID: "alice", Proven: true}, "topics": topics[index],
		})
		if err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		if err := json.Unmarshal(encoded, &want); err != nil {
			t.Fatal(err)
		}
		if event.Type != "subscription.remove_requested" || !reflect.DeepEqual(event.Payload, want) {
			t.Fatalf("%s: event %d of %s is %s %v, want subscription.remove_requested %v",
				place.name, index, session, event.Type, event.Payload, want)
		}
	}
	return stored
}

func requestNamedBy(t *testing.T, what string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if response.Code != http.StatusAccepted {
		t.Fatalf("%s: status=%d body=%s, want 202", what, response.Code, response.Body.String())
	}
	body := response.Body.String()
	answer := decodeBody[map[string]struct {
		EventIDs []int64 `json:"event_ids"`
	}](t, response)
	named := answer["write_recipients"].EventIDs
	if len(answer) != 1 || len(named) != 1 {
		t.Fatalf("%s: body=%s, want write_recipients alone, with the id of one event", what, body)
	}
	return named[0]
}

func (rig unsubscribeRig) requireUnsubscribeTaken(t *testing.T, what string, place unsubscribePlace, session string, response *httptest.ResponseRecorder) {
	t.Helper()
	named := requestNamedBy(t, what, response)
	stored := rig.stored(t, place, session)
	if len(stored) == 0 || stored[len(stored)-1].ID != named {
		t.Fatalf("%s: the answer names event %d, want the newest request of %s on the %s: %+v", what, named, session, place.name, stored)
	}
}

func TestAnUnsubscribeStoresOneRequestAndTheListKeepsTheSessionMarked(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	feed, stopFeed := rig.deps.Events.Subscribe()
	defer stopFeed()
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_pressed_%d", index)
			rig.register(session, "planner", 200)
			rig.follow(session, place.topic, "notifications.agent."+session)

			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))

			request := rig.requireRequests(t, place, session, []string{place.topic})[0]
			calls := rig.listener.unsubscribeCalls()
			if len(calls) != index+1 || calls[index].sessionID != session || !slices.Equal(calls[index].topics, []string{place.topic}) {
				t.Fatalf("listener unsubscribe calls = %#v, want one more, of %s from %s", calls, session, place.topic)
			}
			if left := rig.follows(session); !slices.Equal(left, []string{"notifications.agent." + session}) {
				t.Fatalf("the listener's record holds %v, want only the session's own subject", left)
			}
			want := []subscriber{{
				SessionID: session, Title: "planner", Live: true, State: envoy.StateLive, LastSeen: 200,
				Topics: []string{place.topic}, Removable: true, UnsubscribeRequested: true,
			}}
			if rows := rig.rowsOf(t, place, session); !reflect.DeepEqual(rows, want) {
				t.Fatalf("rows of %s = %+v, want %+v", session, rows, want)
			}
			for {
				live := testwait.Receive(t, "the request on the browser feed", feed)
				if live.ID == request.ID {
					break
				}
			}
		})
	}
}

func TestAnUnsubscribeStandsWhereTheListenerRefusesTheChange(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	rig := newUnsubscribeRig(t, testServerOptions{logger: slog.New(slog.NewTextHandler(logs, nil))})
	rig.listener.failUnsubscribe = true
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_refused_%d", index)
			rig.follow(session, place.topic)

			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))

			rig.requireRequests(t, place, session, []string{place.topic})
			if attempts := rig.attempts(); attempts != index+1 {
				t.Fatalf("the listener was asked %d times, want %d", attempts, index+1)
			}
			if rows := rig.rowsOf(t, place, session); len(rows) != 1 || !rows[0].UnsubscribeRequested || !rows[0].Removable {
				t.Fatalf("rows of %s = %+v, want one, marked and removable", session, rows)
			}
			if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
				return strings.Contains(line, "level=WARN") && strings.Contains(line, session)
			}) {
				t.Fatalf("no warning names %s:\n%s", session, logs.String())
			}
		})
	}
}

func TestAnUnsubscribeThatDispatchCannotRecordChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	seedExec(t, rig.database, "a commit that refuses each unsubscribe request", `
		create function refuse_unsubscribe_request() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses the commit'; end $$;
		create constraint trigger refuse_unsubscribe_request after insert on events
			deferrable initially deferred for each row
			when (new.type = 'subscription.remove_requested')
			execute function refuse_unsubscribe_request()`)
	session := func(index int) string { return fmt.Sprintf("ses_unrecorded_%d", index) }
	for index, place := range rig.places {
		rig.follow(session(index), place.topic)
		response := rig.press(t, place, session(index))
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("%s: a press whose commit fails: status=%d body=%s, want 500", place.name, response.Code, response.Body.String())
		}
		rig.requireRequests(t, place, session(index))
		if left := rig.follows(session(index)); rig.attempts() != 0 || !slices.Equal(left, []string{place.topic}) {
			t.Fatalf("%s: the listener was asked %d times and holds %v, want it never asked", place.name, rig.attempts(), left)
		}
	}
	seedExec(t, rig.database, "commits that take an unsubscribe request", `drop trigger refuse_unsubscribe_request on events`)
	for index, place := range rig.places {
		rig.requireUnsubscribeTaken(t, "once the commit is taken", place, session(index), rig.press(t, place, session(index)))
		rig.requireRequests(t, place, session(index), []string{place.topic})
	}
}

var unsubscribeListenerStates = []struct {
	name    string
	refuse  func(w http.ResponseWriter)
	topics  func(place unsubscribePlace) []string
	refusal apicode.Code
}{
	{name: "no record of the session", refusal: apicode.SubscriberNotFound},
	{
		name: "a record without the topic", refusal: apicode.SubscriberNotFound,
		topics: func(unsubscribePlace) []string { return []string{"notifications.dispatch.issue.OTHER-1.>"} },
	},
	{
		name: "only a broader topic", refusal: apicode.NotRemovable,
		topics: func(place unsubscribePlace) []string { return []string{place.broader} },
	},
	{
		name: "a listener that is unavailable", refusal: apicode.EnvoyUnavailable,
		refuse: func(w http.ResponseWriter) {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		},
	},
	{
		name: "a listener that is refilling", refusal: apicode.EnvoyUnavailable,
		refuse: func(w http.ResponseWriter) { answerListRefilling(w, "7") },
	},
	{
		name: "a listener that does not answer", refusal: apicode.EnvoyUnavailable,
		refuse: func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
	},
}

func (rig unsubscribeRig) answerInterest(refuse func(w http.ResponseWriter)) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.refuseInterest = refuse
}

func TestASecondUnsubscribeIsARequestOfItsOwnWhateverTheListenerAnswers(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	for at, state := range unsubscribeListenerStates {
		for index, place := range rig.places {
			t.Run(state.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_again_%d_%d", at, index)
				rig.follow(session, place.topic)
				rig.requireUnsubscribeTaken(t, "the first press", place, session, rig.press(t, place, session))
				attempts := rig.attempts()

				rig.listener.mu.Lock()
				delete(rig.listener.interests, session)
				rig.listener.mu.Unlock()
				if state.topics != nil {
					rig.follow(session, state.topics(place)...)
				}
				rig.answerInterest(state.refuse)
				second := rig.press(t, place, session)
				rig.answerInterest(nil)

				rig.requireUnsubscribeTaken(t, "the second press", place, session, second)
				rig.requireRequests(t, place, session, []string{place.topic}, []string{place.topic})
				if asked := rig.attempts() - attempts; asked != 0 {
					t.Fatalf("the second press asked the listener to end %d subscriptions, want none: its record names no topic of the %s", asked, place.name)
				}
			})
		}
	}
}

func TestAnUnsubscribeWithNoOpenRequestIsRefusedAsTheListenerAnswers(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	user := model.Actor{Kind: "user", ID: "alice"}
	for at, state := range unsubscribeListenerStates {
		for index, place := range rig.places {
			t.Run(state.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_without_%d_%d", at, index)
				seedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, map[string]any{
					"session_id": session + "_other", "by": user, "topics": []string{place.topic},
				}, time.Time{})
				elsewhere := rig.places[1-index%2]
				seedUnsubscribeEvent(t, rig.database, elsewhere.own, "subscription.remove_requested", user, map[string]any{
					"session_id": session, "by": user, "topics": []string{elsewhere.topic},
				}, time.Time{})
				if state.topics != nil {
					rig.follow(session, state.topics(place)...)
				}
				rig.answerInterest(state.refuse)
				refused := rig.press(t, place, session)
				rig.answerInterest(nil)

				if code, _ := refusalOf(t, refused); refused.Code != state.refusal.Status() || code != state.refusal.Name() {
					t.Fatalf("status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), state.refusal.Status(), state.refusal.Name())
				}
				rig.requireRequests(t, place, session)
				if attempts := rig.attempts(); attempts != 0 {
					t.Fatalf("the refused press asked the listener to end %d subscriptions, want none", attempts)
				}
			})
		}
	}
}

func TestTheReportOfTheOnlyRequestTakesTheSessionOutOfTheList(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_reported_%d", index)
			rig.register(session, "planner", 200)
			rig.follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))
			request := rig.requireRequests(t, place, session, []string{place.topic})[0]

			reported := agentRequest(t, rig.handler, http.MethodPut,
				fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, request.ID),
				map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, "agent-token")
			if reported.Code != http.StatusNoContent {
				t.Fatalf("report the request: status=%d body=%s", reported.Code, reported.Body.String())
			}
			if rows := rig.rowsOf(t, place, session); len(rows) != 0 {
				t.Fatalf("rows of %s after the report = %+v, want none", session, rows)
			}
			again := rig.press(t, place, session)
			if code, _ := refusalOf(t, again); again.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("a press after the report: status=%d body=%s, want 404 SUBSCRIBER_NOT_FOUND", again.Code, again.Body.String())
			}
		})
	}
}

func TestAnUnsubscribeAndItsReportAreTakenOnAnIssueThatIsDone(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	closeIssue(t, rig.handler, *rig.places[0].own.IssueKey)
	for index, place := range rig.places {
		if place.own.IssueKey == nil {
			continue
		}
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_done_%d", index)
			rig.register(session, "planner", 200)
			rig.follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "unsubscribe from a done issue", place, session, rig.press(t, place, session))
			request := rig.requireRequests(t, place, session, []string{place.topic})[0]

			reported := agentRequest(t, rig.handler, http.MethodPut,
				fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, request.ID),
				map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, "agent-token")
			if reported.Code != http.StatusNoContent {
				t.Fatalf("report the request on a done issue: status=%d body=%s, want 204", reported.Code, reported.Body.String())
			}
			stored := rig.stored(t, place, session)
			if len(stored) != 2 || stored[1].Type != "subscription.removed" || stored[1].Payload["reported"] != true ||
				stored[1].Payload["request_event_id"] != float64(request.ID) {
				t.Fatalf("subscription events of %s = %+v, want request %d and one report that names it", session, stored, request.ID)
			}
			if rows := rig.rowsOf(t, place, session); len(rows) != 0 {
				t.Fatalf("rows of %s after the report = %+v, want none", session, rows)
			}
		})
	}
}

func TestAnUnsubscribeThatWaitsBehindAReportFindsTheRequestEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newUnsubscribeRig(t, testServerOptions{})
	oneConnection, pressPID := oneConnectionHandler(t, rig.deps)
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_behind_a_report_%d", index)
			rig.follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "the first press", place, session, rig.press(t, place, session))
			request := rig.requireRequests(t, place, session, []string{place.topic})[0]

			report, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the report: %v", err)
			}
			defer func() { _ = report.Rollback(ctx) }()
			program := model.Actor{Kind: "session", ID: session}
			if _, err := rig.deps.Events.Append(ctx, report, place.own.event("subscription.removed", program, subscriptionRemovedPayload{
				SessionID: session, By: program, Topics: []string{place.topic}, RequestEventID: request.ID, Reported: true,
			})); err != nil {
				t.Fatalf("append the report: %v", err)
			}
			press := newDispatchRequest(t, http.MethodDelete, place.path+"/"+session, nil, "alice")
			pressed := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				oneConnection.ServeHTTP(response, press)
				pressed <- response
			}()
			if response, early := storetest.WaitForQueuedBehind(t, report, pressPID, pressed); early {
				t.Fatalf("the press answered before it waited behind the report: status=%d body=%s", response.Code, response.Body.String())
			}
			if err := report.Commit(ctx); err != nil {
				t.Fatalf("commit the report: %v", err)
			}

			refused := awaitResponse(t, pressed)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("a press that waited behind the report: status=%d body=%s, want 404 SUBSCRIBER_NOT_FOUND", refused.Code, refused.Body.String())
			}
			if stored := rig.stored(t, place, session); len(stored) != 2 {
				t.Fatalf("subscription events of %s = %+v, want the first request and its report alone", session, stored)
			}
		})
	}
}

func TestAnUnsubscribeReportedBeforeTheListenersChangeLeavesTheRecord(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	const session = "ses_reported_at_once"
	seedExec(t, rig.database, "report each request of the session as it is stored", `
		create function report_unsubscribe_request() returns trigger language plpgsql as $$
		begin
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, published_at)
			values (new.issue_key, new.artifact_id, new.project_key, new.seq + 1000000, 'subscription.removed', new.actor,
				jsonb_build_object('session_id', new.payload ->> 'session_id', 'topics', new.payload -> 'topics',
					'request_event_id', new.id, 'reported', true), now());
			return null;
		end $$;
		create trigger report_unsubscribe_request after insert on events for each row
			when (new.type = 'subscription.remove_requested' and new.payload ->> 'session_id' = 'ses_reported_at_once')
			execute function report_unsubscribe_request()`)
	for _, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			rig.follow(session, place.topic)
			attempts := rig.attempts()
			requestNamedBy(t, "a press whose request is reported at once", rig.press(t, place, session))
			if got := rig.attempts(); got != attempts {
				t.Errorf("the listener was asked %d times to change its record, want none once the request is reported", got-attempts)
			}
			if follows := rig.follows(session); !slices.Equal(follows, []string{place.topic}) {
				t.Errorf("the listener's record holds %v, want the follow made since: %s", follows, place.topic)
			}
		})
	}
}

func TestAnUnsubscribeFromAPageThatPredatesRequestsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	for at, sender := range []struct {
		name, build, capabilities, prefer string
		refused                           bool
	}{
		{name: "a page that names no capability", build: earlierPageBuild, refused: true},
		{name: "a page that names another capability", build: earlierPageBuild, capabilities: contracts.WebCapabilityDocumentDelete, refused: true},
		{
			name: "a page that names the capability", build: currentPageBuild,
			capabilities: contracts.WebCapabilityDocumentDelete + ", " + contracts.WebCapabilityUnsubscribeRequest,
		},
		{name: "a caller that names no page"},
		{name: "a caller that names no page and prefers the recipients", prefer: recipientPreference},
	} {
		for index, place := range rig.places {
			t.Run(sender.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_page_%d_%d", at, index)
				rig.follow(session, place.topic)
				attempts := rig.attempts()
				request := newDispatchRequest(t, http.MethodDelete, place.path+"/"+session, nil, "alice")
				if sender.build != "" {
					request.Header.Set(contracts.DispatchWebBuildHeader, sender.build)
				}
				if sender.capabilities != "" {
					request.Header.Set(contracts.DispatchWebCapabilitiesHeader, sender.capabilities)
				}
				if sender.prefer != "" {
					request.Header.Set("Prefer", sender.prefer)
				}
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)

				if !sender.refused {
					rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, response)
					rig.requireRequests(t, place, session, []string{place.topic})
					return
				}
				code, words := refusalOf(t, response)
				if response.Code != http.StatusConflict || code != apicode.EarlierPageRefused.Name() ||
					!strings.Contains(words, "out of date") || !strings.Contains(words, "Nothing was written") || !strings.Contains(words, "Reload the page") {
					t.Fatalf("status=%d body=%s, want 409 EARLIER_PAGE_REFUSED that says to reload the page", response.Code, response.Body.String())
				}
				rig.requireRequests(t, place, session)
				if asked := rig.attempts() - attempts; asked != 0 {
					t.Fatalf("the refused press asked the listener to end %d subscriptions, want none", asked)
				}
			})
		}
	}
}

func TestAKeyedUnsubscribeSentAgainIsOneRequest(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	for index, place := range rig.places[2:] {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_keyed_%d", index)
			rig.follow(session, place.topic)
			send := func(key string) *httptest.ResponseRecorder {
				t.Helper()
				return keyedRequest(t, rig.handler, http.MethodDelete, place.path+"/"+session, nil, "alice", key)
			}
			attempts := rig.attempts()
			first := send("press-" + session)
			rig.requireUnsubscribeTaken(t, "the first send", place, session, first)
			again := send("press-" + session)
			rig.requireUnsubscribeTaken(t, "the same press sent again", place, session, again)
			if replayed(first) || !replayed(again) {
				t.Fatalf("replayed: first %v, again %v, want the second answered from the first", replayed(first), replayed(again))
			}
			rig.requireRequests(t, place, session, []string{place.topic})
			if asked := rig.attempts() - attempts; asked != 1 {
				t.Fatalf("one press sent twice asked the listener %d times, want once", asked)
			}
			rig.requireUnsubscribeTaken(t, "a press of its own", place, session, send("another-press-"+session))
			rig.requireRequests(t, place, session, []string{place.topic}, []string{place.topic})
		})
	}
}

func TestAnUnsubscribeNamesTheTopicsOfTheListenerAndOfTheOpenRequests(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	user := model.Actor{Kind: "user", ID: "alice", Proven: true}
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_topics_%d", index)
			rig.follow(session, place.topic, place.topic)
			open := []string{place.second, place.topic}
			seedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, map[string]any{
				"session_id": session, "by": user, "topics": open,
			}, time.Time{})

			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))

			rig.requireRequests(t, place, session, open, []string{place.topic, place.second})
			calls := rig.listener.unsubscribeCalls()
			if last := calls[len(calls)-1]; last.sessionID != session || !slices.Equal(last.topics, []string{place.topic}) {
				t.Fatalf("the listener was asked to end %#v, want only what its record of %s holds", last, session)
			}
		})
	}
}

func TestTheSubscriberListAddsTheSessionsWithAnOpenRequestThatTheListenerKnows(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	rig.register("ses_follower", "Follower", 600)
	rig.register("ses_working", "Working", 500)
	rig.register("ses_listed", "Listed", 400)
	rig.register("ses_wide", "Wide", 200)
	rig.listener.stopped = map[string]listenerwire.StoppedSessionInfo{
		"ses_away": {SessionID: "ses_away", State: envoy.StateStopped, Title: "Away", LastSeen: 300},
	}
	rig.listener.handedOver = map[string]bool{"ses_handed_over": true}
	var topics, broader []string
	for _, place := range rig.places[:2] {
		topics, broader = append(topics, place.topic), append(broader, place.broader)
	}
	rig.follow("ses_follower", topics...)
	rig.follow("ses_listed", topics...)
	rig.follow("ses_wide", broader...)
	readsOf := func(t *testing.T, place unsubscribePlace) ([]subscriber, []string) {
		t.Helper()
		rig.listener.mu.Lock()
		rig.listener.registryReads = nil
		rig.listener.mu.Unlock()
		rows := rig.rows(t, place)
		rig.listener.mu.Lock()
		defer rig.listener.mu.Unlock()
		slices.Sort(rig.listener.registryReads)
		return rows, rig.listener.registryReads
	}
	for _, place := range rig.places {
		if rows, reads := readsOf(t, place); len(rows) != 3 || len(reads) != 0 {
			t.Fatalf("%s with no open request: rows %+v and registry reads %v, want three rows and no read", place.name, rows, reads)
		}
	}

	user := model.Actor{Kind: "user", ID: "alice"}
	for _, place := range rig.places[:2] {
		for _, session := range []string{"ses_working", "ses_listed", "ses_away", "ses_wide", "ses_handed_over", "ses_unknown"} {
			for _, requested := range [][]string{{place.topic}, {place.topic, place.second}} {
				seedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, map[string]any{
					"session_id": session, "by": user, "topics": requested,
				}, time.Time{})
			}
		}
	}
	for _, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			live := func(id, title string, lastSeen int64, topics ...string) subscriber {
				return subscriber{
					SessionID: id, Title: title, Live: true, State: envoy.StateLive, LastSeen: lastSeen, Topics: topics,
					Removable: true, UnsubscribeRequested: true,
				}
			}
			follower := live("ses_follower", "Follower", 600, place.topic)
			follower.UnsubscribeRequested = false
			wide := live("ses_wide", "Wide", 200, place.broader)
			wide.Via = place.broader
			want := []subscriber{
				follower,
				live("ses_working", "Working", 500, place.topic, place.second),
				live("ses_listed", "Listed", 400, place.topic),
				{
					SessionID: "ses_away", Title: "Away", State: envoy.StateStopped, LastSeen: 300,
					Topics: []string{place.topic, place.second}, Removable: true, UnsubscribeRequested: true,
				},
				wide,
			}
			rows, reads := readsOf(t, place)
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("subscribers = %+v, want %+v", rows, want)
			}
			if want := []string{"ses_away", "ses_handed_over", "ses_unknown"}; !slices.Equal(reads, want) {
				t.Fatalf("the list read %v at the listener's registry, want each session that no list names, once: %v", reads, want)
			}

			rig.listener.mu.Lock()
			rig.listener.refuseRegistry = true
			rig.listener.mu.Unlock()
			refused := dispatchRequest(t, rig.handler, http.MethodGet, place.path, nil, "alice")
			rig.listener.mu.Lock()
			rig.listener.refuseRegistry = false
			rig.listener.mu.Unlock()
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() {
				t.Fatalf("the list where a session's read fails: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", refused.Code, refused.Body.String())
			}
		})
	}
}

type leavesAfterItsCommit struct {
	mu     sync.Mutex
	writer *pgx.Conn
	leave  context.CancelFunc
}

func (l *leavesAfterItsCommit) note(conn *pgx.Conn, args []any) {
	if slices.ContainsFunc(args, func(arg any) bool { return arg == any("subscription.remove_requested") }) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.writer = conn
	}
}

func (l *leavesAfterItsCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.note(conn, data.Args)
	return ctx
}

func (l *leavesAfterItsCommit) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if conn == l.writer && data.CommandTag.String() == "COMMIT" {
		l.writer = nil
		l.leave()
	}
}

func (l *leavesAfterItsCommit) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (l *leavesAfterItsCommit) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	l.note(conn, data.Args)
}

func (l *leavesAfterItsCommit) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnUnsubscribeWhoseClientLeavesAfterTheCommitStillReachesTheListener(t *testing.T) {
	t.Parallel()
	client := &leavesAfterItsCommit{}
	rig := newUnsubscribeRig(t, testServerOptions{tracer: client})
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_left_%d", index)
			rig.follow(session, place.topic)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			client.mu.Lock()
			client.leave = leave
			client.mu.Unlock()
			request := newDispatchRequest(t, http.MethodDelete, place.path+"/"+session, nil, "alice").WithContext(ctx)
			rig.handler.ServeHTTP(httptest.NewRecorder(), request)
			if ctx.Err() == nil {
				t.Fatal("the client did not leave at the commit: nothing here was checked")
			}
			rig.requireRequests(t, place, session, []string{place.topic})
			if left := rig.follows(session); len(left) != 0 {
				t.Fatalf("the listener's record still holds %v once the client has left", left)
			}
		})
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

func TestTwoUnsubscribesAtOnceAreTwoRequests(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testServerOptions{})
	ctx := context.Background()
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_at_once_%d", index)
			rig.follow(session, place.topic)
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder of the owner's lock: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := rig.deps.Events.LockOwners(ctx, holder, place.own.event("", model.Actor{}, nil)); err != nil {
				t.Fatalf("take the owner's lock: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				request := newDispatchRequest(t, http.MethodDelete, place.path+"/"+session, nil, "alice")
				go func() {
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					answered <- response
				}()
			}
			storetest.WaitForLockWaiters(t, holder, 2)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the owner's lock: %v", err)
			}
			var named []int64
			for range 2 {
				named = append(named, requestNamedBy(t, "one of two presses at once", awaitResponse(t, answered)))
			}
			slices.Sort(named)
			stored := rig.requireRequests(t, place, session, []string{place.topic}, []string{place.topic})
			if want := []int64{stored[0].ID, stored[1].ID}; !slices.Equal(named, want) {
				t.Fatalf("two presses at once name the events %v, want each its own request: %v", named, want)
			}
		})
	}
}

func TestTheUnsubscribeRequestsAreReadThroughAnIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newUnsubscribeRig(t, testServerOptions{})
	createTestIssue(t, rig.handler, "NOISE", "A long log")
	seedExec(t, rig.database, "the issues of a long event log", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'NOISE-' || n, 'NOISE', n, 'Noise', '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 4, '0')
		from generate_series(2, 501) n`)
	seedExec(t, rig.database, "a long event log", `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select 'NOISE-' || 2 + n % 500, 1000 + n,
			case n % 10 when 0 then 'subscription.removed' when 1 then 'subscription.remove_requested' else 'issue.updated' end,
			'{"kind":"user","id":"alice"}', jsonb_build_object('session_id', 'ses_noise_' || n % 1000), false, now()
		from generate_series(1, 50000) n`)
	if err := testdb.ExecSetupMaintenance(ctx, rig.database.Pool, `analyze events`); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		column     string
		value      any
		key, index string
	}{
		{subscriptionSessionColumn, "ses_noise_1", "session_id", "events_subscription_session"},
		{"issue_key", *rig.places[0].own.IssueKey, "issue_key", ""},
		{"artifact_id", *rig.places[1].own.ArtifactID, "artifact_id", ""},
	} {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the read by %s: %v", read.column, err)
		}
		recorded := &explaintest.RecordedTx{Tx: tx}
		if _, err := unsubscribeRequests(ctx, recorded, read.column, read.value); err != nil {
			t.Fatalf("read the requests by %s: %v", read.column, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("end the read by %s: %v", read.column, err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, rig.database.Pool, recorded.Holding(t, "with subscription as"), mode, "json")
			scans := explaintest.IndexScans(t, plan)
			t.Logf("the read by %s under %s searches %v", read.column, mode, scans)
			if explaintest.SeqScansRelation(t, plan, "events") {
				t.Errorf("the read by %s scans events under %s:\n%s", read.column, mode, explaintest.Outline(t, plan))
			}
			if !slices.ContainsFunc(scans, func(scan explaintest.IndexScan) bool {
				return strings.Contains(scan.Cond, read.key) && (read.index == "" || scan.Index == read.index)
			}) {
				t.Errorf("the read by %s searches no index of its own under %s:\n%s", read.column, mode, explaintest.Outline(t, plan))
			}
		}
	}
}

func TestARemovalNeedsAProvenSessionOrAPerson(t *testing.T) {
	t.Parallel()
	envoyURL, listener := newFakeListener(t, nil, nil)
	issuer := newServiceTokenIssuer(t)
	brokered := newBrokerTokenRigOn(t, testServerOptions{envoyURL: envoyURL, oidc: issuer.verifier(t)})
	fixture := seedProject(t, brokered, brokerTestProject, "Proven removals")
	read := brokered.asPerson(t, http.MethodGet, "/api/v1/artifacts/"+fixture.document, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the project document: status=%d body=%s", read.Code, read.Body.String())
	}
	rig := unsubscribeRig{
		handler: brokered.handler, database: brokered.database, deps: brokered.deps, listener: listener,
		places: unsubscribePlaces(fixture.issue, decodeBody[model.Artifact](t, read)),
	}
	const session, another = brokerTestSession, "ses_another"
	caller := newBrokerCaller(t)
	for _, proven := range []string{session, another} {
		answer := liveNamedToken(caller.jkt)
		answer.Session = proven
		brokered.broker.Says("a-token-of-"+proven, answer)
	}
	unproven := []struct{ name, token string }{
		{"the shared token", "agent-token"},
		{"a service account's token", issuer.mint(t, serviceTokenAudience)},
		{"a personal token without the person scope", personalTokenHolding(t, rig.database)},
	}
	person := personalTokenHolding(t, rig.database, model.ScopePerson)
	naming := func(session string) map[string]any {
		return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
	}
	type sender func(t *testing.T, method, path string) *httptest.ResponseRecorder
	bearer := func(token string, body map[string]any) sender {
		return func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			t.Helper()
			return agentRequest(t, rig.handler, method, path, body, token)
		}
	}
	proving := func(proven string, body map[string]any) sender {
		return func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			t.Helper()
			return brokered.serve(caller.presenting(t, method, path, "a-token-of-"+proven, body))
		}
	}
	awaitSettledDocuments(t, rig.database)

	type refusal struct {
		name  string
		send  sender
		code  apicode.Code
		words string
	}
	ownAlone := "a session may remove only its own subscription; removing session " + session + "'s needs the person scope"
	refusals := []refusal{
		{
			name: "a credential that proves another session and names it", send: proving(another, naming(another)),
			code: apicode.OAuthScopeRequired, words: ownAlone,
		},
		{
			name: "a credential that proves another session and names nobody", send: proving(another, map[string]any{}),
			code: apicode.OAuthScopeRequired, words: ownAlone,
		},
		{
			name: "a credential that proves another session and names the session", send: proving(another, naming(session)),
			code: apicode.OAuthScopeRequired, words: ownAlone,
		},
		{
			name: "a credential that proves the session and names another", send: proving(session, naming(another)),
			code: apicode.ActorSessionMismatch,
			words: "this request's credential acts for a session of its own, and its actor names another writer; " +
				"GET /api/v1/whoami names the credential's session",
		},
	}
	for _, credential := range unproven {
		for _, named := range []string{session, another} {
			refusals = append(refusals, refusal{
				name: credential.name + " that names " + named, send: bearer(credential.token, naming(named)), code: apicode.OAuthScopeRequired,
				words: "Session " + named + " is only named by this credential and not proven by it, so this removal is refused. " +
					"End the subscription in the agent's own program, or ask a person to unsubscribe the agent on the page.",
			})
		}
		refusals = append(refusals, refusal{
			name: credential.name + " that names no session", send: bearer(credential.token, map[string]any{}), code: apicode.OAuthScopeRequired,
			words: "This credential proves no session, so this removal is refused. " +
				"End the subscription in the agent's own program, or ask a person to unsubscribe the agent on the page.",
		})
	}
	count := func(t *testing.T, where string) int {
		t.Helper()
		var found int
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where `+where).Scan(&found); err != nil {
			t.Fatalf("count the events where %s: %v", where, err)
		}
		return found
	}
	for _, place := range rig.places {
		for _, refusal := range refusals {
			t.Run(place.name+"/"+refusal.name, func(t *testing.T) {
				rig.follow(session, place.topic)
				listed := rig.rowsOf(t, place, session)
				if len(listed) != 1 {
					t.Fatalf("the list shows %+v before the removal, want the session once", listed)
				}
				events, asked := count(t, "true"), rig.asked()
				response := refusal.send(t, http.MethodDelete, place.path+"/"+session)
				challenge := ""
				if refusal.code == apicode.OAuthScopeRequired {
					challenge = insufficientScopeChallenge(model.ScopePerson)
				}
				code, words := refusalOf(t, response)
				if response.Code != refusal.code.Status() || code != refusal.code.Name() || words != refusal.words ||
					response.Header().Get("WWW-Authenticate") != challenge {
					t.Errorf("status=%d challenge=%q body=%s, want %d %s, the challenge %q and the words %q", response.Code,
						response.Header().Get("WWW-Authenticate"), response.Body.String(), refusal.code.Status(), refusal.code.Name(), challenge, refusal.words)
				}
				if written := count(t, "true") - events; written != 0 {
					t.Errorf("the refused removal wrote %d events, want none", written)
				}
				if calls := rig.asked() - asked; calls != 0 {
					t.Errorf("the refused removal asked the listener %d times, want none", calls)
				}
				if held := rig.follows(session); !slices.Equal(held, []string{place.topic}) {
					t.Errorf("the listener's record holds %v, want %s still", held, place.topic)
				}
				if after := rig.rowsOf(t, place, session); !reflect.DeepEqual(after, listed) {
					t.Errorf("the list shows %+v, want %+v as before", after, listed)
				}
			})
		}
	}

	uri := testnats.URL(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	client := bustest.Client(t, uri)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: rig.database, Publisher: client, Broker: rig.deps.Events, Listen: rig.database.Pool.Listener,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	sent := func(t *testing.T) []contracts.Envelope {
		t.Helper()
		testwait.Until(t, "the outbox to publish every event", func() (int, bool) {
			unpublished := count(t, "published_at is null")
			return unpublished, unpublished == 0
		})
		js, err := client.Connection().JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		var items []contracts.Envelope
		for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
			message, err := js.GetMsg(bus.Stream, seq)
			if err != nil {
				t.Fatalf("read message %d: %v", seq, err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatalf("decode message %d on %s: %v", seq, message.Subject, err)
			}
			item.Topic = message.Subject
			items = append(items, item)
		}
		return items
	}
	t.Run("no refused removal reaches the session", func(t *testing.T) {
		ofIssue := 0
		for _, item := range sent(t) {
			switch {
			case strings.HasPrefix(item.Topic, issueSubscriberBase(fixture.issue)+"."):
				ofIssue++
			case item.Topic == contracts.LegacyAgentSubject(session):
				t.Errorf("the session was sent %+v", item)
			}
		}
		if ofIssue == 0 {
			t.Error("the stream holds none of the issue's own events")
		}
	})

	personActing := func(session string) model.Actor {
		return model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{
			Session: session, TokenName: "probe", Scopes: []string{model.ScopePerson},
		}}
	}
	for _, place := range rig.places {
		for _, removal := range []struct {
			name string
			send sender
			by   model.Actor
		}{
			{"a personal token with the person scope that names the session", bearer(person, naming(session)), personActing(session)},
			{"a personal token with the person scope that names no session", bearer(person, map[string]any{}), personActing("")},
			{"a credential that proves the session", proving(session, naming(session)), model.Actor{
				Kind: "session", ID: session, Owner: new(brokerTestPerson), Project: new(brokerTestProject), Proven: true,
				Act: &model.ActorAct{Session: session, SessionProven: true},
			}},
			{"a person's cookie", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, rig.handler, method, path, nil, "alice")
			}, model.Actor{Kind: "user", ID: "alice", Proven: true}},
		} {
			t.Run(place.name+"/"+removal.name, func(t *testing.T) {
				rig.follow(session, place.topic)
				rig.requireUnsubscribeTaken(t, "the removal", place, session, removal.send(t, http.MethodDelete, place.path+"/"+session))
				requests := rig.stored(t, place, session)
				if by := requests[len(requests)-1].by(t); !reflect.DeepEqual(by, removal.by) {
					t.Errorf("the request is recorded by %+v with the act %+v, want %+v with %+v", by, by.Act, removal.by, removal.by.Act)
				}
				if left := rig.follows(session); len(left) != 0 {
					t.Errorf("the listener's record still holds %v", left)
				}
			})
		}
	}

	t.Run("a person's removal reaches the session", func(t *testing.T) {
		place := rig.places[0]
		rig.follow(session, place.topic)
		request := fmt.Sprint(requestNamedBy(t, "the removal", rig.press(t, place, session)))
		if !slices.ContainsFunc(sent(t), func(item contracts.Envelope) bool {
			return item.Topic == contracts.LegacyAgentSubject(session) && item.SourceEventID == request
		}) {
			t.Errorf("the stream holds no message of request %s on %s", request, contracts.LegacyAgentSubject(session))
		}
	})
	for _, followed := range []struct{ name, path, read string }{
		{"the ask on v1", "/api/v1/asks/" + fixture.ask, "/api/v1/asks/" + fixture.ask},
		{"the ask on v2", "/api/v2/asks/" + fixture.ask, "/api/v1/asks/" + fixture.ask},
		{"the comment thread on v1", "/api/v1/comments/" + fixture.comment, "/api/v2/comments/" + fixture.comment + "/followers"},
	} {
		path := followed.path + "/followers/" + session
		follows := func(t *testing.T) bool {
			t.Helper()
			read := brokered.asPerson(t, http.MethodGet, followed.read, nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read the followers: status=%d body=%s", read.Code, read.Body.String())
			}
			return slices.Contains(followerSessions(decodeBody[askFollowersRead](t, read).Followers), session)
		}
		follow := func(t *testing.T) {
			t.Helper()
			if added := proving(session, naming(session))(t, http.MethodPut, path); added.Code >= http.StatusBadRequest || !follows(t) {
				t.Fatalf("the session follows: status=%d body=%s", added.Code, added.Body.String())
			}
		}
		t.Run("a follow of "+followed.name+"/a credential that proves another session", func(t *testing.T) {
			follow(t)
			refused := proving(another, naming(another))(t, http.MethodDelete, path)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.FollowerForbidden.Name() || !follows(t) {
				t.Fatalf("status=%d body=%s, want 403 FOLLOWER_FORBIDDEN and the follow kept", refused.Code, refused.Body.String())
			}
		})
		for _, credential := range unproven {
			t.Run("a follow of "+followed.name+"/"+credential.name, func(t *testing.T) {
				follow(t)
				ended := bearer(credential.token, naming(session))(t, http.MethodDelete, path)
				if ended.Code != http.StatusNoContent || follows(t) {
					t.Fatalf("status=%d body=%s, want 204 and the follow ended", ended.Code, ended.Body.String())
				}
			})
		}
	}

	for _, credential := range unproven {
		t.Run("the open requests/"+credential.name, func(t *testing.T) {
			place, requests := rig.places[0], "/api/v2/agents/"+session+"/unsubscribe-requests"
			rig.follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "the press", place, session, rig.press(t, place, session))
			open := func() unsubscribeRequestPage {
				t.Helper()
				read := bearer(credential.token, nil)(t, http.MethodGet, requests)
				if read.Code != http.StatusOK {
					t.Fatalf("read the open requests: status=%d body=%s, want 200", read.Code, read.Body.String())
				}
				return decodeBody[unsubscribeRequestPage](t, read)
			}
			before := open()
			if len(before.Items) == 0 {
				t.Fatal("the session has no open request after a press")
			}
			reported := bearer(credential.token, naming(session))(t, http.MethodPut, requests+"/"+before.Items[0].EventID+"/report")
			if reported.Code != http.StatusNoContent {
				t.Fatalf("report a request: status=%d body=%s, want 204", reported.Code, reported.Body.String())
			}
			if after := open(); after.Total != before.Total-1 {
				t.Fatalf("%d requests are open after one report of %d", after.Total, before.Total)
			}
		})
	}
}

func (event subscriptionEvent) by(t *testing.T) model.Actor {
	t.Helper()
	encoded, err := json.Marshal(event.Payload["by"])
	if err != nil {
		t.Fatal(err)
	}
	var by model.Actor
	if err := json.Unmarshal(encoded, &by); err != nil {
		t.Fatal(err)
	}
	if by.Act != nil {
		by.Act.TokenID = ""
	}
	return by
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
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, envoyURL: envoyURL})
	handler := rig.handler
	caller := newBrokerCaller(t)
	removeAs := func(session, path string) *httptest.ResponseRecorder {
		t.Helper()
		token, answer := "a-token-of-"+session, liveNamedToken(caller.jkt)
		answer.Session, answer.Projects = session, []string{"TEST"}
		rig.broker.Says(token, answer)
		return rig.serve(caller.presenting(t, http.MethodDelete, path, token, nil))
	}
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
			if events[index].Type != "subscription.remove_requested" {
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
		t.Fatalf("no subscription.remove_requested of %s among the issue's events: %+v", session, events)
		return model.Actor{}
	}

	for _, own := range []struct{ version, session, other string }{
		{"v1", "planner", "watcher"},
		{"v2", "watcher", "reviewer"},
	} {
		base := "/api/" + own.version + "/issues/" + key + "/subscribers/"
		refused := removeAs(own.session, base+own.other)
		if code, _ := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() ||
			refused.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopePerson) {
			t.Fatalf("%s removing %s's subscription on %s: status=%d challenge=%q body=%s, want 403 OAUTH_SCOPE_REQUIRED naming the person scope",
				own.session, own.other, own.version, refused.Code, refused.Header().Get("WWW-Authenticate"), refused.Body.String())
		}
		if removed(t, own.other) {
			t.Fatalf("the refused removal of %s's subscription on %s reached the listener", own.other, own.version)
		}

		taken := removeAs(own.session, base+own.session)
		if taken.Code != http.StatusAccepted {
			t.Fatalf("%s removing its own subscription on %s: status=%d body=%s, want 202", own.session, own.version, taken.Code, taken.Body.String())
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
	if owner.Code != http.StatusAccepted || hiddenRemovals() != 1 {
		t.Fatalf("the private project's owner removing watcher's subscription to %s: status=%d body=%s, want 202 and one removal",
			hiddenKey, owner.Code, owner.Body.String())
	}

	personToken := personalTokenHolding(t, database, model.ScopePerson)
	person := agentRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/reviewer", nil, personToken)
	if person.Code != http.StatusAccepted || !removed(t, "reviewer") {
		t.Fatalf("a personal token holding the person scope removing reviewer's subscription: status=%d body=%s, want 202",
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
		if removed := rig.serve(request); removed.Code != http.StatusAccepted {
			t.Fatalf("DELETE %s by its session with an empty chunked body: status=%d body=%s, want 202",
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

func TestDocumentUnsubscribeKeepsDeletedStateBeforeSessionRefusal(t *testing.T) {
	t.Parallel()
	envoyURL, listener := newFakeListener(t, nil, nil)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: envoyURL})
	issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Document subscriber boundaries", "# Spec\n")
	deleted := createProjectDocument(t, rig.handler, brokerTestProject, "Deleted subscriber notes", "# Retained\n")
	live := createProjectDocument(t, rig.handler, brokerTestProject, "Live subscriber notes", "# Live\n")
	const sessionA, sessionB = "document-remover-a", "document-subscriber-b"
	const token = "document-remover"
	caller := newBrokerCaller(t)
	answer := liveJobNamedToken(caller.jkt)
	answer.Session = sessionA
	rig.broker.Says(token, answer)
	deletedTopic := documentSubscriberBase(deleted.Project, deleted.Slug) + ".>"
	liveTopic := documentSubscriberBase(live.Project, live.Slug) + ".>"
	original := []string{deletedTopic, liveTopic, "notifications.agent." + sessionB}
	listener.mu.Lock()
	listener.interests[sessionB] = slices.Clone(original)
	listener.mu.Unlock()
	markDeleted(t, rig.database, deleted.ID, 1)
	retained := func(t *testing.T) {
		t.Helper()
		if rows := countRows(t, rig.database, `
			select count(*) from artifacts a join artifact_deletions d on d.artifact_id = a.id
			where a.id = $1 and a.project_key = $2 and a.issue_key is null and a.session_id is null
			  and d.deleted_at is not null and d.deleted_by is not null and d.delete_count = 1
		`, deleted.ID, brokerTestProject); rows != 1 {
			t.Fatalf("the retained project document has %d marked artifact rows, want one", rows)
		}
	}
	unchanged := func(t *testing.T, calls int, events int64) {
		t.Helper()
		listener.mu.Lock()
		got := slices.Clone(listener.interests[sessionB])
		listener.mu.Unlock()
		if !slices.Equal(got, original) {
			t.Errorf("subscriber B's interests = %v, want unchanged %v", got, original)
		}
		if got := len(listener.unsubscribeCalls()); got != calls {
			t.Errorf("listener unsubscribe calls = %d, want %d", got, calls)
		}
		if got := countRows(t, rig.database, `
			select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
		`); got != events {
			t.Errorf("subscription events = %d, want %d", got, events)
		}
	}
	requireRefusal := func(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		var refusal refusalAnswer
		err := json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != status || err != nil || refusal.Code != code {
			t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
	}
	retained(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			base := "/api/" + version + "/artifacts/"
			listener.mu.Lock()
			listener.interests[sessionA] = []string{liveTopic}
			listener.mu.Unlock()
			calls := len(listener.unsubscribeCalls())
			events := countRows(t, rig.database, `
				select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
			`)
			wrong := rig.serve(caller.presenting(t, http.MethodDelete, base+live.ID+"/subscribers/"+sessionB, token, nil))
			requireRefusal(t, "another session's live subscription", wrong, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
			unchanged(t, calls, events)

			gone := rig.serve(caller.presenting(t, http.MethodDelete, base+deleted.ID+"/subscribers/"+sessionB, token, nil))
			requireRefusal(t, "another session's retained deleted document", gone, http.StatusGone, "ARTIFACT_DELETED")
			retained(t)
			unchanged(t, calls, events)
			if version == "v1" {
				request := caller.presenting(t, http.MethodDelete, base+deleted.ID+"/subscribers/"+sessionB, token, nil)
				request.Body = io.NopCloser(strings.NewReader(`{"actor":`))
				request.ContentLength = int64(len(`{"actor":`))
				request.Header.Set("Content-Type", "application/json")
				requireRefusal(t, "a deleted document before its optional actor body is decoded", rig.serve(request), http.StatusGone, "ARTIFACT_DELETED")
				unchanged(t, calls, events)
			}

			own := rig.serve(caller.presenting(t, http.MethodDelete, base+live.ID+"/subscribers/"+sessionA, token, nil))
			requestID := requestNamedBy(t, "the live document's own subscriber", own)
			listener.mu.Lock()
			remaining := slices.Clone(listener.interests[sessionA])
			listener.mu.Unlock()
			if len(remaining) != 0 {
				t.Errorf("the live document's own subscriber still has interests %v, want none", remaining)
			}
			unchanged(t, calls+1, events+1)
			if rows := countRows(t, rig.database, `
				select count(*) from events where id = $3 and artifact_id = $1 and type = 'subscription.remove_requested'
				  and payload->>'session_id' = $2 and actor->>'kind' = 'session' and actor->>'id' = $2
			`, live.ID, sessionA, requestID); rows != 1 {
				t.Errorf("the own-session removal through %s names event %d, which is not its request", version, requestID)
			}
		})
	}

	agentFile := multipartRequest(t, rig.handler, "/api/v1/agents/"+sessionA+"/artifacts",
		map[string]string{"name": "subscriber-control.png"}, "subscriber-control.png", "image/png", pngBytes("subscriber control"), brokerTestPerson)
	if agentFile.Code != http.StatusCreated {
		t.Fatalf("create agent-owned control: status=%d body=%s", agentFile.Code, agentFile.Body.String())
	}
	agentID := decodeBody[uploaded](t, agentFile).Artifact.ID
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "HIDE", "name": "Hidden subscriber notes",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create hidden project: status=%d body=%s", response.Code, response.Body.String())
	}
	hidden := createProjectDocument(t, rig.handler, "HIDE", "Hidden notes", "# Hidden\n")
	markDeleted(t, rig.database, hidden.ID, 1)
	seedExec(t, rig.database, "make the marked document's project private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	public := liveJobPublicToken(caller.jkt)
	public.Session = sessionA
	rig.broker.Says("document-remover-public", public)
	calls := len(listener.unsubscribeCalls())
	events := countRows(t, rig.database, `
		select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
	`)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version+"-other-targets", func(t *testing.T) {
			base := "/api/" + version + "/artifacts/"
			for _, id := range []string{uuid.NewString(), hidden.ID} {
				response := rig.serve(caller.presenting(t, http.MethodDelete, base+id+"/subscribers/"+sessionB, "document-remover-public", nil))
				requireRefusal(t, "a missing or hidden document", response, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
			}
			for _, target := range []struct{ id, code string }{
				{issue.PrimaryArtifactID, "ARTIFACT_LINKED"},
				{agentID, "ARTIFACT_AGENT_OWNED"},
			} {
				wrong := rig.serve(caller.presenting(t, http.MethodDelete, base+target.id+"/subscribers/"+sessionB, "document-remover-public", nil))
				requireRefusal(t, "another session before non-project-document validation", wrong, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
				own := rig.serve(caller.presenting(t, http.MethodDelete, base+target.id+"/subscribers/"+sessionA, "document-remover-public", nil))
				requireRefusal(t, "the own session's non-project document", own, http.StatusBadRequest, target.code)
			}
			unchanged(t, calls, events)
			retained(t)
		})
	}

	t.Run("v2-own-session-replay-after-deletion", func(t *testing.T) {
		replayable := createProjectDocument(t, rig.handler, brokerTestProject, "Replayed subscriber notes", "# Replayed\n")
		listener.mu.Lock()
		listener.interests[sessionA] = []string{documentSubscriberBase(replayable.Project, replayable.Slug) + ".>"}
		listener.mu.Unlock()
		remove := func() *httptest.ResponseRecorder {
			t.Helper()
			request := caller.presenting(t, http.MethodDelete, "/api/v2/artifacts/"+replayable.ID+"/subscribers/"+sessionA, token, nil)
			request.Header.Set(contracts.IdempotencyKeyHeader, "document-removal-held")
			return rig.serve(request)
		}
		if first := remove(); first.Code != http.StatusAccepted || replayed(first) {
			t.Fatalf("the own session's keyed removal: status=%d headers=%v body=%s, want a new 202", first.Code, first.Header(), first.Body.String())
		}
		markDeleted(t, rig.database, replayable.ID, 1)
		if again := remove(); again.Code != http.StatusAccepted || !replayed(again) {
			t.Errorf("the same removal retried once its document is deleted: status=%d headers=%v body=%s, want its saved 202",
				again.Code, again.Header(), again.Body.String())
		}
	})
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
