//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func podsHandler(t *testing.T, envoyURL string, reader core.PodReader) http.Handler {
	t.Helper()
	database := storetest.Open(t)
	deps := core.Deps{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Envoy:       envoy.New(envoyURL),
		PodView:     reader,
	}
	mux := http.NewServeMux()
	served := app.MountForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	return mux
}

func TestAgentPodsAnswersEachNamedSessionWithABinding(t *testing.T) {
	t.Parallel()
	binding := podview.Binding{Pod: "example-pod-a"}
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"pod": binding}}
	handler := podsHandler(t, apitest.PodsListener(t), reader)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod&id=unlabelled&id=box&id=gone", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s/agents/pods: status %d: %s", prefix, response.Code, response.Body.String())
		}
		if !strings.Contains(response.Body.String(), `"disk_bytes":null`) {
			t.Errorf("GET %s/agents/pods: body = %s, want disk_bytes null where the reader measured no use", prefix, response.Body.String())
		}
		answer := apitest.DecodeBody[core.PageForTest[legion.AgentPodRowForTest]](t, response)
		if len(answer.Items) != 1 {
			t.Fatalf("GET %s/agents/pods: items = %+v, want only the session with a binding", prefix, answer.Items)
		}
		row := answer.Items[0]
		if row.SessionID != "pod" || row.Pod != "example-pod-a" || row.State != "running" || *row.CPUCores != 0.5 ||
			*row.CPULimitCores != 4 || *row.SpendUSD != 804.28 || row.MemoryBytes != nil ||
			row.DiskBytes != nil || row.DiskLimitBytes == nil || *row.DiskLimitBytes != 53687091200 ||
			*row.LastTurnAt != "2026-12-22T17:00:00Z" || *row.LogsURL != "https://console.cloud.google.com/logs/query;query=example-pod-a" {
			t.Fatalf("GET %s/agents/pods: row = %+v", prefix, row)
		}
	}
	reader.Mu.Lock()
	defer reader.Mu.Unlock()
	for _, asked := range reader.Asked {
		if !slices.Equal(asked, []podview.Session{{ID: "pod", Binding: binding}}) {
			t.Fatalf("the reader was asked for %+v, want only the session with a binding", asked)
		}
	}
}

func TestAgentPodsAnswersEmptyWhenTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler := podsHandler(t, apitest.PodsListener(t), nil)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod", nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s/agents/pods: status %d, want 200 with no pod rows: %s",
				prefix, response.Code, response.Body.String())
			continue
		}
		if items := apitest.DecodeBody[core.PageForTest[legion.AgentPodRowForTest]](t, response).Items; len(items) != 0 {
			t.Errorf("GET %s/agents/pods: items = %+v, want none", prefix, items)
		}
	}
}

func TestAgentPodsRefusesWithoutLocationsOrSeries(t *testing.T) {
	t.Parallel()
	listener := apitest.PodsListener(t)
	for _, row := range []struct {
		name   string
		reader core.PodReader
		says   string
	}{
		{"no locations", &apitest.FakePodReader{BindingErr: podview.ErrNoLocations}, "DISPATCH_POD_VIEW_LOCATIONS names no cluster/namespace pair"},
		{"series unread", &apitest.FakePodReader{
			BindingsField: map[string]podview.Binding{"pod": {Pod: "example-pod-a"}},
			Err:           errors.New("query the pods' series: 403 Forbidden"),
		}, "the pods' series could not be read from Cloud Monitoring"},
	} {
		handler := podsHandler(t, listener, row.reader)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, prefix+"/agents/pods?id=pod", nil, "alice")
			if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable ||
				code != apicode.PodViewUnavailable.Name() || !strings.Contains(text, row.says) {
				t.Errorf("%s: GET %s/agents/pods answered %d %s %q, want 503 POD_VIEW_UNAVAILABLE saying %q",
					row.name, prefix, response.Code, code, text, row.says)
			}
		}
	}
}

// The read names at least one session, as the states read does.
func TestAgentPodsRefusesAQueryNamingNoSession(t *testing.T) {
	t.Parallel()
	handler := podsHandler(t, apitest.PodsListener(t), &apitest.FakePodReader{})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/pods", nil, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
		t.Fatalf("GET /api/v2/agents/pods with no id answered %d %s, want 400 INVALID_QUERY", response.Code, code)
	}
}

