package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Scratch, not for landing: over every route the table mounts, test hooks included, the service
// setting that admits it (its caller kind's), what the hidden-target layer holds it to, the answer
// that layer gives a missing target and its ProjectOf equal what the rules of 15da72e1 decided from
// its method, pattern and IDs.
func TestScratchDeclaredFactsEqualTheRulesOfThePattern(t *testing.T) {
	s := &server{deps: Deps{TestHooksEnabled: true}}
	compared, seen, stated, served, session, answers := 0, 0, 0, 0, 0, 0
	projects := statedProjects(s)
	for _, route := range s.routes() {
		name := route.Method + " " + route.Pattern
		compared++
		if want := oldSeenTarget(route); route.seenTarget() != want {
			t.Errorf("%s: the hidden-target layer holds %d, the old rule %d", name, route.seenTarget(), want)
		}
		if target := route.seenTarget(); target != SeenNothing {
			seen++
			if target != SeenCommentIssue {
				answers += sameMissingAnswers(t, s, route)
			}
		}
		if route.SeenTarget != SeenNothing {
			stated++
		}
		withMountedRoute(route, loneCRWarner{}, func(_ http.ResponseWriter, r *http.Request) {
			if want, got := oldServiceList(name), mountedServiceList(r.Context()); got != want {
				t.Errorf("%s: its mounted route admits service list %d, the old lists %d", name, got, want)
			} else if got != serviceListNone {
				served++
			}
		})(httptest.NewRecorder(), httptest.NewRequest(route.Method, "/", nil))
		if want := oldProjectOf(route, projects[name]); route.ProjectOf != want {
			t.Errorf("%s: ProjectOf %d, the old rule %d", name, route.ProjectOf, want)
		} else if want == projectPathSession {
			session++
		}
	}
	t.Logf("compared %d routes: %d held by the hidden-target layer (%d stating SeenTarget, %d missing answers equal), %d admitting a service list, %d the session's ProjectOf",
		compared, seen, stated, answers, served, session)
	if compared < 500 || seen == 0 || served == 0 || session == 0 || answers == 0 {
		t.Fatalf("compared %d routes (%d seen, %d served, %d session, %d answers), too few to prove anything", compared, seen, served, session, answers)
	}
	if stated != 2 {
		t.Errorf("%d routes state a SeenTarget, want the 2 comment creates", stated)
	}
	v1Name, v1Status := renderCode(apiV1, apicode.InternalError, 0)
	v2Name, v2Status := renderCode(apiV2, apicode.InternalError, 0)
	if v1Name != v2Name || v1Status != v2Status {
		t.Errorf("INTERNAL is %d %s at /api/v1 and %d %s at /api/v2: a refused past-time answer's version shows", v1Status, v1Name, v2Status, v2Name)
	}
}

func sameMissingAnswers(t *testing.T, s *server, route apiRoute) int {
	t.Helper()
	never := func(http.ResponseWriter, *http.Request) {
		t.Errorf("%s %s: a missing answer ran the handler", route.Method, route.Pattern)
	}
	_, hidden := s.seenTargetOf(route, never)
	kinds := []string{""}
	if strings.Contains(route.Pattern, "{kind}") {
		kinds = []string{"ask", "thread"}
	}
	for _, kind := range kinds {
		ask := func(answer http.HandlerFunc) string {
			request := httptest.NewRequest(route.Method, "/", nil)
			request.SetPathValue("id", "no-ask-id")
			request.SetPathValue("kind", kind)
			response := httptest.NewRecorder()
			withMountedRoute(route, loneCRWarner{}, answer)(response, request)
			return http.StatusText(response.Code) + " " + response.Body.String()
		}
		if was, is := ask(oldMissingAskAnswer(route)), ask(hidden); was != is {
			t.Errorf("%s %s (kind %q): a missing target answers %q, the old rule %q", route.Method, route.Pattern, kind, is, was)
		}
	}
	return len(kinds)
}

func oldMissingAskAnswer(route apiRoute) http.HandlerFunc {
	switch {
	case route.IDs != nil && route.IDs.NoNotFound, holdsSegments(route.Pattern, "/me/threads/{id}"):
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return func(w http.ResponseWriter, r *http.Request) {
			code := apicode.AskNotFound
			if r.PathValue("kind") == "thread" {
				code = apicode.ThreadNotFound
			}
			writeError(w, r, code, askNotFoundV2(r.PathValue("id")).message)
		}
	}
	code := route.IDs.NotFound
	return func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, code, askNotFoundV2(r.PathValue("id")).message)
	}
}

func oldSeenTarget(route apiRoute) SeenTarget {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return SeenCommentIssue
	case holdsSegments(route.Pattern, "/me/threads/{id}"):
		return SeenThread
	case route.IDs != nil && route.IDs.Kind == "ask":
		return SeenAsk
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return SeenMarkedAsk
	}
	return SeenNothing
}

func oldServiceList(name string) serviceList {
	lists := map[serviceList][]string{
		serviceListProjectRepositoryReaders: {http.MethodGet + " /api/v2/access/projects/{key}/repositories"},
		serviceListAccessAccounts: {
			http.MethodGet + " /api/v1/projects/{key}/membership", http.MethodGet + " /api/v2/projects/{key}/membership",
			http.MethodGet + " /api/v1/access/person", http.MethodGet + " /api/v2/access/person",
		},
		serviceListPrivacyStores: {
			http.MethodGet + " /api/v1/projects/{key}/privacy-state", http.MethodGet + " /api/v2/projects/{key}/privacy-state",
			http.MethodPut + " /api/v1/projects/{key}/privacy-state/acks/{store}", http.MethodPut + " /api/v2/projects/{key}/privacy-state/acks/{store}",
		},
		serviceListSessionMoveConsumers: {http.MethodPost + " /api/v2/session-moves/consume", http.MethodPost + " /api/v2/session-moves/assign"},
	}
	for list, names := range lists {
		if slices.Contains(names, name) {
			return list
		}
	}
	return serviceListNone
}

// statedProjects is the ProjectOf each declaration states, by the route it is mounted at.
func statedProjects(s *server) map[string]projectPath {
	stated := map[string]projectPath{}
	for _, row := range s.routeRows() {
		for _, route := range mountRow(row) {
			stated[route.Method+" "+route.Pattern] = row.ProjectOf
		}
	}
	for _, declaration := range packageRegistries().declarations() {
		stated[declaration.Method+" "+declaration.Pattern] = declaration.ProjectOf
	}
	return stated
}

func oldProjectOf(route apiRoute, stated projectPath) projectPath {
	pattern := route.Pattern
	for _, prefix := range []string{versionPrefix(apiV1), versionPrefix(apiV2)} {
		if after, versioned := strings.CutPrefix(pattern, prefix); versioned {
			pattern = after
			break
		}
	}
	if pattern == "/agents/{session_id}/artifacts" {
		return projectPathSession
	}
	if stated != projectPathNone && stated != projectPathSession {
		return stated
	}
	return projectPathOf(projectPathNone, route.Pattern)
}
