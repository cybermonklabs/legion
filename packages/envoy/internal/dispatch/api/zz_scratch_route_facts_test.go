package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Scratch, not for landing: over every route the table mounts, test hooks included, the facts each
// route now declares equal what the rules of 15da72e1 decided from its method and pattern.
func TestScratchDeclaredFactsEqualTheRulesOfThePattern(t *testing.T) {
	s := &server{deps: Deps{TestHooksEnabled: true}}
	routes := s.routes()
	compared, seen, served, session := 0, 0, 0, 0
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		compared++
		if want := oldSeenTarget(route); route.SeenTarget != want {
			t.Errorf("%s: SeenTarget %d, the old rule %d", name, route.SeenTarget, want)
		}
		if route.SeenTarget != SeenNothing {
			seen++
		}
		if want := oldServiceList(name); route.ServiceAccounts != want {
			t.Errorf("%s: ServiceAccounts %d, the old lists %d", name, route.ServiceAccounts, want)
		}
		if route.ServiceAccounts != ServiceListNone {
			served++
		}
		if oldProjectPathOf(route.Pattern) == projectPathSession {
			session++
			if route.ProjectOf != projectPathSession {
				t.Errorf("%s: ProjectOf %d, the old rule projectPathSession", name, route.ProjectOf)
			}
		} else if oldProjectPathOf(route.Pattern) != projectPathOf(route.Pattern) {
			t.Errorf("%s: projectPathOf now %d, the old rule %d", name, projectPathOf(route.Pattern), oldProjectPathOf(route.Pattern))
		}
	}
	t.Logf("compared %d routes: %d hold a SeenTarget, %d a ServiceAccounts list, %d the session's ProjectOf", compared, seen, served, session)
	if compared < 500 || seen == 0 || served == 0 || session == 0 {
		t.Fatalf("compared %d routes (%d seen, %d served, %d session), too few to prove anything", compared, seen, served, session)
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

func oldServiceList(name string) ServiceList {
	lists := map[ServiceList][]string{
		ServiceListProjectRepositoryReaders: {http.MethodGet + " /api/v2/access/projects/{key}/repositories"},
		ServiceListAccessAccounts: {
			http.MethodGet + " /api/v1/projects/{key}/membership", http.MethodGet + " /api/v2/projects/{key}/membership",
			http.MethodGet + " /api/v1/access/person", http.MethodGet + " /api/v2/access/person",
		},
		ServiceListPrivacyStores: {
			http.MethodGet + " /api/v1/projects/{key}/privacy-state", http.MethodGet + " /api/v2/projects/{key}/privacy-state",
			http.MethodPut + " /api/v1/projects/{key}/privacy-state/acks/{store}", http.MethodPut + " /api/v2/projects/{key}/privacy-state/acks/{store}",
		},
		ServiceListSessionMoveConsumers: {http.MethodPost + " /api/v2/session-moves/consume", http.MethodPost + " /api/v2/session-moves/assign"},
	}
	for list, names := range lists {
		if slices.Contains(names, name) {
			return list
		}
	}
	return ServiceListNone
}

func oldProjectPathOf(pattern string) projectPath {
	unversioned := pattern
	for _, prefix := range []string{versionPrefix(apiV1), versionPrefix(apiV2)} {
		if after, versioned := strings.CutPrefix(pattern, prefix); versioned {
			unversioned = after
			break
		}
	}
	if unversioned == "/agents/{session_id}/artifacts" {
		return projectPathSession
	}
	return projectPathOf(pattern)
}
