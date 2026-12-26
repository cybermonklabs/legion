package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheStatementsHookForwardsDispatchWebCapabilities(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})

	routes := served.routes()
	index := slices.IndexFunc(routes, func(route apiRoute) bool {
		return route.Method == http.MethodGet && route.Pattern == "/api/v1/projects"
	})
	if index < 0 {
		t.Fatal("the route table holds no GET /api/v1/projects")
	}
	route := routes[index]
	projects := route.Handler
	var gotEarlier []bool
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		gotEarlier = append(gotEarlier, webcaps.EarlierPage(r.Context()))
		projects(w, r)
	}
	replay := http.NewServeMux()
	replay.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
	served.keepReplayRouter(replay)

	for _, row := range []struct {
		name         string
		capabilities []string
		wantEarlier  bool
	}{
		{
			name:         "current_page",
			capabilities: []string{contracts.WebCapabilityDocumentDelete},
			wantEarlier:  false,
		},
		{
			name:         "multiple_capability_headers",
			capabilities: []string{"other", contracts.WebCapabilityDocumentDelete},
			wantEarlier:  false,
		},
		{
			name:        "earlier_page_without_capabilities",
			wantEarlier: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			gotEarlier = nil
			request := newDispatchRequest(t, http.MethodPost, statementsHookPattern, statementsHookInput{
				Method: http.MethodGet, Path: "/api/v1/projects",
			}, "alice").WithContext(testwait.Context(t))
			request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-replay.js")
			for _, value := range row.capabilities {
				request.Header.Add(contracts.DispatchWebCapabilitiesHeader, value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("the statements hook answered %d %s, want 200", response.Code, response.Body.String())
			}
			answer := decodeBody[statementsHookAnswer](t, response)
			if answer.Status != http.StatusOK || answer.ErrorCode != "" {
				t.Fatalf("the replayed GET /api/v1/projects answered %d %q, want 200 with no refusal", answer.Status, answer.ErrorCode)
			}
			if !slices.Equal(gotEarlier, []bool{row.wantEarlier}) {
				t.Errorf("webcaps.EarlierPage on replayed request = %v, want [%t]", gotEarlier, row.wantEarlier)
			}
		})
	}
}

func TestAWorkerRefusedAtShutdownReleasesItsReplay(t *testing.T) {
	t.Parallel()
	served := &server{}
	served.detached.Stop()
	replay := statementsReplay{recorder: &store.StatementRecorder{}, followUps: &duty.Work{}}
	served.goFollowed(replay.context(t.Context()), &served.detached, func() {
		t.Error("a stopped worker group ran the work it refused")
	})
	if workRunning(replay.followUps) {
		t.Error("the replay still waits for a worker that never started")
	}
}
