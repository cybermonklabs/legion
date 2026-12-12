package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// fakeListener is a minimal stand-in for the Envoy listener's interests and
// sessions surface (cmd/listener/api.go), stateful enough to prove the
// unsubscribe flow round-trips through it.
type fakeListener struct {
	mu        sync.Mutex
	interests map[string][]string
	// lastSeen is the last_seen each interest row carries, as the listener answers it from its
	// session cache; a row for a session missing here carries none, as an older listener's does.
	lastSeen        map[string]int64
	sessions        []map[string]any
	calls           []unsubscribeCall
	failUnsubscribe bool
	// refuseList, when set, answers a list read (its path: /v1/interests/ or /v1/sessions) in
	// place of the rows when it returns true.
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
			// The real listener lists its interests in session id order (store.Registry.ListMatching).
			rows := make([]map[string]any, 0, len(state.interests))
			for _, id := range slices.Sorted(maps.Keys(state.interests)) {
				row := map[string]any{"session_id": id, "topics": state.interests[id], "updated_at": 1700000000000}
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
	stores := testDeps(t, database)
	deps, err := NewDeps(DepsInput{
		Store:       stores.Store,
		System:      stores.System,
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

// An agent's token reads an issue's subscribers on both versions: the deployment's shared token,
// which holds no scope, reads the list of an issue of a project it reads. Once that project is
// private and the token does not read it, the issue answers exactly as an issue that does not
// exist, on each version with its own code, and the project's owner still reads the list.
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
		{target: v1, missing: "/api/v1/issues/NONE-1/subscribers", code: apicode.NotFound.V1Name()},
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

// Both subscriber reads need the listener's interest list and its session list. Either one
// refused as refilling answers 503 ENVOY_REFILLING with the listener's Retry-After, never a
// subscriber list missing rows; any other refusal is still ENVOY_UNAVAILABLE.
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

// Unsubscribing a session needs the person scope, which the deployment's shared token, holding
// none, does not.
func TestUnsubscribeIssueSessionRejectsACredentialWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := newSubscribersHandler(t, database, "")
	key := createTestIssue(t, bootstrap, "TEST", "Issue")
	envoyURL, _ := newFakeListener(t, map[string][]string{}, nil)
	handler := newSubscribersHandler(t, database, envoyURL)

	request := httptest.NewRequest(http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token: status=%d body=%s, want 403 %s", response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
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
	// The completion runs on the unsubscribe's request context (r.Context()), under the viewer its
	// caller, alice, resolved to.
	unsubscribe := asPerson(t, served, "alice")
	completed := make(chan completion, 1)
	go func() {
		event, err := served.completeSubscriptionRemoval(unsubscribe, own, session, request.ID, actor)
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
