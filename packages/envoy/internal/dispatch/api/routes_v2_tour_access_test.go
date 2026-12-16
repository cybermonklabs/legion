package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("access", accessTourSteps) }

// accessTourSteps are the route tour's steps of who may see a project and who changes that: a
// project's access record, read and written by alice, the tour's administrator (newRouteTour); the
// members, which alice lists and marks; and the secrets broker's access answers, which answer an
// access account alone, so each of the tour's people is refused them.
func accessTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(path map[string]string, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			values := map[string]string{"key": tour.project(t)}
			for name, value := range path {
				values[name] = value
			}
			return tourRequest{Path: values, Body: body, As: alice}
		}
	}
	const listed = "listed@example.com"
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			// Public: a switch to private needs the project in DISPATCH_PRIVATE_PROJECTS, which the
			// tour's deployment names none of (TestTheOwnerMakesAProjectPrivate holds that).
			Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"visibility": model.ProjectPublic}), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			// A person the list does not name leaves it as it was.
			Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/members", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			// A full member marked full is answered as they are.
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				seedMember(t, tour.database, tour.served.deps, "member@example.com", "full", "")
				return tourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
			Missing: []tourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusForbidden,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"person": {listed}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/membership", Status: http.StatusForbidden,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.project(t)}, Query: url.Values{"person": {listed}}, As: alice}
			},
			Missing: projectMissing,
		},
	}
}
