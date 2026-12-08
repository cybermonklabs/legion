package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("legion-fence", legionFenceTourSteps) }

// legionFenceTourSteps are the route tour's steps of a project's Legion fence
// (legion_fence.go): its read before any raise and after one, and its raise by the project's own
// daemon, each on a project of its own.
func legionFenceTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.project(t)}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/legion/fence", Name: "a raised fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				raise := tour.legionFenceRaise(t, project, 2)
				if raised := tour.send(t, tour.requireMounted(t, http.MethodPut, "/projects/{key}/legion/fence"), raise, ""); raised.Code != http.StatusOK {
					t.Fatalf("raise %s's fence to 2: %d %s", project, raised.Code, raised.Body.String())
				}
				return tourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			// A missing project is the project check's 403 PROJECT_SCOPE to the daemon's token, which
			// names one project, and FENCE_WRITER to every other caller, so the step names no
			// missing object (namesAStoredObject); TestV2Refusals holds both answers.
			Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tour.legionFenceRaise(t, tour.project(t), 1)
			},
		},
	}
}

// legionFenceRaise is the raise of project's fence to epoch by the project's own Legion daemon: a
// broker token the tour's broker answers for as that daemon's (fenceDaemonToken), bound to a key
// of its own.
func (tour *routeTour) legionFenceRaise(t *testing.T, project string, epoch int64) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-daemon-token-" + uuid.NewString()
	tour.brokerTokens.Says(token, fenceDaemonToken(caller.jkt, project))
	return tourRequest{
		Path: map[string]string{"key": project},
		Body: map[string]any{"epoch": epoch},
		As:   tourCaller{Token: token, Broker: caller},
	}
}
