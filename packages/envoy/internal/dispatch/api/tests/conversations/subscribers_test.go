//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
)

// An issue's subscribers include the sessions that follow it in its stored project's form, and
// every issue of that project, as well as the old form, on both versions, through a listener that
// serves the filters. A session that follows two broader topics and no topic of the issue is
// listed via the first of them in the listener's order. A listener that answers each read whole
// answers the session read with a registered session that no interest names, so the list is
// refused 503 ENVOY_UNAVAILABLE rather than answered; the removals still answer as through the
// other.
// If this test fails because it is brittle, delete it.
func TestPublicIssueSubscribersIncludeProjectOnlyInterests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue")
	created := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": "REAL", "name": "Stored project"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create stored project: status=%d body=%s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, database, "an issue whose stored project differs from its key prefix", `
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
			oneToken := strings.TrimSuffix(legacy, ">") + "*"
			for _, listener := range []struct {
				name    string
				filters bool
			}{{"whole", false}, {"filtered", true}} {
				t.Run(listener.name, func(t *testing.T) {
					envoyURL, state := testserver.NewFakeListener(t, map[string][]string{
						"project-only":  {broad},
						"project-exact": {project},
						"legacy-only":   {legacy},
						"both":          {legacy, project},
						"wide":          {"notifications.dispatch.>"},
						"two-broad":     {"notifications.dispatch.>", broad},
						"one-token":     {oneToken},
						"exact-and-one": {oneToken, legacy},
						"wrong-project": {"notifications.dispatch.issue." + owner.wrongProject + ".>"},
					}, []map[string]any{{"session_id": "idle", "title": "follows nothing", "state": envoy.StateLive, "last_seen": 1800000000000}})
					state.Mu.Lock()
					state.Filters = listener.filters
					state.Mu.Unlock()
					handler := testserver.NewSubscribersHandler(t, database, envoyURL)
					for _, version := range []string{"v1", "v2"} {
						t.Run(version, func(t *testing.T) {
							target := "/api/" + version + "/issues/" + owner.key + "/subscribers"
							response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
							if !listener.filters {
								if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() {
									t.Fatalf("a listener that ignores ids: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
								}
							} else if response.Code != http.StatusOK {
								t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
							}
							var rows []conversationkit.SubscriberForTest
							switch {
							case !listener.filters:
							case version == "v2":
								rows = apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response).Items
							default:
								rows = apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response)
							}
							counts := map[string]int{}
							for _, row := range rows {
								counts[row.SessionID]++
							}
							if listener.filters && (len(rows) != 8 || counts["project-only"] != 1 || counts["project-exact"] != 1 ||
								counts["legacy-only"] != 1 || counts["both"] != 1 || counts["wide"] != 1 || counts["two-broad"] != 1 ||
								counts["one-token"] != 1 || counts["exact-and-one"] != 1) {
								t.Fatalf("public subscriber audience = %#v", rows)
							}
							for _, row := range rows {
								switch row.SessionID {
								case "project-only", "wide", "two-broad", "one-token":
									via := map[string]string{
										"project-only": broad, "wide": "notifications.dispatch.>", "two-broad": "notifications.dispatch.>", "one-token": oneToken,
									}[row.SessionID]
									if row.Removable || row.Via != via {
										t.Errorf("subscriber with no exact topic = %#v, want non-removable via %q", row, via)
									}
								case "project-exact", "legacy-only", "both", "exact-and-one":
									if !row.Removable || row.Via != "" {
										t.Errorf("issue-specific subscriber = %#v, want removable", row)
									}
								}
								if row.SessionID == "both" && !slices.Equal(row.Topics, []string{legacy, project}) {
									t.Errorf("dual-form subscriber topics = %v, want both registered forms", row.Topics)
								}
							}
							refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+owner.key+"/subscribers/project-only", nil, "alice")
							if refused.Code != http.StatusConflict {
								t.Fatalf("remove project-wide subscription: status=%d body=%s", refused.Code, refused.Body.String())
							}
							removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+owner.key+"/subscribers/project-exact", nil, "alice")
							if removed.Code != http.StatusAccepted {
								t.Fatalf("remove exact project subscription: status=%d body=%s", removed.Code, removed.Body.String())
							}
							calls := state.UnsubscribeCalls()
							if len(calls) == 0 || calls[len(calls)-1].SessionID != "project-exact" || !slices.Equal(calls[len(calls)-1].Topics, []string{project}) {
								t.Fatalf("exact project unsubscribe calls = %#v", calls)
							}
							state.Mu.Lock()
							state.Interests["project-exact"] = []string{project}
							state.Mu.Unlock()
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
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"live":       {topic},
		"known_dead": {topic},
		"lost_dead":  {topic},
	}, []map[string]any{
		{"session_id": "live", "title": "planner", "last_seen": 1800000000000},
	})
	listener.LastSeen = map[string]int64{"live": 1700000100000, "known_dead": 1700000200000}
	s := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Envoy: envoy.New(envoyURL)}})

	response := httptest.NewRecorder()
	rows, ok := api.ServerSubscribersOfForTest(s, response, httptest.NewRequest(http.MethodGet, "/api/v1/issues/TEST-1/subscribers", nil), issues.IssueSubjectsForTest("", "TEST-1")...)
	if !ok {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	got := make(map[string]conversationkit.SubscriberForTest, len(rows))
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
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue")
	hiddenKey := testserver.CreateTestIssue(t, bootstrap, "HIDE", "Hidden issue")
	hiddenDocument := testserver.CreateProjectDocument(t, bootstrap, "HIDE", "Hidden notes", "# Hidden notes\n")
	hiddenIssueDocument := apitest.UploadDocument(t, bootstrap, "/api/v1/issues/"+hiddenKey, "notes.md", "# Notes\n").Artifact.ID
	apitest.SeedExec(t, database, "the second project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	apitest.SeedSession(t, database, "planner", "TEST")
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"planner": {
			contracts.LegacyDispatchIssueSubject(key, ">"), contracts.LegacyDispatchIssueSubject(hiddenKey, ">"),
			contracts.DispatchDocumentSubject(hiddenDocument.Project, hiddenDocument.Slug, ">"),
		},
	}, nil)
	handler := testserver.NewSubscribersHandler(t, database, envoyURL)
	contract := testserver.NewTourContract(t)
	issueList := testserver.TableRoute(t, "GET /api/v2/issues/{key}/subscribers")
	documentList := testserver.TableRoute(t, "GET /api/v2/artifacts/{id}/subscribers")
	hold := func(target string, response *httptest.ResponseRecorder) {
		t.Helper()
		switch {
		case strings.HasPrefix(target, "/api/v2/issues/"):
			contract.HoldStatusOrDefault(t, issueList, response)
		case strings.HasPrefix(target, "/api/v2/artifacts/"):
			contract.HoldStatusOrDefault(t, documentList, response)
		}
	}
	sessionsOf := func(t *testing.T, response *httptest.ResponseRecorder, v2 bool) []string {
		t.Helper()
		rows := []conversationkit.SubscriberForTest(nil)
		if v2 {
			rows = apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response).Items
		} else {
			rows = apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response)
		}
		sessions := make([]string, 0, len(rows))
		for _, row := range rows {
			sessions = append(sessions, row.SessionID)
		}
		return sessions
	}
	scopeless := testserver.PersonalTokenHolding(t, database)

	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + key + "/subscribers"
		v2 := version == "v2"
		browser := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		hold(target, browser)
		if browser.Code != http.StatusOK || !slices.Equal(sessionsOf(t, browser, v2), []string{"planner"}) {
			t.Fatalf("the browser reads %s: status=%d body=%s, want 200 listing planner", target, browser.Code, browser.Body.String())
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token holding no scope": scopeless} {
			read := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
			hold(target, read)
			if read.Code != http.StatusOK || read.Body.String() != browser.Body.String() || !slices.Equal(sessionsOf(t, read, v2), []string{"planner"}) {
				t.Fatalf("%s reads %s: status=%d body=%s, want 200 with the browser's answer %s",
					name, target, read.Code, read.Body.String(), browser.Body.String())
			}
		}
	}

	listReads := 0
	listener.Mu.Lock()
	listener.RefuseList = func(http.ResponseWriter, string) bool {
		listReads++
		return false
	}
	listener.Mu.Unlock()
	readsSoFar := func() int {
		listener.Mu.Lock()
		defer listener.Mu.Unlock()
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
		owner := apitest.DispatchRequest(t, handler, http.MethodGet, hidden.target, nil, "alice")
		hold(hidden.target, owner)
		if owner.Code != http.StatusOK || !slices.Equal(sessionsOf(t, owner, strings.HasPrefix(hidden.target, "/api/v2/")), []string{"planner"}) {
			t.Fatalf("the private project's owner reads %s: status=%d body=%s, want 200 listing planner",
				hidden.target, owner.Code, owner.Body.String())
		}
		code := hidden.code.Name()
		missing := apitest.AgentRequest(t, handler, http.MethodGet, hidden.missing, nil, "agent-token")
		hold(hidden.missing, missing)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, missing); missing.Code != http.StatusNotFound || refusal.Code != code {
			t.Fatalf("the shared token reads %s: status=%d body=%s, want 404 %s", hidden.missing, missing.Code, missing.Body.String(), code)
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token listing no project": scopeless} {
			before := readsSoFar()
			refused := apitest.AgentRequest(t, handler, http.MethodGet, hidden.target, nil, token)
			hold(hidden.target, refused)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusNotFound || refusal.Code != code {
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
		owner := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		hold(target, owner)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, owner); owner.Code != http.StatusBadRequest || refusal.Code != apicode.ArtifactLinked.Name() {
			t.Fatalf("the private project's owner reads %s: status=%d body=%s, want 400 ARTIFACT_LINKED", target, owner.Code, owner.Body.String())
		}
		for name, token := range map[string]string{"the shared token": "agent-token", "a personal token listing no project": scopeless} {
			refused := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
			hold(target, refused)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusNotFound || refusal.Code != apicode.ArtifactNotFound.Name() ||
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
	handler := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestListSubscribersReportsARefillingListenerAsRefilling(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue")
	document := testserver.CreateProjectDocument(t, bootstrap, "TEST", "Design notes", "# Design notes\n")
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"planner": {"notifications.dispatch.issue." + key + ".>"},
		"writer":  {"notifications.dispatch.document." + document.Project + "." + document.Slug + ".>"},
	}, []map[string]any{{"session_id": "planner", "title": "planner", "last_seen": 200}})
	handler := testserver.NewSubscribersHandler(t, database, envoyURL)
	refuse := func(path string, answer func(http.ResponseWriter)) {
		listener.Mu.Lock()
		defer listener.Mu.Unlock()
		listener.RefuseList = func(w http.ResponseWriter, read string) bool {
			if read != path {
				return false
			}
			answer(w)
			return true
		}
	}
	refilling := func(w http.ResponseWriter) { testserver.AnswerListRefilling(w, "7") }
	plain := func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) }
	read := func(route string) (*httptest.ResponseRecorder, []string) {
		before := len(listener.RequestLines())
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
		return response, listener.RequestLines()[before:]
	}

	for _, route := range []string{
		"/api/v1/issues/" + key + "/subscribers", "/api/v2/issues/" + key + "/subscribers",
		"/api/v1/artifacts/" + document.ID + "/subscribers", "/api/v2/artifacts/" + document.ID + "/subscribers",
	} {
		for _, path := range []string{"/v1/interests/", "/v1/sessions"} {
			refuse(path, refilling)
			response, refillingLines := read(route)
			pattern := strings.ReplaceAll(strings.ReplaceAll(route, key, "{key}"), document.ID, "{id}")
			testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), pattern, response, "7")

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

// TestASubscribersListIsLoggedAsAFaultUnlessItsClientLeft holds the listener's answer to two lists of an issue's
// subscribers. Both are answered 503. The line of the client that left says 499, with no warning about the listener. The
// one that waits gets the listener's own failure, which is a server fault with one warning.
func TestASubscribersListIsLoggedAsAFaultUnlessItsClientLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := testserver.CreateTestIssue(t, testserver.NewSubscribersHandler(t, database, ""), "TEST", "Issue")
	for _, client := range []struct {
		name             string
		leaves           bool
		status           int
		closed, warnings int
	}{
		{"its client left", true, accesslog.StatusClientClosed, 1, 0},
		{"its client waits", false, http.StatusServiceUnavailable, 0, 1},
	} {
		t.Run(client.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			held, release := apitest.HeldUntilReleased(t)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				<-held
				http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			}))
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			var logs logtest.Buffer
			mux := http.NewServeMux()
			api.RegisterForTest(mux, t.Context(), core.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Envoy: envoy.New(listener.URL),
				Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/subscribers", nil, "alice").WithContext(ctx)
			response, answered := httptest.NewRecorder(), make(chan struct{})
			go func() {
				defer close(answered)
				mux.ServeHTTP(response, request)
			}()
			apitest.AwaitCalls(t, &calls, 1)
			if client.leaves {
				leave()
			} else {
				release()
			}
			testwait.Receive(t, "the list to answer", answered)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() {
				t.Errorf("the list answers %d %s, want 503 ENVOY_UNAVAILABLE", response.Code, response.Body.String())
			}
			lines := accesslogtest.Lines(logs.String())
			if len(lines) != 1 || accesslogtest.Field(lines[0], "status") != strconv.Itoa(client.status) {
				t.Errorf("the list wrote the request lines %q, want one with status=%d", lines, client.status)
			}
			closed, warnings := strings.Count(logs.String(), apitest.ClosedByClientLine), strings.Count(logs.String(), "level=WARN ")
			if closed != client.closed || warnings != client.warnings {
				t.Errorf("the list wrote %d lines of a closed request and %d warnings, want %d and %d:\n%s", closed, warnings, client.closed, client.warnings, logs.String())
			}
		})
	}
}

type unsubscribePlace struct {
	name, path, removePath string
	own                    core.OwnerForTest
	topic, second, broader string
	list, removal          core.ApiRouteForTest
}

type unsubscribeRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	listener *apitest.FakeListener
	contract *testserver.TourContract
	places   []unsubscribePlace
	removals []unsubscribePlace
}

func newUnsubscribeRig(t *testing.T, options testserver.TestServerOptions) unsubscribeRig {
	t.Helper()
	var rig unsubscribeRig
	options.EnvoyURL, rig.listener = testserver.NewFakeListener(t, nil, nil)
	rig.handler, rig.database, rig.deps = testserver.NewTestServer(t, options)
	key := testserver.CreateTestIssue(t, rig.handler, "TEST", "Issue")
	rig.contract = testserver.NewTourContract(t)
	rig.places = unsubscribePlaces(t, key, testserver.CreateProjectDocument(t, rig.handler, "TEST", "Design notes", "# Design notes\n"))
	for _, name := range []string{"v2 issue", "v2 document"} {
		at := slices.IndexFunc(rig.places, func(place unsubscribePlace) bool { return place.name == name })
		if at < 0 {
			t.Fatalf("the rig holds no place %q to unsubscribe a session from: %+v", name, rig.places)
		}
		rig.removals = append(rig.removals, rig.places[at])
	}
	return rig
}

