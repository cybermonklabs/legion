//go:build testhooks

package api

// sight_test.go holds the sight gate (sight.go) to its classes: register refuses a table whose
// classes the gate cannot hold, every row of the table answers a caller that does not see the row
// its path names as one nobody holds, the rows held until a project is private refuse a restricted
// member and admit every full member, a prefix of a hidden row matches nothing, and a kept list
// answer is keyed by what its caller sees. The fixture is sight_fixture_test.go's; the reads and
// writes that name rows beyond their path are sight_named_rows_test.go's.

import (
	"testing"
)

// TestAHiddenRowAnswersTheCodeOfAMissingOne holds the code the gate answers for a row a sightPath
// route's path names and the caller does not see or nobody holds (sightNotFound) to the code the
// route tour records the route answering for one nobody holds, wherever the tour names that row's
// value missing, so a viewer that sees every row and one that does not meet one code for it. A
// route whose callers are all project-scoped (routeRow.ProjectScopedCallers) is left out: the
// project check answers such a caller 403 PROJECT_SCOPE before the gate (holdToSight's scoped
// branch) for a hidden key as for a missing one, which is the code the tour records for it. A
// caller of such a route that is not project-scoped meets the gate's 404 for a hidden key and a
// missing one alike, as TestTheMountedServerHoldsAHiddenViewerOnEveryRow holds; one that sees every
// row meets the route's own refusal for any key (POST /api/v2/projects/{key}/legion-outages's 403
// ROLE_HOLDER_FORBIDDEN).
func TestAHiddenRowAnswersTheCodeOfAMissingOne(t *testing.T) {
	t.Parallel()
	mounted := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	compared := 0
	for _, step := range tourSteps() {
		route, held := mounted[step.route()]
		if !held || route.Sight != sightPath || route.ProjectScopedCallers {
			continue
		}
		for _, missing := range step.Missing {
			if missing.Param != sightStatements[route.ProjectOf].value {
				continue
			}
			compared++
			if code, _ := sightNotFound(route); code != missing.Code {
				t.Errorf("%s: the gate answers a hidden {%s} %s, and the route a missing one %s", step.route(), missing.Param, code, missing.Code)
			}
		}
	}
	if compared == 0 {
		t.Fatal("no tour step names a path's row missing, so nothing was compared")
	}
	t.Logf("compared %d missing rows", compared)
}