func TestAgentPodsIgnoresUntrustedRosterHosts(t *testing.T) {
	t.Parallel()
	const visible = "session-of-SEEN-0001"
	const ownPod = "example-pod-seen"
	const hiddenPod = "example-pod-hidden"
	for _, fixture := range []struct {
		name, want string
		bindings   []map[string]string
	}{
		{"hidden session left roster", "", []map[string]string{apitest.AgentPodBinding(apitest.SightHiddenSession, hiddenPod, "control")}},
		{"visible session has its own binding", ownPod, []map[string]string{
			apitest.AgentPodBinding(apitest.SightHiddenSession, hiddenPod, "control"), apitest.AgentPodBinding(visible, ownPod, "outsider"),
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			listener := agentPodTestServer(t, `[{"session_id":"`+visible+`","host":"`+hiddenPod+`","machine_label":"control-devpods"}]`)
			reader := agentPodTestReader(t, fixture.bindings, nil)
			f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), func(f *routedrives.SightFixture) {
				apitest.SeedExec(t, f.Rig.Database, "place the visible session in SEEN",
					`insert into session_projects (session_id, project_key) values ($1, $2)`, visible, apitest.SightSeen)
			})
			for _, prefix := range []string{"/api/v1", "/api/v2"} {
				response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, prefix+"/agents/pods?id="+visible, nil, apitest.SightOutsider)
				if response.Code != http.StatusOK {
					t.Fatalf("%s: status %d: %s", prefix, response.Code, response.Body.String())
				}
				var pods []string
				for _, row := range apitest.DecodeBody[core.PageForTest[legion.AgentPodRowForTest]](t, response).Items {
					pods = append(pods, row.Pod)
				}
				var want []string
				if fixture.want != "" {
					want = []string{fixture.want}
				}
				if !slices.Equal(pods, want) {
					t.Errorf("%s: returned pods %q, want %q", prefix, pods, want)
				}
			}
		})
	}
}

func TestAgentReadsShowFreshUnprojectedPodSessionsToTheirOwner(t *testing.T) {
	t.Parallel()
	const (
		byOwnerLabel  = "fresh-pod-session"
		foreignOwner  = "control@other.example"
		byStoredOwner = "stored-pod-session"
		usedHidden    = "hidden-pod-session"
		public        = "a-public-projects-session"
	)
	listener := agentPodTestServer(t, `[
		{"session_id":"fresh-pod-session","host":"wrong-pod","machine_label":"control-devpods"},
		{"session_id":"hidden-pod-session","host":"wrong-pod","machine_label":"control-devpods"},
		{"session_id":"stored-pod-session","host":"wrong-pod","machine_label":"control-devpods"},
		{"session_id":"a-public-projects-session","host":"wrong-pod","machine_label":"control-devpods"}
	]`)
	reader := agentPodTestReader(t, []map[string]string{
		apitest.AgentPodBinding(byOwnerLabel, "fresh-pod", "control"),
		apitest.AgentPodBinding(byStoredOwner, "stored-pod", "outsider"),
		apitest.AgentPodBinding(usedHidden, "hidden-pod", "outsider"),
		apitest.AgentPodBinding(public, "public-pod", "nobody"),
	}, nil)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), func(f *routedrives.SightFixture) {
		testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, foreignOwner, "full", "")
		apitest.SeedExec(t, f.Rig.Database, "record the second session's owner",
			`insert into session_owners (session_id, login) values ($1, $2)`, byStoredOwner, apitest.SightControl)
		apitest.SeedExec(t, f.Rig.Database, "record that the third session's credential named HIDDEN",
			`insert into agent_sessions (id, project_key, target_project_keys) values ($1, $2::text, array[$2::text, $3::text])`, usedHidden, apitest.SightSeen, apitest.SightHidden)
		apitest.SeedExec(t, f.Rig.Database, "place the fourth session in the public project",
			`insert into session_projects (session_id, project_key) values ($1, $2)`, public, apitest.SightSeen)
	})
	const (
		ownersAgent       = "the owner's agent for another project"
		ownersToken       = "the owner's personal token"
		ownersTokenToSeen = "the owner's token that names SEEN"
	)
	tokenToSeen := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightControl, "a token that names SEEN", nil).Token
	apitest.SeedExec(t, f.Rig.Database, "hold the token to SEEN", `update agent_tokens set projects = array[$1::text] where owner = $2`, apitest.SightSeen, apitest.SightControl)
	token := testserver.PersonalTokenOwnedBy(t, f.Rig.Database, apitest.SightControl, model.ScopePerson)
	asOwnersAgent := f.Rig.AgentOf(t, apitest.SightControl, apitest.SightSeen)
	check := func(t *testing.T, wants map[string][]string) {
		t.Helper()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, route := range []string{"/agents", "/agents/states", "/agents/pods"} {
				target := prefix + route
				if route != "/agents" {
					target += "?id=" + byOwnerLabel + "&id=" + byStoredOwner + "&id=" + usedHidden + "&id=" + public
				}
				for viewer, want := range wants {
					var response *httptest.ResponseRecorder
					switch viewer {
					case ownersAgent:
						response = asOwnersAgent(http.MethodGet, target, nil)
					case ownersToken:
						response = apitest.BearerTokenRequest(t, f.Rig.Handler, http.MethodGet, target, token, nil)
					case ownersTokenToSeen:
						response = apitest.AgentRequest(t, f.Rig.Handler, http.MethodGet, target, nil, tokenToSeen)
					default:
						response = apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, viewer)
					}
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s as %s: %d %s", target, viewer, response.Code, response.Body.String())
					}
					var items []struct {
						SessionID string `json:"session_id"`
					}
					if prefix == "/api/v1" && route == "/agents" {
						if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
							t.Fatal(err)
						}
					} else {
						items = apitest.DecodeBody[core.PageForTest[struct {
							SessionID string `json:"session_id"`
						}]](t, response).Items
					}
					var got []string
					for _, item := range items {
						got = append(got, item.SessionID)
					}
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Errorf("GET %s as %s: sessions %q, want %q", target, viewer, got, want)
					}
				}
			}
		}
	}
	t.Run("backfill complete", func(t *testing.T) {
		everyones := []string{public, byStoredOwner}
		check(t, map[string][]string{
			apitest.SightControl:  {public, byOwnerLabel, usedHidden, byStoredOwner},
			apitest.SightOutsider: everyones, foreignOwner: everyones,
			ownersAgent: everyones, ownersToken: everyones, ownersTokenToSeen: everyones,
		})
	})
	apitest.SeedExec(t, f.Rig.Database, "remove the session-project backfill marker", `delete from session_projects_filled`)
	t.Run("backfill unfinished", func(t *testing.T) {
		check(t, map[string][]string{
			apitest.SightControl:  {byOwnerLabel, byStoredOwner},
			apitest.SightOutsider: nil, foreignOwner: nil, ownersAgent: nil, ownersToken: nil, ownersTokenToSeen: nil,
		})
	})
}

