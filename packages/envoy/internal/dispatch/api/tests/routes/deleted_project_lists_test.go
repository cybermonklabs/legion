//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	ofAnAgent      = "an agent belongs to no project, so a deleted project hides none"
	ofTheCaller    = "it answers about the caller, their sign-ins or their own runs"
	ofOneThing     = "it answers for the one thing that the request names, and an old link still opens"
	ofTheLog       = "it is a record of what happened, and a delete changes no record"
	ofRepositories = "it answers about repositories and their merges, and names a project only as the owner of a pull request"
	ofPeople       = "it lists people"
)

// keepsDeletedProjects says why each GET route of /api/v2 that answers for more than one row, and does not set LeavesOutDeleted, may
// name a deleted project or a thing in it.
var keepsDeletedProjects = map[string]string{
	"GET /api/internal/agents/{session_id}/task":               "it answers the one task that the agent works on",
	"GET /api/internal/merge-bot/first-readiness":              ofRepositories,
	"GET /api/internal/merge-bot/state":                        ofRepositories,
	"GET /api/v2/access/person":                                "it says what one person may reach, which a delete does not change",
	"GET /api/v2/access/projects/{key}/repositories":           ofOneThing,
	"GET /api/v2/agents":                                       ofAnAgent,
	"GET /api/v2/agents/pods":                                  ofAnAgent,
	"GET /api/v2/agents/states":                                ofAnAgent,
	"GET /api/v2/agents/{session_id}/answers":                  ofAnAgent,
	"GET /api/v2/agents/{session_id}/artifacts":                ofAnAgent,
	"GET /api/v2/agents/{session_id}/comments":                 ofAnAgent,
	"GET /api/v2/agents/{session_id}/messages":                 ofAnAgent,
	"GET /api/v2/agents/{session_id}/stream/history":           ofAnAgent,
	"GET /api/v2/agents/{session_id}/unsubscribe-requests":     "an agent that still follows a thing of a deleted project has to stop",
	"GET /api/v2/block-links":                                  ofOneThing,
	"GET /api/v2/broadcasts":                                   "a broadcast belongs to no project",
	"GET /api/v2/broadcasts/{id}":                              "a broadcast belongs to no project",
	"GET /api/v2/ci-reconcile-passes":                          ofRepositories,
	"GET /api/v2/ci-verification":                              ofRepositories,
	"GET /api/v2/covered-repositories":                         ofRepositories,
	"GET /api/v2/credential-grants":                            ofTheCaller,
	"GET /api/v2/credential-requests":                          "a request for a credential belongs to no project",
	"GET /api/v2/definitions":                                  ofTheCaller,
	"GET /api/v2/definitions/{id}":                             ofTheCaller,
	"GET /api/v2/definitions/{id}/stream":                      ofTheCaller,
	"GET /api/v2/deleted-projects":                             "it lists the deleted projects",
	"GET /api/v2/deploys":                                      ofRepositories,
	"GET /api/v2/design-gate-changes":                          ofTheLog,
	"GET /api/v2/events":                                       ofTheLog,
	"GET /api/v2/events/pages":                                 ofTheLog,
	"GET /api/v2/going-requests/{id}/stream":                   ofTheCaller,
	"GET /api/v2/going-runs/{id}":                              ofTheCaller,
	"GET /api/v2/going-runs/{id}/events":                       ofTheCaller,
	"GET /api/v2/going-runs/{id}/plan":                         ofTheCaller,
	"GET /api/v2/handoffs/{id}":                                ofOneThing,
	"GET /api/v2/known-sessions":                               ofAnAgent,
	"GET /api/v2/legion/admission-blocks":                      "it lists the projects with a Legion daemon, and no such project can be deleted",
	"GET /api/v2/lenses":                                       ofOneThing,
	"GET /api/v2/machine-logins":                               ofTheCaller,
	"GET /api/v2/me":                                           ofTheCaller,
	"GET /api/v2/me/agent-tokens":                              ofTheCaller,
	"GET /api/v2/me/definitions":                               ofTheCaller,
	"GET /api/v2/me/github-account":                            ofTheCaller,
	"GET /api/v2/me/invocations/{id}":                          ofTheCaller,
	"GET /api/v2/me/marks":                                     "a mark is an id and a time, and a restored project needs it",
	"GET /api/v2/me/marks/{kind}/{id}":                         ofOneThing,
	"GET /api/v2/me/signins":                                   ofTheCaller,
	"GET /api/v2/members":                                      ofPeople,
	"GET /api/v2/merge-bot/groups":                             ofRepositories,
	"GET /api/v2/merge-bot/journal":                            ofRepositories,
	"GET /api/v2/merge-bot/shadow":                             ofRepositories,
	"GET /api/v2/merge-bot/staging":                            ofRepositories,
	"GET /api/v2/merge-bot/target-reports":                     ofRepositories,
	"GET /api/v2/merge-window/decisions":                       ofRepositories,
	"GET /api/v2/merge-window/labels":                          ofRepositories,
	"GET /api/v2/merge-window/tail":                            ofRepositories,
	"GET /api/v2/near-copy-checks/{id}":                        ofOneThing,
	"GET /api/v2/priorities/{id}/acts":                         ofTheLog,
	"GET /api/v2/reference-reads":                              ofOneThing,
	"GET /api/v2/reference-row-count":                          ofOneThing,
	"GET /api/v2/reference-rows":                               ofOneThing,
	"GET /api/v2/reference-targets":                            ofOneThing,
	"GET /api/v2/references":                                   ofOneThing,
	"GET /api/v2/related-check-stats":                          "it counts checks, and names no project but those of the query",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": ofRepositories,
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    ofRepositories,
	"GET /api/v2/repositories/{owner}/{repo}/snippet":          ofRepositories,
	"GET /api/v2/request-keys/{key}/received":                  ofTheCaller,
	"GET /api/v2/search-coverage":                              "it counts what the search has read, and names no project",
	"GET /api/v2/search-records":                               ofTheLog,
	"GET /api/v2/settings/delivery":                            ofRepositories,
	"GET /api/v2/settings/new-issue":                           "it names one label and one agent",
	"GET /api/v2/snippets":                                     ofRepositories,
	"GET /api/v2/users":                                        ofPeople,
	"GET /api/v2/words":                                        "it lists the words that one person asked about, and names no project",
	"GET /api/v2/workflow-changes":                             ofTheLog,
}

