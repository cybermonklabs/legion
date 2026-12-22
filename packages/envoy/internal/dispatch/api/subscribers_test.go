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

// fakeListener is a minimal stand-in for the Envoy listener's interests and
// sessions surface (cmd/listener/api.go), stateful enough to prove the
// unsubscribe flow round-trips through it.
type fakeListener struct {
	mu        sync.Mutex
	interests map[string][]string
	// lastSeen is the last_seen each interest row carries, as the listener answers it from its
	// session cache; a row for a session missing here carries none, as an older listener's does.
	lastSeen map[string]int64
	// stopped names the sessions whose interest row carries the reaper's stopped mark.
	stopped         map[string]bool
	sessions        []map[string]any
	calls           []unsubscribeCall
	failUnsubscribe bool
	// filters is whether the listener serves its three filters by the listener's rule
	// (listenerTopicsMatching): GET /v1/sessions?ids= answers only the named sessions, GET
	// /v1/interests/?subject= only the rows with a matching topic, each narrowed to those topics,
	// and GET /v1/interests/{id}?subject= the row narrowed so, with no topic where none matches.
	// Off, each read is answered whole, as a listener that predates the filters answers it.
	filters bool
	// requests is each request the listener was sent, as METHOD PATH?QUERY, in the order it came.
	requests []string
	// refuseList, when set, answers a list read (its path: /v1/interests/ or /v1/sessions) in
	// place of the rows when it returns true.
	refuseList func(w http.ResponseWriter, path string) bool
}

type unsubscribeCall struct {
	sessionID string
	topics    []string
}