func TestSubscribersShowALimitedMembersTokenTheirOwnPodOnlyWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	const ofLimited = "limited-pod-session"
	listenerURL, listener := testserver.NewFakeListener(t, nil, []map[string]any{{"session_id": ofLimited, "title": ofLimited, "last_seen": 200}})
	reader := agentPodTestReader(t, []map[string]string{apitest.AgentPodBinding(ofLimited, "limited-pod", "restricted")}, nil)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL, PodView: reader}), nil)
	listener.Mu.Lock()
	listener.Interests[ofLimited] = []string{"notifications.dispatch.issue." + f.Seen.Issue + ".>"}
	listener.Mu.Unlock()
	token := testserver.PersonalTokenOwnedBy(t, f.Rig.Database, apitest.SightRestricted, model.ScopePerson)
	apitest.SeedExec(t, f.Rig.Database, "hold the token to SEEN", `update agent_tokens set projects = array[$1::text] where owner = $2`, apitest.SightSeen, apitest.SightRestricted)

	target := "/api/v1/issues/" + f.Seen.Issue + "/subscribers"
	check := func(t *testing.T, who string, response *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", target, who, response.Code, response.Body.String())
		}
		var got []string
		for _, row := range apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response) {
			got = append(got, row.Title)
		}
		if !slices.Equal(got, want) {
			t.Errorf("GET %s as %s: titles %q, want %q", target, who, got, want)
		}
	}
	atSignIn := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightRestricted)
	}
	withToken := func() *httptest.ResponseRecorder {
		return apitest.BearerTokenRequest(t, f.Rig.Handler, http.MethodGet, target, token, nil)
	}
	check(t, "the limited member while a project is private", atSignIn(), ofLimited)
	check(t, "their token while a project is private", withToken())
	f.HiddenNoLonger(t)
	check(t, "their token while nothing is private", withToken(), ofLimited)
}

type slowPodReader struct {
	apitest.FakePodReader
	clock *clocktest.Fake
	waits int
}

func (s *slowPodReader) Bindings(ctx context.Context) (map[string]podview.Binding, error) {
	s.wait()
	return s.FakePodReader.Bindings(ctx)
}