func unsubscribePlaces(t *testing.T, key string, document model.Artifact) []unsubscribePlace {
	t.Helper()
	documentTopic := contracts.DispatchDocumentSubject(document.Project, document.Slug, ">")
	var places []unsubscribePlace
	for _, version := range []string{"v1", "v2"} {
		issue, documents := "/issues/"+key+"/subscribers", "/artifacts/"+document.ID+"/subscribers"
		places = append(places, unsubscribePlace{
			name: version + " issue", path: "/api/" + version + issue, removePath: "/api/v2" + issue, own: core.IssueOwnerForTest(key),
			topic: contracts.LegacyDispatchIssueSubject(key, ">"), second: "notifications.dispatch.issue." + document.Project + "." + key + ".>",
			broader: "notifications.dispatch.issue." + document.Project + ".>",
			list:    testserver.TableRoute(t, "GET /api/"+version+"/issues/{key}/subscribers"),
			removal: testserver.TableRoute(t, "DELETE /api/v2/issues/{key}/subscribers/{session_id}"),
		}, unsubscribePlace{
			name: version + " document", path: "/api/" + version + documents, removePath: "/api/v2" + documents,
			own: core.DocumentOwnerForTest(document.ID), topic: documentTopic, second: strings.TrimSuffix(documentTopic, ".>"),
			broader: "notifications.dispatch.document." + document.Project + ".>",
			list:    testserver.TableRoute(t, "GET /api/"+version+"/artifacts/{id}/subscribers"),
			removal: testserver.TableRoute(t, "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"),
		})
	}
	return places
}

func (rig unsubscribeRig) Follow(session string, topics ...string) {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	rig.listener.Interests[session] = topics
}

func (rig unsubscribeRig) follows(session string) []string {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	return slices.Clone(rig.listener.Interests[session])
}

func (rig unsubscribeRig) register(session, title string, lastSeen int64) {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	entry := map[string]any{
		"session_id": session, "title": title, "state": envoy.StateLive, "last_seen": lastSeen,
	}
	if at := slices.IndexFunc(rig.listener.Sessions, func(held map[string]any) bool { return held["session_id"] == session }); at >= 0 {
		rig.listener.Sessions[at] = entry
		return
	}
	rig.listener.Sessions = append(rig.listener.Sessions, entry)
}

func (rig unsubscribeRig) attempts() int {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	return rig.listener.Attempts
}

func (rig unsubscribeRig) Asked() int {
	return rig.attempts() + len(rig.listener.IDsReadUnder("/v1/interests/"))
}

func (rig unsubscribeRig) press(t *testing.T, place unsubscribePlace, session string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodDelete, place.removePath+"/"+session, nil, "alice")
}

func (rig unsubscribeRig) Rows(t *testing.T, place unsubscribePlace) []conversationkit.SubscriberForTest {
	t.Helper()
	return rig.rowsAs(t, place, "alice")
}

func (rig unsubscribeRig) rowsAs(t *testing.T, place unsubscribePlace, reader string) []conversationkit.SubscriberForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, place.path, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("list the subscribers of the %s: status=%d body=%s", place.name, response.Code, response.Body.String())
	}
	if strings.HasPrefix(place.path, "/api/v2/") {
		rig.contract.Hold(t, place.list, response)
		return apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response).Items
	}
	return apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response)
}

func (rig unsubscribeRig) rowsOf(t *testing.T, place unsubscribePlace, session string) []conversationkit.SubscriberForTest {
	t.Helper()
	return slices.DeleteFunc(rig.Rows(t, place), func(row conversationkit.SubscriberForTest) bool { return row.SessionID != session })
}

type subscriptionEvent struct {
	ID      int64
	Type    string
	Payload map[string]any
}

func (rig unsubscribeRig) Stored(t *testing.T, place unsubscribePlace, session string) []subscriptionEvent {
	t.Helper()
	column, value, err := core.SubscriptionOwnerColumnForTest(place.own)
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
	stored := rig.Stored(t, place, session)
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

func (rig unsubscribeRig) requireUnsubscribeTaken(t *testing.T, what string, place unsubscribePlace, session string, response *httptest.ResponseRecorder, extraMembers ...string) {
	t.Helper()
	named := apitest.RequestNamedBy(t, what, response, extraMembers...)
	rig.contract.Hold(t, place.removal, response)
	stored := rig.Stored(t, place, session)
	if len(stored) == 0 || stored[len(stored)-1].ID != named {
		t.Fatalf("%s: the answer names event %d, want the newest request of %s on the %s: %+v", what, named, session, place.name, stored)
	}
}

func TestAnUnsubscribeStoresOneRequestAndTheListKeepsTheSessionMarked(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	feed, stopFeed := rig.deps.Events.Subscribe()
	defer stopFeed()
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_pressed_%d", index)
			rig.register(session, "planner", 200)
			rig.Follow(session, place.topic, "notifications.agent."+session)

			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))

			request := rig.requireRequests(t, place, session, []string{place.topic})[0]
			calls := rig.listener.UnsubscribeCalls()
			if len(calls) != index+1 || calls[index].SessionID != session || !slices.Equal(calls[index].Topics, []string{place.topic}) {
				t.Fatalf("listener unsubscribe calls = %#v, want one more, of %s from %s", calls, session, place.topic)
			}
			if left := rig.follows(session); !slices.Equal(left, []string{"notifications.agent." + session}) {
				t.Fatalf("the listener's record holds %v, want only the session's own subject", left)
			}
			want := []conversationkit.SubscriberForTest{{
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

func TestAPersonCanRequestOnlyTheNamedGitHubPullRequestFollows(t *testing.T) {
	t.Parallel()
	tokens := ciphertokentest.NewStubBroker(t)
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, tokens)})
	place := rig.removals[0]
	session := apitest.BrokerTestSession
	rig.register(session, "Pull request follower", 200)
	const prefix = "notifications.github.example.widgets."
	removed := []string{
		prefix + "pr.12", prefix + "pr.12.>",
		prefix + "pr_workflow.12", prefix + "pr_workflow.12.*.completed", prefix + "pr_workflow.12.>",
		prefix + "stream.12", prefix + "stream.12.>",
	}
	requested := append(slices.Clone(removed), prefix+"stream.12.events")
	kept := []string{prefix + "pr.13.checks", prefix + "pr.>", place.topic}
	rig.Follow(session, append(slices.Clone(kept), removed...)...)
	personToken := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	path := place.removePath + "/" + session + "/github-unsubscribe"
	body := map[string]any{"topics": append(slices.Clone(requested), removed[0])}
	const requestKey = "github-pr-follows"
	remove := func(token string, payload map[string]any) *httptest.ResponseRecorder {
		return apitest.TokenRequest(t, rig.handler, http.MethodPost, path, payload, token, requestKey)
	}
	taken := remove(personToken, body)
	if taken.Code != http.StatusAccepted {
		t.Fatalf("request to remove named PR follows: %d %s, want 202", taken.Code, taken.Body.String())
	}
	rig.listener.Mu.Lock()
	subjects := slices.Clone(rig.listener.InterestSubjects)
	rig.listener.Mu.Unlock()
	if len(subjects) != 0 {
		t.Errorf("listener received per-topic interest reads: %q", subjects)
	}
	answer := apitest.DecodeBody[struct {
		Topics []string `json:"topics"`
	}](t, taken)
	if !slices.Equal(answer.Topics, requested) {
		t.Errorf("accepted topics = %v, want %v", answer.Topics, requested)
	}
	place.removal = testserver.TableRoute(t, "POST /api/v2/issues/{key}/subscribers/{session_id}/github-unsubscribe")
	rig.requireUnsubscribeTaken(t, "remove named PR follows", place, session, taken, "topics")
	stored := rig.Stored(t, place, session)
	if len(stored) != 1 {
		t.Fatalf("stored %d unsubscribe events, want one", len(stored))
	}
	request := stored[0]
	wantTopics := make([]any, len(requested))
	for i, topic := range requested {
		wantTopics[i] = topic
	}
	by, _ := request.Payload["by"].(map[string]any)
	if request.Type != "subscription.remove_requested" || by["kind"] != "user" || by["id"] != "alice" ||
		by["proven"] != true || !reflect.DeepEqual(request.Payload["topics"], wantTopics) {
		t.Fatalf("stored event = %s %v, want Alice's request for %v", request.Type, request.Payload, requested)
	}
	if got := rig.follows(session); !slices.Equal(got, kept) {
		t.Fatalf("topics after the listener removed the requested ones = %v, want %v", got, kept)
	}
	if rows := rig.rowsOf(t, place, session); len(rows) != 1 || rows[0].UnsubscribeRequested {
		t.Fatalf("a GitHub removal changes the issue subscriber row: %+v", rows)
	}

	repeated := remove(personToken, body)
	if repeated.Code != http.StatusAccepted || apitest.RequestNamedBy(t, "replay", repeated, "topics") != request.ID || rig.attempts() != 2 {
		t.Fatalf("replayed request = %d %s with %d listener writes, want 202 and two listener writes", repeated.Code, repeated.Body.String(), rig.attempts())
	}
	if topics := apitest.DecodeBody[struct {
		Topics []string `json:"topics"`
	}](t, repeated).Topics; !slices.Equal(topics, requested) {
		t.Errorf("replayed topics = %v, want %v", topics, requested)
	}
	rig.listener.Mu.Lock()
	listenerCalls := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	reused := remove(personToken, map[string]any{"topics": []string{requested[0]}})
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, reused); reused.Code != http.StatusUnprocessableEntity || refusal.Code != apicode.KeyReused.Name() {
		t.Fatalf("reuse with different topics: %d %s, want 422 KEY_REUSED", reused.Code, reused.Body.String())
	}
	rig.listener.Mu.Lock()
	callsAfterReuse := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	if callsAfterReuse != listenerCalls {
		t.Fatalf("reuse with different topics sent %d more listener calls", callsAfterReuse-listenerCalls)
	}
	for _, invalid := range [][]string{
		nil, {}, {prefix + "pr.*.checks"}, {prefix + "pr.0"}, {prefix + "pr.12.>.checks"},
		{prefix + "pr.12..checks"}, {prefix + "pr.12.chec ks"},
		{"notifications.github.*.widgets.pr.12"}, {prefix + "pr.12", place.topic},
	} {
		refused := apitest.TokenRequest(t, rig.handler, http.MethodPost, path, map[string]any{"topics": invalid}, personToken, "")
		if refused.Code != http.StatusBadRequest {
			t.Errorf("topics %v: status = %d %s, want 400", invalid, refused.Code, refused.Body.String())
		}
	}
	missingTopics := apitest.TokenRequest(t, rig.handler, http.MethodPost, path, map[string]any{}, personToken, "")
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, missingTopics); missingTopics.Code != http.StatusBadRequest || refusal.Code != apicode.InvalidBody.Name() {
		t.Errorf("missing topics: %d %s, want 400 INVALID_BODY", missingTopics.Code, missingTopics.Body.String())
	}
	caller := testserver.NewBrokerCaller(t)
	const sessionToken = "unsubscribe-pr-session-token"
	credential := apitest.LiveNamedToken(caller.Jkt)
	credential.Projects = []string{"TEST"}
	tokens.Says(sessionToken, credential)
	sendAsSession := func(method, target string, payload any) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, caller.Presenting(t, method, target, sessionToken, payload))
		return response
	}
	denied := sendAsSession(http.MethodPost, path, body)
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, denied); denied.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.Name() {
		t.Fatalf("a session-only credential requested GitHub removals: %d %s, want 403 OAUTH_SCOPE_REQUIRED", denied.Code, denied.Body.String())
	}
	if got := rig.Stored(t, place, session); len(got) != 1 || rig.attempts() != 2 {
		t.Fatalf("refusals left %d events and %d listener writes, want one event and two listener writes", len(got), rig.attempts())
	}
	list := "/api/v2/agents/" + session + "/unsubscribe-requests"
	response := sendAsSession(http.MethodGet, list, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("open requests: %d %s", response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, response)
	eventID := fmt.Sprintf("dispatch-%d", request.ID)
	if len(page.Items) != 1 || page.Items[0].EventID != eventID || !slices.Equal(page.Items[0].Topics, requested) {
		t.Fatalf("open requests = %+v, want %s with %v", page.Items, eventID, requested)
	}
	report := sendAsSession(http.MethodPut, list+"/"+eventID+"/report", nil)
	if report.Code != http.StatusNoContent {
		t.Fatalf("report: %d %s", report.Code, report.Body.String())
	}
	after := sendAsSession(http.MethodGet, list, nil)
	if got := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, after); after.Code != http.StatusOK || len(got.Items) != 0 {
		t.Fatalf("open requests after reporting: %d %s", after.Code, after.Body.String())
	}
	if repeated := remove(personToken, body); apitest.RequestNamedBy(t, "replay after report", repeated, "topics") != request.ID || rig.attempts() != 2 {
		t.Fatalf("replay after report = %d %s with %d listener writes, want the original request and no additional listener writes", repeated.Code, repeated.Body.String(), rig.attempts())
	}

	apitest.SeedExec(t, rig.database, "the session now acts for Bob",
		`insert into session_owners (session_id, login) values ($1, 'bob')`, session)
	fresh := apitest.TokenRequest(t, rig.handler, http.MethodPost, path, body, personToken, "github-pr-follows-fresh")
	apitest.RequireSessionOfAnotherPersonRefused(t, "a new request after ownership changed", fresh)
	apitest.RequireSessionOfAnotherPersonRefused(t, "a repeated request after ownership changed", remove(personToken, body))
	if got := rig.Stored(t, place, session); len(got) != 2 || rig.attempts() != 2 {
		t.Fatalf("ownership refusals left %d events and %d listener writes, want two events and two listener writes", len(got), rig.attempts())
	}

	daemon := core.LegionDaemonSessionPrefix + "TEST"
	rig.register(daemon, "A daemon", 200)
	rig.listener.Mu.Lock()
	before := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	for _, id := range []string{daemon, core.LegionDaemonSessionPrefix + "MISSING"} {
		target := place.removePath + "/" + id + "/github-unsubscribe"
		refused := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, body, personToken, "")
		apitest.WantAccess(t, "personal token names a daemon", refused, http.StatusForbidden, apicode.ActorSessionMismatch)
	}
	rig.listener.Mu.Lock()
	afterLookup := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	if afterLookup != before {
		t.Errorf("daemon refusals made %d listener calls, want none", afterLookup-before)
	}
}