func deletedProjectFaults(routes []core.ApiRouteForTest, keeps map[string]string) []string {
	var faults []string
	served := map[string]bool{}
	for route := range core.AnsweringRoutes(routes) {
		name := route.Method + " " + route.Pattern
		if route.Version != core.ApiV2 || route.Method != http.MethodGet || route.AtSecondAddress() || served[name] ||
			slices.Contains([]routing.SightClass{routing.SightPath, routing.SightDeployment, routing.SightProjectSettings}, route.Sight) {
			continue
		}
		served[name] = true
		switch {
		case route.LeavesOutDeleted && keeps[name] != "":
			faults = append(faults, fmt.Sprintf("%s sets LeavesOutDeleted, so take its line out of keepsDeletedProjects", name))
		case !route.LeavesOutDeleted && keeps[name] == "":
			faults = append(faults, fmt.Sprintf("%s can name things of several projects: set LeavesOutDeleted, or say in keepsDeletedProjects why it may name a deleted one", name))
		}
	}
	for name := range keeps {
		if !served[name] {
			faults = append(faults, fmt.Sprintf("%s stands in keepsDeletedProjects, and no such route is served", name))
		}
	}
	slices.Sort(faults)
	return faults
}

func TestEachListOfSeveralProjectsDecidesAboutADeletedOne(t *testing.T) {
	t.Parallel()
	routes := slices.Clone(testserver.ServedRoutes(composedServer(t)))
	if faults := deletedProjectFaults(routes, keepsDeletedProjects); len(faults) > 0 {
		t.Fatal(strings.Join(faults, "\n"))
	}
	undecided := 0
	for at, route := range routes {
		if !route.LeavesOutDeleted || route.Version != core.ApiV2 || route.AtSecondAddress() {
			continue
		}
		undecided++
		routes[at].LeavesOutDeleted = false
		if faults := deletedProjectFaults(routes, keepsDeletedProjects); len(faults) != 1 || !strings.HasPrefix(faults[0], "GET "+route.Pattern+" can name") {
			t.Errorf("without the mark of GET %s the walk says %q", route.Pattern, faults)
		}
		routes[at].LeavesOutDeleted = true
	}
	if undecided == 0 {
		t.Fatal("no list leaves a deleted project out")
	}
}
