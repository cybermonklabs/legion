package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// Scratch, not for landing: over every route the table mounts, test hooks included, the service
// setting that admits it (its caller kind's), what the hidden-target layer holds it to and its
// ProjectOf equal what the rules of 15da72e1 decided from its method, pattern and IDs.
func TestScratchDeclaredFactsEqualTheRulesOfThePattern(t *testing.T) {
	s := &server{deps: Deps{TestHooksEnabled: true}}
	compared, seen, stated, served, session := 0, 0, 0, 0, 0
	for _, route := range s.routes() {
		name := route.Method + " " + route.Pattern
		compared++
		if want := oldSeenTarget(route); route.seenTarget() != want {
			t.Errorf("%s: the hidden-target layer holds %d, the old rule %d", name, route.seenTarget(), want)
		}
		if route.seenTarget() != SeenNothing {
			seen++
		}
		if route.SeenTarget != SeenNothing {
			stated++
		}
		if want, got := oldServiceList(name), callerKindFactsOf(route.Caller.Kind).services; got != want {
			t.Errorf("%s: its caller kind admits service list %d, the old lists %d", name, got, want)
		}
		if callerKindFactsOf(route.Caller.Kind).services != serviceListNone {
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
	t.Logf("compared %d routes: %d held by the hidden-target layer (%d stating SeenTarget), %d admitting a service list, %d the session's ProjectOf",
		compared, seen, stated, served, session)
	if compared < 500 || seen == 0 || served == 0 || session == 0 {
		t.Fatalf("compared %d routes (%d seen, %d served, %d session), too few to prove anything", compared, seen, served, session)
	}
	if stated != 2 {
		t.Errorf("%d routes state a SeenTarget, want the 2 comment creates", stated)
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
