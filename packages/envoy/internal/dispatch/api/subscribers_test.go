package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type fakeListener struct {
	mu              sync.Mutex
	interests       map[string][]string
	lastSeen        map[string]int64
	stopped         map[string]bool
	sessions        []map[string]any
	calls           []unsubscribeCall
	failUnsubscribe bool
	filters         bool
	requests        []string
	// refuseList, when set, answers a list read (its path: /v1/interests/ or /v1/sessions) in
	refuseList func(w http.ResponseWriter, path string) bool
	// lacks, when set, says which subjects' reads of one session's interests answer 404.
	lacks func(subject string) bool
}

type unsubscribeCall struct {
	sessionID string
	topics    []string
}

func listenerTopicsMatching(topics []string, subject string) []string {
	matched := []string{}
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

func newFakeListener(t *testing.T, interests map[string][]string, sessions []map[string]any) (string, *fakeListener) {
	t.Helper()
	if interests == nil {
		interests = map[string][]string{}
	}
	state := &fakeListener{interests: interests, sessions: sessions, filters: true}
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
		subject := r.URL.Query().Get("subject")
		state.mu.Lock()
		defer state.mu.Unlock()
		if sessionID == "" {
			if state.refuseList != nil && state.refuseList(w, r.URL.Path) {
				return
			}
			rows := make([]map[string]any, 0, len(state.interests))
			for _, id := range slices.Sorted(maps.Keys(state.interests)) {
				topics := state.interests[id]
				if state.filters && subject != "" {
					if topics = listenerTopicsMatching(topics, subject); len(topics) == 0 {
						continue
					}
				}
				row := map[string]any{"session_id": id, "topics": topics, "updated_at": 1700000000000}
				if lastSeen, ok := state.lastSeen[id]; ok {
					row["last_seen"] = lastSeen
				}
				if state.stopped[id] {
					row["stopped"] = true
				}
				rows = append(rows, row)
			}
			WriteJSON(w, http.StatusOK, rows)
			return
		}
		topics, ok := state.interests[sessionID]
		if !ok || (state.lacks != nil && state.lacks(subject)) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if state.filters && subject != "" {
			topics = listenerTopicsMatching(topics, subject)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "topics": topics, "updated_at": 1700000000000})
	})
	mux.HandleFunc("/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.refuseList != nil && state.refuseList(w, r.URL.Path) {
			return
		}
		query := r.URL.Query()
		if !state.filters || !query.Has("ids") {
			WriteJSON(w, http.StatusOK, state.sessions)
			return
		}
		named := map[string]bool{}
		for _, id := range strings.Split(query.Get("ids"), ",") {
			named[strings.TrimSpace(id)] = true
		}
		rows := []map[string]any{}
		for _, session := range state.sessions {
			if id, _ := session["session_id"].(string); named[id] {
				rows = append(rows, session)
			}
		}
		WriteJSON(w, http.StatusOK, rows)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			line += "?" + r.URL.RawQuery
		}
		state.mu.Lock()
		state.requests = append(state.requests, line)
		state.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	return server.URL, state
}

func (f *fakeListener) requestLines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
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

