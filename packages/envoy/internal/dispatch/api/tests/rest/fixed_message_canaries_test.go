//go:build testhooks

package rest_test

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func requireFixedRefusal(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, message, canary string) {
	t.Helper()
	got, text := testserver.RefusalOf(t, response)
	if response.Code != status || got != code || text != message {
		t.Errorf("%s answered %d %s, want %d %s saying %q", name, response.Code, response.Body.String(), status, code, message)
	}
	if strings.Contains(response.Body.String(), canary) {
		t.Errorf("%s answered %s, which holds the upstream's text", name, response.Body.String())
	}
}

func refusingListener(t *testing.T, canary string) *httptest.Server {
	t.Helper()
	body, err := json.Marshal(map[string]string{"error": canary})
	if err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(body)
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

// A subscriber list whose listener refuses its read with words of its own answers 503
// ENVOY_UNAVAILABLE in Dispatch's words on /api/v1 and /api/v2. The listener client's error
// carries those words, and they reach neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields.
func TestAListenersFailureTextReachesNeitherTheSubscriberListNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	listener := refusingListener(t, canary)
	bootstrap, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := testserver.CreateTestIssue(t, bootstrap, "TEST", "A followed issue")
	_, err := envoy.New(listener.URL).ListInterests(t.Context(), "notifications.dispatch.issue."+key)
	apitest.RequireCarries(t, "the listener client's read of the interests", err, canary)
	var logs logtest.Buffer
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	var operations []string
	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/issues/" + key + "/subscribers"
		requireFixedRefusal(t, "GET "+route, apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice"),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not answer", canary)
		operations = append(operations, "GET /api/"+version+"/issues/{key}/subscribers")
	}
	apitest.RequireConversionLog(t, &logs, canary, "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", operations)
}

// A claim of an issue that a session holds, whose listener refuses the read of that session with
// words of its own, answers 503 ENVOY_UNAVAILABLE in Dispatch's words on /api/v1 and /api/v2. The
// listener's words reach neither the answer nor the API's own log, whose line of the conversion
// names the code, the operation and the error's structured fields.
func TestAListenersFailureTextReachesNeitherTheClaimNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	listener := refusingListener(t, canary)
	bootstrap, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := testserver.ClaimIssueKey(t, bootstrap, "todo")
	apitest.SeedExec(t, database, "give the claim to a session", `
		update issues set claimed_by = '{"kind":"session","id":"planner"}', claimed_at = now() where key = $1`, key)
	_, err := envoy.New(listener.URL).Session(t.Context(), "planner")
	apitest.RequireCarries(t, "the listener client's read of the holder", err, canary)
	var logs logtest.Buffer
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	var operations []string
	for _, write := range []struct{ version, method string }{{"v1", http.MethodPost}, {"v2", http.MethodPut}} {
		route := "/api/" + write.version + "/issues/" + key + "/claim"
		requireFixedRefusal(t, write.method+" "+route,
			apitest.BearerRequest(t, handler, write.method, route, map[string]any{"actor": apitest.ClaimActorBody("tester", "tester")}),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not say whether session planner is still working", canary)
		operations = append(operations, write.method+" /api/"+write.version+"/issues/{key}/claim")
	}
	apitest.RequireConversionLog(t, &logs, canary, "dispatch: the Envoy listener did not say whether a claim's holder is still working", "ENVOY_UNAVAILABLE", operations)
}