func TestGitHubUnsubscribeRemovesOnlyTheTargetSessionsRegistryTopics(t *testing.T) {
	t.Parallel()
	const session, other = "ses_github_target", "ses_github_other"
	const prefix = "notifications.github.example.widgets."
	ends := []string{prefix + "pr.12", prefix + "pr.12.>"}
	requested := append(slices.Clone(ends), prefix+"pr.12.checks")
	const kept = prefix + "pr.13.checks"
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := envoy.New(server.URL, envoy.WithAccountTokenFile(server.AccountTokenFile(t)))
	directories := map[string]envoy.Directory{
		"HTTP": client,
		"NATS": envoy.NewDirect(client, server.DispatchSessions(t), nil),
	}
	for name, directory := range directories {
		t.Run(name, func(t *testing.T) {
			targetID, otherID := session+strings.ToLower(name), other+strings.ToLower(name)
			for _, id := range []string{targetID, otherID} {
				server.RegisterRequest(t, listenerwire.SubscribeRequest{
					SessionID: id, Dir: "/work/" + id, Title: id, Topics: append(slices.Clone(ends), kept),
				})
			}
			observed := &askedDirectory{Directory: directory}
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{
				EnvoyDirectory: func(*envoy.Client) envoy.Directory { return observed },
			})
			place := rig.removals[0]
			body := map[string]any{"topics": requested}
			remove := func(id string) *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodPost, place.removePath+"/"+id+"/github-unsubscribe", body, "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, "github-registry-"+strings.ReplaceAll(id, "~", "-"))
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				return response
			}
			response := remove(targetID)
			apitest.WantStatus(t, "remove pull request follows", response, http.StatusAccepted)
			if got := apitest.DecodeBody[struct {
				Topics []string `json:"topics"`
			}](t, response).Topics; !slices.Equal(got, requested) {
				t.Errorf("accepted topics = %v, want %v", got, requested)
			}
			rig.requireRequests(t, place, targetID, requested)
			for id, want := range map[string][]string{targetID: {kept}, otherID: append(slices.Clone(ends), kept)} {
				row, err := client.Interest(t.Context(), id, "")
				github := slices.DeleteFunc(row.Topics, func(topic string) bool { return !strings.HasPrefix(topic, prefix) })
				if err != nil || !slices.Equal(slices.Sorted(slices.Values(github)), want) {
					t.Errorf("registry row of %s = %v, %v, want %v", id, row.Topics, err, want)
				}
			}
			if rows := rig.rowsOf(t, place, targetID); len(rows) != 0 {
				t.Errorf("a GitHub-only unsubscribe made an issue subscriber row: %+v", rows)
			}
			apitest.WantStatus(t, "create a project", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]string{"key": "HIDDEN", "name": "Hidden"}, "bob"), http.StatusCreated)
			apitest.SeedExec(t, rig.database, "make the followed session private", `
				update projects set owner = 'bob', visibility = 'private' where key = 'HIDDEN';
				insert into session_projects_filled default values`)
			apitest.SeedExec(t, rig.database, "move the followed session into the private project",
				`insert into session_projects (session_id, project_key) values ($1, 'HIDDEN')`, targetID)
			hidden, missing := remove(targetID), remove("ses_never_registered")
			if got := apitest.DecodeBody[apitest.RefusalAnswer](t, hidden); hidden.Code != http.StatusNotFound || got.Code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("hidden replay = %d %s, want 404 SUBSCRIBER_NOT_FOUND", hidden.Code, hidden.Body.String())
			}
			if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
				t.Errorf("hidden replay = %d %s, missing session = %d %s", hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
			alias := remove(contracts.TaskSubagentPrefix + targetID + "~1")
			if alias.Code != missing.Code || alias.Body.String() != missing.Body.String() {
				t.Errorf("task subagent alias = %d %s, missing session = %d %s", alias.Code, alias.Body.String(), missing.Code, missing.Body.String())
			}
			if len(observed.askers) != 1 {
				t.Errorf("listener removal calls = %d, want one after the first accepted request", len(observed.askers))
			}
			rig.requireRequests(t, place, targetID, requested)
		})
	}
	server.Stop(t)
	for name, directory := range directories {
		t.Run(name+" listener unavailable", func(t *testing.T) {
			observed := &askedDirectory{Directory: directory}
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{
				EnvoyDirectory: func(*envoy.Client) envoy.Directory { return observed },
			})
			place := rig.removals[0]
			targetID := session + strings.ToLower(name)
			target := place.removePath + "/" + targetID + "/github-unsubscribe"
			response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, target, map[string]any{"topics": requested}, "alice")
			apitest.WantAccess(t, "listener lookup after stopping the listener", response, http.StatusServiceUnavailable, apicode.EnvoyUnavailable)
			if stored := rig.Stored(t, place, targetID); len(stored) != 0 || len(observed.askers) != 0 {
				t.Fatalf("failed lookups left %d events and %d listener removal calls, want none", len(stored), len(observed.askers))
			}
		})
	}
}

func TestGitHubUnsubscribeRemovesATopicInALargeHTTPBatch(t *testing.T) {
	t.Parallel()
	const session, prefix = "ses_github_large_batch", "notifications.github.example.widgets.pr.13."
	const following = prefix + "checks"
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := envoy.New(server.URL, envoy.WithAccountTokenFile(server.AccountTokenFile(t)))
	server.RegisterRequest(t, listenerwire.SubscribeRequest{SessionID: session, Dir: "/work/" + session, Title: session, Topics: []string{following}})
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{EnvoyDirectory: func(*envoy.Client) envoy.Directory { return client }})
	place := rig.removals[0]
	suffix := strings.Repeat("&", contracts.SubjectMaxBytes-len(prefix)-3)
	topics := make([]string, 0, 191)
	for index := range 190 {
		topics = append(topics, fmt.Sprintf("%s%03d%s", prefix, index, suffix))
	}
	topics = append(topics, following)
	var body strings.Builder
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{"topics": topics}); err != nil {
		t.Fatal(err)
	}
	target := place.removePath + "/" + session + "/github-unsubscribe"
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body.String()))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, "github-large-batch")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("unsubscribe request = %d, want 202", response.Code)
	}
	rig.requireRequests(t, place, session, topics)
	row, err := client.Interest(t.Context(), session, "")
	if err != nil || slices.Contains(row.Topics, following) {
		t.Fatalf("registry topics %v, %v, want %q removed", row.Topics, err, following)
	}
}

// A session follows the topic of an open request again after the request's removal failed, and the
// listener's registration time of the session moves. The test sets the request's time from that
// registration time: where it is the allowance after the later registration, the replay keeps the
// follow, and where it is a millisecond past that, the replay removes the topic.
func TestGitHubUnsubscribeReplayJudgesTheListenersRegistrationTime(t *testing.T) {
	t.Parallel()
	const prefix = "notifications.github.example.widgets."
	const topic, kept = prefix + "pr.12.checks", prefix + "pr.13.checks"
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := envoy.New(server.URL, envoy.WithAccountTokenFile(server.AccountTokenFile(t)))
	directories := map[string]envoy.Directory{
		"HTTP": client,
		"NATS": envoy.NewDirect(client, server.DispatchSessions(t), nil),
	}
	for name, directory := range directories {
		t.Run(name, func(t *testing.T) {
			session := "ses_github_refollow_" + strings.ToLower(name)
			register := func(what string) time.Time {
				t.Helper()
				server.RegisterRequest(t, listenerwire.SubscribeRequest{
					SessionID: session, Dir: "/work/" + session, Title: session, Topics: []string{topic, kept},
				})
				seen, err := directory.KnownSessionLastSeen(t.Context(), session)
				if err != nil || seen.IsZero() {
					t.Fatalf("the registration time of %s %s = %v, %v, want a time", session, what, seen, err)
				}
				return seen
			}
			requireFollows := func(what string, want ...string) {
				t.Helper()
				row, err := client.Interest(t.Context(), session, "")
				github := slices.DeleteFunc(slices.Clone(row.Topics), func(topic string) bool { return !strings.HasPrefix(topic, prefix) })
				if err != nil || !slices.Equal(slices.Sorted(slices.Values(github)), want) {
					t.Fatalf("registry row of %s %s = %v, %v, want %v", session, what, row.Topics, err, want)
				}
			}
			followed := register("before the request")
			observed := &askedDirectory{Directory: directory, refused: 1}
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{
				EnvoyDirectory: func(*envoy.Client) envoy.Directory { return observed },
			})
			place := rig.removals[0]
			key := "github-refollow-" + strings.ToLower(name)
			remove := func() *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodPost, place.removePath+"/"+session+"/github-unsubscribe",
					map[string]any{"topics": []string{topic}}, "alice")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				return response
			}
			id := apitest.RequestNamedBy(t, "the request", remove(), "topics")
			requireFollows("after the refused removal", topic, kept)
			refollowed := register("after the request")
			for !refollowed.After(followed) {
				refollowed = register("after the request")
			}
			requestAt := func(at time.Time) {
				t.Helper()
				apitest.SeedExec(t, rig.database, "set the time of the request", `update events set created_at = $1 where id = $2`, at, id)
			}
			allowance := conversationkit.RegisteredAfterAllowanceForTest
			requestAt(refollowed.Add(allowance))
			apitest.LoseAnswer(t, rig.database, key)
			if named := apitest.RequestNamedBy(t, "a replay after a restart between the commit and the answer", remove(), "topics"); named != id {
				t.Fatalf("the replay after a restart names event %d, want %d", named, id)
			}
			requireFollows("after a replay within the allowance of the later registration", topic, kept)
			if len(observed.askers) != 1 {
				t.Fatalf("listener removal calls = %d after the replay, want only the refused one", len(observed.askers))
			}
			requestAt(refollowed.Add(allowance + time.Millisecond))
			if named := apitest.RequestNamedBy(t, "a replay of the stored answer", remove(), "topics"); named != id {
				t.Fatalf("the replay of the stored answer names event %d, want %d", named, id)
			}
			requireFollows("after a replay past the allowance of the last registration", kept)
			if len(observed.askers) != 2 {
				t.Fatalf("listener removal calls = %d after the second replay, want the refused one and a retry", len(observed.askers))
			}
		})
	}
}

func TestGitHubUnsubscribeChecksTheSessionBeforeRecording(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	place := rig.removals[0]
	const topic = "notifications.github.example.widgets.pr.12.checks"
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
	remove := func(session, key string) *httptest.ResponseRecorder {
		return apitest.TokenRequest(t, rig.handler, http.MethodPost, place.removePath+"/"+session+"/github-unsubscribe",
			map[string]any{"topics": []string{topic}}, token, key)
	}
	const session = "ses_github_lookup"
	rig.Follow(session, topic)
	missing := remove(session, "github-no-registration")
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, missing); missing.Code != http.StatusNotFound || refusal.Code != apicode.SubscriberNotFound.Name() {
		t.Fatalf("unregistered session = %d %s, want 404 SUBSCRIBER_NOT_FOUND", missing.Code, missing.Body.String())
	}
	rig.register(session, "The target", 200)
	rig.listener.Mu.Lock()
	rig.listener.RefuseRegistry = true
	rig.listener.Mu.Unlock()
	unavailable := remove(session, "github-lookup-unavailable")
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, unavailable); unavailable.Code != http.StatusServiceUnavailable || refusal.Code != apicode.EnvoyUnavailable.Name() {
		t.Fatalf("unavailable session lookup = %d %s, want 503 ENVOY_UNAVAILABLE", unavailable.Code, unavailable.Body.String())
	}
	rig.listener.Mu.Lock()
	rig.listener.RefuseRegistry, rig.listener.RegistryRefilling = false, "7"
	rig.listener.Mu.Unlock()
	refilling := remove(session, "github-lookup-refilling")
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refilling); refilling.Code != http.StatusServiceUnavailable ||
		refusal.Code != apicode.EnvoyRefilling.Name() || refilling.Header().Get("Retry-After") != "7" {
		t.Fatalf("refilling lookup = %d %s, Retry-After %q, want 503 ENVOY_REFILLING and Retry-After 7",
			refilling.Code, refilling.Body.String(), refilling.Header().Get("Retry-After"))
	}
	if events := rig.Stored(t, place, session); len(events) != 0 || rig.attempts() != 0 {
		t.Fatalf("refused requests wrote %d events and made %d listener writes, want none", len(events), rig.attempts())
	}
	rig.listener.Mu.Lock()
	rig.listener.RegistryRefilling = ""
	rig.listener.Mu.Unlock()
	taken := remove(session, "github-lookup-then-hidden")
	id := apitest.RequestNamedBy(t, "request before the session is hidden", taken, "topics")
	apitest.WantStatus(t, "create a project", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "HIDDEN", "name": "Hidden"}, "alice"), http.StatusCreated)
	apitest.SeedExec(t, rig.database, "hide the session from Bob", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDDEN';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key) values ('ses_github_lookup', 'HIDDEN')`)
	rig.Follow(session, topic)
	rig.listener.Mu.Lock()
	before := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	hidden := remove(session, "github-lookup-then-hidden")
	if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("hidden replay = %d %s, want the same answer as a missing session = %d %s",
			hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	rig.listener.Mu.Lock()
	after := len(rig.listener.Requests)
	rig.listener.Mu.Unlock()
	if events := rig.Stored(t, place, session); len(events) != 1 || events[0].ID != id || rig.attempts() != 1 || after != before {
		t.Fatalf("hidden replay changed the event or listener: %+v, %d removal attempts, %d new calls",
			events, rig.attempts(), after-before)
	}
}

func TestGitHubUnsubscribeDirectLookupCanFailWithoutRecording(t *testing.T) {
	t.Parallel()
	const session = "ses_github_direct_failed"
	for _, check := range []struct {
		reason string
		code   apicode.Code
	}{
		{listenerwire.DispatchUnavailableFailed, apicode.EnvoyUnavailable},
		{listenerwire.DispatchUnavailableRefilling, apicode.EnvoyRefilling},
	} {
		t.Run(check.reason, func(t *testing.T) {
			sessions := &apitest.EnvoySessions{
				Found: func(string) (listenerwire.ResolvedSession, error) {
					return listenerwire.ResolvedSession{}, &envoybus.ErrUnavailable{Reason: check.reason, Err: io.ErrUnexpectedEOF}
				},
			}
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{EnvoyDirectory: testserver.Direct(sessions, nil)})
			place := rig.removals[0]
			target := place.removePath + "/" + session + "/github-unsubscribe"
			response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, target,
				map[string]any{"topics": []string{"notifications.github.example.widgets.pr.12.checks"}}, "alice")
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != check.code.Status() || refusal.Code != check.code.Name() {
				t.Errorf("listener lookup failed: %d %s, want %s", response.Code, response.Body.String(), check.code.Name())
			}
			if events := rig.Stored(t, place, session); len(events) != 0 {
				t.Errorf("refused request wrote %d events, want none", len(events))
			}
			if got, want := sessions.Asked(), []string{"read " + listenerwire.ResolveReadSend + "," + session}; !slices.Equal(got, want) {
				t.Errorf("listener calls = %v, want %v", got, want)
			}
		})
	}
}

func TestGitHubUnsubscribeRechecksSightAfterTheListenerLookup(t *testing.T) {
	t.Parallel()
	const session, topic = "ses_github_lookup_race", "notifications.github.example.widgets.pr.12.checks"
	for _, check := range []struct {
		name     string
		listener error
	}{
		{name: "known session owned by another person"},
		{name: "listener unavailable", listener: &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}},
	} {
		t.Run(check.name, func(t *testing.T) {
			sessions := &apitest.EnvoySessions{}
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{EnvoyDirectory: testserver.Direct(sessions, nil)})
			place := rig.removals[0]
			apitest.WantStatus(t, "create a project", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]string{"key": "HIDDEN", "name": "Hidden"}, "alice"), http.StatusCreated)
			apitest.SeedExec(t, rig.database, "give Alice the session and make her project private", `
				update projects set owner = 'alice', visibility = 'private' where key = 'HIDDEN';
				insert into session_owners (session_id, login) values ('ses_github_lookup_race', 'alice');
				insert into session_projects_filled default values`)
			token := testserver.PersonalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
			target := place.removePath + "/" + session + "/github-unsubscribe"
			body := map[string]any{"topics": []string{topic}}
			missing := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, body, token, "")
			apitest.WantAccess(t, "unknown session", missing, http.StatusNotFound, apicode.SubscriberNotFound)
			sessions.Found = func(id string) (listenerwire.ResolvedSession, error) {
				apitest.SeedExec(t, rig.database, "move the session into the private project",
					`insert into session_projects (session_id, project_key) values ($1, 'HIDDEN')`, id)
				return listenerwire.ResolvedSession{SessionID: id, State: envoy.StateStopped}, check.listener
			}
			hidden := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, body, token, "")
			if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
				t.Errorf("session hidden during lookup = %d %s, want the unknown session answer %d %s",
					hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
			read := "read " + listenerwire.ResolveReadSend + "," + session
			if events, calls := rig.Stored(t, place, session), sessions.Asked(); len(events) != 0 || !slices.Equal(calls, []string{read, read}) {
				t.Fatalf("refused requests wrote %d events and made listener calls %v, want two lookups", len(events), calls)
			}
		})
	}
}

func TestUnsubscribeSessionWithNoSubjectsRefusesARequest(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	place := rig.removals[0]
	const session = "ses_no_issue_subjects"
	viewer := core.WithHeldViewer(t.Context(), *model.ServerViewer)
	mount := core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Route: &place.removal})
	ctx := context.WithValue(viewer, core.MountKey{}, mount)
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete, place.removePath+"/"+session, nil)
	request.SetPathValue("session_id", session)
	response := httptest.NewRecorder()
	conversationkit.Of(testserver.DirectServer(rig.deps).Server).UnsubscribeSession(response, request, model.Actor{Kind: "user", ID: "alice"}, place.own)
	apitest.WantAccess(t, "unsubscribe without an issue subject", response, http.StatusNotFound, apicode.SubscriberNotFound)
	if events := rig.Stored(t, place, session); len(events) != 0 || rig.Asked() != 0 {
		t.Fatalf("refused request wrote %d events and made %d listener calls, want none", len(events), rig.Asked())
	}
}