// An issue's subscribers include the sessions that follow it in its stored project's form, and
// every issue of that project, as well as the old form, on both versions, through a listener that
// serves the filters. A session that follows two broader topics and no topic of the issue is
// listed via the first of them in the listener's order. A listener that answers each read whole, as one that predates the filters
// does, answers the session read with a registered session that no interest names, so the list is
// refused 503 ENVOY_UNAVAILABLE rather than answered; the removals still answer as through the
// other.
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
						"two-broad":     {"notifications.dispatch.>", broad},
						"wrong-project": {"notifications.dispatch.issue." + owner.wrongProject + ".>"},
					}, []map[string]any{{"session_id": "idle", "title": "follows nothing", "state": envoy.StateLive, "last_seen": 1800000000000}})
					state.mu.Lock()
					state.filters = listener.filters
					state.mu.Unlock()
					handler := newSubscribersHandler(t, database, envoyURL)
					for _, version := range []string{"v1", "v2"} {
						t.Run(version, func(t *testing.T) {
							target := "/api/" + version + "/issues/" + owner.key + "/subscribers"
							response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
							if !listener.filters {
								if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() {
									t.Fatalf("a listener that ignores ids: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
								}
							} else if response.Code != http.StatusOK {
								t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
							}
							var rows []subscriber
							switch {
							case !listener.filters:
							case version == "v2":
								rows = decodeBody[page[subscriber]](t, response).Items
							default:
								rows = decodeBody[[]subscriber](t, response)
							}
							counts := map[string]int{}
							for _, row := range rows {
								counts[row.SessionID]++
							}
							if listener.filters && (len(rows) != 6 || counts["project-only"] != 1 || counts["project-exact"] != 1 ||
								counts["legacy-only"] != 1 || counts["both"] != 1 || counts["wide"] != 1 || counts["two-broad"] != 1) {
								t.Fatalf("public subscriber audience = %#v", rows)
							}
							for _, row := range rows {
								switch row.SessionID {
								case "project-only", "wide", "two-broad":
									via := "notifications.dispatch.>"
									if row.SessionID == "project-only" {
										via = broad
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
	s.writeSubscribers(response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issueSubscriberBase("TEST-1"))
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]subscriber](t, response)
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
	read := func(route string) (*httptest.ResponseRecorder, []string) {
		before := len(listener.requestLines())
		response := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
		return response, listener.requestLines()[before:]
	}

	for _, route := range []string{
		"/api/v1/issues/" + key + "/subscribers", "/api/v2/issues/" + key + "/subscribers",
		"/api/v1/artifacts/" + document.ID + "/subscribers", "/api/v2/artifacts/" + document.ID + "/subscribers",
	} {
		for _, path := range []string{"/v1/interests/", "/v1/sessions"} {
			refuse(path, refilling)
			response, refillingLines := read(route)
			requireEnvoyRefilling(t, response, "7")

			refuse(path, plain)
			response, plainLines := read(route)
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("GET %s with %s refused plainly: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", route, path, response.Code, response.Body.String())
			}
			if path != "/v1/sessions" {
				continue
			}
			for _, lines := range [][]string{refillingLines, plainLines} {
				if len(lines) < 2 || !strings.HasPrefix(lines[0], "GET /v1/interests/?subject=") ||
					!strings.HasPrefix(lines[len(lines)-1], "GET /v1/sessions?ids=") {
					t.Fatalf("GET %s with the sessions read refused sent the listener %q, want the interests read and then the sessions read by ids", route, lines)
				}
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

// The listener stores a record's topics sorted (store.MergedTopics), and a build that reads the
// record whole keeps that order, so the removal names and removes topics in the stored order
// however the route's base subjects are read and merged: the topic a 409 NOT_REMOVABLE names is the
// first matching one in that order, and the topics of subscription.remove_requested, which
// pendingSubscriptionRemoval compares by JSON equality with a request another build left pending,
// and of the listener's unsubscribe are the exact ones in that order. One row's record holds a
// topic over every Dispatch event and one over every event of the issue's project, which only the
// issue's project form matches; the other's issue is stored under a project other than its key's
// prefix, and the session follows both of its exact forms.
func TestTheRemovalNamesAndRemovesTopicsInTheListenersStoredOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, key string
		stored             []string
		status             int
		names              string
		removed            []string
	}{
		{
			name: "a topic over every event and one over the project's", project: "INFRA", key: "INFRA-1",
			stored: []string{"notifications.dispatch.*.INFRA.>", "notifications.dispatch.>"},
			status: http.StatusConflict, names: "notifications.dispatch.*.INFRA.>",
		},
		{
			name: "both exact forms of an issue stored under another project", project: "ALPHA", key: "ZED-1",
			stored:  []string{"notifications.dispatch.issue.ALPHA.ZED-1.>", "notifications.dispatch.issue.ZED-1.>"},
			status:  http.StatusNoContent,
			removed: []string{"notifications.dispatch.issue.ALPHA.ZED-1.>", "notifications.dispatch.issue.ZED-1.>"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if !slices.IsSorted(row.stored) {
				t.Fatalf("the row's record %q is not sorted, as the listener stores one", row.stored)
			}
			database := storetest.Open(t)
			bootstrap := newSubscribersHandler(t, database, "")
			if strings.HasPrefix(row.key, row.project+"-") {
				if created := createTestIssue(t, bootstrap, row.project, "Followed issue"); created != row.key {
					t.Fatalf("created issue %s, want %s", created, row.key)
				}
			} else {
				if created := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": row.project, "name": row.project}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("create project %s: status=%d body=%s", row.project, created.Code, created.Body.String())
				}
				seedExec(t, database, "an issue whose stored project differs from its key prefix", `
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('`+row.key+`', '`+row.project+`', 1, 'Stored issue', '{"kind":"user","id":"alice"}', 'U')
				`)
			}
			envoyURL, listener := newFakeListener(t, map[string][]string{"follower": slices.Clone(row.stored)}, nil)
			handler := newSubscribersHandler(t, database, envoyURL)

			response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+row.key+"/subscribers/follower", nil, "alice")
			if response.Code != row.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), row.status)
			}
			if row.names != "" {
				refusal := decodeBody[struct {
					Error string `json:"error"`
				}](t, response).Error
				if !strings.Contains(refusal, "broader topic ("+row.names+")") {
					t.Errorf("the refusal %q names another topic than %s, the first in the stored order", refusal, row.names)
				}
			}
			var want [][]string
			if row.removed != nil {
				want = [][]string{row.removed}
			}
			var unsubscribed [][]string
			for _, call := range listener.unsubscribeCalls() {
				unsubscribed = append(unsubscribed, call.topics)
			}
			if !reflect.DeepEqual(unsubscribed, want) {
				t.Errorf("the listener's unsubscribes = %q, want %q, the exact topics in the stored order", unsubscribed, want)
			}
			log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+row.key+"/events", nil, "alice")
			var requested [][]string
			for _, event := range decodeBody[[]struct {
				Type    string `json:"type"`
				Payload struct {
					Topics []string `json:"topics"`
				} `json:"payload"`
			}](t, log) {
				if event.Type == "subscription.remove_requested" {
					requested = append(requested, event.Payload.Topics)
				}
			}
			if !reflect.DeepEqual(requested, want) {
				t.Errorf("subscription.remove_requested topics = %q, want %q, the exact topics in the stored order", requested, want)
			}
		})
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

// A removal reads the session's interests once for each of the issue's two subjects. When one of
// the reads answers 404, the removal still removes the topic the other read found and answers 204,
// not SUBSCRIBER_NOT_FOUND, whichever of the two it was.
func TestARemovalActsOnTheTopicOneReadFoundWhenTheOtherAnswersNotFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	bases := issueSubscriberBases("TEST", key)
	for index, found := range bases {
		topic, lacking := found+".>", bases[1-index]+subscriberSubjectSuffix
		envoyURL, listener := newFakeListener(t, map[string][]string{"follower": {topic}}, nil)
		listener.lacks = func(subject string) bool { return subject == lacking }

		response := dispatchRequest(t, newSubscribersHandler(t, database, envoyURL), http.MethodDelete,
			"/api/v1/issues/"+key+"/subscribers/follower", nil, "alice")
		if response.Code != http.StatusNoContent {
			t.Errorf("removing a follower of %s while the read of %s answers 404: status=%d body=%s, want 204",
				topic, lacking, response.Code, response.Body.String())
		}
		if calls := listener.unsubscribeCalls(); len(calls) != 1 || !slices.Equal(calls[0].topics, []string{topic}) {
			t.Errorf("removing a follower of %s while the read of %s answers 404 unsubscribed %+v, want that one topic", topic, lacking, calls)
		}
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
	for index, version := range []string{"v1", "v2"} {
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
			if own.Code != http.StatusNoContent || own.Body.Len() != 0 {
				t.Fatalf("the live document's own subscriber: status=%d body=%s, want 204", own.Code, own.Body.String())
			}
			listener.mu.Lock()
			remaining := slices.Clone(listener.interests[sessionA])
			listener.mu.Unlock()
			if len(remaining) != 0 {
				t.Errorf("the live document's own subscriber still has interests %v, want none", remaining)
			}
			unchanged(t, calls+1, events+2)
			if rows := countRows(t, rig.database, `
				select count(*) from events where artifact_id = $1 and type = 'subscription.removed'
				  and payload->>'session_id' = $2 and actor->>'kind' = 'session' and actor->>'id' = $2
			`, live.ID, sessionA); rows != int64(index+1) {
				t.Errorf("the own-session removal has %d completion events after %s, want one per mount", rows, version)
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
		if first := remove(); first.Code != http.StatusNoContent || replayed(first) {
			t.Fatalf("the own session's keyed removal: status=%d headers=%v body=%s, want a new 204", first.Code, first.Header(), first.Body.String())
		}
		markDeleted(t, rig.database, replayable.ID, 1)
		if again := remove(); again.Code != http.StatusNoContent || !replayed(again) {
			t.Errorf("the same removal retried once its document is deleted: status=%d headers=%v body=%s, want its saved 204",
				again.Code, again.Header(), again.Body.String())
		}
	})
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

const subscribersGolden = "testdata/subscribers-golden.json"

type subscriberRecords struct {
	handler                              http.Handler
	listener                             *fakeListener
	issue, crowded, unfollowed, document string
}

const subscriberRecordsDiffering = "PREFIX-1"

func newSubscriberRecords(t *testing.T) subscriberRecords {
	t.Helper()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	issue := createTestIssue(t, bootstrap, "TEST", "Followed issue")
	more := func(title string) string {
		t.Helper()
		created := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": title}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[struct {
			Key string `json:"key"`
		}](t, created).Key
	}
	crowded, unfollowed := more("Crowded issue"), more("Unfollowed issue")
	document := createProjectDocument(t, bootstrap, "TEST", "Followed notes", "# Followed notes\n")
	if created := dispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": "REAL", "name": "Stored project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create stored project: status=%d body=%s", created.Code, created.Body.String())
	}
	seedExec(t, database, "an issue whose stored project differs from its key prefix", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('`+subscriberRecordsDiffering+`', 'REAL', 1, 'Stored issue', '{"kind":"user","id":"alice"}', 'U')
	`)
	legacy := issueSubscriberBase(issue)
	documentTopic := documentSubscriberBase(document.Project, document.Slug) + ".>"
	envoyURL, listener := newFakeListener(t, map[string][]string{
		"legacy-exact":      {legacy + ".>"},
		"project-exact":     {"notifications.dispatch.issue.TEST." + issue + ".>"},
		"project-wide":      {"notifications.dispatch.issue.TEST.>"},
		"dispatch-wide":     {"notifications.dispatch.>"},
		"other-issue":       {"notifications.dispatch.issue.TEST-9.>", "notifications.agent.other-issue"},
		"document-exact":    {documentTopic},
		"unresponsive":      {legacy + ".>", documentTopic},
		"stopped":           {"notifications.dispatch.issue.TEST." + issue + ".>"},
		"unregistered":      {legacy, legacy + ".>"},
		"differing-project": {"notifications.dispatch.issue.REAL." + subscriberRecordsDiffering + ".>"},
	}, []map[string]any{
		{"session_id": "legacy-exact", "title": "old form", "state": envoy.StateLive, "last_seen": 1800000000006},
		{"session_id": "project-exact", "title": "project form", "state": envoy.StateLive, "last_seen": 1800000000005},
		{"session_id": "project-wide", "title": "every issue of the project", "state": envoy.StateLive, "last_seen": 1800000000004},
		{"session_id": "dispatch-wide", "title": "every event", "state": envoy.StateLive, "last_seen": 1800000000003},
		{"session_id": "other-issue", "title": "another issue", "state": envoy.StateLive, "last_seen": 1800000000002},
		{"session_id": "document-exact", "title": "the document", "state": envoy.StateLive, "last_seen": 1800000000001},
		{"session_id": "unresponsive", "title": "stalled", "state": envoy.StateUnresponsive, "last_seen": 1790000000000},
		{"session_id": "differing-project", "title": "stored project", "state": envoy.StateLive, "last_seen": 1800000000000},
		{"session_id": "idle", "title": "follows nothing", "state": envoy.StateLive, "last_seen": 1800000000007},
	})
	listener.lastSeen = map[string]int64{"stopped": 1700000500000}
	listener.stopped = map[string]bool{"stopped": true}
	return subscriberRecords{
		handler: newSubscribersHandler(t, database, envoyURL), listener: listener,
		issue: issue, crowded: crowded, unfollowed: unfollowed, document: document.ID,
	}
}

type subscriberRead struct {
	name, method, target string
}

func (records subscriberRecords) reads() []subscriberRead {
	issue := func(version, key string) string { return "/api/" + version + "/issues/" + key + "/subscribers" }
	document := func(version string) string {
		return "/api/" + version + "/artifacts/" + records.document + "/subscribers"
	}
	return []subscriberRead{
		{"GET v1 issue", http.MethodGet, issue("v1", records.issue)},
		{"GET v2 issue", http.MethodGet, issue("v2", records.issue)},
		{"GET v1 issue of another stored project", http.MethodGet, issue("v1", subscriberRecordsDiffering)},
		{"GET v2 issue of another stored project", http.MethodGet, issue("v2", subscriberRecordsDiffering)},
		{"GET v1 document", http.MethodGet, document("v1")},
		{"GET v2 document", http.MethodGet, document("v2")},
		{"DELETE v1 issue: an exact topic", http.MethodDelete, issue("v1", records.issue) + "/legacy-exact"},
		{"DELETE v2 issue: notifications.dispatch.> alone", http.MethodDelete, issue("v2", records.issue) + "/dispatch-wide"},
		{"DELETE v1 document: no matching topic", http.MethodDelete, document("v1") + "/other-issue"},
		{"DELETE v2 issue: every issue of the project alone", http.MethodDelete, issue("v2", records.issue) + "/project-wide"},
		{"DELETE v1 issue of another stored project", http.MethodDelete, issue("v1", subscriberRecordsDiffering) + "/differing-project"},
		{"DELETE v2 document: an exact topic", http.MethodDelete, document("v2") + "/document-exact"},
	}
}

type subscriberAnswer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

func readSubscribersGolden(t *testing.T) map[string]subscriberAnswer {
	t.Helper()
	raw, err := os.ReadFile(subscribersGolden)
	if err != nil {
		t.Fatalf("read %s (TestTheSubscriberAnswerIsTheSameAsBefore writes it under -update): %v", subscribersGolden, err)
	}
	var golden map[string]subscriberAnswer
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", subscribersGolden, err)
	}
	return golden
}

// The four subscriber lists (v1 and v2, issue and document) and the four removals answer, status
// and body byte for byte, as the routes answered at the base of their move onto the listener's
// filtered reads, over one set of listener records served with the filters on
// (subscriberRecords): a session that follows only every issue of the project is listed by the
// issue routes and by no document route, an issue whose stored project differs from its key's is
// read through its stored project's form, and each removal is removed, refused or not found as
// at the base.
func TestTheSubscriberAnswerIsTheSameAsBefore(t *testing.T) {
	t.Parallel()
	records := newSubscriberRecords(t)
	got := map[string]subscriberAnswer{}
	for _, read := range records.reads() {
		response := dispatchRequest(t, records.handler, read.method, read.target, nil, "alice")
		got[read.name] = subscriberAnswer{Status: response.Code, Body: response.Body.String()}
	}
	if *updateFixtures {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(got); err != nil {
			t.Fatalf("encode %s: %v", subscribersGolden, err)
		}
		if err := os.WriteFile(subscribersGolden, encoded.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", subscribersGolden, err)
		}
		return
	}
	golden := readSubscribersGolden(t)
	for _, read := range records.reads() {
		if want, answer := golden[read.name], got[read.name]; answer != want {
			t.Errorf("%s (%s %s) answers %d %q, want %d %q as at the base (%s)",
				read.name, read.method, read.target, answer.Status, answer.Body, want.Status, want.Body, subscribersGolden)
		}
	}
	if len(golden) != len(got) {
		t.Errorf("%s holds %d answers, and the test reads %d", subscribersGolden, len(golden), len(got))
	}
}

func subscriberReadRefusal(t *testing.T, line string) string {
	t.Helper()
	method, target, _ := strings.Cut(line, " ")
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("read the listener's request line %q: %v", line, err)
	}
	query := parsed.Query()
	switch {
	case method != http.MethodGet:
		return ""
	case parsed.Path == "/v1/sessions" && !query.Has("ids"):
		return "a GET /v1/sessions with no ids"
	case parsed.Path == "/v1/interests/" && !query.Has("subject"):
		return "a GET /v1/interests/ with no subject"
	case strings.HasPrefix(parsed.Path, "/v1/interests/") && !query.Has("subject"):
		return "a GET /v1/interests/{id} with no subject"
	}
	return ""
}

func sessionReadSizes(t *testing.T, lines []string) []int {
	t.Helper()
	var sizes []int
	for _, line := range lines {
		target, found := strings.CutPrefix(line, http.MethodGet+" ")
		parsed, err := url.Parse(target)
		if !found || err != nil || parsed.Path != "/v1/sessions" || !parsed.Query().Has("ids") {
			continue
		}
		sizes = append(sizes, len(strings.Split(parsed.Query().Get("ids"), ",")))
	}
	return sizes
}

// Each subscriber route asks the listener for one topic's interests and the sessions they name,
// never for the whole lists: no GET /v1/sessions without ids, no GET /v1/interests/ without subject
// and no GET /v1/interests/{id} without subject, over the four lists and the four removals of
// TestTheSubscriberAnswerIsTheSameAsBefore's records, whose removals answer as that test's golden
// holds, recorded at the base. An issue followed by 201 sessions lists all 201, read in two session
// reads of 200 ids and of 1, the listener's bound (listenerwire.MaxSessionQueryIDs), and an issue
// nobody follows lists nobody and makes no session read.
func TestTheSubscriberRouteAsksForOneTopicAndItsSessionsOnly(t *testing.T) {
	t.Parallel()
	records := newSubscriberRecords(t)
	golden := readSubscribersGolden(t)
	read := func(t *testing.T, method, target string) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		before := len(records.listener.requestLines())
		response := dispatchRequest(t, records.handler, method, target, nil, "alice")
		lines := records.listener.requestLines()[before:]
		for _, line := range lines {
			if refusal := subscriberReadRefusal(t, line); refusal != "" {
				t.Errorf("%s %s sent the listener %q, %s", method, target, line, refusal)
			}
		}
		return response, lines
	}

	for _, subscribers := range records.reads() {
		response, _ := read(t, subscribers.method, subscribers.target)
		if subscribers.method == http.MethodGet {
			if response.Code != http.StatusOK {
				t.Errorf("%s (%s): status=%d body=%s, want 200", subscribers.name, subscribers.target, response.Code, response.Body.String())
			}
			continue
		}
		want := golden[subscribers.name]
		if answer := (subscriberAnswer{Status: response.Code, Body: response.Body.String()}); answer != want {
			t.Errorf("%s (%s) answers %d %q, want %d %q as at the base (%s)",
				subscribers.name, subscribers.target, answer.Status, answer.Body, want.Status, want.Body, subscribersGolden)
		}
	}

	const crowd = listenerwire.MaxSessionQueryIDs + 1
	records.listener.mu.Lock()
	delete(records.listener.interests, "project-wide")
	delete(records.listener.interests, "dispatch-wide")
	for index := range crowd {
		session := fmt.Sprintf("crowd-%03d", index)
		records.listener.interests[session] = []string{issueSubscriberBase(records.crowded) + ".>"}
		records.listener.sessions = append(records.listener.sessions,
			map[string]any{"session_id": session, "title": session, "state": envoy.StateLive, "last_seen": 1800000000000 + int64(index)})
	}
	records.listener.mu.Unlock()
	crowded := "/api/v1/issues/" + records.crowded + "/subscribers"
	paged := "/api/v2/issues/" + records.crowded + "/subscribers?limit=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)
	for _, pages := range [][]string{{crowded}, {paged, paged + "&offset=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)}} {
		listed := map[string]bool{}
		rows := 0
		for _, target := range pages {
			response, lines := read(t, http.MethodGet, target)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			}
			var answered []subscriber
			if target == crowded {
				answered = decodeBody[[]subscriber](t, response)
			} else if onePage := decodeBody[page[subscriber]](t, response); onePage.Total != crowd {
				t.Errorf("GET %s answers a total of %d, want %d", target, onePage.Total, crowd)
			} else {
				answered = onePage.Items
			}
			for _, row := range answered {
				listed[row.SessionID] = row.Live
			}
			rows += len(answered)
			if sizes := sessionReadSizes(t, lines); !slices.Equal(sizes, []int{listenerwire.MaxSessionQueryIDs, 1}) {
				t.Errorf("GET %s read the listener's sessions in reads of %v ids, want %d and 1: %q", target, sizes, listenerwire.MaxSessionQueryIDs, lines)
			}
		}
		if rows != crowd || len(listed) != crowd || slices.Contains(slices.Collect(maps.Values(listed)), false) {
			t.Errorf("GET %s lists %d rows of %d sessions, want each of the %d live followers once", strings.Join(pages, " and "), rows, len(listed), crowd)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + records.unfollowed + "/subscribers"
		response, lines := read(t, http.MethodGet, target)
		switch {
		case response.Code != http.StatusOK:
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		case version == "v1":
			if response.Body.String() != "[]\n" {
				t.Errorf("GET %s answers %q, want []", target, response.Body.String())
			}
		default:
			if onePage := decodeBody[page[subscriber]](t, response); len(onePage.Items) != 0 || onePage.Total != 0 {
				t.Errorf("GET %s answers %+v, want no item", target, onePage)
			}
		}
		for _, line := range lines {
			if strings.HasPrefix(line, http.MethodGet+" /v1/sessions") {
				t.Errorf("GET %s, which nobody follows, sent the listener %q, want no session read", target, line)
			}
		}
	}
}