func (s *slowPodReader) Read(ctx context.Context, sessions []podview.Session) ([]podview.Reading, error) {
	s.wait()
	return s.FakePodReader.Read(ctx, sessions)
}

func (s *slowPodReader) wait() {
	s.waits++
	s.clock.Advance(apitest.AlmostDeclaredFor(podview.SeriesTimeout))
}

func TestEachReadThatWaitsOnThePodViewOutlivesTheDefault(t *testing.T) {
	t.Parallel()
	const own = "fresh-pod-session"
	listener := agentPodTestServer(t, `[{"session_id":"`+own+`","host":"wrong-pod","machine_label":"control-devpods","topics":["notifications.dispatch.issue.>"]}]`)
	reader := &slowPodReader{clock: clocktest.New(time.Now())}
	reader.BindingsField = map[string]podview.Binding{own: {Pod: "fresh-pod", Owner: apitest.SightControl}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), nil)
	daemon := testserver.NewBrokerCaller(t)
	daemonToken := "steps-daemon-" + daemon.Jkt
	f.Rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.SightSeen))
	apitest.WantStatus(t, "record a run of "+own, f.Rig.Serve(daemon.Presenting(t, http.MethodPut, "/api/v1/issues/"+f.Seen.Issue+"/steps/"+uuid.NewString(), daemonToken,
		apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.SightSeen)), map[string]any{"session": own, "started_at": apitest.StepStart}))), http.StatusOK)
	apitest.SeedExec(t, f.Rig.Database, "leave the session no project evidence", `delete from session_projects where session_id = $1`, own)
	for _, row := range []struct {
		target string
		waits  int
	}{
		{"/api/v2/agents", 1},
		{"/api/v2/agents/states?id=" + own, 1},
		{"/api/v2/issues/" + f.Seen.Issue + "/subscribers", 1},
		{"/api/v1/issues/" + f.Seen.Issue + "/steps", 1},
		{"/api/v2/agents/pods?id=" + own, 2},
	} {
		reader.waits = 0
		response := apitest.ReadOnClock(f.Rig.Handler, reader.clock, apitest.NewDispatchRequest(t, http.MethodGet, row.target, nil, apitest.SightControl))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), own) {
			t.Errorf("GET %s, each of whose waits on the pod view takes all of its own bound, answered %d %s, want 200 with %s", row.target, response.Code, response.Body.String(), own)
		}
		if reader.waits != row.waits {
			t.Errorf("GET %s waited on the pod view %d times, want %d", row.target, reader.waits, row.waits)
		}
	}
}

func TestAgentPodsRefusesWithoutLeakingTheUpstreamBody(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	upstream := agentPodTestServer(t, `{"status":"error","error":"`+canary+`"}`)
	reader := podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: upstream.URL,
	}, upstream.Client(), time.Now, nil)
	if _, err := reader.Bindings(t.Context()); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the binding reader's error does not carry the canary")
	}
	logs := new(logtest.Recorder)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: apitest.PodsListener(t), PodView: reader, Logger: slog.New(logs),
	})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		before := len(logs.Records())
		path := prefix + "/agents/pods"
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?id=pod", nil, "alice")
		code, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != apicode.PodViewUnavailable.Name() {
			t.Fatalf("%s: got %d %s, want 503 POD_VIEW_UNAVAILABLE", prefix, response.Code, code)
		}
		if text != legion.PodSeriesUnavailableForTest || strings.Contains(response.Body.String(), canary) {
			t.Errorf("%s: refusal = %s, want the fixed pod-series message without the canary", prefix, response.Body)
		}
		records := logs.Records()[before:]
		bindingWarnings := 0
		for _, record := range records {
			if record.Message != "dispatch: cannot read the recorded pod bindings" {
				continue
			}
			bindingWarnings++
			fields := apitest.RefusalRecordFields(record)
			_, code := fields["code"]
			_, status := fields["status"]
			if code || status || fields["operation"] != "GET "+path || fields["error_types"] == "" || fields["site"] == "" {
				t.Errorf("binding warning = %v, want only operation and safe cause fields", fields)
			}
		}
		if bindingWarnings != 1 {
			t.Errorf("binding warnings = %d, want one", bindingWarnings)
		}
		apitest.RequireOwnConversionLog(t, records, canary, "dispatch: cannot read the pod bindings for the pods' series",
			apicode.PodViewUnavailable.Name(), http.StatusServiceUnavailable, "GET "+path)
	}
}