func TestGitHubUnsubscribeRechecksAccessAtTheWrite(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name string
		sql  string
		code apicode.Code
	}{
		{"session changes owners", `insert into session_owners (session_id, login) values ('ses_github_race', 'alice')`, apicode.ActorSessionMismatch},
		{"issue becomes private", `update projects set owner = 'alice', visibility = 'private' where key = 'RACE'`, apicode.IssueNotFound},
	} {
		t.Run(check.name, func(t *testing.T) {
			gate := storetest.NewCommitBetweenReads("select public.dispatch_session_of_another(")
			rig := newUnsubscribeRig(t, testserver.TestServerOptions{Tracer: gate})
			key := testserver.CreateTestIssue(t, rig.handler, "RACE", "Issue")
			place := unsubscribePlace{own: core.IssueOwnerForTest(key)}
			const session, topic = "ses_github_race", "notifications.github.example.widgets.pr.12.checks"
			rig.register(session, "The target", 200)
			rig.Follow(session, topic)
			token := testserver.PersonalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
			gate.Arm(func() { apitest.SeedExec(t, rig.database, check.name, check.sql) })
			target := "/api/v2/issues/" + key + "/subscribers/" + session + "/github-unsubscribe"
			response := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, map[string]any{"topics": []string{topic}}, token, "")
			if !gate.Fired() {
				t.Fatal("the initial ownership read did not reach the test barrier")
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != check.code.Status() || refusal.Code != check.code.Name() {
				t.Errorf("after authorization changed = %d %s, want %d %s", response.Code, response.Body.String(), check.code.Status(), check.code.Name())
			}
			if events := rig.Stored(t, place, session); len(events) != 0 || rig.attempts() != 0 {
				t.Fatalf("refused request wrote %d events and made %d listener writes, want none", len(events), rig.attempts())
			}
		})
	}
}

func TestGitHubUnsubscribeRejectsValuesPastTheirLimits(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	place := rig.removals[0]
	const session, prefix = "ses_github_bounded", "notifications.github.example.widgets.pr.12."
	rig.register(session, "The target", 200)
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	target := place.removePath + "/" + session + "/github-unsubscribe"
	long := prefix + strings.Repeat("a", contracts.SubjectMaxBytes-len(prefix))
	topics := slices.Repeat([]string{long[:len(prefix)+1]}, 500)
	for name, input := range map[string][]string{"501 entries": append(slices.Clone(topics), long), "one oversized topic": {long + "a"}} {
		t.Run(name, func(t *testing.T) {
			response := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, map[string]any{"topics": input}, token, "")
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != apicode.CapExceeded.Status() || refusal.Code != apicode.CapExceeded.Name() {
				t.Errorf("above the limit = %d %s, want CAP_EXCEEDED", response.Code, response.Body.String())
			}
		})
	}
	if events := rig.Stored(t, place, session); len(events) != 0 || rig.attempts() != 0 {
		t.Fatalf("oversized requests wrote %d events and made %d listener writes", len(events), rig.attempts())
	}
	response := apitest.TokenRequest(t, rig.handler, http.MethodPost, target, map[string]any{"topics": append(topics[:499], long)}, token, "")
	apitest.WantStatus(t, "request at both limits", response, http.StatusAccepted)
}

func TestASessionThatTheReaderMayNotSeeIsNoSubscriber(t *testing.T) {
	t.Parallel()
	tokens := ciphertokentest.NewStubBroker(t)
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{BrokerTokens: apitest.StubBrokerTokens(t, tokens)})
	rig.register("ses_following", "Private work", 1000)
	rig.register("ses_leaving", "Private notes", 950)
	rig.register("ses_registered", "Private plan", 900)
	rig.register("ses_seen", "Public plan", 700)
	rig.listener.StoppedSessions = map[string]listenerwire.StoppedSessionInfo{
		"ses_stopped": {SessionID: "ses_stopped", State: envoy.StateStopped, Title: "Private report", LastSeen: 800},
	}
	if created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HIDDEN", "name": "Hidden"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the private project: status=%d body=%s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.database, "the sessions act", `
		insert into session_projects (session_id, project_key)
		values ('ses_following', 'HIDDEN'), ('ses_leaving', 'HIDDEN'), ('ses_registered', 'HIDDEN'), ('ses_stopped', 'HIDDEN'),
			('ses_wider', 'HIDDEN'), ('ses_seen', 'TEST')
	`)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.database, "make HIDDEN private", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDDEN'`)

	first := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	newest := first.Add(time.Hour)
	user := model.Actor{Kind: "user", ID: "alice"}
	var topics []string
	for _, place := range rig.places[:2] {
		topics = append(topics, place.topic)
		for _, session := range []string{"ses_leaving", "ses_registered", "ses_stopped", "ses_seen"} {
			for at, topic := range map[time.Time]string{first: place.topic, newest: place.second} {
				testserver.SeedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
					SessionID: session, By: user, Topics: []string{topic},
				}, at)
			}
		}
	}
	rig.Follow("ses_following", topics...)
	rig.Follow("ses_leaving", topics...)
	for _, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			row := func(session string, lastSeen int64) conversationkit.SubscriberForTest {
				return conversationkit.SubscriberForTest{
					SessionID: session, Topics: []string{place.topic, place.second}, LastSeen: lastSeen,
					Removable: true, UnsubscribeRequested: true,
				}
			}
			listed := func(session string, lastSeen int64, requested bool) conversationkit.SubscriberForTest {
				return conversationkit.SubscriberForTest{
					SessionID: session, Topics: []string{place.topic}, LastSeen: lastSeen, Removable: true, UnsubscribeRequested: requested,
				}
			}
			following, leaving := listed("ses_following", 1000, false), listed("ses_leaving", 950, true)
			following.Title, following.State, following.Live = "Private work", envoy.StateLive, true
			leaving.Title, leaving.State, leaving.Live = "Private notes", envoy.StateLive, true
			registered, stopped, seen := row("ses_registered", 900), row("ses_stopped", 800), row("ses_seen", 700)
			registered.Title, registered.State, registered.Live = "Private plan", envoy.StateLive, true
			stopped.Title, stopped.State = "Private report", envoy.StateStopped
			seen.Title, seen.State, seen.Live = "Public plan", envoy.StateLive, true
			if rows, want := rig.rowsAs(t, place, "alice"), []conversationkit.SubscriberForTest{following, leaving, registered, stopped, seen}; !reflect.DeepEqual(rows, want) {
				t.Errorf("a member of the private project reads %+v, want %+v", rows, want)
			}
			if rows, want := rig.rowsAs(t, place, "bob"), []conversationkit.SubscriberForTest{seen}; !reflect.DeepEqual(rows, want) {
				t.Errorf("a reader outside the private project reads %+v, want %+v", rows, want)
			}
		})
	}

	apitest.SeedExec(t, rig.database, "a session of another person", `insert into session_owners (session_id, login) values ('ses_following', 'alice')`)
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
	callers := []struct {
		name string
		send func(t *testing.T, path string) *httptest.ResponseRecorder
	}{
		{"at a browser", func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, rig.handler, http.MethodDelete, path, nil, "bob")
		}},
		{"with a personal token", func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.AgentRequest(t, rig.handler, http.MethodDelete, path, map[string]any{}, token)
		}},
	}
	stored := func(t *testing.T) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.database, `select count(*) from events`)
	}
	for _, place := range rig.places {
		rig.Follow("ses_wider", place.broader)
		for _, state := range []struct {
			name    string
			refuse  func(w http.ResponseWriter)
			refusal apicode.Code
		}{
			{"a listener that answers", nil, apicode.SubscriberNotFound},
			{"a listener that is unavailable", func(w http.ResponseWriter) {
				http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			}, apicode.EnvoyUnavailable},
		} {
			for _, caller := range callers {
				t.Run(place.name+"/"+state.name+"/"+caller.name, func(t *testing.T) {
					rig.answerInterest(state.refuse)
					defer rig.answerInterest(nil)
					unknown := caller.send(t, place.removePath+"/ses_unknown")
					if refused := apitest.DecodeBody[apitest.RefusalAnswer](t, unknown); unknown.Code != state.refusal.Status() || refused.Code != state.refusal.Name() {
						t.Fatalf("the end of an unknown session's subscription: status=%d body=%s, want %d %s",
							unknown.Code, unknown.Body.String(), state.refusal.Status(), state.refusal.Name())
					}
					events, asked := stored(t), rig.attempts()
					for _, session := range []string{"ses_following", "ses_leaving", "ses_registered", "ses_stopped", "ses_wider"} {
						hidden := caller.send(t, place.removePath+"/"+session)
						if hidden.Code != unknown.Code || hidden.Body.String() != unknown.Body.String() {
							t.Errorf("the end of hidden %s's subscription: status=%d body=%s, want the answer of an unknown session: status=%d body=%s",
								session, hidden.Code, hidden.Body.String(), unknown.Code, unknown.Body.String())
						}
					}
					if written, calls := stored(t)-events, rig.attempts()-asked; written != 0 || calls != 0 {
						t.Errorf("the refused requests wrote %d events and asked the listener to end %d subscriptions, want none", written, calls)
					}
				})
			}
		}
		for _, caller := range callers {
			rig.Follow("ses_seen", place.topic)
			rig.requireUnsubscribeTaken(t, caller.name+", the end of a subscription that the reader sees", place, "ses_seen", caller.send(t, place.removePath+"/ses_seen"))
		}
		rig.requireUnsubscribeTaken(t, "the end of a hidden session's subscription by a member of its project", place, "ses_following", rig.press(t, place, "ses_following"))
		rig.Follow("ses_following", topics...)
	}

	own, proof := testserver.NewBrokerCaller(t), "a-token-of-ses_following"
	answer := apitest.LiveNamedToken(own.Jkt)
	answer.Session, answer.Person, answer.Projects = "ses_following", "alice", []string{"TEST"}
	tokens.Says(proof, answer)
	for _, place := range rig.places {
		t.Run(place.name+"/a session that works in a project that it may not see ends its own subscription", func(t *testing.T) {
			rig.Follow("ses_following", place.topic)
			ended := httptest.NewRecorder()
			rig.handler.ServeHTTP(ended, own.Presenting(t, http.MethodDelete, place.removePath+"/ses_following", proof, nil))
			rig.requireUnsubscribeTaken(t, "the end of its own subscription", place, "ses_following", ended)
		})
	}
}

// The subscriber list reads each session that has an open unsubscribe request and no registration, and
// the listener's read of one that keeps silent takes its probe's second. 33 such sessions read eight at
// a time would take the five seconds that the list gives its reads, and the list would be refused. The
// stand-in holds each read until all of them have arrived, then answers each a stopped session. The
// server runs on a held clock, so the reads' order alone decides the answer.
func TestTheListReadsEverySilentSessionWithAnOpenRequestAtOnce(t *testing.T) {
	t.Parallel()
	ids, rows := silentSessions(33)
	hold, arrived := heldUntilEveryReadArrives(t, len(ids))
	listener, _ := apitest.NewBroadcastListener(t, rows, hold, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/interests/" && r.URL.Path != "/v1/sessions" {
			return false
		}
		_, _ = w.Write([]byte(`[]`))
		return true
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")
	user, topics := model.Actor{Kind: "user", ID: "alice"}, []string{contracts.LegacyDispatchIssueSubject(key, ">")}
	want := make([]conversationkit.SubscriberForTest, len(ids))
	for index, id := range ids {
		testserver.SeedUnsubscribeEvent(t, database, core.IssueOwnerForTest(key), "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
			SessionID: id, By: user, Topics: topics,
		}, time.Time{})
		want[index] = conversationkit.SubscriberForTest{
			SessionID: id, Title: fmt.Sprintf("Silent %03d", index), State: envoy.StateStopped, LastSeen: 100,
			Topics: topics, Removable: true, UnsubscribeRequested: true,
		}
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/subscribers", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the list of %d silent sessions: status=%d body=%s, want 200; %d of their reads arrived at once",
			len(ids), response.Code, response.Body.String(), arrived.Load())
	}
	if got := apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response); !reflect.DeepEqual(got, want) {
		t.Fatalf("the list holds %+v, want each silent session stopped and marked, %+v", got, want)
	}
}

func TestAnUnsubscribeStandsWhereTheListenerRefusesTheChange(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Logger: slog.New(slog.NewTextHandler(logs, nil))})
	rig.listener.FailUnsubscribe = true
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_refused_%d", index)
			rig.Follow(session, place.topic)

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

func TestGitHubUnsubscribeReplayRetriesTheListener(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	place := rig.removals[0]
	const session, topic = "ses_retry_github", "notifications.github.example.widgets.pr.12.checks"
	rig.register(session, "The target", 200)
	rig.Follow(session, topic, place.topic)
	rig.listener.FailUnsubscribe = true
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	remove := func() *httptest.ResponseRecorder {
		return apitest.TokenRequest(t, rig.handler, http.MethodPost, place.removePath+"/"+session+"/github-unsubscribe",
			map[string]any{"topics": []string{topic}}, token, "retry-github-listener")
	}
	id := apitest.RequestNamedBy(t, "first request", remove(), "topics")
	if left := rig.follows(session); !slices.Equal(left, []string{topic, place.topic}) {
		t.Fatalf("topics after refusal = %v, want both topics", left)
	}
	apitest.LoseAnswer(t, rig.database, "retry-github-listener")
	rig.listener.Mu.Lock()
	rig.listener.FailUnsubscribe = false
	rig.listener.Mu.Unlock()
	replay := remove()
	if replay.Code != http.StatusAccepted || apitest.RequestNamedBy(t, "replay", replay, "topics") != id {
		t.Fatalf("replay = %d %s, want 202 for event %d", replay.Code, replay.Body.String(), id)
	}
	if left := rig.follows(session); !slices.Equal(left, []string{place.topic}) {
		t.Fatalf("topics after replay = %v, want the issue follow alone", left)
	}
	if stored := rig.Stored(t, place, session); len(stored) != 1 || rig.attempts() != 2 {
		t.Fatalf("stored %d events and made %d listener attempts, want one event and two attempts", len(stored), rig.attempts())
	}
	report := apitest.AgentRequest(t, rig.handler, http.MethodPut,
		fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, id),
		map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, "agent-token")
	apitest.WantStatus(t, "report the unsubscribe", report, http.StatusNoContent)
	rig.Follow(session, topic, place.topic)
	if replayed := apitest.RequestNamedBy(t, "replay after report", remove(), "topics"); replayed != id {
		t.Fatalf("replay after report names event %d, want %d", replayed, id)
	}
	if left := rig.follows(session); !slices.Equal(left, []string{topic, place.topic}) || rig.attempts() != 2 {
		t.Fatalf("replay after report left topics %v with %d listener attempts, want both topics and two attempts", left, rig.attempts())
	}
}