// A listener call that Dispatch's own window ends is refused in the same fixed words as any other
// the listener did not answer, on /api/v1 and /api/v2. The refusal's log line names the window,
// for the read every route shares and for the read of a claim's holder.
func TestAListenerCallItsWindowEndedNamesTheWindowInTheLogAlone(t *testing.T) {
	t.Parallel()
	const window = 20 * time.Millisecond
	listener := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	testcleanup.Add(t, listener.Close)
	bootstrap, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := testserver.ClaimIssueKey(t, bootstrap, "todo")
	apitest.SeedExec(t, database, "give the claim to a session", `
		update issues set claimed_by = '{"kind":"session","id":"planner"}', claimed_at = now() where key = $1`, key)
	var logs logtest.Buffer
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, EnvoyTimeout: window,
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	var reads, claims []string
	for _, version := range []struct{ name, claim string }{{"v1", http.MethodPost}, {"v2", http.MethodPut}} {
		issue := "/api/" + version.name + "/issues/" + key
		requireFixedRefusal(t, "GET "+issue+"/subscribers", apitest.DispatchRequest(t, handler, http.MethodGet, issue+"/subscribers", nil, "alice"),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not answer", window.String())
		requireFixedRefusal(t, version.claim+" "+issue+"/claim",
			apitest.BearerRequest(t, handler, version.claim, issue+"/claim", map[string]any{"actor": apitest.ClaimActorBody("tester", "tester")}),
			http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", "the Envoy listener did not say whether session planner is still working", window.String())
		reads = append(reads, "GET /api/"+version.name+"/issues/{key}/subscribers")
		claims = append(claims, version.claim+" /api/"+version.name+"/issues/{key}/claim")
	}
	named := "call_window=" + window.String() + " "
	apitest.RequireConversionLog(t, &logs, "", "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", reads, named)
	apitest.RequireConversionLog(t, &logs, "", "dispatch: the Envoy listener did not say whether a claim's holder is still working", "ENVOY_UNAVAILABLE", claims, named)
}

type failingUnsubscribeBody struct {
	canary string
	next   http.RoundTripper
}

func (transport failingUnsubscribeBody) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Path != "/v1/interests/unsubscribe" {
		return transport.next.RoundTrip(request)
	}
	if request.Body != nil {
		_ = request.Body.Close()
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:  http.Header{"Content-Type": {"application/json"}},
		Body:    io.NopCloser(iotest.ErrReader(errors.New(transport.canary))),
		Request: request,
	}, nil
}

// An unreadable unsubscribe answer must not undo a committed removal request or disclose the
// listener's words. The listener client's decode error carries the canary; both API versions
// retain the request and answer 202, and the warning records structured error fields without it.
func TestAListenersUnsubscribeRefusalTextReachesNeitherTheRemovalNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	database := storetest.Open(t)
	unfollowed := testserver.NewSubscribersHandler(t, database, "")
	key := testserver.CreateTestIssue(t, unfollowed, "TEST", "A followed issue")
	document := testserver.CreateProjectDocument(t, unfollowed, "TEST", "quillwort-plan.md", "# Plan\n")
	topic := "notifications.dispatch.issue." + key + ".>"
	envoyURL, _ := testserver.NewFakeListener(t, map[string][]string{
		"planner": {topic}, "writer": {topic}, "scribe": {"notifications.dispatch.document.TEST." + document.Slug + ".>"},
	}, nil)
	client := envoy.New(envoyURL, envoy.WithHTTPClient(&http.Client{Transport: failingUnsubscribeBody{canary: canary, next: http.DefaultTransport}}))
	_, err := client.Unsubscribe(t.Context(), "planner", []string{topic}, envoy.Asker{})
	apitest.RequireCarries(t, "the listener client's unsubscribe", err, canary)

	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{Store: database, Identity: apitest.HeaderIdentity(database), AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example", Docs: documentService, Events: broker})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	var logs logtest.Buffer
	deps.Envoy, deps.Logger = client, slog.New(slog.NewTextHandler(&logs, logform.Options()))
	handler := http.NewServeMux()
	testcleanup.Add(t, api.Register(handler, t.Context(), deps).Wait)

	for _, removal := range []struct{ version, session string }{{"v1", "planner"}, {"v2", "writer"}} {
		route := "/api/" + removal.version + "/issues/" + key + "/subscribers/" + removal.session
		response := apitest.DispatchRequest(t, handler, http.MethodDelete, route, nil, "alice")
		if strings.Contains(response.Body.String(), canary) {
			t.Errorf("DELETE %s answered %s, which holds the upstream's text", route, response.Body.String())
		}
		requestID := apitest.RequestNamedBy(t, "DELETE "+route, response)
		var retained bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from events request
				where request.id = $1 and request.issue_key = $2
				  and request.type = 'subscription.remove_requested'
				  and request.payload ->> 'session_id' = $3
				  and not exists (
					select 1 from events completed
					where completed.issue_key = request.issue_key
					  and completed.type = 'subscription.removed'
					  and completed.payload ->> 'request_event_id' = request.id::text
				  )
			)
		`, requestID, key, removal.session).Scan(&retained); err != nil {
			t.Fatalf("read the retained unsubscribe request: %v", err)
		}
		if !retained {
			t.Errorf("DELETE %s answered event %d, which is no retained unsubscribe request", route, requestID)
		}
		message := "dispatch: the topics of an unsubscribe request stay in the Envoy listener's record; the request stands"
		operation := `operation="DELETE /api/` + removal.version + `/issues/{key}/subscribers/{session_id}"`
		if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
			return strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, operation) &&
				strings.Contains(line, "session_id="+removal.session) && strings.Contains(line, "error_types=") && strings.Contains(line, "site=")
		}) {
			t.Errorf("the API's log holds no structured unsubscribe warning for %s:\n%s", operation, logs.String())
		}
	}
	ofDocument := "/api/v1/artifacts/" + document.ID + "/subscribers/scribe"
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, ofDocument, nil, "alice"); response.Code != http.StatusAccepted {
		t.Errorf("DELETE %s answered %d %s, want 202", ofDocument, response.Code, response.Body.String())
	}
	if logged := logs.String(); !strings.Contains(logged, "dispatch.document.TEST.{slug}.>") || strings.Contains(logged, document.Slug) {
		t.Errorf("the API's log holds no form of the document's topic, or holds its slug %s:\n%s", document.Slug, logged)
	}
	if strings.Contains(logs.String(), canary) {
		t.Errorf("the API's log holds the upstream's text:\n%s", logs.String())
	}
}

// A delivery settings write whose workflow read GitHub refuses with words of its own answers in
// Dispatch's words on /api/v1 and /api/v2, 502 GITHUB_UNREADABLE for a 503 and 409
// DELIVERY_SETTINGS_ACCESS for a 403. The GitHub client's error carries those words, and they
// reach neither the answer nor the API's own log, whose line of the conversion names the code, the
// operation and the error's structured fields.
func TestGitHubsWordsOnAWorkflowReadReachNeitherTheDeliverySettingsAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	for _, row := range []struct {
		upstream int
		status   int
		code     string
		message  string
		logged   string
	}{
		{http.StatusServiceUnavailable, http.StatusBadGateway, "GITHUB_UNREADABLE",
			`GitHub did not answer the read of deploy_workflow_path ".github/workflows/deploy.yml". Nothing was saved`,
			"dispatch: GitHub did not answer the read of a delivery workflow"},
		{http.StatusForbidden, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", "the GitHub App cannot read the workflows of acme/widgets",
			"dispatch: the GitHub App cannot read a delivery workflow"},
	} {
		t.Run(http.StatusText(row.upstream), func(t *testing.T) {
			t.Parallel()
			fake := apitest.DeliverySettingsGitHub()
			answer := fake.Handler(t)
			options := testserver.ArchitectureAppOptions(t, fake)
			options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/workflows/") {
					http.Error(w, `{"message":"`+canary+`"}`, row.upstream)
					return
				}
				answer.ServeHTTP(w, r)
			}})
			var logs logtest.Buffer
			options.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
			source, err := api.ServerDepsForTest(served).GitHub.CheckSource(t.Context(), "acme", "widgets")
			if err != nil {
				t.Fatalf("check the deploy repository: %v", err)
			}
			installation, err := api.ServerDepsForTest(served).GitHub.Token(t.Context(), source.InstallationID)
			if err != nil {
				t.Fatalf("mint the installation's access: %v", err)
			}
			_, err = api.ServerDepsForTest(served).GitHub.WorkflowPath(t.Context(), installation, "acme", "widgets", ".github/workflows/deploy.yml")
			apitest.RequireCarries(t, "the GitHub client's workflow read", err, canary)

			var operations []string
			for _, version := range []string{"v1", "v2"} {
				route := "/api/" + version + "/settings/delivery"
				requireFixedRefusal(t, "PUT "+route, apitest.DispatchRequest(t, handler, http.MethodPut, route, map[string]any{
					"deploy_repo":             "acme/widgets",
					"deploy_workflow_path":    ".github/workflows/deploy.yml",
					"production_job_names":    []string{"widgets-release / widgets-release"},
					"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
					"population_authors":      []string{"octocat"},
				}, "alice"), row.status, row.code, row.message, canary)
				operations = append(operations, "PUT "+route)
			}
			apitest.RequireConversionLog(t, &logs, canary, row.logged, row.code, operations)
		})
	}
}

// A plain Rewrite whose body cannot be read answers 400 INVALID_JSON in Dispatch's words on
// /api/v1 and /api/v2, and the read's error, which carries the canary, reaches neither the answer
// nor the API's own log, whose line of the conversion names the code, the operation and the
// error's structured fields.
func TestAPlainRewritesUnreadableBodyErrorReachesNeitherTheAnswerNorTheAPILog(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	body := iotest.ErrReader(errors.New(canary))
	_, err := io.ReadAll(io.LimitReader(body, core.MaxJSONRequestBytesForTest))
	apitest.RequireCarries(t, "the read of the body", err, canary)
	var logs logtest.Buffer
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	key := testserver.CreateTestIssue(t, handler, "TEST", "An issue with a question")
	ask := apitest.CreateIssueAsk(t, handler, key, "Which store keeps the records?")

	var operations []string
	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/asks/" + ask + "/rewrites"
		request := httptest.NewRequest(http.MethodPost, route, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		requireFixedRefusal(t, "POST "+route, response, http.StatusBadRequest, "INVALID_JSON",
			"POST /asks/{id}/rewrites takes no body, and this one could not be read", canary)
		operations = append(operations, "POST /api/"+version+"/asks/{id}/rewrites")
	}
	apitest.RequireConversionLog(t, &logs, canary, "dispatch: the body of a plain rewrite could not be read", "INVALID_JSON", operations)
}