func TestAFailedReadOfThePodsSeriesIsLoggedWithItsRefusal(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	logs := new(logtest.Recorder)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.PodsListener(t), Logger: slog.New(logs),
		PodView: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"pod": {Pod: "example-pod-a"}}, Err: errors.New(canary)}})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/pods?id=pod", nil, "alice")
	apitest.WantStatus(t, "GET /api/v2/agents/pods", response, http.StatusServiceUnavailable)
	apitest.RequireOwnConversionLog(t, logs.Records(), canary, "dispatch: cannot read the bound pods' series",
		apicode.PodViewUnavailable.Name(), http.StatusServiceUnavailable, "GET /api/v2/agents/pods")
}

func TestAgentsBindingFailureLogsNoRefusal(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	upstream := agentPodTestServer(t, `{"status":"error","error":"`+canary+`"}`)
	reader := podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: upstream.URL,
	}, upstream.Client(), time.Now, nil)
	if _, err := reader.Bindings(t.Context()); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the binding reader's error does not carry the canary")
	}
	logs := new(logtest.Recorder)
	listener := agentPodTestServer(t, `[{"session_id":"fresh-pod-session","host":"fresh-pod","machine_label":"control-devpods"}]`)
	fixture := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, PodView: reader, Logger: slog.New(logs),
	}), nil)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/agents"
		before := len(logs.Records())
		response := apitest.DispatchRequest(t, fixture.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("GET %s = %d %s, want 200", path, response.Code, response.Body)
		}
		var sessions []struct {
			SessionID string `json:"session_id"`
		}
		if prefix == "/api/v1" {
			if err := json.Unmarshal(response.Body.Bytes(), &sessions); err != nil {
				t.Fatal(err)
			}
		} else {
			sessions = apitest.DecodeBody[core.PageForTest[struct {
				SessionID string `json:"session_id"`
			}]](t, response).Items
		}
		if len(sessions) != 0 {
			t.Errorf("GET %s = %s, want no owned session without its binding", path, response.Body)
		}
		bindingWarnings := 0
		for _, record := range logs.Records()[before:] {
			fields := apitest.RefusalRecordFields(record)
			if strings.Contains(record.Message+fmt.Sprint(fields), canary) {
				t.Errorf("GET %s logged the binding reader's canary: %v", path, fields)
			}
			if fields["code"] == "POD_VIEW_UNAVAILABLE" {
				t.Errorf("GET %s logged a refusal it did not answer: %v", path, fields)
			}
			if record.Message == "dispatch: request" {
				continue
			}
			if _, named := fields["status"]; named {
				t.Errorf("GET %s logged a status beside its access line: %q %v", path, record.Message, fields)
			}
			if record.Message != "dispatch: cannot read the recorded pod bindings" {
				continue
			}
			bindingWarnings++
			if fields["operation"] != "GET "+path || fields["error_types"] == "" || fields["site"] == "" {
				t.Errorf("binding warning = %v, want the operation and safe cause fields", fields)
			}
		}
		if bindingWarnings != 1 {
			t.Errorf("GET %s logged %d binding warnings, want one", path, bindingWarnings)
		}
	}
}

func TestAgentPodsRefusesWithoutLeakingTheLaterSeriesBody(t *testing.T) {
	t.Parallel()
	const marker = "UPSTREAM_PRIVATE_SERIES_MARKER"
	listener := apitest.PodsListener(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			var seriesAsked atomic.Bool
			reader := agentPodTestReader(t, []map[string]string{apitest.AgentPodBinding("pod", "example-pod-a", "alice")},
				func(w http.ResponseWriter, _ *http.Request) {
					seriesAsked.Store(true)
					http.Error(w, marker, http.StatusForbidden)
				})
			handler := podsHandler(t, listener, reader)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents/pods?id=pod", nil, "alice")
			if !seriesAsked.Load() {
				t.Fatal("the request did not reach the pod-series query after reading its binding")
			}
			code, text := testserver.RefusalOf(t, response)
			if response.Code != http.StatusServiceUnavailable || code != apicode.PodViewUnavailable.Name() {
				t.Fatalf("got %d %s, want 503 POD_VIEW_UNAVAILABLE", response.Code, code)
			}
			if strings.Contains(response.Body.String(), marker) ||
				!strings.Contains(text, "the pods' series could not be read from Cloud Monitoring") {
				t.Errorf("got %q, want the public pod-series refusal without the upstream marker", text)
			}
		})
	}
}

func agentPodTestServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	testcleanup.Add(t, server.Close)
	return server
}