func TestGitHubUnsubscribeReplayKeepsAFollowMadeAfterTheRequest(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	place := rig.removals[0]
	const session, topic, key = "ses_refollow_github", "notifications.github.example.widgets.pr.12.checks", "refollow-github-listener"
	rig.register(session, "The target", 200)
	rig.Follow(session, topic, place.topic)
	rig.listener.Mu.Lock()
	rig.listener.FailUnsubscribe = true
	rig.listener.Mu.Unlock()
	token := testserver.PersonalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	remove := func() *httptest.ResponseRecorder {
		return apitest.TokenRequest(t, rig.handler, http.MethodPost, place.removePath+"/"+session+"/github-unsubscribe",
			map[string]any{"topics": []string{topic}}, token, key)
	}
	id := apitest.RequestNamedBy(t, "first request", remove(), "topics")
	if left := rig.follows(session); !slices.Equal(left, []string{topic, place.topic}) || rig.attempts() != 1 {
		t.Fatalf("after the refused removal the listener holds %v after %d attempts, want both topics after one", left, rig.attempts())
	}
	var requestedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, id).Scan(&requestedAt); err != nil {
		t.Fatalf("read the time of request %d: %v", id, err)
	}
	rig.register(session, "The target", requestedAt.Add(time.Second).UnixMilli())
	rig.Follow(session, topic, place.topic)
	rig.listener.Mu.Lock()
	rig.listener.FailUnsubscribe = false
	rig.listener.Mu.Unlock()
	for _, replay := range []struct {
		name   string
		before func()
	}{
		{"a replay of the stored answer", func() {}},
		{"a replay after a restart between the commit and the answer", func() { apitest.LoseAnswer(t, rig.database, key) }},
	} {
		replay.before()
		response := remove()
		if named := apitest.RequestNamedBy(t, replay.name, response, "topics"); named != id {
			t.Fatalf("%s names event %d, want %d", replay.name, named, id)
		}
		if topics := apitest.DecodeBody[conversationkit.GitHubUnsubscribeAnswer](t, response).Topics; !slices.Equal(topics, []string{topic}) {
			t.Errorf("%s answers topics %v, want %v", replay.name, topics, []string{topic})
		}
		if left := rig.follows(session); !slices.Equal(left, []string{topic, place.topic}) || rig.attempts() != 1 {
			t.Fatalf("after %s the listener holds %v after %d removal attempts, want both topics and no attempt past the first", replay.name, left, rig.attempts())
		}
	}
	if stored := rig.Stored(t, place, session); len(stored) != 1 || stored[0].ID != id {
		t.Fatalf("stored events %+v, want the one request %d", stored, id)
	}
}

func TestAnUnsubscribeThatDispatchCannotRecordChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.database, "a commit that refuses each unsubscribe request", `
		create function refuse_unsubscribe_request() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses the commit'; end $$;
		create constraint trigger refuse_unsubscribe_request after insert on events
			deferrable initially deferred for each row
			when (new.type = 'subscription.remove_requested')
			execute function refuse_unsubscribe_request()`)
	session := func(index int) string { return fmt.Sprintf("ses_unrecorded_%d", index) }
	for index, place := range rig.removals {
		rig.Follow(session(index), place.topic)
		response := rig.press(t, place, session(index))
		if response.Code != http.StatusInternalServerError {
			t.Fatalf("%s: a press whose commit fails: status=%d body=%s, want 500", place.name, response.Code, response.Body.String())
		}
		rig.requireRequests(t, place, session(index))
		if left := rig.follows(session(index)); rig.attempts() != 0 || !slices.Equal(left, []string{place.topic}) {
			t.Fatalf("%s: the listener was asked %d times and holds %v, want it never asked", place.name, rig.attempts(), left)
		}
	}
	apitest.SeedExec(t, rig.database, "commits that take an unsubscribe request", `drop trigger refuse_unsubscribe_request on events`)
	for index, place := range rig.removals {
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
		refuse: func(w http.ResponseWriter) { testserver.AnswerListRefilling(w, "7") },
	},
	{
		name: "a listener that does not answer", refusal: apicode.EnvoyUnavailable,
		refuse: func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
	},
}

func (rig unsubscribeRig) answerInterest(refuse func(w http.ResponseWriter)) {
	rig.listener.Mu.Lock()
	defer rig.listener.Mu.Unlock()
	rig.listener.RefuseInterest = refuse
}

func TestASecondUnsubscribeIsARequestOfItsOwnWhateverTheListenerAnswers(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Logger: slog.New(slog.NewTextHandler(logs, nil))})
	for at, state := range unsubscribeListenerStates {
		for index, place := range rig.removals {
			t.Run(state.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_again_%d_%d", at, index)
				rig.Follow(session, place.topic)
				rig.requireUnsubscribeTaken(t, "the first press", place, session, rig.press(t, place, session))
				attempts := rig.attempts()

				rig.listener.Mu.Lock()
				delete(rig.listener.Interests, session)
				rig.listener.Mu.Unlock()
				if state.topics != nil {
					rig.Follow(session, state.topics(place)...)
				}
				rig.answerInterest(state.refuse)
				second := rig.press(t, place, session)
				rig.answerInterest(nil)

				rig.requireUnsubscribeTaken(t, "the second press", place, session, second)
				stored := rig.requireRequests(t, place, session, []string{place.topic}, []string{place.topic})
				request := fmt.Sprintf("event_id=%d", stored[1].ID)
				warned := slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
					return strings.Contains(line, "level=WARN") && strings.Contains(line, session) && strings.Contains(line, request)
				})
				if unread := state.refuse != nil; warned != unread {
					t.Fatalf("a warning names %s and %s: %t, want %t:\n%s", session, request, warned, unread, logs.String())
				}
				if asked := rig.attempts() - attempts; asked != 0 {
					t.Fatalf("the second press asked the listener to end %d subscriptions, want none: its record names no topic of the %s", asked, place.name)
				}
			})
		}
	}
}

type interestAnswer struct {
	status int
	topics []string
}

func TestARemovalActsOnWhatEachReadAnswers(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	user := model.Actor{Kind: "user", ID: "alice", Proven: true}
	missing, failed := interestAnswer{status: http.StatusNotFound}, interestAnswer{status: http.StatusServiceUnavailable}
	for index, place := range rig.removals {
		if place.own.IssueKey == nil {
			continue
		}
		shows := func(topic string) interestAnswer {
			return interestAnswer{status: http.StatusOK, topics: []string{topic}}
		}
		older := strings.TrimSuffix(place.topic, ".>")
		for at, row := range []struct {
			name    string
			answers []interestAnswer
			ends    []string
			refusal apicode.Code
		}{
			{name: "the first topic, then 404", answers: []interestAnswer{shows(place.topic), missing}, ends: []string{place.topic}},
			{name: "404, then the second topic", answers: []interestAnswer{missing, shows(place.second)}, ends: []string{place.second}},
			{name: "404 twice", answers: []interestAnswer{missing, missing}, refusal: apicode.SubscriberNotFound},
			{name: "the first topic, then a failure", answers: []interestAnswer{shows(place.topic), failed}, ends: []string{place.topic}, refusal: apicode.EnvoyUnavailable},
			{name: "a wider topic, then a failure", answers: []interestAnswer{shows(place.broader), failed}, refusal: apicode.EnvoyUnavailable},
			{name: "404, then a failure", answers: []interestAnswer{missing, failed}, refusal: apicode.EnvoyUnavailable},
			{name: "a failure", answers: []interestAnswer{failed}, refusal: apicode.EnvoyUnavailable},
			{name: "404, then a wider topic alone", answers: []interestAnswer{missing, shows(place.broader)}, refusal: apicode.NotRemovable},
		} {
			for _, open := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/open request %t", place.name, row.name, open), func(t *testing.T) {
					session := fmt.Sprintf("ses_answered_%d_%d_%t", index, at, open)
					var requested [][]string
					if open {
						requested = [][]string{{older}}
						testserver.SeedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
							SessionID: session, By: user, Topics: requested[0],
						}, time.Time{})
					}
					ended := len(rig.listener.UnsubscribeCalls())
					var answered int
					rig.answerInterest(func(w http.ResponseWriter) {
						answered++
						if answered > len(row.answers) {
							w.WriteHeader(http.StatusTeapot)
							return
						}
						answer := row.answers[answered-1]
						core.WriteJSON(w, answer.status, map[string]any{"session_id": session, "topics": answer.topics})
					})
					pressed := rig.press(t, place, session)
					rig.answerInterest(nil)

					if answered != len(row.answers) {
						t.Fatalf("the press read the session's topics %d times, want %d", answered, len(row.answers))
					}
					var ends [][]string
					if open || row.refusal.IsZero() {
						rig.requireUnsubscribeTaken(t, "the press", place, session, pressed)
						requested = append(requested, slices.Concat(row.ends, slices.Concat(requested...)))
						if row.ends != nil {
							ends = [][]string{row.ends}
						}
					} else {
						rig.contract.HoldStatusOrDefault(t, place.removal, pressed)
						if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, pressed); pressed.Code != row.refusal.Status() || refusal.Code != row.refusal.Name() {
							t.Fatalf("status=%d body=%s, want %d %s", pressed.Code, pressed.Body.String(), row.refusal.Status(), row.refusal.Name())
						}
					}
					rig.requireRequests(t, place, session, requested...)
					var asked [][]string
					for _, call := range rig.listener.UnsubscribeCalls()[ended:] {
						asked = append(asked, call.Topics)
					}
					if !reflect.DeepEqual(asked, ends) {
						t.Fatalf("the press asked the listener to end %q, want %q", asked, ends)
					}
				})
			}
		}
	}
}

func TestAFailedReadOfAnIssuesSecondTopicFormFailsTheList(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	rig.register("ses_both", "Both", 500)
	for _, place := range rig.places {
		if place.own.IssueKey == nil {
			continue
		}
		t.Run(place.name, func(t *testing.T) {
			rig.Follow("ses_both", place.topic, place.second)
			var reads int
			rig.listener.Mu.Lock()
			rig.listener.RefuseList = func(w http.ResponseWriter, path string) bool {
				if path != "/v1/interests/" {
					return false
				}
				if reads++; reads == 2 {
					http.Error(w, "listener restarting", http.StatusServiceUnavailable)
				}
				return reads == 2
			}
			rig.listener.Mu.Unlock()
			listed := apitest.DispatchRequest(t, rig.handler, http.MethodGet, place.path, nil, "alice")
			if code, _ := testserver.RefusalOf(t, listed); listed.Code != http.StatusServiceUnavailable || code != apicode.EnvoyUnavailable.Name() {
				t.Fatalf("a list whose second read fails: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", listed.Code, listed.Body.String())
			}
		})
	}
}

func TestAnUnsubscribeWithNoOpenRequestIsRefusedAsTheListenerAnswers(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	user := model.Actor{Kind: "user", ID: "alice"}
	for at, state := range unsubscribeListenerStates {
		for index, place := range rig.removals {
			t.Run(state.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_without_%d_%d", at, index)
				testserver.SeedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
					SessionID: session + "_other", By: user, Topics: []string{place.topic},
				}, time.Time{})
				elsewhere := rig.places[1-index%2]
				testserver.SeedUnsubscribeEvent(t, rig.database, elsewhere.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
					SessionID: session, By: user, Topics: []string{elsewhere.topic},
				}, time.Time{})
				if state.topics != nil {
					rig.Follow(session, state.topics(place)...)
				}
				rig.answerInterest(state.refuse)
				refused := rig.press(t, place, session)
				rig.answerInterest(nil)

				rig.contract.HoldStatusOrDefault(t, place.removal, refused)
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != state.refusal.Status() || refusal.Code != state.refusal.Name() {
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	for index, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_reported_%d", index)
			rig.register(session, "planner", 200)
			rig.Follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))
			request := rig.requireRequests(t, place, session, []string{place.topic})[0]

			reported := apitest.AgentRequest(t, rig.handler, http.MethodPut,
				fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, request.ID),
				map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, "agent-token")
			if reported.Code != http.StatusNoContent {
				t.Fatalf("report the request: status=%d body=%s", reported.Code, reported.Body.String())
			}
			if rows := rig.rowsOf(t, place, session); len(rows) != 0 {
				t.Fatalf("rows of %s after the report = %+v, want none", session, rows)
			}
			again := rig.press(t, place, session)
			if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("a press after the report: status=%d body=%s, want 404 SUBSCRIBER_NOT_FOUND", again.Code, again.Body.String())
			}
		})
	}
}

// The unsubscribe routes took each session id that RequestSessionID takes before check-ins came,
// and a colon is no character of the native wire's session ids.
func TestAnUnsubscribeRequestOfASessionWhoseIDHoldsAColonIsListedAndReported(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	const session = "session:prior"
	place, requests := rig.places[0], "/api/v2/agents/"+session+"/unsubscribe-requests"
	rig.register(session, "planner", 200)
	rig.Follow(session, place.topic)
	rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))
	want := fmt.Sprintf("dispatch-%d", rig.requireRequests(t, place, session, []string{place.topic})[0].ID)
	open := func() []string {
		t.Helper()
		listed := apitest.AgentRequest(t, rig.handler, http.MethodGet, requests, nil, "agent-token")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the requests of %s: status=%d body=%s, want 200", session, listed.Code, listed.Body.String())
		}
		var ids []string
		for _, item := range apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, listed).Items {
			ids = append(ids, item.EventID)
		}
		return ids
	}
	if ids := open(); !slices.Equal(ids, []string{want}) {
		t.Fatalf("the open requests of %s are %v, want [%s]", session, ids, want)
	}
	reported := apitest.AgentRequest(t, rig.handler, http.MethodPut, requests+"/"+want+"/report",
		map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, "agent-token")
	if reported.Code != http.StatusNoContent {
		t.Fatalf("report the request of %s: status=%d body=%s, want 204", session, reported.Code, reported.Body.String())
	}
	if ids := open(); len(ids) != 0 {
		t.Fatalf("the open requests of %s after the report are %v, want none", session, ids)
	}
}

func TestAnUnsubscribeThatWaitsBehindAReportFindsTheRequestEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	oneConnection, pressPID := testserver.OneConnectionHandler(t, rig.deps)
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_behind_a_report_%d", index)
			rig.Follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "the first press", place, session, rig.press(t, place, session))
			request := rig.requireRequests(t, place, session, []string{place.topic})[0]
			if follows := rig.follows(session); len(follows) != 0 {
				t.Fatalf("the listener's record of %s holds %v, want no topic once the first press took it out", session, follows)
			}

			report, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the report: %v", err)
			}
			defer func() { _ = report.Rollback(ctx) }()
			rig.appendReport(t, report, place, session, request.ID)
			var logged int
			if err := report.QueryRow(ctx, `select count(*) from events`).Scan(&logged); err != nil {
				t.Fatalf("count the events with the report: %v", err)
			}
			press := apitest.NewDispatchRequest(t, http.MethodDelete, place.removePath+"/"+session, nil, "alice")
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

			refused := apitest.AwaitResponse(t, pressed)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusNotFound || code != apicode.SubscriberNotFound.Name() {
				t.Fatalf("a press that waited behind the report: status=%d body=%s, want 404 SUBSCRIBER_NOT_FOUND", refused.Code, refused.Body.String())
			}
			var after int
			if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&after); err != nil {
				t.Fatalf("count the events after the press: %v", err)
			}
			if after != logged {
				t.Fatalf("the event log holds %d events after the refused press, want the %d with the report", after, logged)
			}
		})
	}
}

func (rig unsubscribeRig) appendReport(t *testing.T, tx pgx.Tx, place unsubscribePlace, session string, requestID int64) {
	t.Helper()
	program := model.Actor{Kind: "session", ID: session}
	if _, err := rig.deps.Events.Append(context.Background(), tx, model.SubscriptionRemoved.New(core.OwnerEventForTest(place.own, "", program, nil), program, model.SubscriptionRemovedEventPayload{
		SessionID: session, By: program, Topics: []string{place.topic}, RequestEventID: requestID, Reported: true,
	})); err != nil {
		t.Fatalf("append the report: %v", err)
	}
}

type beforeRequestsAreRead struct{}

type requestReadTracer struct{}

func (requestReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if before, ok := ctx.Value(beforeRequestsAreRead{}).(func()); ok && strings.Contains(data.SQL, "where not request.is_report") {
		before()
	}
	return ctx
}