// listenerTopicsMatching is topics narrowed to those that deliver a message published on subject,
// in their order: the listener's rule (store.MatchingTopics), a form of the topic
// (contracts.TopicForms) as a pattern against the subject.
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
		if !ok {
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

// requestLines is each request the listener was sent, as METHOD PATH?QUERY, in the order it came.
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

// newSubscribersHandler registers a fresh API mux against database, optionally
// pointed at a fake Envoy listener. Called twice against the same database —
// once with no listener to mint an issue/document key or slug, again with a
// fake listener seeded using that now-known key — since a request needs
// deps.Envoy fixed at Register time but the issue key isn't known until after
// creating it.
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
// serves the filters. A listener that answers each read whole, as one that predates the filters
// does, answers the session read with a registered session that no interest names, so the list is
// refused 503 ENVOY_UNAVAILABLE rather than answered; the removals still answer as through the
// other.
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
							if listener.filters && (len(rows) != 5 || counts["project-only"] != 1 || counts["project-exact"] != 1 ||
								counts["legacy-only"] != 1 || counts["both"] != 1 || counts["wide"] != 1) {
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

// A subscriber whose session is no longer live is shown with the last heartbeat the listener still
// knows for it, which is later than its interest row's updated_at, and with that updated_at when
// the listener sends none. A live subscriber keeps its session's own last_seen. The list is read
// straight from the listener, so this asks the handler body with no database behind it.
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

// A subscriber list belongs to its issue's or its document's project, so every credential that
// sees the project reads it, on both versions, as the person's browser reads it: the deployment's
// shared token, which holds no scope, and a personal token holding none. A private project's issue
// and document are another matter: the person who owns the project reads their lists, and a
// credential that does not see the project - the shared token, which lists no project, and the
// person's own token listing none - is answered 404 ISSUE_NOT_FOUND or ARTIFACT_NOT_FOUND, as for
// an issue or a document that does not exist, with the listener never asked. So is an issue's
// document of that project: its owner is told 400 ARTIFACT_LINKED naming the issue, and a
// credential that does not see the project 404 ARTIFACT_NOT_FOUND, which names nothing.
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

// An agent's token reads an issue's subscribers on both versions: the deployment's shared token,
// which holds no scope, reads the list of an issue of a project it reads. Once that project is
// private and the token does not read it, the issue answers exactly as an issue that does not
// exist, 404 ISSUE_NOT_FOUND on both versions, and the project's owner still reads the list.
func TestAnAgentsTokenReadsTheSubscribersOfAnIssueOfAProjectItReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := createTestIssue(t, newSubscribersHandler(t, database, ""), "TEST", "Issue")
	envoyURL, _ := newFakeListener(t, map[string][]string{
		"listening": {"notifications.dispatch.issue." + key + ".>"},
	}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)
	v1, v2 := "/api/v1/issues/"+key+"/subscribers", "/api/v2/issues/"+key+"/subscribers"

	listed := dispatchRequestBearer(t, handler, v1)
	if listed.Code != http.StatusOK {
		t.Fatalf("GET %s under the shared token: status=%d body=%s, want 200", v1, listed.Code, listed.Body.String())
	}
	if rows := decodeBody[[]subscriber](t, listed); len(rows) != 1 || rows[0].SessionID != "listening" {
		t.Fatalf("GET %s under the shared token lists %+v, want the one session listening", v1, rows)
	}
	paged := dispatchRequestBearer(t, handler, v2)
	if paged.Code != http.StatusOK {
		t.Fatalf("GET %s under the shared token: status=%d body=%s, want 200", v2, paged.Code, paged.Body.String())
	}
	if rows := decodeBody[page[subscriber]](t, paged).Items; len(rows) != 1 || rows[0].SessionID != "listening" {
		t.Fatalf("GET %s under the shared token lists %+v, want the one session listening", v2, rows)
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = 'TEST'
	`); err != nil {
		t.Fatalf("make the issue's project private: %v", err)
	}
	for _, read := range []struct {
		target, missing string
		code            string
	}{
		{target: v1, missing: "/api/v1/issues/NONE-1/subscribers", code: apicode.IssueNotFound.V1Name()},
		{target: v2, missing: "/api/v2/issues/NONE-1/subscribers", code: apicode.IssueNotFound.Name()},
	} {
		hidden := dispatchRequestBearer(t, handler, read.target)
		absent := dispatchRequestBearer(t, handler, read.missing)
		if want := strings.ReplaceAll(absent.Body.String(), "NONE-1", key); hidden.Code != http.StatusNotFound ||
			responseCode(t, hidden) != read.code || hidden.Code != absent.Code || hidden.Body.String() != want {
			t.Fatalf("GET %s of a project the shared token cannot read: status=%d body=%s, want 404 %s as an issue that does not exist answers: status=%d body=%s",
				read.target, hidden.Code, hidden.Body.String(), read.code, absent.Code, want)
		}
		owner := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
		if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), `"session_id":"listening"`) {
			t.Fatalf("GET %s as the project's owner: status=%d body=%s, want 200 listing the session listening",
				read.target, owner.Code, owner.Body.String())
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

// Each subscriber list reads the listener's interests of its topic and then the sessions they name
// (GET /v1/sessions?ids=). Either read refused as refilling answers 503 ENVOY_REFILLING with the
// listener's Retry-After, never a subscriber list missing rows; any other refusal is still
// ENVOY_UNAVAILABLE. Where the sessions read is the one refused, the interests read before it was
// answered.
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
	// "wide" is subscribed only via a wildcard broader than either issue: removing
	// it from key1 must not also unsubscribe it from key2 or anything else.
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
			// A removal the listener takes is one unsubscribe and one request, each of the exact
			// topics; a refused one is neither.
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

// A session removes its own subscription with no scope: the deployment's shared token, which
// holds none, naming the session in actor, removes it on both versions, and the removal is recorded
// as that session. Removing another session's subscription is the person's act: the same token
// naming a session other than the path's is refused 403 OAUTH_SCOPE_REQUIRED naming the person
// scope, with nothing removed, a bearer that names no session is told so (400 ACTOR_KIND), and a
// personal token holding the person scope, sending no body, removes it as its person. An issue of
// a private project the shared token does not see answers it 404 ISSUE_NOT_FOUND before anything
// else, whichever session it names and whichever it removes, with nothing removed, while the
// project's owner removes a subscription there as before. A personal token holding the person
// scope that lists no project does not see that project either, so its removal there answers it
// the same 404 on both versions, with nothing removed.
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

	// The person's own token listing no project does not see the private project (access.Resolve:
	// a person-scope token sees what its own list lets it see, never everything its person sees),
	// so its removal there is answered as the shared token's is, 404 ISSUE_NOT_FOUND with nothing
	// removed: the sight gate holds a write to the row its path names to what its caller sees.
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

// A /api/v2 subscriber DELETE reads its optional body once, in the /api/v2 decoder: a session's own
// broker token removing that session's subscription with an empty JSON body of no stated length,
// as a client that streams its body sends it (chunked), is answered 204, on an issue and on a
// project document, and each removal reaches the listener.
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

// The completion of a subscription removal reads, under its owner's lock, whether a
// subscription.removed already answers the pending request, and appends one only where none does
// (completeSubscriptionRemoval). The test holds the issue's owner lock as another completion of the
// same request does, lets this completion queue behind it, and commits that other completion's
// subscription.removed: read under the lock, the request is answered and nothing more is appended;
// read before it, the request would be answered twice.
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

// An unsubscribe reads, under the owner's lock, whether a removal of the same topics is already
// pending, and appends its own subscription.remove_requested only where none is
// (unsubscribeSession, pendingSubscriptionRemoval). The test holds the issue's owner lock as a
// second unsubscribe of the same session does, lets this one queue behind it, and commits that
// other unsubscribe's request: read under the lock, this one takes the pending request as its own
// and the issue holds one request; read before it, the issue would hold two.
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

// subscribersGolden is the answers of the subscriber routes over subscriberRecords' listener
// records, as the routes gave them at the base of the change that moved them onto the listener's
// filtered reads (TestTheSubscriberAnswerIsTheSameAsBefore writes it under -update).
const subscribersGolden = "testdata/subscribers-golden.json"

// subscriberRecords is one set of listener records and the Dispatch server that reads them: an
// issue (TEST-1), an issue whose stored project (REAL) differs from its key's prefix (PREFIX-1), a
// project document, an issue a test fills with followers (crowded) and an issue nobody follows
// (unfollowed). The listener holds a follower of each form of TEST-1's topic (the old form, the
// project's form, every issue of the project and every Dispatch event), one of another issue, one
// of the document, one registered unresponsive, one whose row is stopped with the last heartbeat
// the listener knows, one that no registration names, one of PREFIX-1 in its stored project's
// form, and a registered session that no interest names.
type subscriberRecords struct {
	handler                              http.Handler
	listener                             *fakeListener
	issue, crowded, unfollowed, document string
}

// subscriberRecordsDiffering is the key of subscriberRecords' issue whose stored project differs
// from its key's prefix.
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

// subscriberRead is one request of a subscriber route, named by its key in subscribersGolden.
type subscriberRead struct {
	name, method, target string
}

// reads is each list route over each owner, then each removal route, in the order they run: a
// removal changes the records, so the lists read them first.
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

// subscriberAnswer is a route's answer as subscribersGolden holds it: its status and its body,
// byte for byte.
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

// subscriberReadRefusal names what is wrong with line, a request a subscriber route sent the
// listener: a session list read with no ids, or an interest read, of the list or of one session,
// with no subject. It is empty for every other line.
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

// sessionReadSizes is the number of ids each GET /v1/sessions?ids= among lines names, in order.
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

	// The sessions that follow every issue of the project and every event follow the crowded and
	// the unfollowed issue too: they leave, so the one is followed by the crowd alone and the other
	// by nobody.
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
	// /api/v2 pages at most listenerwire.MaxSessionQueryIDs rows, so it is read in two pages, each
	// of which reads the whole list of followers from the listener.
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
