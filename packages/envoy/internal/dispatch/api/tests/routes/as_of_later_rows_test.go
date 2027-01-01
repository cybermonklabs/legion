//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestARowMadeAfterTheCutAnswersAsOneThatNobodyMade sends each route that answers a past time, and
// whose path names a row, for a row made after the cut and for one that nobody made: both answers
// are the same but for the id, so a read of the past does not tell that a row was made later. It
// reads as a person whom the sight gate passes on unread, while no project is private, and as the
// same person once it reads each row for them. A project is no row of these: at a time before it was
// made, it lists nothing.
func TestARowMadeAfterTheCutAnswersAsOneThatNobodyMade(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())

	type rowKind struct {
		wildcard, missing string
		later             []string
	}
	const project = apitest.BrokerTestProject
	kinds := map[core.ProjectPathForTest]rowKind{
		core.ProjectPathIssueForTest:    {"{key}", project + "-9999", rig.SweepMake(t, project, "issues")},
		core.ProjectPathArtifactForTest: {"{id}", uuid.NewString(), rig.SweepMake(t, project, "artifacts")},
		core.ProjectPathAskForTest:      {"{id}", uuid.NewString(), rig.SweepMake(t, project, "asks")},
		core.ProjectPathCommentForTest:  {"{id}", uuid.NewString(), rig.SweepMake(t, project, "comments")},
		core.ProjectPathMessageForTest:  {"{id}", uuid.NewString(), rig.SweepMake(t, project, "messages")},
	}
	undated := []core.ProjectPathForTest{core.ProjectPathNoneForTest, core.ProjectPathProjectForTest}
	rest := strings.NewReplacer("{id}", uuid.NewString(), "{slug}", "spec", "{number}", "1")

	compare := func(t *testing.T) {
		reached := map[core.ProjectPathForTest]bool{}
		for _, route := range testserver.ServedRoutes(rig.Served) {
			kind, named := kinds[route.ProjectOf]
			if !testserver.RowAnswersAsOf(route) || slices.Contains(undated, route.ProjectOf) {
				continue
			}
			if !named {
				t.Errorf("GET %s answers a past time, and its path names a row of the kind %d, of which this test makes none", route.Pattern, route.ProjectOf)
				continue
			}
			reached[route.ProjectOf] = true
			queries := []string{""}
			if route.Pattern == "/api/v2/issues/{key}" {
				queries = append(queries, "?include=reach")
			}
			for _, query := range queries {
				read := func(id string) (int, string) {
					target := rest.Replace(strings.Replace(route.Pattern, kind.wildcard, id, 1)) + query
					answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, apitest.UnlistedPerson)
					return answer.Code, strings.ReplaceAll(answer.Body.String(), id, "ROW")
				}
				status, body := read(kind.missing)
				for _, id := range kind.later {
					if laterStatus, laterBody := read(id); laterStatus != status || laterBody != body {
						t.Errorf("GET %s%s of a row made after the cut: %d %s, and of one that nobody made: %d %s", route.Pattern, query,
							laterStatus, apitest.AbbreviateValue(laterBody), status, apitest.AbbreviateValue(body))
					}
				}
			}
		}
		if len(reached) != len(kinds) {
			t.Errorf("the walk read rows of %d of the %d kinds", len(reached), len(kinds))
		}
	}
	t.Run("while no project is private", compare)
	rig.MakePrivate(t)
	t.Run("while a project is private", compare)
}