func (requestReadTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnUnsubscribeReportedBeforeTheListenersChangeLeavesTheRecord(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Tracer: requestReadTracer{}})
	const other = "ses_still_open"
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_reported_at_once_%d", index)
			rig.Follow(session, place.topic)
			rig.Follow(other, place.topic)
			apitest.RequestNamedBy(t, "a press on another agent, whose request stays open", rig.press(t, place, other))
			attempts := rig.attempts()
			var reported int64
			reportOnceCommitted := func() {
				stored := rig.Stored(t, place, session)
				if len(stored) == 0 || reported != 0 {
					return
				}
				reported = stored[0].ID
				if err := pgx.BeginFunc(context.Background(), rig.database.Pool, func(tx pgx.Tx) error {
					rig.appendReport(t, tx, place, session, reported)
					return nil
				}); err != nil {
					t.Fatalf("commit the report: %v", err)
				}
			}
			press := apitest.NewDispatchRequest(t, http.MethodDelete, place.removePath+"/"+session, nil, "alice")
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, press.WithContext(context.WithValue(press.Context(), beforeRequestsAreRead{}, reportOnceCommitted)))
			if named := apitest.RequestNamedBy(t, "a press whose request is reported once it is stored", response); named != reported {
				t.Fatalf("the press stored request %d, and the report before its second read names %d", named, reported)
			}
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	for at, sender := range []struct {
		name, build, capabilities, prefer string
		refused                           bool
	}{
		{name: "a page that names no capability", build: apitest.EarlierPageBuild, refused: true},
		{name: "a page that names another capability", build: apitest.EarlierPageBuild, capabilities: contracts.WebCapabilityDocumentDelete, refused: true},
		{
			name: "a page that names the capability", build: apitest.CurrentPageBuild,
			capabilities: contracts.WebCapabilityDocumentDelete + ", " + webcaps.UnsubscribeRequest,
		},
		{name: "a caller that names no page"},
		{name: "a caller that names no page and prefers the recipients", prefer: core.RecipientPreference},
	} {
		for index, place := range rig.removals {
			t.Run(sender.name+"/"+place.name, func(t *testing.T) {
				session := fmt.Sprintf("ses_page_%d_%d", at, index)
				rig.Follow(session, place.topic)
				attempts := rig.attempts()
				request := apitest.NewDispatchRequest(t, http.MethodDelete, place.removePath+"/"+session, nil, "alice")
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
				code, words := testserver.RefusalOf(t, response)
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_keyed_%d", index)
			rig.Follow(session, place.topic)
			send := func(key string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.KeyedRequest(t, rig.handler, http.MethodDelete, place.removePath+"/"+session, nil, "alice", key)
			}
			attempts := rig.attempts()
			first := send("press-" + session)
			rig.requireUnsubscribeTaken(t, "the first send", place, session, first)
			again := send("press-" + session)
			rig.requireUnsubscribeTaken(t, "the same press sent again", place, session, again)
			if apitest.Replayed(first) || !apitest.Replayed(again) {
				t.Fatalf("replayed: first %v, again %v, want the second answered from the first", apitest.Replayed(first), apitest.Replayed(again))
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	user := model.Actor{Kind: "user", ID: "alice", Proven: true}
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_topics_%d", index)
			rig.Follow(session, place.topic, place.topic)
			open := []string{place.second, place.topic}
			testserver.SeedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
				SessionID: session, By: user, Topics: open,
			}, time.Time{})

			rig.requireUnsubscribeTaken(t, "unsubscribe", place, session, rig.press(t, place, session))

			rig.requireRequests(t, place, session, open, []string{place.topic, place.second})
			calls := rig.listener.UnsubscribeCalls()
			if last := calls[len(calls)-1]; last.SessionID != session || !slices.Equal(last.Topics, []string{place.topic}) {
				t.Fatalf("the listener was asked to end %#v, want only what its record of %s holds", last, session)
			}
		})
	}
}

func TestTheSubscriberListAddsTheSessionsWithAnOpenRequestThatTheListenerKnows(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	rig.register("ses_follower", "Follower", 600)
	rig.register("ses_working", "Working", 500)
	rig.register("ses_listed", "Listed", 400)
	rig.register("ses_wide", "Wide", 200)
	rig.register("ses_both", "Both", 100)
	rig.listener.Sessions = append(rig.listener.Sessions, map[string]any{
		"session_id": "ses_silent", "title": "Silent", "state": envoy.StateUnresponsive, "last_seen": 350,
	})
	rig.listener.StoppedSessions = map[string]listenerwire.StoppedSessionInfo{
		"ses_away": {SessionID: "ses_away", State: envoy.StateStopped, Title: "Away", LastSeen: 300},
	}
	rig.listener.HandedOver = map[string]bool{"ses_handed_over": true}
	var topics, broader []string
	for _, place := range rig.places[:2] {
		topics, broader = append(topics, place.topic), append(broader, place.broader)
	}
	rig.Follow("ses_follower", topics...)
	rig.Follow("ses_listed", topics...)
	rig.Follow("ses_wide", broader...)
	rig.Follow("ses_both", slices.Concat(topics, broader)...)
	readsOf := func(t *testing.T, place unsubscribePlace) ([]conversationkit.SubscriberForTest, []string, [][]string) {
		t.Helper()
		rig.listener.Mu.Lock()
		rig.listener.Requests = nil
		rig.listener.Mu.Unlock()
		rows := rig.Rows(t, place)
		var named [][]string
		for _, line := range rig.listener.RequestLines() {
			if query, found := strings.CutPrefix(line, "GET /v1/sessions?"); found {
				values, err := url.ParseQuery(query)
				if err != nil {
					t.Fatalf("parse the sessions read %q: %v", line, err)
				}
				named = append(named, strings.Split(values.Get("ids"), ","))
			}
		}
		return rows, slices.Sorted(slices.Values(rig.listener.IDsReadUnder("/v1/registry/"))), named
	}
	listed := []string{"ses_both", "ses_follower", "ses_listed", "ses_wide"}
	for _, place := range rig.places {
		rows, reads, named := readsOf(t, place)
		if len(rows) != 4 || len(reads) != 0 {
			t.Fatalf("%s with no open request: rows %+v and registry reads %v, want four rows and no read", place.name, rows, reads)
		}
		if both := rows[3]; both.SessionID != "ses_both" || !both.Removable || both.UnsubscribeRequested || both.Via != place.broader {
			t.Fatalf("%s: the row of a session that follows the place and all of its project = %+v, want it removable, via %s", place.name, both, place.broader)
		}
		if want := [][]string{listed}; !reflect.DeepEqual(named, want) {
			t.Fatalf("%s with no open request: the sessions reads name %v, want %v", place.name, named, want)
		}
	}

	user := model.Actor{Kind: "user", ID: "alice"}
	for _, place := range rig.places[:2] {
		for _, session := range []string{"ses_working", "ses_listed", "ses_silent", "ses_away", "ses_wide", "ses_both", "ses_handed_over", "ses_unknown"} {
			for _, requested := range [][]string{{place.topic}, {place.topic, place.second}} {
				testserver.SeedUnsubscribeEvent(t, rig.database, place.own, "subscription.remove_requested", user, model.SubscriptionRemovedEventPayload{
					SessionID: session, By: user, Topics: requested,
				}, time.Time{})
			}
		}
	}
	for _, place := range rig.places {
		t.Run(place.name, func(t *testing.T) {
			live := func(id, title string, lastSeen int64, topics ...string) conversationkit.SubscriberForTest {
				return conversationkit.SubscriberForTest{
					SessionID: id, Title: title, Live: true, State: envoy.StateLive, LastSeen: lastSeen, Topics: topics,
					Removable: true, UnsubscribeRequested: true,
				}
			}
			follower := live("ses_follower", "Follower", 600, place.topic)
			follower.UnsubscribeRequested = false
			wide := live("ses_wide", "Wide", 200, place.broader)
			wide.Via = place.broader
			both := live("ses_both", "Both", 100, place.topic, place.broader)
			both.Via = place.broader
			want := []conversationkit.SubscriberForTest{
				follower,
				live("ses_working", "Working", 500, place.topic, place.second),
				live("ses_listed", "Listed", 400, place.topic),
				{
					SessionID: "ses_silent", Title: "Silent", State: envoy.StateUnresponsive, LastSeen: 350,
					Topics: []string{place.topic, place.second}, Removable: true, UnsubscribeRequested: true,
				},
				{
					SessionID: "ses_away", Title: "Away", State: envoy.StateStopped, LastSeen: 300,
					Topics: []string{place.topic, place.second}, Removable: true, UnsubscribeRequested: true,
				},
				wide,
				both,
			}
			rows, reads, named := readsOf(t, place)
			if !reflect.DeepEqual(rows, want) {
				t.Fatalf("subscribers = %+v, want %+v", rows, want)
			}
			if want := []string{"ses_away", "ses_handed_over", "ses_unknown"}; !slices.Equal(reads, want) {
				t.Fatalf("the list read %v at the listener's registry, want each session that no list names, once: %v", reads, want)
			}
			unlisted := []string{"ses_away", "ses_handed_over", "ses_silent", "ses_unknown", "ses_working"}
			if want := [][]string{listed, unlisted}; !reflect.DeepEqual(named, want) {
				t.Fatalf("the sessions reads name %v, want one for the followers and one for every other requested session: %v", named, want)
			}
		})
	}

	rig.listener.Mu.Lock()
	rig.listener.RefuseRegistry = true
	rig.listener.Mu.Unlock()
	for _, place := range rig.places {
		t.Run(place.name+", where a session's read fails", func(t *testing.T) {
			refused := apitest.DispatchRequest(t, rig.handler, http.MethodGet, place.path, nil, "alice")
			if strings.HasPrefix(place.path, "/api/v2/") {
				rig.contract.HoldStatusOrDefault(t, place.list, refused)
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusServiceUnavailable || refusal.Code != apicode.EnvoyUnavailable.Name() {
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Tracer: client})
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_left_%d", index)
			rig.Follow(session, place.topic)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			client.mu.Lock()
			client.leave = leave
			client.mu.Unlock()
			request := apitest.NewDispatchRequest(t, http.MethodDelete, place.removePath+"/"+session, nil, "alice").WithContext(ctx)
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
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key1 := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue one")
	created2 := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue two",
	}, "alice")
	if created2.Code != http.StatusCreated {
		t.Fatalf("create second issue: status=%d body=%s", created2.Code, created2.Body.String())
	}
	key2 := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created2).Key
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"wide": {"notifications.dispatch.>"},
	}, nil)
	handler := testserver.NewSubscribersHandler(t, database, envoyURL)

	before := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key1+"/subscribers", nil, "alice")
	rows := apitest.DecodeBody[[]map[string]any](t, before)
	if len(rows) != 1 || rows[0]["session_id"] != "wide" || rows[0]["removable"] != false ||
		rows[0]["via"] != "notifications.dispatch.>" {
		t.Fatalf("subscribers before = %#v, want the wide subscriber marked non-removable", rows)
	}

	response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+key1+"/subscribers/wide", nil, "alice")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"NOT_REMOVABLE"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if calls := listener.UnsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("listener unsubscribe calls = %#v, want none — the wildcard must never be removed", calls)
	}

	after := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key2+"/subscribers", nil, "alice")
	if rows := apitest.DecodeBody[[]map[string]any](t, after); len(rows) != 1 || rows[0]["session_id"] != "wide" {
		t.Fatalf("subscribers of the other issue after the refused unsubscribe = %#v, want \"wide\" still present", rows)
	}
}