func agentPodTestReader(t *testing.T, bindings []map[string]string, series http.HandlerFunc) *podview.Reader {
	t.Helper()
	return heldPodTestReader(t, bindings, series, func(string) {})
}

// heldPodTestReader calls hold inside each query of Monitoring, with "bindings" or "series".
func heldPodTestReader(t *testing.T, bindings []map[string]string, series http.HandlerFunc, hold func(read string)) *podview.Reader {
	t.Helper()
	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items := []map[string]any{}
		query := r.PostForm.Get("query")
		switch {
		case strings.Contains(query, "kube_customresource_sandbox_info"):
			hold("bindings")
			items = append(items, map[string]any{
				"metric": map[string]string{"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"},
				"value":  []any{now.Unix(), "1"},
			})
			for _, binding := range bindings {
				items = append(items, map[string]any{"metric": binding, "value": []any{now.Unix(), "1"}})
			}
		case strings.Contains(query, "kube_pod_labels"):
			for _, binding := range bindings {
				labels := map[string]string{
					"job": binding["job"], "namespace": binding["namespace"], "project_id": binding["project_id"],
					"cluster": binding["cluster"], "exported_namespace": binding["exported_namespace"], "pod": binding["pod"],
					"label_agent_session_owner": binding["label_owner"],
				}
				items = append(items, map[string]any{"metric": labels, "value": []any{now.Unix(), "1"}})
			}
		default:
			hold("series")
			if series != nil {
				series(w, r)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success", "data": map[string]any{"resultType": "vector", "result": items},
		})
	}))
	testcleanup.Add(t, server.Close)
	return podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: server.URL, PersonDomain: "example.com",
	}, server.Client(), func() time.Time { return now }, nil)
}

func agentsAnswered(t *testing.T, handler http.Handler, path, query, login string) []string {
	t.Helper()
	target := path
	if !strings.HasSuffix(path, "/agents") {
		target += query
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body.String())
	}
	var items []map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil {
		items = apitest.DecodeBody[core.PageForTest[map[string]any]](t, response).Items
	}
	var ids []string
	for _, item := range items {
		ids = append(ids, item["session_id"].(string))
	}
	return ids
}

