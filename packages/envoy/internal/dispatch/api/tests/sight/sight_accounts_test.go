//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	sightMovedSandbox = "01a0e090-4848-4473-8cc5-0000000d15b1"
	sightLeftSandbox  = "01a0e090-4848-4473-8cc5-0000000d15b2"
	sightNextSandbox  = "01a0e090-4848-4473-8cc5-0000000d15b3"
)

type sightListedRoute struct {
	account, query string
	body           map[string]any
	shows          []string
	refused        apicode.Code
	reason         string
}

var sightListedRoutes = map[string]sightListedRoute{
	"GET /api/v1/access/person":                             {account: apitest.TourAccessAccount, query: "?person=", reason: "the secrets broker asks what kind of member a person is, and no project is named"},
	"GET /api/v2/access/person":                             {account: apitest.TourAccessAccount, query: "?person=", reason: "the secrets broker asks what kind of member a person is, and no project is named"},
	"GET /api/internal/access/person":                       {account: apitest.TourAccessAccount, query: "?person=", reason: "the secrets broker asks what kind of member a person is, and no project is named"},
	"GET /api/v1/projects/{key}/membership":                 {account: apitest.TourAccessAccount, query: "?person=", shows: []string{"project"}, reason: "the secrets broker asks who may see a project before it hands out a credential for it"},
	"GET /api/v2/projects/{key}/membership":                 {account: apitest.TourAccessAccount, query: "?person=", shows: []string{"project"}, reason: "the secrets broker asks who may see a project before it hands out a credential for it"},
	"GET /api/internal/projects/{key}/membership":           {account: apitest.TourAccessAccount, query: "?person=", shows: []string{"project"}, reason: "the secrets broker asks who may see a project before it hands out a credential for it"},
	"GET /api/v2/access/projects/{key}/repositories":        {account: apitest.ProjectRepositoryReader, shows: []string{"project", "repositories[]"}, reason: "the secrets broker tells an edge listener the repositories of a project that is the listener's"},
	"GET /api/internal/projects/{key}/repositories":         {account: apitest.ProjectRepositoryReader, shows: []string{"project", "repositories[]"}, reason: "the secrets broker tells an edge listener the repositories of a project that is the listener's"},
	"GET /api/v2/projects/{key}/privacy-state":              {account: apitest.PrivacyTestStoreSubject, shows: []string{"project"}, reason: "a store asks whether it has to hold the project back"},
	"GET /api/internal/projects/{key}/privacy":              {account: apitest.PrivacyTestStoreSubject, shows: []string{"project"}, reason: "a store asks whether it has to hold the project back"},
	"PUT /api/v2/projects/{key}/privacy-state/acks/{store}": {account: apitest.PrivacyTestStoreSubject, body: map[string]any{"revision": 1, "held": "held"}, refused: apicode.PrivacyRevisionStale, reason: "a store says that it holds the project back while it turns private, and HIDDEN is private already"},
	"POST /api/internal/access/logins":                      {account: apitest.TourAccessAccount, body: map[string]any{"session": "an-agent-with-a-new-login", "person": apitest.SightControl, "projects": []string{"HIDDEN"}, "project_scope": "named"}, reason: "the secrets broker says which projects an agent is about to get a login for, and the answer has no body"},
	"POST /api/v2/session-moves/consume":                    {account: apitest.SessionMoveWatch, body: map[string]any{"session_id": sightUUIDSession, "sandbox_uid": sightMovedSandbox, "person": apitest.SightControl}, reason: "the watch of the workspaces asks whose session moves into its sandbox, and gets the session and person that it named"},
	"POST /api/v2/session-moves/assign":                     {account: apitest.SessionMoveWatch, body: map[string]any{"session_id": sightBothUUIDSession, "sandbox_uid": sightNextSandbox, "person": apitest.SightControl, "generation": time.Now().UTC().Format(time.RFC3339Nano)}, reason: "the watch of the workspaces says which sandbox a session moves to next, and gets the session and person that it named"},
}

func (w *sightWalk) accounts(route core.ApiRouteForTest) {
	w.t.Helper()
	name := sightRouteName(route)
	path := w.f.Path(route, w.f.Hidden, false)
	ask := func(bearer string, listed sightListedRoute) (apitest.SightCall, *httptest.ResponseRecorder) {
		target, body := path, listed.body
		if listed.query != "" {
			target += listed.query + apitest.SightControl
		}
		if body == nil && route.Method != http.MethodGet {
			body = map[string]any{}
		}
		write := sightWrite{step: "a service account", method: route.Method, path: target, body: body}
		if route.Ref.Entry {
			asked := w.f.At(route, target, body)
			write.method, write.path = asked.Method, asked.Target
			write.body, _ = asked.Body.(map[string]any)
		}
		call := apitest.SightCall{Target: write.path}
		for _, value := range write.body {
			if text, worded := value.(string); worded {
				call.Sent = append(call.Sent, text)
			}
		}
		return call, w.send(sightCaller{bearer: bearer}, write)
	}
	unlisted := w.tour.ServiceTokens.MintMethod(w.t, apitest.ServiceTokenAudience)
	asked, response := ask(unlisted, sightListedRoute{})
	w.judge.answer(route, "unlisted-account", asked, response)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "invalid bearer token") {
		w.t.Errorf("%s answers a service account that is on no list %d %.300s, want the 401 of every row", name, response.Code, response.Body.String())
	}
	listed, opened := sightListedRoutes[name]
	if !opened {
		return
	}
	path = strings.Replace(path, "/acks/x", "/acks/archive", 1)
	call, response := ask(w.tour.ServiceTokens.MintAs(w.t, listed.account), listed)
	if refusal := apitest.GateRefusalOf(response).Code; !taken(response) && !apitest.AnswersCode(refusal, listed.refused) || taken(response) && listed.refused.Name() != "" {
		w.t.Errorf("%s answers %s %d %.300s, want it as sightListedRoutes says: refused with %q, or taken where that is empty", name, listed.account, response.Code, response.Body.String(), listed.refused.Name())
	}
	var shows []string
	for _, leak := range apitest.SightLeaks(response.Body.String(), w.judge.markers, call) {
		if field := sightStableField(leak.Field); !slices.Contains(shows, field) {
			shows = append(shows, field)
		}
	}
	slices.Sort(shows)
	if !slices.Equal(shows, listed.shows) {
		w.t.Errorf("%s shows %s of HIDDEN the fields %q, want %q: %s", name, listed.account, shows, listed.shows, listed.reason)
	}
}