// The listener stores a record's topics sorted (store.MergedTopics), and a build that reads the
// record whole keeps that order, so the removal names and removes topics in the stored order
// however the route's base subjects are read and merged: the topic a 409 NOT_REMOVABLE names is the
// first matching one in that order, and the topics of subscription.remove_requested and of the
// listener's unsubscribe are the exact ones in that order. One row's record holds a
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
			status:  http.StatusAccepted,
			removed: []string{"notifications.dispatch.issue.ALPHA.ZED-1.>", "notifications.dispatch.issue.ZED-1.>"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if !slices.IsSorted(row.stored) {
				t.Fatalf("the row's record %q is not sorted, as the listener stores one", row.stored)
			}
			database := storetest.Open(t)
			bootstrap := testserver.NewSubscribersHandler(t, database, "")
			if strings.HasPrefix(row.key, row.project+"-") {
				if created := testserver.CreateTestIssue(t, bootstrap, row.project, "Followed issue"); created != row.key {
					t.Fatalf("created issue %s, want %s", created, row.key)
				}
			} else {
				if created := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": row.project, "name": row.project}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("create project %s: status=%d body=%s", row.project, created.Code, created.Body.String())
				}
				apitest.SeedExec(t, database, "an issue whose stored project differs from its key prefix", `
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('`+row.key+`', '`+row.project+`', 1, 'Stored issue', '{"kind":"user","id":"alice"}', 'U')
				`)
			}
			envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{"follower": slices.Clone(row.stored)}, nil)
			handler := testserver.NewSubscribersHandler(t, database, envoyURL)

			response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+row.key+"/subscribers/follower", nil, "alice")
			if response.Code != row.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), row.status)
			}
			if row.names != "" {
				refusal := apitest.DecodeBody[struct {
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
			for _, call := range listener.UnsubscribeCalls() {
				unsubscribed = append(unsubscribed, call.Topics)
			}
			if !reflect.DeepEqual(unsubscribed, want) {
				t.Errorf("the listener's unsubscribes = %q, want %q, the exact topics in the stored order", unsubscribed, want)
			}
			log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+row.key+"/events", nil, "alice")
			var requested [][]string
			for _, event := range apitest.DecodeBody[[]struct {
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

func TestTwoUnsubscribesAtOnceAreTwoRequests(t *testing.T) {
	t.Parallel()
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	ctx := context.Background()
	for index, place := range rig.removals {
		t.Run(place.name, func(t *testing.T) {
			session := fmt.Sprintf("ses_at_once_%d", index)
			rig.Follow(session, place.topic)
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder of the owner's lock: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := rig.deps.Events.LockOwners(ctx, holder, core.OwnerEventForTest(place.own, "", model.Actor{}, nil)); err != nil {
				t.Fatalf("take the owner's lock: %v", err)
			}
			answered := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				request := apitest.NewDispatchRequest(t, http.MethodDelete, place.removePath+"/"+session, nil, "alice")
				go func() {
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					answered <- response
				}()
			}
			apitest.AwaitMarkTurnPlaces(t, rig.database, holder, 1, 1, answered)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the owner's lock: %v", err)
			}
			var named []int64
			for range 2 {
				named = append(named, apitest.RequestNamedBy(t, "one of two presses at once", apitest.AwaitResponse(t, answered)))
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
	rig := newUnsubscribeRig(t, testserver.TestServerOptions{})
	testserver.CreateTestIssue(t, rig.handler, "NOISE", "A long log")
	apitest.SeedExec(t, rig.database, "the issues of a long event log", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'NOISE-' || n, 'NOISE', n, 'Noise', '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 4, '0')
		from generate_series(2, 501) n`)
	apitest.SeedExec(t, rig.database, "a long event log", `
		set local session_replication_role = replica;
		with written as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'NOISE-' || 2 + n % 500, 1000 + n,
				case n % 10 when 0 then 'subscription.removed' when 1 then 'subscription.remove_requested' else 'issue.updated' end,
				'{"kind":"user","id":"alice"}', jsonb_build_object('session_id', 'ses_noise_' || n % 1000), false
			from generate_series(1, 50000) n
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written`)
	if err := testdb.ExecSetupMaintenance(ctx, rig.database.Pool, `analyze events`); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		column     string
		value      any
		key, index string
	}{
		{access.SubscriptionSessionColumnForTest, "ses_noise_1", "session_id", "events_subscription_session"},
		{"issue_key", *rig.places[0].own.IssueKey, "issue_key", ""},
		{"artifact_id", *rig.places[1].own.ArtifactID, "artifact_id", ""},
	} {
		tx, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the read by %s: %v", read.column, err)
		}
		recorded := &explaintest.RecordedTx{Tx: tx}
		if _, err := core.UnsubscribeRequestsForTest(ctx, recorded, read.column, read.value); err != nil {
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
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	issuer := apitest.NewServiceTokenIssuer(t)
	brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL, Oidc: issuer.Verifier(t)})
	fixture := testserver.SeedProject(t, brokered, apitest.BrokerTestProject, "Proven removals")
	read := brokered.AsPerson(t, http.MethodGet, "/api/v1/artifacts/"+fixture.Document, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the project document: status=%d body=%s", read.Code, read.Body.String())
	}
	rig := unsubscribeRig{
		handler: brokered.Handler, database: brokered.Database, deps: brokered.Deps, listener: listener,
		contract: testserver.NewTourContract(t),
		places:   unsubscribePlaces(t, fixture.Issue, apitest.DecodeBody[documentkit.ArtifactReadForTest](t, read).Artifact),
	}
	const session, another = apitest.BrokerTestSession, "ses_another"
	caller := testserver.NewBrokerCaller(t)
	for _, proven := range []string{session, another} {
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Session = proven
		brokered.Broker.Says("a-token-of-"+proven, answer)
	}
	unproven := []struct{ name, token string }{
		{"the shared token", "agent-token"},
		{"a service account's token", issuer.MintMethod(t, apitest.ServiceTokenAudience)},
		{"a personal token without the person scope", testserver.PersonalTokenHolding(t, rig.database)},
	}
	person := testserver.PersonalTokenHolding(t, rig.database, model.ScopePerson)
	naming := func(session string) map[string]any {
		return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
	}
	type sender func(t *testing.T, method, path string) *httptest.ResponseRecorder
	bearer := func(token string, body map[string]any) sender {
		return func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.AgentRequest(t, rig.handler, method, path, body, token)
		}
	}
	proving := func(proven string, body map[string]any) sender {
		return func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			t.Helper()
			return brokered.Serve(caller.Presenting(t, method, path, "a-token-of-"+proven, body))
		}
	}
	testserver.AwaitSettledDocuments(t, rig.database)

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
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from event_delivery where `+where).Scan(&found); err != nil {
			t.Fatalf("count the events where %s: %v", where, err)
		}
		return found
	}
	for _, place := range rig.places {
		for _, refusal := range refusals {
			t.Run(place.name+"/"+refusal.name, func(t *testing.T) {
				rig.Follow(session, place.topic)
				listed := rig.rowsOf(t, place, session)
				if len(listed) != 1 {
					t.Fatalf("the list shows %+v before the removal, want the session once", listed)
				}
				events, asked := count(t, "true"), rig.Asked()
				response := refusal.send(t, http.MethodDelete, place.removePath+"/"+session)
				challenge := ""
				if refusal.code == apicode.OAuthScopeRequired {
					challenge = core.InsufficientScopeChallengeForTest(model.ScopePerson)
				}
				rig.contract.HoldStatusOrDefault(t, place.removal, response)
				refused := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
				if response.Code != refusal.code.Status() || refused.Code != refusal.code.Name() || refused.Error != refusal.words ||
					response.Header().Get("WWW-Authenticate") != challenge {
					t.Errorf("status=%d challenge=%q body=%s, want %d %s, the challenge %q and the words %q", response.Code,
						response.Header().Get("WWW-Authenticate"), response.Body.String(), refusal.code.Status(), refusal.code.Name(), challenge, refusal.words)
				}
				if written := count(t, "true") - events; written != 0 {
					t.Errorf("the refused removal wrote %d events, want none", written)
				}
				if calls := rig.Asked() - asked; calls != 0 {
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
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	client := envoybustest.TestClient(t, uri)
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
		info, err := js.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		var items []contracts.Envelope
		for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
			message, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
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
			case strings.HasPrefix(item.Topic, contracts.DispatchIssueSubject(apitest.BrokerTestProject, fixture.Issue, "")):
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
				Kind: "session", ID: session, Owner: new(apitest.BrokerTestPerson), Project: new(apitest.BrokerTestProject), Proven: true,
				Act: &model.ActorAct{Session: session, SessionProven: true},
			}},
			{"a person's cookie", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, rig.handler, method, path, nil, "alice")
			}, model.Actor{Kind: "user", ID: "alice", Proven: true}},
		} {
			t.Run(place.name+"/"+removal.name, func(t *testing.T) {
				rig.Follow(session, place.topic)
				rig.requireUnsubscribeTaken(t, "the removal", place, session, removal.send(t, http.MethodDelete, place.removePath+"/"+session))
				requests := rig.Stored(t, place, session)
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
		rig.Follow(session, place.topic)
		request := fmt.Sprint(apitest.RequestNamedBy(t, "the removal", rig.press(t, place, session)))
		if !slices.ContainsFunc(sent(t), func(item contracts.Envelope) bool {
			return item.Topic == contracts.LegacyAgentSubject(session) && item.SourceEventID == request
		}) {
			t.Errorf("the stream holds no message of request %s on %s", request, contracts.LegacyAgentSubject(session))
		}
	})
	unfollow := testserver.TableRoute(t, "DELETE /api/v2/asks/{id}/followers/{session_id}")
	threadFollowers := testserver.TableRoute(t, "GET /api/v2/comments/{id}/followers")
	for _, followed := range []struct{ name, path, read string }{
		{"the ask on v1", "/api/v1/asks/" + fixture.Ask, "/api/v1/asks/" + fixture.Ask},
		{"the ask on v2", "/api/v2/asks/" + fixture.Ask, "/api/v1/asks/" + fixture.Ask},
		{"the comment thread on v1", "/api/v1/comments/" + fixture.Comment, "/api/v2/comments/" + fixture.Comment + "/followers"},
		{"the comment thread on v2", "/api/v2/comments/" + fixture.Comment, "/api/v2/comments/" + fixture.Comment + "/followers"},
	} {
		path := followed.path + "/followers/" + session
		follows := func(t *testing.T) bool {
			t.Helper()
			read := brokered.AsPerson(t, http.MethodGet, followed.read, nil)
			if read.Code != http.StatusOK {
				t.Fatalf("read the followers: status=%d body=%s", read.Code, read.Body.String())
			}
			if strings.HasPrefix(followed.read, "/api/v1/asks/") {
				return slices.Contains(apitest.FollowerSessions(apitest.DecodeBody[askroutes.AskRead](t, read).Followers), session)
			}
			rig.contract.Hold(t, threadFollowers, read)
			return slices.ContainsFunc(apitest.DecodeBody[conversations.CommentThreadFollowersForTest](t, read).Followers, func(follower conversations.CommentThreadFollowerForTest) bool {
				return follower.SessionID == session
			})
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
			if strings.HasPrefix(path, "/api/v2/") {
				rig.contract.HoldStatusOrDefault(t, unfollow, refused)
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != apicode.FollowerForbidden.Name() || !follows(t) {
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
				if strings.HasPrefix(path, "/api/v2/") {
					rig.contract.Hold(t, unfollow, ended)
				}
			})
		}
	}

	listRoute := testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	reportRoute := testserver.TableRoute(t, "PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report")
	for _, credential := range unproven {
		t.Run("the open requests/"+credential.name, func(t *testing.T) {
			place, requests := rig.places[0], "/api/v2/agents/"+session+"/unsubscribe-requests"
			rig.Follow(session, place.topic)
			rig.requireUnsubscribeTaken(t, "the press", place, session, rig.press(t, place, session))
			open := func() core.PageForTest[access.UnsubscribeRequestForTest] {
				t.Helper()
				read := bearer(credential.token, nil)(t, http.MethodGet, requests)
				if read.Code != http.StatusOK {
					t.Fatalf("read the open requests: status=%d body=%s, want 200", read.Code, read.Body.String())
				}
				rig.contract.Hold(t, listRoute, read)
				return apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, read)
			}
			before := open()
			if len(before.Items) == 0 {
				t.Fatal("the session has no open request after a press")
			}
			reported := bearer(credential.token, naming(session))(t, http.MethodPut, requests+"/"+before.Items[0].EventID+"/report")
			if reported.Code != http.StatusNoContent {
				t.Fatalf("report a request: status=%d body=%s, want 204", reported.Code, reported.Body.String())
			}
			rig.contract.Hold(t, reportRoute, reported)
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
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue")
	hiddenKey := testserver.CreateTestIssue(t, bootstrap, "HIDE", "Hidden issue")
	apitest.SeedExec(t, database, "the second project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	for _, session := range []string{"planner", "watcher", "reviewer"} {
		apitest.SeedSession(t, database, session, "TEST")
	}
	topic := contracts.LegacyDispatchIssueSubject(key, ">")
	hiddenTopic := contracts.LegacyDispatchIssueSubject(hiddenKey, ">")
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"planner": {topic, hiddenTopic}, "watcher": {topic, hiddenTopic}, "reviewer": {topic}, "scribe": {hiddenTopic},
	}, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database, EnvoyURL: envoyURL})
	handler := rig.Handler
	caller := testserver.NewBrokerCaller(t)
	removeAs := func(session, path string) *httptest.ResponseRecorder {
		t.Helper()
		token, answer := "a-token-of-"+session, apitest.LiveNamedToken(caller.Jkt)
		answer.Session, answer.Projects = session, []string{"TEST"}
		rig.Broker.Says(token, answer)
		return rig.Serve(caller.Presenting(t, http.MethodDelete, path, token, nil))
	}
	contract, removalRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "DELETE /api/v2/issues/{key}/subscribers/{session_id}")
	naming := func(session string) map[string]any {
		return map[string]any{"actor": map[string]any{"kind": "session", "id": session}}
	}
	removed := func(t *testing.T, session string) bool {
		t.Helper()
		return slices.ContainsFunc(listener.UnsubscribeCalls(), func(call apitest.UnsubscribeCall) bool {
			return call.SessionID == session && slices.Equal(call.Topics, []string{topic})
		})
	}
	removedBy := func(t *testing.T, session string) model.Actor {
		t.Helper()
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/events?limit=200", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("read events: status=%d body=%s", listed.Code, listed.Body.String())
		}
		events := apitest.DecodeBody[[]core.ScopedEvent](t, listed)
		for index := len(events) - 1; index >= 0; index-- {
			if events[index].Type != "subscription.remove_requested" {
				continue
			}
			served, err := json.Marshal(events[index].Payload)
			if err != nil {
				t.Fatalf("encode the served %s payload: %v", events[index].Type, err)
			}
			var removal model.SubscriptionRemovedEventPayload
			if err := json.Unmarshal(served, &removal); err != nil {
				t.Fatalf("decode the served %s payload %s: %v", events[index].Type, served, err)
			}
			if removal.SessionID == session {
				return removal.By
			}
		}
		t.Fatalf("no subscription.remove_requested of %s among the issue's events: %+v", session, events)
		return model.Actor{}
	}

	base := "/api/v2/issues/" + key + "/subscribers/"
	for _, own := range []struct{ session, other string }{
		{"planner", "watcher"},
		{"watcher", "reviewer"},
	} {
		refused := removeAs(own.session, base+own.other)
		contract.HoldStatusOrDefault(t, removalRoute, refused)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.Name() ||
			refused.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopePerson) {
			t.Fatalf("%s removing %s's subscription: status=%d challenge=%q body=%s, want 403 OAUTH_SCOPE_REQUIRED naming the person scope",
				own.session, own.other, refused.Code, refused.Header().Get("WWW-Authenticate"), refused.Body.String())
		}
		if removed(t, own.other) {
			t.Fatalf("the refused removal of %s's subscription reached the listener", own.other)
		}

		taken := removeAs(own.session, base+own.session)
		if taken.Code != http.StatusAccepted {
			t.Fatalf("%s removing its own subscription: status=%d body=%s, want 202", own.session, taken.Code, taken.Body.String())
		}
		contract.Hold(t, removalRoute, taken)
		if !removed(t, own.session) {
			t.Fatalf("%s's removal of its own subscription reached no listener unsubscribe: %#v", own.session, listener.UnsubscribeCalls())
		}
		if by := removedBy(t, own.session); by.Kind != "session" || by.ID != own.session {
			t.Fatalf("%s's removal of its own subscription is recorded as %#v, want the session", own.session, by)
		}
	}

	for _, removal := range []struct{ named, path string }{{"planner", "planner"}, {"planner", "watcher"}} {
		target := "/api/v2/issues/" + hiddenKey + "/subscribers/" + removal.path
		hidden := apitest.AgentRequest(t, handler, http.MethodDelete, target, naming(removal.named), "agent-token")
		contract.HoldStatusOrDefault(t, removalRoute, hidden)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, hidden); hidden.Code != http.StatusNotFound || refusal.Code != apicode.IssueNotFound.Name() {
			t.Fatalf("the shared token naming %s at %s: status=%d body=%s, want 404 ISSUE_NOT_FOUND",
				removal.named, target, hidden.Code, hidden.Body.String())
		}
	}
	hiddenRemovals := func() int {
		return len(slices.DeleteFunc(listener.UnsubscribeCalls(), func(call apitest.UnsubscribeCall) bool {
			return !slices.Contains(call.Topics, hiddenTopic)
		}))
	}
	if calls := hiddenRemovals(); calls != 0 {
		t.Fatalf("the refused removals at %s reached the listener %d times, want none", hiddenKey, calls)
	}
	owner := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+hiddenKey+"/subscribers/watcher", nil, "alice")
	if owner.Code != http.StatusAccepted || hiddenRemovals() != 1 {
		t.Fatalf("the private project's owner removing watcher's subscription to %s: status=%d body=%s, want 202 and one removal",
			hiddenKey, owner.Code, owner.Body.String())
	}

	personToken := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	person := apitest.AgentRequest(t, handler, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/reviewer", nil, personToken)
	if person.Code != http.StatusAccepted || !removed(t, "reviewer") {
		t.Fatalf("a personal token holding the person scope removing reviewer's subscription: status=%d body=%s, want 202",
			person.Code, person.Body.String())
	}
	if by := removedBy(t, "reviewer"); by.Kind != "user" || by.ID != "alice" {
		t.Fatalf("the person's removal of reviewer's subscription is recorded as %#v, want alice", by)
	}

	before := hiddenRemovals()
	target := "/api/v2/issues/" + hiddenKey + "/subscribers/planner"
	taken := apitest.AgentRequest(t, handler, http.MethodDelete, target, map[string]any{}, personToken)
	contract.HoldStatusOrDefault(t, removalRoute, taken)
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, taken); taken.Code != http.StatusNotFound || refusal.Code != apicode.IssueNotFound.Name() {
		t.Fatalf("a personal token holding the person scope and listing no project at %s: status=%d body=%s, want 404 ISSUE_NOT_FOUND",
			target, taken.Code, taken.Body.String())
	}
	if calls := hiddenRemovals() - before; calls != 0 {
		t.Fatalf("the refused removals of a token listing no project at %s reached the listener %d times, want none", hiddenKey, calls)
	}
}

type askedDirectory struct {
	envoy.Directory
	askers  []envoy.Asker
	refused int
}

func (d *askedDirectory) Unsubscribe(ctx context.Context, sessionID string, topics []string, asker envoy.Asker) ([]string, error) {
	d.askers = append(d.askers, asker)
	if len(d.askers) <= d.refused {
		return nil, envoy.ErrUnavailable
	}
	return d.Directory.Unsubscribe(ctx, sessionID, topics, asker)
}

func TestARemovalTellsTheDirectoryWhoAsks(t *testing.T) {
	t.Parallel()
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	directory := &askedDirectory{Directory: rig.Served.Deps.Envoy}
	rig.Served.Deps.Envoy = directory
	key := testserver.CreateTestIssue(t, rig.Handler, "TEST", "Issue")
	topics := []string{contracts.LegacyDispatchIssueSubject(key, ">")}
	listener.Mu.Lock()
	listener.Interests = map[string][]string{"planner": topics, "watcher": topics}
	listener.Mu.Unlock()
	caller := testserver.NewBrokerCaller(t)
	planner := apitest.LiveNamedToken(caller.Jkt)
	planner.Session, planner.Projects = "planner", []string{"TEST"}
	rig.Broker.Says("a-token-of-planner", planner)

	subscribers := "/api/v2/issues/" + key + "/subscribers/"
	own := rig.Serve(caller.Presenting(t, http.MethodDelete, subscribers+"planner", "a-token-of-planner", nil))
	person := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, subscribers+"watcher", nil, "alice")
	if own.Code != http.StatusAccepted || person.Code != http.StatusAccepted {
		t.Fatalf("planner's own removal: status=%d body=%s; a person's: status=%d body=%s; want 202 each",
			own.Code, own.Body.String(), person.Code, person.Body.String())
	}
	contract, removalRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "DELETE /api/v2/issues/{key}/subscribers/{session_id}")
	contract.Hold(t, removalRoute, own)
	contract.Hold(t, removalRoute, person)
	if want := []envoy.Asker{{SessionID: "planner"}, {}}; !slices.Equal(directory.askers, want) {
		t.Fatalf("the directory was told the askers %+v, want planner and then a person: %+v", directory.askers, want)
	}
}