// An owner label cannot override the project's restrictions on any of the three surfaces.
func TestAgentReadsHoldAPrivateProjectsSessionToItsViewers(t *testing.T) {
	t.Parallel()
	const (
		seenSession     = "session-of-SEEN-0001"
		impostorSession = "session-of-SEEN-0002"
		hiddenPod       = "example-pod-hidden"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"` + apitest.SightHiddenSession + `","title":"hidden","machine_id":"example-listener","host":"` + hiddenPod + `","machine_label":"example-devpods","last_seen":300},` +
			`{"session_id":"` + seenSession + `","title":"seen","machine_id":"example-listener","host":"example-pod-seen","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"` + impostorSession + `","title":"impostor","machine_id":"example-listener","host":"` + hiddenPod + `","machine_label":"example-devpods","last_seen":100}]`))
	}))
	testcleanup.Add(t, listener.Close)
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
		apitest.SightHiddenSession: {Pod: hiddenPod, Owner: apitest.SightOutsider},
		seenSession:                {Pod: "example-pod-seen"},
	}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), func(f *routedrives.SightFixture) {
		for _, session := range []string{seenSession, impostorSession} {
			apitest.SeedExec(t, f.Rig.Database, "place "+session+" in SEEN",
				`insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
		}
	})
	query := "?id=" + apitest.SightHiddenSession + "&id=" + seenSession + "&id=" + impostorSession
	answered := func(t *testing.T, path, login string) []string {
		t.Helper()
		return agentsAnswered(t, f.Rig.Handler, path, query, login)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			path, login string
			want        []string
		}{
			{prefix + "/agents", apitest.SightOutsider, []string{seenSession, impostorSession}},
			{prefix + "/agents", apitest.SightControl, []string{apitest.SightHiddenSession, seenSession, impostorSession}},
			{prefix + "/agents/states", apitest.SightOutsider, []string{seenSession, impostorSession}},
			{prefix + "/agents/states", apitest.SightControl, []string{apitest.SightHiddenSession, seenSession, impostorSession}},
			{prefix + "/agents/pods", apitest.SightOutsider, []string{seenSession}},
			{prefix + "/agents/pods", apitest.SightControl, []string{apitest.SightHiddenSession, seenSession}},
		} {
			got := answered(t, row.path, row.login)
			slices.Sort(got)
			want := slices.Sorted(slices.Values(row.want))
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s answered sessions %v, want %v", row.path, row.login, got, want)
			}
		}
	}
	for _, row := range []struct {
		login, after, want string
		total              int
	}{
		{apitest.SightOutsider, "", seenSession, 2},
		{apitest.SightControl, "", apitest.SightHiddenSession, 3},
		{apitest.SightOutsider, apitest.SightHiddenSession, seenSession, 2},
		{apitest.SightOutsider, seenSession, impostorSession, 2},
	} {
		target := "/api/v2/agents?sort=session_id&limit=1&after=" + row.after
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, row.login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", target, row.login, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[core.PageForTest[map[string]any]](t, response)
		if page.Total != row.total || len(page.Items) != 1 || page.Items[0]["session_id"] != row.want {
			t.Errorf("GET %s as %s answers %s, want session %s of %d", target, row.login, response.Body.String(), row.want, row.total)
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "remove the session-project backfill marker", `delete from session_projects_filled`)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, route := range []string{"/agents", "/agents/states", "/agents/pods"} {
			for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
				if got := answered(t, prefix+route, login); len(got) != 0 {
					t.Errorf("GET %s%s as %s without the backfill marker: sessions %v, want none",
						prefix, route, login, got)
				}
			}
		}
	}
	reader.BindingErr = errors.New("Monitoring failed")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		hidden := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, prefix+"/agents/pods?id="+apitest.SightHiddenSession, nil, apitest.SightOutsider)
		gone := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, prefix+"/agents/pods?id=not-in-roster", nil, apitest.SightOutsider)
		if hidden.Code != http.StatusOK || hidden.Body.String() != gone.Body.String() || hidden.Code != gone.Code {
			t.Errorf("%s: binding failure distinguished the hidden session (%d %s) from the absent one (%d %s)",
				prefix, hidden.Code, hidden.Body, gone.Code, gone.Body)
		}
	}
	reader.Mu.Lock()
	defer reader.Mu.Unlock()
	for _, asked := range reader.Asked {
		if slices.ContainsFunc(asked, func(session podview.Session) bool { return session.Pod == hiddenPod }) &&
			!slices.ContainsFunc(asked, func(session podview.Session) bool { return session.ID == apitest.SightHiddenSession }) {
			t.Errorf("the reader was asked for HIDDEN's pod without HIDDEN's session: %+v", asked)
		}
	}
}

// TestARequestListsAgentsByTheirPlaces serves the lists of agents from handlers that work in the request's role, which may
// not read where a session worked. The outsider also sees the session of their own pod, which no project places.
func TestARequestListsAgentsByTheirPlaces(t *testing.T) {
	t.Parallel()
	const (
		seenSession = "session-of-SEEN-0001"
		ownSession  = "session-of-nowhere-0001"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"` + apitest.SightHiddenSession + `","title":"hidden","machine_id":"example-listener","host":"example-pod-hidden","machine_label":"example-devpods","last_seen":300},` +
			`{"session_id":"` + seenSession + `","title":"seen","machine_id":"example-listener","host":"example-pod-seen","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"` + ownSession + `","title":"own","machine_id":"example-listener","host":"example-pod-own","machine_label":"example-devpods","last_seen":100}]`))
	}))
	testcleanup.Add(t, listener.Close)
	reader := &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
		apitest.SightHiddenSession: {Pod: "example-pod-hidden"},
		seenSession:                {Pod: "example-pod-seen"},
		ownSession:                 {Pod: "example-pod-own", Owner: apitest.SightOutsider},
	}}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), func(f *routedrives.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "place "+seenSession+" in SEEN",
			`insert into session_projects (session_id, project_key) values ($1, $2)`, seenSession, apitest.SightSeen)
	})
	var paths, routes []string
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, route := range []string{"/agents", "/agents/states", "/agents/pods"} {
			paths, routes = append(paths, prefix+route), append(routes, "GET "+prefix+route)
		}
	}
	handler := testserver.RoutesOnRequests(t, f.Rig.Database, f.Rig.Served, routes...)
	query := "?id=" + apitest.SightHiddenSession + "&id=" + seenSession + "&id=" + ownSession
	for _, path := range paths {
		for login, want := range map[string][]string{
			apitest.SightOutsider: {seenSession, ownSession},
			apitest.SightControl:  {apitest.SightHiddenSession, seenSession},
		} {
			got := agentsAnswered(t, handler, path, query, login)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("GET %s as %s answered sessions %v, want %v", path, login, got, want)
			}
		}
	}
}