func TestUnsubscribeOnV2ReadsAnEmptyChunkedBodyOnce(t *testing.T) {
	t.Parallel()
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	fixture := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Chunked removals")
	read := rig.AsPerson(t, http.MethodGet, "/api/v1/artifacts/"+fixture.Document, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("read the project document %s: status=%d body=%s", fixture.Document, read.Code, read.Body.String())
	}
	document := apitest.DecodeBody[documentkit.ArtifactReadForTest](t, read)
	issueTopic := contracts.LegacyDispatchIssueSubject(fixture.Issue, ">")
	documentTopic := contracts.DispatchDocumentSubject(document.Project, document.Slug, ">")
	listener.Mu.Lock()
	listener.Interests[apitest.BrokerTestSession] = []string{issueTopic, documentTopic}
	listener.Mu.Unlock()
	caller := testserver.NewBrokerCaller(t)
	const token = "a-session-token"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))

	contract := testserver.NewTourContract(t)
	for _, removal := range []struct{ route, path, topic string }{
		{"DELETE /api/v2/issues/{key}/subscribers/{session_id}", "/api/v2/issues/" + fixture.Issue + "/subscribers/" + apitest.BrokerTestSession, issueTopic},
		{"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}", "/api/v2/artifacts/" + fixture.Document + "/subscribers/" + apitest.BrokerTestSession, documentTopic},
	} {
		request := caller.Presenting(t, http.MethodDelete, removal.path, token, nil)
		request.Body = io.NopCloser(strings.NewReader(""))
		request.ContentLength = -1
		request.TransferEncoding = []string{"chunked"}
		request.Header.Set("Content-Type", "application/json")
		removed := rig.Serve(request)
		if removed.Code != http.StatusAccepted {
			t.Fatalf("DELETE %s by its session with an empty chunked body: status=%d body=%s, want 202",
				removal.path, removed.Code, removed.Body.String())
		}
		contract.Hold(t, testserver.TableRoute(t, removal.route), removed)
		if !slices.ContainsFunc(listener.UnsubscribeCalls(), func(call apitest.UnsubscribeCall) bool {
			return call.SessionID == apitest.BrokerTestSession && slices.Equal(call.Topics, []string{removal.topic})
		}) {
			t.Fatalf("DELETE %s reached no listener unsubscribe of %s: %#v", removal.path, removal.topic, listener.UnsubscribeCalls())
		}
	}
}

func TestUnsubscribeArtifactSessionRejectsIssueLinkedArtifacts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Issue")
	uploaded := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice")
	artifactID := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded).Artifact.ID
	envoyURL, _ := testserver.NewFakeListener(t, nil, nil)
	handler := testserver.NewSubscribersHandler(t, database, envoyURL)

	response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+artifactID+"/subscribers/planner", nil, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_LINKED"`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestDocumentUnsubscribeKeepsDeletedStateBeforeSessionRefusal(t *testing.T) {
	t.Parallel()
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Document subscriber boundaries", "# Spec\n")
	deleted := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Deleted subscriber notes", "# Retained\n")
	live := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Live subscriber notes", "# Live\n")
	const sessionA, sessionB = "document-remover-a", "document-subscriber-b"
	const token = "document-remover"
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveJobNamedToken(caller.Jkt)
	answer.Session = sessionA
	rig.Broker.Says(token, answer)
	deletedTopic := contracts.DispatchDocumentSubject(deleted.Project, deleted.Slug, ">")
	liveTopic := contracts.DispatchDocumentSubject(live.Project, live.Slug, ">")
	original := []string{deletedTopic, liveTopic, "notifications.agent." + sessionB}
	listener.Mu.Lock()
	listener.Interests[sessionB] = slices.Clone(original)
	listener.Mu.Unlock()
	apitest.MarkDeleted(t, rig.Database, deleted.ID, 1)
	retained := func(t *testing.T) {
		t.Helper()
		if rows := apitest.CountRows(t, rig.Database, `
			select count(*) from artifacts a join artifact_deletions d on d.artifact_id = a.id
			where a.id = $1 and a.project_key = $2 and a.issue_key is null and a.session_id is null
			  and d.deleted_at is not null and d.deleted_by is not null and d.delete_count = 1
		`, deleted.ID, apitest.BrokerTestProject); rows != 1 {
			t.Fatalf("the retained project document has %d marked artifact rows, want one", rows)
		}
	}
	unchanged := func(t *testing.T, calls int, events int64) {
		t.Helper()
		listener.Mu.Lock()
		got := slices.Clone(listener.Interests[sessionB])
		listener.Mu.Unlock()
		if !slices.Equal(got, original) {
			t.Errorf("subscriber B's interests = %v, want unchanged %v", got, original)
		}
		if got := len(listener.UnsubscribeCalls()); got != calls {
			t.Errorf("listener unsubscribe calls = %d, want %d", got, calls)
		}
		if got := apitest.CountRows(t, rig.Database, `
			select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
		`); got != events {
			t.Errorf("subscription events = %d, want %d", got, events)
		}
	}
	contract, removalRoute := testserver.NewTourContract(t), testserver.TableRoute(t, "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}")
	requireRefusal := func(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		contract.HoldStatusOrDefault(t, removalRoute, response)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != status || refusal.Code != code {
			t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
	}
	requireDeleted := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
		t.Helper()
		contract.HoldStatusOrDefault(t, removalRoute, response)
		if refusal := apitest.DecodeBody[core.ArtifactDeletedBody](t, response); response.Code != http.StatusGone || refusal.Code != "ARTIFACT_DELETED" {
			t.Errorf("%s: status=%d body=%s, want 410 ARTIFACT_DELETED", what, response.Code, response.Body.String())
		}
	}
	retained(t)
	const base = "/api/v2/artifacts/"
	t.Run("v2", func(t *testing.T) {
		listener.Mu.Lock()
		listener.Interests[sessionA] = []string{liveTopic}
		listener.Mu.Unlock()
		calls := len(listener.UnsubscribeCalls())
		events := apitest.CountRows(t, rig.Database, `
			select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
		`)
		wrong := rig.Serve(caller.Presenting(t, http.MethodDelete, base+live.ID+"/subscribers/"+sessionB, token, nil))
		requireRefusal(t, "another session's live subscription", wrong, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
		unchanged(t, calls, events)

		gone := rig.Serve(caller.Presenting(t, http.MethodDelete, base+deleted.ID+"/subscribers/"+sessionB, token, nil))
		requireDeleted(t, "another session's retained deleted document", gone)
		retained(t)
		unchanged(t, calls, events)

		own := rig.Serve(caller.Presenting(t, http.MethodDelete, base+live.ID+"/subscribers/"+sessionA, token, nil))
		requestID := apitest.RequestNamedBy(t, "the live document's own subscriber", own)
		contract.Hold(t, removalRoute, own)
		listener.Mu.Lock()
		remaining := slices.Clone(listener.Interests[sessionA])
		listener.Mu.Unlock()
		if len(remaining) != 0 {
			t.Errorf("the live document's own subscriber still has interests %v, want none", remaining)
		}
		unchanged(t, calls+1, events+1)
		if rows := apitest.CountRows(t, rig.Database, `
			select count(*) from events where id = $3 and artifact_id = $1 and type = 'subscription.remove_requested'
			  and payload->>'session_id' = $2 and actor->>'kind' = 'session' and actor->>'id' = $2
		`, live.ID, sessionA, requestID); rows != 1 {
			t.Errorf("the own-session removal names event %d, which is not its request", requestID)
		}
	})

	agentFile := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+sessionA+"/artifacts",
		map[string]string{"name": "subscriber-control.png"}, "subscriber-control.png", "image/png", apitest.PngBytes("subscriber control"), apitest.BrokerTestPerson)
	if agentFile.Code != http.StatusCreated {
		t.Fatalf("create agent-owned control: status=%d body=%s", agentFile.Code, agentFile.Body.String())
	}
	agentID := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, agentFile).Artifact.ID
	if response := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "HIDE", "name": "Hidden subscriber notes",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create hidden project: status=%d body=%s", response.Code, response.Body.String())
	}
	hidden := testserver.CreateProjectDocument(t, rig.Handler, "HIDE", "Hidden notes", "# Hidden\n")
	apitest.MarkDeleted(t, rig.Database, hidden.ID, 1)
	apitest.SeedExec(t, rig.Database, "make the marked document's project private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	public := apitest.LiveJobPublicToken(caller.Jkt)
	public.Session = sessionA
	rig.Broker.Says("document-remover-public", public)
	calls := len(listener.UnsubscribeCalls())
	events := apitest.CountRows(t, rig.Database, `
		select count(*) from events where type in ('subscription.remove_requested', 'subscription.removed')
	`)
	t.Run("v2-other-targets", func(t *testing.T) {
		for _, id := range []string{uuid.NewString(), hidden.ID} {
			response := rig.Serve(caller.Presenting(t, http.MethodDelete, base+id+"/subscribers/"+sessionB, "document-remover-public", nil))
			requireRefusal(t, "a missing or hidden document", response, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		}
		for _, target := range []struct{ id, code string }{
			{issue.PrimaryArtifactID, "ARTIFACT_LINKED"},
			{agentID, "ARTIFACT_AGENT_OWNED"},
		} {
			wrong := rig.Serve(caller.Presenting(t, http.MethodDelete, base+target.id+"/subscribers/"+sessionB, "document-remover-public", nil))
			requireRefusal(t, "another session before non-project-document validation", wrong, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
			own := rig.Serve(caller.Presenting(t, http.MethodDelete, base+target.id+"/subscribers/"+sessionA, "document-remover-public", nil))
			requireRefusal(t, "the own session's non-project document", own, http.StatusBadRequest, target.code)
		}
		unchanged(t, calls, events)
		retained(t)
	})

	t.Run("v2-own-session-replay-after-deletion", func(t *testing.T) {
		replayable := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Replayed subscriber notes", "# Replayed\n")
		listener.Mu.Lock()
		listener.Interests[sessionA] = []string{contracts.DispatchDocumentSubject(replayable.Project, replayable.Slug, ">")}
		listener.Mu.Unlock()
		remove := func() *httptest.ResponseRecorder {
			t.Helper()
			request := caller.Presenting(t, http.MethodDelete, "/api/v2/artifacts/"+replayable.ID+"/subscribers/"+sessionA, token, nil)
			request.Header.Set(contracts.IdempotencyKeyHeader, "document-removal-held")
			response := rig.Serve(request)
			contract.HoldStatusOrDefault(t, removalRoute, response)
			return response
		}
		if first := remove(); first.Code != http.StatusAccepted || apitest.Replayed(first) {
			t.Fatalf("the own session's keyed removal: status=%d headers=%v body=%s, want a new 202", first.Code, first.Header(), first.Body.String())
		}
		apitest.MarkDeleted(t, rig.Database, replayable.ID, 1)
		if again := remove(); again.Code != http.StatusAccepted || !apitest.Replayed(again) {
			t.Errorf("the same removal retried once its document is deleted: status=%d headers=%v body=%s, want its saved 202",
				again.Code, again.Header(), again.Body.String())
		}
	})
}

func TestSubscribersListMarksOnlySessionsWithOpenUnsubscribeRequest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "Subscriber marks")
	document := testserver.CreateProjectDocument(t, bootstrap, "TEST", "Notes", "# Notes\n")

	issueTopic := contracts.LegacyDispatchIssueSubject(key, ">")
	docTopic := contracts.DispatchDocumentSubject(document.Project, document.Slug, ">")
	envoyURL, _ := testserver.NewFakeListener(t, map[string][]string{
		"open-session":     {issueTopic, docTopic},
		"reported-session": {issueTopic, docTopic},
		"plain-session":    {issueTopic, docTopic},
	}, []map[string]any{
		{"session_id": "open-session", "title": "Open", "last_seen": 300},
		{"session_id": "reported-session", "title": "Reported", "last_seen": 200},
		{"session_id": "plain-session", "title": "Plain", "last_seen": 100},
	})
	handler := testserver.NewSubscribersHandler(t, database, envoyURL)

	user := model.Actor{Kind: "user", ID: "alice"}
	for _, item := range []struct {
		own   core.OwnerForTest
		topic string
	}{
		{core.IssueOwnerForTest(key), issueTopic},
		{core.DocumentOwnerForTest(document.ID), docTopic},
	} {
		_ = testserver.SeedUnsubscribeEvent(t, database, item.own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
			SessionID: "open-session", By: user, Topics: []string{item.topic},
		}, time.Time{})
		reportedReq := testserver.SeedUnsubscribeEvent(t, database, item.own, "subscription.removed", user, model.SubscriptionRemovedEventPayload{
			SessionID: "reported-session", By: user, Topics: []string{item.topic},
		}, time.Time{})
		repActor := model.Actor{Kind: "session", ID: "reported-session"}
		_ = testserver.SeedUnsubscribeEvent(t, database, item.own, "subscription.removed", repActor, model.SubscriptionRemovedEventPayload{
			SessionID: "reported-session", By: repActor, Topics: []string{item.topic},
			RequestEventID: reportedReq.ID, Reported: true,
		}, time.Time{})
	}

	checkRows := func(t *testing.T, what string, rows []conversationkit.SubscriberForTest, members []map[string]json.RawMessage) {
		t.Helper()
		requested, carried := map[string]bool{}, map[string]bool{}
		for index, row := range rows {
			requested[row.SessionID] = row.UnsubscribeRequested
			_, carried[row.SessionID] = members[index]["unsubscribe_requested"]
		}
		if len(requested) != 3 {
			t.Fatalf("%s: got %d subscribers, want 3: %+v", what, len(requested), rows)
		}
		if !requested["open-session"] {
			t.Errorf("%s: open-session unsubscribe_requested = false (present=%t), want true", what, carried["open-session"])
		}
		for _, sessionID := range []string{"reported-session", "plain-session"} {
			if carried[sessionID] {
				t.Errorf("%s: %s unexpectedly carries unsubscribe_requested=%t", what, sessionID, requested[sessionID])
			}
		}
	}
	contract := testserver.NewTourContract(t)

	for _, target := range []struct {
		what, path, v2Route string
	}{
		{"v1 issue subscribers", "/api/v1/issues/" + key + "/subscribers", ""},
		{"v2 issue subscribers", "/api/v2/issues/" + key + "/subscribers", "GET /api/v2/issues/{key}/subscribers"},
		{"v1 document subscribers", "/api/v1/artifacts/" + document.ID + "/subscribers", ""},
		{"v2 document subscribers", "/api/v2/artifacts/" + document.ID + "/subscribers", "GET /api/v2/artifacts/{id}/subscribers"},
	} {
		t.Run(target.what, func(t *testing.T) {
			resp := apitest.DispatchRequest(t, handler, http.MethodGet, target.path, nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target.what, resp.Code, resp.Body.String())
			}
			if target.v2Route != "" {
				contract.Hold(t, testserver.TableRoute(t, target.v2Route), resp)
				checkRows(t, target.what, apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, resp).Items,
					apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, resp).Items)
			} else {
				checkRows(t, target.what, apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, resp),
					apitest.DecodeBody[[]map[string]json.RawMessage](t, resp))
			}
		})
	}
}