// TestAnOwnerQuestionOfSightGivesBackIdsAlone: the statement runs as the tables' owner, so it answers only an id that it was
// asked about.
func TestAnOwnerQuestionOfSightGivesBackIdsAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	person := model.Viewer{Person: "alice@example.com", Open: true, AnyPrivate: true}
	rows, err := database.Pool.Query(t.Context(), core.OwnedPodSessionsStatementForTest,
		[]string{"session-of-alices-pod", "session-of-bobs-pod"}, []string{"alice@example.com", "bob@example.com"}, person.Person, access.VisibilityArgument(person))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{"session-of-alices-pod"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the statement answers the rows %v, want %v alone", got, want)
	}
}

func TestAgentPodsRejectsReadOnlyBeforeRecordingDemand(t *testing.T) {
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			world := routedrives.NewDriveRig(t)
			api.ServerDepsForTest(world.Rig.Served).PodView = testserver.AgentPodDemandReader(t, world.Rig.Database.Pool)
			target := prefix + "/agents/pods?id=" + apitest.DriveSession
			reader := world.BrokerSend("a read-only token", world.ReadOnly)
			writer := world.BrokerSend("a writing token", world.Writer)
			demand := func() int {
				t.Helper()
				var count int
				if err := world.Raw.Pool.QueryRow(t.Context(), `select count(*) from podview_metric_cache where session_id = $1`, apitest.DriveSession).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			refused := world.Rig.Serve(reader.Request(t, target))
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ReadOnlyToken.Name() {
				t.Errorf("read-only GET answered %d %s; want READ_ONLY_TOKEN", refused.Code, refused.Body.String())
			}
			if got := demand(); got != 0 {
				t.Errorf("read-only GET wrote %d demand records", got)
			}
			authorized := world.Rig.Serve(writer.Request(t, target))
			if authorized.Code != http.StatusOK || demand() != 1 {
				t.Errorf("authorized GET = %d %s; want one demand record", authorized.Code, authorized.Body.String())
			}
		})
	}
}

func TestAgentPodsRecordsDemandAsTheOwnerOnARequestPool(t *testing.T) {
	turned := time.Date(2026, 9, 13, 12, 0, 0, 0, time.UTC)
	for _, pattern := range []string{"/api/v1/agents/pods", "/api/v2/agents/pods"} {
		t.Run(pattern, func(t *testing.T) {
			world := routedrives.NewDriveRig(t)
			served := world.Rig.Served
			api.ServerDepsForTest(served).PodView = testserver.AgentPodFiguresReader(t, storetest.Request(t, world.Raw).Pool, testserver.AgentPodCallsTable)
			apitest.SeedExec(t, world.Raw, "the figures that an earlier read saved", `
				insert into podview_metric_cache (metric, session_id, asked_at, source, read_at, spend_usd, last_turn_at)
				values ('spend', $1, now() - interval '2 hours', $2, now(), 12.5, null),
				       ('turns', $1, now() - interval '2 hours', $3, now(), null, $4::timestamptz)`,
				apitest.DriveSession, testserver.AgentPodSpendTable, testserver.AgentPodCallsTable, turned)
			handler := testserver.RoutesOnRequests(t, world.Raw, served, "GET "+pattern)
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, world.BrokerSend("a writing token", world.Writer).Request(t, pattern+"?id="+apitest.DriveSession))
			apitest.RequireTaken(t, "read the session's pod", answer, http.StatusOK)
			rows := apitest.DecodeBody[core.PageForTest[legion.AgentPodRowForTest]](t, answer).Items
			if len(rows) != 1 || rows[0].SessionID != apitest.DriveSession {
				t.Fatalf("the read answers the pods %+v, want the named session's pod alone", rows)
			}
			if spend := rows[0].SpendUSD; spend == nil || *spend != 12.5 {
				t.Errorf("the pod's spend_usd is %v, want the saved 12.5", spend)
			}
			if at := rows[0].LastTurnAt; at == nil || *at != "2026-09-13T12:00:00Z" {
				t.Errorf("the pod's last_turn_at is %v, want the saved 2026-09-13T12:00:00Z", at)
			}
			if asked := apitest.CountRows(t, world.Raw, `select count(*) from podview_metric_cache
				where session_id = $1 and asked_at > now() - interval '1 hour'`, apitest.DriveSession); asked != 2 {
				t.Errorf("the read left demand for %d figures of the session, want 2", asked)
			}
		})
	}
}
